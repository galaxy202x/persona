package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

// fakeWait records requested delays and never sleeps.
type fakeWait struct {
	delays []time.Duration
}

func (f *fakeWait) wait(ctx context.Context, d time.Duration) error {
	f.delays = append(f.delays, d)
	return ctx.Err()
}

func TestRetrySameDeviceBackoffThenSuccess(t *testing.T) {
	c := NewClient("key", t.TempDir())
	fw := &fakeWait{}
	c.waitDelay = fw.wait

	var refreshes []bool
	calls := 0
	text, err := c.retry(context.Background(), func(refresh bool) (string, error) {
		calls++
		refreshes = append(refreshes, refresh)
		if calls < 3 {
			return "", &upstreamError{messageType: "SessionFailed", code: deviceNotReadyCode}
		}
		return "ok", nil
	})
	if err != nil || text != "ok" {
		t.Fatalf("text=%q err=%v", text, err)
	}
	if calls != 3 {
		t.Fatalf("calls=%d want 3", calls)
	}
	for _, r := range refreshes {
		if r {
			t.Fatalf("must reuse the same device_id before re-registering: %v", refreshes)
		}
	}
	if len(fw.delays) != 2 || fw.delays[0] != 1500*time.Millisecond || fw.delays[1] != 3*time.Second {
		t.Fatalf("delays=%v", fw.delays)
	}
}

func TestRetryReregisterOnlyAfterSameDeviceExhausted(t *testing.T) {
	c := NewClient("key", t.TempDir())
	fw := &fakeWait{}
	c.waitDelay = fw.wait

	var refreshes []bool
	calls := 0
	_, err := c.retry(context.Background(), func(refresh bool) (string, error) {
		calls++
		refreshes = append(refreshes, refresh)
		if refresh {
			// First attempt with the new device succeeds.
			return "fresh", nil
		}
		return "", &upstreamError{messageType: "TaskFailed", code: deviceNotReadyCode}
	})
	if err != nil {
		t.Fatal(err)
	}
	// 4 same-device attempts (1 + 3 backoff), then exactly one refresh=true,
	// after which the fresh device succeeds.
	if calls != 5 {
		t.Fatalf("calls=%d want 5", calls)
	}
	want := []bool{false, false, false, false, true}
	if len(refreshes) != len(want) {
		t.Fatalf("refreshes=%v", refreshes)
	}
	for i, w := range want {
		if refreshes[i] != w {
			t.Fatalf("refreshes=%v want %v", refreshes, want)
		}
	}
	// Same-device schedule is 1.5s, 3s, 5s; re-registration itself waits via
	// device() in production, and the closure receives refresh directly.
	if len(fw.delays) != 3 || fw.delays[2] != 5*time.Second {
		t.Fatalf("delays=%v", fw.delays)
	}
}

func TestRetryReregisterReusesNewDevice(t *testing.T) {
	c := NewClient("key", t.TempDir())
	fw := &fakeWait{}
	c.waitDelay = fw.wait

	var refreshes []bool
	calls := 0
	_, err := c.retry(context.Background(), func(refresh bool) (string, error) {
		calls++
		refreshes = append(refreshes, refresh)
		// Old device never works; new device also needs one retry, but must
		// NOT register again on that retry.
		return "", &upstreamError{messageType: "SessionFailed", code: deviceNotReadyCode}
	})
	if err == nil {
		t.Fatal("expected device-not-ready error")
	}
	var notReady *deviceNotReadyError
	if !errors.As(err, &notReady) {
		t.Fatalf("want deviceNotReadyError, got %T %v", err, err)
	}
	// 4 old-device attempts + 1 registration + 2 new-device reuse attempts.
	if calls != 7 {
		t.Fatalf("calls=%d want 7", calls)
	}
	refreshCount := 0
	for _, r := range refreshes {
		if r {
			refreshCount++
		}
	}
	if refreshCount != 1 {
		t.Fatalf("exactly one re-registration, got %d: %v", refreshCount, refreshes)
	}
	// Total waits stay within ~15s: 1.5+3+5 + 1.5+3 = 14s.
	var total time.Duration
	for _, d := range fw.delays {
		total += d
	}
	if total > 15*time.Second {
		t.Fatalf("total wait %v exceeds 15s", total)
	}
}

func TestRetryOtherErrorsFailImmediately(t *testing.T) {
	c := NewClient("key", t.TempDir())
	fw := &fakeWait{}
	c.waitDelay = fw.wait

	calls := 0
	_, err := c.retry(context.Background(), func(bool) (string, error) {
		calls++
		return "", &upstreamError{messageType: "SessionFailed", code: 40000001}
	})
	if err == nil || calls != 1 || len(fw.delays) != 0 {
		t.Fatalf("err=%v calls=%d delays=%v", err, calls, fw.delays)
	}
}

func TestRetryContextCanceled(t *testing.T) {
	c := NewClient("key", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	c.waitDelay = func(ctx context.Context, d time.Duration) error {
		cancel()
		return ctx.Err()
	}
	calls := 0
	_, err := c.retry(ctx, func(bool) (string, error) {
		calls++
		return "", &upstreamError{messageType: "SessionFailed", code: deviceNotReadyCode}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}
}
