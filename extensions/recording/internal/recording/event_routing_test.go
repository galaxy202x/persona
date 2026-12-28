package recordingext

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/sdk/go/wire"
)

// eventWire drives Program through the real ext.Serve process protocol: the host writes an "event" frame exactly as
// it does on the wire, so the SDK's namespace cut and dispatch are exercised rather than a direct handler call.
type eventWire struct {
	write func(any)
}

func serveEventWire(t *testing.T, app *runtimeApp) *eventWire {
	t.Helper()
	p := ProgramWithManifest(nil)
	p.Init = nil // the rig already wires the app; the wire test only exercises event routing
	p.HTTP.(*recordingGateway).app.Store(app)

	progR, hubW := io.Pipe()
	hubR, progW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = ext.Serve(ctx, progR, progW, p) }()
	t.Cleanup(func() { cancel(); _ = hubW.Close(); _ = progW.Close() })

	sc := bufio.NewScanner(hubR)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	write := func(v any) {
		t.Helper()
		b, _ := json.Marshal(v)
		if _, err := hubW.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	readLine := func() map[string]any {
		t.Helper()
		if !sc.Scan() {
			t.Fatalf("no frame from program: %v", sc.Err())
		}
		var f map[string]any
		if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
			t.Fatal(err)
		}
		return f
	}

	// initialize so the SDK delivers events
	write(map[string]any{"id": "h1", "method": "initialize", "params": map[string]any{
		"protocol": ext.Protocol, "hub": map[string]any{"build": 1}, "granted": map[string]any{},
	}})
	resp := readLine()
	if resp["id"] != "h1" || resp["error"] != nil {
		t.Fatalf("initialize failed: %v", resp)
	}
	return &eventWire{write: write}
}

func (w *eventWire) changed(t *testing.T, id, what string) {
	t.Helper()
	w.changedKind(t, "recordings", id, what)
}

func (w *eventWire) changedKind(t *testing.T, kind, id, what string) {
	t.Helper()
	raw, _ := json.Marshal(wire.KBChangedEvent{Kind: kind, ID: id, What: what})
	w.write(map[string]any{"event": "event.kb.changed", "params": json.RawMessage(raw)})
}

// TestDeletedEventRoutesThroughTheSDKEventNamespace is the regression for the deletion-stop latency: the host sends
// the wire event "event.kb.changed", which the SDK routes to Namespaces["event"] with method "kb.changed". The
// recording program used to register the handler under Namespaces["kb"] with method "changed", so the event was
// dropped by the SDK's namespace cut and stopIfGone only ran on the coordinator's minute tick. Driving the real
// ext.Serve wire (not a direct handler call) must cancel a hanging final pass promptly.
func TestDeletedEventRoutesThroughTheSDKEventNamespace(t *testing.T) {
	rig := newFinalRig(t, 3*finalWindowSeconds, time.Hour, [2]float64{0, 3 * finalWindowSeconds})
	docs := &goneDocs{finalDocs: rig.docs}
	rig.app.docs, rig.app.background = docs, newBackgroundRunner(nil, nil)
	started := make(chan struct{}, 8)
	rig.replay.script = func(int) replayEnd { started <- struct{}{}; return replayEnd{hang: true} }
	rig.app.final.run(t.Context())
	<-started
	// The recording is gone only once the pass is running, as in the real delete race.
	docs.how.Store(ptrString("deleted"))

	w := serveEventWire(t, rig.app)
	w.changed(t, audioTestID, "metadata")

	// The event must reach stopIfGone and cancel the hanging pass, not wait for the minute tick.
	done := make(chan error, 1)
	go func() { done <- rig.app.final.drain(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the deleted pass did not end: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the event.kb.changed wire event did not cancel the running final pass within 5s")
	}
}

// stateSignalDocs records every ReadRecordingState call so a test can wait for the event handler's re-read
// deterministically instead of sleeping.
type stateSignalDocs struct {
	*goneDocs
	calls chan struct{}
}

func (d *stateSignalDocs) ReadRecordingState(ctx context.Context, id string) (*docwriter.RecordingState, error) {
	st, err := d.goneDocs.ReadRecordingState(ctx, id)
	select {
	case d.calls <- struct{}{}:
	default:
	}
	return st, err
}

// A plain metadata change (title, speakers, …) while a final pass is running must neither stop it nor start another
// transcription job: the event is a wake-up and a re-read, not a deletion. The same wire route that delivers the
// delete must therefore be safe for every other kb.changed what.
func TestMetadataChangeDoesNotStopOrRestartRunningPass(t *testing.T) {
	rig := newFinalRig(t, 3*finalWindowSeconds, time.Hour, [2]float64{0, 3 * finalWindowSeconds})
	docs := &stateSignalDocs{goneDocs: &goneDocs{finalDocs: rig.docs}, calls: make(chan struct{}, 16)}
	rig.app.docs, rig.app.background = docs, newBackgroundRunner(nil, nil)
	started := make(chan struct{}, 8)
	rig.replay.script = func(int) replayEnd { started <- struct{}{}; return replayEnd{hang: true} }
	rig.app.final.run(t.Context())
	<-started
	if jobs := len(rig.replay.paid()); jobs != 1 {
		t.Fatalf("before the event: %d jobs, want 1", jobs)
	}
	// Drain the state reads the pass start itself made.
drainCalls:
	for {
		select {
		case <-docs.calls:
		default:
			break drainCalls
		}
	}

	w := serveEventWire(t, rig.app)
	for _, what := range []string{"metadata", "summary", "messages", "log"} {
		w.changed(t, audioTestID, what)
	}
	// Wait for the handler's stopIfGone re-read (the point where a deletion would cancel).
	select {
	case <-docs.calls:
	case <-time.After(5 * time.Second):
		t.Fatal("the metadata event did not reach stopIfGone's state read")
	}

	if jobs := len(rig.replay.paid()); jobs != 1 {
		t.Fatalf("metadata events started %d transcription jobs, want exactly 1", jobs)
	}
	if _, active := rig.app.final.status(); active != 1 {
		t.Fatalf("the running pass was stopped by a metadata change: active=%d", active)
	}

	// Cleanup: a real deletion through the same wire route ends the hanging pass.
	docs.how.Store(ptrString("deleted"))
	w.changed(t, audioTestID, "metadata")
	done := make(chan error, 1)
	go func() { done <- rig.app.final.drain(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cleanup delete did not end the pass: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup delete did not cancel the running pass")
	}
}

// countingStateDocs counts ReadRecordingState calls and answers every id as a finished hub recording, except the
// live one which is still open. It backs the scan-cost bound.
type countingStateDocs struct {
	fakeRecordingDocs
	mu     sync.Mutex
	reads  int
	calls  chan struct{}
	liveID string
}

func (d *countingStateDocs) ReadRecordingState(_ context.Context, id string) (*docwriter.RecordingState, error) {
	d.mu.Lock()
	d.reads++
	d.mu.Unlock()
	select {
	case d.calls <- struct{}{}:
	default:
	}
	now := time.Now().UTC()
	if id == d.liveID {
		return &docwriter.RecordingState{
			Meta:           &docwriter.Meta{ID: docwriter.RecordID(id), Kind: docwriter.KindMeeting, Complete: false, Updated: now},
			Transcription:  &docwriter.TranscriptionInfo{Mode: "hub", State: "live", End: 60},
			HubTranscribed: true,
		}, nil
	}
	return &docwriter.RecordingState{
		Meta:           &docwriter.Meta{ID: docwriter.RecordID(id), Kind: docwriter.KindMeeting, Complete: true, Updated: now.Add(-time.Hour)},
		Transcription:  &docwriter.TranscriptionInfo{Mode: "hub", State: "final"},
		HubTranscribed: true,
	}, nil
}

func (d *countingStateDocs) readCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reads
}

// countingStore lists n finished recordings plus the live one and counts List calls (each full final scan pages
// through every id).
type countingStore struct {
	fakeListingStore
	mu    sync.Mutex
	lists int
}

func (s *countingStore) List(ctx context.Context, q kbdoc.ListQuery) (kbdoc.ListPage, error) {
	s.mu.Lock()
	s.lists++
	s.mu.Unlock()
	return s.fakeListingStore.List(ctx, q)
}

func (s *countingStore) listCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lists
}

func costFixture(t *testing.T, n int) (*runtimeApp, *countingStateDocs, *countingStore, string) {
	t.Helper()
	liveID := audioTestID
	ids := make([]kbdoc.DomainID, 0, n+1)
	for i := 0; i < n; i++ {
		ids = append(ids, kbdoc.DomainID(fmt.Sprintf("done-%03d", i)))
	}
	ids = append(ids, kbdoc.DomainID(liveID))
	docs := &countingStateDocs{calls: make(chan struct{}, 4096), liveID: liveID}
	store := &countingStore{fakeListingStore: fakeListingStore{ids: ids}}
	app := &runtimeApp{docs: docs, store: store}
	app.final = newFinalCoordinator(app, nil)
	app.background = newBackgroundRunner(nil, nil)
	app.maintenance = newMaintenanceLoop(app, nil)
	// The live recording is sending audio, so stopIfGone's guard admits its one state read.
	app.final.stats[liveID] = &finalStat{running: true}
	return app, docs, store, liveID
}

// A chat/doc/calendar/person change must not touch recording state at all: the event is parsed and dropped before
// any wake or read. This fails on the pre-narrowing build, where every event kicked final and ran a full scan.
func TestNonRecordingEventDoesNotScanRecordings(t *testing.T) {
	app, docs, store, _ := costFixture(t, 200)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.final.start(ctx) // consumes kicks; its startup scan is the baseline
	// Wait for the startup scan to have listed and finished (no pass starts for these states), then reset.
	waitUntilCond(t, func() bool { return store.listCount() >= 1 }, 5*time.Second, "startup scan did not list")
	waitUntilActiveZero(t, app, 5*time.Second)
	drainSignals(docs.calls)
	docs.mu.Lock()
	docs.reads = 0
	docs.mu.Unlock()
	store.mu.Lock()
	store.lists = 0
	store.mu.Unlock()

	w := serveEventWire(t, app)
	for _, kind := range []string{"chat", "doc", "calendar", "person", "project", "event", "topic"} {
		w.changedKind(t, kind, "some-other-id", "messages")
	}
	// A pre-narrowing handler kicks final on the first event and the loop scans within milliseconds. Wait long
	// enough for that to be observable, then assert nothing ran.
	select {
	case <-docs.calls:
		t.Fatalf("a non-recording event triggered a recording state read (total=%d)", docs.readCount())
	case <-time.After(1500 * time.Millisecond):
	}
	if got := docs.readCount(); got != 0 {
		t.Fatalf("non-recording events caused %d state reads, want 0", got)
	}
	if got := store.listCount(); got != 0 {
		t.Fatalf("non-recording events caused %d listing scans, want 0", got)
	}
}

// One ordinary metadata change for the live recording may re-read only that id (the privacy guard); it must not run
// a whole-library final scan over the 200 finished recordings. The coordinator loop is running so a kick-based
// implementation would really perform the scan this bounds.
func TestMetadataEventReadsOnlyTheChangedRecording(t *testing.T) {
	app, docs, store, liveID := costFixture(t, 200)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.final.start(ctx)
	waitUntilCond(t, func() bool { return store.listCount() >= 1 }, 5*time.Second, "startup scan did not list")
	waitUntilActiveZero(t, app, 5*time.Second)
	drainSignals(docs.calls)
	docs.mu.Lock()
	docs.reads = 0
	docs.mu.Unlock()
	store.mu.Lock()
	store.lists = 0
	store.mu.Unlock()

	w := serveEventWire(t, app)
	w.changed(t, liveID, "metadata")

	waitForSignal(t, docs.calls, 5*time.Second, "the metadata event did not re-read the recording")
	// A kick-based scan would list within milliseconds; wait long enough to observe it.
	select {
	case <-docs.calls:
	case <-time.After(500 * time.Millisecond):
	}
	if got := docs.readCount(); got > 2 {
		t.Fatalf("one metadata event caused %d state reads, want at most 2 (the changed id only)", got)
	}
	if got := store.listCount(); got != 0 {
		t.Fatalf("one metadata event ran %d full listing scans, want 0", got)
	}
	// The room keeps its own pace: an event neither makes a look due nor wakes the loop that runs it.
	app.looks.mu.Lock()
	due := len(app.looks.due)
	app.looks.mu.Unlock()
	if due != 0 || len(app.maintenance.wake) != 0 {
		t.Fatalf("one metadata event made %d room looks due and woke maintenance %d times, want 0", due, len(app.maintenance.wake))
	}
}

func waitForSignal(t *testing.T, ch <-chan struct{}, timeout time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(timeout):
		t.Fatal(msg)
	}
}

func waitUntilCond(t *testing.T, cond func() bool, timeout time.Duration, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal(msg)
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-t.Context().Done():
			t.Fatal(msg)
		}
	}
}

func waitUntilActiveZero(t *testing.T, app *runtimeApp, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if _, active := app.final.status(); active == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("startup final scan did not finish")
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-t.Context().Done():
			t.Fatal("context ended while waiting for startup scan")
		}
	}
}

func drainSignals(ch <-chan struct{}) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// Completion must wake the final pass directly from the upload path, independent of the kb.changed event that the
// narrowed handler no longer uses to scan. This guards against moving the wake behind the event route.
func TestCompletedUploadKicksFinalWithoutTheEventScan(t *testing.T) {
	docs := &fakeRecordingDocs{putOut: &docwriter.WriteOutcome{Status: docwriter.StatusStored, Complete: true}}
	var kicked []string
	app := &runtimeApp{docs: docs, finalKick: func(_ context.Context, id string) { kicked = append(kicked, id) }}
	rec := serveMedia(t, docs, app, http.MethodPut, "/"+httpContractID,
		`{"revision":8,"started_at":"2026-01-01T10:00:00Z","kind":"meeting","complete":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("complete PUT = %d %s", rec.Code, rec.Body.String())
	}
	if len(kicked) != 1 || kicked[0] != httpContractID {
		t.Fatalf("completion final kick = %v, want [%s]", kicked, httpContractID)
	}
}

func ptrString(v string) *string { return &v }
