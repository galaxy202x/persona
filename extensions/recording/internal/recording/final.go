package recordingext

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/capturelive"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/echo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/transcribeport"
	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	finalEveryDefault   = time.Minute
	finalGapWaitDefault = 30 * time.Minute
	finalReplayFramePCM = 64 << 10
	finalReplyWait      = 5 * time.Minute // a replay job that answers nothing for this long is given up
	finalShownStep      = 4 * time.Minute // of audio, about a minute of a replay: how often the apps are told the progress
)

type finalRetryConfig struct {
	normal      []time.Duration
	unreachable []time.Duration
}

var defaultFinalRetries = finalRetryConfig{
	normal:      []time.Duration{time.Minute, 5 * time.Minute},
	unreachable: []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour},
}

type finalStat struct {
	running bool
	nextAt  time.Time
	fails   int
}

// finalCoordinator schedules the final transcription pass of hub-transcribed
// recordings. It is the extension-side replacement of the legacy finalPasses
// loop: scans are coalesced, retries are bounded, and drain waits for active
// passes before cutting over.
type finalCoordinator struct {
	app   *runtimeApp
	wake  chan struct{}
	ticks <-chan time.Time

	mu     sync.Mutex
	paused bool
	active int
	idle   chan struct{}
	stats  map[string]*finalStat
	retry  finalRetryConfig
}

func newFinalCoordinator(app *runtimeApp, ticks <-chan time.Time) *finalCoordinator {
	return &finalCoordinator{
		app: app, wake: make(chan struct{}, 1), ticks: ticks,
		stats: map[string]*finalStat{}, retry: defaultFinalRetries,
	}
}

func (f *finalCoordinator) kick() {
	if f == nil {
		return
	}
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *finalCoordinator) start(ctx context.Context) {
	if f == nil {
		return
	}
	f.kick()
	go f.loop(ctx)
}

func (f *finalCoordinator) loop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-f.wake:
			f.run(ctx)
		case <-f.ticks:
			f.run(ctx)
		}
	}
}

func (f *finalCoordinator) run(ctx context.Context) {
	f.mu.Lock()
	if f.paused || ctx.Err() != nil {
		f.mu.Unlock()
		return
	}
	f.active++
	if f.active == 1 {
		f.idle = make(chan struct{})
	}
	f.mu.Unlock()
	defer f.finish()

	if f.app == nil || f.app.store == nil || f.app.docs == nil {
		return
	}
	ids, err := f.listIDs(ctx)
	if err != nil {
		return
	}
	now := time.Now()
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		state, err := f.app.recordingState(ctx, id)
		if err != nil || state == nil || state.Meta == nil || state.Transcription == nil {
			continue
		}
		if !state.HubTranscribed || state.Trimmed || state.Transcription.Mode != "hub" {
			continue
		}
		t := state.Transcription
		if t.State == "final" || t.State == "failed" {
			if t.ReleaseAudio {
				f.app.releaseAudio(ctx, id, state)
			}
			continue
		}
		complete := state.Meta.Complete || state.Meta.Stopped() || !t.CompleteAt.IsZero()
		stale := !complete && !state.Meta.Updated.IsZero() && now.Sub(state.Meta.Updated) >= livealgo.FeedStale
		if !complete && !stale {
			continue
		}
		f.mu.Lock()
		st := f.stats[id]
		if st == nil {
			st = &finalStat{}
			f.stats[id] = st
		}
		busy := st.running || now.Before(st.nextAt)
		f.mu.Unlock()
		if busy || f.awaitsAudio(ctx, id, state, now) {
			continue
		}
		// A pass takes a quarter of its audio's length: each runs on its own, so a long one holds up no other.
		f.mu.Lock()
		st.running = true
		f.active++ // run's own count keeps it above zero until here
		f.mu.Unlock()
		go func() {
			defer f.finish()
			defer f.markRunning(id, false)
			f.runPass(ctx, id)
		}()
	}
}

// awaitsAudio says whether a finished recording's first try still waits for
// audio: for the phone's open socket to end, or for the uploads of the gaps it
// left, at most finalGapWaitDefault after the recording was complete. No gap
// upload comes for a recording without any audio here or for a meeting bot's.
// Once the pass has started, the recording takes no more audio.
func (f *finalCoordinator) awaitsAudio(ctx context.Context, id string, state *docwriter.RecordingState, now time.Time) bool {
	t := state.Transcription
	completeAt := t.CompleteAt
	if completeAt.IsZero() {
		completeAt = state.Meta.StoppedAt // ended by the hub, not by a complete upload
	}
	if !t.FinalFrom.IsZero() || now.Sub(completeAt) >= finalGapWaitDefault {
		return false
	}
	waits := f.app.hasAttachedPhone(id)
	if state.Meta.Device != "lark" {
		held, err := f.app.audio.State(ctx, id)
		if err != nil {
			return true // looked at again on the next tick
		}
		gaps := transcriptionGaps(held.Spans(), t.End)
		if writer, ok := f.app.docs.(audioTranscriptionWriter); ok {
			_ = writer.SetTranscriptionGaps(ctx, id, gaps) // what the phone reads to know what to upload
		}
		waits = waits || len(held.Spans()) > 0 && len(gaps) > 0
	}
	if waits {
		_ = f.app.updateTranscription(ctx, id, func(tr *docwriter.TranscriptionInfo) (bool, error) {
			if tr.State != "live" {
				return false, nil
			}
			tr.State = "finishing"
			return true, nil
		})
	}
	return waits
}

func (f *finalCoordinator) listIDs(ctx context.Context) ([]string, error) {
	var out []string
	cursor := ""
	for {
		page, err := f.app.store.List(ctx, kbdoc.ListQuery{Cursor: cursor, Limit: kbdoc.MaxListLimit})
		if err != nil {
			return nil, err
		}
		for _, snap := range page.Items {
			if snap.DomainID != "" {
				out = append(out, string(snap.DomainID))
			}
		}
		if !page.More || page.Next == "" {
			return out, nil
		}
		cursor = page.Next
	}
}

func (f *finalCoordinator) markRunning(id string, running bool) {
	f.mu.Lock()
	st := f.stats[id]
	if st == nil {
		st = &finalStat{}
		f.stats[id] = st
	}
	st.running = running
	f.mu.Unlock()
}

// beginFinalTry marks the final pass as started (first try) or advances the
// try counter on every retry, returning the refreshed transcription state (nil
// when it could not be recorded). From the first try on the recording takes no
// more audio: the phone lock makes an upload either stored before that, and so
// in the pass, or refused.
func (f *finalCoordinator) beginFinalTry(ctx context.Context, id string) *docwriter.TranscriptionInfo {
	unlock := f.app.lockPhoneID(id)
	defer unlock()
	now := time.Now().UTC()
	err := f.app.updateTranscription(ctx, id, func(tr *docwriter.TranscriptionInfo) (bool, error) {
		if tr.Mode != "hub" || tr.State == "final" || tr.State == "failed" {
			return false, nil
		}
		if tr.FinalFrom.IsZero() {
			tr.FinalFrom = now
		}
		if tr.State == "" || tr.State == "live" {
			tr.State = "finishing"
		}
		// Every try counts, not only the first one: the retry schedule and
		// the end of the pass depend on the attempt budget advancing.
		tr.FinalTries++
		return true, nil
	})
	if err != nil {
		return nil
	}
	t, _ := f.refreshTranscription(ctx, id)
	return t
}

func (f *finalCoordinator) runPass(ctx context.Context, id string) {
	t := f.beginFinalTry(ctx, id)
	if t == nil || t.State == "final" || t.State == "failed" {
		return
	}
	hub, err := f.app.readHubTranscript(ctx, id)
	if err == nil && hub.Pass == docwriter.HubPassFinal {
		f.finalize(ctx, id, t, nil) // stored before a crash, before the state: as it was
		return
	}
	var result *capturelive.FinalResult
	if f.app.capture != nil && f.app.transcribe != nil {
		runner := f.newRunner(ctx, id, t)
		result, err = f.app.capture.RunFinalPass(ctx, id, runner)
		if err != nil {
			f.retryOrFinalize(ctx, id, t, result, runner.unreachable(err), err)
			return
		}
	}
	f.finalize(ctx, id, t, result)
}

func (f *finalCoordinator) refreshTranscription(ctx context.Context, id string) (*docwriter.TranscriptionInfo, error) {
	st, err := f.app.recordingState(ctx, id)
	if err != nil || st == nil {
		return nil, err
	}
	return st.Transcription, nil
}

// retryOrFinalize sets when a failed try is followed by the next one, and once
// none is left ends the pass with result, what it has.
func (f *finalCoordinator) retryOrFinalize(ctx context.Context, id string, t *docwriter.TranscriptionInfo,
	result *capturelive.FinalResult, unreachable bool, passErr error) {
	if ctx.Err() != nil || errors.Is(passErr, capturelive.ErrQuiescing) {
		return // cut off, not failed: resumed after the restart
	}
	if unreachable {
		t.FinalUnreachable++
		if err := f.app.updateTranscription(ctx, id, func(tr *docwriter.TranscriptionInfo) (bool, error) {
			tr.FinalUnreachable = t.FinalUnreachable
			return true, nil
		}); err != nil {
			return
		}
	}
	wait, again := f.retry.after(t, unreachable)
	if !again && result == nil {
		wait, again = finalEveryDefault, true // the windows paid for could not be read: the pass must not end without them
	}
	if !again {
		f.finalize(ctx, id, t, result)
		return
	}
	f.mu.Lock()
	if st := f.stats[id]; st != nil {
		st.nextAt = time.Now().Add(wait)
	}
	f.mu.Unlock()
}

// after is how long after a failed try the next one starts, false when none is
// left. Tries that never reached the service cost nothing, so they are counted
// apart, on a longer schedule.
func (c finalRetryConfig) after(t *docwriter.TranscriptionInfo, unreachable bool) (time.Duration, bool) {
	waits, n := c.normal, t.FinalTries-t.FinalUnreachable
	if unreachable {
		waits, n = c.unreachable, t.FinalUnreachable
	}
	if n < 1 || n > len(waits) {
		return 0, false
	}
	return waits[n-1], true
}

// finalize stores the final transcript, res or without one the hub's own as it
// is, and the state: final, or failed when there is no sentence, of the hub or
// in the captions that are all there is (captionsOnly).
func (f *finalCoordinator) finalize(ctx context.Context, id string, t *docwriter.TranscriptionInfo, res *capturelive.FinalResult) {
	var segs []docwriter.HubSegment
	timing := "spread"
	if res != nil {
		timing = string(res.Timing)
		if timing == "" {
			timing = "spread"
		}
		segs = hubSegments(res.Segments)
		for i := range segs {
			segs[i].Speaker = "" // a voice of the pass: the speaker timeline has them (storeSpeakers)
		}
	} else {
		doc, err := f.app.readHubTranscript(ctx, id)
		if err != nil && !errors.Is(err, docwriter.ErrNotFound) {
			return // not read is not empty: tried again on the next tick
		}
		if doc.Timing != "" {
			timing = doc.Timing
		}
		segs = append(segs, doc.Segments...)
	}
	captions := false
	if len(segs) == 0 {
		var err error
		if captions, err = f.captionsOnly(ctx, id); err != nil {
			return // as above
		}
	}
	// Mark Persona's echo against the persisted speaking spans.
	var tl echo.Timeline
	if t.Timeline != nil {
		for _, sp := range t.Timeline.Speaking {
			tl.Speaking = append(tl.Speaking, echo.Span{Start: sp.Start, End: sp.End, Text: sp.Text})
		}
	}
	for i, sg := range segs {
		if !sg.Echo {
			segs[i].Echo = echo.Of(tl, sg.Start, sg.End, sg.Text)
		}
	}
	if len(segs) > 0 {
		if _, err := f.app.writeHubTranscriptFinal(ctx, id, timing, segs); err != nil {
			// A deleted/trimmed recording simply has nothing left to store.
			if !errors.Is(err, docwriter.ErrNotFound) {
				return
			}
		}
		f.storeSpeakers(ctx, id, res, tl)
	}
	now := time.Now().UTC()
	if err := f.app.finishTranscription(ctx, id, func(tr *docwriter.TranscriptionInfo) {
		tr.State = "final"
		if captions {
			tr.Gaps = nil // they cover the meeting
		} else if len(segs) == 0 {
			tr.State = "failed"
		}
		tr.FinalAt = now
		tr.Problem = ""
		tr.Fallback = false
		if tr.FinalFrom.IsZero() {
			tr.FinalFrom = now
		}
		tr.ReleaseAudio = true
	}); err != nil && !errors.Is(err, docwriter.ErrNotFound) {
		return // the text is stored: only this is done again on the next tick
	}
	if f.app.capture != nil && len(segs) > 0 {
		_ = f.app.capture.FinalizeAudio(ctx, id)
	}
	if f.app.background != nil {
		f.app.background.wakeUp()
	}
	f.mu.Lock()
	delete(f.stats, id)
	f.mu.Unlock()
}

// captionsOnly says whether recording id is a meeting bot's without any audio
// on the hub whose uploaded text, the meeting platform's captions, has words:
// they are its final transcript. A phone's text stands in for a hub that failed.
func (f *finalCoordinator) captionsOnly(ctx context.Context, id string) (bool, error) {
	state, err := f.app.recordingState(ctx, id)
	if err != nil || !state.FromBot() {
		return false, err
	}
	held, err := f.app.audio.State(ctx, id)
	if err != nil || len(held.Spans()) > 0 {
		return false, err
	}
	record, err := f.app.transcriptOfRecord(ctx, id)
	return slices.ContainsFunc(record, func(sg docwriter.Segment) bool { return !sg.Echo && strings.TrimSpace(sg.Text) != "" }), err
}

func (f *finalCoordinator) finish() {
	f.mu.Lock()
	f.active--
	if f.active == 0 && f.idle != nil {
		close(f.idle)
		f.idle = nil
	}
	f.mu.Unlock()
}

func (f *finalCoordinator) drain(ctx context.Context) error {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	f.paused = true
	if f.active == 0 {
		f.mu.Unlock()
		return nil
	}
	idle := f.idle
	f.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *finalCoordinator) resume() {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.paused = false
	for _, st := range f.stats {
		st.nextAt = time.Time{}
	}
	f.mu.Unlock()
	f.kick()
}

func (f *finalCoordinator) status() (paused bool, active int) {
	if f == nil {
		return true, 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.paused, f.active
}

// finalReplayRunner is one try of the final pass: it dials one replay
// transcription job for each PCM window capturelive.RunFinalPass hands it, or
// one for all the audio left when the job is to label speakers (RunStream), and
// returns the job's windows. It keeps the pass's progress in the hub's
// transcript document.
type finalReplayRunner struct {
	app       *runtimeApp
	client    *transcribeport.Client
	replyWait time.Duration
	billed    bool // the service billed something in this try

	try      int                 // the number of this try, from 1
	speakers bool                // this try asks for speaker labels
	language string              // a hint
	glossary []string            // spellings
	record   []docwriter.Segment // the transcript of record before the pass, which the service checks its text against
	shown    float64             // the progress the apps were told, in recording seconds
}

var (
	_ capturelive.FinalProgressKeeper   = (*finalReplayRunner)(nil)
	_ capturelive.StreamFinalPassRunner = (*finalReplayRunner)(nil)
)

var (
	errReplayDial   = errors.New("transcription replay: the service was not reached")
	errReplaySilent = errors.New("transcription replay: the job stopped answering")
	errReplayShort  = errors.New("transcription replay: the job ended before its audio")
	errNoSpeakers   = errors.New("transcription replay: the job tells no speakers apart")
)

// replayError is a replay job's fatal error code.
type replayError struct{ code string }

func (e replayError) Error() string { return "transcription replay: " + e.code }

// newRunner is the runner of the try t counts for recording id.
func (f *finalCoordinator) newRunner(ctx context.Context, id string, t *docwriter.TranscriptionInfo) *finalReplayRunner {
	r := &finalReplayRunner{app: f.app, client: f.app.transcribe, replyWait: finalReplyWait, try: t.FinalTries, shown: t.FinalDone}
	r.language, r.glossary = f.app.liveHints(ctx, id)
	r.record, _ = f.app.transcriptOfRecord(ctx, id) // without it the service checks nothing, as with a phone that wrote nothing
	r.speakers = f.asksSpeakers(ctx, id, t)
	return r
}

// unreachable says whether a try that failed with err never got to the
// transcription service: nothing answered, or it turned the job away unbilled.
func (r *finalReplayRunner) unreachable(err error) bool {
	return !r.billed && (errors.Is(err, errReplayDial) ||
		errors.Is(err, replayError{wire.TEUpstreamUnavailable}) || errors.Is(err, replayError{wire.TEUpstreamBusy}))
}

// RunAt returns the windows of pcm; when the job fails, those it closed before.
func (r *finalReplayRunner) RunAt(ctx context.Context, id string, fromSamples int64, pcm []byte) ([]livealgo.FinalWindow, error) {
	job := &replayJob{r: r, id: id, at: fromSamples, to: fromSamples + int64(len(pcm)/2)}
	err := job.run(ctx, pcm, 0, nil)
	return job.windows, err
}

// FinalProgress reads the windows earlier tries finished.
func (r *finalReplayRunner) FinalProgress(ctx context.Context, id string) ([]livealgo.FinalWindow, int64, error) {
	doc, err := r.app.readHubTranscript(ctx, id)
	if err != nil || doc.Replay == nil {
		return nil, 0, err
	}
	windows := make([]livealgo.FinalWindow, len(doc.Replay.Windows))
	for i, w := range doc.Replay.Windows {
		windows[i] = livealgo.FinalWindow{From: w.From, To: w.To, Kept: w.Kept, Exact: w.Exact, Separated: w.Separated, Sentences: algoSegments(w.Segments)}
	}
	return windows, doc.Replay.Done, nil
}

// SaveFinalProgress stores the windows finished so far, and tells the apps
// every finalShownStep of them.
func (r *finalReplayRunner) SaveFinalProgress(ctx context.Context, id string, windows []livealgo.FinalWindow, done int64) error {
	replay := docwriter.HubReplay{Done: done, Windows: make([]docwriter.HubReplayWindow, len(windows))}
	for i, w := range windows {
		replay.Windows[i] = docwriter.HubReplayWindow{From: w.From, To: w.To, Kept: w.Kept, Exact: w.Exact, Separated: w.Separated, Segments: hubSegments(w.Sentences)}
	}
	if err := r.app.saveHubReplay(ctx, id, replay); err != nil {
		return err
	}
	if to := windowsEnd(windows); to >= r.shown+finalShownStep.Seconds() {
		r.shown = to
		_ = r.app.updateTranscription(ctx, id, func(tr *docwriter.TranscriptionInfo) (bool, error) {
			tr.FinalDone = max(tr.FinalDone, to)
			return true, nil
		})
	}
	return nil
}

func hubSegments(in []livealgo.TranscriptSegment) []docwriter.HubSegment {
	out := make([]docwriter.HubSegment, len(in))
	for i, sg := range in {
		out[i] = docwriter.HubSegment{
			Start: sg.Start, End: sg.End, Text: sg.Text, N: sg.N,
			Source: "hub", Echo: sg.Echo, Speaker: string(sg.Speaker), SpeakerUnsure: sg.SpeakerUnsure,
		}
	}
	return out
}

func algoSegments(in []docwriter.HubSegment) []livealgo.TranscriptSegment {
	out := make([]livealgo.TranscriptSegment, len(in))
	for i, sg := range in {
		out[i] = livealgo.TranscriptSegment{
			Start: sg.Start, End: sg.End, Text: sg.Text, N: sg.N, Source: sg.Source,
			Echo: sg.Echo, Speaker: livealgo.SpeakerID(sg.Speaker), SpeakerUnsure: sg.SpeakerUnsure,
		}
	}
	return out
}

// Document-store adapters used by the final pass. Isolated tests construct
// runtimeApp with a minimal recordingDocs; a missing optional reader degrades
// instead of panicking.
func (a *runtimeApp) recordingState(ctx context.Context, id string) (*docwriter.RecordingState, error) {
	if a == nil || a.docs == nil {
		return nil, docwriter.ErrNotFound
	}
	st, ok := a.docs.(interface {
		ReadRecordingState(context.Context, string) (*docwriter.RecordingState, error)
	})
	if !ok || st == nil {
		return nil, docwriter.ErrNotFound
	}
	return st.ReadRecordingState(ctx, id)
}

func (a *runtimeApp) updateTranscription(ctx context.Context, id string, fn func(*docwriter.TranscriptionInfo) (bool, error)) error {
	if a == nil || a.docs == nil {
		return docwriter.ErrNotFound
	}
	st, ok := a.docs.(interface {
		UpdateTranscription(context.Context, string, func(*docwriter.TranscriptionInfo) (bool, error)) error
	})
	if !ok || st == nil {
		return docwriter.ErrNotFound
	}
	return st.UpdateTranscription(ctx, id, fn)
}

func (a *runtimeApp) finishTranscription(ctx context.Context, id string, end func(*docwriter.TranscriptionInfo)) error {
	st, ok := a.docs.(interface {
		FinishTranscription(context.Context, string, func(*docwriter.TranscriptionInfo)) error
	})
	if !ok {
		return docwriter.ErrNotFound
	}
	return st.FinishTranscription(ctx, id, end)
}

// releaseAudio deletes the hub's audio of recording id once its minutes need it no more (docwriter.AudioDue) and notes
// when. What fails is tried again by the coordinator's next look: deleting twice is no error.
func (a *runtimeApp) releaseAudio(ctx context.Context, id string, state *docwriter.RecordingState) {
	if a.audio == nil || !docwriter.AudioDue(state) || a.audio.Delete(ctx, id) != nil {
		return
	}
	now := time.Now().UTC()
	_ = a.updateTranscription(ctx, id, func(tr *docwriter.TranscriptionInfo) (bool, error) {
		if !tr.AudioGoneAt.IsZero() {
			return false, nil
		}
		tr.AudioGoneAt = now
		return true, nil
	})
}

func (a *runtimeApp) readHubTranscript(ctx context.Context, id string) (docwriter.HubTranscript, error) {
	if a == nil || a.docs == nil {
		return docwriter.HubTranscript{}, docwriter.ErrNotFound
	}
	st, ok := a.docs.(interface {
		ReadHubTranscript(context.Context, string) (docwriter.HubTranscript, error)
	})
	if !ok || st == nil {
		return docwriter.HubTranscript{}, docwriter.ErrNotFound
	}
	return st.ReadHubTranscript(ctx, id)
}

func (a *runtimeApp) writeHubTranscriptFinal(ctx context.Context, id, timing string, segs []docwriter.HubSegment) (docwriter.HubTranscript, error) {
	if a == nil || a.docs == nil {
		return docwriter.HubTranscript{}, docwriter.ErrNotFound
	}
	st, ok := a.docs.(interface {
		WriteHubTranscriptFinal(context.Context, string, string, []docwriter.HubSegment) (docwriter.HubTranscript, error)
	})
	if !ok || st == nil {
		return docwriter.HubTranscript{}, docwriter.ErrNotFound
	}
	return st.WriteHubTranscriptFinal(ctx, id, timing, segs)
}

func (a *runtimeApp) saveHubReplay(ctx context.Context, id string, replay docwriter.HubReplay) error {
	st, ok := a.docs.(interface {
		SaveHubReplay(context.Context, string, docwriter.HubReplay) error
	})
	if !ok {
		return docwriter.ErrNotFound
	}
	return st.SaveHubReplay(ctx, id, replay)
}
