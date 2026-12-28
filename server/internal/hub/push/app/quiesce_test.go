package app_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/push/app"
	"pgregory.net/rapid"
)

type testHeldKey struct{}

type fakeQuiescer struct {
	mu       sync.Mutex
	paused   bool
	inflight int
}

func (q *fakeQuiescer) gate() app.WriteGate {
	return app.NewWriteGate(
		func(ctx context.Context) bool {
			if ctx == nil {
				return false
			}
			v, _ := ctx.Value(testHeldKey{}).(bool)
			return v
		},
		func(onPaused func()) bool {
			q.mu.Lock()
			defer q.mu.Unlock()
			if q.paused {
				if onPaused != nil {
					onPaused()
				}
				return false
			}
			q.inflight++
			return true
		},
		func() {
			q.mu.Lock()
			q.inflight--
			q.mu.Unlock()
		},
	)
}

func (q *fakeQuiescer) pause() {
	q.mu.Lock()
	q.paused = true
	q.mu.Unlock()
}

func (q *fakeQuiescer) resume() {
	q.mu.Lock()
	q.paused = false
	q.mu.Unlock()
}

func TestWriteGateAdmitsHeldContextAndDefersWhenPaused(t *testing.T) {
	var zero app.WriteGate
	if rel, ok := zero.Acquire(context.Background()); !ok || rel == nil {
		t.Fatal("zero WriteGate must admit writes")
	} else {
		rel()
	}

	var q fakeQuiescer
	g := q.gate()
	q.pause()

	deferred := false
	if _, ok := g.AcquireOrDefer(context.Background(), func() { deferred = true }); ok || !deferred {
		t.Fatalf("paused AcquireOrDefer: ok=%v deferred=%v, want false/true", ok, deferred)
	}

	heldCtx := context.WithValue(context.Background(), testHeldKey{}, true)
	deferred = false
	rel, ok := g.AcquireOrDefer(heldCtx, func() { deferred = true })
	if !ok || deferred {
		t.Fatalf("held context must bypass pause without deferring: ok=%v deferred=%v", ok, deferred)
	}
	rel()
	if q.inflight != 0 {
		t.Fatalf("held context touched inflight=%d", q.inflight)
	}

	q.resume()
	rel, ok = g.Acquire(context.Background())
	if !ok || q.inflight != 1 {
		t.Fatalf("resumed Acquire: ok=%v inflight=%d", ok, q.inflight)
	}
	rel()
	if q.inflight != 0 {
		t.Fatalf("release did not decrement inflight=%d", q.inflight)
	}
}

func TestEpochFenceRejectsStaleGeneration(t *testing.T) {
	var f app.EpochFence
	initial := f.Current("dev1")
	if !f.Matches("dev1", initial) {
		t.Fatal("initial epoch must match before any mutation")
	}
	gen1 := f.Advance("dev1")
	if f.Matches("dev1", initial) || !f.Matches("dev1", gen1) {
		t.Fatalf("after first advance: gen1=%d", gen1)
	}
	gen2 := f.Advance("dev1")
	if f.Matches("dev1", gen1) || !f.Matches("dev1", gen2) {
		t.Fatalf("after second advance: gen2=%d", gen2)
	}
	if !f.Matches("other", 0) {
		t.Fatal("unrelated device epoch changed")
	}

	var forgets app.PendingForgets[string]
	forgets.AddIfCurrent(&f, "dev1", app.NewDeferredForget("stale", gen1))
	forgets.AddIfCurrent(&f, "dev1", app.NewDeferredForget("current", gen2))
	forgets.AddIfCurrent(&f, "other", app.NewDeferredForget("other-target", 0))
	forgets.Prune(func(s string) bool { return s == "other-target" })
	got := forgets.Take()
	if len(got) != 1 || got[0].Target() != "current" || got[0].Epoch() != gen2 {
		t.Fatalf("forgets = %+v, want [current@%d]", got, gen2)
	}
	if len(forgets.Take()) != 0 {
		t.Fatal("Take did not drain pending forgets")
	}
}

func TestDeferredHoldsOrdersFIFOAndInvalidatesRevokedDevice(t *testing.T) {
	var q fakeQuiescer
	g := q.gate()
	var holds app.DeferredHolds

	t0 := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	q.pause()
	holds.ApplyOrDefer(context.Background(), g, "revoked", t0, 8*time.Hour, func(context.Context, string, time.Time, time.Duration) {
		t.Error("apply ran while paused")
	})
	holds.ApplyOrDefer(context.Background(), g, "kept", t0, 8*time.Hour, func(context.Context, string, time.Time, time.Duration) {
		t.Error("apply ran while paused")
	})
	if holds.RunClaim(g, nil, func() { t.Error("claim ran while paused") }) {
		t.Fatal("RunClaim succeeded while paused")
	}

	// Revoke "revoked" before resume; its deferred hold must be dropped.
	holds.Invalidate("revoked")

	var mu sync.Mutex
	var events []string
	apply := func(_ context.Context, device string, _ time.Time, d time.Duration) {
		mu.Lock()
		events = append(events, device+":"+d.String())
		mu.Unlock()
	}

	q.resume()
	// A newer lift arriving before Resume runs must still drain "kept"'s older hold first.
	holds.ApplyOrDefer(context.Background(), g, "kept", t0.Add(time.Minute), 10*time.Minute, apply)
	repaired := false
	holds.Resume(g, apply, func() {
		mu.Lock()
		events = append(events, "repair")
		repaired = true
		mu.Unlock()
	}, nil)

	if !repaired {
		t.Fatal("Resume did not wake deferred claim repair")
	}
	want := []string{"kept:8h0m0s", "kept:10m0s", "repair"}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

func TestDeferredHoldsConcurrentRevokeDuringResumeReplay(t *testing.T) {
	var q fakeQuiescer
	g := q.gate()
	var holds app.DeferredHolds

	t0 := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	q.pause()
	holds.ApplyOrDefer(context.Background(), g, "dev1", t0, 8*time.Hour, func(context.Context, string, time.Time, time.Duration) {})
	holds.ApplyOrDefer(context.Background(), g, "dev2", t0, 8*time.Hour, func(context.Context, string, time.Time, time.Duration) {})
	if holds.RunClaim(g, nil, func() {}) {
		t.Fatal("RunClaim succeeded while paused")
	}

	dev1Entered := make(chan struct{})
	releaseDev1 := make(chan struct{})
	var mu sync.Mutex
	var applied []string
	apply := func(_ context.Context, device string, _ time.Time, _ time.Duration) {
		if device == "dev1" {
			close(dev1Entered)
			<-releaseDev1
		}
		mu.Lock()
		applied = append(applied, device)
		mu.Unlock()
	}

	q.resume()
	var wg sync.WaitGroup
	repaired := make(chan struct{}, 1)
	holds.Resume(g, apply, func() {
		repaired <- struct{}{}
	}, func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
		}()
	})

	<-dev1Entered
	// While dev1 is replaying, revoke dev2 and simultaneously attempt a new claim.
	holds.Invalidate("dev2")
	claimDone := make(chan bool, 1)
	go func() {
		ok := holds.RunClaim(g, apply, func() {
			mu.Lock()
			applied = append(applied, "claim")
			mu.Unlock()
		})
		claimDone <- ok
	}()
	close(releaseDev1)

	if ok := <-claimDone; !ok {
		t.Fatal("RunClaim did not succeed after drain")
	}
	wg.Wait()
	select {
	case <-repaired:
	case <-time.After(time.Second):
		t.Fatal("repair callback did not run")
	}

	mu.Lock()
	got := slices.Clone(applied)
	mu.Unlock()
	want := []string{"dev1", "claim"}
	if !slices.Equal(got, want) {
		t.Fatalf("applied = %v, want %v (revoked dev2 must be skipped and claim must follow dev1)", got, want)
	}
}

func TestDeferredHoldsReArmsClaimIfRepausedMidDrain(t *testing.T) {
	var q fakeQuiescer
	g := q.gate()
	var holds app.DeferredHolds

	t0 := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	q.pause()
	holds.ApplyOrDefer(context.Background(), g, "dev1", t0, 8*time.Hour, func(context.Context, string, time.Time, time.Duration) {})
	holds.ApplyOrDefer(context.Background(), g, "dev2", t0, 8*time.Hour, func(context.Context, string, time.Time, time.Duration) {})
	if holds.RunClaim(g, nil, func() {}) {
		t.Fatal("RunClaim succeeded while paused")
	}

	var applied []string
	repaired := 0
	apply := func(_ context.Context, device string, _ time.Time, _ time.Duration) {
		applied = append(applied, device)
		if device == "dev1" {
			// Pause again before dev2 replays.
			q.pause()
		}
	}

	q.resume()
	holds.Resume(g, apply, func() { repaired++ }, nil)
	if !slices.Equal(applied, []string{"dev1"}) || repaired != 0 {
		t.Fatalf("after mid-drain repause: applied=%v repaired=%d, want [dev1]/0", applied, repaired)
	}

	// Second resume must finish dev2 and then wake repair.
	q.resume()
	holds.Resume(g, apply, func() { repaired++ }, nil)
	if !slices.Equal(applied, []string{"dev1", "dev2"}) || repaired != 1 {
		t.Fatalf("after second resume: applied=%v repaired=%d, want [dev1 dev2]/1", applied, repaired)
	}
}

func TestDeferredHoldsCannotOverwriteNewerLift(t *testing.T) {
	for _, heldCtx := range []bool{false, true} {
		name := "background-ctx"
		if heldCtx {
			name = "quiesce-held-ctx"
		}
		t.Run(name, func(t *testing.T) {
			var q fakeQuiescer
			g := q.gate()
			var holds app.DeferredHolds
			startAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
			liftAt := startAt.Add(30 * time.Second)
			var mu sync.Mutex
			var got []time.Duration
			apply := func(_ context.Context, _ string, _ time.Time, d time.Duration) {
				mu.Lock()
				got = append(got, d)
				mu.Unlock()
			}

			q.pause()
			holds.ApplyOrDefer(context.Background(), g, "dev1", startAt, 8*time.Hour, apply)

			q.resume()
			liftCtx := context.Background()
			if heldCtx {
				liftCtx = context.WithValue(liftCtx, testHeldKey{}, true)
			}
			holds.ApplyOrDefer(liftCtx, g, "dev1", liftAt, 10*time.Minute, apply)
			holds.Resume(g, apply, nil, nil)

			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(got, []time.Duration{8 * time.Hour, 10 * time.Minute}) {
				t.Fatalf("hold durations = %v, want [8h 10m]", got)
			}
		})
	}
}

func TestDeferredHoldsDoesNotStrandIncomingWhenResumedAfterInvalidate(t *testing.T) {
	var q fakeQuiescer
	var holds app.DeferredHolds
	t0 := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	var applied []string
	apply := func(_ context.Context, device string, _ time.Time, d time.Duration) {
		mu.Lock()
		applied = append(applied, device+":"+d.String())
		mu.Unlock()
	}

	baseGate := q.gate()
	var hookMu sync.Mutex
	var afterPaused func()
	hookedGate := app.NewWriteGate(
		baseGate.Held,
		func(onPaused func()) bool {
			q.mu.Lock()
			if q.paused {
				if onPaused != nil {
					onPaused()
				}
				q.mu.Unlock()
				hookMu.Lock()
				fn := afterPaused
				afterPaused = nil
				hookMu.Unlock()
				if fn != nil {
					fn()
				}
				return false
			}
			q.inflight++
			q.mu.Unlock()
			return true
		},
		func() {
			q.mu.Lock()
			q.inflight--
			q.mu.Unlock()
		},
	)

	// Queue dev1 while writes are paused.
	q.pause()
	holds.ApplyOrDefer(context.Background(), baseGate, "dev1", t0, 8*time.Hour, apply)

	// Right after replayOne re-prepends dev1 under quiesce.mu and sees paused,
	// revoke dev1 and resume writes (with Resume observing an empty queue).
	hookMu.Lock()
	afterPaused = func() {
		holds.Invalidate("dev1")
		q.resume()
		holds.Resume(baseGate, apply, nil, nil)
	}
	hookMu.Unlock()

	// dev2 arrives while writes are transitioning to resumed; it must NOT be stranded in queued.
	holds.ApplyOrDefer(context.Background(), hookedGate, "dev2", t0.Add(time.Minute), 10*time.Minute, apply)

	mu.Lock()
	got := slices.Clone(applied)
	mu.Unlock()
	want := []string{"dev2:10m0s"}
	if !slices.Equal(got, want) {
		t.Fatalf("applied = %v, want %v (dev2 hold was stranded after Resume)", got, want)
	}
}

func TestDeferredHoldsOrderAndNoStrandingRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var q fakeQuiescer
		var holds app.DeferredHolds
		baseGate := q.gate()

		var mu sync.Mutex
		paused := false
		// Track sequence numbers per device for the current (uninvalidated) epoch.
		nextSeq := map[string]int{}
		expected := map[string][]int{}
		applied := map[string][]int{}

		apply := func(_ context.Context, device string, _ time.Time, d time.Duration) {
			q.mu.Lock()
			if q.paused {
				q.mu.Unlock()
				t.Fatalf("apply ran while writes were paused for %s", device)
			}
			q.mu.Unlock()
			mu.Lock()
			applied[device] = append(applied[device], int(d/time.Second))
			mu.Unlock()
		}

		var hookMu sync.Mutex
		var afterPaused func()
		hookedGate := app.NewWriteGate(
			baseGate.Held,
			func(onPaused func()) bool {
				q.mu.Lock()
				if q.paused {
					if onPaused != nil {
						onPaused()
					}
					q.mu.Unlock()
					hookMu.Lock()
					fn := afterPaused
					afterPaused = nil
					hookMu.Unlock()
					if fn != nil {
						fn()
					}
					return false
				}
				q.inflight++
				q.mu.Unlock()
				return true
			},
			func() {
				q.mu.Lock()
				q.inflight--
				q.mu.Unlock()
			},
		)

		devGen := rapid.SampledFrom([]string{"dev1", "dev2"})
		t0 := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
		var resumeWG sync.WaitGroup
		runAsync := func(fn func()) {
			resumeWG.Add(1)
			go func() {
				defer resumeWG.Done()
				fn()
			}()
		}
		steps := rapid.IntRange(1, 25).Draw(t, "steps")
		for range steps {
			switch rapid.IntRange(0, 4).Draw(t, "op") {
			case 0: // toggle pause / resume
				if !paused {
					q.pause()
					paused = true
				} else {
					q.resume()
					paused = false
					holds.Resume(baseGate, apply, nil, nil)
				}
			case 1: // ApplyOrDefer
				dev := devGen.Draw(t, "dev")
				nextSeq[dev]++
				seq := nextSeq[dev]
				expected[dev] = append(expected[dev], seq)
				gate := baseGate
				if paused && rapid.Bool().Draw(t, "resumeMidDefer") {
					other := "dev1"
					if dev == "dev1" {
						other = "dev2"
					}
					hookMu.Lock()
					afterPaused = func() {
						holds.Invalidate(other)
						mu.Lock()
						// Only already-applied holds for other survive invalidation.
						expected[other] = slices.Clone(applied[other])
						mu.Unlock()
						q.resume()
						paused = false
						holds.Resume(baseGate, apply, nil, runAsync)
					}
					hookMu.Unlock()
					gate = hookedGate
				}
				holds.ApplyOrDefer(context.Background(), gate, dev, t0, time.Duration(seq)*time.Second, apply)
				resumeWG.Wait()
				if !paused {
					mu.Lock()
					for _, d := range []string{"dev1", "dev2"} {
						if !slices.Equal(applied[d], expected[d]) {
							mu.Unlock()
							t.Fatalf("after ApplyOrDefer while unpaused, device %s applied=%v, want %v (stranded)", d, applied[d], expected[d])
						}
					}
					mu.Unlock()
				}
			case 2: // Invalidate
				dev := devGen.Draw(t, "dev")
				holds.Invalidate(dev)
				mu.Lock()
				expected[dev] = slices.Clone(applied[dev])
				mu.Unlock()
			case 3: // RunClaim
				holds.RunClaim(baseGate, apply, func() {
					q.mu.Lock()
					isPaused := q.paused
					q.mu.Unlock()
					if isPaused {
						t.Fatal("claim ran while paused")
					}
				})
			case 4: // Resume (idempotent when unpaused)
				if !paused {
					holds.Resume(baseGate, apply, nil, nil)
				}
			}
		}

		// Final resume must drain every uninvalidated hold with zero stranding and strict FIFO order.
		if paused {
			q.resume()
			paused = false
			holds.Resume(baseGate, apply, nil, nil)
		}
		resumeWG.Wait()
		mu.Lock()
		defer mu.Unlock()
		for _, dev := range []string{"dev1", "dev2"} {
			if !slices.Equal(applied[dev], expected[dev]) {
				t.Fatalf("device %s applied=%v, want %v", dev, applied[dev], expected[dev])
			}
		}
	})
}
