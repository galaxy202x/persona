package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/memoryrpc"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Memory sources (docs/extensions/extensions.md "Memory sources", #13532, #13586): a memory extension's
// memory_sources contribution answers memory.entries, read here for the assistant's memory assembler, which maps the
// pages (memoryExtensionBatchOf) and decides which entries reach which scene. Every call is bounded, every page's own
// fields are checked before any of it is used, and an extension whose read fails gives no entries this time: never its
// text instead. Once an extension declares the contribution (extension.DeclaresMemorySources), its text outlets are
// no longer delivered directly: its assistant instructions (extensionInstructions), its project and Inbox context
// (projectContext, inboxContext), its connectors' read tools in the assistant's conversations (memoryWithheld), its
// own MCP servers in the assistant (assistantMCPServers) and the skills in its data directory (extensionSkills).

// MemoryReadBounds are the bounds of reading one memory_sources contribution for an assembly; the assistant gives
// them (memory_extension_wire.go), so they are written once.
type MemoryReadBounds struct {
	// PageLimit is the limit each call asks for. MaxPages (when > 0), ReadTimeout and TotalMost bound the complete read, never a prefix.
	PageLimit   int
	MaxPages    int
	ReadTimeout time.Duration
	TotalMost   int
	// CallTimeout bounds one call; AnswerMost is the most bytes one answer may hold.
	CallTimeout time.Duration
	AnswerMost  int
}

// MemorySourceRead is what one memory_sources contribution answered: its pages in the order read, or why none (Err;
// the pages are then empty).
type MemorySourceRead struct {
	Extension, Contribution string
	// Name is the extension's name, what the Inbox's background calls it.
	Name string
	// SceneMatched distinguishes a provider's query results from an unfiltered fallback.
	SceneMatched bool
	Pages        []wire.MemoryEntriesResult
	Err          error
	// Drops aggregates applicability dimensions that could not be decoded at
	// the JSON boundary, keyed "dimension/reason" by entry count. It contains no
	// entry id or text and is logged once per successful source read.
	Drops map[string]int
}

// The bounds of one page as memory.schema.json states them: a page's own fields beyond them fail the answer.
const (
	memoryPageEntriesMost  = memoryrpc.PageEntriesMost
	memoryAfterMost        = memoryrpc.AfterMost
	memorySourceCacheFresh = memoryrpc.SourceCacheFresh
)

// memoryChangedEvent is the optional JSON payload carried by a memory extension's
// "memory.changed" notification (extwire.EventMemoryChanged). All fields are optional so
// simple emitters can send an empty object while delta-aware extensions can scope
// invalidation to one contribution and deduplicate repeated or out-of-order updates via
// a monotonically increasing data_generation.
type memoryChangedEvent struct {
	Contribution   string `json:"contribution,omitempty"`
	DataGeneration uint64 `json:"data_generation,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

type memorySourceKey struct {
	extension    string
	contribution string
}

type memorySourceState struct {
	runtime     *hubExtension
	procGen     uint64
	lastGen     uint64
	dirty       bool
	dirtySeq    uint64
	dirtyReason string
	lastFailed  bool
	cached      MemorySourceRead
	cachedAt    time.Time
	cachedOK    bool
}

type memorySourcesTracker struct {
	mu              sync.Mutex
	entries         map[memorySourceKey]*memorySourceState
	reconfigured    map[memorySourceKey]bool
	targetedPending bool
	now             func() time.Time
	caller          func(extension string) memoryCaller
	procGen         func(*hubExtension) uint64

	// methodMu guards optional-method downgrades and confirmations, keyed by process generation.
	methodMu    sync.Mutex
	methodCache map[memoryMethodCacheKey]memoryMethodCacheState
}

func (t *memorySourcesTracker) procGeneration(hp *hubExtension) uint64 {
	if t.procGen != nil {
		return t.procGen(hp)
	}
	if hp == nil || hp.proc == nil {
		return 0
	}
	return hp.proc.Generation()
}

func (t *memorySourcesTracker) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

func (t *memorySourcesTracker) dropExtension(ids ...string) {
	t.mu.Lock()
	t.targetedPending = false
	for key := range t.entries {
		if slices.Contains(ids, key.extension) {
			delete(t.entries, key)
			if t.reconfigured == nil {
				t.reconfigured = map[memorySourceKey]bool{}
			}
			t.reconfigured[key] = true
		}
	}
	t.mu.Unlock()
	// Take the method cache lock only after releasing the entry lock; the two caches never nest.
	t.dropMethods(ids...)
}

func (t *memorySourcesTracker) markChanged(hp *hubExtension, keys []memorySourceKey, dataGen uint64) bool {
	procGen := t.procGeneration(hp)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.entries == nil {
		t.entries = map[memorySourceKey]*memorySourceState{}
	}
	changed := false
	for _, key := range keys {
		restarted := false
		st := t.entries[key]
		if st == nil {
			st = &memorySourceState{runtime: hp, procGen: procGen}
			t.entries[key] = st
		} else if st.runtime != hp || st.procGen != procGen {
			// A replacement runtime or an in-place host.Proc restart/reconnect starts a fresh
			// data_generation sequence; never reject gen=1 or reuse pre-restart cached entries.
			st.runtime = hp
			st.procGen = procGen
			st.lastGen = 0
			st.cachedOK = false
			restarted = true
		}
		if dataGen > 0 {
			if dataGen <= st.lastGen {
				continue
			}
			st.lastGen = dataGen
		}
		st.dirty = true
		st.dirtySeq++
		st.cachedOK = false
		st.lastFailed = false
		st.dirtyReason = memoryrpc.ChangedDirtyReason(restarted, dataGen)
		changed = true
	}
	if changed {
		t.targetedPending = true
	}
	return changed
}

func (t *memorySourcesTracker) markProcessUp(hp *hubExtension, keys []memorySourceKey) bool {
	procGen := t.procGeneration(hp)
	if procGen == 0 {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	changed := false
	for _, key := range keys {
		st := t.entries[key]
		if st == nil || (st.runtime == hp && st.procGen == procGen) {
			continue
		}
		if st.runtime == hp && st.procGen == 0 && !st.cachedOK && !st.lastFailed {
			st.procGen = procGen
			continue
		}
		st.runtime, st.procGen, st.lastGen = hp, procGen, 0
		st.cachedOK, st.lastFailed, st.dirty = false, false, true
		st.dirtySeq++
		st.dirtyReason = memoryrpc.PullReasonPluginRestart
		changed = true
	}
	if changed {
		t.targetedPending = true
	}
	return changed
}

func (t *memorySourcesTracker) takeTargeted() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	targeted := t.targetedPending
	t.targetedPending = false
	return targeted
}

func (t *memorySourcesTracker) beginRead(key memorySourceKey, hp *hubExtension, targeted, scene bool, now time.Time) (cached MemorySourceRead, reuse bool, seq uint64, procGen uint64, reason string) {
	procGen = t.procGeneration(hp)
	t.mu.Lock()
	defer t.mu.Unlock()
	restarted, reconfigured := false, false
	st := t.entries[key]
	if scene {
		if st == nil {
			return MemorySourceRead{}, false, 0, procGen, memoryrpc.ResolvePullReason(false, false, false, t.reconfigured[key], false, "", time.Time{}, now, memoryrpc.SourceFreshWindow(true))
		}
		if st.runtime != hp || st.procGen != procGen {
			return MemorySourceRead{}, false, st.dirtySeq, procGen, memoryrpc.PullReasonPluginRestart
		}
	} else if st == nil {
		st = &memorySourceState{runtime: hp, procGen: procGen}
		if t.entries == nil {
			t.entries = map[memorySourceKey]*memorySourceState{}
		}
		t.entries[key] = st
		if t.reconfigured[key] {
			reconfigured = true
			delete(t.reconfigured, key)
		}
	} else if st.runtime != hp || st.procGen != procGen {
		st.runtime, st.procGen, st.lastGen = hp, procGen, 0
		st.cachedOK, st.lastFailed, restarted = false, false, true
	}
	// A short scene request can borrow the last good pool across the
	// 15m refresh boundary, up to 2*memorySourceCacheFresh (30m) on the same day.
	fresh := memoryrpc.SourceFreshWindow(scene)
	if memoryrpc.CanReuseSourceCache(targeted, st.dirty, st.cachedOK, st.cachedAt, now, fresh) {
		return cloneMemorySourceRead(st.cached), true, st.dirtySeq, procGen, ""
	}
	reason = memoryrpc.ResolvePullReason(restarted, st.dirty, st.lastFailed, reconfigured, st.cachedOK, st.dirtyReason, st.cachedAt, now, fresh)
	return MemorySourceRead{}, false, st.dirtySeq, procGen, reason
}

func (t *memorySourcesTracker) finishRead(key memorySourceKey, hp *hubExtension, seq, procGen uint64, read MemorySourceRead, now time.Time) {
	curProcGen := t.procGeneration(hp)
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.entries[key]
	initialReady := st != nil && memoryrpc.InitialProcReady(procGen, st.procGen, curProcGen)
	if st == nil || st.runtime != hp || st.dirtySeq != seq || (!(st.procGen == procGen && curProcGen == procGen) && !initialReady) {
		return
	}
	if read.Err != nil {
		st.cachedOK, st.lastFailed = false, true
		return
	}
	if initialReady {
		st.procGen = curProcGen
	}
	st.dirty, st.dirtyReason, st.lastFailed = false, "", false
	st.cached, st.cachedAt, st.cachedOK = cloneMemorySourceRead(read), now, true
}

func cloneMemorySourceRead(r MemorySourceRead) MemorySourceRead {
	r.Pages = slices.Clone(r.Pages)
	r.Drops = maps.Clone(r.Drops)
	return r
}

// memorySourceGeneration changes whenever an extension changes (installed, upgraded, removed, switched, set up), so
// the assistant's cache of what the memory sources answered is read again (memory_extension_source.go there).
var memorySourceGeneration atomic.Uint64

// memorySourcesChanged is told by changed: the memory sources are read again at the next assembly.
func memorySourcesChanged() { memorySourceGeneration.Add(1) }

// memorySourcesConfigChanged drops per-source cache entries for the changed extension and bumps the configuration generation.
func (ps *extensions) memorySourcesConfigChanged(c extension.Change) {
	if ps != nil {
		if c.Old != nil && c.Old.Record.ID != "" && c.Old.Record.ID != c.ID {
			ps.memory.dropExtension(c.ID, c.Old.Record.ID)
		} else {
			ps.memory.dropExtension(c.ID)
		}
	}
	memorySourcesChanged()
}

// MemorySourcesGeneration is the extensions' generation: a different one means a cached read may be out of date.
func (h *Manager) MemorySourcesGeneration() uint64 { return memorySourceGeneration.Load() }

// OnMemorySourcesChanged registers a non-blocking callback invoked whenever a running memory extension reports a
// live data mutation via the "memory.changed" event so downstream caches can refresh immediately without waiting
// for the periodic polling interval.
func (h *Manager) OnMemorySourcesChanged(fn func(context.Context)) {
	if fn == nil {
		h.memorySourcesChangedCb.Store(nil)
		return
	}
	h.memorySourcesChangedCb.Store(&fn)
}

func (h *Manager) notifyMemorySourcesChanged(ctx context.Context) {
	if h == nil {
		return
	}
	if cb := h.memorySourcesChangedCb.Load(); cb != nil && *cb != nil {
		(*cb)(ctx)
	}
}

// memoryChanged handles a running extension's "memory.changed" notification (extwire.EventMemoryChanged): it verifies
// that the sender declares memory_sources, resolves the target contribution(s), deduplicates monotonic data_generation
// values per process instance, invalidates only the affected source(s), and notifies downstream caches to refresh.
func (ps *extensions) memoryChanged(hp *hubExtension, p *extension.Extension, params json.RawMessage) {
	if ps == nil || hp == nil || p == nil {
		return
	}
	id := p.Record.ID
	if !extension.DeclaresMemorySources(p) {
		if hp.memChangedWarned.CompareAndSwap(false, true) {
			ps.logf("plugin %s: memory.changed ignored: extension does not declare memory_sources", id)
		}
		return
	}
	var ev memoryChangedEvent
	if trimmed := strings.TrimSpace(string(params)); trimmed != "" && trimmed != "null" {
		if err := json.Unmarshal(params, &ev); err != nil {
			if hp.memChangedWarned.CompareAndSwap(false, true) {
				ps.logf("plugin %s: memory.changed ignored: malformed params: %v", id, err)
			}
			return
		}
	}
	contrib := strings.TrimSpace(ev.Contribution)
	var keys []memorySourceKey
	for _, src := range ps.reg.MemorySources() {
		if !src.On || src.Extension != id {
			continue
		}
		if contrib != "" && src.Contribution != contrib {
			continue
		}
		keys = append(keys, memorySourceKey{extension: src.Extension, contribution: src.Contribution})
	}
	if len(keys) == 0 {
		if contrib != "" && hp.memChangedWarned.CompareAndSwap(false, true) {
			ps.logf("plugin %s: memory.changed ignored: unknown or disabled contribution %q", id, contrib)
		}
		return
	}
	if !ps.memory.markChanged(hp, keys, ev.DataGeneration) {
		return
	}
	if ps.h != nil {
		ps.h.notifyMemorySourcesChanged(ps.runtimeContext(nil))
	}
}

func (ps *extensions) memorySourceUp(hp *hubExtension, p *extension.Extension) {
	if ps == nil || hp == nil || p == nil || ps.get(p.Record.ID) != hp || !sameExtensionRevision(ps.reg.SnapshotExact(p.Record.ID), p) || !extension.DeclaresMemorySources(p) {
		return
	}
	var keys []memorySourceKey
	for _, src := range ps.reg.MemorySources() {
		if src.On && src.Extension == p.Record.ID {
			keys = append(keys, memorySourceKey{extension: src.Extension, contribution: src.Contribution})
		}
	}
	if len(keys) > 0 && ps.memory.markProcessUp(hp, keys) && ps.h != nil {
		ps.h.notifyMemorySourcesChanged(ps.runtimeContext(nil))
	}
}

// errMemoryNotStarted is the one read before the extensions have started: nothing can be told yet, so the caller asks
// again soon rather than keeping "no memory sources".
var errMemoryNotStarted = errors.New("the extensions have not started")

// MemorySourceReads reads every memory_sources contribution that is on, one after another, by extension id. When
// triggered by a live memory.changed event, unchanged healthy sibling sources whose cached read is still within the
// periodic freshness window are reused so only the invalidated source(s) are re-read; periodic polling and config
// refreshes read every active source. A contribution whose program does not run, or whose read fails, says why and
// is logged; before startup there is one read, failed with errMemoryNotStarted.
func (h *Manager) MemorySourceReads(ctx context.Context, b MemoryReadBounds) []MemorySourceRead {
	return h.memoryReads(ctx, b, nil)
}

// MemorySceneReads asks for candidates. Only unfiltered reads can populate the shared cache.
// The assembler checks visibility for both paths and matches the unfiltered fallback locally.
func (h *Manager) MemorySceneReads(ctx context.Context, b MemoryReadBounds, scene wire.MemoryEntriesParams) []MemorySourceRead {
	return h.memoryReads(ctx, b, &scene)
}

func (h *Manager) memoryReads(ctx context.Context, b MemoryReadBounds, scene *wire.MemoryEntriesParams) []MemorySourceRead {
	if !h.startedNow() {
		return []MemorySourceRead{{Err: errMemoryNotStarted}}
	}
	if h.extensions == nil {
		return nil
	}
	ps := h.extensions
	targeted := scene != nil || ps.memory.takeTargeted()
	now := ps.memory.clock()
	var out []MemorySourceRead
	for _, src := range ps.reg.MemorySources() {
		if !src.On {
			continue
		}
		key := memorySourceKey{extension: src.Extension, contribution: src.Contribution}
		hp := ps.get(src.Extension)
		var caller memoryCaller
		if ps.memory.caller != nil {
			caller = ps.memory.caller(src.Extension)
		} else if hp != nil && hp.proc != nil {
			caller = hp.proc
		}
		cached, reuse, seq, procGen, reason := ps.memory.beginRead(key, hp, targeted, scene != nil, now)
		r := MemorySourceRead{Extension: src.Extension, Contribution: src.Contribution, Name: src.ExtensionName}
		// Only process hosts negotiate scene support per generation.
		// Other callers keep the original unfiltered request.
		if scene != nil && caller != nil && hp != nil {
			if ps.memory.readScene(ctx, hp, procGen, caller, b, *scene, &r) {
				out = append(out, r)
				continue
			}
		}
		if reuse && caller != nil {
			out = append(out, cached)
			continue
		}
		end := ps.memory.clock()
		if caller == nil {
			r.Err = errors.New("its program does not run")
		} else {
			start := end
			var pagesRead int
			r.Pages, pagesRead, r.Err = readMemoryQueryCounted(ctx, caller, &wire.MemoryEntriesParams{Contribution: src.Contribution}, b, &r.Drops)
			end = ps.memory.clock()
			ps.logf("%s", memoryrpc.FormatFullPullLog(src.Extension, src.Contribution, reason, end.Sub(start), pagesRead, r.Err == nil))
		}
		if scene == nil {
			ps.memory.finishRead(key, hp, seq, procGen, r, end)
		}
		if r.Err != nil {
			r.Pages = nil
			ps.logf("plugin %s: memory.entries: none of its entries used this time: %v", src.Extension, r.Err)
		} else if len(r.Drops) > 0 {
			ps.logf("plugin %s: memory.entries: ignored undecodable applicability dimensions (entries kept): %s",
				src.Extension, memoryDropsSummary(r.Drops))
		}
		out = append(out, r)
	}
	return out
}

// readScene returns false to restart at the beginning of the unfiltered pool.
// Capability belongs to a running extension, across all of its contributions.
func (t *memorySourcesTracker) readScene(ctx context.Context, hp *hubExtension, gen uint64, caller memoryCaller, b MemoryReadBounds, p wire.MemoryEntriesParams, r *MemorySourceRead) bool {
	if old := hp.legacyMemoryGeneration.Load(); old != nil && *old == gen {
		return false
	}
	memoryrpc.PrepareSceneParams(&p, r.Contribution)
	r.Pages, r.Err = readMemoryQuery(ctx, caller, &p, b, &r.Drops)
	if t.procGeneration(hp) != gen {
		r.Pages = nil
		r.Err = errors.New("memory source restarted")
		return true
	}
	if r.Err == nil {
		r.SceneMatched = strings.TrimSpace(p.Query) != ""
		return true
	}
	// An invalid cursor or a rejected value is not a capability signal.
	// Retry from the pool this turn, but probe again next turn.
	if p.After == "" && strings.Contains(strings.ToLower(r.Err.Error()), "unknown field") {
		hp.legacyMemoryGeneration.Store(&gen)
	}
	r.Err, r.Pages, r.Drops = nil, nil, nil
	return false
}

// memoryCaller is the program a contribution's calls go to (a *host.Proc; a test's).
type memoryCaller interface {
	Call(ctx context.Context, method string, params, out any) error
}

// readMemoryPages follows the contribution's existing opaque cursors until the source ends. A failed page, repeated
// cursor or exhausted resource budget fails the whole read: an incomplete prefix must never become the recall cache.
// readMemoryPages follows the contribution's cursors without collecting
// dimension diagnostics (tests and callers that do not log them).
func readMemoryPages(ctx context.Context, proc memoryCaller, contribution string, b MemoryReadBounds) ([]wire.MemoryEntriesResult, error) {
	return readMemoryPagesCollect(ctx, proc, contribution, b, nil)
}

// readMemoryPagesCollect is readMemoryPages plus aggregate JSON dimension
// counters when drops is non-nil.
func readMemoryPagesCollect(ctx context.Context, proc memoryCaller, contribution string, b MemoryReadBounds, drops *map[string]int) ([]wire.MemoryEntriesResult, error) {
	return readMemoryQuery(ctx, proc, &wire.MemoryEntriesParams{Contribution: contribution}, b, drops)
}

func readMemoryQuery(ctx context.Context, proc memoryCaller, p *wire.MemoryEntriesParams, b MemoryReadBounds, drops *map[string]int) ([]wire.MemoryEntriesResult, error) {
	pages, _, err := readMemoryQueryCounted(ctx, proc, p, b, drops)
	return pages, err
}

func readMemoryQueryCounted(ctx context.Context, proc memoryCaller, p *wire.MemoryEntriesParams, b MemoryReadBounds, drops *map[string]int) ([]wire.MemoryEntriesResult, int, error) {
	ctx, cancel := context.WithTimeout(ctx, b.ReadTimeout)
	defer cancel()
	var pages []wire.MemoryEntriesResult
	sent := map[string]bool{}
	after, total := "", 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, len(pages), fmt.Errorf("incomplete memory read: %w", err)
		}
		p.Limit, p.After = b.PageLimit, after
		page, size, err := memoryPage(ctx, proc, *p, b, drops)
		if err != nil {
			return nil, len(pages), err
		}
		total += size
		if total > b.TotalMost {
			return nil, len(pages), fmt.Errorf("incomplete memory read: answers over %d bytes", b.TotalMost)
		}
		pages = append(pages, page)
		if !page.HasMore || page.After == "" {
			return pages, len(pages), nil
		}
		if b.MaxPages > 0 && len(pages) >= b.MaxPages {
			return nil, len(pages), fmt.Errorf("incomplete memory read: over %d pages", b.MaxPages)
		}
		if sent[page.After] {
			return nil, len(pages), errors.New("incomplete memory read: repeated cursor")
		}
		sent[page.After] = true
		after = page.After
	}
}

// memoryPage is one memory.entries call within b.CallTimeout, its answer checked (memoryPageOf).
func memoryPage(ctx context.Context, proc memoryCaller, params wire.MemoryEntriesParams, b MemoryReadBounds, drops *map[string]int) (wire.MemoryEntriesResult, int, error) {
	cctx, cancel := context.WithTimeout(ctx, b.CallTimeout)
	defer cancel()
	raw, err := buswire.Call(cctx, proc, extwire.MemoryEntriesMethod, params)
	if err != nil {
		var re *rpc.Error
		switch {
		case ctx.Err() != nil:
			return wire.MemoryEntriesResult{}, 0, fmt.Errorf("canceled: %w", ctx.Err())
		case cctx.Err() != nil:
			return wire.MemoryEntriesResult{}, 0, fmt.Errorf("no answer in %s", b.CallTimeout)
		case errors.As(err, &re):
			return wire.MemoryEntriesResult{}, 0, fmt.Errorf("%s: %s", re.Code, repoWords(re.Message))
		}
		return wire.MemoryEntriesResult{}, 0, errors.New(repoWords(err.Error()))
	}
	page, err := memoryPageOfCollect(raw, b.AnswerMost, drops)
	return page, len(raw), err
}

// memoryPageOf is raw as a page: refused whole when it is over most bytes or its own fields (entries as an array of at
// most 500, tagged, has_more, after of at most 512 characters, standing_bytes of at least 0) do not hold to the schema. An entry that is not an
// entry object is dropped alone; memoryExtensionBatchOf (the assistant's) checks the rest of each entry's rules.
func memoryPageOf(raw json.RawMessage, most int) (wire.MemoryEntriesResult, error) {
	return memoryrpc.DecodePage(raw, most, nil)
}

// memoryPageOfCollect is memoryPageOf plus aggregate counters for applicability
// blocks whose JSON shape cannot decode. The blocks are first taken as raw
// messages, so one wrong-typed dimension never fails the entry's outer decode.
func memoryPageOfCollect(raw json.RawMessage, most int, drops *map[string]int) (wire.MemoryEntriesResult, error) {
	return memoryrpc.DecodePage(raw, most, drops)
}

// memoryDropsSummary renders sorted "dimension/reason=count" pairs for one log
// line. It contains no entry ids or text.
func memoryDropsSummary(drops map[string]int) string {
	return memoryrpc.FormatDropsSummary(drops)
}

// memoryConnector says whether connector c is an extension's that declares memory_sources: the extension that runs it
// when one does (ownerOf), so a connector id another extension also names decides nothing; else (none runs it now)
// any extension that declares it and contributes c's id, the stricter reading.
func (ps *extensions) memoryConnector(c connector.Connector) bool {
	if ps == nil || ps.reg == nil || c == nil {
		return false
	}
	if hp := ps.ownerOf(c); hp != nil {
		return extension.DeclaresMemorySources(ps.reg.Get(hp.id))
	}
	return memoryConnectorIn(ps.reg.List(), c.ID())
}

// memoryConnectorIn says whether one of list that declares memory_sources contributes connector id (as installed, on
// or off).
func memoryConnectorIn(list []*extension.Extension, id string) bool {
	for _, p := range list {
		if !extension.DeclaresMemorySources(p) {
			continue
		}
		m := p.Full
		if m == nil {
			m = p.Manifest
		}
		if slices.ContainsFunc(m.Connectors(), func(c extension.ConnectorItem) bool { return c.ID == id }) {
			return true
		}
	}
	return false
}

// memoryWithheld says whether name is a read tool of a connector that an extension declaring memory_sources
// contributes: the assistant's conversations are not offered it, nor may they call it, as what it reads would reach
// them around the hub's filter (decisions_query recalls the entries instead). Its writes, and what coding Agents get
// of it (agent_tools), stay as they were.
func (h *Manager) memoryWithheld(name string) bool {
	if h.connectors == nil || h.extensions == nil || !h.connectors.ReadOnly(name) {
		return false
	}
	return h.extensions.memoryConnector(h.connectors.Owner(name))
}

// withoutMemoryReads is tools without the ones memoryWithheld withholds.
func (h *Manager) withoutMemoryReads(tools []proto.Tool) []proto.Tool {
	return slices.DeleteFunc(tools, func(t proto.Tool) bool { return h.memoryWithheld(t.Name) })
}

// memoryWithheldResult is the answer to a call of a withheld tool.
func memoryWithheldResult(name string) proto.ToolResult {
	return proto.TextResult(name+" is not offered in the assistant's conversations: Persona reads this extension's memory itself "+
		"and puts what each conversation may use in its context; decisions_query recalls more.", true)
}
