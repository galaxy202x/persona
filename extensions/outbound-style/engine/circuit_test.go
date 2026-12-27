package engine

import (
	"math/rand/v2"
	"testing"
	"time"
)

func TestCircuitBreakerWindowThresholdCooldownAndHalfOpenProbe(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	cb := NewCircuitBreaker(
		WithCircuitClock(func() time.Time { return now }),
		WithCircuitWindow(5*time.Minute),
		WithCircuitThreshold(0.30),
		WithCircuitMinSamples(5),
		WithCircuitCooldown(60*time.Second),
	)

	// Below minSamples (4 fallbacks) -> stays closed.
	for i := 0; i < 4; i++ {
		allowed, probe := cb.Allow()
		if !allowed || probe {
			t.Fatalf("step %d: got allowed=%v probe=%v, want true/false", i, allowed, probe)
		}
		cb.RecordFallback(false)
		now = now.Add(time.Second)
	}
	if snap := cb.Snapshot(); snap.Open() {
		t.Fatalf("breaker opened below minSamples: %+v", snap)
	}

	// Reset fresh breaker to test exact boundary: 3/10 = 30.0% stays closed; 4/10 = 40.0% opens.
	cb = NewCircuitBreaker(
		WithCircuitClock(func() time.Time { return now }),
		WithCircuitMinSamples(10),
	)
	for i := 0; i < 7; i++ {
		cb.RecordSuccess(false)
	}
	for i := 0; i < 3; i++ {
		cb.RecordFallback(false)
	}
	if snap := cb.Snapshot(); snap.Open() {
		t.Fatalf("breaker opened at exact 30%% boundary (want > 30%%): %+v", snap)
	}
	// One more fallback -> 4/11 = 36.4% > 30% -> opens!
	cb.RecordFallback(false)
	if snap := cb.Snapshot(); !snap.Open() {
		t.Fatalf("breaker failed to open above 30%%: %+v", snap)
	}

	// During cooldown, all calls denied.
	now = now.Add(30 * time.Second)
	if allowed, _ := cb.Allow(); allowed {
		t.Fatal("expected Allow()=false during cooldown")
	}

	// After 60s cooldown, exactly ONE half-open probe is admitted; concurrent callers are denied.
	now = now.Add(31 * time.Second)
	allowed, probe := cb.Allow()
	if !allowed || !probe {
		t.Fatalf("first call after cooldown: got allowed=%v probe=%v, want true/true", allowed, probe)
	}
	if allowed2, probe2 := cb.Allow(); allowed2 || probe2 {
		t.Fatalf("concurrent second caller during half-open probe: got allowed=%v probe=%v, want false/false", allowed2, probe2)
	}

	// Probe failure re-opens circuit for another full cooldown.
	cb.RecordFallback(true)
	if snap := cb.Snapshot(); !snap.Open() || snap.HalfOpen() {
		t.Fatalf("expected re-opened circuit after failed probe, got %+v", snap)
	}
	now = now.Add(30 * time.Second)
	if allowed, _ := cb.Allow(); allowed {
		t.Fatal("expected Allow()=false during second cooldown")
	}

	// After second cooldown, probe succeeds -> circuit closes and window resets.
	now = now.Add(31 * time.Second)
	allowed, probe = cb.Allow()
	if !allowed || !probe {
		t.Fatalf("second probe: got allowed=%v probe=%v, want true/true", allowed, probe)
	}
	cb.RecordSuccess(true)
	snap := cb.Snapshot()
	if snap.Open() || snap.HalfOpen() || snap.WindowTotal() != 1 || snap.WindowFallbacks() != 0 {
		t.Fatalf("expected closed reset window after probe success, got %+v", snap)
	}
}

func TestCircuitBreakerSlidingWindowEvictsOldFallbacks(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	cb := NewCircuitBreaker(
		WithCircuitClock(func() time.Time { return now }),
		WithCircuitWindow(5*time.Minute),
		WithCircuitMinSamples(5),
	)

	// Record 4 fallbacks at t=0.
	for i := 0; i < 4; i++ {
		cb.RecordFallback(false)
	}
	// Advance past 5m window -> old fallbacks expire; 1 new fallback should NOT trip breaker.
	now = now.Add(5*time.Minute + time.Second)
	cb.RecordFallback(false)
	snap := cb.Snapshot()
	if snap.Open() || snap.WindowTotal() != 1 || snap.WindowFallbacks() != 1 {
		t.Fatalf("expired events were not pruned from sliding window: %+v", snap)
	}
}

func TestCircuitBreakerStaleInFlightCannotHijackHalfOpenAndCancelProbe(t *testing.T) {
	now := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC)
	cb := NewCircuitBreaker(
		WithCircuitClock(func() time.Time { return now }),
		WithCircuitMinSamples(2),
		WithCircuitCooldown(60*time.Second),
	)

	// Open the circuit.
	cb.RecordFallback(false)
	cb.RecordFallback(false)
	if !cb.Snapshot().Open() {
		t.Fatal("expected circuit to be open")
	}

	// Stale non-probe fallback while open MUST NOT extend cooldown.
	now = now.Add(30 * time.Second)
	cb.RecordFallback(false)
	now = now.Add(31 * time.Second) // t = 61s: past original 60s cooldown!
	allowed, probe := cb.Allow()
	if !allowed || !probe {
		t.Fatalf("stale fallback extended cooldown: allowed=%v probe=%v, want true/true", allowed, probe)
	}

	// While half-open probe is in-flight, a stale non-probe success MUST NOT close the circuit or clear probeInFlight.
	cb.RecordSuccess(false)
	if snap := cb.Snapshot(); !snap.HalfOpen() {
		t.Fatalf("stale non-probe success hijacked half-open state: %+v", snap)
	}
	if allowed2, _ := cb.Allow(); allowed2 {
		t.Fatal("stale non-probe success cleared probeInFlight while real probe still active")
	}

	// Stale non-probe fallback during half-open MUST NOT re-open circuit either.
	cb.RecordFallback(false)
	if snap := cb.Snapshot(); snap.Open() || !snap.HalfOpen() {
		t.Fatalf("stale non-probe fallback hijacked half-open state: %+v", snap)
	}

	// CancelProbe releases probeInFlight cleanly WITHOUT closing the circuit (remains half-open for next probe).
	cb.CancelProbe()
	if snap := cb.Snapshot(); !snap.HalfOpen() || snap.Open() {
		t.Fatalf("CancelProbe must keep half-open state, got %+v", snap)
	}
	allowed3, probe3 := cb.Allow()
	if !allowed3 || !probe3 {
		t.Fatalf("expected next probe admitted after CancelProbe, got allowed=%v probe=%v", allowed3, probe3)
	}
	cb.RecordSuccess(true)
	if snap := cb.Snapshot(); snap.Open() || snap.HalfOpen() {
		t.Fatalf("expected real probe success to close circuit, got %+v", snap)
	}
}

func TestCircuitBreakerStaleProbeAfterCancelCannotHijack(t *testing.T) {
	now := time.Date(2026, 6, 1, 15, 0, 0, 0, time.UTC)
	cb := NewCircuitBreaker(
		WithCircuitClock(func() time.Time { return now }),
		WithCircuitMinSamples(2),
		WithCircuitCooldown(60*time.Second),
	)
	cb.RecordFallback(false)
	cb.RecordFallback(false)
	now = now.Add(61 * time.Second)

	allowed, probe := cb.Allow()
	if !allowed || !probe {
		t.Fatalf("Allow after cooldown: allowed=%v probe=%v, want true/true", allowed, probe)
	}
	cb.CancelProbe()

	// No probe is currently in flight: stale probe completions must be ignored.
	cb.RecordSuccess(true)
	if snap := cb.Snapshot(); !snap.HalfOpen() || snap.Open() {
		t.Fatalf("stale RecordSuccess(true) after CancelProbe hijacked half-open state: %+v", snap)
	}
	cb.RecordFallback(true)
	if snap := cb.Snapshot(); !snap.HalfOpen() || snap.Open() {
		t.Fatalf("stale RecordFallback(true) after CancelProbe hijacked half-open state: %+v", snap)
	}
}

// TestCircuitBreakerSeededProperty verifies the CircuitBreaker finite-state
// machine invariants across deterministic seeded operation schedules and
// enforces anti-vacuity coverage of every state and transition.
func TestCircuitBreakerSeededProperty(t *testing.T) {
	const (
		seedCount    = 16
		stepsPerSeed = 250
	)
	var (
		sawClosed         int
		sawOpen           int
		sawHalfOpen       int
		sawProbeAdmitted  int
		sawProbeBlocked   int
		sawProbeSuccess   int
		sawProbeFail      int
		sawProbeCancel    int
		sawStaleProbeNoop int
		sawStaleNonProbe  int
		sawWindowEviction int
	)

	for seed := uint64(1); seed <= seedCount; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*1009+7))
		now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
		cb := NewCircuitBreaker(
			WithCircuitClock(func() time.Time { return now }),
			WithCircuitWindow(5*time.Minute),
			WithCircuitThreshold(0.30),
			WithCircuitMinSamples(4),
			WithCircuitCooldown(60*time.Second),
		)

		// Shadow model tracks the exact half-open probe-in-flight state.
		modelProbeInFlight := false
		modelOpen := false
		modelHalfOpen := false
		var modelOpenUntil time.Time

		checkInvariants := func(step int) {
			t.Helper()
			snap := cb.Snapshot()
			if snap.Open() && snap.HalfOpen() {
				t.Fatalf("seed=%d step=%d: breaker simultaneously open and half-open: %+v", seed, step, snap)
			}
			if snap.WindowFallbacks() < 0 || snap.WindowFallbacks() > snap.WindowTotal() {
				t.Fatalf("seed=%d step=%d: invalid window counts: %+v", seed, step, snap)
			}
			if snap.WindowTotal() == 0 && snap.FallbackRate() != 0 {
				t.Fatalf("seed=%d step=%d: non-zero rate with empty window: %+v", seed, step, snap)
			}
			wantOpen := modelOpen && now.Before(modelOpenUntil)
			wantHalfOpen := modelHalfOpen || (modelOpen && !now.Before(modelOpenUntil))
			if snap.Open() != wantOpen || snap.HalfOpen() != wantHalfOpen {
				t.Fatalf("seed=%d step=%d: state mismatch got(open=%v,half=%v) want(open=%v,half=%v)",
					seed, step, snap.Open(), snap.HalfOpen(), wantOpen, wantHalfOpen)
			}
			switch {
			case snap.Open():
				sawOpen++
			case snap.HalfOpen():
				sawHalfOpen++
			default:
				sawClosed++
			}
		}

		for step := 0; step < stepsPerSeed; step++ {
			switch rng.IntN(7) {
			case 0: // Allow
				allowed, probe := cb.Allow()
				switch {
				case !modelOpen && !modelHalfOpen:
					if !allowed || probe {
						t.Fatalf("seed=%d step=%d: closed Allow=(%v,%v), want (true,false)", seed, step, allowed, probe)
					}
				case modelOpen && now.Before(modelOpenUntil):
					if allowed || probe {
						t.Fatalf("seed=%d step=%d: open Allow=(%v,%v), want (false,false)", seed, step, allowed, probe)
					}
				case modelOpen && !now.Before(modelOpenUntil):
					if !allowed || !probe {
						t.Fatalf("seed=%d step=%d: cooldown-elapsed Allow=(%v,%v), want (true,true)", seed, step, allowed, probe)
					}
					modelOpen = false
					modelHalfOpen = true
					modelProbeInFlight = true
					sawProbeAdmitted++
				case modelHalfOpen && modelProbeInFlight:
					if allowed || probe {
						t.Fatalf("seed=%d step=%d: concurrent half-open Allow=(%v,%v), want (false,false)", seed, step, allowed, probe)
					}
					sawProbeBlocked++
				case modelHalfOpen && !modelProbeInFlight:
					if !allowed || !probe {
						t.Fatalf("seed=%d step=%d: idle half-open Allow=(%v,%v), want (true,true)", seed, step, allowed, probe)
					}
					modelProbeInFlight = true
					sawProbeAdmitted++
				}

			case 1: // RecordSuccess(false)
				wasOpenOrHalf := modelOpen || modelHalfOpen
				cb.RecordSuccess(false)
				if wasOpenOrHalf {
					sawStaleNonProbe++
				}

			case 2: // RecordFallback(false)
				wasOpenOrHalf := modelOpen || modelHalfOpen
				cb.RecordFallback(false)
				if wasOpenOrHalf {
					sawStaleNonProbe++
				} else {
					snap := cb.Snapshot()
					if snap.Open() {
						modelOpen = true
						modelHalfOpen = false
						modelProbeInFlight = false
						modelOpenUntil = now.Add(60 * time.Second)
					}
				}

			case 3: // RecordSuccess(true)
				if modelHalfOpen && modelProbeInFlight {
					cb.RecordSuccess(true)
					modelOpen = false
					modelHalfOpen = false
					modelProbeInFlight = false
					modelOpenUntil = time.Time{}
					sawProbeSuccess++
				} else {
					cb.RecordSuccess(true)
					sawStaleProbeNoop++
				}

			case 4: // RecordFallback(true)
				if modelHalfOpen && modelProbeInFlight {
					cb.RecordFallback(true)
					modelOpen = true
					modelHalfOpen = false
					modelProbeInFlight = false
					modelOpenUntil = now.Add(60 * time.Second)
					sawProbeFail++
				} else {
					cb.RecordFallback(true)
					sawStaleProbeNoop++
				}

			case 5: // CancelProbe
				cb.CancelProbe()
				if modelHalfOpen && modelProbeInFlight {
					modelProbeInFlight = false
					sawProbeCancel++
				}

			case 6: // Advance clock (mix of short steps, cooldown jumps, and full window evictions)
				beforeTotal := cb.Snapshot().WindowTotal()
				switch rng.IntN(3) {
				case 0:
					now = now.Add(time.Duration(1+rng.IntN(15)) * time.Second)
				case 1:
					now = now.Add(65 * time.Second)
				case 2:
					now = now.Add(6 * time.Minute)
				}
				if beforeTotal > 0 && cb.Snapshot().WindowTotal() < beforeTotal {
					sawWindowEviction++
				}
			}
			checkInvariants(step)
		}
	}

	// Anti-vacuity assertions: prove every state and transition actually fired.
	if sawClosed == 0 || sawOpen == 0 || sawHalfOpen == 0 ||
		sawProbeAdmitted == 0 || sawProbeBlocked == 0 ||
		sawProbeSuccess == 0 || sawProbeFail == 0 || sawProbeCancel == 0 ||
		sawStaleProbeNoop == 0 || sawStaleNonProbe == 0 || sawWindowEviction == 0 {
		t.Fatalf("anti-vacuity failure: closed=%d open=%d half=%d admitted=%d blocked=%d succ=%d fail=%d cancel=%d staleProbe=%d staleNonProbe=%d evict=%d",
			sawClosed, sawOpen, sawHalfOpen, sawProbeAdmitted, sawProbeBlocked,
			sawProbeSuccess, sawProbeFail, sawProbeCancel, sawStaleProbeNoop, sawStaleNonProbe, sawWindowEviction)
	}
}
