package curate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/pressure"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// consolidateRecallRoundActions bounds how many pending actions share one cold-tier recall scan. A round
// spans several model batches; its retained state is O(actions × recallAll) compact IDs and scores, never
// decoded entries, and candidate entry bodies are materialized for at most consolidateBatchItems at a time.
const consolidateRecallRoundActions = 48

// DailyReadOnlyPassStats summarizes a strictly read-only, zero-model Daily consolidation matching pass
// (pending action scan + candidatePool lookups) for memprof and streaming-vs-full equivalence checks.
type DailyReadOnlyPassStats struct {
	PendingActions     int    `json:"pending_actions"`
	CandidateMatches   int    `json:"candidate_matches"`
	HitSetSHA256       string `json:"hit_set_sha256"`
	ColdBatchesRead    int    `json:"cold_batches_read"`
	ColdEntriesScanned int    `json:"cold_entries_scanned"`
	MaxBatchEntries    int    `json:"max_batch_entries"`
	Streaming          bool   `json:"streaming"`
}

type pendingStub struct {
	id    string
	facet entry.Facet
	typeQ string
	first string
	cold  bool
}

func sortPendingStubs(stubs []pendingStub) {
	sort.Slice(stubs, func(i, j int) bool {
		if stubs[i].typeQ != stubs[j].typeQ {
			return stubs[i].typeQ < stubs[j].typeQ
		}
		if stubs[i].first != stubs[j].first {
			return stubs[i].first < stubs[j].first
		}
		return stubs[i].id < stubs[j].id
	})
}

func hashDailyHitSet(order []string, hits map[string][]string) string {
	h := sha256.New()
	for _, aid := range order {
		cands := hits[aid]
		sort.Strings(cands)
		_, _ = h.Write([]byte(aid))
		_, _ = h.Write([]byte{':'})
		for i, cid := range cands {
			if i > 0 {
				_, _ = h.Write([]byte{','})
			}
			_, _ = h.Write([]byte(cid))
		}
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SimulateDailyReadOnlyPassDetailed runs the read-only Daily matching workload (pending scan + candidatePool
// lookups for up to 64 pending actions per facet) without mutating s or calling any model.
// When s has an unloaded on-disk cold tier (s.HasColdStore()), it streams cold entries in bounded batches
// (store.DefaultColdStreamBatchSize) without ever calling AcquireCold, producing a pending count, match count,
// and HitSetSHA256 100% identical to running over the full AcquireCold in-memory corpus.
func SimulateDailyReadOnlyPassDetailed(s *store.State, day string) DailyReadOnlyPassStats {
	var stats DailyReadOnlyPassStats
	if s == nil {
		return stats
	}
	if !s.HasColdStore() {
		byFacet := pending(s, day)
		var order []string
		hits := map[string][]string{}
		for _, f := range entry.Facets {
			as := byFacet[f]
			stats.PendingActions += len(as)
			for i, a := range as {
				if i >= 64 {
					break
				}
				order = append(order, a.ID)
				pool := candidatePool(s, a)
				stats.CandidateMatches += len(pool)
				cids := make([]string, len(pool))
				for j, c := range pool {
					cids[j] = c.ID
				}
				hits[a.ID] = cids
			}
		}
		stats.HitSetSHA256 = hashDailyHitSet(order, hits)
		return stats
	}

	stats.Streaming = true
	byFacet := map[entry.Facet][]pendingStub{}
	for _, e := range s.Entries {
		if !isPendingAction(e, day) {
			continue
		}
		byFacet[e.Facet] = append(byFacet[e.Facet], pendingStub{
			id: e.ID, facet: e.Facet, typeQ: norm.Q(e.Type), first: e.First,
		})
	}
	_ = s.StreamColdEntryBatches(store.DefaultColdStreamBatchSize, false, func(batch []*entry.Entry) error {
		stats.ColdBatchesRead++
		stats.ColdEntriesScanned += len(batch)
		if len(batch) > stats.MaxBatchEntries {
			stats.MaxBatchEntries = len(batch)
		}
		for _, e := range batch {
			if !isPendingAction(e, day) {
				continue
			}
			byFacet[e.Facet] = append(byFacet[e.Facet], pendingStub{
				id: e.ID, facet: e.Facet, typeQ: norm.Q(e.Type), first: e.First, cold: true,
			})
		}
		return nil
	})

	var order []string
	var sampledStubs []pendingStub
	needCold := map[string]bool{}
	for _, f := range entry.Facets {
		stubs := byFacet[f]
		stats.PendingActions += len(stubs)
		if len(stubs) == 0 {
			continue
		}
		sortPendingStubs(stubs)
		lim := min(64, len(stubs))
		for i := 0; i < lim; i++ {
			st := stubs[i]
			order = append(order, st.id)
			sampledStubs = append(sampledStubs, st)
			if st.cold {
				needCold[st.id] = true
			}
		}
	}
	byFacet = nil

	if len(sampledStubs) == 0 {
		stats.HitSetSHA256 = hashDailyHitSet(nil, nil)
		return stats
	}

	var coldSampled map[string]*entry.Entry
	if len(needCold) > 0 {
		coldSampled, _ = s.LookupColdBatch(needCold, false)
	}
	sampledByFacet := map[entry.Facet][]*entry.Entry{}
	hits := make(map[string][]string, len(sampledStubs))
	for _, st := range sampledStubs {
		a := s.Entries[st.id]
		if a == nil && coldSampled != nil {
			a = coldSampled[st.id]
		}
		if a != nil {
			sampledByFacet[a.Facet] = append(sampledByFacet[a.Facet], a)
		}
	}

	matchEntry := func(e *entry.Entry) {
		if e == nil || e.MergedInto != "" || e.ValidTo != "" || e.Status == entry.Retired {
			return
		}
		as := sampledByFacet[e.Facet]
		if len(as) == 0 {
			return
		}
		for _, a := range as {
			if isCandidateFor(e, a) {
				hits[a.ID] = append(hits[a.ID], e.ID)
				stats.CandidateMatches++
			}
		}
	}

	for _, e := range s.Entries {
		matchEntry(e)
	}
	_ = s.StreamColdEntryBatches(store.DefaultColdStreamBatchSize, false, func(batch []*entry.Entry) error {
		stats.ColdBatchesRead++
		stats.ColdEntriesScanned += len(batch)
		if len(batch) > stats.MaxBatchEntries {
			stats.MaxBatchEntries = len(batch)
		}
		for _, e := range batch {
			matchEntry(e)
		}
		return nil
	})
	stats.HitSetSHA256 = hashDailyHitSet(order, hits)
	return stats
}

// ---- Exact streaming recall accumulator (mathematically equivalent to full-corpus recall) -------------------------

type scoredCand struct {
	e     *entry.Entry // full entry for the in-memory recall path; nil in compact cold-scan plans
	id    string       // stable ID when e is nil
	typ   string       // raw entry type when e is nil
	score float64
}

func (sc scoredCand) entryID() string {
	if sc.e != nil {
		return sc.e.ID
	}
	return sc.id
}

func scoredCandBetter(x, y scoredCand) bool {
	if x.score != y.score {
		return x.score > y.score
	}
	return x.entryID() < y.entryID()
}

func insertTopScored(xs []scoredCand, item scoredCand, limit int) []scoredCand {
	if limit <= 0 {
		return xs
	}
	if len(xs) >= limit && !scoredCandBetter(item, xs[limit-1]) {
		return xs
	}
	pos := sort.Search(len(xs), func(i int) bool {
		return scoredCandBetter(item, xs[i])
	})
	if len(xs) < limit {
		xs = append(xs, scoredCand{})
	}
	copy(xs[pos+1:], xs[pos:])
	xs[pos] = item
	return xs
}

// streamingRecallAcc maintains bounded per-action top-K sets across streaming batches so finalizing produces
// the exact same candidate list as running recall(fullState, a, top) over every hot+cold entry.
//
// Proof of exactness:
//   - If total <= recallAll, globalTop (cap recallAll) retains every candidate.
//   - If total > recallAll, pool[0] is globalTop[0]. Every element picked for `rest` (size <= top) must come
//     from the global top recallAll = (recallAll-top)+top elements. Every element picked for `same` (size <=
//     recallAll-top) must come from per-type top (recallAll-top) for types {resolveType(a.Type), pool[0].Type}.
//     Running the original recall selection loop on the deduplicated sorted union of globalTop and those two
//     per-type heaps therefore returns the exact same slice as full-corpus recall.
type streamingRecallAcc struct {
	a         *entry.Entry
	aBigrams  norm.BigramSet
	aObjQ     string
	top       int
	sameLimit int
	total     int
	globalTop []scoredCand
	byType    map[string][]scoredCand
	// scanLarge records that the cold corpus exceeded recallAll when this batch was cloned. removed lists ranked
	// cold candidates that have since become hot. If one of them is no longer eligible, the top-K proof needs the
	// next cold candidate, which the bounded lists did not retain; the plan then rescans once.
	scanLarge   bool
	removed     []scoredCand
	needsRescan bool
}

func newStreamingRecallAcc(a *entry.Entry, top int) *streamingRecallAcc {
	sameLim := recallAll - top
	if sameLim < 0 {
		sameLim = 0
	}
	aObjQ := ""
	if a.Object != "" {
		aObjQ = norm.Q(a.Object)
	}
	frozen := *a // the round may outlive the batch in which the action was resolved
	return &streamingRecallAcc{
		a:         &frozen,
		aBigrams:  norm.NewBigramSet(a.Text + a.Situation + a.Choice),
		aObjQ:     aObjQ,
		top:       top,
		sameLimit: sameLim,
		byType:    map[string][]scoredCand{},
	}
}

// add records a compact candidate: only its ID, raw type and score survive the cold scan. Full entries are
// looked up again solely for the current model batch's finalists, so a multi-batch round never retains the
// decoded cold corpus or a large heap of entry pointers.
func (acc *streamingRecallAcc) add(s *store.State, e *entry.Entry, eBigrams norm.BigramSet) {
	acc.total++
	sc := scoredCand{id: e.ID, typ: e.Type, score: recallScoreWithEntryBigrams(acc.a, acc.aBigrams, acc.aObjQ, e, eBigrams)}
	acc.globalTop = insertTopScored(acc.globalTop, sc, recallAll)
	if acc.sameLimit > 0 {
		if tk := norm.Q(resolveType(s, e.Facet, e.Type)); tk != "" {
			acc.byType[tk] = insertTopScored(acc.byType[tk], sc, acc.sameLimit)
		}
	}
}

// cloneForHot copies only the bounded top lists for one model batch. Cold IDs that have since been faulted
// into the hot tier are dropped from the cold lists and their current hot versions are added by the caller.
// total is reduced once per distinct removed ID, so promotions cannot double-count the corpus size or leave the
// <= recallAll branch selected on a stale count.
func (acc *streamingRecallAcc) cloneForHot(s *store.State) *streamingRecallAcc {
	cp := *acc
	removedByID := map[string]scoredCand{}
	filter := func(in []scoredCand) []scoredCand {
		out := make([]scoredCand, 0, len(in))
		for _, sc := range in {
			if s != nil && s.Entries[sc.entryID()] != nil {
				removedByID[sc.entryID()] = sc
				continue
			}
			out = append(out, sc)
		}
		return out
	}
	cp.globalTop = filter(acc.globalTop)
	cp.byType = make(map[string][]scoredCand, len(acc.byType))
	for tk, xs := range acc.byType {
		cp.byType[tk] = filter(xs)
	}
	cp.scanLarge = acc.total > recallAll
	cp.total = acc.total - len(removedByID)
	cp.removed = cp.removed[:0]
	for _, sc := range removedByID {
		cp.removed = append(cp.removed, sc)
	}
	return &cp
}

// finalizeIDs applies the same selection rule as recall and returns sorted entry IDs. Entries themselves are
// materialized only for the batch being judged.
func (acc *streamingRecallAcc) finalizeIDs(s *store.State) []string {
	if acc.total == 0 || len(acc.globalTop) == 0 {
		return nil
	}
	if acc.total <= recallAll {
		pool := make([]string, 0, len(acc.globalTop))
		for _, sc := range acc.globalTop {
			pool = append(pool, sc.entryID())
		}
		slices.Sort(pool)
		return pool
	}
	types := map[string]bool{}
	if t := norm.Q(resolveType(s, acc.a.Facet, acc.a.Type)); t != "" {
		types[t] = true
	}
	if t := norm.Q(acc.globalTop[0].typ); t != "" {
		types[t] = true
	}
	seen := make(map[string]bool, len(acc.globalTop)+2*acc.sameLimit)
	union := make([]scoredCand, 0, len(acc.globalTop)+2*acc.sameLimit)
	for _, sc := range acc.globalTop {
		id := sc.entryID()
		if !seen[id] {
			seen[id] = true
			union = append(union, sc)
		}
	}
	for tk := range types {
		for _, sc := range acc.byType[tk] {
			id := sc.entryID()
			if !seen[id] {
				seen[id] = true
				union = append(union, sc)
			}
		}
	}
	sort.Slice(union, func(i, j int) bool { return scoredCandBetter(union[i], union[j]) })
	var same, rest []string
	for _, sc := range union {
		t := norm.Q(resolveType(s, acc.a.Facet, sc.typ))
		if types[t] && len(same) < acc.sameLimit {
			same = append(same, sc.entryID())
		} else if len(rest) < acc.top {
			rest = append(rest, sc.entryID())
		}
	}
	pool := append(same, rest...)
	slices.Sort(pool)
	return pool
}

// feedStreamingRecall scores one decoded entry against every action of its facet. The entry bigram set is
// built once for all actions instead of once per action.
func feedStreamingRecall(s *store.State, byFacet map[entry.Facet][]*streamingRecallAcc, e *entry.Entry) {
	if e == nil || e.MergedInto != "" || e.ValidTo != "" || e.Status == entry.Retired {
		return
	}
	accs := byFacet[e.Facet]
	if len(accs) == 0 {
		return
	}
	matched := make([]*streamingRecallAcc, 0, len(accs))
	for _, acc := range accs {
		if isCandidateFor(e, acc.a) {
			matched = append(matched, acc)
		}
	}
	if len(matched) == 0 {
		return
	}
	eb := norm.NewBigramSet(e.Text + e.Situation + e.Choice)
	for _, acc := range matched {
		acc.add(s, e, eb)
	}
}

// streamingRecallPlan holds compact cold-tier top lists for a bounded round of pending actions. Building it
// performs one sequential cold-entries scan; each later model batch rescans only the small hot map, merges
// current hot entries into cloned top lists, and point-reads the final cold candidates through the entries
// index (or a pass-scoped offset index for a legacy snapshot). The decoded cold corpus is never retained.
type streamingRecallPlan struct {
	c          *Curator
	checkPause bool
	s          *store.State
	top        int
	actions    []*entry.Entry
	accs       map[string]*streamingRecallAcc
	// planHot records the hot entry IDs present when the plan's cold scan ran. Any entry absent from planHot
	// that later appears in s.Entries during the same round was either newly created or faulted in from cold.
	// Keeping only this hot-tier ID snapshot stays O(|hot|) and never retains cold-corpus IDs.
	planHot map[string]struct{}
	lookup  *store.ColdEntryBatchLookup
	// needsRescan is set by recalledFor when an earlier batch's decisions invalidate a cold candidate and the
	// bounded top lists can no longer prove full-corpus equivalence (either a ranked cold candidate became
	// ineligible, or an unranked cold promotion could have lowered the real pool across the recallAll boundary).
	needsRescan bool
}

func buildStreamingRecallPlan(ctx context.Context, s *store.State, actions []*entry.Entry, top int) (*streamingRecallPlan, error) {
	return buildStreamingRecallPlanChecked(ctx, nil, false, s, actions, top)
}

func buildStreamingRecallPlanChecked(ctx context.Context, c *Curator, checkPause bool, s *store.State, actions []*entry.Entry, top int) (*streamingRecallPlan, error) {
	if err := dailyLoopCheckCtx(ctx, c, checkPause); err != nil {
		return nil, err
	}
	p := &streamingRecallPlan{c: c, checkPause: checkPause, s: s, top: top, actions: slices.Clone(actions), accs: make(map[string]*streamingRecallAcc, len(actions))}
	if s == nil || len(actions) == 0 || !s.HasColdStore() {
		return p, nil
	}
	p.planHot = make(map[string]struct{}, len(s.Entries))
	for id := range s.Entries {
		p.planHot[id] = struct{}{}
	}
	byFacet := map[entry.Facet][]*streamingRecallAcc{}
	for _, a := range actions {
		if a == nil || a.ID == "" {
			continue
		}
		acc := newStreamingRecallAcc(a, top)
		p.accs[a.ID] = acc
		byFacet[a.Facet] = append(byFacet[a.Facet], acc)
	}
	steps := 0
	err := s.StreamColdEntryBatches(store.DefaultColdStreamBatchSize, false, func(batch []*entry.Entry) error {
		for _, e := range batch {
			steps++
			if steps%dailyYieldStride == 0 {
				if pr := passProgressOf(ctx); pr != nil {
					pr.NoteItems(dailyYieldStride)
				}
				if err := dailyLoopCheckCtx(ctx, c, checkPause); err != nil {
					return err
				}
			}
			feedStreamingRecall(s, byFacet, e)
		}
		return nil
	})
	if err != nil {
		p.Close()
		return nil, err
	}
	if err := dailyLoopCheckCtx(ctx, c, checkPause); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

// recalledFor returns full candidate entries for one model batch. It must be called with the store lock held:
// it reads the hot map and may initialize the pass-scoped cold lookup.
func (p *streamingRecallPlan) recalledFor(actions []*entry.Entry) map[string][]*entry.Entry {
	out := make(map[string][]*entry.Entry, len(actions))
	if p == nil || p.s == nil || len(actions) == 0 {
		return out
	}
	s := p.s
	p.needsRescan = false
	byFacet := map[entry.Facet][]*streamingRecallAcc{}
	accs := make([]*streamingRecallAcc, 0, len(actions))
	for _, a := range actions {
		if a == nil || a.ID == "" {
			continue
		}
		base := p.accs[a.ID]
		var acc *streamingRecallAcc
		if base != nil {
			acc = base.cloneForHot(s)
		} else {
			acc = newStreamingRecallAcc(a, p.top)
		}
		accs = append(accs, acc)
		byFacet[a.Facet] = append(byFacet[a.Facet], acc)
	}
	// Hot entries are cheap to rescan and may have changed since the previous batch's decisions.
	// Also collect newly hot entries (absent from planHot) per facet: an unranked cold candidate that was
	// faulted in after the plan scan is not listed in acc.removed, so if it was invalidated (or became
	// double-counted as a live hot entry while still counted in acc.total), its missing decrement could
	// otherwise skew acc.total across the recallAll boundary.
	var newHotByFacet map[entry.Facet][]*entry.Entry
	for id, e := range s.Entries {
		feedStreamingRecall(s, byFacet, e)
		if p.planHot != nil && e != nil {
			if _, existed := p.planHot[id]; !existed {
				if newHotByFacet == nil {
					newHotByFacet = map[entry.Facet][]*entry.Entry{}
				}
				newHotByFacet[e.Facet] = append(newHotByFacet[e.Facet], e)
			}
		}
	}
	for _, acc := range accs {
		if !acc.scanLarge {
			continue
		}
		removedSet := map[string]struct{}{}
		for _, sc := range acc.removed {
			removedSet[sc.entryID()] = struct{}{}
			e := s.Entries[sc.entryID()]
			if e == nil || !isCandidateFor(e, acc.a) {
				acc.needsRescan = true
				p.needsRescan = true
				break
			}
		}
		if acc.needsRescan {
			continue
		}
		if promoted := newHotByFacet[acc.a.Facet]; len(promoted) > 0 && acc.total > recallAll {
			// Upper bound on unranked cold candidates that could have belonged to acc's pool when the plan
			// was built and have since been faulted into s.Entries (either invalidated, or live and therefore
			// counted once in acc.total from the cold scan and once from the hot scan above).
			// Only when subtracting those possible duplicate/invalidated cold counts could cross the <= recallAll
			// boundary does finalizeIDs risk taking the ranked truncation branch instead of returning the full pool.
			untracked := 0
			for _, e := range promoted {
				if _, seen := removedSet[e.ID]; seen {
					continue
				}
				if isCandidateFor(e, acc.a) {
					// Live newly-hot entry: if it came from cold (unranked), acc.total counted it twice.
					untracked++
					continue
				}
				// No longer eligible: re-check structural eligibility ignoring invalidation fields
				// (MergedInto/ValidTo/Status) so unrelated subjects/people/scopes do not trigger rescans.
				probe := *e
				probe.MergedInto = ""
				probe.ValidTo = ""
				probe.Status = entry.Stable
				if isCandidateFor(&probe, acc.a) {
					untracked++
				}
			}
			if untracked > 0 && acc.total-untracked <= recallAll {
				acc.needsRescan = true
				p.needsRescan = true
			}
		}
	}
	if p.needsRescan {
		// refreshForCtx will rebuild the plan and call recalledFor again; skip pointless cold lookups here.
		return out
	}
	ids := make(map[string][]string, len(accs))
	needed := map[string]bool{}
	for _, acc := range accs {
		list := acc.finalizeIDs(s)
		ids[acc.a.ID] = list
		for _, id := range list {
			if s.Entries[id] == nil {
				needed[id] = true
			}
		}
	}
	resolved := make(map[string]*entry.Entry, len(needed))
	for id := range needed {
		if e := s.Entries[id]; e != nil {
			resolved[id] = e
			delete(needed, id)
		}
	}
	if len(needed) > 0 && s.HasColdStore() {
		if p.lookup == nil {
			p.lookup = s.NewColdEntryBatchLookup()
		}
		if p.lookup != nil {
			for id := range needed {
				if e := p.lookup.LookupWithoutEvidence(id); e != nil {
					resolved[id] = e
				}
			}
		}
		missing := make(map[string]bool)
		for id := range needed {
			if resolved[id] == nil {
				missing[id] = true
			}
		}
		if len(missing) > 0 {
			// Corrupt or absent sparse-index records fail open through the bounded batch scan.
			if found, _ := s.LookupColdBatch(missing, false); len(found) > 0 {
				for id, e := range found {
					resolved[id] = e
				}
			}
		}
	}
	for _, acc := range accs {
		list := ids[acc.a.ID]
		entries := make([]*entry.Entry, 0, len(list))
		for _, id := range list {
			e := s.Entries[id]
			if e == nil {
				e = resolved[id]
			}
			if e != nil {
				entries = append(entries, e)
			}
		}
		out[acc.a.ID] = entries
	}
	return out
}

// refreshForCtx is recalledFor plus one causal-invalidations rebuild. The rebuild performs another cold scan only
// when an earlier batch invalidated a ranked cold entry or an unranked cold promotion could have lowered the real
// candidate pool to or below recallAll; ordinary promotions of still-live entries need none.
// It must be called with the store lock held.
func (p *streamingRecallPlan) refreshForCtx(ctx context.Context, actions []*entry.Entry) (map[string][]*entry.Entry, error) {
	out := p.recalledFor(actions)
	if p == nil || !p.needsRescan {
		return out, nil
	}
	roundActions := p.actions
	p.Close()
	fresh, err := buildStreamingRecallPlanChecked(ctx, p.c, p.checkPause, p.s, roundActions, p.top)
	if err != nil {
		return nil, err
	}
	if fresh == nil {
		return out, nil
	}
	p.accs = fresh.accs
	p.actions = fresh.actions
	p.planHot = fresh.planHot
	p.lookup = nil
	out = p.recalledFor(actions)
	return out, nil
}

func (p *streamingRecallPlan) Close() {
	if p != nil && p.lookup != nil {
		p.lookup.Close()
		p.lookup = nil
	}
}

// recallStreamingBatchCtx computes exact recall(fullCorpus, a, top) for all actions in a single batch using
// one hot scan plus one bounded-batch streaming scan over the cold entries segment (no evidence loaded).
func recallStreamingBatchCtx(ctx context.Context, c *Curator, checkPause bool, s *store.State, actions []*entry.Entry, top int) (map[string][]*entry.Entry, error) {
	out := make(map[string][]*entry.Entry, len(actions))
	if s == nil || len(actions) == 0 {
		return out, nil
	}
	if !s.HasColdStore() {
		for _, a := range actions {
			out[a.ID] = recall(s, a, top)
		}
		return out, nil
	}
	p, err := buildStreamingRecallPlanChecked(ctx, c, checkPause, s, actions, top)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return out, nil
	}
	defer p.Close()
	return p.refreshForCtx(ctx, actions)
}

// ---- Streaming Daily consolidation execution ----------------------------------------------------------------------

func (c *Curator) consolidateStreamingExec(ctx context.Context, m model.Model, day string, run *store.Run, touched map[string]bool, lockStore, checkPause bool) error {
	tStart := time.Now()
	var consTouched map[string]bool
	if touched != nil {
		consTouched = make(map[string]bool, len(touched))
		for id := range touched {
			consTouched[id] = true
		}
	}
	type job struct {
		f   entry.Facet
		ids []string
	}
	var jobs []job

	if lockStore {
		c.St.Lock()
	}
	c.St.BeginEventBatch()
	initErr := c.noteActiveDaysStreamingChecked(ctx, day, checkPause)
	var byFacet map[entry.Facet][]pendingStub
	if initErr == nil {
		c.seedTypes()
		byFacet, initErr = c.pendingStubsStreaming(ctx, day, checkPause)
	}
	if initErr == nil {
		for _, f := range entry.Facets {
			stubs := byFacet[f]
			if len(stubs) == 0 {
				continue
			}
			if consTouched != nil {
				for _, st := range stubs {
					consTouched[st.id] = true
				}
			}
			run.Counts["consolidate_pending"] += len(stubs)
			if f == entry.People && c.Cards != nil {
				stubs = c.fileCardsStreaming(stubs, run)
			}
			if m != nil && len(stubs) > 0 {
				ids := make([]string, len(stubs))
				for i, st := range stubs {
					ids[i] = st.id
				}
				jobs = append(jobs, job{f: f, ids: ids})
			}
		}
	}
	if err := c.St.EndEventBatch(); err != nil {
		c.logf("event log flush: %v", err)
	}
	if lockStore {
		c.St.Unlock()
	}
	if initErr != nil {
		return initErr
	}
	prog := passProgressOf(ctx)
	if prog != nil {
		prog.EnterStage(DailyStageS3)
		priorReplay := 0
		if prog.cp != nil {
			priorReplay = prog.cp.priorRepliesForStep("consolidate")
		}
		c.logf("daily %s stage S3 start: pending=%d facets=%d replay_prior=%d", day, run.Counts["consolidate_pending"], len(jobs), priorReplay)
	}

	j := &consJudge{c: c, m: m, day: day, run: run, lockStore: lockStore, checkPause: checkPause}
	jctx, cancel := context.WithCancel(ctx)
	defer cancel()
	workers := c.workers()
	multipleFacets := len(jobs) >= 2
	parallel(jctx, workers, len(jobs), func(i int) {
		ids := jobs[i].ids
		batchNo := 0
		roundNo := 0
		var plan *streamingRecallPlan
		var queue []*entry.Entry
		closePlan := func() {
			if plan != nil {
				plan.Close()
				plan = nil
			}
		}
		defer closePlan()
		for (len(ids) > 0 || len(queue) > 0) && jctx.Err() == nil {
			if checkPause && c.BackgroundPaused() {
				j.setStop(ErrBackgroundPaused)
				cancel()
				return
			}
			if err := yieldStep(jctx); err != nil {
				j.setStop(err)
				cancel()
				return
			}
			if lockStore {
				memguard.EnsureHeadroomThrottled()
			}
			if len(queue) == 0 {
				// One cold scan serves a round of several model batches. The plan keeps only bounded compact
				// top lists; the full actions stay in this small queue and candidates are materialized per batch.
				roundNo++
				tScan := time.Now()
				j.lockState()
				window, nextIdx := c.resolvePendingWindow(ids, consolidateRecallRoundActions)
				if len(window) == 0 {
					j.unlockState()
					break
				}
				ids = ids[nextIdx:]
				var planErr error
				plan, planErr = buildStreamingRecallPlanChecked(jctx, c, checkPause, c.St.S, window, recallTop)
				queue = window
				j.unlockState()
				if planErr != nil {
					j.setStop(planErr)
					cancel()
					return
				}
				if prog != nil {
					c.logf("daily %s stage S3 round: facet=%s round=%d batch=%d actions=%d scan=%.2fs",
						day, jobs[i].f, roundNo, batchNo, len(window), time.Since(tScan).Seconds())
				}
			}
			probeN := min(consolidateBatchItems, len(queue))
			probe := queue[:probeN]
			j.lockState()
			recalled, refErr := plan.refreshForCtx(jctx, probe)
			var batch []*entry.Entry
			var batchIDs []string
			if refErr == nil {
				batch = consBatchWithRecall(probe, recalled)
				batchIDs = make([]string, len(batch))
				for idx, e := range batch {
					batchIDs[idx] = e.ID
				}
			}
			j.unlockState()
			if refErr != nil {
				j.setStop(refErr)
				cancel()
				return
			}
			queue = queue[len(batch):]
			cacheMore := multipleFacets || batchNo > 0 || len(queue) > 0 || len(ids) > 0
			err := j.judgeIDsStreaming(jctx, jobs[i].f, batchIDs, batch, recalled, plan, cacheMore)
			if len(queue) == 0 {
				// Keep the plan open until split-batch recursion has finished: both halves re-merge the latest
				// hot state through it, and a cold-invalidation rebuild may still be required.
				closePlan()
			}
			if err != nil {
				switch {
				case errors.Is(err, ErrBackgroundPaused):
					j.setStop(ErrBackgroundPaused)
					cancel()
				case errors.Is(err, pressure.ErrSuspended):
					j.setStop(err)
					cancel()
				case errors.Is(err, model.ErrPaused), errors.Is(err, model.ErrUnavailable):
					j.setStop(err)
					cancel()
				case jctx.Err() != nil:
				default:
					if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
						j.setStop(err)
						cancel()
					} else {
						j.lockState()
						run.Notes = append(run.Notes, fmt.Sprintf("整理（%s）：%v", jobs[i].f, err))
						run.Counts["consolidate_errors"]++
						j.unlockState()
					}
				}
			}
			batchNo++
		}
	})
	stop := j.getStop()
	if errors.Is(stop, ErrBackgroundPaused) {
		return ErrBackgroundPaused
	}
	if errors.Is(stop, pressure.ErrSuspended) {
		// Host-pressure suspension leaves S3 incomplete; returning nil here would let the daily pass mark the
		// stage done. Prefer the governed context's cause when it has one.
		if err := ctx.Err(); err != nil {
			return err
		}
		return stop
	}
	if stop != nil && (errors.Is(stop, context.Canceled) || errors.Is(stop, context.DeadlineExceeded)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		return stop
	}
	if errors.Is(stop, model.ErrPaused) {
		if lockStore {
			c.St.Lock()
		}
		run.Notes = append(run.Notes, "整理：模型等闸，新条目留到下次归档")
		if lockStore {
			c.St.Unlock()
		}
		return nil
	}
	if errors.Is(stop, model.ErrUnavailable) {
		if lockStore {
			c.St.Lock()
		}
		run.Notes = append(run.Notes, "整理：模型不可用，新条目留到下次归档")
		if lockStore {
			c.St.Unlock()
		}
		return nil
	}
	if stop != nil {
		// Cold-tier file read or other non-model failure must fail the pass rather
		// than being misreported as model unavailability.
		return stop
	}
	if err := c.runS3Tail(ctx, day, lockStore, checkPause,
		func() error { return c.cleanRelationsStreaming(ctx, checkPause, run) },
		func() error { return c.learnTypesStreaming(ctx, checkPause, run) },
		func() error {
			if latest := latestActiveDayOf(c.St.S); latest != "" && day < latest && consTouched != nil {
				expanded, err := c.expandTouchedWithAncestorsStreaming(ctx, checkPause, consTouched)
				if err != nil {
					return err
				}
				return c.settleSubsetStreaming(ctx, checkPause, day, run, expanded)
			}
			return c.settleSubsetStreaming(ctx, checkPause, day, run, nil)
		},
	); err != nil {
		return err
	}
	if prog != nil {
		replayed, recorded, misses := 0, 0, 0
		if prog.cp != nil {
			replayed, recorded, misses = prog.cp.replayStats()
		}
		c.logf("daily %s stage S3 done: pending=%d replayed=%d recorded=%d replay_miss=%d elapsed=%.1fs",
			day, run.Counts["consolidate_pending"], replayed, recorded, misses, time.Since(tStart).Seconds())
	}
	return nil
}

func (c *Curator) noteActiveDaysStreamingChecked(ctx context.Context, day string, checkPause bool) error {
	if err := c.dailyLoopCheckNow(ctx, checkPause); err != nil {
		return err
	}
	// The hot-entry active-day fold uses the history-era predicate so days
	// anchored only by era=history evidence never enter the global active-day
	// set. The legacy c.noteActiveDays fold is intentionally not called here
	// because it counts every evidence row without the era gate.
	noteActiveDaysHistoryAware(c.St.S, day)
	s := c.St.S
	if !s.HasColdStore() {
		return nil
	}
	add := func(d string) {
		if d == "" || len(d) != 10 {
			return
		}
		i := sort.SearchStrings(s.ActiveDays, d)
		if i < len(s.ActiveDays) && s.ActiveDays[i] == d {
			return
		}
		s.ActiveDays = slices.Insert(s.ActiveDays, i, d)
	}
	steps := 0
	return s.StreamColdEntries(true, func(e *entry.Entry) error {
		if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
			return err
		}
		if e.Grain == entry.Action && e.First <= day {
			// History-stamped evidence rows are excluded from the cold
			// active-day fold as well.
			for _, o := range HistoryFreeOccurrences(e) {
				if o.day <= day {
					add(o.day)
				}
			}
		}
		return nil
	})
}

func (c *Curator) pendingStubsStreaming(ctx context.Context, day string, checkPause bool) (map[entry.Facet][]pendingStub, error) {
	if err := c.dailyLoopCheckNow(ctx, checkPause); err != nil {
		return nil, err
	}
	s := c.St.S
	out := map[entry.Facet][]pendingStub{}
	steps := 0
	for _, e := range s.Entries {
		if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
			return nil, err
		}
		if !isPendingAction(e, day) {
			continue
		}
		out[e.Facet] = append(out[e.Facet], pendingStub{
			id: e.ID, facet: e.Facet, typeQ: norm.Q(e.Type), first: e.First,
		})
	}
	if s.HasColdStore() {
		if err := s.StreamColdEntryBatches(store.DefaultColdStreamBatchSize, false, func(batch []*entry.Entry) error {
			for _, e := range batch {
				if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
					return err
				}
				if !isPendingAction(e, day) {
					continue
				}
				out[e.Facet] = append(out[e.Facet], pendingStub{
					id: e.ID, facet: e.Facet, typeQ: norm.Q(e.Type), first: e.First, cold: true,
				})
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if err := c.dailyLoopCheckNow(ctx, checkPause); err != nil {
		return nil, err
	}
	for f := range out {
		sortPendingStubs(out[f])
	}
	return out, nil
}

func (c *Curator) fileCardsStreaming(stubs []pendingStub, run *store.Run) []pendingStub {
	if _, isDefault := c.Cards.(PeopleCards); isDefault {
		// PeopleCards.CardClass holds every People action for the card pass without mutating state.
		return nil
	}
	var rest []pendingStub
	const chunk = 256
	for start := 0; start < len(stubs); start += chunk {
		end := min(start+chunk, len(stubs))
		needCold := map[string]bool{}
		for _, st := range stubs[start:end] {
			if c.St.S.Entries[st.id] == nil {
				needCold[st.id] = true
			}
		}
		var coldMap map[string]*entry.Entry
		if len(needCold) > 0 {
			coldMap, _ = c.St.LookupColdBatch(needCold, true)
		}
		for _, st := range stubs[start:end] {
			a := c.St.S.Entries[st.id]
			if a == nil && coldMap != nil {
				a = coldMap[st.id]
			}
			if a == nil {
				continue
			}
			id, fresh, ok := c.Cards.CardClass(c.St.S, a)
			switch {
			case !ok:
				rest = append(rest, st)
				continue
			case id == "" && fresh != nil:
				_ = c.St.FaultInClosure([]string{a.ID})
				fresh.Facet, fresh.Grain, fresh.Person = entry.People, entry.Class, a.Person
				id = c.create(fresh, run.ID).ID
			case id != "":
				_ = c.St.FaultInClosure([]string{a.ID, id})
			}
			if id != "" && c.File(a.ID, id, run.ID) == nil {
				run.Counts["consolidate_card_filed"]++
			}
		}
	}
	return rest
}

// resolvePendingWindow loads up to wantCount live unfiled non-standalone actions from ids (looking up only the
// needed cold IDs with evidence for quotesOf), returning the resolved entries and the index in ids consumed.
func (c *Curator) resolvePendingWindow(ids []string, wantCount int) ([]*entry.Entry, int) {
	s := c.St.S
	var out []*entry.Entry
	idx := 0
	for len(out) < wantCount && idx < len(ids) {
		rem := wantCount - len(out)
		probeEnd := min(len(ids), idx+rem)
		needCold := map[string]bool{}
		for _, id := range ids[idx:probeEnd] {
			if s.Entries[id] == nil {
				needCold[id] = true
			}
		}
		var coldMap map[string]*entry.Entry
		if len(needCold) > 0 {
			coldMap, _ = c.St.LookupColdBatch(needCold, true)
		}
		for _, id := range ids[idx:probeEnd] {
			e := s.Entries[id]
			if e == nil && coldMap != nil {
				e = coldMap[id]
			}
			if e != nil && e.Live() && e.Parent == "" && !slices.Contains(e.Flags, flagStandalone) {
				out = append(out, e)
			}
		}
		idx = probeEnd
	}
	return out, idx
}

func consBatchWithRecall(as []*entry.Entry, recalled map[string][]*entry.Entry) []*entry.Entry {
	size := 0
	shown := map[string]bool{}
	for i, a := range as {
		t := norm.Tokens(a.Text+a.Situation+a.Choice+a.Why) + 120
		var fresh []string
		for _, e := range recalled[a.ID] {
			if !shown[e.ID] {
				fresh = append(fresh, e.ID)
				t += norm.Tokens(e.Shown()+e.Situation+e.Choice) + 30
			}
		}
		if i > 0 && (i >= consolidateBatchItems || size+t > consolidateBatchTokens) {
			return as[:i]
		}
		for _, id := range fresh {
			shown[id] = true
		}
		size += t
	}
	return as
}

func (j *consJudge) judgeIDsStreaming(ctx context.Context, f entry.Facet, batchIDs []string, preloaded []*entry.Entry, preRecalled map[string][]*entry.Entry, plan *streamingRecallPlan, multiple ...bool) error {
	cache := len(multiple) > 0 && multiple[0]
	if j.checkPause && j.c.BackgroundPaused() {
		return ErrBackgroundPaused
	}
	c, run := j.c, j.run
	j.lockState()
	s := c.St.S
	var batch []*entry.Entry
	if preloaded != nil && len(preloaded) == len(batchIDs) {
		for _, a := range preloaded {
			if live := s.Entries[a.ID]; live != nil {
				a = live
			}
			if a != nil && a.Live() {
				batch = append(batch, a)
			}
		}
	} else {
		needCold := map[string]bool{}
		for _, id := range batchIDs {
			if s.Entries[id] == nil {
				needCold[id] = true
			}
		}
		var coldMap map[string]*entry.Entry
		if len(needCold) > 0 {
			coldMap, _ = c.St.LookupColdBatch(needCold, true)
		}
		for _, id := range batchIDs {
			a := s.Entries[id]
			if a == nil && coldMap != nil {
				a = coldMap[id]
			}
			if a != nil && a.Live() {
				batch = append(batch, a)
			}
		}
	}
	if len(batch) == 0 {
		j.unlockState()
		return nil
	}
	recalled := preRecalled
	if recalled == nil {
		var rerr error
		if plan != nil {
			// Split recursion reaches this point after the first half's decisions were applied. Re-merge the
			// current hot state (and rebuild the cold top lists once if an invalidation requires it) instead of
			// reusing the parent batch's frozen candidate map.
			recalled, rerr = plan.refreshForCtx(ctx, batch)
		} else {
			recalled, rerr = recallStreamingBatchCtx(ctx, c, j.checkPause, s, batch, recallTop)
		}
		if rerr != nil {
			j.unlockState()
			return rerr
		}
	}
	in := consInput{Facet: string(f), Meaning: facetMeaning[f], Lang: c.language(), Types: c.typeNames(f), Rule: mergeRule[f], Entries: []consEntry{}}
	local := map[string]string{}
	short := map[string]string{}
	allowed := map[string][]string{}
	liveIDs := make([]string, len(batch))
	candByID := map[string]*entry.Entry{}
	for i, a := range batch {
		liveIDs[i] = a.ID
		it := consItem{ID: fmt.Sprintf("a%d", i+1), Type: a.Type, Text: a.Text, Situation: a.Situation, Choice: a.Choice, Rejected: a.Rejected,
			Why: a.Why, Object: a.Object, Pitfall: a.Pitfall, Fix: a.Fix, Part: a.Part, Day: a.First, Quotes: quotesOf(s, a, 2), Candidates: []string{}}
		for _, e := range recalled[a.ID] {
			candByID[e.ID] = e
			id, ok := short[e.ID]
			if !ok {
				id = fmt.Sprintf("e%d", len(short)+1)
				short[e.ID], local[id] = id, e.ID
				in.Entries = append(in.Entries, consEntry{ID: id, Grain: string(e.Grain), Type: e.Type, Text: e.Shown(), Situation: e.Situation,
					Choice: e.Choice, Object: e.Object, Count: e.Count, Handwritten: e.Origin == entry.Handwritten, Deleted: e.Deleted})
			}
			it.Candidates = append(it.Candidates, id)
		}
		local[it.ID] = a.ID
		allowed[it.ID] = it.Candidates
		in.Items = append(in.Items, it)
	}
	body, _ := json.Marshal(in)
	j.unlockState()

	resp, err := j.m.Complete(ctx, model.Request{Step: "consolidate", Tier: model.Small, System: consolidatePrompt, User: string(body),
		MaxTokens: consolidateMaxTokens, Schema: consolidateSchema, CacheSystem: model.BatchCache("consolidate", cache)})
	if cause, ok := model.SplitCauseOf(err); ok {
		j.lockState()
		if cause == model.SplitCauseRefused {
			run.Counts["consolidate_refused"]++
			run.Counts["consolidate_refused_skipped"] += len(liveIDs)
			c.St.BeginEventBatch()
			_ = c.St.FaultInClosure(liveIDs)
			for _, id := range liveIDs {
				if a := c.St.S.Entries[id]; a != nil && a.Live() {
					c.standalone(a, cause, run)
				}
			}
			_ = c.St.EndEventBatch()
			c.logf("consolidate: refused batch of %d item(s), skipped without splitting", len(liveIDs))
			j.unlockState()
			return nil
		}
		run.Counts["consolidate_unreadable"]++
		if len(liveIDs) == 1 {
			run.Counts["consolidate_unreadable_pending"]++
			c.logf("consolidate %s: single item unreadable, left pending for next pass", liveIDs[0])
			j.unlockState()
			return nil
		}
		j.unlockState()
		half := len(liveIDs) / 2
		if err := j.judgeIDsStreaming(ctx, f, liveIDs[:half], nil, nil, plan, multiple...); err != nil {
			return err
		}
		return j.judgeIDsStreaming(ctx, f, liveIDs[half:], nil, nil, plan, multiple...)
	}
	if err != nil {
		return err
	}
	var out consOutput
	if err := json.Unmarshal([]byte(extractJSON(resp.Text)), &out); err != nil {
		j.lockState()
		run.Counts["consolidate_calls"]++
		j.unlockState()
		return fmt.Errorf("consolidation answer: %w", err)
	}

	j.lockState()
	defer j.unlockState()
	c.St.BeginEventBatch()
	defer func() { _ = c.St.EndEventBatch() }()
	run.Counts["consolidate_calls"]++

	// Fault in ONLY the exact cold entries (plus their Members/Counters closure) touched by this batch's decisions.
	c.faultInDecisionTargets(f, liveIDs, out.Decisions, local, allowed, candByID)

	liveBatch := make([]*entry.Entry, 0, len(liveIDs))
	for _, id := range liveIDs {
		if a := c.St.S.Entries[id]; a != nil {
			liveBatch = append(liveBatch, a)
		}
	}
	c.applyDecisions(f, liveBatch, out.Decisions, local, allowed, run)
	return nil
}

// faultInDecisionTargets inspects a model batch's consolidation decisions and faults in ONLY the cold actions,
// targets, their Members/Counters closures, matching sameClass / afterWrong entries, and referencing abstracts
// that applyDecisions will read or mutate (leaving the rest of the cold tier untouched on disk).
func (c *Curator) faultInDecisionTargets(
	f entry.Facet,
	liveIDs []string,
	ds []consDecision,
	local map[string]string,
	allowed map[string][]string,
	candByID map[string]*entry.Entry,
) {
	if !c.St.HasColdTier() || c.St.ColdLoaded() {
		return
	}
	rootsMap := map[string]bool{}
	addRoot := func(id string) {
		if id != "" {
			rootsMap[id] = true
		}
	}
	for _, id := range liveIDs {
		addRoot(id)
	}

	type newCheck struct {
		aid  string
		text string
		n    *consNew
	}
	var newChecks []newCheck
	var wrongTargetIDs []string
	var mergeActionFromIDs []string

	seenItem := map[string]bool{}
	for _, d := range ds {
		aid := local[d.Item]
		if aid == "" || seenItem[d.Item] {
			continue
		}
		seenItem[d.Item] = true
		addRoot(aid)
		target := ""
		if d.Entry != "" && slices.Contains(allowed[d.Item], d.Entry) {
			target = local[d.Entry]
		}
		act := d.Action
		if d.Entry != "" && target == "" && (act == "file" || act == "counter" || act == "replaces") {
			act = "none"
		}
		switch act {
		case "file":
			if target != "" {
				addRoot(target)
				t := c.St.S.Entries[target]
				if t == nil {
					t = candByID[target]
				}
				if t != nil {
					if markedWrong(t) {
						wrongTargetIDs = append(wrongTargetIDs, target)
					} else if t.Grain == entry.Action {
						mergeActionFromIDs = append(mergeActionFromIDs, aid)
					}
				}
			}
		case "counter":
			if target != "" {
				addRoot(target)
			}
		case "replaces":
			if target != "" {
				addRoot(target)
				t := c.St.S.Entries[target]
				if t == nil {
					t = candByID[target]
				}
				if f != entry.World && t != nil && t.Grain != entry.Action {
					newChecks = append(newChecks, newCheck{aid: aid, n: &consNew{Type: t.Type}})
				}
			}
		case "new":
			if f != entry.World && d.New != nil && strings.TrimSpace(d.New.Text) != "" {
				newChecks = append(newChecks, newCheck{aid: aid, text: strings.TrimSpace(d.New.Text), n: d.New})
			}
		}
	}

	roots := make([]string, 0, len(rootsMap))
	for id := range rootsMap {
		roots = append(roots, id)
	}
	_ = c.St.FaultInClosure(roots)

	// Populate action text/fields for replaces-created classes now that actions are faulted in.
	for i := range newChecks {
		if newChecks[i].text == "" {
			if a := c.St.S.Entries[newChecks[i].aid]; a != nil {
				newChecks[i].text = strings.TrimSpace(a.Text)
				newChecks[i].n.Text = a.Text
				newChecks[i].n.Situation = a.Situation
				newChecks[i].n.Choice = a.Choice
			}
		}
	}

	// If any decision triggers newClass (sameClass / create ID collision), afterWrong, or Merge(action->action),
	// run a single bounded streaming cold scan to find any cold matches and fault in ONLY those matches.
	if len(newChecks) == 0 && len(wrongTargetIDs) == 0 && len(mergeActionFromIDs) == 0 {
		return
	}
	wantMarks := map[string]bool{}
	for _, tid := range wrongTargetIDs {
		wantMarks[flagOnceWrong+tid] = true
	}
	mergeFromSet := map[string]bool{}
	for _, fid := range mergeActionFromIDs {
		mergeFromSet[fid] = true
	}
	createIDs := map[string]bool{}
	for _, nc := range newChecks {
		if a := c.St.S.Entries[nc.aid]; a != nil && nc.text != "" {
			person := ""
			if a.Facet == entry.People {
				person = a.Person
			}
			cid := EntryID(a.Facet, entry.Class, nc.text, person)
			if c.St.S.Entries[cid] == nil {
				createIDs[cid] = true
			}
		}
	}
	type bestMatch struct {
		id  string
		top float64
		hit bool // exact match found
	}
	bestSame := make([]bestMatch, len(newChecks))
	for i := range bestSame {
		bestSame[i].top = sameClass
	}
	extraFault := map[string]bool{}

	_ = c.St.S.StreamColdEntryBatches(store.DefaultColdStreamBatchSize, false, func(batch []*entry.Entry) error {
		for _, e := range batch {
			if createIDs[e.ID] {
				extraFault[e.ID] = true
			}
			if len(wantMarks) > 0 && e.Facet == f && e.Live() {
				for _, fl := range e.Flags {
					if wantMarks[fl] {
						extraFault[e.ID] = true
						break
					}
				}
			}
			if len(mergeFromSet) > 0 && e.Grain == entry.Abstract {
				for _, mid := range e.Members {
					if mergeFromSet[mid] {
						extraFault[e.ID] = true
						break
					}
				}
			}
			if len(newChecks) > 0 && e.Facet == f && e.Grain == entry.Class && e.Live() && !slices.Contains(e.Flags, flagNoAutoMerge) {
				for i, nc := range newChecks {
					if bestSame[i].hit {
						continue
					}
					a := c.St.S.Entries[nc.aid]
					if a == nil || (a.Facet == entry.People && e.Person != a.Person) || !overlaps(e.Scopes, a.Scopes) {
						continue
					}
					if norm.Q(e.Text) == norm.Q(nc.text) ||
						(nc.n.Situation != "" && norm.Q(e.Type) == norm.Q(nc.n.Type) &&
							norm.Q(e.Situation) == norm.Q(nc.n.Situation) &&
							norm.Q(e.Choice) == norm.Q(nc.n.Choice)) {
						bestSame[i] = bestMatch{id: e.ID, hit: true}
						continue
					}
					if jac := norm.Jaccard(e.Text, nc.text); jac >= bestSame[i].top {
						bestSame[i] = bestMatch{id: e.ID, top: jac}
					}
				}
			}
		}
		return nil
	})
	for _, bm := range bestSame {
		if bm.id != "" {
			extraFault[bm.id] = true
		}
	}
	if len(extraFault) > 0 {
		extraList := make([]string, 0, len(extraFault))
		for id := range extraFault {
			extraList = append(extraList, id)
		}
		_ = c.St.FaultInClosure(extraList)
	}
}

func (c *Curator) cleanRelationsStreaming(ctx context.Context, checkPause bool, run *store.Run) error {
	if err := c.dailyLoopCheckNow(ctx, checkPause); err != nil {
		return err
	}
	s := c.St.S
	if !s.HasColdStore() {
		return c.cleanRelationsCtx(ctx, checkPause, run)
	}
	var coldHits []string
	steps := 0
	if err := s.StreamColdEntries(true, func(e *entry.Entry) error {
		if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
			return err
		}
		if !e.Live() || e.Pinned || e.User != nil {
			return nil
		}
		if e.Facet != entry.World || e.Predicate == "" {
			return nil
		}
		if (unresolvedEnd(e) && !slices.Contains(e.Flags, flagUnresolved)) || RelationProblemWith(s, e) != "" {
			coldHits = append(coldHits, e.ID)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := c.dailyLoopCheckNow(ctx, checkPause); err != nil {
		return err
	}
	if len(coldHits) > 0 {
		hitMap := make(map[string]bool, len(coldHits))
		for _, id := range coldHits {
			hitMap[id] = true
		}
		_, _ = c.St.FaultInBatch(hitMap)
	}
	return c.cleanRelationsCtx(ctx, checkPause, run)
}

func (c *Curator) learnTypesStreaming(ctx context.Context, checkPause bool, run *store.Run) error {
	if err := c.dailyLoopCheckNow(ctx, checkPause); err != nil {
		return err
	}
	s := c.St.S
	if !s.HasColdStore() {
		return c.learnTypesCtx(ctx, checkPause, run)
	}
	seen := map[entry.Facet]map[string]int{}
	add := func(e *entry.Entry) {
		if e == nil || e.Type == "" || e.Facet == entry.World || !e.Live() {
			return
		}
		if seen[e.Facet] == nil {
			seen[e.Facet] = map[string]int{}
		}
		seen[e.Facet][resolveType(s, e.Facet, e.Type)]++
	}
	steps := 0
	for _, e := range s.Entries {
		if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
			return err
		}
		add(e)
	}
	if err := s.StreamColdEntryBatches(store.DefaultColdStreamBatchSize, false, func(batch []*entry.Entry) error {
		for _, e := range batch {
			if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
				return err
			}
			add(e)
		}
		return nil
	}); err != nil {
		return err
	}
	for f, byName := range seen {
		for _, name := range sortedKeys(byName) {
			if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
				return err
			}
			i := slices.IndexFunc(s.Types[f], func(t entry.TypeDef) bool { return norm.Q(t.Name) == norm.Q(name) })
			if i < 0 {
				s.Types[f] = append(s.Types[f], entry.TypeDef{Name: name, Origin: typeProposed})
				i = len(s.Types[f]) - 1
			}
			t := &s.Types[f][i]
			t.Seen = max(t.Seen, byName[name])
			if t.Origin == typeProposed && t.Seen >= minTypeSeen {
				t.Origin = typeModel
				run.Counts["types_learned"]++
			}
		}
	}
	return c.dailyLoopCheckNow(ctx, checkPause)
}

func (c *Curator) expandTouchedWithAncestorsStreaming(ctx context.Context, checkPause bool, touched map[string]bool) (map[string]bool, error) {
	if err := c.dailyLoopCheckNow(ctx, checkPause); err != nil {
		return nil, err
	}
	s := c.St.S
	if len(touched) == 0 || !s.HasColdStore() {
		return expandTouchedWithAncestors(s, touched), nil
	}
	out := expandTouchedWithAncestors(s, touched)
	steps := 0
	// Walk cold parent chains and cold classes/abstracts referencing touched IDs.
	if err := s.StreamColdEntryBatches(store.DefaultColdStreamBatchSize, false, func(batch []*entry.Entry) error {
		for _, e := range batch {
			if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
				return err
			}
			if e == nil || out[e.ID] {
				continue
			}
			if e.Grain != entry.Action &&
				(slices.ContainsFunc(e.Members, func(m string) bool { return out[m] }) ||
					slices.ContainsFunc(e.Counters, func(m string) bool { return out[m] })) {
				out[e.ID] = true
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := c.dailyLoopCheckNow(ctx, checkPause); err != nil {
		return nil, err
	}
	return out, nil
}

// ---- Exact streaming 3-grain status settling (Action -> Class -> Abstract) ----------------------------------------

// tallyLeaf holds only the compact fields needed from a cold member/counter entry to run tally(),
// classNeedsRecount(), and abstractStable() identically without retaining full cold entries in RAM.
type tallyLeaf struct {
	occ            []occurrence
	kinds          []string
	scopes         []entry.Scope
	scopeDefaulted bool
	explicitGlobal bool
	members        []string
	grain          entry.Grain
	status         entry.Status
	live           bool
	deleted        bool
}

func makeTallyLeaf(s *store.State, e *entry.Entry) *tallyLeaf {
	return &tallyLeaf{
		occ:            HistoryFreeOccurrencesInState(s, e),
		kinds:          slices.Clone(e.Kinds),
		scopes:         slices.Clone(e.Scopes),
		scopeDefaulted: e.ScopeDefaulted,
		explicitGlobal: EntryHasExplicitGlobalInState(s, e),
		members:        slices.Clone(e.Members),
		grain:          e.Grain,
		status:         e.Status,
		live:           e.Live(),
		deleted:        e.Deleted,
	}
}

func tallyWithLeaves(s *store.State, coldLeaves map[string]*tallyLeaf, e *entry.Entry) Tally {
	var t Tally
	addOcc := func(occ []occurrence, kinds []string) {
		for _, o := range occ {
			if !slices.Contains(t.For, o) {
				t.For = append(t.For, o)
			}
		}
		for _, k := range kinds {
			if !slices.Contains(t.Kinds, k) {
				t.Kinds = append(t.Kinds, k)
			}
		}
	}
	var walkMembers func(mids []string, depth int)
	walkMembers = func(mids []string, depth int) {
		for _, id := range mids {
			if depth > 2 {
				continue
			}
			if m := s.Entries[id]; m != nil {
				if m.Deleted {
					continue
				}
				if m.Grain == entry.Action {
					addOcc(HistoryFreeOccurrencesInState(s, m), m.Kinds)
				} else {
					walkMembers(m.Members, depth+1)
				}
				continue
			}
			if lf := coldLeaves[id]; lf != nil {
				if lf.deleted {
					continue
				}
				if lf.grain == entry.Action {
					addOcc(lf.occ, lf.kinds)
				} else {
					walkMembers(lf.members, depth+1)
				}
			}
		}
	}
	if e.Grain == entry.Action || len(e.Members) == 0 || e.Origin != entry.Behavior {
		addOcc(HistoryFreeOccurrencesInState(s, e), e.Kinds)
	}
	walkMembers(e.Members, 0)
	if e.Grain == entry.Action && e.Count > len(t.For) {
		for i := len(t.For); i < e.Count; i++ {
			t.For = append(t.For, occurrence{"trimmed", e.First})
		}
	}
	for _, id := range e.Counters {
		if m := s.Entries[id]; m != nil {
			for _, o := range HistoryFreeOccurrencesInState(s, m) {
				if !slices.Contains(t.Against, o) {
					t.Against = append(t.Against, o)
				}
			}
		} else if lf := coldLeaves[id]; lf != nil {
			for _, o := range lf.occ {
				if !slices.Contains(t.Against, o) {
					t.Against = append(t.Against, o)
				}
			}
		}
	}
	for _, o := range append(slices.Clone(t.For), t.Against...) {
		if o.ref != "trimmed" && !slices.Contains(t.Refs, o.ref) {
			t.Refs = append(t.Refs, o.ref)
		}
		if !slices.Contains(t.Days, o.day) {
			t.Days = append(t.Days, o.day)
		}
	}
	sort.Strings(t.Days)
	sort.Strings(t.Kinds)
	return t
}

func classNeedsRecountWithLeaves(s *store.State, coldLeaves map[string]*tallyLeaf, e *entry.Entry, t Tally) bool {
	return classNeedsRecountWithLeavesForMode(s, coldLeaves, e, t, ApplicabilityMergeOff, nil)
}

func classNeedsRecountWithLeavesForMode(s *store.State, coldLeaves map[string]*tallyLeaf, e *entry.Entry, t Tally, mode string, shadowCol *curateShadowSettleCollector) bool {
	var memberParties []ScopeParty
	var scopes []entry.Scope
	var defaulted bool
	computedScopes := false
	computeScopes := func() {
		if computedScopes {
			return
		}
		computedScopes = true
		memberParties = make([]ScopeParty, 0, len(e.Members))
		for _, id := range e.Members {
			if m := s.Entries[id]; m != nil {
				memberParties = append(memberParties, scopePartyOfInState(s, m))
			} else if lf := coldLeaves[id]; lf != nil {
				memberParties = append(memberParties, ScopeParty{Scopes: lf.scopes, Defaulted: lf.scopeDefaulted, ExplicitGlobal: lf.explicitGlobal})
			}
		}
		scopes, defaulted = accumulateScopesForMode(mode, scopePartyOfInState(s, e), memberParties...)
		if NormalizeApplicabilityMerge(mode) == ApplicabilityMergeShadow && shadowCol != nil {
			scopedScopes, _ := accumulateScopesScoped(scopePartyOfInState(s, e), memberParties...)
			shadowCol.recordClassScopeDiff(e.ID, scopes, scopedScopes)
		}
	}
	if NormalizeApplicabilityMerge(mode) == ApplicabilityMergeShadow && shadowCol != nil {
		computeScopes()
	}
	if e.Count != len(t.For) || e.Chances != len(t.For)+len(t.Against) {
		return true
	}
	var refs, days []string
	for _, o := range t.For {
		if !slices.Contains(refs, o.ref) {
			refs = append(refs, o.ref)
		}
		if !slices.Contains(days, o.day) {
			days = append(days, o.day)
		}
	}
	sort.Strings(days)
	if e.Sessions != len(refs) || !slices.Equal(e.ActiveDays, days) || !slices.Equal(e.Kinds, t.Kinds) {
		return true
	}
	if len(days) > 0 && (e.First != days[0] || e.Last != days[len(days)-1]) {
		return true
	}
	computeScopes()
	if !slices.Equal(e.Scopes, scopes) || e.ScopeDefaulted != defaulted {
		return true
	}
	if e.Facet == entry.World && e.Predicate != "" && e.SingleSource != (len(refs) < 2) {
		return true
	}
	return false
}

func abstractStableWithLeaves(s *store.State, coldLeaves map[string]*tallyLeaf, e *entry.Entry) bool {
	n := 0
	for _, id := range e.Members {
		if m := s.Entries[id]; m != nil {
			if m.Live() && m.Status == entry.Stable {
				n++
			}
		} else if lf := coldLeaves[id]; lf != nil && lf.live && lf.status == entry.Stable {
			n++
		}
	}
	return n >= 2 || e.Origin != entry.Behavior && (e.Origin != entry.Seed || e.Status == entry.Stable)
}

// settleSubsetStreaming settles all live non-retired entries in exact Action -> Class -> Abstract sorted-ID
// order without loading the cold tier into memory. Only entries whose recount or status/flags actually change
// are faulted into s.Entries (with their Members/Counters closure when recounting).
func (c *Curator) settleSubsetStreaming(ctx context.Context, checkPause bool, today string, run *store.Run, onlyIDs map[string]bool) error {
	if err := c.dailyLoopCheckNow(ctx, checkPause); err != nil {
		return err
	}
	s := c.St.S
	if !s.HasColdStore() {
		return c.settleSubsetCtx(ctx, checkPause, today, run, onlyIDs)
	}
	if onlyIDs != nil {
		roots := make([]string, 0, len(onlyIDs))
		for id := range onlyIDs {
			roots = append(roots, id)
		}
		_ = c.St.FaultInClosure(roots)
		return c.settleSubsetCtx(ctx, checkPause, today, run, onlyIDs)
	}

	effectiveToday := maxDay(today, latestActiveDayOf(s))
	mode := c.applicabilityMergeMode()
	c.noteApplicabilityMergeCoercion(run)
	var shadowCol *curateShadowSettleCollector
	if mode == ApplicabilityMergeShadow {
		runID := ""
		if run != nil {
			runID = run.ID
		}
		shadowCol = newCurateShadowSettleCollector(runID)
	}
	claimsMode := c.Config().ClaimsReadMode()
	var claimsSrcOn *exitline.ClaimsSource
	if claimsMode != ClaimsReadOff && c.St != nil && strings.TrimSpace(c.St.Dir) != "" {
		loaded, issues, ok, lerr := store.LoadApplicabilityCorrectionsStrict(c.St.Dir)
		if !ok {
			cnt, stopped, reason := store.FormatApplicabilityLogIssues(issues, lerr)
			c.logf("streaming_daily: applicability-corrections.jsonl unreadable (issues=%d stopped=%t reason=%s); falling back to claims_read=off", cnt, stopped, reason)
			claimsMode = ClaimsReadOff
		} else {
			corrIdx := settle.NewApplicabilityCorrectionIndex(loaded)
			claimsSrcOn = BuildClaimsSource(s, ClaimsReadOn, loaded, corrIdx, true, nil, nil)
		}
	} else if claimsMode != ClaimsReadOff {
		claimsSrcOn = BuildClaimsSource(s, ClaimsReadOn, nil, nil, true, nil, nil)
	}
	var readCache *exitline.ClaimsReadCache
	if claimsSrcOn != nil {
		lookupCache := store.NewEntryLookupCache(s)
		defer lookupCache.Close()
		readCache = exitline.NewClaimsReadCache(0)
		defer readCache.Clear()
		claimsSrcOn.Lookup = lookupCache.Func()
		claimsSrcOn.LookupUncached = false
		claimsSrcOn.ReadCache = readCache
	}

	// Step 1: discover which cold entry IDs are referenced by any hot or cold Class/Abstract's Members/Counters.
	wantedIDs := map[string]bool{}
	coldClassMembers := map[string][]string{}
	addDeps := func(e *entry.Entry) {
		if e == nil || e.Grain == entry.Action {
			return
		}
		for _, mid := range e.Members {
			if mid != "" {
				wantedIDs[mid] = true
			}
		}
		for _, cid := range e.Counters {
			if cid != "" {
				wantedIDs[cid] = true
			}
		}
	}
	steps := 0
	for _, e := range s.Entries {
		if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
			return err
		}
		addDeps(e)
	}
	hasColdClass := false
	hasColdAbstract := false
	if err := s.StreamColdEntryBatches(store.DefaultColdStreamBatchSize, false, func(batch []*entry.Entry) error {
		for _, e := range batch {
			if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
				return err
			}
			if e.Grain == entry.Action {
				continue
			}
			if len(e.Members) > 0 {
				coldClassMembers[e.ID] = slices.Clone(e.Members)
			}
			addDeps(e)
			if e.Live() && e.Status != entry.Retired {
				if e.Grain == entry.Class {
					hasColdClass = true
				} else if e.Grain == entry.Abstract {
					hasColdAbstract = true
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	// Expand depth-2 / depth-3 members (Abstract -> Class -> Action) for cold intermediate classes.
	for depth := 0; depth < 2; depth++ {
		var extra []string
		for id := range wantedIDs {
			if mids := coldClassMembers[id]; len(mids) > 0 {
				for _, m := range mids {
					if m != "" && !wantedIDs[m] {
						extra = append(extra, m)
					}
				}
			} else if e := s.Entries[id]; e != nil && len(e.Members) > 0 {
				for _, m := range e.Members {
					if m != "" && !wantedIDs[m] {
						extra = append(extra, m)
					}
				}
			}
		}
		if len(extra) == 0 {
			break
		}
		for _, id := range extra {
			wantedIDs[id] = true
		}
	}
	coldClassMembers = nil

	coldLeaves := make(map[string]*tallyLeaf, min(len(wantedIDs), 16384))

	settleOne := func(g entry.Grain, e *entry.Entry, isCold bool) {
		if e == nil || e.Grain != g || !e.Live() || e.Status == entry.Retired {
			return
		}
		id := e.ID
		var t Tally
		if g == entry.Action {
			t = tally(s, e)
		} else {
			t = tallyWithLeaves(s, coldLeaves, e)
		}
		recounted := false
		if g != entry.Action && classNeedsRecountWithLeavesForMode(s, coldLeaves, e, t, mode, shadowCol) {
			if isCold {
				store.InternEntry(e)
				c.St.PutNewEntry(e)
				isCold = false
			}
			_ = c.St.FaultInClosure([]string{id})
			e = c.mutateEntry(id)
			recountWithMode(s, e, mode)
			t = tally(s, e)
			recounted = true
			if readCache != nil {
				readCache.Clear()
			}
		}
		var d Decision
		var ask bool
		if claimsMode == ClaimsReadOn {
			d, ask = SettleWithClaimsSource(s, e, t, effectiveToday, mode, claimsSrcOn)
		} else {
			d, ask = SettleWithMode(s, e, t, effectiveToday, mode)
		}
		if claimsMode == ClaimsReadShadow && run != nil {
			claimsDec, _ := SettleWithClaimsSource(s, e, t, effectiveToday, mode, claimsSrcOn)
			if claimsDec.Status != d.Status {
				run.Counts["claims_read_settle_diff"]++
				recordClaimsShadowDiff(run, id, mode, d, claimsDec)
			}
		}
		if mode == ApplicabilityMergeShadow && shadowCol != nil {
			scopedDec, _ := settleScoped(s, e, t, effectiveToday)
			shadowCol.recordThreshold(s, e, d, scopedDec)
		}
		if g == entry.Abstract && d.Status == entry.Stable && !abstractStableWithLeaves(s, coldLeaves, e) {
			d = Decision{entry.Candidate, "fewer than two stable member classes"}
		}
		if mode != ApplicabilityMergeOn && d.Status == entry.Stable && slices.Contains(e.Flags, flagImpactNone+basis(e)) && !userTouched(e) {
			d = Decision{entry.Candidate, "no impact found by the weekly review"}
		}
		if !ask && d.Status == e.Status {
			return
		}
		if isCold {
			store.InternEntry(e)
			c.St.PutNewEntry(e)
		}
		var patch *entry.EventPatch
		if ask {
			e = c.mutateEntry(id)
			e.Flags = appendFlag(e.Flags, flagAskedDormant)
			run.Counts["ask_dormant"]++
			patch = &entry.EventPatch{FlagsAdd: []string{flagAskedDormant}}
		}
		if recounted && (d.Status != e.Status || ask) {
			if patch == nil {
				patch = &entry.EventPatch{}
			}
			patch.Recount = true
		}
		if d.Status != e.Status {
			run.Counts["status_"+string(d.Status)]++
			c.setStatusWithPatch(e, d.Status, d.Why, run.ID, patch)
			if readCache != nil {
				readCache.Clear()
			}
		} else if patch != nil {
			patch.KeepUpdated = true
			c.commitPatch(entry.EvStatus, e, "", "ask_dormant", run.ID, patch)
			if readCache != nil {
				readCache.Clear()
			}
		}
	}

	// Step 2 (Grain 1: Action): 2-way merge hot Actions and streaming cold entries in sorted-ID order,
	// extracting compact tallyLeaf for wantedIDs in the same single streaming pass.
	hotActIDs := make([]string, 0)
	for id, e := range s.Entries {
		if e != nil && e.Grain == entry.Action && e.Live() && e.Status != entry.Retired {
			hotActIDs = append(hotActIDs, id)
		}
	}
	sort.Strings(hotActIDs)
	hi := 0
	flushHotAct := func(limitID string) error {
		for hi < len(hotActIDs) && (limitID == "" || hotActIDs[hi] < limitID) {
			if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
				return err
			}
			settleOne(entry.Action, s.Entries[hotActIDs[hi]], false)
			hi++
		}
		return nil
	}
	if err := s.StreamColdEntries(true, func(e *entry.Entry) error {
		if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
			return err
		}
		if e.Grain == entry.Action && e.Live() && e.Status != entry.Retired {
			if err := flushHotAct(e.ID); err != nil {
				return err
			}
			settleOne(entry.Action, e, true)
		}
		if wantedIDs[e.ID] && s.Entries[e.ID] == nil {
			coldLeaves[e.ID] = makeTallyLeaf(s, e)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := flushHotAct(""); err != nil {
		return err
	}

	// Step 3 (Grain 2: Class): 2-way merge hot Classes and streaming cold Classes in sorted-ID order.
	hotClassIDs := make([]string, 0)
	for id, e := range s.Entries {
		if e != nil && e.Grain == entry.Class && e.Live() && e.Status != entry.Retired {
			hotClassIDs = append(hotClassIDs, id)
		}
	}
	sort.Strings(hotClassIDs)
	if !hasColdClass {
		for _, id := range hotClassIDs {
			if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
				return err
			}
			settleOne(entry.Class, s.Entries[id], false)
		}
	} else {
		ci := 0
		flushHotClass := func(limitID string) error {
			for ci < len(hotClassIDs) && (limitID == "" || hotClassIDs[ci] < limitID) {
				if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
					return err
				}
				settleOne(entry.Class, s.Entries[hotClassIDs[ci]], false)
				ci++
			}
			return nil
		}
		if err := s.StreamColdEntries(true, func(e *entry.Entry) error {
			if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
				return err
			}
			if e.Grain != entry.Class || !e.Live() || e.Status == entry.Retired {
				return nil
			}
			if err := flushHotClass(e.ID); err != nil {
				return err
			}
			settleOne(entry.Class, e, true)
			if s.Entries[e.ID] == nil {
				if lf := coldLeaves[e.ID]; lf != nil {
					lf.status = e.Status
					lf.live = e.Live()
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if err := flushHotClass(""); err != nil {
			return err
		}
	}

	// Step 4 (Grain 3: Abstract): 2-way merge hot Abstracts and streaming cold Abstracts in sorted-ID order.
	hotAbsIDs := make([]string, 0)
	for id, e := range s.Entries {
		if e != nil && e.Grain == entry.Abstract && e.Live() && e.Status != entry.Retired {
			hotAbsIDs = append(hotAbsIDs, id)
		}
	}
	sort.Strings(hotAbsIDs)
	if !hasColdAbstract {
		for _, id := range hotAbsIDs {
			if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
				return err
			}
			settleOne(entry.Abstract, s.Entries[id], false)
		}
	} else {
		ai := 0
		flushHotAbs := func(limitID string) error {
			for ai < len(hotAbsIDs) && (limitID == "" || hotAbsIDs[ai] < limitID) {
				if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
					return err
				}
				settleOne(entry.Abstract, s.Entries[hotAbsIDs[ai]], false)
				ai++
			}
			return nil
		}
		if err := s.StreamColdEntries(true, func(e *entry.Entry) error {
			if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
				return err
			}
			if e.Grain != entry.Abstract || !e.Live() || e.Status == entry.Retired {
				return nil
			}
			if err := flushHotAbs(e.ID); err != nil {
				return err
			}
			settleOne(entry.Abstract, e, true)
			return nil
		}); err != nil {
			return err
		}
		if err := flushHotAbs(""); err != nil {
			return err
		}
	}
	if err := c.dailyLoopCheckNow(ctx, checkPause); err != nil {
		return err
	}
	if mode == ApplicabilityMergeShadow {
		c.flushShadowRun(run, shadowCol)
	}
	return nil
}
