package kb

import (
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"weak"
)

// NewCacheExpiryTimer schedules a sweep without extending the lifetime of
// the cache or its enclosing engine. The callback must not capture owner.
func NewCacheExpiryTimer[T any](owner *T, delay time.Duration, sweep func(*T)) *time.Timer {
	ref := weak.Make(owner)
	return time.AfterFunc(delay, func() {
		if cache := ref.Value(); cache != nil {
			sweep(cache)
		}
	})
}

// The six local ceilings total 520 MiB. Keep each available to a busy
// layer, but bound their combined charges across all stores and engines.
var processCacheBudget = sync.OnceValue(func() *cacheBudget {
	return &cacheBudget{limit: itemMetaEnvLimit("KB_TOTAL_CACHE_BYTES", 384<<20)}
})

type cacheBudget struct {
	limit int64
	used  atomic.Int64
}

// One charge per independently locked cache or shard. Only the owner
// changes its charge. No operation takes another cache's lock.
type cacheCharge struct {
	budget *cacheBudget
	held   *atomic.Int64
}

// resize reserves up to want bytes before publication. The caller evicts
// locally to the grant and returns any rounding remainder before unlocking.
func (c *cacheCharge) resize(want int64) int64 {
	if want < 0 {
		want = 0
	}
	if c.held == nil {
		if want == 0 {
			return 0
		}
		if c.budget == nil {
			c.budget = processCacheBudget()
		}
		c.held = new(atomic.Int64)
		// A short-lived store or engine can disappear with live entries.
		// The cleanup holds only its detached counter and the shared budget.
		b := c.budget
		runtime.AddCleanup(c, func(held *atomic.Int64) { b.used.Add(-held.Load()) }, c.held)
	}
	defer runtime.KeepAlive(c)
	old := c.held.Load()
	if want <= old {
		if want < old {
			c.budget.used.Add(want - old)
			c.held.Store(want)
		}
		return want
	}
	for {
		used := c.budget.used.Load()
		add := min(want-old, c.budget.limit-used)
		if add <= 0 {
			return old
		}
		if c.budget.used.CompareAndSwap(used, used+add) {
			c.held.Store(old + add)
			return old + add
		}
	}
}
