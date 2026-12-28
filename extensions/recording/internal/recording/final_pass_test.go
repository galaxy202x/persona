package recordingext

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/capturelive"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/transcribeport"
	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/sdk/go/wire"
)

// finalWindowSeconds is how much audio one replay job of the final pass gets (1 MiB of PCM16).
const finalWindowSeconds = float64(1<<20) / 2 / audioRate

// replayHost is a transcription host whose replay jobs follow a script. It bills each job it accepts, so jobs is what
// the owner pays for: the second of the recording each one started at.
type replayHost struct {
	mu     sync.Mutex
	jobs   []float64
	refuse int // handshakes still to refuse
	// script says how the n-th accepted job (from 0) ends; nil finishes every job.
	script func(n int) replayEnd
}

// replayEnd is how a scripted job ends: done, or a fatal error, before or after it billed and closed a window.
type replayEnd struct {
	fatal  string
	window float64 // seconds of the job's audio it finished as a window before the fatal error (0: none, nothing billed)
	hang   bool    // answers ready, then nothing until the client leaves
	kept   bool    // its window keeps the live text: the job has nothing better
	silent bool    // it heard no words
}

func (h *replayHost) paid() []float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.jobs)
}

func newReplayHost(t *testing.T) (*replayHost, *transcribeport.Client) {
	t.Helper()
	h := &replayHost{}
	mux := http.NewServeMux()
	mux.HandleFunc(transcribeport.PathWS, h.serve)
	// A short path of its own: a unix socket path holds at most 108 bytes.
	dir, err := os.MkdirTemp("", "replay-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	client, err := transcribeport.New(socket, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	return h, client
}

func (h *replayHost) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	if h.refuse > 0 {
		h.refuse--
		h.mu.Unlock()
		http.Error(w, "no route to the service", http.StatusServiceUnavailable)
		return
	}
	h.mu.Unlock()
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)
	ctx := r.Context()
	send := func(f wire.TranscriptionFrame) {
		raw, _ := json.Marshal(f)
		_ = c.Write(ctx, websocket.MessageText, raw)
	}
	var at, seconds float64
	var end replayEnd
	for {
		typ, raw, err := c.Read(ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageBinary {
			seconds += float64(len(raw)/2) / audioRate
			continue
		}
		var f wire.TranscriptionFrame
		if json.Unmarshal(raw, &f) != nil {
			return
		}
		switch f.Type {
		case wire.TFStart:
			at = *f.At
			h.mu.Lock()
			if h.script != nil {
				end = h.script(len(h.jobs))
			}
			h.jobs = append(h.jobs, at)
			h.mu.Unlock()
			send(wire.TranscriptionFrame{Type: wire.TFReady, Features: []string{wire.TranscriptionReplay, wire.TranscriptionExactTimes}})
		case wire.TFEnd:
			if end.hang {
				continue
			}
			to := at + seconds
			if end.fatal != "" {
				to = at + end.window
			}
			if to > at {
				start, stop, text := at, at+0.5, "paid text"
				send(wire.TranscriptionFrame{Type: wire.TFUsage, Seconds: to - at})
				if !end.kept && !end.silent {
					send(wire.TranscriptionFrame{Type: wire.TFSentence, Start: &start, End: &stop, Text: &text})
				}
				send(wire.TranscriptionFrame{Type: wire.TFWindow, From: &start, To: &to, Kept: end.kept})
			}
			if end.fatal != "" {
				send(wire.TranscriptionFrame{Type: wire.TFError, Code: end.fatal, Fatal: true})
			} else {
				send(wire.TranscriptionFrame{Type: wire.TFDone})
			}
		}
	}
}

// finalDocs is the recording's documents on the hub: they outlive a restart of the extension.
type finalDocs struct {
	fakeRecordingDocs
	mu   sync.Mutex
	meta docwriter.Meta
	tr   docwriter.TranscriptionInfo
	hub  docwriter.HubTranscript

	failed          int  // the most tries that were stored as failed
	unread, unsaved bool // the hub's transcript cannot be read, or its failed tries not be stored

	capture json.RawMessage                       // meeting.json's capture block
	record  []docwriter.Segment                   // the transcript of record
	cleared bool                                  // the owner deleted the speakers
	imports []docwriter.SpeakerTurnsImportRequest // the speaker timelines stored
	stateAt []string                              // and the transcription's state when each was
}

func (d *finalDocs) TranscriptOfRecord(context.Context, string) ([]docwriter.Segment, error) {
	return d.record, nil
}

func (d *finalDocs) ImportSpeakerTurns(_ context.Context, _ string, req docwriter.SpeakerTurnsImportRequest) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.imports, d.stateAt = append(d.imports, req), append(d.stateAt, d.tr.State+" "+d.hub.Pass)
	return true, docwriter.ValidateSpeakerImportRequest(req)
}

func (d *finalDocs) ReadRecordingState(context.Context, string) (*docwriter.RecordingState, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	meta, tr := d.meta, d.tr
	return &docwriter.RecordingState{Meta: &meta, Transcription: &tr, Capture: d.capture, HubTranscribed: true, Stopped: meta.Stopped(),
		SpeakerSupported: true, SpeakersCleared: d.cleared}, nil
}

func (d *finalDocs) ReadLiveContext(context.Context, string) (*docwriter.LiveContext, error) {
	return &docwriter.LiveContext{}, nil
}

func (d *finalDocs) LiveAppend(context.Context, string, int, []docwriter.LiveSegment) (docwriter.Live, error) {
	return docwriter.Live{}, nil
}

func (d *finalDocs) UpdateTranscription(_ context.Context, _ string, fn func(*docwriter.TranscriptionInfo) (bool, error)) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := fn(&d.tr)
	d.tr = asCoreKeeps(d.tr)
	return err
}

func (d *finalDocs) FinishTranscription(_ context.Context, _ string, end func(*docwriter.TranscriptionInfo)) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	end(&d.tr)
	d.tr = asCoreKeeps(d.tr)
	return nil
}

func (d *finalDocs) MergeTranscriptionTimeline(context.Context, string, *docwriter.MeetingTimeline) error {
	return nil
}

func (d *finalDocs) SetTranscriptionEnd(_ context.Context, _ string, at float64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tr.End = at
	return nil
}

func (d *finalDocs) SetTranscriptionGaps(_ context.Context, _ string, gaps [][2]float64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tr.Gaps = gaps
	return nil
}

func (d *finalDocs) ReadHubTranscript(context.Context, string) (docwriter.HubTranscript, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.unread {
		return docwriter.HubTranscript{}, docwriter.ErrReadOnly
	}
	return d.hub, nil
}

func (d *finalDocs) WriteHubTranscriptFinal(_ context.Context, _, timing string, segs []docwriter.HubSegment) (docwriter.HubTranscript, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.hub = docwriter.HubTranscript{Rev: d.hub.Rev + 1, Pass: docwriter.HubPassFinal, Timing: timing, Segments: segs}
	return d.hub, nil
}

func (d *finalDocs) SaveHubReplay(_ context.Context, _ string, replay docwriter.HubReplay) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.hub.Replay != nil {
		replay.Failed = d.hub.Replay.Failed
	}
	d.hub.Replay = &replay
	return nil
}

func (d *finalDocs) SaveHubFailures(_ context.Context, _ string, failed int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.unsaved {
		return docwriter.ErrReadOnly
	}
	replay := docwriter.HubReplay{Windows: []docwriter.HubReplayWindow{}}
	if d.hub.Replay != nil {
		replay = *d.hub.Replay
	}
	replay.Failed = max(replay.Failed, failed)
	d.hub.Replay, d.failed = &replay, replay.Failed
	return nil
}

func (d *finalDocs) transcription() docwriter.TranscriptionInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tr
}

func (d *finalDocs) finalText() []docwriter.HubSegment {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.hub.Segments)
}

// finalRig is one finished hub-transcribed meeting on a hub: its documents, its audio and the transcription service.
type finalRig struct {
	docs   *finalDocs
	audio  *fakeAudioServer
	replay *replayHost
	app    *runtimeApp
	start  func() // the extension starts (again) on the same hub
}

// newFinalRig is a meeting of seconds that completed ago, whose audio the hub holds in held (seconds).
func newFinalRig(t *testing.T, seconds float64, ago time.Duration, held ...[2]float64) *finalRig {
	t.Helper()
	// The scripted sentences need signal throughout the recording.
	audio, audioClient := newFakeAudioWithPCM(t, func(pcm []byte) {
		for i := 0; i < len(pcm); i += 2 * audioRate {
			pcm[i] = 1
		}
	})
	for _, h := range held {
		audio.addLocked(int64(h[0]*audioRate), int64((h[1]-h[0])*audioRate))
	}
	replay, client := newReplayHost(t)
	now := time.Now().UTC()
	rig := &finalRig{audio: audio, replay: replay, docs: &finalDocs{
		meta: docwriter.Meta{ID: docwriter.RecordID(audioTestID), Kind: docwriter.KindMeeting, Complete: true, Duration: seconds, Updated: now},
		tr:   docwriter.TranscriptionInfo{Mode: "hub", State: "live", End: seconds, CompleteAt: now.Add(-ago)},
	}}
	rig.start = func() {
		capture, err := capturelive.New(capturelive.WithToken("t"), capturelive.WithAudioClient(audioClient),
			capturelive.WithHubSegments(func(ctx context.Context, id string) ([]livealgo.TranscriptSegment, livealgo.TranscriptTiming, error) {
				h, err := rig.docs.ReadHubTranscript(ctx, id)
				return algoSegments(h.Segments), livealgo.TranscriptTiming(h.Timing), err
			}))
		if err != nil {
			t.Fatal(err)
		}
		rig.app = &runtimeApp{
			docs: rig.docs, audio: audioClient, transcribe: client, capture: capture, zone: time.UTC,
			store: fakeListingStore{ids: []kbdoc.DomainID{audioTestID}},
		}
		rig.app.final = newFinalCoordinator(rig.app, nil)
	}
	rig.start()
	return rig
}

// look is one look of the coordinator, waited for with the pass it started; wait is how long the pass then waits for
// its next try (0: not waiting), which look skips.
func (r *finalRig) look(t *testing.T) (wait time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f := r.app.final
	f.run(ctx)
	if err := f.drain(ctx); err != nil {
		t.Fatalf("final pass did not end: %v", err)
	}
	f.mu.Lock()
	if st := f.stats[audioTestID]; st != nil && !st.nextAt.IsZero() {
		wait = time.Until(st.nextAt).Round(time.Minute)
	}
	f.mu.Unlock()
	f.resume()
	return wait
}

func (r *finalRig) put(t *testing.T, at, body string) (status int, code string) {
	t.Helper()
	rec := serveMedia(t, r.docs, r.app, http.MethodPut, "/"+audioTestID+"/audio?at="+at, body)
	if rec.Code != http.StatusOK {
		code = decodeAPIError(t, rec).Code
	}
	return rec.Code, code
}

// A pass that fails goes on from its first window not done, in the same process and after a restart: no window is
// paid for twice, and the final transcript has them all.
func TestFinalPassResumesWithoutPayingAWindowTwice(t *testing.T) {
	const w = finalWindowSeconds
	for _, restart := range []bool{false, true} {
		rig := newFinalRig(t, 4*w, time.Hour, [2]float64{0, 4 * w})
		rig.replay.script = func(n int) replayEnd {
			if n == 2 {
				return replayEnd{fatal: wire.TEUpstreamFailed}
			}
			return replayEnd{}
		}
		if wait := rig.look(t); wait != time.Minute {
			t.Fatalf("restart %v: next try after %v, want 1m", restart, wait)
		}
		if restart {
			rig.start()
		}
		rig.look(t)
		if got, want := rig.replay.paid(), []float64{0, w, 2 * w, 2 * w, 3 * w}; !slices.Equal(got, want) {
			t.Fatalf("restart %v: replay jobs started at %v, want %v", restart, got, want)
		}
		if tr, text := rig.docs.transcription(), rig.docs.finalText(); tr.State != "final" || len(text) != 4 {
			t.Fatalf("restart %v: state %q with %d sentence(s), want final with 4", restart, tr.State, len(text))
		}
	}
}

// A job that fails after closing a window keeps that window: the next one starts where it ended.
func TestFinalPassKeepsAWindowClosedBeforeTheFailure(t *testing.T) {
	const w = finalWindowSeconds
	rig := newFinalRig(t, w, time.Hour, [2]float64{0, w})
	rig.replay.script = func(n int) replayEnd {
		if n == 0 {
			return replayEnd{fatal: wire.TEUpstreamFailed, window: 10}
		}
		return replayEnd{}
	}
	rig.look(t)
	rig.look(t)
	if got, want := rig.replay.paid(), []float64{0, 10}; !slices.Equal(got, want) {
		t.Fatalf("replay jobs started at %v, want %v", got, want)
	}
	if text := rig.docs.finalText(); len(text) != 2 || text[1].Start != 10 {
		t.Fatalf("final transcript = %+v, want the sentences of both windows", text)
	}
}

// Out of tries, the transcript is the windows paid for: final, not failed.
func TestFinalPassOutOfTriesKeepsThePaidText(t *testing.T) {
	const w = finalWindowSeconds
	rig := newFinalRig(t, 2*w, time.Hour, [2]float64{0, 2 * w})
	rig.replay.script = func(n int) replayEnd {
		if n == 0 {
			return replayEnd{}
		}
		return replayEnd{fatal: wire.TEUpstreamFailed}
	}
	var waits []time.Duration
	for range 3 {
		waits = append(waits, rig.look(t))
	}
	if want := []time.Duration{time.Minute, 5 * time.Minute, 0}; !slices.Equal(waits, want) {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
	if tr, text := rig.docs.transcription(), rig.docs.finalText(); tr.State != "final" || len(text) != 1 {
		t.Fatalf("state %q with %+v, want final with the first window's sentence", tr.State, text)
	}
}

// A crash between storing the final transcript and the state must not start the paid pass over.
func TestFinalPassStoredBeforeACrashIsNotRunAgain(t *testing.T) {
	rig := newFinalRig(t, 10, time.Hour, [2]float64{0, 10})
	rig.docs.tr.FinalFrom, rig.docs.tr.State, rig.docs.tr.FinalTries = time.Now(), "finishing", 1
	rig.docs.hub = docwriter.HubTranscript{Rev: 1, Pass: docwriter.HubPassFinal, Timing: "exact",
		Segments: []docwriter.HubSegment{{Start: 1, End: 2, Text: "stored", Source: "hub"}}}
	rig.look(t)
	if got := rig.replay.paid(); len(got) != 0 {
		t.Fatalf("replay jobs started at %v, want none", got)
	}
	if tr, text := rig.docs.transcription(), rig.docs.finalText(); tr.State != "final" || len(text) != 1 || text[0].Text != "stored" {
		t.Fatalf("state %q with %+v, want the stored transcript final", tr.State, text)
	}
}

// Tries that never reached the service bill nothing: five more follow, counted apart from the two after a real failure.
func TestFinalPassUnreachableTriesAreCountedApart(t *testing.T) {
	rig := newFinalRig(t, 10, time.Hour, [2]float64{0, 10})
	rig.replay.refuse = 3
	rig.replay.script = func(n int) replayEnd {
		if n < 2 {
			return replayEnd{fatal: wire.TEUpstreamBusy}
		}
		return replayEnd{fatal: wire.TEUpstreamFailed}
	}
	var waits []time.Duration
	for range 8 {
		waits = append(waits, rig.look(t))
	}
	want := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, time.Minute, 5 * time.Minute, 0}
	if !slices.Equal(waits, want) {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
	if tr := rig.docs.transcription(); tr.State != "failed" || tr.FinalUnreachable != 5 || tr.FinalTries != 8 {
		t.Fatalf("transcription = %+v, want failed after 8 tries, 5 of them unreachable", tr)
	}
}

// upstream_unavailable after the service billed something is a failed try like any other.
func TestFinalPassUnavailableAfterBillingIsAFailedTry(t *testing.T) {
	rig := newFinalRig(t, 10, time.Hour, [2]float64{0, 10})
	rig.replay.script = func(int) replayEnd { return replayEnd{fatal: wire.TEUpstreamUnavailable, window: 1} }
	rig.look(t)
	if tr := rig.docs.transcription(); tr.FinalUnreachable != 0 || tr.FinalTries != 1 {
		t.Fatalf("transcription = %+v, want one counted try", tr)
	}
}

// A job that stops answering is given up after the reply wait, however long the audio is; answers push it back.
func TestFinalReplayGivesUpOnASilentJob(t *testing.T) {
	host, client := newReplayHost(t)
	host.script = func(int) replayEnd { return replayEnd{hang: true} }
	runner := &finalReplayRunner{client: client, replyWait: 50 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := runner.RunAt(ctx, audioTestID, 0, make([]byte, 64)); !errors.Is(err, errReplaySilent) {
		t.Fatalf("err = %v, want %v", err, errReplaySilent)
	}
	if runner.unreachable(errReplaySilent) {
		t.Fatal("a job that went silent had been reached")
	}
}

// A running pass holds up neither the coordinator nor, cut off by a restart, its own next try.
func TestFinalPassRunsAsideAndACutOffTryIsNotFailed(t *testing.T) {
	rig := newFinalRig(t, 10, time.Hour, [2]float64{0, 10})
	started := make(chan struct{})
	rig.replay.script = func(n int) replayEnd {
		if n == 0 {
			close(started)
			return replayEnd{hang: true}
		}
		return replayEnd{}
	}
	ctx, stop := context.WithCancel(context.Background())
	rig.app.final.run(ctx)
	<-started
	if _, active := rig.app.final.status(); active != 1 {
		t.Fatalf("active passes = %d, want the one running", active)
	}
	stop()
	if err := rig.app.final.drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	rig.start()
	rig.look(t)
	if tr := rig.docs.transcription(); tr.State != "final" {
		t.Fatalf("state after the restart = %q, want final", tr.State)
	}
}

// The pass waits for the audio the hub lacks, says which it is, and takes it when it comes late.
func TestFinalPassWaitsForGapsAndTakesLateAudio(t *testing.T) {
	rig := newFinalRig(t, 10, 20*time.Minute, [2]float64{0, 9})
	rig.look(t)
	if got := rig.replay.paid(); len(got) != 0 {
		t.Fatalf("the pass ran over a gap: jobs at %v", got)
	}
	if tr := rig.docs.transcription(); tr.State != "finishing" || !tr.FinalFrom.IsZero() || !slices.Equal(tr.Gaps, [][2]float64{{9, 10}}) {
		t.Fatalf("while waiting: %+v, want finishing, not started, gap 9-10", tr)
	}
	if status, code := rig.put(t, "9", strings.Repeat("ab", audioRate)); status != http.StatusOK {
		t.Fatalf("late audio = %d %s, want it stored", status, code)
	}
	rig.look(t)
	if tr := rig.docs.transcription(); tr.State != "final" {
		t.Fatalf("state = %q after the gap was filled, want final", tr.State)
	}
	rig.audio.mu.Lock()
	defer rig.audio.mu.Unlock()
	if len(rig.audio.spans) != 1 || rig.audio.spans[0] != [2]int64{0, 10 * audioRate} {
		t.Fatalf("held spans = %v, want the late second too", rig.audio.spans)
	}
}

// Thirty minutes after the complete upload the pass takes what there is; from then on audio is refused, as before.
func TestFinalPassStopsWaitingAfterThirtyMinutes(t *testing.T) {
	rig := newFinalRig(t, 10, 31*time.Minute, [2]float64{0, 9})
	rig.replay.script = func(int) replayEnd { return replayEnd{fatal: wire.TEUpstreamFailed} }
	rig.look(t)
	if got := rig.replay.paid(); !slices.Equal(got, []float64{0}) {
		t.Fatalf("jobs at %v, want one at 0", got)
	}
	if status, code := rig.put(t, "9", "abcd"); status != http.StatusConflict || code != "transcription_final" {
		t.Fatalf("audio after the pass started = %d %s, want 409 transcription_final", status, code)
	}
}

// Nothing to wait for: no audio at all, a meeting bot's capture (it uploads no gaps), no gap left. An open phone
// socket is waited for.
func TestFinalPassWaitsOnlyForAudioThatCanCome(t *testing.T) {
	for name, tc := range map[string]struct {
		held   [][2]float64
		device string
		phone  bool
		starts bool
	}{
		"no audio":      {starts: true},
		"meeting bot":   {held: [][2]float64{{0, 9}}, device: "lark", starts: true},
		"whole":         {held: [][2]float64{{0, 10}}, starts: true},
		"gap":           {held: [][2]float64{{1, 10}}},
		"phone sending": {held: [][2]float64{{0, 10}}, phone: true},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newFinalRig(t, 10, time.Minute, tc.held...)
			rig.docs.meta.Device = tc.device
			if tc.phone {
				rig.app.phones = map[string]*phoneAudioSocket{audioTestID: {}}
			}
			rig.look(t)
			if tr := rig.docs.transcription(); tr.FinalFrom.IsZero() == tc.starts {
				t.Fatalf("started = %v, want %v", !tr.FinalFrom.IsZero(), tc.starts)
			}
		})
	}
}

// The hub's audio goes once the minutes of the final transcript are settled, never before the pass ended. A deletion
// that fails is tried again at the next look, and the time is noted when it went.
func TestAudioGoesOnceTheMinutesOfTheFinalTranscriptAreSettled(t *testing.T) {
	rig := newFinalRig(t, 10, 20*time.Minute, [2]float64{0, 9})
	settle := func(state docwriter.MinutesState, rev int64) {
		rig.docs.mu.Lock()
		defer rig.docs.mu.Unlock()
		rig.docs.meta.Chars, rig.docs.meta.Revision = 10, 5
		rig.docs.meta.MinutesState, rig.docs.meta.MinutesRev = state, rev
	}
	held := func(when string, want int) {
		t.Helper()
		rig.look(t)
		rig.audio.mu.Lock()
		tries := rig.audio.deleteCalls
		rig.audio.mu.Unlock()
		if tries != want {
			t.Fatalf("%s: %d deletions tried, want %d", when, tries, want)
		}
	}
	settle("ready", 5)
	held("minutes of the phone's text, the pass still waiting for audio", 0)
	(summaryNotifier{app: rig.app}).dropAudioAfterMinutes(t.Context(), audioTestID)
	held("told of those minutes", 0)

	rig.docs.tr.CompleteAt = rig.docs.tr.CompleteAt.Add(-time.Hour)
	settle("pending", 0)
	held("the pass runs", 0)
	held("its minutes are not written yet", 0)
	settle("ready", 5)
	rig.audio.mu.Lock()
	rig.audio.failDeletes = 2
	rig.audio.mu.Unlock()
	held("written, the disk refuses", 1)
	held("and again", 2)
	if tr := rig.docs.transcription(); tr.State != "final" || !tr.AudioGoneAt.IsZero() {
		t.Fatalf("after refused deletions: %+v, want no deletion time", tr)
	}
	held("the disk is back", 3)
	if tr := rig.docs.transcription(); tr.AudioGoneAt.IsZero() {
		t.Fatal("the deletion time was not noted")
	}
	held("nothing is left to delete", 3)
}

// Audio of a recording whose pass ended before this version stays: no sweep goes over the older recordings.
func TestOlderRecordingsKeepTheirAudioAfterAnUpgrade(t *testing.T) {
	rig := newFinalRig(t, 10, 48*time.Hour, [2]float64{0, 10})
	rig.docs.meta.Chars, rig.docs.meta.Revision = 10, 5
	rig.docs.meta.MinutesState, rig.docs.meta.MinutesRev = "ready", 5
	rig.docs.tr.State, rig.docs.tr.FinalAt = "final", time.Now().Add(-47*time.Hour)
	for range 3 {
		rig.look(t)
	}
	rig.audio.mu.Lock()
	defer rig.audio.mu.Unlock()
	if rig.audio.deleteCalls != 0 || len(rig.replay.paid()) != 0 {
		t.Fatalf("%d deletions and jobs at %v for an older recording, want none", rig.audio.deleteCalls, rig.replay.paid())
	}
}

func TestFinalPassClearsStatsAfterFinalizeAndCancel(t *testing.T) {
	t.Run("finalized", func(t *testing.T) {
		rig := newFinalRig(t, 10, time.Hour, [2]float64{0, 10})
		rig.look(t)
		if tr := rig.docs.transcription(); tr.State != "final" {
			t.Fatalf("state = %q, want final", tr.State)
		}
		rig.app.final.mu.Lock()
		n := len(rig.app.final.stats)
		rig.app.final.mu.Unlock()
		if n != 0 {
			t.Fatalf("stats entries after finalize = %d, want 0", n)
		}
	})

	t.Run("waiting for audio", func(t *testing.T) {
		rig := newFinalRig(t, 10, 10*time.Minute, [2]float64{0, 9})
		rig.look(t)
		rig.app.final.mu.Lock()
		n := len(rig.app.final.stats)
		rig.app.final.mu.Unlock()
		if n != 0 {
			t.Fatalf("stats entries while awaiting audio = %d, want 0", n)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		rig := newFinalRig(t, 10, time.Hour, [2]float64{0, 10})
		started := make(chan struct{})
		rig.replay.script = func(int) replayEnd {
			close(started)
			return replayEnd{hang: true}
		}
		ctx, stop := context.WithCancel(context.Background())
		rig.app.final.run(ctx)
		<-started
		stop()
		if err := rig.app.final.drain(context.Background()); err != nil {
			t.Fatal(err)
		}
		rig.app.final.mu.Lock()
		n := len(rig.app.final.stats)
		rig.app.final.mu.Unlock()
		if n != 0 {
			t.Fatalf("stats entries after cancel = %d, want 0", n)
		}
	})

	t.Run("scheduled retry keeps nextAt and clears cancel", func(t *testing.T) {
		rig := newFinalRig(t, 10, time.Hour, [2]float64{0, 10})
		rig.replay.script = func(int) replayEnd { return replayEnd{fatal: wire.TEUpstreamFailed} }
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		rig.app.final.run(ctx)
		if err := rig.app.final.drain(ctx); err != nil {
			t.Fatal(err)
		}
		rig.app.final.mu.Lock()
		st := rig.app.final.stats[audioTestID]
		var running, hasCancel, hasNext bool
		if st != nil {
			running = st.running
			hasCancel = st.cancel != nil
			hasNext = !st.nextAt.IsZero()
		}
		rig.app.final.mu.Unlock()
		if st == nil || running || hasCancel || !hasNext {
			t.Fatalf("retry stat = (present=%v running=%v hasCancel=%v hasNext=%v), want (true false false true)",
				st != nil, running, hasCancel, hasNext)
		}
	})
}
