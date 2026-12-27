package memoryapp

import (
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
)

// SourceRead is a detached result from one shared memory provider.
type SourceRead struct {
	extension, name      string
	pages                []wire.MemoryEntriesResult
	drops                map[string]int
	sceneMatched, failed bool
}

func ReadSource(extension, name string, pages []wire.MemoryEntriesResult, drops map[string]int, matched, failed bool) SourceRead {
	return SourceRead{extension, name, pages, drops, matched, failed}
}

// Merged retains source diagnostics while deduplicating provider-local identifiers.
type Merged struct {
	entries         []Entry
	tagged          bool
	names           []string
	standingBytes   int
	drops, semantic map[string]int
	outcome         memrecall.ReadOutcome
}

func (m Merged) Entries() []Entry               { return m.entries }
func (m Merged) Tagged() bool                   { return m.tagged }
func (m Merged) Names() []string                { return m.names }
func (m Merged) Budget() int                    { return m.standingBytes }
func (m Merged) Drops() map[string]int          { return m.drops }
func (m Merged) SemanticDrops() map[string]int  { return m.semantic }
func (m Merged) Outcome() memrecall.ReadOutcome { return m.outcome }

// MergeSources preserves the first occurrence of each validated id and keeps failed sources out of the pool.
func MergeSources(reads []SourceRead) Merged {
	out := Merged{tagged: true}
	var semantic map[string]int
	seen := map[string]bool{}
	for _, r := range reads {
		out.outcome = out.outcome.WithSource(r.failed)
		if r.failed {
			continue
		}
		entries, tagged, budget, drops := BatchOf(r.pages)
		out.drops = MergeDrops(out.drops, PrefixDrops(r.extension, r.drops))
		sourceDrops := PrefixDrops(r.extension, drops)
		semantic = MergeDrops(semantic, sourceDrops)
		out.drops = MergeDrops(out.drops, sourceDrops)
		out.standingBytes = max(out.standingBytes, budget)
		added := false
		for _, e := range entries {
			if seen[e.ID()] {
				continue
			}
			seen[e.ID()] = true
			out.entries = append(out.entries, e.AtSource(r.extension, tagged, r.sceneMatched))
			added = true
		}
		if added && r.name != "" {
			out.names = append(out.names, r.name)
		}
	}
	out.semantic = semantic
	return out
}
