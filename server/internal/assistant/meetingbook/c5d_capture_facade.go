package meetingbook

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// candidateCaptureFacade is the Manager-lifetime Capture answer in candidate mode. It keeps the Lark callback
// registrations across process generations, pins an open feed to the bridge that owns it, and overlays durable active
// captures on a cold candidate's empty in-memory set. It never constructs or contacts the legacy writer.
type candidateCaptureFacade struct {
	runtime *RecordingRuntime

	mu      sync.Mutex
	current *candidateCaptureBridge
	retired []*candidateCaptureBridge
	minutes map[recordingwire.CaptureKind]func(context.Context, recordingwire.Recording, recordingwire.Minutes) bool
	docs    map[recordingwire.CaptureKind]recordingwire.CaptureDocReader
	waits   map[recordingwire.CaptureKind]recordingwire.CaptureWaitStopper
}

type candidateCaptureBridge struct {
	port    CaptureBridgePort
	refs    int
	retired bool
	closed  bool
}

func newCandidateCaptureFacade(runtime *RecordingRuntime) *candidateCaptureFacade {
	return &candidateCaptureFacade{
		runtime: runtime,
		minutes: map[recordingwire.CaptureKind]func(context.Context, recordingwire.Recording, recordingwire.Minutes) bool{},
		docs:    map[recordingwire.CaptureKind]recordingwire.CaptureDocReader{},
		waits:   map[recordingwire.CaptureKind]recordingwire.CaptureWaitStopper{},
	}
}

var errCandidateCaptureNotReady = errors.New("recording candidate capture is not ready")

func (f *candidateCaptureFacade) acquire() (*candidateCaptureBridge, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.current == nil {
		return nil, errCandidateCaptureNotReady
	}
	return f.current, nil
}

func (f *candidateCaptureFacade) release(b *candidateCaptureBridge) {
	if b == nil {
		return
	}
	f.mu.Lock()
	b.refs--
	closeNow := b.retired && b.refs == 0 && !b.closed
	if closeNow {
		b.closed = true
	}
	f.mu.Unlock()
	if closeNow {
		closeCaptureBridge(b.port)
	}
}

func closeCaptureBridge(port CaptureBridgePort) {
	if closer, ok := port.(interface{ Close() error }); ok {
		_ = closer.Close()
	}
}

func (f *candidateCaptureFacade) swap(port CaptureBridgePort) {
	if port == nil {
		return
	}
	f.mu.Lock()
	old := f.current
	next := &candidateCaptureBridge{port: port}
	f.current = next
	for kind, fn := range f.minutes {
		port.RegisterMinutesHandler(kind, fn)
	}
	for kind, fn := range f.docs {
		port.RegisterDocReader(kind, fn)
	}
	for kind, fn := range f.waits {
		port.RegisterWaitStopper(kind, fn)
	}
	var closeOld *candidateCaptureBridge
	if old != nil {
		old.retired = true
		f.retired = append(f.retired, old)
		if old.refs == 0 && !old.closed {
			old.closed = true
			closeOld = old
		}
	}
	f.mu.Unlock()
	if closeOld != nil {
		closeCaptureBridge(closeOld.port)
	}
}

func (f *candidateCaptureFacade) clear() {
	f.mu.Lock()
	old := f.current
	f.current = nil
	var closeOld *candidateCaptureBridge
	if old != nil {
		old.retired = true
		f.retired = append(f.retired, old)
		if old.refs == 0 && !old.closed {
			old.closed = true
			closeOld = old
		}
	}
	f.mu.Unlock()
	if closeOld != nil {
		closeCaptureBridge(closeOld.port)
	}
}

func (f *candidateCaptureFacade) closeAll() {
	f.mu.Lock()
	all := append([]*candidateCaptureBridge{}, f.retired...)
	if f.current != nil {
		all = append(all, f.current)
		f.current = nil
	}
	f.retired = nil
	for _, b := range all {
		if !b.closed {
			b.closed = true
		}
	}
	f.mu.Unlock()
	for _, b := range all {
		closeCaptureBridge(b.port)
	}
}

func (f *candidateCaptureFacade) Put(ctx context.Context, id string, u recordingwire.RecordingUpload) (recordingwire.RecordingPut, error) {
	b, err := f.acquire()
	if err != nil {
		return recordingwire.RecordingPut{}, err
	}
	return b.port.Put(ctx, id, u)
}

func (f *candidateCaptureFacade) Stop(ctx context.Context, id string) (recordingwire.CaptureStopState, error) {
	b, err := f.acquire()
	if err != nil {
		return "", err
	}
	return b.port.Stop(ctx, id)
}

func (f *candidateCaptureFacade) SetAttendance(ctx context.Context, id, attendance string) error {
	b, err := f.acquire()
	if err != nil {
		return err
	}
	return b.port.SetAttendance(ctx, id, attendance)
}

func (f *candidateCaptureFacade) UpdateCapturePageToken(ctx context.Context, id, pageToken string) error {
	b, err := f.acquire()
	if err != nil {
		return err
	}
	return b.port.UpdateCapturePageToken(ctx, id, pageToken)
}

func (f *candidateCaptureFacade) UpdateCaptureCard(ctx context.Context, id string, messageID recordingwire.CaptureCardID, chatID recordingwire.CaptureChatID) error {
	b, err := f.acquire()
	if err != nil {
		return err
	}
	return b.port.UpdateCaptureCard(ctx, id, messageID, chatID)
}

func (f *candidateCaptureFacade) AppendLive(ctx context.Context, id string, from int, segs []recordingwire.LiveSegment) (int, error) {
	b, err := f.acquire()
	if err != nil {
		return 0, err
	}
	return b.port.AppendLive(ctx, id, from, segs)
}

func (f *candidateCaptureFacade) LiveSnapshot(ctx context.Context, id string) (recordingwire.CaptureLiveSnapshot, error) {
	b, err := f.acquire()
	if err != nil {
		return recordingwire.CaptureLiveSnapshot{}, err
	}
	return b.port.LiveSnapshot(ctx, id)
}

func (f *candidateCaptureFacade) UpsertArtifact(ctx context.Context, id string, in recordingwire.ArtifactUpsert) (recordingwire.Artifact, bool, error) {
	b, err := f.acquire()
	if err != nil {
		return recordingwire.Artifact{}, false, err
	}
	if in.UsedOwnerToken {
		if in, err = f.filterOwnerDocument(ctx, in); err != nil {
			return recordingwire.Artifact{}, false, err
		}
	}
	return b.port.UpsertArtifact(ctx, id, in)
}

// filterOwnerDocument is in, a document read with the owner's authorization, as it may be stored: without its content
// when the knowledge base marks it sensitive, else without private profile lines. The bot only says how it read a
// document and the extension stores what it is given, so this is the one place it is filtered; without the knowledge
// base nothing is stored.
func (f *candidateCaptureFacade) filterOwnerDocument(ctx context.Context, in recordingwire.ArtifactUpsert) (recordingwire.ArtifactUpsert, error) {
	if f.runtime == nil || f.runtime.ports == nil || f.runtime.ports.knowledge == nil {
		return in, ErrHostPortUnavailable
	}
	e, err := f.runtime.ports.knowledge.Get(ctx)
	if err != nil {
		return in, err
	}
	var sensitive bool
	if in.Content, sensitive = e.FilterMeetingDocument(in.Content, in.URL); sensitive {
		in.UnreadableReason = sensitiveMeetingDocReason
	}
	return in, nil
}

func (f *candidateCaptureFacade) Artifacts(ctx context.Context, id string) ([]recordingwire.Artifact, error) {
	b, err := f.acquire()
	if err != nil {
		return nil, err
	}
	return b.port.Artifacts(ctx, id)
}

func (f *candidateCaptureFacade) AskFromCaptions(ctx context.Context, id, askID string, at float64) (recordingwire.LiveAsk, error) {
	b, err := f.acquire()
	if err != nil {
		return recordingwire.LiveAsk{}, err
	}
	asker, ok := b.port.(interface {
		AskFromCaptions(context.Context, string, string, float64) (recordingwire.LiveAsk, error)
	})
	if !ok {
		return recordingwire.LiveAsk{}, errors.New("candidate caption-ask capability is unavailable")
	}
	return asker.AskFromCaptions(ctx, id, askID, at)
}

func (f *candidateCaptureFacade) MarkCaptureOwnerAsked(ctx context.Context, id string, at time.Time) error {
	b, err := f.acquire()
	if err != nil {
		return err
	}
	marker, ok := b.port.(interface {
		MarkCaptureOwnerAsked(context.Context, string, time.Time) error
	})
	if !ok {
		return errors.New("candidate owner-asked capability is unavailable")
	}
	return marker.MarkCaptureOwnerAsked(ctx, id, at)
}

type pinnedCandidateFeed struct {
	recordingwire.CaptureFeed
	once    sync.Once
	release func()
}

func (f *candidateCaptureFacade) OpenFeed(ctx context.Context, id string, cb recordingwire.CaptureCallbacks) (recordingwire.CaptureFeed, error) {
	f.mu.Lock()
	b := f.current
	if b == nil {
		f.mu.Unlock()
		return nil, errCandidateCaptureNotReady
	}
	b.refs++
	f.mu.Unlock()
	feed, err := b.port.OpenFeed(ctx, id, cb)
	if err != nil {
		f.release(b)
		return nil, err
	}
	pinned := &pinnedCandidateFeed{CaptureFeed: feed}
	pinned.release = func() { f.release(b) }
	go func() {
		<-feed.Done()
		pinned.once.Do(pinned.release)
	}()
	return pinned, nil
}

func (p *pinnedCandidateFeed) Close() error {
	err := p.CaptureFeed.Close()
	p.once.Do(p.release)
	return err
}

func (f *candidateCaptureFacade) ActiveCaptures(ctx context.Context, kind recordingwire.CaptureKind) ([]recordingwire.ActiveCapture, error) {
	b, err := f.acquire()
	if err != nil {
		return nil, err
	}
	live, err := b.port.ActiveCaptures(ctx, kind)
	if err != nil {
		return nil, fmt.Errorf("candidate active captures: %w", err)
	}
	if f.runtime == nil || f.runtime.ports == nil {
		return nil, errors.New("persistent active-capture authority is unavailable")
	}
	persisted, err := f.runtime.ports.PersistentActiveCaptures(ctx, kind)
	if err != nil {
		return nil, fmt.Errorf("persistent active captures: %w", err)
	}
	byID := make(map[string]recordingwire.ActiveCapture, len(persisted)+len(live))
	for _, ac := range persisted {
		byID[string(ac.ID)] = ac
	}
	for _, ac := range live {
		byID[string(ac.ID)] = ac // the live process has fresher identity and segment state
	}
	out := make([]recordingwire.ActiveCapture, 0, len(byID))
	for _, ac := range byID {
		out = append(out, ac)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.Before(out[j].StartedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (f *candidateCaptureFacade) RegisterMinutesHandler(kind recordingwire.CaptureKind, fn func(context.Context, recordingwire.Recording, recordingwire.Minutes) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fn == nil {
		delete(f.minutes, kind)
	} else {
		f.minutes[kind] = fn
	}
	if f.current != nil {
		f.current.port.RegisterMinutesHandler(kind, fn)
	}
}

// DispatchMinutes gives minutes to the integration that captured rec's meeting: whether it took them.
func (f *candidateCaptureFacade) DispatchMinutes(ctx context.Context, rec recordingwire.Recording, minutes recordingwire.Minutes) bool {
	f.mu.Lock()
	fn := f.minutes[captureKindOf(rec)]
	f.mu.Unlock()
	return fn != nil && fn(ctx, rec, minutes)
}

func (f *candidateCaptureFacade) RegisterDocReader(kind recordingwire.CaptureKind, fn recordingwire.CaptureDocReader) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fn == nil {
		delete(f.docs, kind)
	} else {
		f.docs[kind] = fn
	}
	if f.current != nil {
		f.current.port.RegisterDocReader(kind, fn)
	}
}

// ReadCaptureDoc invokes the read-only document readers registered by capture integrations. The recording's own
// capture kind goes first; the remaining kinds are sorted so fallback order is reproducible across restarts.
func (f *candidateCaptureFacade) ReadCaptureDoc(ctx context.Context, preferred recordingwire.CaptureKind,
	in recordingwire.CaptureDocRead) (recordingwire.CaptureDoc, bool, error) {
	f.mu.Lock()
	readers := make([]recordingwire.CaptureDocReader, 0, len(f.docs))
	if fn := f.docs[preferred]; fn != nil {
		readers = append(readers, fn)
	}
	kinds := make([]string, 0, len(f.docs))
	for kind := range f.docs {
		if kind != preferred {
			kinds = append(kinds, string(kind))
		}
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		if fn := f.docs[recordingwire.CaptureKind(kind)]; fn != nil {
			readers = append(readers, fn)
		}
	}
	f.mu.Unlock()
	for _, fn := range readers {
		doc, ok, err := fn(ctx, in)
		if ok || err != nil {
			return doc, ok, err
		}
	}
	return recordingwire.CaptureDoc{}, false, nil
}

func (f *candidateCaptureFacade) RegisterWaitStopper(kind recordingwire.CaptureKind, fn recordingwire.CaptureWaitStopper) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fn == nil {
		delete(f.waits, kind)
	} else {
		f.waits[kind] = fn
	}
	if f.current != nil {
		f.current.port.RegisterWaitStopper(kind, fn)
	}
}

// PersistentActiveCaptures maps strict KB capture state to the host's active-capture contract. Segments are optional
// for projection recovery; identity, calendar, attendance and capture identity are the authoritative facts.
func (p *Ports) PersistentActiveCaptures(ctx context.Context, kind recordingwire.CaptureKind) ([]recordingwire.ActiveCapture, error) {
	if p == nil || p.knowledge == nil {
		return nil, errors.New("knowledge base is unavailable")
	}
	e, err := p.knowledge.Get(ctx)
	if err != nil {
		return nil, err
	}
	if e == nil || e.Store == nil {
		return nil, errors.New("knowledge base store is unavailable")
	}
	rows, err := e.Store.ActiveCaptureRecordings(ctx)
	if err != nil {
		return nil, err
	}
	out := []recordingwire.ActiveCapture{}
	for _, r := range rows {
		if r.Conv == nil || r.Conv.Capture == nil {
			continue
		}
		if kind != "" && r.Conv.Capture.Kind != kind {
			continue
		}
		capture := *r.Conv.Capture
		capture.Participants = append([]string(nil), r.Conv.Capture.Participants...)
		mode := ""
		if r.Conv.Transcription != nil {
			mode = r.Conv.Transcription.Mode
		}
		var calendar *recordingwire.RecordingCalendar
		if r.Calendar != nil {
			c := *r.Calendar
			c.Attendees = append([]string(nil), r.Calendar.Attendees...)
			calendar = &c
		}
		out = append(out, recordingwire.ActiveCapture{
			ID: r.ID, Revision: r.Revision, StartedAt: r.StartedAt, Duration: r.Duration,
			Title: r.Title, Language: r.Language, Device: r.Device, Calendar: calendar,
			Attendance: r.AttendanceRole(), Transcription: mode, Capture: capture,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.Before(out[j].StartedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// RecoverCaptureProjection performs the durable-plus-live read before candidate activation. A read failure leaves the
// existing projection untouched and returns an error so the Manager does not open writer admission.
func (r *RecordingRuntime) RecoverCaptureProjection(ctx context.Context) error {
	if r == nil || r.captureFacade == nil {
		return errors.New("capture facade is unavailable")
	}
	active, err := r.captureFacade.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
	if err != nil {
		return err
	}
	if r.ports == nil || r.ports.sessions == nil {
		return errors.New("meeting projection service is unavailable")
	}
	svc := r.ports.sessions()
	if svc == nil {
		return errors.New("meeting projection service is unavailable")
	}
	projections := make([]meetingsessionwire.CaptureProjection, 0, len(active))
	for _, ac := range active {
		projections = append(projections, captureProjectionFromActive(ac))
	}
	svc.SyncActiveCaptures(meetingsessionwire.CaptureSource(recordingwire.CaptureKindLark), projections)
	return nil
}
