package memoryapp

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Request returns a copy so automatic layer selection never excludes unlayered
// records in the full pool. Explicit queries use only the requested layers.
// CallerScene is always normalized (empty/unknown fails closed to work_space).
func (s Scene) Request(auto bool) wire.MemoryEntriesParams {
	p := s.params
	p.CallerScene = sceneuse.NormalizeCallerScene(p.CallerScene)
	p.AuthorizedTiers = sceneuse.NormalizeAuthorizedTiers(p.CallerScene, p.AuthorizedTiers)
	p.Projects = slices.Clone(p.Projects)
	p.Layers = slices.Clone(p.Layers)
	if auto {
		p.Layers = []string{"domain_principle", "stance"}
	}
	return p
}

// Combine prefers a provider's current scene records while keeping only entries
// permitted by s.Includes from both scene and pool, never mutating pool.
func (s Scene) Combine(scene, pool []Entry) []Entry {
	out := make([]Entry, 0, len(scene)+len(pool))
	seen := make(map[string]bool, len(scene))
	for _, e := range scene {
		if seen[e.record.ID] || !s.Includes(e) {
			continue
		}
		seen[e.record.ID] = true
		out = append(out, e)
	}
	for _, e := range pool {
		if seen[e.record.ID] || !s.Includes(e) {
			continue
		}
		seen[e.record.ID] = true
		out = append(out, e)
	}
	return out
}

// Combine prefers a provider's current scene records. Keep the rest of the
// pool available for entity matches, including overflow from standing.
func Combine(scene, pool []Entry) []Entry {
	if len(scene) == 0 {
		return pool
	}
	seen := make(map[string]bool, len(scene))
	for _, e := range scene {
		seen[e.record.ID] = true
	}
	for _, e := range pool {
		if !seen[e.record.ID] {
			scene = append(scene, e)
		}
	}
	return scene
}

func (e Entry) subjects() []string {
	if e.record.Topic == "" || slices.Contains(e.record.Subjects, e.record.Topic) {
		return e.record.Subjects
	}
	return append(slices.Clone(e.record.Subjects), e.record.Topic)
}

// ProjectHits uses normalized source text for deduplication and the validated
// subjects for the existing project matcher.
func ProjectHits(entries []Entry, slug, name string, dedup *memrecall.TurnDedup, norm func(string) string) []Entry {
	return memrecall.SelectProjectEntries(entries, slug, name, dedup, func(e Entry) (string, string, []string, int) {
		return ExtensionEntryIDPrefix + e.record.ID, norm(e.record.Text), e.record.Subjects, e.record.Rank
	})
}

// matches uses the same visibility-filtered pool for topic and entity hits.
// Text overlap can recover untagged entries from providers predating scenes.
func (s Scene) matches(entries []Entry, dedup *memrecall.TurnDedup, norm func(string) string) []Entry {
	q := strings.ToLower(s.params.Query)
	candidates := make([]memrecall.EntityEntry, 0, len(entries))
	var out []Entry
	seen := map[string]bool{}
	for i, e := range entries {
		if e.sceneMatched && q != "" && s.InSpace() && (e.record.Layer == "stance" || e.record.Layer == "domain_principle") {
			out = append(out, e)
			seen[e.record.ID] = true
			continue
		}
		candidates = append(candidates, memrecall.NewEntityEntry(ExtensionEntryIDPrefix+e.record.ID, e.record.Text, e.subjects(), e.record.Rank, i))
	}
	byRank := func(a, b Entry) int { return b.record.Rank - a.record.Rank }
	slices.SortStableFunc(out, byRank)
	for _, m := range memrecall.MatchEntityEntries(q, candidates, dedup, norm) {
		e := entries[m.Entry().Order()]
		seen[e.record.ID] = true
		out = append(out, e)
	}
	if s.params.Space == "" {
		return out
	}
	terms := sceneTerms(s.params.Query)
	var extra []Entry
	for _, e := range entries {
		if seen[e.record.ID] || dedup.Has(ExtensionEntryIDPrefix+e.record.ID, norm(e.record.Text)) {
			continue
		}
		if bodyMatch(terms, e) {
			extra = append(extra, e)
		}
	}
	slices.SortStableFunc(extra, byRank)
	return append(out, extra...)
}

// Dynamic keeps a single per-turn budget across topic, entity and style lines.
func (s Scene) Dynamic(entries []Entry, lang string, limit int, dedup *memrecall.TurnDedup, norm func(string) string, tail func(Entry) string, styles func() []string) (string, []proto.AssistantEntry) {
	return s.DynamicWithRecall(memrecall.UnifiedRecallOutcome{}, entries, lang, limit, dedup, norm, tail, styles)
}

// ApplyTurnProvenance marks non-owner supervision, scheduled, or automated turn
// envelopes on ownership and strips leading context blocks from query so
// unified memory.recall runs only on substantive owner-authored turns.
func ApplyTurnProvenance(own memrecall.SpaceOwnership, query string) (memrecall.SpaceOwnership, string) {
	if src := prompts.DeliveredSource(query); src != nil {
		switch src.Kind {
		case proto.SourceSupervision:
			own = own.WithSupervision(true)
		case proto.SourcePatrol, proto.SourceFollowup, proto.SourceScheduledTask, proto.SourceWeeklyReview:
			own = own.WithScheduled(true)
		default:
			own = own.WithAutomated(true)
		}
		return own, ""
	}
	userAuthored := prompts.UserAuthoredContext(query)
	if !userAuthored && (prompts.AutomatedDeliverySource(query) != nil || prompts.ParseInjected(query) != nil || prompts.IsSideConversation(query)) {
		return own.WithAutomated(true), ""
	}
	if blocks, end := compat.FindLeadingContextBlocks(query); len(blocks) > 0 {
		query = strings.TrimSpace(query[end:])
		if !userAuthored && (prompts.AutomatedDeliverySource(query) != nil || prompts.ParseInjected(query) != nil || prompts.IsSideConversation(query)) {
			return own.WithAutomated(true), ""
		}
	}
	return own, query
}

// DynamicWithRecall renders compact unified memory.recall lines and, unless
// unified recall returned normally (suppressing legacy backfill), merges legacy
// scene, entity and body-match entries inside one shared per-turn byte budget
// and deduplication set. Communication-style lines remain governed solely by
// Space == "" and remaining budget.
func (s Scene) DynamicWithRecall(recall memrecall.UnifiedRecallOutcome, entries []Entry, lang string, limit int, dedup *memrecall.TurnDedup, norm func(string) string, tail func(Entry) string, styles func() []string) (string, []proto.AssistantEntry) {
	d := prompts.StandingMemory{Language: lang}
	seen := map[string]bool{}
	add := func(raw string) bool {
		line := textfmt.OneLine(prompts.ContextBody(raw))
		key := norm(line)
		if key == "" || seen[key] || len(line) > limit {
			return false
		}
		seen[key] = true
		limit -= len(line)
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: line})
		return true
	}
	for _, raw := range recall.Lines() {
		add(raw)
	}
	var delivered []proto.AssistantEntry
	if !recall.SuppressLegacy() {
		for _, e := range s.matches(entries, dedup, norm) {
			id := ExtensionEntryIDPrefix + e.record.ID
			if !dedup.Has(id, norm(e.record.Text)) && add(e.Guarded(lang)+tail(e)) {
				dedup.Add(id, norm(e.record.Text))
				delivered = append(delivered, proto.AssistantEntry{ID: proto.AssistantEntryID(id), MemoryExtension: e.source})
			}
		}
	}
	if limit > 0 && s.params.Space == "" && styles != nil {
		for _, style := range styles() {
			add(style)
		}
	}
	return prompts.RenderEntityMemory(d), delivered
}

// BatchOf validates and orders one source. A missing classification is
// trusted only when every page promises to supply it.
func BatchOf(pages []wire.MemoryEntriesResult) (entries []Entry, tagged bool, standingBytes int, drops map[string]int) {
	tagged = len(pages) > 0
	seen := map[string]bool{}
	for _, p := range pages {
		tagged = tagged && p.Tagged
		standingBytes = max(standingBytes, p.StandingBytes)
		for _, w := range p.Entries {
			e, ok, entryDrops := FromWire(w)
			drops = MergeDrops(drops, entryDrops)
			if !ok || seen[e.record.ID] {
				continue
			}
			seen[e.record.ID] = true
			entries = append(entries, e)
		}
	}
	memrecall.OrderForAssembly(entries, func(e Entry) bool { return e.record.Standing }, func(e Entry) int { return e.record.Rank })
	return entries, tagged, standingBytes, drops
}

// RecallCandidates uses the source text for relevance, and the guarded text
// for delivery. Attribution warnings must not turn into search hits.
func RecallCandidates(pool []Entry, visible []proto.AssistantEntry) []memrecall.RecallEntry {
	byID := make(map[string]Entry, len(pool))
	for _, orig := range pool {
		byID[ExtensionEntryIDPrefix+orig.record.ID] = orig
	}
	candidates := make([]memrecall.RecallEntry, 0, len(visible))
	for idx, e := range visible {
		orig := byID[string(e.ID)]
		candidates = append(candidates, memrecall.NewRecallEntry(
			string(e.ID), orig.record.ID, e.Text, orig.record.Facet, orig.subjects(), orig.record.Categories, e.MemoryExtension, orig.record.Rank, idx,
		).WithMatchText(orig.record.Text).WithOrigin(orig.record.OriginSpace).WithSceneMatch(orig.sceneMatched))
	}
	return candidates
}
