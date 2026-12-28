package ext

import (
	"errors"
	"math/rand"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

// A release function handed out by DrainGate.Begin must be idempotent: a repeated
// call must not decrement the active count a second time, or a remaining in-flight
// unit would be reported as safe to cut over.
func TestDrainGateReleaseIsIdempotent(t *testing.T) {
	var g DrainGate
	g.Enable(true)
	first, ok := g.Begin()
	if !ok {
		t.Fatal("first Begin was rejected")
	}
	second, ok := g.Begin()
	if !ok {
		t.Fatal("second Begin was rejected")
	}
	handler := g.Handler()
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil || res.Drained || res.SafeToCutover {
		t.Fatalf("drain with two active units: %+v, %v", res, err)
	}

	first()
	first()
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); err != nil || res.Drained || res.SafeToCutover {
		t.Fatalf("after releasing one of two units: %+v, %v", res, err)
	}

	second()
	second()
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); err != nil || !res.Drained || !res.SafeToCutover {
		t.Fatalf("after releasing both units: %+v, %v", res, err)
	}
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil || !res.Drained || !res.SafeToCutover {
		t.Fatalf("drain when idle: %+v, %v", res, err)
	}
}

// Enable(false) forgets a previous pause and makes the handler report unknown_method
// again, as on a host that never advertised drain support.
func TestDrainGateDisableClearsPauseAndHandler(t *testing.T) {
	var g DrainGate
	handler := g.Handler()
	if _, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err == nil {
		t.Fatal("handler accepted drain before Enable")
	}

	g.Enable(true)
	active, ok := g.Begin()
	if !ok {
		t.Fatal("Begin rejected after Enable(true)")
	}
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil || res.Drained || res.SafeToCutover {
		t.Fatalf("drain with active unit: %+v, %v", res, err)
	}
	if _, ok := g.Begin(); ok {
		t.Fatal("Begin admitted while paused")
	}

	g.Enable(false)
	if _, ok := g.Begin(); !ok {
		t.Fatal("Begin still rejected after Enable(false)")
	}
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); !isUnknownMethod(err) || res != (wire.DrainResult{}) {
		t.Fatalf("handler after Enable(false): %+v, %v", res, err)
	}
	active()

	// Enable(false) never rewinds the active count: work admitted before stays counted.
	g.Enable(true)
	held, ok := g.Begin()
	if !ok {
		t.Fatal("Begin rejected after re-enabling")
	}
	g.Enable(false)
	g.Enable(true)
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); err != nil || res.Drained || res.SafeToCutover {
		t.Fatalf("status with outstanding unit after re-enable: %+v, %v", res, err)
	}
	held()
}

// Status and unknown drain actions must never change admission, and an unknown action
// must not report Resumed.
func TestDrainGateStatusAndUnknownActionDoNotChangeAdmission(t *testing.T) {
	var g DrainGate
	g.Enable(true)
	handler := g.Handler()

	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); err != nil || res.Drained || !res.SafeToCutover || res.Resumed {
		t.Fatalf("initial status: %+v, %v", res, err)
	}
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainAction("bogus")}); err != nil || res.Resumed || !res.SafeToCutover {
		t.Fatalf("unknown action while admitting: %+v, %v", res, err)
	}
	release, ok := g.Begin()
	if !ok {
		t.Fatal("status or unknown action paused admission")
	}

	if _, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil {
		t.Fatal(err)
	}
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); err != nil || res.Drained || res.SafeToCutover || res.Resumed {
		t.Fatalf("status while paused with one active unit: %+v, %v", res, err)
	}
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainAction("bogus")}); err != nil || res.Resumed || res.Drained || res.SafeToCutover {
		t.Fatalf("unknown action while paused with one active unit: %+v, %v", res, err)
	}
	if _, ok := g.Begin(); ok {
		t.Fatal("status or unknown action resumed admission")
	}
	release()
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); err != nil || !res.Drained || !res.SafeToCutover || res.Resumed {
		t.Fatalf("status while paused and idle: %+v, %v", res, err)
	}
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainAction("bogus")}); err != nil || res.Resumed || !res.Drained || !res.SafeToCutover {
		t.Fatalf("unknown action while paused and idle: %+v, %v", res, err)
	}
}

// Concurrent Begin calls and drain/resume toggles must not race, lose a release or
// deadlock: every admitted unit is rejected or counted exactly once.
func TestDrainGateConcurrentAdmissionAndToggle(t *testing.T) {
	var g DrainGate
	g.Enable(true)
	handler := g.Handler()
	const workers = 24

	// While paused, every concurrent Begin is rejected.
	if _, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	startClose := onceClose(start)
	t.Cleanup(startClose)
	rejected := make(chan bool, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			release, ok := g.Begin()
			if ok && release != nil {
				release()
			}
			rejected <- !ok
		}()
	}
	startClose()
	wg.Wait()
	for range workers {
		if !awaitTestValue(t, rejected, "rejection result") {
			t.Fatal("Begin admitted while drain gate was paused")
		}
	}
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); err != nil || !res.Drained || !res.SafeToCutover {
		t.Fatalf("status after concurrent rejection: %+v, %v", res, err)
	}

	// After resume, every concurrent Begin is admitted and held until release.
	if _, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionResume}); err != nil {
		t.Fatal(err)
	}
	admitted := make(chan func(), workers)
	start2 := make(chan struct{})
	start2Close := onceClose(start2)
	t.Cleanup(start2Close)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start2
			release, ok := g.Begin()
			if !ok {
				admitted <- nil
				return
			}
			admitted <- release
		}()
	}
	start2Close()
	releases := make([]func(), 0, workers)
	for range workers {
		release := awaitTestValue(t, admitted, "admission result")
		if release == nil {
			t.Fatal("Begin rejected after resume")
		}
		releases = append(releases, release)
	}
	wg.Wait()
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil || res.Drained || res.SafeToCutover {
		t.Fatalf("drain with concurrent active units: %+v, %v", res, err)
	}
	var releaseWG sync.WaitGroup
	for _, release := range releases {
		releaseWG.Add(1)
		go func() {
			defer releaseWG.Done()
			release()
			release()
		}()
	}
	releaseWG.Wait()
	if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); err != nil || !res.Drained || !res.SafeToCutover {
		t.Fatalf("status after concurrent releases: %+v, %v", res, err)
	}
}

// TestDrainGateModelBoundedProperty compares DrainGate against a shadow model over
// random operation sequences across many seeds, checking admission, release
// idempotence and DrainResult fields on every step.
func TestDrainGateModelBoundedProperty(t *testing.T) {
	type outstanding struct {
		release  func()
		released bool
	}
	const seeds = 16
	const opsPerSeed = 80
	var admitted, rejected, drains, resumes, statuses, disabledCalls, doubleReleases int
	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		var g DrainGate
		handler := g.Handler()
		modelEnabled, modelPaused, modelActive := false, false, 0
		var held []*outstanding
		for step := 0; step < opsPerSeed; step++ {
			switch rng.Intn(6) {
			case 0:
				enabled := rng.Intn(2) == 1
				g.Enable(enabled)
				modelEnabled = enabled
				if !enabled {
					modelPaused = false
				}
			case 1:
				release, ok := g.Begin()
				wantOK := !modelPaused
				if ok != wantOK {
					t.Fatalf("seed %d step %d: Begin ok=%v, want %v (paused=%v)", seed, step, ok, wantOK, modelPaused)
				}
				if ok {
					if release == nil {
						t.Fatalf("seed %d step %d: Begin admitted without a release", seed, step)
					}
					modelActive++
					held = append(held, &outstanding{release: release})
					admitted++
				} else {
					if release != nil {
						t.Fatalf("seed %d step %d: rejected Begin returned a release", seed, step)
					}
					rejected++
				}
			case 2:
				if len(held) == 0 {
					continue
				}
				h := held[rng.Intn(len(held))]
				h.release()
				if h.released {
					doubleReleases++
				} else {
					h.released = true
					modelActive--
				}
			case 3, 4, 5:
				actions := []wire.DrainAction{wire.DrainActionDrain, wire.DrainActionResume, wire.DrainActionStatus}
				if step%11 == 0 {
					actions = append(actions, wire.DrainAction("unknown"))
				}
				action := actions[rng.Intn(len(actions))]
				res, err := handler(t.Context(), wire.DrainParams{Action: action})
				if !modelEnabled {
					if !isUnknownMethod(err) {
						t.Fatalf("seed %d step %d: disabled handler error = %v, want unknown_method", seed, step, err)
					}
					if res != (wire.DrainResult{}) {
						t.Fatalf("seed %d step %d: disabled handler result = %+v", seed, step, res)
					}
					disabledCalls++
					continue
				}
				if err != nil {
					t.Fatalf("seed %d step %d: enabled handler action %q: %v", seed, step, action, err)
				}
				switch action {
				case wire.DrainActionDrain:
					modelPaused = true
					drains++
				case wire.DrainActionResume:
					modelPaused = false
					resumes++
				case wire.DrainActionStatus:
					statuses++
				}
				want := wire.DrainResult{
					Drained:       modelPaused && modelActive == 0,
					SafeToCutover: modelActive == 0,
					Resumed:       action == wire.DrainActionResume,
				}
				if res != want {
					t.Fatalf("seed %d step %d action %q: result = %+v, want %+v (active=%d paused=%v)",
						seed, step, action, res, want, modelActive, modelPaused)
				}
			}
		}
		for _, h := range held {
			if !h.released {
				h.release()
				h.released = true
				modelActive--
			}
		}
		if modelActive != 0 {
			t.Fatalf("seed %d: model active = %d after releasing everything", seed, modelActive)
		}
	}
	for name, count := range map[string]int{
		"admitted":        admitted,
		"rejected":        rejected,
		"drains":          drains,
		"resumes":         resumes,
		"statuses":        statuses,
		"disabled calls":  disabledCalls,
		"double releases": doubleReleases,
	} {
		if count == 0 {
			t.Fatalf("property test did not exercise %s", name)
		}
	}
}

func isUnknownMethod(err error) bool {
	var remote *Error
	return errors.As(err, &remote) && remote.Code == wire.ErrorCodeUnknownMethod
}
