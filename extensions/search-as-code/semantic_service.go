package main

import (
	"context"
	"os"
	"sync"
	"time"
)

// vecService owns the hub's central vector index (vectors.go) for the current settings and keeps it fresh: its
// own computer's sessions and the synced index of every picked computer.
type vecService struct {
	mu                sync.Mutex
	dir               string
	mode, url, model  string
	idx               *vectorIndex
	lastRefresh       time.Time
	refreshEveryLocal time.Duration
	// readOnly: another process (the hub's extension) owns the index file; never refresh or write it, but load
	// it again once that process has saved it since (loaded is the file as it was when last loaded).
	readOnly bool
	loaded   stamp
	// pacer gives way to the host's foreground in the periodic loop (pressure.go); nil: no hub, L0. Set before the
	// loop starts; guarded by mu because a re-initialized app may still have its previous loop winding down.
	pacer *hostPacer
	// afterCommit and beforeLastRefresh are deterministic commit-window test hooks, nil in production.
	afterCommit, beforeLastRefresh func()
}

const vecRefreshEvery = 5 * time.Minute

func newVecService() *vecService { return &vecService{refreshEveryLocal: 2 * time.Minute} }

// Detach any in-flight refresh before removing indexes. A refresh that finishes
// later must not write the previous sources back to the same file.
func (v *vecService) detachIndex() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if idx := v.idx; idx != nil {
		idx.saveMu.Lock()
		idx.path = ""
		idx.saveMu.Unlock()
		v.idx = nil
	}
}

// configure applies the settings; a change of embedder opens that embedder's index (each has its own file).
func (v *vecService) configure(dir, mode, url, model string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.idx != nil && v.dir == dir && v.mode == mode && v.url == url && v.model == model {
		return
	}
	v.dir, v.mode, v.url, v.model = dir, mode, url, model
	v.idx, v.lastRefresh = nil, time.Time{}
	if emb := newEmbedder(mode, url, model); emb != nil {
		if dir != "" {
			v.loaded = vecFileStamp(vectorPath(dir, emb)) // before the load: a save in between is loaded next time
		}
		v.idx = openVectorIndex(dir, emb)
	}
}

// vecFileStamp is the modification time and size of path (zero when it is missing or not a regular file).
func vecFileStamp(path string) stamp {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return stamp{}
	}
	return stamp{mod: fi.ModTime(), size: fi.Size()}
}

// reloadIfChanged loads a read-only index again when its file changed since it was last loaded: one stat per
// search (the owning process replaces the file atomically when it saves).
func (v *vecService) reloadIfChanged() {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.readOnly || v.idx == nil || v.idx.path == "" {
		return
	}
	if cur := vecFileStamp(v.idx.path); cur != v.loaded {
		v.loaded = cur
		v.idx = openVectorIndex(v.dir, v.idx.emb)
	}
}

func (v *vecService) index() *vectorIndex {
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.idx
}

// refresh indexes the hub's sessions and the synced sessions of the picked computers, then saves the index.
func (v *vecService) refresh(ctx context.Context, st *State, f *fleet) error {
	return v.refreshAt(ctx, st, f, pace{})
}

// refreshAt is refresh at the given host pressure pace (pressure.go).
func (v *vecService) refreshAt(ctx context.Context, st *State, f *fleet, pc pace) error {
	idx := v.index()
	if idx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	local, _ := loadSessionsContext(ctx, st)
	if err := ctx.Err(); err != nil {
		return err
	}
	sets := []sessionSet{{Machine: "", Sessions: local}}
	if f.hasRemote() {
		for _, t := range f.targets(ctx) {
			if err := ctx.Err(); err != nil {
				return err
			}
			if t.Local {
				continue
			}
			if c := f.loadCache(t.ID); c != nil {
				sets = append(sets, sessionSet{Machine: t.ID, Sessions: c.Sessions})
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	committed, err := idx.refreshPaced(ctx, sets, pc)
	if !committed {
		// No commit: no save and no lastRefresh update. In particular, cancellation before the index's single
		// linearization point leaves both memory and disk untouched.
		return err
	}
	// The index committed before any later cancellation. Do not reclassify the outcome in a subsequent window:
	// finish the save and timestamp consistently with that committed in-memory state.
	if v.afterCommit != nil {
		v.afterCommit()
	}
	if serr := idx.save(); err == nil {
		err = serr
	}
	if v.beforeLastRefresh != nil {
		v.beforeLastRefresh()
	}
	v.mu.Lock()
	if v.idx == idx {
		v.lastRefresh = time.Now()
	}
	v.mu.Unlock()
	return err
}

// freshEnough refreshes the index before a search when it is built in (hashing is cheap) and older than a
// couple of minutes; an index with an embedding endpoint is refreshed in the background only.
func (v *vecService) freshEnough(ctx context.Context, st *State, f *fleet) {
	idx := v.index()
	if idx == nil {
		return
	}
	if _, ok := idx.emb.(hashEmbedder); !ok {
		return
	}
	v.mu.Lock()
	stale := !v.readOnly && time.Since(v.lastRefresh) > v.refreshEveryLocal
	v.mu.Unlock()
	if stale {
		_ = v.refresh(ctx, st, f)
	}
}

// loop refreshes shortly after start and then every vecRefreshEvery, until stop closes. Each refresh gives way to
// the host's foreground by the hub's pressure grade: L1 embeds fewer exchanges in smaller, spaced batches; L2 skips
// the refresh and asks again no sooner than retry_after_ms.
func (v *vecService) loop(stop chan struct{}, st func() *State, f *fleet) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-stop
		cancel()
	}()
	first := time.NewTimer(20 * time.Second)
	defer first.Stop()
	tick := time.NewTicker(vecRefreshEvery)
	defer tick.Stop()
	v.runLoop(ctx, stop, first.C, tick.C, st, f, v.getPacer())
}

func (v *vecService) setPacer(p *hostPacer) {
	if v == nil {
		return
	}
	v.mu.Lock()
	v.pacer = p
	v.mu.Unlock()
}

func (v *vecService) getPacer() *hostPacer {
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.pacer
}

// runLoop is loop over the given timers (tests drive them) and the given pacer; it returns when stop closes or ctx ends.
func (v *vecService) runLoop(ctx context.Context, stop chan struct{}, first, every <-chan time.Time, st func() *State, f *fleet, pacer *hostPacer) {
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-first:
			first = nil // a timer fires once; never select it again
		case <-every:
		}
		pc := pacer.decide(ctx)
		if pc.Skip {
			continue
		}
		if s := st(); s != nil {
			_ = v.refreshAt(ctx, s, f, pc)
		}
	}
}

// hints runs the vector stage of a search over the given computers (keys of targets; "" the hub's own).
//
// Targets were resolved from the program's machine filter already (the hub's own computer answering to its
// alias among them), so the vector stage keeps to exactly those computers rather than matching the filter
// against each session again: the hub's sessions carry no machine id and would answer to hub only.
func (v *vecService) hints(ctx context.Context, st *State, f *fleet, prog SearchProgram, now time.Time, targets []target) semanticResult {
	v.reloadIfChanged()
	idx := v.index()
	if idx == nil {
		return semanticResult{}
	}
	v.freshEnough(ctx, st, f)
	names := map[string]string{"": localMachineName}
	allowed := map[string]bool{}
	for _, t := range targets {
		if t.Local {
			allowed[""] = true
			names[""] = t.Name
		} else {
			allowed[t.ID] = true
			names[t.ID] = t.Name
		}
	}
	if len(targets) == 0 {
		allowed[""] = true
	} else if programMachine(prog) != "" {
		prog = retargetMachine(prog, "")
	}
	return idx.semanticHints(ctx, prog, now, func(id string) string { return names[id] }, func(id string) bool { return allowed[id] })
}

func (r semanticResult) apply(res *ExecutionResult) *ExecutionResult {
	if r.enabled && res != nil {
		prependTrace(res, r.trace)
		if r.hints != nil {
			res.Semantic = true
		}
	}
	return res
}
