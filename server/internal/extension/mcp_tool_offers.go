package extension

import (
	"iter"
	"sort"
	"sync"
	"sync/atomic"
)

// registryMu is the registry lock with a write generation. Every section that ends with Unlock may have changed the
// registry, so Unlock advances the generation before it releases the lock; a section known to only read ends with
// readUnlock and leaves the generation alone. A path nobody marked as a reader therefore invalidates every cache that
// is keyed by the generation, which can cost a rebuild but never serves a list from before a change.
type registryMu struct {
	sync.Mutex
	generation atomic.Uint64
}

// Unlock releases the lock after a section that may have written the registry.
func (m *registryMu) Unlock() {
	m.generation.Add(1)
	m.Mutex.Unlock()
}

// readUnlock releases the lock after a section that only read the registry.
func (m *registryMu) readUnlock() { m.Mutex.Unlock() }

// mcpToolOffers is the cached answer of MCPToolOffers for one registry generation. Nothing in it is written after it
// is published: the snapshots, their manifests and the decoded items are shared read-only between listings.
type mcpToolOffers struct {
	generation uint64
	entries    []mcpToolOffer
}

type mcpToolOffer struct {
	extension *Extension
	items     []MCPToolItem
}

// MCPToolOffers yields, in id order, every enabled, problem-free extension whose effective manifest carries mcp_tools
// and that does not declare memory_sources, with its switched-on mcp_tools items. Each extension is a snapshot taken
// under the registry lock (as Snapshots), so a concurrent switch cannot race the caller's reads. The answer is kept
// until the registry's next write: an install, upgrade, removal, switch, contribution switch, settings save or any
// other locked change moves the generation and the next call rebuilds it. The snapshots and item slices are shared
// between callers and must not be changed; a caller that needs to edit one copies it first.
func (r *Registry) MCPToolOffers() iter.Seq2[*Extension, []MCPToolItem] {
	cached := r.mcpToolOffersNow()
	return func(yield func(*Extension, []MCPToolItem) bool) {
		for _, e := range cached.entries {
			if !yield(e.extension, e.items) {
				return
			}
		}
	}
}

func (r *Registry) mcpToolOffersNow() *mcpToolOffers {
	if c := r.mcpOffers.Load(); c != nil && c.generation == r.mu.generation.Load() {
		return c
	}
	r.mu.Lock()
	defer r.mu.readUnlock()
	// The generation cannot move while the lock is held: writers advance it only as they release the lock.
	generation := r.mu.generation.Load()
	if c := r.mcpOffers.Load(); c != nil && c.generation == generation {
		return c
	}
	built := &mcpToolOffers{generation: generation}
	for _, p := range r.extensions {
		if p == nil || !p.Record.Enabled || p.Problem != "" || p.Manifest == nil || DeclaresMemorySources(p) {
			continue
		}
		items := p.Manifest.MCPTools()
		if len(items) == 0 {
			continue
		}
		built.entries = append(built.entries, mcpToolOffer{extension: snapshotExtension(p), items: items})
	}
	sort.Slice(built.entries, func(i, j int) bool {
		return built.entries[i].extension.Record.ID < built.entries[j].extension.Record.ID
	})
	r.mcpOffers.Store(built)
	return built
}
