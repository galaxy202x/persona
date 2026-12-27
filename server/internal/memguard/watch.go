package memguard

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime/metrics"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	checkEvery = time.Minute
	// cooldown keeps a process that stays above its threshold from writing a snapshot every minute: the first one
	// shows where the memory went, and later ones only after it had time to change.
	cooldown = 10 * time.Minute
	// keep is how many snapshots the directory holds; the oldest go when a new one is written.
	keep         = 5
	heapSuffix   = ".heap.pprof"
	stacksSuffix = ".goroutines.txt"
	stampLayout  = "20060102T150405Z"
)

// snapshotStem is the name of a snapshot's file without its suffix, when name is one a watcher writes:
// <UTC time>-<role>-<pid><suffix>. The names sort by time across processes, and pruning never touches another file in
// the directory.
func snapshotStem(name string) (string, bool) {
	stem, ok := strings.CutSuffix(name, heapSuffix)
	if !ok {
		stem, ok = strings.CutSuffix(name, stacksSuffix)
	}
	stamp, rest, _ := strings.Cut(stem, "-")
	_, err := time.Parse(stampLayout, stamp)
	cut := strings.LastIndexByte(rest, '-')
	return stem, ok && err == nil && len(stamp) == len(stampLayout) && cut > 0 && isDigits(rest[cut+1:])
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// usage is one reading of the process's memory and GC activity from runtime/metrics (no stop-the-world): inUse is what
// the soft limit counts (every mapped byte the runtime has not given back), live is the heap that survived the last
// collection, and heapAlloc is the currently allocated heap objects (equivalent to runtime.MemStats.HeapAlloc).
type usage struct {
	inUse           uint64
	live            uint64
	heapAlloc       uint64
	nextGC          uint64
	totalAlloc      uint64
	numGC           uint64
	gcCPUSeconds    float64
	totalCPUSeconds float64
	goroutines      uint64
}

// watcher is one process's guard: the snapshot threshold it measures against, when it last wrote a snapshot, and its
// sustained live-heap vs soft-limit monitor. Safe for concurrent step calls.
type watcher struct {
	dir, role string
	pid       int
	threshold uint64
	now       func() time.Time
	read      func() usage
	softLimit func() int64
	write     func(base string) error
	logf      func(string, ...any)

	mu           sync.Mutex
	last         time.Time // zero: none yet
	lastSnapshot string    // stem of the newest written snapshot, empty when none
	liveAlert    *liveHeapMonitor
}

func newWatcher(role, dir string, threshold int64, alertPolicy liveHeapPolicy, logf func(string, ...any)) *watcher {
	w := &watcher{
		dir:       dir,
		role:      role,
		pid:       os.Getpid(),
		threshold: uint64(max(threshold, 0)),
		now:       time.Now,
		read:      readUsage,
		softLimit: readSoftLimit,
		write:     writeSnapshot,
		logf:      logf,
	}
	if alertPolicy.enabled() {
		w.liveAlert = newLiveHeapMonitor(role, alertPolicy, logf)
	}
	return w
}

func (w *watcher) run(ctx context.Context) {
	t := time.NewTicker(checkEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.step()
		}
	}
}

// step reads memory once, writes a snapshot when memory in use passes the snapshot threshold and cooldown has elapsed,
// and evaluates live heap against the active GOMEMLIMIT soft limit.
func (w *watcher) step() {
	u := w.read()
	now := w.now()
	snap := w.maybeSnapshot(now, u)
	if w.liveAlert != nil && w.softLimit != nil {
		w.liveAlert.observe(now, w.softLimit(), u, snap)
	}
}

func (w *watcher) maybeSnapshot(now time.Time, u usage) string {
	w.mu.Lock()
	if w.threshold == 0 || w.dir == "" || u.inUse < w.threshold || (!w.last.IsZero() && !now.Before(w.last) && now.Sub(w.last) < cooldown) {
		snap := w.lastSnapshot
		w.mu.Unlock()
		return snap
	}
	w.last = now
	name := fmt.Sprintf("%s-%s-%d", now.UTC().Format(stampLayout), w.role, w.pid)
	w.mu.Unlock()

	err := os.MkdirAll(w.dir, 0o700)
	if err == nil {
		err = w.write(filepath.Join(w.dir, name))
	}
	if err != nil {
		if w.logf != nil {
			w.logf("memguard: %d MiB in use (live heap %d MiB, %d goroutines) is past %d MiB; the snapshot failed: %v",
				u.inUse/mib, u.live/mib, u.goroutines, w.threshold/mib, err)
		}
		w.mu.Lock()
		snap := w.lastSnapshot
		w.mu.Unlock()
		return snap
	}
	removed := prune(w.dir, keep)
	w.mu.Lock()
	w.lastSnapshot = name
	w.mu.Unlock()
	if w.logf != nil {
		w.logf("memguard: %d MiB in use (live heap %d MiB, %d goroutines) is past %d MiB; wrote snapshot %s (heap and goroutines), removed %d older",
			u.inUse/mib, u.live/mib, u.goroutines, w.threshold/mib, name, removed)
	}
	return name
}

// readUsage reads the runtime's own metrics: no stop-the-world, unlike runtime.ReadMemStats.
func readUsage() usage {
	samples := []metrics.Sample{
		{Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
		{Name: "/gc/heap/live:bytes"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/gc/heap/goal:bytes"},
		{Name: "/gc/heap/allocs:bytes"},
		{Name: "/gc/cycles/total:gc-cycles"},
		{Name: "/cpu/classes/gc/total:cpu-seconds"},
		{Name: "/cpu/classes/total:cpu-seconds"},
		{Name: "/sched/goroutines:goroutines"},
	}
	metrics.Read(samples)
	u64 := func(i int) uint64 {
		if samples[i].Value.Kind() != metrics.KindUint64 {
			return 0
		}
		return samples[i].Value.Uint64()
	}
	f64 := func(i int) float64 {
		if samples[i].Value.Kind() != metrics.KindFloat64 {
			return 0
		}
		v := samples[i].Value.Float64()
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return 0
		}
		return v
	}
	total, released := u64(0), u64(1)
	return usage{
		inUse:           total - min(released, total),
		live:            u64(2),
		heapAlloc:       u64(3),
		nextGC:          u64(4),
		totalAlloc:      u64(5),
		numGC:           u64(6),
		gcCPUSeconds:    f64(7),
		totalCPUSeconds: f64(8),
		goroutines:      u64(9),
	}
}

// writeSnapshot writes base's heap profile and its goroutines' stacks, grouped with their counts (debug 1: function
// names and source lines, never argument values), each file readable by the user alone.
func writeSnapshot(base string) error {
	heap := func(f *os.File) error { return pprof.WriteHeapProfile(f) }
	stacks := func(f *os.File) error { return pprof.Lookup("goroutine").WriteTo(f, 1) }
	return errors.Join(writeFile(base+heapSuffix, heap), writeFile(base+stacksSuffix, stacks))
}

func writeFile(name string, fill func(*os.File) error) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(fill(f), f.Close())
}

// prune removes all but the newest n snapshots in dir (both files of each) and says how many snapshots it removed.
func prune(dir string, n int) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	files := map[string][]string{} // by snapshot: its files
	for _, e := range entries {
		if stem, ok := snapshotStem(e.Name()); ok && e.Type().IsRegular() {
			files[stem] = append(files[stem], e.Name())
		}
	}
	stems := make([]string, 0, len(files))
	for stem := range files {
		stems = append(stems, stem)
	}
	slices.Sort(stems)
	removed := 0
	for _, stem := range stems[:max(0, len(stems)-n)] {
		for _, name := range files[stem] {
			_ = os.Remove(filepath.Join(dir, name))
		}
		removed++
	}
	return removed
}
