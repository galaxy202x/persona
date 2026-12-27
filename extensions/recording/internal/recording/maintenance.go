package recordingext

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/meetingroom"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

const (
	guardEveryDefault = 5 * time.Second
)

// maintenanceLoop runs the periodic production work that has no HTTP caller:
// the per-recording meeting guard (quiet/long reminders and unanswered
// auto-end) and the looks at the meetings' rooms (room_loop.go). It pauses for drain,
// waits for an in-flight round, and resumes with a rescan on the same instance.
type maintenanceLoop struct {
	app   *runtimeApp
	wake  chan struct{}
	ticks <-chan time.Time

	mu     sync.Mutex
	paused bool
	active int
	idle   chan struct{}
}

func newMaintenanceLoop(app *runtimeApp, ticks <-chan time.Time) *maintenanceLoop {
	return &maintenanceLoop{
		app: app, wake: make(chan struct{}, 1), ticks: ticks,
		idle: closedIdle(),
	}
}

func (l *maintenanceLoop) kick() {
	if l == nil {
		return
	}
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (l *maintenanceLoop) start(ctx context.Context) {
	if l == nil {
		return
	}
	if l.app != nil {
		l.app.rescanRooms()
	}
	l.kick()
	go l.loop(ctx)
}

func (l *maintenanceLoop) loop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.wake:
			l.run(ctx)
		case <-l.ticks:
			l.run(ctx)
		}
	}
}

func (l *maintenanceLoop) run(ctx context.Context) {
	l.mu.Lock()
	if l.paused || ctx.Err() != nil {
		l.mu.Unlock()
		return
	}
	l.active++
	if l.active == 1 {
		l.idle = make(chan struct{})
	}
	l.mu.Unlock()
	defer l.finish()

	if l.app == nil {
		return
	}
	if l.app.capture != nil {
		l.app.capture.SweepIdleLiveTranscriptions(ctx, time.Now(), l.app.hasAttachedPhone, 0, 0)
	}
	l.app.runGuardChecks(ctx)
	l.app.runRoomLooks(ctx)
}

func (l *maintenanceLoop) finish() {
	l.mu.Lock()
	l.active--
	if l.active == 0 && l.idle != nil {
		close(l.idle)
		l.idle = nil
	}
	l.mu.Unlock()
}

func (l *maintenanceLoop) drain(ctx context.Context) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	l.paused = true
	if l.active == 0 {
		l.mu.Unlock()
		return nil
	}
	idle := l.idle
	l.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *maintenanceLoop) resume() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.paused = false
	l.mu.Unlock()
	if l.app != nil {
		l.app.rescanGuard()
		l.app.rescanRooms()
	}
	l.kick()
}

func (l *maintenanceLoop) status() (paused bool, active int) {
	if l == nil {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.paused, l.active
}

func (a *runtimeApp) guardEveryOr() time.Duration {
	if a != nil && a.guardEvery > 0 {
		return a.guardEvery
	}
	return guardEveryDefault
}

// listRecordingIDs pages through every recording domain id in the KB store.
func (a *runtimeApp) listRecordingIDs(ctx context.Context) ([]string, error) {
	if a == nil || a.store == nil {
		return nil, nil
	}
	var out []string
	cursor := ""
	for {
		page, err := a.store.List(ctx, kbdoc.ListQuery{Cursor: cursor, Limit: kbdoc.MaxListLimit})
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

func (a *runtimeApp) guardPolicySnapshot(ctx context.Context) meetingroom.GuardPolicy {
	read := a.policySnapshot
	if read == nil && a.sessions != nil {
		read = a.sessions.PolicySnapshot
	}
	if read == nil {
		return meetingroom.GuardPolicy{}
	}
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	snap, err := read(pctx, "")
	if err != nil {
		return meetingroom.GuardPolicy{}
	}
	return meetingroom.GuardPolicy{
		Quiet:       time.Duration(snap.Guard.QuietSeconds) * time.Second,
		Limit:       time.Duration(snap.Guard.LimitSeconds) * time.Second,
		AutoEnd:     snap.Guard.AutoEnd,
		Keep:        a.guardKeepOr(),
		AutoEndWait: a.guardAutoEndOr(),
	}
}

// guarded says whether the hub is transcribing the recording right now, which is what the reminders, the quiet end and
// Keep Recording go by. Whether Persona attends has no part in it: the transcription is paid for either way.
func guarded(state *docwriter.RecordingState) bool {
	if state == nil || state.Meta == nil || state.Transcription == nil {
		return false
	}
	meta, t := state.Meta, state.Transcription
	return state.HubTranscribed && t.State != "final" && t.State != "failed" &&
		!meta.Complete && meta.EndedAt.IsZero() && !meta.Stopped() && !meta.Trimmed()
}

// trackGuard has the reminders look at the recording an upload left open.
func (a *runtimeApp) trackGuard(out *docwriter.WriteOutcome) {
	if !out.Complete {
		a.trackGuardID(string(out.DomainID))
	}
}

func (a *runtimeApp) trackGuardID(id string) {
	a.guardMu.Lock()
	defer a.guardMu.Unlock()
	if a.guardIDs == nil {
		a.guardIDs = map[string]struct{}{}
	}
	a.guardIDs[id] = struct{}{}
}

// rescanGuard has the next round look at every stored recording once: what is in progress is only known from there
// after a start, and after a resume, when another instance may have taken uploads.
func (a *runtimeApp) rescanGuard() {
	a.guardMu.Lock()
	a.guardScanned = false
	a.guardMu.Unlock()
}

// takeGuardIDs empties the set of recordings to look at and returns it. The round puts back each one still in progress,
// so an upload that opens a recording again meanwhile is not lost.
func (a *runtimeApp) takeGuardIDs(ctx context.Context) ([]string, error) {
	a.guardMu.Lock()
	scanned := a.guardScanned
	a.guardScanned = true
	a.guardMu.Unlock()
	if !scanned {
		all, err := a.listRecordingIDs(ctx)
		if err != nil {
			a.rescanGuard()
			return nil, err
		}
		for _, id := range all {
			a.trackGuardID(id)
		}
	}
	a.guardMu.Lock()
	defer a.guardMu.Unlock()
	ids := slices.Collect(maps.Keys(a.guardIDs))
	a.guardIDs = nil
	return ids, nil
}

// guardInput projects the live state the guard rules read: the current audio
// edge, the latest speech position/sequence, and the wall-clock anchor.
func (a *runtimeApp) guardInput(ctx context.Context, id string, state *docwriter.RecordingState) (meetingroom.GuardInput, error) {
	in := meetingroom.GuardInput{
		CreatedAt: state.Meta.StartedAt,
		Bot:       state.Meta.Device == "lark",
		SpeechSeq: int64(state.Meta.Chars), // the recorder's own text (a bot's captions) is speech too
	}
	live, err := a.readLiveDoc(ctx, id)
	if err != nil {
		return in, err
	}
	for _, sg := range live.Segments {
		if sg.Text != "" {
			in.SpeechSeq++
			in.SpeechTo = max(in.SpeechTo, sg.End)
		}
	}
	if a.capture != nil {
		if caption := a.capture.Interim(id); caption != nil && caption.Text != "" {
			in.SpeechTo = max(in.SpeechTo, caption.Start)
		}
	}
	if a.audio != nil {
		st, err := a.audio.State(ctx, id)
		if err != nil {
			return in, err
		}
		in.EdgeSeconds = sampleToSeconds(st.ConfirmedTo())
		for _, sp := range st.Spans() {
			in.EdgeSeconds = max(in.EdgeSeconds, sampleToSeconds(sp[1]))
		}
	}
	return in, nil
}

// runGuardChecks evaluates the guard of every recording in progress once.
func (a *runtimeApp) runGuardChecks(ctx context.Context) {
	if a == nil || a.rooms == nil || a.store == nil {
		return
	}
	policy := a.guardPolicySnapshot(ctx)
	if policy.Quiet <= 0 && policy.Limit <= 0 {
		return
	}
	ids, err := a.takeGuardIDs(ctx)
	if err != nil {
		return
	}
	now := time.Now()
	for _, id := range ids {
		if a.checkGuard(ctx, id, policy, now) {
			a.trackGuardID(id)
		}
	}
}

// checkGuard reminds of recording id or ends it when due, and says whether to look at it again: it is still in
// progress, or could not be read now.
func (a *runtimeApp) checkGuard(ctx context.Context, id string, policy meetingroom.GuardPolicy, now time.Time) bool {
	state, err := a.recordingState(ctx, id)
	if err != nil {
		return !errors.Is(err, docwriter.ErrNotFound) && !docwriter.IsRecordingDeleted(err)
	}
	if !guarded(state) {
		a.rooms.DropGuard(id)
		return false
	}
	in, err := a.guardInput(ctx, id, state)
	if err != nil {
		return true
	}
	res := a.rooms.GuardCheck(id, in, policy, now)
	for _, r := range res.Due {
		a.deliverGuardReminder(ctx, id, noticeName(id, state), r.Reason, r.Minutes, now)
	}
	if res.AutoEnd {
		at := now.UTC()
		if _, err := a.rooms.EndMeeting(ctx, id, meetingroom.StopOptions{At: &at}); err == nil {
			a.stopPhoneAudio(id, "recording_stopped")
			a.afterMeetingEnded(id)
		}
	}
	return true
}

func (a *runtimeApp) deliverGuardReminder(ctx context.Context, id, name, reason string, minutes int, now time.Time) {
	a.phoneMu.Lock()
	sock := a.phones[id]
	a.phoneMu.Unlock()
	if sock != nil {
		_ = sock.writeJSON(map[string]any{"type": "reminder", "reason": reason, "minutes": minutes})
	}
	title, body := a.noticeText(ctx).reminder(name, reason, minutes)
	occurrence := meetingroom.ReminderKey(id, reason) + ":" + strconv.FormatInt(now.Unix(), 10)
	_, _ = a.deliver(ctx, sessionport.DeliverRequest{
		Kind:          sessionport.DeliverGuard,
		OccurrenceKey: occurrence,
		Destinations:  []string{sessionport.DestinationPhone},
		DomainRef:     sessionport.DomainRef{RecordingID: id},
		RecordingID:   id,
		Link:          "/meetings",
		Title:         title,
		Body:          body,
	})
}
