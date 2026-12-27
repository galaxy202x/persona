package botcodec

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestQuotaPauseLadderAndRecovery(t *testing.T) {
	start := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clk := newFakeClock(start)
	qp := NewQuotaPause(clk.Now)

	if gen, err := qp.Allow(); err != nil || gen != 0 {
		t.Fatalf("initial Allow = (%d, %v), want (0, nil)", gen, err)
	}
	if rem := qp.Remaining(); rem != 0 {
		t.Fatalf("initial Remaining = %v, want 0", rem)
	}

	wantSteps := []time.Duration{
		time.Hour,
		2 * time.Hour,
		4 * time.Hour,
		6 * time.Hour,
		6 * time.Hour,
	}
	for i, step := range wantSteps {
		nowBefore := clk.Now()
		resumeAt, opened := qp.RecordRefusal()
		if !opened {
			t.Fatalf("step %d: opened = false, want true", i)
		}
		if wantResume := nowBefore.Add(step); !resumeAt.Equal(wantResume) {
			t.Fatalf("step %d: resumeAt = %v, want %v", i, resumeAt, wantResume)
		}

		// A duplicate refusal within the same pause window must not advance the ladder or report opened.
		clk.Advance(time.Minute)
		dupResume, dupOpened := qp.RecordRefusal()
		if dupOpened || !dupResume.Equal(resumeAt) {
			t.Fatalf("step %d dup: (%v, %v), want (%v, false)", i, dupResume, dupOpened, resumeAt)
		}

		// Calls inside the pause window return *QuotaPausedError.
		_, err := qp.Allow()
		var paused *QuotaPausedError
		if !errors.As(err, &paused) {
			t.Fatalf("step %d Allow err = %v, want *QuotaPausedError", i, err)
		}
		if paused.Code() != CodeMonthlyQuotaExceeded || !paused.ResumeAt().Equal(resumeAt) {
			t.Fatalf("step %d paused = (%d, %v), want (%d, %v)", i, paused.Code(), paused.ResumeAt(), CodeMonthlyQuotaExceeded, resumeAt)
		}
		if !strings.Contains(paused.Error(), "99991403") || !strings.Contains(paused.Error(), resumeAt.UTC().Format(time.RFC3339)) {
			t.Fatalf("step %d error string = %q", i, paused.Error())
		}
		if rem := qp.Remaining(); rem != step-time.Minute {
			t.Fatalf("step %d Remaining = %v, want %v", i, rem, step-time.Minute)
		}

		// Advance to exact window expiry: probe is now allowed.
		clk.Advance(step - time.Minute)
		gen, err := qp.Allow()
		if err != nil || gen != uint64(i+1) {
			t.Fatalf("step %d probe Allow = (%d, %v), want (%d, nil)", i, gen, err, i+1)
		}
	}

	// Probe succeeds: resets ladder back to 1h.
	gen, err := qp.Allow()
	if err != nil {
		t.Fatalf("probe Allow = %v", err)
	}
	qp.RecordSuccess(gen)
	resumeAt, opened := qp.RecordRefusal()
	if !opened || !resumeAt.Equal(clk.Now().Add(time.Hour)) {
		t.Fatalf("after recovery RecordRefusal = (%v, %v), want (+1h, true)", resumeAt, opened)
	}
}

func TestQuotaPauseGenerationPreventsStaleReset(t *testing.T) {
	start := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clk := newFakeClock(start)
	qp := NewQuotaPause(clk.Now)

	// Two concurrent requests enter at generation 0.
	genA, err := qp.Allow()
	if err != nil || genA != 0 {
		t.Fatalf("genA = (%d, %v)", genA, err)
	}
	genB, err := qp.Allow()
	if err != nil || genB != 0 {
		t.Fatalf("genB = (%d, %v)", genB, err)
	}

	// Request B hits 99991403 and opens a 1h pause (generation -> 1).
	resume1, opened := qp.RecordRefusal()
	if !opened {
		t.Fatal("expected pause to open")
	}

	// Request A (started before refusal) succeeds and reports its stale generation 0.
	// It must NOT clear the active pause or reset the backoff ladder.
	qp.RecordSuccess(genA)
	if _, err := qp.Allow(); err == nil {
		t.Fatal("stale RecordSuccess cleared active pause")
	}

	// Advance past the 1h window; next refusal must step up to 2h, proving attempts was not reset.
	clk.Advance(time.Hour)
	resume2, opened := qp.RecordRefusal()
	if !opened || !resume2.Equal(resume1.Add(2*time.Hour)) {
		t.Fatalf("second refusal = (%v, %v), want (%v, true)", resume2, opened, resume1.Add(2*time.Hour))
	}
}

func TestQuotaPauseNilAndConcurrency(t *testing.T) {
	var nilPause *QuotaPause
	if gen, err := nilPause.Allow(); gen != 0 || err != nil {
		t.Fatalf("nil Allow = (%d, %v)", gen, err)
	}
	nilPause.RecordSuccess(0)
	if at, opened := nilPause.RecordRefusal(); !at.IsZero() || opened {
		t.Fatalf("nil RecordRefusal = (%v, %v)", at, opened)
	}
	if rem := nilPause.Remaining(); rem != 0 {
		t.Fatalf("nil Remaining = %v", rem)
	}

	clk := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	qp := NewQuotaPause(clk.Now)
	var wg sync.WaitGroup
	var openedCount int64
	var mu sync.Mutex
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if gen, err := qp.Allow(); err == nil {
				if _, opened := qp.RecordRefusal(); opened {
					mu.Lock()
					openedCount++
					mu.Unlock()
				}
				qp.RecordSuccess(gen)
			}
			_ = qp.Remaining()
		}()
	}
	wg.Wait()
	if openedCount != 1 {
		t.Fatalf("openedCount = %d, want 1", openedCount)
	}
}

func TestWritePacerBurstRefillAndCancelRefund(t *testing.T) {
	start := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clk := newFakeClock(start)
	var waited []time.Duration
	pacer := NewWritePacer(10, 2, clk.Now).WithWait(func(ctx context.Context, d time.Duration) error {
		waited = append(waited, d)
		return ctx.Err()
	})

	ctx := context.Background()
	// Burst of 2 passes immediately with no wait.
	for i := range 2 {
		if err := pacer.Wait(ctx); err != nil {
			t.Fatalf("burst call %d: %v", i, err)
		}
	}
	if len(waited) != 0 {
		t.Fatalf("burst waited %v, want none", waited)
	}

	// 3rd call waits 100ms (1/10s).
	if err := pacer.Wait(ctx); err != nil {
		t.Fatalf("3rd call: %v", err)
	}
	if len(waited) != 1 || waited[0] != 100*time.Millisecond {
		t.Fatalf("waited = %v, want [100ms]", waited)
	}

	// 4th call without advancing clock waits 200ms; simulate cancellation during wait and verify token refund.
	waited = nil
	cancelErr := errors.New("canceled during wait")
	pacer.WithWait(func(_ context.Context, d time.Duration) error {
		waited = append(waited, d)
		return cancelErr
	})
	if err := pacer.Wait(ctx); !errors.Is(err, cancelErr) {
		t.Fatalf("canceled wait err = %v, want %v", err, cancelErr)
	}
	if len(waited) != 1 || waited[0] != 200*time.Millisecond {
		t.Fatalf("canceled waited = %v, want [200ms]", waited)
	}

	// Advance 200ms: tokens refill from -1 to +1 (because canceled token was refunded), so next call needs 0 wait.
	clk.Advance(200 * time.Millisecond)
	waited = nil
	pacer.WithWait(func(_ context.Context, d time.Duration) error {
		waited = append(waited, d)
		return nil
	})
	if err := pacer.Wait(ctx); err != nil {
		t.Fatalf("post-refund call: %v", err)
	}
	if len(waited) != 0 {
		t.Fatalf("post-refund waited = %v, want none", waited)
	}
}

func TestWritePacerDisabledAndRealContextCancel(t *testing.T) {
	// Disabled pacer (qps <= 0) never blocks, but still honors a canceled context.
	disabled := NewWritePacer(0, 0, nil)
	if err := disabled.Wait(context.Background()); err != nil {
		t.Fatalf("disabled Wait = %v", err)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if !errors.Is(disabled.Wait(canceledCtx), context.Canceled) {
		t.Fatal("disabled Wait ignored canceled context")
	}

	// Real timer wait respects context cancellation promptly.
	pacer := NewWritePacer(0.1, 1, nil)
	if err := pacer.Wait(context.Background()); err != nil {
		t.Fatalf("first burst token = %v", err)
	}
	shortCtx, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if err := pacer.Wait(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("real timer cancel err = %v, want DeadlineExceeded", err)
	}
}

func TestWritePacerConcurrency(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	pacer := NewWritePacer(DefaultWriteQPS, DefaultWriteBurst, clk.Now).WithWait(func(context.Context, time.Duration) error {
		return nil
	})
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := pacer.Wait(context.Background()); err != nil {
				t.Errorf("Wait: %v", err)
			}
		}()
	}
	wg.Wait()
}

func TestIsWriteMethod(t *testing.T) {
	for _, m := range []string{http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete} {
		if !IsWriteMethod(m) {
			t.Errorf("IsWriteMethod(%q) = false, want true", m)
		}
	}
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		if IsWriteMethod(m) {
			t.Errorf("IsWriteMethod(%q) = true, want false", m)
		}
	}
}
