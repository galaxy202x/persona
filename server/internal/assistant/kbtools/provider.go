package kbtools

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
)

func MergeProviderReads(reads []extmgr.MemorySourceRead) memoryapp.Merged {
	sources := make([]memoryapp.SourceRead, 0, len(reads))
	for _, r := range reads {
		sources = append(sources, memoryapp.ReadSource(r.Extension, r.Contribution, r.Dataset, r.Name, r.Pages, r.Drops, r.SceneMatched, r.Err != nil))
	}
	return memoryapp.MergeSources(sources)
}

// FailedSourceReads counts provider contributions that failed in one merged read; logs keep only this count, never
// contribution names or error text tied to a source.
func FailedSourceReads(reads []extmgr.MemorySourceRead) int {
	failed := 0
	for _, r := range reads {
		if r.Err != nil {
			failed++
		}
	}
	return failed
}

// SceneQueryAllowed screens outbound queries before either scene or unified recall.
func SceneQueryAllowed(query, space string) bool {
	return !strings.HasPrefix(space, "guest-") && (query == "" || memoryQueryAllowed(query))
}

func ReadScene(ctx context.Context, provider interface{ MemorySourcesGeneration() uint64 }, scene memoryapp.Scene, auto bool, pool memoryapp.Merged) memoryapp.Merged {
	pool = pool.ForScene(scene)
	reader, ok := provider.(interface {
		MemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams) []extmgr.MemorySourceRead
	})
	if !ok {
		return pool
	}
	if ctx.Err() != nil {
		return memoryapp.Merged{}
	}
	gen := provider.MemorySourcesGeneration()
	configured := memoryapp.SceneConfigured(provider)
	if configured || pool.Generation() != nil && *pool.Generation() != gen {
		pool = memoryapp.Merged{}
	}
	params := scene.Request(auto)
	if !SceneQueryAllowed(params.Query, params.Space) {
		return pool
	}
	timeout := 350 * time.Millisecond
	if configured {
		if params.Query == "" {
			return pool
		}
		timeout = semanticSearchTimeout
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reads := reader.MemorySceneReads(readCtx, extmgr.DefaultMemoryReadBounds(), params)
	if gen != provider.MemorySourcesGeneration() || ctx.Err() != nil || slices.ContainsFunc(reads, extmgr.MemorySourceRead.Revoked) {
		return memoryapp.Merged{}
	}
	if readCtx.Err() == context.DeadlineExceeded {
		return pool
	}
	if !slices.ContainsFunc(reads, func(r extmgr.MemorySourceRead) bool { return r.Err == nil && len(r.Pages) > 0 }) {
		return pool
	}
	return MergeProviderReads(reads).WithPool(pool, gen, scene)
}

// Automatic reads require complete results. Only a screened personal main turn may include owner-only entries.
func recallPrimaryFacts(ctx context.Context, reader memorySearchReader, p wire.MemoryEntriesParams, includeAssistantOnly bool) (memoryapp.Merged, bool) {
	p.Query = memoryapp.TurnEntityQuery(p.Query)
	if ctx.Err() != nil || !memoryQueryAllowed(p.Query) {
		return memoryapp.Merged{}, false
	}
	bounds := extmgr.DefaultMemoryReadBounds()
	bounds.TotalMost, bounds.AnswerMost, bounds.MaxPages = 256<<10, 128<<10, 2
	reads := reader.PrimaryMemorySceneReads(ctx, bounds, p, includeAssistantOnly)
	return mergePrimaryRecall(ctx, reads, true)
}

func mergePrimaryRecall(ctx context.Context, reads []extmgr.MemorySourceRead, strict bool) (memoryapp.Merged, bool) {
	if ctx.Err() != nil || len(reads) == 0 {
		return memoryapp.Merged{}, false
	}
	sources := make([]memoryapp.SourceRead, 0, len(reads))
	for _, r := range reads {
		if strict && (r.Err != nil || !r.SceneMatched || len(r.Drops) > 0 || len(r.Pages) == 0 || slices.ContainsFunc(r.Pages, func(page wire.MemoryEntriesResult) bool { return !page.Tagged })) {
			return memoryapp.Merged{}, false
		}
		sources = append(sources, memoryapp.ReadSource(r.Extension, r.Contribution, r.Dataset, r.Name, r.Pages, r.Drops, r.SceneMatched, r.Err != nil))
	}
	merged := memoryapp.MergeSearchSources(sources)
	return merged, !strict || merged.Tagged() && len(merged.SemanticDrops()) == 0
}
