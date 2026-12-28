package execpolicy

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func BenchmarkRefreshExpiredBurst8(b *testing.B) {
	const callers = 8
	var store PolicyStore
	cfg := testGateConfig("/bench", "allow")
	staleAt := time.Now().Add(-2 * time.Minute)
	var totalRPCs atomic.Int64

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		_, _, _ = store.Publish(store.Snapshot(), cfg, staleAt)
		startGate := make(chan struct{})
		release := make(chan struct{})
		var attached atomic.Int32
		var relOnce sync.Once
		restore := SetRefreshObserverForTest(func(waiters int) {
			if waiters == callers {
				relOnce.Do(func() { close(release) })
			}
		}, nil, nil)
		var wg sync.WaitGroup
		wg.Add(callers)
		b.StartTimer()
		for range callers {
			go func() {
				defer wg.Done()
				<-startGate
				_ = Refresh(
					context.Background(),
					&store,
					10*time.Second,
					time.Minute,
					func() (string, uint64, bool, bool) { return "conn-bench", 1, true, true },
					func(context.Context, string) (proto.AssistantLark, error) {
						totalRPCs.Add(1)
						<-release
						return cfg, nil
					},
					nil,
					nil,
					nil,
				)
				attached.Add(1)
			}()
		}
		close(startGate)
		wg.Wait()
		b.StopTimer()
		restore()
	}
	b.ReportMetric(float64(totalRPCs.Load())/float64(max(b.N, 1)), "rpcs/op")
}

func BenchmarkRefreshFreshFastPath(b *testing.B) {
	var store PolicyStore
	cfg := testGateConfig("/bench-fresh", "allow")
	_, _, _ = store.Publish(store.Snapshot(), cfg, time.Now())

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		snap := store.Snapshot()
		if !snap.Fresh(time.Minute) {
			b.Fatal("expected fresh snapshot")
		}
	}
}
