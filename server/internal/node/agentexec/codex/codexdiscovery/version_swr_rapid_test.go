package codexdiscovery

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type swrMemInfo struct{ mod time.Time }

func (i swrMemInfo) Name() string       { return "codex" }
func (i swrMemInfo) Size() int64        { return 10 }
func (i swrMemInfo) Mode() os.FileMode  { return 0o755 }
func (i swrMemInfo) ModTime() time.Time { return i.mod }
func (i swrMemInfo) IsDir() bool        { return false }
func (i swrMemInfo) Sys() any           { return nil }

// swrReadModel is an independent model of the synchronous Read transition:
// given the slot state and one run outcome, it predicts the returned version
// and the next slot freshness.
type swrReadModel struct {
	stamp   string
	version string
	read    bool
	until   time.Time
}

func (m *swrReadModel) apply(now time.Time, ttl, retry time.Duration, stamp string, runErr error, canceled bool) (string, time.Time) {
	if runErr != nil && canceled {
		return "", m.until // caller gave up: nothing is kept
	}
	if runErr != nil {
		if m.stamp == stamp && m.read {
			m.until = now.Add(retry)
			return m.version, m.until
		}
		m.stamp, m.version, m.read = stamp, "", false
		m.until = now.Add(retry)
		return "", m.until
	}
	m.stamp, m.version, m.read = stamp, "0.167.0", true
	m.until = now.Add(ttl)
	return m.version, m.until
}

// TestRapidVersionSWRReadTransitions drives the synchronous VersionSWR.Read
// with random clocks, stamps, one-shot failures and caller cancellation and
// checks every returned version and freshness instant against an independent
// transition model. The foreground Version entry's stale-background path is
// covered by the deterministic white-box suite; here every transition is
// synchronous and therefore exact.
func TestRapidVersionSWRReadTransitions(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "80")
	rapid.Check(t, func(rt *rapid.T) {
		ttl := time.Duration(rapid.Int64Range(1, 120).Draw(rt, "ttl-ms")) * time.Millisecond
		retry := time.Duration(rapid.Int64Range(1, 60).Draw(rt, "retry-ms")) * time.Millisecond
		now := time.Unix(1_700_000_000, 0)
		stamp := "exe\x00mod\x001"
		var failOnce bool
		swr := NewVersionSWR(
			WithSWRClock(func() time.Time { return now }),
			WithSWRWindows(ttl, retry, time.Second),
			WithSWRStat(func(string) (os.FileInfo, error) { return swrMemInfo{mod: now}, nil }),
			WithSWRRunner(func(ctx context.Context, _ string) ([]byte, error) {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if failOnce {
					failOnce = false
					return nil, errors.New("boom")
				}
				return []byte("codex-cli 0.167.0\n"), nil
			}),
		)
		model := &swrReadModel{}

		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for range steps {
			now = now.Add(time.Duration(rapid.Int64Range(-150, 500).Draw(rt, "jump-ms")) * time.Millisecond)
			kind := rapid.IntRange(0, 3).Draw(rt, "kind")
			ctx := context.Background()
			var runErr error
			canceled := false
			switch kind {
			case 0: // successful run
			case 1: // failed run
				failOnce = true
				runErr = errors.New("boom")
			case 2: // caller already canceled
				canceled = true
				runErr = context.Canceled
				cancelCtx, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelCtx
			case 3: // stamp change
				stamp = "exe\x00mod-" + rapid.StringMatching(`[0-9]+`).Draw(rt, "mod") + "\x002"
			}
			got := swr.Read(ctx, "/usr/bin/codex", stamp)
			want, wantUntil := model.apply(now, ttl, retry, stamp, runErr, canceled)
			if got != want {
				rt.Fatalf("Read version = %q want %q kind=%d stamp=%q", got, want, kind, stamp)
			}
			if gotUntil := swr.Until(); !gotUntil.Equal(wantUntil) {
				rt.Fatalf("until = %v want %v kind=%d", gotUntil, wantUntil, kind)
			}
		}

		// Invariant: a successful read makes the next fresh Version answer
		// without invoking the runner again.
		runs := 0
		s := NewVersionSWR(
			WithSWRClock(func() time.Time { return now }),
			WithSWRWindows(ttl, retry, time.Second),
			WithSWRStat(func(string) (os.FileInfo, error) { return swrMemInfo{mod: now}, nil }),
			WithSWRRunner(func(context.Context, string) ([]byte, error) { runs++; return []byte("codex-cli 0.167.0\n"), nil }),
		)
		if v := s.Version(context.Background(), "/usr/bin/codex"); v != "0.167.0" {
			t.Fatalf("first version %q", v)
		}
		for range 5 {
			if v := s.Version(context.Background(), "/usr/bin/codex"); v != "0.167.0" {
				t.Fatalf("fresh cached version %q", v)
			}
		}
		if runs != 1 {
			t.Fatalf("fresh window ran runner %d times, want 1", runs)
		}

		// Backward clock step must invalidate a failed entry's retry backoff immediately.
		failNow := now
		failRuns := 0
		failOnceLocal := true
		fs := NewVersionSWR(
			WithSWRClock(func() time.Time { return failNow }),
			WithSWRWindows(ttl, retry, time.Second),
			WithSWRStat(func(string) (os.FileInfo, error) { return swrMemInfo{mod: now}, nil }),
			WithSWRRunner(func(context.Context, string) ([]byte, error) {
				failRuns++
				if failOnceLocal {
					failOnceLocal = false
					return nil, errors.New("boom")
				}
				return []byte("codex-cli 0.167.0\n"), nil
			}),
		)
		if v := fs.Version(context.Background(), "/usr/bin/codex"); v != "" {
			rt.Fatalf("expected failed version empty, got %q", v)
		}
		failNow = failNow.Add(-retry)
		if v := fs.Version(context.Background(), "/usr/bin/codex"); v != "0.167.0" || failRuns != 2 {
			rt.Fatalf("backward step retry got (%q, runs=%d), want (0.167.0, 2)", v, failRuns)
		}
	})
}

// TestRapidMissingGateClockOracle drives MissingGate across forward/backward clock steps,
// MarkMissing, Expire, and Reset, verifying Missing() against an independent [at, until) oracle.
func TestRapidMissingGateClockOracle(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "80")
	rapid.Check(t, func(rt *rapid.T) {
		retry := time.Duration(rapid.Int64Range(1, 200).Draw(rt, "retry-ms")) * time.Millisecond
		now := time.Unix(1_700_000_000, 0)
		g := NewMissingGate(retry, func() time.Time { return now })

		var mAt, mUntil time.Time
		steps := rapid.IntRange(10, 50).Draw(rt, "steps")
		for range steps {
			switch rapid.IntRange(0, 4).Draw(rt, "op") {
			case 0: // MarkMissing
				g.MarkMissing()
				mAt, mUntil = now, now.Add(retry)
			case 1: // Expire
				g.Expire()
				mAt, mUntil = time.Time{}, time.Time{}
			case 2: // Reset
				g.Reset()
				mAt, mUntil = time.Time{}, time.Time{}
			case 3: // Forward or backward clock step
				now = now.Add(time.Duration(rapid.Int64Range(-retry.Milliseconds()*2, retry.Milliseconds()*2).Draw(rt, "delta-ms")) * time.Millisecond)
			case 4: // Exact boundary step
				if !mUntil.IsZero() {
					now = rapid.SampledFrom([]time.Time{mAt.Add(-time.Nanosecond), mAt, mUntil.Add(-time.Nanosecond), mUntil}).Draw(rt, "boundary")
				}
			}
			want := !mUntil.IsZero() && !now.Before(mAt) && now.Before(mUntil)
			if got := g.Missing(); got != want {
				rt.Fatalf("Missing() = %v, want %v (now=%v at=%v until=%v)", got, want, now, mAt, mUntil)
			}
		}
	})
}
