//go:build !windows

package policyrefresh_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

func BenchmarkNodeHooksExpiredPolicyBurst8(b *testing.B) {
	const sid = "11111111-1111-4111-8111-111111111111"
	const callers = 8

	baseTime := time.Now().UTC().Truncate(time.Second)
	var nowNano atomic.Int64
	nowNano.Store(baseTime.UnixNano())
	b.Cleanup(execpolicy.SetRefreshClockForTest(func() time.Time {
		return time.Unix(0, nowNano.Load())
	}))

	cfg := gatePolicyConfig(
		proto.LarkRule{Method: "POST", Path: "/allowed", Action: "allow"},
		proto.LarkRule{Method: "POST", Path: "/denied", Action: "deny"},
	)

	var (
		mu      sync.Mutex
		release chan struct{}
	)
	h := newHookPolicyHarness(b, func(ctx context.Context, _ int) (proto.AssistantLark, error) {
		mu.Lock()
		ch := release
		mu.Unlock()
		if ch != nil {
			select {
			case <-ch:
			case <-ctx.Done():
				return proto.AssistantLark{}, ctx.Err()
			}
		}
		return cfg, nil
	})

	// Seed an initial verified snapshot at baseTime.
	seedCtx, seedCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if dec, err := h.preToolBash(seedCtx, sid, `ex POST /allowed '{}'`); err != nil || dec != "allow" {
		seedCancel()
		b.Fatalf("seed hook = (%q, %v), want (\"allow\", nil)", dec, err)
	}
	seedCancel()

	startCalls := h.calls()
	curTime := baseTime

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		curTime = curTime.Add(2 * time.Minute)
		nowNano.Store(curTime.UnixNano())
		rel := make(chan struct{})
		var relOnce sync.Once
		unblock := func() { relOnce.Do(func() { close(rel) }) }
		mu.Lock()
		release = rel
		mu.Unlock()
		restoreObs := execpolicy.SetRefreshObserverForTest(func(waiters int) {
			if waiters == callers {
				unblock()
			}
		}, nil, nil)
		startGate := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(callers)
		b.StartTimer()
		for i := range callers {
			cmd := `ex POST /allowed '{}'`
			if i%2 == 1 {
				cmd = `ex POST /denied '{}'`
			}
			go func(command string) {
				defer wg.Done()
				<-startGate
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, _ = h.preToolBash(ctx, sid, command)
			}(cmd)
		}
		close(startGate)
		wg.Wait()
		b.StopTimer()
		unblock()
		restoreObs()
	}
	totalRPCs := h.calls() - startCalls
	b.ReportMetric(float64(totalRPCs)/float64(max(b.N, 1)), "rpcs/op")
}

// BenchmarkNodeHooksInvalidatedPolicyBurst8 measures an 8-way concurrent hook
// burst after explicit policy invalidation without relying on test-only clock
// or observer hooks, enabling direct before/after comparison against baseline.
func BenchmarkNodeHooksInvalidatedPolicyBurst8(b *testing.B) {
	const sid = "11111111-1111-4111-8111-111111111111"
	const callers = 8

	cfg := gatePolicyConfig(
		proto.LarkRule{Method: "POST", Path: "/allowed", Action: "allow"},
		proto.LarkRule{Method: "POST", Path: "/denied", Action: "deny"},
	)

	h := newHookPolicyHarness(b, func(context.Context, int) (proto.AssistantLark, error) {
		return cfg, nil
	})

	startCalls := h.calls()

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		h.invalidate()
		startGate := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(callers)
		b.StartTimer()
		for i := range callers {
			cmd := `ex POST /allowed '{}'`
			if i%2 == 1 {
				cmd = `ex POST /denied '{}'`
			}
			go func(command string) {
				defer wg.Done()
				<-startGate
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, _ = h.preToolBash(ctx, sid, command)
			}(cmd)
		}
		close(startGate)
		wg.Wait()
	}
	b.StopTimer()
	totalRPCs := h.calls() - startCalls
	b.ReportMetric(float64(totalRPCs)/float64(max(b.N, 1)), "rpcs/op")
}
