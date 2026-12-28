package main

import (
	"context"
	"errors"
	"math"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

func TestVecServiceConfigureDetachAndNilSafety(t *testing.T) {
	v := newVecService()
	dir := t.TempDir()
	v.configure(dir, semanticOff, "", "")
	if v.index() != nil {
		t.Fatal("semantic off must not open an index")
	}
	v.configure(dir, semanticHash, "", "")
	idx := v.index()
	if idx == nil || idx.emb.ID() != "hash-v1-384" {
		t.Fatalf("hash index = %+v", idx)
	}
	v.configure(dir, semanticHash, "", "")
	if v.index() != idx {
		t.Fatal("re-applying identical settings must keep the same index")
	}

	// An endpoint setting missing a URL or model is incomplete and opens no index.
	v.configure(dir, semanticEndpoint, "   ", "model")
	if v.index() != nil {
		t.Fatal("incomplete endpoint settings must not open an index")
	}
	v.configure(dir, semanticEndpoint, "http://127.0.0.1:1/v1/", " m ")
	ep := v.index()
	if ep == nil {
		t.Fatal("complete endpoint settings must open an index")
	}
	if got := ep.emb.ID(); got != "endpoint|http://127.0.0.1:1/v1|m" {
		t.Fatalf("endpoint embedder ID = %q", got)
	}

	// Detaching clears the service index and blanks the old index's path so a late save cannot write it back.
	v.configure(dir, semanticHash, "", "")
	old := v.index()
	v.detachIndex()
	if v.index() != nil {
		t.Fatal("detachIndex must clear the index")
	}
	if old.path != "" {
		t.Fatalf("detached index path = %q, want empty", old.path)
	}
	v.detachIndex() // idempotent

	// Every method is nil-safe on a nil service.
	var nilSvc *vecService
	nilSvc.reloadIfChanged()
	if nilSvc.index() != nil {
		t.Fatal("nil service index must be nil")
	}
	nilSvc.setPacer(nil)
	if nilSvc.getPacer() != nil {
		t.Fatal("nil service pacer must be nil")
	}
	nilSvc.freshEnough(context.Background(), nil, nil)
	if res := nilSvc.hints(context.Background(), nil, nil, SearchProgram{}, t0, nil); res.enabled || res.hints != nil || res.trace.Op != "" {
		t.Fatalf("nil service hints = %+v", res)
	}
}

func TestVecServiceReadOnlyReloadTracksFileLifecycle(t *testing.T) {
	sessDir := t.TempDir()
	writeSession(t, sessDir, "s1", "/w/a", "database timeout", "retry the database timeout", t0)
	dir := t.TempDir()
	st := &State{SessionDirs: []string{sessDir}}

	writer := newVecService()
	writer.configure(dir, semanticHash, "", "")
	if err := writer.refresh(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	if got := writer.index().stats().Sessions; got != 1 {
		t.Fatalf("writer sessions = %d", got)
	}

	reader := newVecService()
	reader.readOnly = true
	reader.configure(dir, semanticHash, "", "")
	if got := reader.index().stats().Sessions; got != 1 {
		t.Fatalf("reader loaded sessions = %d", got)
	}
	// A read-only service never refreshes in the foreground.
	reader.freshEnough(context.Background(), st, nil)
	reader.mu.Lock()
	lastRefresh := reader.lastRefresh
	reader.mu.Unlock()
	if !lastRefresh.IsZero() {
		t.Fatal("read-only service must not refresh")
	}

	// When the owning process saves a changed index, the reader reloads it on the next check.
	writeSession(t, sessDir, "s2", "/w/a", "websocket reconnect", "backoff", t0.Add(-time.Hour))
	if err := writer.refresh(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	reader.reloadIfChanged()
	if got := reader.index().stats().Sessions; got != 2 {
		t.Fatalf("reader after owner save = %d sessions, want 2", got)
	}
	// A deleted index file is reloaded as an empty index rather than kept stale in memory.
	if err := os.Remove(vectorPath(dir, hashEmbedder{dim: hashDim})); err != nil {
		t.Fatal(err)
	}
	reader.reloadIfChanged()
	if got := reader.index().stats().Sessions; got != 0 {
		t.Fatalf("reader after file removal = %d sessions, want 0", got)
	}
}

func TestVecServiceRefreshHooksOrderingAndDetach(t *testing.T) {
	sessDir := t.TempDir()
	writeSession(t, sessDir, "s1", "/w/a", "database timeout", "retry", t0)
	st := &State{SessionDirs: []string{sessDir}}
	ctx := context.Background()

	v := newVecService()
	v.configure(t.TempDir(), semanticHash, "", "")
	var events []string
	v.afterCommit = func() { events = append(events, "afterCommit") }
	v.beforeLastRefresh = func() { events = append(events, "beforeLastRefresh") }
	if err := v.refresh(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0] != "afterCommit" || events[1] != "beforeLastRefresh" {
		t.Fatalf("refresh hook order = %v", events)
	}
	v.mu.Lock()
	last := v.lastRefresh
	v.mu.Unlock()
	if last.IsZero() {
		t.Fatal("committed refresh must stamp lastRefresh")
	}

	// Detaching during the commit window must not stamp lastRefresh for an index no longer owned.
	v2 := newVecService()
	v2.configure(t.TempDir(), semanticHash, "", "")
	v2.afterCommit = func() { v2.detachIndex() }
	if err := v2.refresh(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	v2.mu.Lock()
	last2 := v2.lastRefresh
	v2.mu.Unlock()
	if v2.index() != nil || !last2.IsZero() {
		t.Fatalf("detached during commit: index=%v lastRefresh=%v", v2.index(), last2)
	}

	// A canceled context before the refresh touches neither memory nor the timestamp, and no hook runs.
	v3 := newVecService()
	v3.configure(t.TempDir(), semanticHash, "", "")
	hookRan := false
	v3.afterCommit = func() { hookRan = true }
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := v3.refresh(cctx, st, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled refresh err = %v", err)
	}
	v3.mu.Lock()
	last3 := v3.lastRefresh
	v3.mu.Unlock()
	if hookRan || !last3.IsZero() || v3.index().stats().Sessions != 0 {
		t.Fatalf("canceled refresh changed state: hook=%v last=%v sessions=%d", hookRan, last3, v3.index().stats().Sessions)
	}

	// With semantic off there is no index and refresh is a no-op.
	off := newVecService()
	off.configure(t.TempDir(), semanticOff, "", "")
	if err := off.refresh(ctx, st, nil); err != nil {
		t.Fatal(err)
	}

	// freshEnough refreshes a stale hash index once and then leaves it alone.
	v4 := newVecService()
	v4.configure(t.TempDir(), semanticHash, "", "")
	v4.freshEnough(ctx, st, nil)
	v4.mu.Lock()
	first := v4.lastRefresh
	v4.mu.Unlock()
	if first.IsZero() || v4.index().stats().Sessions != 1 {
		t.Fatalf("freshEnough did not refresh: last=%v stats=%+v", first, v4.index().stats())
	}
	v4.freshEnough(ctx, st, nil)
	v4.mu.Lock()
	second := v4.lastRefresh
	v4.mu.Unlock()
	if !second.Equal(first) {
		t.Fatalf("freshEnough refreshed a fresh index again: %v -> %v", first, second)
	}

	// An endpoint embedder is only refreshed in the background; freshEnough never contacts it.
	v5 := newVecService()
	v5.configure(t.TempDir(), semanticEndpoint, "http://127.0.0.1:1/v1", "m")
	v5.freshEnough(ctx, st, nil)
	v5.mu.Lock()
	epLast := v5.lastRefresh
	v5.mu.Unlock()
	if !epLast.IsZero() {
		t.Fatal("freshEnough must not refresh an endpoint embedder in the foreground")
	}
}

func TestVecServiceDetachDuringBlockedRefreshIsRaceFree(t *testing.T) {
	sessDir := t.TempDir()
	writeSession(t, sessDir, "s1", "/w/a", "database timeout", "retry", t0)
	st := &State{SessionDirs: []string{sessDir}}
	v := newVecService()
	v.configure(t.TempDir(), semanticHash, "", "")

	oldHook := sessionParseHook
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	finished := make(chan struct{})
	var refreshErr error
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
		}
		sessionParseHook = oldHook
	})
	sessionParseHook = func(context.Context) error {
		enterOnce.Do(func() { close(entered) })
		<-release
		return nil
	}

	go func() {
		defer close(finished)
		refreshErr = v.refresh(context.Background(), st, nil)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh never reached the parse hook")
	}
	v.detachIndex()
	releaseOnce.Do(func() { close(release) })
	select {
	case <-finished:
		if refreshErr != nil {
			t.Fatalf("refresh after detach: %v", refreshErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not finish after detach")
	}
	if v.index() != nil {
		t.Fatal("index was reattached by an in-flight refresh")
	}
	v.mu.Lock()
	last := v.lastRefresh
	v.mu.Unlock()
	if !last.IsZero() {
		t.Fatal("a detached refresh stamped lastRefresh")
	}
}

func TestVecServiceConcurrentHintsRefreshAndConfigure(t *testing.T) {
	sessDir := t.TempDir()
	writeSession(t, sessDir, "s1", "/w/a", "database timeout", "retry the database timeout", t0)
	st := &State{SessionDirs: []string{sessDir}}
	dir := t.TempDir()
	v := newVecService()
	v.configure(dir, semanticHash, "", "")
	if err := v.refresh(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	v.mu.Lock()
	v.lastRefresh = time.Now()
	v.mu.Unlock()
	dir2 := t.TempDir()
	prog := SearchProgram{Steps: []StepSpec{{Op: "scan_sessions", Args: map[string]string{"query": "database timeout"}}}}

	const workers = 6
	start := make(chan struct{})
	ready := sync.WaitGroup{}
	ready.Add(workers)
	errs := make(chan error, workers*2)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ready.Done()
			<-start
			switch i % 3 {
			case 0:
				res := v.hints(context.Background(), st, nil, prog, t0, nil)
				if !res.enabled {
					errs <- errors.New("hints unexpectedly disabled")
					return
				}
				for id, hint := range res.hints[""] {
					if id != "s1" {
						errs <- errors.New("hints returned an unknown session")
						return
					}
					if math.IsNaN(hint.Sim) || hint.Sim < 0 || hint.Sim > 1 {
						errs <- errors.New("hint confidence out of [0,1]")
						return
					}
				}
			case 1:
				if err := v.refreshAt(context.Background(), st, nil, pace{}); err != nil {
					errs <- err
				}
			case 2:
				// Alternate between two data directories so configure really swaps the index under concurrent readers.
				v.configure(dir2, semanticHash, "", "")
				v.configure(dir, semanticHash, "", "")
			}
		}(i)
	}
	ready.Wait()
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	v.configure(dir, semanticHash, "", "")
	if got := v.index().stats().Sessions; got != 1 {
		t.Fatalf("sessions after concurrent work = %d", got)
	}
}

type stubEmbedder struct {
	vecs  [][]float32
	err   error
	bandL float64
	bandH float64
	calls int
}

func (s *stubEmbedder) ID() string { return "stub" }
func (s *stubEmbedder) band() (float64, float64) {
	if s.bandH == 0 {
		return 0.12, 0.55
	}
	return s.bandL, s.bandH
}
func (s *stubEmbedder) Embed(_ context.Context, _ []string) ([][]float32, error) {
	s.calls++
	return s.vecs, s.err
}

func TestSemanticHintsFilterMappingAndEmbedderFailures(t *testing.T) {
	now := t0
	prog := SearchProgram{Steps: []StepSpec{
		{Op: "scan_sessions", Args: map[string]string{"query": "   "}},
		{Op: "scan_sessions", Args: map[string]string{"query": "ignored", "mode": modeLexical}},
		{Op: "scan_sessions", Args: map[string]string{
			"query": "Alpha Beta", "machine": " m1 ", "project": "Proj", "harness": "Claude",
			"model": "Opus", "since": "7d", "scope": "errors",
		}},
	}}
	query, f, ok := semanticQuery(prog, now)
	if !ok || query != "alpha beta" {
		t.Fatalf("semanticQuery = %q, ok=%v", query, ok)
	}
	if f.machine != "m1" || f.project != "proj" || f.harness != "claude" || f.model != "opus" || !f.errorsOnly {
		t.Fatalf("semanticQuery filter = %+v", f)
	}
	if !f.since.Equal(now.Add(-7 * 24 * time.Hour)) {
		t.Fatalf("semanticQuery since = %v", f.since)
	}
	if _, _, ok := semanticQuery(SearchProgram{Steps: []StepSpec{{Op: "scan_sessions", Args: map[string]string{"query": "x", "mode": modeLexical}}}}, now); ok {
		t.Fatal("a lexical-only program has no semantic query")
	}

	base := &vecSession{Machine: "m1", SessionID: "s1", Project: "MyProj", CWD: "/work/myproj", Harness: "claude-code", Model: "opus-5", UpdatedAt: now, ErrorCount: 1}
	nm := func(string) string { return "" }
	checks := []struct {
		name string
		f    vecFilter
		want bool
	}{
		{"empty filter", vecFilter{}, true},
		{"project match", vecFilter{project: "myproj"}, true},
		{"project mismatch", vecFilter{project: "other"}, false},
		{"project key match", vecFilter{projectKey: projectKey("MyProj")}, true},
		{"project key mismatch", vecFilter{projectKey: "nope"}, false},
		{"harness match", vecFilter{harness: "claude"}, true},
		{"harness mismatch", vecFilter{harness: "codex"}, false},
		{"model match", vecFilter{model: "opus"}, true},
		{"model mismatch", vecFilter{model: "sonnet"}, false},
		{"since before", vecFilter{since: now.Add(-time.Hour)}, true},
		{"since after", vecFilter{since: now.Add(time.Hour)}, false},
		{"errors only", vecFilter{errorsOnly: true}, true},
		{"machine match", vecFilter{machine: "m1"}, true},
		{"machine mismatch", vecFilter{machine: "m2"}, false},
	}
	for _, tc := range checks {
		if got := tc.f.allows(base, nm); got != tc.want {
			t.Fatalf("allows %s = %v, want %v", tc.name, got, tc.want)
		}
	}
	noErr := *base
	noErr.ErrorCount = 0
	if (vecFilter{errorsOnly: true}).allows(&noErr, nm) {
		t.Fatal("errors-only filter kept a session without errors")
	}

	// A failing embedder degrades to keyword search with a trace note.
	v := openVectorIndex("", &stubEmbedder{err: errors.New("boom")})
	res := v.semanticHints(context.Background(), prog, now, nm, nil)
	if !res.enabled || res.hints != nil || res.trace.Op != "vector_search" || !strings.Contains(res.trace.Note, "查询向量化失败") || !strings.Contains(res.trace.Note, "boom") {
		t.Fatalf("embedder failure result = %+v", res)
	}
	// Empty, non-finite and wrong-count query vectors are rejected the same way.
	for _, vecs := range [][][]float32{
		{{}},
		{{float32(math.NaN())}},
		{{float32(math.Inf(1))}},
		{{1, 0}, {0, 1}},
	} {
		vb := openVectorIndex("", &stubEmbedder{vecs: vecs})
		r := vb.semanticHints(context.Background(), prog, now, nm, nil)
		if !r.enabled || r.hints != nil || !strings.Contains(r.trace.Note, "查询向量化失败") {
			t.Fatalf("invalid query vector %v: %+v", vecs, r)
		}
	}

	// A valid query vector produces a clamped hint with the best matching line.
	emb := &stubEmbedder{vecs: [][]float32{{1}}}
	idx := &vectorIndex{emb: emb, sessions: map[string]*vecSession{
		vecKey("", "s1"): {Machine: "", SessionID: "s1", Chunks: []vecChunk{{Hash: 1, Line: 7, Vec: []int8{127}, Inv: 1.0 / 127.0}}},
	}}
	plain := SearchProgram{Steps: []StepSpec{{Op: "scan_sessions", Args: map[string]string{"query": "alpha beta"}}}}
	hitRes := idx.semanticHints(context.Background(), plain, now, nm, nil)
	if !hitRes.enabled || hitRes.trace.OutputCount != 1 || hitRes.hints[""]["s1"].Sim != 1 || hitRes.hints[""]["s1"].Line != 7 {
		t.Fatalf("valid semantic hints = %+v", hitRes)
	}
	// No query at all disables the vector stage entirely.
	if r := idx.semanticHints(context.Background(), SearchProgram{}, now, nm, nil); r.enabled || r.hints != nil {
		t.Fatalf("query-less program ran the vector stage: %+v", r)
	}

	// apply prepends and renumbers the trace only when enabled, and marks semantic hits.
	out := &ExecutionResult{StepTraces: []StepTrace{{Op: "scan_sessions", Index: 1}}}
	r := semanticResult{enabled: true, trace: StepTrace{Op: "vector_search"}, hints: map[string]map[string]semHint{"": {"s1": {SessionID: "s1", Sim: 1}}}}
	if got := r.apply(out); got != out || len(out.StepTraces) != 2 || out.StepTraces[0].Op != "vector_search" ||
		out.StepTraces[0].Index != 1 || out.StepTraces[1].Index != 2 || !out.Semantic {
		t.Fatalf("apply enabled = %+v", out)
	}
	noHints := &ExecutionResult{StepTraces: []StepTrace{{Op: "scan_sessions"}}}
	r2 := semanticResult{enabled: true, trace: StepTrace{Op: "vector_search"}}
	r2.apply(noHints)
	if noHints.Semantic || len(noHints.StepTraces) != 2 {
		t.Fatalf("apply without hints = %+v", noHints)
	}
	unchanged := &ExecutionResult{StepTraces: []StepTrace{{Op: "scan_sessions"}}}
	semanticResult{}.apply(unchanged)
	if len(unchanged.StepTraces) != 1 || unchanged.Semantic {
		t.Fatalf("disabled apply changed the result: %+v", unchanged)
	}
	empty := semanticResult{enabled: true}
	if empty.apply(nil) != nil {
		t.Fatal("apply(nil) must stay nil")
	}
}

func TestVecServiceRunLoopStopsAndHandlesPacing(t *testing.T) {
	// L0 with no state: the loop runs a pass and then returns when stop closes.
	v := newVecService()
	first := make(chan time.Time, 1)
	every := make(chan time.Time)
	stop := make(chan struct{})
	var stopOnce sync.Once
	closeStop := func() { stopOnce.Do(func() { close(stop) }) }
	t.Cleanup(closeStop)
	called := make(chan struct{})
	var once sync.Once
	done := make(chan struct{})
	go func() {
		defer close(done)
		v.runLoop(context.Background(), stop, first, every, func() *State {
			once.Do(func() { close(called) })
			return nil
		}, nil, nil)
	}()
	first <- t0
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("runLoop never ran its first pass")
	}
	closeStop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runLoop did not stop")
	}

	// An L2 grade skips the pass entirely.
	hub := &fakePressureHub{answers: []ext.Pressure{{Tier: ext.PressureL2, RetryAfterMS: 5000}}}
	pacer := newHostPacer(hub)
	pacer.Now = func() time.Time { return t0 }
	pacer.Sleep = func(context.Context, time.Duration) error { return nil }
	gotPace := make(chan pace, 1)
	pacer.AfterDecide = func(pc pace) {
		select {
		case gotPace <- pc:
		default:
		}
	}
	first2 := make(chan time.Time, 1)
	stop2 := make(chan struct{})
	var stop2Once sync.Once
	closeStop2 := func() { stop2Once.Do(func() { close(stop2) }) }
	t.Cleanup(closeStop2)
	done2 := make(chan struct{})
	stCalls := 0
	go func() {
		defer close(done2)
		v.runLoop(context.Background(), stop2, first2, make(chan time.Time), func() *State {
			stCalls++
			return nil
		}, nil, pacer)
	}()
	first2 <- t0
	select {
	case pc := <-gotPace:
		if !pc.Skip || pc.Tier != ext.PressureL2 {
			t.Fatalf("L2 pace = %+v", pc)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runLoop never decided a pace")
	}
	closeStop2()
	select {
	case <-done2:
	case <-time.After(5 * time.Second):
		t.Fatal("runLoop did not stop after L2")
	}
	if stCalls != 0 {
		t.Fatalf("L2 skipped pass still loaded state %d times", stCalls)
	}

	// A canceled context stops runLoop without needing stop.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done3 := make(chan struct{})
	go func() {
		defer close(done3)
		v.runLoop(ctx, make(chan struct{}), make(chan time.Time), make(chan time.Time), func() *State { return nil }, nil, nil)
	}()
	select {
	case <-done3:
	case <-time.After(5 * time.Second):
		t.Fatal("runLoop ignored a canceled context")
	}

	// loop returns once stop closes and leaves no goroutine behind waiting on stop.
	v2 := newVecService()
	v2.configure(t.TempDir(), semanticOff, "", "")
	loopStop := make(chan struct{})
	var loopStopOnce sync.Once
	closeLoopStop := func() { loopStopOnce.Do(func() { close(loopStop) }) }
	t.Cleanup(closeLoopStop)
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		v2.loop(loopStop, func() *State { return nil }, nil)
	}()
	closeLoopStop()
	select {
	case <-loopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("loop did not return after stop")
	}
}
