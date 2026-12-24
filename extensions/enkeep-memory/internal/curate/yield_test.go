package curate

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/pressure"
	"github.com/nwverse/persona/sdk/go/ext"
)

// The pressure tests run the synthetic day of the checkpoint tests with the model behind a limiter, whose gate the
// day's governor is, and compare what it leaves with a day under no pressure.

type pressureFunc func(context.Context) pressure.Reading

func (f pressureFunc) Read(ctx context.Context) pressure.Reading { return f(ctx) }

func openPressureCurator(t *testing.T, dir string, mdl model.Model, seed bool) *Curator {
	t.Helper()
	return openCkptCurator(t, dir, model.Limited{Model: mdl, Limit: &model.Limiter{PerMinute: 100000}}, ckptClock(), seed)
}

func referenceDay(t *testing.T) (map[string]int, string) {
	t.Helper()
	dir := t.TempDir()
	mdl := newCkptStepModel(ckptClock())
	c := openPressureCurator(t, dir, mdl, true)
	run, err := c.RunDaily(context.Background(), ckptDay, false)
	if err != nil {
		t.Fatal(err)
	}
	for k := range run.Counts {
		if len(k) >= 9 && k[:9] == "pressure_" {
			t.Fatalf("a day under no pressure counted %s", k)
		}
	}
	return mdl.counts(), ckptFingerprint(t, dir)
}

func sameDay(t *testing.T, dir string, calls, wantCalls map[string]int, wantPrint string) {
	t.Helper()
	for step, n := range wantCalls {
		if calls[step] != n {
			t.Errorf("step %s asked %d times, want %d", step, calls[step], n)
		}
	}
	if got := ckptFingerprint(t, dir); got != wantPrint {
		t.Errorf("the day left a different state:\n%s\nwant:\n%s", got, wantPrint)
	}
}

// lockIsFree fails the test if the store's lock cannot be had: a wait for the host must not keep it.
func lockIsFree(t *testing.T, c *Curator) {
	got := make(chan struct{})
	go func() {
		c.St.Lock()
		c.St.Unlock() //nolint:staticcheck // only that it can be had
		close(got)
	}()
	select {
	case <-got:
	case <-time.After(10 * time.Second):
		t.Error("the store's lock was held during a wait for the host")
	}
}

func TestDailyPressure_HighPressurePausesAndResumesTheSameDay(t *testing.T) {
	wantCalls, wantPrint := referenceDay(t)

	dir := t.TempDir()
	mdl := newCkptStepModel(ckptClock())
	c := openPressureCurator(t, dir, mdl, true)
	// High pressure on two looks of every three: nearly every safe point has to wait.
	var reads, sleeps atomic.Int64
	c.Pressure = pressureFunc(func(context.Context) pressure.Reading {
		if reads.Add(1)%3 != 0 {
			return pressure.Reading{Tier: pressure.L2, Reasons: []string{"fg_active"}}
		}
		return pressure.Reading{}
	})
	c.TuneGovernor = func(g *pressure.Governor) {
		g.Sleep = func(ctx context.Context, _ time.Duration) error {
			sleeps.Add(1)
			lockIsFree(t, c)
			return ctx.Err()
		}
	}
	run, err := c.RunDaily(context.Background(), ckptDay, false)
	if err != nil {
		t.Fatal(err)
	}
	if sleeps.Load() == 0 || run.Counts["pressure_l2_pauses"] == 0 || run.Counts["pressure_reason:fg_active"] == 0 {
		t.Fatalf("sleeps=%d counts=%v", sleeps.Load(), run.Counts)
	}
	sameDay(t, dir, mdl.counts(), wantCalls, wantPrint)
}

// TestDailyPressure_CancelDuringAPauseStopsAtOnceAndResumes raises the pressure for good at several points of the
// day, cancels while the pass waits (as a drain does) and lets a fresh process finish the day.
func TestDailyPressure_CancelDuringAPauseStopsAtOnceAndResumes(t *testing.T) {
	wantCalls, wantPrint := referenceDay(t)

	for name, from := range map[string]struct {
		step string
		at   int
	}{
		"reading":     {},
		"digest":      {step: "daily", at: 2},
		"consolidate": {step: "consolidate", at: 1},
		"signals":     {step: ckptSignalSteps[0], at: 1},
		"exits":       {step: ckptExportSteps[0], at: 1},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			inner := newCkptStepModel(ckptClock())
			var high atomic.Bool
			high.Store(from.step == "")
			var mu sync.Mutex
			seen := 0
			mdl := modelFunc(func(ctx context.Context, r model.Request) (model.Response, error) {
				resp, err := inner.Complete(ctx, r)
				mu.Lock()
				defer mu.Unlock()
				if err == nil && r.Step == from.step {
					if seen++; seen == from.at {
						high.Store(true)
					}
				}
				return resp, err
			})
			c := openPressureCurator(t, dir, mdl, true)
			c.Pressure = pressureFunc(func(context.Context) pressure.Reading {
				if high.Load() {
					return pressure.Reading{Tier: pressure.L2, RetryAfter: time.Hour}
				}
				return pressure.Reading{}
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var canceledAt atomic.Int64
			var once sync.Once
			c.TuneGovernor = func(g *pressure.Governor) {
				real := g.Sleep
				g.Sleep = func(ctx context.Context, d time.Duration) error {
					once.Do(func() {
						time.AfterFunc(20*time.Millisecond, func() {
							canceledAt.Store(time.Now().UnixNano())
							cancel()
						})
					})
					return real(ctx, d) // the real sleep: only the cancel ends it in time
				}
			}
			_, err := c.RunDaily(ctx, ckptDay, false)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v", err)
			}
			if since := time.Since(time.Unix(0, canceledAt.Load())); since > 5*time.Second {
				t.Fatalf("the pass took %v to stop", since)
			}
			if err := c.St.Close(); err != nil {
				t.Fatal(err)
			}
			next := newCkptStepModel(ckptClock())
			c2 := openPressureCurator(t, dir, next, false)
			if _, err := c2.RunDaily(context.Background(), ckptDay, false); err != nil {
				t.Fatal(err)
			}
			calls := inner.counts()
			for step, n := range next.counts() {
				calls[step] += n
			}
			sameDay(t, dir, calls, wantCalls, wantPrint)
		})
	}
}

func TestDailyPressure_HubWithoutTheMethodRunsAsUsual(t *testing.T) {
	wantCalls, wantPrint := referenceDay(t)

	dir := t.TempDir()
	mdl := newCkptStepModel(ckptClock())
	c := openPressureCurator(t, dir, mdl, true)
	var asked atomic.Int64
	c.Pressure = pressure.NewClient(func(context.Context) (ext.Pressure, error) {
		asked.Add(1)
		// The typed Hub.HostPressure reads an older hub as L0 with reason "unsupported" and no error.
		return ext.Pressure{Tier: ext.PressureL0, Reasons: []string{ext.PressureReasonUnsupported}}, nil
	}, nil)
	run, err := c.RunDaily(context.Background(), ckptDay, false)
	if err != nil {
		t.Fatal(err)
	}
	if n := asked.Load(); n != 1 {
		t.Fatalf("the hub was asked %d times", n)
	}
	if run.Counts["pressure_l1_yields"] != 0 || run.Counts["pressure_l2_pauses"] != 0 {
		t.Fatalf("counts = %v", run.Counts)
	}
	sameDay(t, dir, mdl.counts(), wantCalls, wantPrint)
}

func TestDailyPressure_LightPressureShrinksTheModelCalls(t *testing.T) {
	peakAt := func(t *testing.T, tier pressure.Tier) int64 {
		var cur, peak atomic.Int64
		inner := newCkptStepModel(ckptClock())
		mdl := modelFunc(func(ctx context.Context, r model.Request) (model.Response, error) {
			n := cur.Add(1)
			defer cur.Add(-1)
			for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
			}
			time.Sleep(15 * time.Millisecond)
			return inner.Complete(ctx, r)
		})
		c := openPressureCurator(t, t.TempDir(), mdl, true)
		c.Workers = 4
		c.Pressure = pressureFunc(func(context.Context) pressure.Reading { return pressure.Reading{Tier: tier} })
		c.TuneGovernor = func(g *pressure.Governor) {
			g.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
		}
		run, err := c.RunDaily(context.Background(), ckptDay, false)
		if err != nil {
			t.Fatal(err)
		}
		if tier == pressure.L1 && run.Counts["pressure_l1_yields"] == 0 {
			t.Fatalf("counts = %v", run.Counts)
		}
		return peak.Load()
	}
	if n := peakAt(t, pressure.L0); n <= 2 {
		t.Fatalf("with no pressure only %d calls were out at once: the test cannot tell", n)
	}
	if n := peakAt(t, pressure.L1); n > 2 {
		t.Fatalf("under light pressure %d calls were out at once", n)
	}
}
