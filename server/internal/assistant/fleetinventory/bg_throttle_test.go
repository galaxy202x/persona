package fleetinventory

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBGThrottleEnvKillSwitch(t *testing.T) {
	t.Setenv(EnvDirectionTreeBGThrottle, "")
	if !BGThrottleEnabled() {
		t.Fatal("throttle should be enabled by default")
	}
	bg := BackgroundDeletionContext(context.Background())
	if got := db.PoolRoleFromContext(bg); got != db.PoolBackground {
		t.Fatalf("BackgroundDeletionContext pool role = %q, want %q", got, db.PoolBackground)
	}
	if got := DeletionCacheTTL(bg, 2*time.Second); got != bgDeletionCacheTTL {
		t.Fatalf("DeletionCacheTTL(bg) = %v, want %v", got, bgDeletionCacheTTL)
	}
	if got := DirectionTreeMaxBuilds(bg, 2); got != 1 {
		t.Fatalf("DirectionTreeMaxBuilds(bg, 2) = %d, want 1", got)
	}
	// Explicit foreground context keeps foreground pool, base TTL, and full retry budget.
	fg := context.WithValue(context.Background(), struct{}{}, "http-req")
	if got := db.PoolRoleFromContext(DeletionReadContext(fg)); got != (db.PoolRole{}) {
		t.Fatalf("foreground DeletionReadContext changed pool role to %q", got)
	}
	if got := DeletionCacheTTL(fg, 2*time.Second); got != 2*time.Second {
		t.Fatalf("foreground DeletionCacheTTL = %v, want 2s", got)
	}
	if got := DirectionTreeMaxBuilds(fg, 2); got != 2 {
		t.Fatalf("foreground DirectionTreeMaxBuilds = %d, want 2", got)
	}

	for _, off := range []string{"0", "false", "FALSE", "off", "no"} {
		t.Setenv(EnvDirectionTreeBGThrottle, off)
		if BGThrottleEnabled() {
			t.Fatalf("env=%q should disable throttle", off)
		}
		ctx := BackgroundDeletionContext(context.Background())
		if got := db.PoolRoleFromContext(ctx); got != (db.PoolRole{}) {
			t.Fatalf("env=%q still tagged pool role %q", off, got)
		}
		if got := DeletionCacheTTL(ctx, 2*time.Second); got != 2*time.Second {
			t.Fatalf("env=%q altered TTL to %v", off, got)
		}
		if got := DirectionTreeMaxBuilds(db.Background(context.Background()), 2); got != 2 {
			t.Fatalf("env=%q capped max builds to %d", off, got)
		}
		if _, ok := CachedDeletedByOrigin(context.Background(), func(context.Context) (map[string]string, error) {
			return map[string]string{"a": "b"}, nil
		}, "box", []string{"a"}, nil, func(m map[string]string, _, id string) (string, bool) {
			v, ok := m[id]
			return v, ok
		}); ok {
			t.Fatalf("env=%q still used cached deletion lookup", off)
		}
	}
}

func TestDirectionTreeGateAdaptiveBackoffAndPressure(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	enabled := true
	g := NewDirectionTreeGate(func() time.Time { return now }, func() bool { return enabled })

	// Idle rebuild keeps base 1s.
	if got := g.NextDelay(time.Second, false); got != time.Second {
		t.Fatalf("idle delay = %v, want 1s", got)
	}
	g.MarkSyncDone()

	// Sustained burst steps through 2s -> 3s -> 4s -> 8s -> 15s.
	want := []time.Duration{2 * time.Second, 3 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second, 15 * time.Second}
	for i, w := range want {
		now = now.Add(time.Second)
		if got := g.NextDelay(time.Second, false); got != w {
			t.Fatalf("burst step %d delay = %v, want %v", i, got, w)
		}
		g.MarkSyncDone()
	}

	// Quiet window resets back to base 1s.
	now = now.Add(treeBurstQuietWindow)
	if got := g.NextDelay(time.Second, false); got != time.Second {
		t.Fatalf("post-quiet delay = %v, want 1s", got)
	}

	// Pressure jumps immediately to >= 8s, and caps total deferral at 15s.
	if got := g.NextDelay(time.Second, true); got != treePressureFloorDelay {
		t.Fatalf("pressured idle delay = %v, want %v", got, treePressureFloorDelay)
	}
	now = now.Add(12 * time.Second)
	if got := g.NextDelay(time.Second, true); got != 3*time.Second {
		t.Fatalf("bounded deferral remaining = %v, want 3s", got)
	}

	// Kill switch disables backoff immediately.
	enabled = false
	if got := g.NextDelay(time.Second, true); got != time.Second {
		t.Fatalf("disabled gate delay = %v, want 1s", got)
	}
}

func TestPoolAndHostPressureSignals(t *testing.T) {
	calm := db.PoolStatsReport{Pools: []db.PoolStat{
		{Role: db.PoolForeground.String(), MaxConns: 12, Acquired: 4, Waiting: 0},
		{Role: db.PoolBackground.String(), MaxConns: 6, Acquired: 2, Waiting: 0},
	}}
	if PoolReportPressured(calm) {
		t.Fatal("calm pool report flagged as pressured")
	}
	bgWait := db.PoolStatsReport{Pools: []db.PoolStat{
		{Role: db.PoolBackground.String(), MaxConns: 6, Acquired: 4, Waiting: 1},
	}}
	if !PoolReportPressured(bgWait) {
		t.Fatal("background pool waiter should trigger pressure backoff")
	}
	fgHot := db.PoolStatsReport{Pools: []db.PoolStat{
		{Role: db.PoolForeground.String(), MaxConns: 12, Acquired: 9, Waiting: 0},
	}}
	if !PoolReportPressured(fgHot) {
		t.Fatal("75% foreground pool utilization should trigger pressure backoff")
	}

	dir := t.TempDir()
	loadFile := filepath.Join(dir, "loadavg")
	ioFile := filepath.Join(dir, "io")
	if err := os.WriteFile(loadFile, []byte("1.20 1.00 0.90 1/200 123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ioFile, []byte("some avg10=1.00 avg60=0.50 avg300=0.20 total=0\nfull avg10=0.50 avg60=0.20 avg300=0.10 total=0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if readHostPressureFiles(loadFile, ioFile, 4) {
		t.Fatal("calm host files reported pressure")
	}
	if err := os.WriteFile(ioFile, []byte("full avg10=6.50 avg60=1.00 avg300=0.50 total=0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !readHostPressureFiles(loadFile, ioFile, 4) {
		t.Fatal("io full avg10 >= 5.0 should trigger pressure")
	}
}

func TestSessionPublishGateCoalescingAndImmediateEdges(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	enabled := true
	var pendingFire func()
	var pendingDelay time.Duration
	g := NewSessionPublishGate(
		func() time.Time { return now },
		func() bool { return enabled },
		func(d time.Duration, fn func()) *time.Timer {
			pendingDelay = d
			pendingFire = fn
			return time.NewTimer(time.Hour)
		},
	)
	defer g.Stop()

	var published atomic.Int32
	pub := func() { published.Add(1) }

	// First node list publishes immediately.
	d1 := DigestSessionMap(map[string]string{"s1": "working"}, 100, 1, 1, 0, 0, func(b *DigestBuilder, id, st string) {
		b.AddSession(id, st, "codex", "", "chunk-1", 0)
	})
	g.NoteArrival("box")
	g.Schedule("box", d1, true, false, context.Background(), pub)
	if published.Load() != 1 {
		t.Fatalf("first publish = %d, want 1", published.Load())
	}

	// 50 streaming ticks while working share the exact same digest and coalesce into 1 trailing timer.
	for i := range 50 {
		now = now.Add(20 * time.Millisecond)
		dTick := DigestSessionMap(map[string]string{"s1": "working"}, 100, 1, 1, 0, 0, func(b *DigestBuilder, id, st string) {
			b.AddSession(id, st, "codex", "", "chunk-"+string(rune('a'+i%26)), 0)
		})
		if dTick != d1 {
			t.Fatalf("working lastText change altered structural digest")
		}
		g.NoteArrival("box")
		g.Schedule("box", dTick, true, false, context.Background(), pub)
	}
	if published.Load() != 1 {
		t.Fatalf("streaming ticks should coalesce, got %d publishes", published.Load())
	}
	if pendingFire == nil || pendingDelay <= 0 {
		t.Fatalf("expected trailing timer armed, delay=%v", pendingDelay)
	}

	// Adding a new session or new task (todosGen bump) publishes IMMEDIATELY inside the coalesce window.
	dNewSession := DigestSessionMap(map[string]string{"s1": "working", "s2": "working"}, 100, 1, 2, 0, 0, func(b *DigestBuilder, id, st string) {
		b.AddSession(id, st, "codex", "", "hi", 0)
	})
	g.NoteArrival("box")
	g.Schedule("box", dNewSession, true, false, context.Background(), pub)
	if published.Load() != 2 {
		t.Fatalf("new session/task should publish immediately, got %d", published.Load())
	}

	// Status edge (working -> done) publishes IMMEDIATELY.
	dDone := DigestSessionMap(map[string]string{"s1": "done", "s2": "working"}, 100, 1, 2, 0, 0, func(b *DigestBuilder, id, st string) {
		b.AddSession(id, st, "codex", "", "final answer", 0)
	})
	g.NoteArrival("box")
	g.Schedule("box", dDone, true, false, context.Background(), pub)
	if published.Load() != 3 {
		t.Fatalf("status edge should publish immediately, got %d", published.Load())
	}

	// Explicit non-node call (e.g., conversation delete) publishes IMMEDIATELY even with identical digest.
	g.Schedule("box", dDone, true, false, context.Background(), pub)
	if published.Load() != 4 {
		t.Fatalf("explicit sessionsChanged should publish immediately, got %d", published.Load())
	}

	// Trailing timer fires once when streaming window completes.
	now = now.Add(100 * time.Millisecond)
	g.NoteArrival("box")
	g.Schedule("box", dDone, true, false, context.Background(), pub)
	if published.Load() != 4 {
		t.Fatalf("expected deferred publish, got %d", published.Load())
	}
	now = now.Add(sessionPublishCoalesce)
	pendingFire()
	if published.Load() != 5 {
		t.Fatalf("trailing timer did not flush publish, got %d", published.Load())
	}
}

func TestCachedDeletedByOriginWriteThrough(t *testing.T) {
	t.Setenv(EnvDirectionTreeBGThrottle, "")
	ledger := map[string]string{
		"studio/conv-gone": "qa-notes",
		"server/conv-gone": "wrong-space",
	}
	lookup := func(m map[string]string, machine, id string) (string, bool) {
		v, ok := m[machine+"/"+id]
		return v, ok
	}
	got, ok := CachedDeletedByOrigin(
		context.Background(),
		func(context.Context) (map[string]string, error) { return ledger, nil },
		"server",
		[]string{"conv-gone", "conv-live"},
		map[string]string{"conv-gone": "studio"},
		lookup,
	)
	if !ok || got["conv-gone"] != "qa-notes" || len(got) != 1 {
		t.Fatalf("origin lookup = %v (ok=%v), want conv-gone->qa-notes", got, ok)
	}

	// Write-through addition is visible immediately on the next read.
	ledger["server/conv-live"] = "health"
	got2, ok := CachedDeletedByOrigin(
		context.Background(),
		func(context.Context) (map[string]string, error) { return ledger, nil },
		"server",
		[]string{"conv-gone", "conv-live"},
		map[string]string{"conv-gone": "studio"},
		lookup,
	)
	if !ok || got2["conv-live"] != "health" {
		t.Fatalf("write-through tombstone missing: %v (ok=%v)", got2, ok)
	}
}

func TestTreeSessionsChangedSuppressesStreamingTicks(t *testing.T) {
	t.Setenv(EnvDirectionTreeBGThrottle, "")
	key := &sync.Mutex{}
	defer ResetBGThrottle(key, nil)

	t0 := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	base := []proto.Session{{
		MachineID: "box", SessionID: "s1", State: proto.StateWorking, Status: proto.StatusWorking,
		Title: "Task 1", Rev: 1, LastText: "chunk 1", UpdatedAt: t0, ContextTokens: 1000,
	}}
	if !TreeSessionsChanged(key, "box", base) {
		t.Fatal("first snapshot should report changed")
	}
	streaming := append([]proto.Session(nil), base...)
	streaming[0].Rev = 2
	streaming[0].LastText = "chunk 2"
	streaming[0].UpdatedAt = t0.Add(time.Second)
	streaming[0].ContextTokens = 2500
	if TreeSessionsChanged(key, "box", streaming) {
		t.Fatal("streaming-only tick should not invalidate direction tree")
	}
	withNew := append(append([]proto.Session(nil), streaming...), proto.Session{
		MachineID: "box", SessionID: "s2", State: proto.StateWorking, Status: proto.StatusWorking, Title: "New",
	})
	if !TreeSessionsChanged(key, "box", withNew) {
		t.Fatal("new session must invalidate direction tree")
	}

	// Regression 1: idle/stuck agent quick turn (idle -> idle with only UpdatedAt advancing) must invalidate immediately.
	idleT0 := []proto.Session{{
		MachineID: "box", SessionID: "s-idle", State: proto.StateIdle, Status: proto.StatusDone,
		Title: "Idle worker", LastText: "turn 1", UpdatedAt: t0,
	}}
	if !TreeSessionsChanged(key, "box", idleT0) {
		t.Fatal("initial idle snapshot should report changed")
	}
	idleQuickTurn := append([]proto.Session(nil), idleT0...)
	idleQuickTurn[0].LastText = "turn 2"
	idleQuickTurn[0].UpdatedAt = t0.Add(2 * time.Second)
	if !TreeSessionsChanged(key, "box", idleQuickTurn) {
		t.Fatal("idle->idle quick turn advancing UpdatedAt must invalidate direction tree immediately")
	}

	// Regression 2: subagent add, running->stopped, replace, and removal must invalidate immediately.
	withSubagent := append([]proto.Session(nil), withNew...)
	withSubagent[0].Subagents = []proto.Subagent{{ID: "child-1", Description: "first", Running: true}}
	if !TreeSessionsChanged(key, "box", withSubagent) {
		t.Fatal("adding a running subagent must invalidate direction tree")
	}
	withSubagentStopped := append([]proto.Session(nil), withNew...)
	withSubagentStopped[0].Subagents = []proto.Subagent{{ID: "child-1", Description: "first", Running: false}}
	if !TreeSessionsChanged(key, "box", withSubagentStopped) {
		t.Fatal("subagent running->stopped transition must invalidate direction tree")
	}
	withSubagentReplaced := append([]proto.Session(nil), withNew...)
	withSubagentReplaced[0].Subagents = []proto.Subagent{{ID: "child-2", Description: "second", Running: false}}
	if !TreeSessionsChanged(key, "box", withSubagentReplaced) {
		t.Fatal("replacing a subagent must invalidate direction tree")
	}
	withSubagentRemoved := append([]proto.Session(nil), withNew...)
	withSubagentRemoved[0].Subagents = nil
	if !TreeSessionsChanged(key, "box", withSubagentRemoved) {
		t.Fatal("removing subagents must invalidate direction tree")
	}

	// Work state fields (including fields added on main like Deferred/Wait/Phase) must invalidate immediately.
	withWork := append([]proto.Session(nil), withSubagentRemoved...)
	withWork[0].Work = &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Wait: "approve"}
	if !TreeSessionsChanged(key, "box", withWork) {
		t.Fatal("attaching WorkState must invalidate direction tree")
	}
	withWorkChanged := append([]proto.Session(nil), withSubagentRemoved...)
	withWorkChanged[0].Work = &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Wait: "approve-2"}
	if !TreeSessionsChanged(key, "box", withWorkChanged) {
		t.Fatal("updating WorkState fields must invalidate direction tree")
	}

	t.Setenv(EnvDirectionTreeBGThrottle, "0")
	if !TreeSessionsChanged(key, "box", withWorkChanged) {
		t.Fatal("kill switch must bypass TreeSessionsChanged filter")
	}
}

func TestDirectionTreeHighPriorityBypassesStreamingStormBackoff(t *testing.T) {
	t.Setenv(EnvDirectionTreeBGThrottle, "")
	key := &sync.Mutex{}
	defer ResetBGThrottle(key, nil)

	// Drive the session-only burst backoff all the way up to 15s.
	g := directionTreeGateFor(key)
	now := time.Now()
	g.now = func() time.Time { return now }
	for range 6 {
		_ = g.NextDelay(time.Second, true)
		g.MarkSyncDone()
	}
	if d := g.NextDelay(time.Second, true); d != 15*time.Second {
		t.Fatalf("expected 15s backoff under streaming storm, got %v", d)
	}

	for range 100 {
		PrepareDirectionTreeSoonLocked(key, time.Second, nil, true, false)
	}
	if d := g.NextDelay(time.Second, false); d != 15*time.Second {
		t.Fatalf("routine notifications reset backoff to %v", d)
	}

	// Arm a real 15s timer (as if a session storm just scheduled a long-backoff rebuild).
	var mu sync.Mutex
	var timer *time.Timer
	var runs sync.WaitGroup
	fired := make(chan time.Time, 1)
	mu.Lock()
	armed := true
	ArmDirectionTreeTimer(key, 150*time.Millisecond, nil, context.Background(), nil, &runs,
		func(tm *time.Timer) { timer = tm },
		func() { mu.Lock(); timer = nil; mu.Unlock() },
		func(ctx context.Context) {
			fired <- time.Now()
		},
	)
	// Simulate a high-priority business trigger (todo mutation / conversation delete / due-wake)
	// arriving while the 15s session timer is already armed.
	start := time.Now()
	PrepareDirectionTreeSoonLocked(key, 150*time.Millisecond, &timer, armed, true)
	mu.Unlock()

	select {
	case at := <-fired:
		if elapsed := at.Sub(start); elapsed > 2*time.Second {
			t.Fatalf("high-priority trigger waited %v (> 2s) behind streaming storm backoff", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("high-priority trigger did not shorten armed 15s streaming timer within 2s")
	}
	runs.Wait()

	// Next high-priority call before MarkSyncDone also stays at base even under pressure.
	if got := g.NextDelay(time.Second, true); got != time.Second {
		t.Fatalf("high-priority delay under pressure = %v, want 1s", got)
	}
	// Session trigger after MarkSyncDone starts fresh at 1s and then backs off again.
	g.MarkSyncDone()
	PrepareDirectionTreeSoonLocked(key, time.Second, nil, false, false)
	if got := g.NextDelay(time.Second, false); got != time.Second {
		t.Fatalf("first session trigger after priority sync = %v, want 1s", got)
	}
}

type countingPoolStore struct {
	calls atomic.Int32
	rep   db.PoolStatsReport
}

func (c *countingPoolStore) PoolStats() db.PoolStatsReport {
	c.calls.Add(1)
	return c.rep
}

func TestPressureCacheAvoidsPerEventPoolStatsCalls(t *testing.T) {
	t.Setenv(EnvDirectionTreeBGThrottle, "")
	cs := &countingPoolStore{
		rep: db.PoolStatsReport{Pools: []db.PoolStat{
			{Role: db.PoolForeground.String(), MaxConns: 12, Acquired: 10, Waiting: 1},
		}},
	}
	var cache pressureCache
	for range 20 {
		if !cache.sample(cs) {
			t.Fatal("expected pressured report")
		}
	}
	if got := cs.calls.Load(); got != 1 {
		t.Fatalf("PoolStats called %d times within 1s window, want 1", got)
	}
	t.Setenv(EnvDirectionTreeBGThrottle, "0")
	if StorePressure(cs) {
		t.Fatal("kill switch should short-circuit StorePressure to false")
	}
}

func TestPromoteDirectionTreeLockedDoesNotDoubleFireAfterFunc(t *testing.T) {
	t.Setenv(EnvDirectionTreeBGThrottle, "")
	key := &sync.Mutex{}
	defer ResetBGThrottle(key, nil)

	// Record a long armedDelay so PromoteDirectionTreeLocked takes the shorten branch.
	g := directionTreeGateFor(key)
	g.mu.Lock()
	g.armedDelay = 15 * time.Second
	g.mu.Unlock()

	var mu sync.Mutex
	var timer *time.Timer
	var runs sync.WaitGroup
	var calls atomic.Int32
	entered := make(chan struct{}, 2)

	mu.Lock()
	runs.Add(1)
	timer = time.AfterFunc(10*time.Millisecond, func() {
		defer runs.Done()
		entered <- struct{}{}
		// Mirrors clearTimer waiting on b.mu while PromoteDirectionTreeLocked holds it.
		mu.Lock()
		timer = nil
		mu.Unlock()
		calls.Add(1)
	})

	// Hold mu until the timer callback has already started and is blocked waiting on mu.
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		mu.Unlock()
		t.Fatal("AfterFunc callback did not start within 2s")
	}

	// Promote while holding mu: Stop() returns false so Reset() must NOT re-arm the fired AfterFunc.
	PromoteDirectionTreeLocked(key, 5*time.Millisecond, &timer, true)
	mu.Unlock()

	runs.Wait()
	// Confirm no erroneously reset timer fires a second time (which would also panic WaitGroup).
	select {
	case <-entered:
		t.Fatal("AfterFunc callback fired a second time after Stop() returned false")
	case <-time.After(50 * time.Millisecond):
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("AfterFunc callback ran %d times, want strictly 1", got)
	}
}
