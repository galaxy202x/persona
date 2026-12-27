package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/bits"
	"math/rand"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func testExitQuarantine(t testing.TB, ids ...string) *entry.ExitQuarantine {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"version": 1, "ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	q, reason, _ := entry.ParseExitQuarantine(raw)
	if q == nil {
		t.Fatalf("ParseExitQuarantine failed: %s", reason)
	}
	return q
}

// oracleQueryLiveRecallCandidates is a test-only brute-force full-scan reference
// oracle used strictly for differential parity testing against the production
// inverted-index lookup path.
func oracleQueryLiveRecallCandidates(
	in RecallProjectionInputs,
	derived *recallSnapshotDerived,
	req memsrc.RecallRequest,
	opts memsrc.RecallIndexOptions,
) ([]memsrc.RecallItem, *memsrc.RecallCorpusStats) {
	allowLife := memsrc.RecallRequestAllowsLife(req)
	day := opts.NowDay
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}

	var wantIDs map[string]bool
	if req.Trigger == memsrc.RecallTriggerMissRetry && len(req.ItemIDs) > 0 {
		wantIDs = make(map[string]bool, len(req.ItemIDs))
		for _, id := range req.ItemIDs {
			if id = strings.TrimSpace(id); id != "" {
				wantIDs[id] = true
			}
		}
	}

	qTerms := memsrc.TokenizeRecallQueryTerms(req.Query)
	if len(qTerms) > 64 {
		qTerms = qTerms[:64]
	}
	ents, projs := memsrc.NormalizeRecallRequestAnchors(req.Entities, req.Projects)
	if len(qTerms) == 0 && len(ents) == 0 && len(projs) == 0 && len(wantIDs) == 0 {
		return nil, nil
	}
	if len(qTerms) == 0 && len(ents) == 0 && len(projs) == 0 {
		return projectExplicitLiveIDs(in, wantIDs, derived, allowLife, opts, day), nil
	}

	matcher := memsrc.NewRecallTokenMatcher(qTerms, ents, projs)
	var df [64]int
	var entDF, projDF [16]int
	totalDocs := 0

	var cands, sidecarCands []liveScanCand
	var aBuf, bBuf [16]string
	record := func(aM, bM uint64, eM, pM uint16) bool {
		hit := aM | bM
		for m := hit; m != 0; m &= m - 1 {
			df[bits.TrailingZeros64(m)]++
		}
		for m := eM; m != 0; m &= m - 1 {
			entDF[bits.TrailingZeros16(m)]++
		}
		for m := pM; m != 0; m &= m - 1 {
			projDF[bits.TrailingZeros16(m)]++
		}
		return hit != 0 || eM != 0 || pM != 0
	}

	if in.State != nil {
		for _, e := range in.State.Entries {
			if !liveEligibleEntry(in.State, e, derived.entityNames, derived.excluded, allowLife) || req.ExitQuarantine.Has(e.ID) {
				continue
			}
			totalDocs++
			mt := memsrc.ExtractRecallMatchText(aBuf[:0], bBuf[:0], e, nil, nil, derived.entityNames)
			aM, bM, eM, pM := matcher.Match(mt)
			if record(aM, bM, eM, pM) {
				cands = append(cands, liveScanCand{e: e, anchorMask: aM, bodyMask: bM, entMask: eM, projMask: pM})
			}
		}
	}
	for i := range derived.sidecars {
		cls := derived.sidecarCls[i]
		if cls == memsrc.RecallPrivacyBlock || (cls == memsrc.RecallPrivacyOwnerPrivate && !allowLife) || req.ExitQuarantine.Has(derived.sidecars[i].ID) {
			continue
		}
		totalDocs++
		mt := memsrc.ExtractRecallMatchText(aBuf[:0], bBuf[:0], nil, &derived.sidecars[i], nil, nil)
		aM, bM, eM, pM := matcher.Match(mt)
		if record(aM, bM, eM, pM) {
			sidecarCands = append(sidecarCands, liveScanCand{sidecarIdx: i, anchorMask: aM, bodyMask: bM, entMask: eM, projMask: pM})
		}
	}

	stats := &memsrc.RecallCorpusStats{TotalDocs: totalDocs}
	var allWeights [64]int
	var activeMask uint64
	if len(qTerms) > 0 {
		stats.TermDF = make([]int, len(qTerms))
		for i := range qTerms {
			stats.TermDF[i] = df[i]
			allWeights[i] = memsrc.RecallTermIDFWeight(df[i], totalDocs)
		}
		if totalDocs >= 500 {
			memsrc.SuppressRecallBigramValleys(qTerms, stats.TermDF, allWeights[:len(qTerms)])
		}
		for i := range qTerms {
			if allWeights[i] > 0 {
				activeMask |= uint64(1) << uint(i)
			}
		}
	}
	var entWeights, projWeights [16]int
	var entSpecific, projSpecific [16]bool
	if len(ents) > 0 {
		stats.EntityDF = make(map[string]int, len(ents))
		for i, ent := range ents {
			stats.EntityDF[ent] = entDF[i]
			entWeights[i], entSpecific[i] = memsrc.RecallStructuredTermWeight(entDF[i], totalDocs, true)
		}
	}
	if len(projs) > 0 {
		stats.ProjectDF = make(map[string]int, len(projs))
		for i, pr := range projs {
			stats.ProjectDF[pr] = projDF[i]
			projWeights[i], projSpecific[i] = memsrc.RecallStructuredTermWeight(projDF[i], totalDocs, false)
		}
	}
	if activeMask == 0 && len(ents) == 0 && len(projs) == 0 {
		if len(wantIDs) > 0 {
			return projectExplicitLiveIDs(in, wantIDs, derived, allowLife, opts, day), stats
		}
		return nil, stats
	}

	weightsSlice := allWeights[:len(qTerms)]
	queryBudget := memsrc.RecallQueryIDFBudget(qTerms, weightsSlice, stats.TermDF)
	minFloor := memsrc.RecallMinRelevanceFloor(totalDocs, queryBudget)
	effSlots := memsrc.RecallQueryEffectiveTermCount(qTerms)

	scoreCand := func(c liveScanCand) (int, bool) {
		aMask := c.anchorMask & activeMask
		bMask := c.bodyMask & activeMask &^ aMask
		if aMask == 0 && bMask == 0 && c.entMask == 0 && c.projMask == 0 {
			return 0, false
		}
		contentScore, specHits := 0, 0
		for m := c.entMask; m != 0; m &= m - 1 {
			i := bits.TrailingZeros16(m)
			contentScore += entWeights[i]
			if entSpecific[i] {
				specHits++
			}
		}
		for m := c.projMask; m != 0; m &= m - 1 {
			i := bits.TrailingZeros16(m)
			contentScore += projWeights[i]
			if projSpecific[i] {
				specHits++
			}
		}
		termScore, distinctHits := memsrc.ScoreRecallTermMasks(qTerms, weightsSlice, bMask, aMask)
		contentScore += termScore
		if (specHits == 0 && effSlots >= 4 && distinctHits < 2) || contentScore < minFloor {
			return 0, false
		}
		return contentScore, true
	}

	const maxLiveCandidates = 32
	var top [maxLiveCandidates]liveRecallHit
	topN, minIdx, minScore := 0, 0, 0
	recomputeMin := func() {
		minIdx, minScore = 0, top[0].score
		for i := 1; i < topN; i++ {
			if top[i].score < minScore || (top[i].score == minScore && top[i].e.ID > top[minIdx].e.ID) {
				minIdx, minScore = i, top[i].score
			}
		}
	}
	for _, c := range cands {
		score, ok := scoreCand(c)
		if !ok {
			continue
		}
		if c.e.Status == entry.Stable {
			score += 10
		}
		if c.e.Pinned || c.e.User != nil {
			score += 10
		}
		if topN < maxLiveCandidates {
			top[topN] = liveRecallHit{e: c.e, score: score}
			topN++
			if topN == maxLiveCandidates {
				recomputeMin()
			}
		} else if score > minScore || (score == minScore && c.e.ID < top[minIdx].e.ID) {
			top[minIdx] = liveRecallHit{e: c.e, score: score}
			recomputeMin()
		}
	}

	winSlice := top[:topN]
	sort.Slice(winSlice, func(i, j int) bool {
		if winSlice[i].score != winSlice[j].score {
			return winSlice[i].score > winSlice[j].score
		}
		return winSlice[i].e.ID < winSlice[j].e.ID
	})

	out := make([]memsrc.RecallItem, 0, topN+len(sidecarCands))
	seen := make(map[string]bool, topN+len(wantIDs))
	if in.State != nil && topN > 0 {
		for _, h := range winSlice {
			src := recallSourceFromEntryWithLookup(in.State, h.e, derived.entityNames, derived.excluded)
			if entryTombstoned(in.State, h.e, derived.excluded, in.Tombstones) {
				src.Tombstoned = true
			}
			if it, _, ok := memsrc.ProjectRecallSource(src, opts, day); ok {
				out = append(out, it)
				seen[it.ID] = true
			}
		}
	}
	for _, c := range sidecarCands {
		if _, ok := scoreCand(c); !ok {
			continue
		}
		if it, _, ok := memsrc.ProjectRecallSource(derived.sidecars[c.sidecarIdx], opts, day); ok && !seen[it.ID] {
			out = append(out, it)
			seen[it.ID] = true
		}
	}
	if len(wantIDs) > 0 {
		for _, it := range projectExplicitLiveIDs(in, wantIDs, derived, allowLife, opts, day) {
			if !seen[it.ID] {
				out = append(out, it)
				seen[it.ID] = true
			}
		}
	}
	return out, stats
}

func assertLiveRecallParity(
	t *testing.T,
	label string,
	gotItems []memsrc.RecallItem, gotStats *memsrc.RecallCorpusStats,
	wantItems []memsrc.RecallItem, wantStats *memsrc.RecallCorpusStats,
) {
	t.Helper()
	if !reflect.DeepEqual(gotStats, wantStats) {
		t.Fatalf("%s: stats mismatch\n got=%+v\nwant=%+v", label, gotStats, wantStats)
	}
	if len(gotItems) != len(wantItems) {
		t.Fatalf("%s: item count got=%d want=%d", label, len(gotItems), len(wantItems))
	}
	for i := range wantItems {
		if !reflect.DeepEqual(gotItems[i], wantItems[i]) {
			t.Fatalf("%s: item[%d] mismatch\n got=%+v\nwant=%+v", label, i, gotItems[i], wantItems[i])
		}
	}
}

func TestRecallLiveIndex_Differential10kParity(t *testing.T) {
	rng := rand.New(rand.NewSource(20261226))

	// Build a diverse 1,200-entry synthetic corpus (> 500 to exercise DF cutoff,
	// bigram valley suppression, word bitsets >= 512, public/private split,
	// anchors vs body, mixed CJK/ASCII, case variations, compounds, non-CJK Unicode).
	cjkPool := make([]string, 80)
	for i := range cjkPool {
		cjkPool[i] = synthCJKWord(rune(0x4e00+i*13), 2+i%4)
	}
	rareCJK := make([]string, 30)
	for i := range rareCJK {
		rareCJK[i] = synthCJKWord(rune(0x7400+i*9), 3+i%3)
	}
	asciiCommon := []string{"routine", "config", "system", "deploy", "api", "db", "v2", "go", "ops", "cli-tool", "sub_task", "svc:prod"}
	asciiRare := []string{"quasar", "zephyr", "obsidian", "subroutine", "redeployment", "k8s-mesh", "grpc_proxy", "v3:canary", "xz", "q9", "café", "テスト", "αβ", "pvxq", "pvxr"}

	entries := make(map[string]*entry.Entry, 1850)
	contacts := map[string]*entry.Contact{
		"person:c1": {Person: "person:c1", Name: "Alice Chen", Aliases: []string{"Alice", cjkPool[0]}},
		"person:c2": {Person: "person:c2", Name: "Bob Lin", Aliases: []string{"Bob", rareCJK[0]}},
		"person:ex": {Person: "person:ex", Name: "Muted User", PortraitTier: "excluded"},
	}

	domains := []string{"work", "work", "general", "life", "health"}
	facets := []entry.Facet{entry.World, entry.Judgement, entry.Interaction, entry.People, entry.Persona, entry.Workflow}
	statuses := []entry.Status{entry.Stable, entry.Candidate, entry.Dormant}

	for i := 0; i < 1200; i++ {
		id := fmt.Sprintf("diff-%04d", i)
		var b strings.Builder
		// High-DF common words so some exceed 512 and trigger word bitsets + 4% cutoff.
		if i < 650 {
			b.WriteString("Routine ")
		}
		if i < 580 {
			b.WriteString("CONFIG ")
		}
		b.WriteString(cjkPool[rng.Intn(len(cjkPool))])
		b.WriteByte(' ')
		b.WriteString(cjkPool[rng.Intn(len(cjkPool))])
		b.WriteByte(' ')
		b.WriteString(asciiCommon[rng.Intn(len(asciiCommon))])
		if rng.Intn(8) == 0 {
			b.WriteByte(' ')
			b.WriteString(rareCJK[rng.Intn(len(rareCJK))])
		}
		if rng.Intn(10) == 0 {
			b.WriteByte(' ')
			b.WriteString(asciiRare[rng.Intn(len(asciiRare))])
		}
		if rng.Intn(25) == 0 {
			b.WriteString(" a b ")
		}
		var taskHint, obj, person string
		if rng.Intn(5) == 0 {
			taskHint = rareCJK[rng.Intn(len(rareCJK))] + " " + asciiCommon[rng.Intn(len(asciiCommon))]
		}
		if rng.Intn(6) == 0 {
			obj = asciiRare[rng.Intn(len(asciiRare))]
		}
		if rng.Intn(12) == 0 {
			person = "person:c1"
		} else if rng.Intn(15) == 0 {
			person = "person:c2"
		} else if rng.Intn(40) == 0 {
			person = "person:ex"
		}
		dom := domains[rng.Intn(len(domains))]
		var members []string
		if i >= 20 && i < 60 {
			members = []string{fmt.Sprintf("diff-%04d", i-20)}
		}
		e := &entry.Entry{
			ID: id, Facet: facets[rng.Intn(len(facets))], Status: statuses[rng.Intn(len(statuses))],
			Domain: dom, Text: b.String(), TaskHint: taskHint, Object: obj, Person: person, Members: members,
			Pinned:     rng.Intn(10) == 0,
			ActiveDays: []string{"2026-12-10", "2026-12-14"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
		if e.Facet == entry.People {
			e.Part = entry.PartFact
		}
		entries[id] = e
	}
	// Private-skewed trigram ("pvx"): 600 owner-private life entries push "pvx"
	// past bitsetThresh while public DF stays low, exercising mixed bitset +
	// inline/varint intersection on non-owner queries for "pvxq" and "pvxr".
	for i := 0; i < 600; i++ {
		id := fmt.Sprintf("priv-skew-%04d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Status: entry.Stable, Domain: "life",
			Text:       "000zzz pvxzzz private skew filler",
			ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	entries["pub-skew-inline"] = &entry.Entry{
		ID: "pub-skew-inline", Facet: entry.World, Status: entry.Stable, Domain: "work",
		Text:       "pvxq public target inline",
		ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
		Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
		Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
	}
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("pub-skew-var-%02d", i)
		txt := "qqqvxr filler"
		if i == 0 {
			txt = "pvxr public target varint"
		}
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
			Text:       txt,
			ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}

	st := &store.State{Entries: entries, Contacts: contacts}
	in := RecallProjectionInputs{State: st}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
	inv := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"

	queryParts := make([]string, 0, len(cjkPool)+len(rareCJK)+len(asciiCommon)+len(asciiRare))
	queryParts = append(queryParts, cjkPool[:20]...)
	queryParts = append(queryParts, rareCJK...)
	queryParts = append(queryParts, asciiCommon...)
	queryParts = append(queryParts, asciiRare...)
	entityPool := []string{"Alice", "Bob", "Alice Chen", "a b", "café", "テスト", "αβ", "routine", "quasar", rareCJK[0], cjkPool[0], "k8s-mesh", "go", "v2"}

	const totalTrials = 10000
	for trial := 0; trial < totalTrials; trial++ {
		nParts := 1 + rng.Intn(5)
		var qb strings.Builder
		for k := 0; k < nParts; k++ {
			if k > 0 {
				qb.WriteByte(' ')
			}
			tok := queryParts[rng.Intn(len(queryParts))]
			if rng.Intn(3) == 0 {
				tok = strings.ToUpper(tok)
			}
			qb.WriteString(tok)
		}
		req := memsrc.RecallRequest{
			Trigger:             memsrc.RecallTriggerTurnOpen,
			Domain:              memsrc.WireDomainWork,
			IsOwnerPrivateSpace: rng.Intn(2) == 0,
			Query:               qb.String(),
		}
		if rng.Intn(3) == 0 {
			req.Entities = []string{entityPool[rng.Intn(len(entityPool))]}
		}
		if rng.Intn(4) == 0 {
			req.Projects = []string{entityPool[rng.Intn(len(entityPool))]}
		}
		if rng.Intn(5) == 0 {
			qids := make([]string, 0, 4)
			for k := 0; k < 1+rng.Intn(4); k++ {
				qids = append(qids, fmt.Sprintf("diff-%04d", rng.Intn(1200)))
			}
			req.ExitQuarantine = testExitQuarantine(t, qids...)
		}

		gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, derived, req, opts)
		wantItems, wantStats := oracleQueryLiveRecallCandidates(in, derived, req, opts)
		assertLiveRecallParity(t, fmt.Sprintf("trial=%d q=%q ents=%v projs=%v priv=%v", trial, req.Query, req.Entities, req.Projects, req.IsOwnerPrivateSpace),
			gotItems, gotStats, wantItems, wantStats)
	}
}

func TestRecallLiveIndex_RandomMutationsAndSnapshotSwapParity(t *testing.T) {
	rng := rand.New(rand.NewSource(20261227))
	rareCJK := make([]string, 15)
	for i := range rareCJK {
		rareCJK[i] = synthCJKWord(rune(0x7800+i*7), 4)
	}
	words := []string{"alpha", "bravo", "charlie", "routine", "deploy", "k8s-mesh", "go", "v2"}

	makeState := func(n int) *store.State {
		entries := make(map[string]*entry.Entry, n+620)
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("mut-%04d", i)
			var person string
			if i < 20 {
				person = "person:p1"
			}
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
				Person:     person,
				Text:       rareCJK[i%len(rareCJK)] + " " + words[i%len(words)] + fmt.Sprintf(" item %d", i),
				ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			}
		}
		// Cluster entries whose pointers remain unchanged while members mut-0000..mut-0039 mutate.
		for i := 0; i < 20; i++ {
			id := fmt.Sprintf("cluster-%02d", i)
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text:       rareCJK[i%len(rareCJK)] + " " + words[i%len(words)] + fmt.Sprintf(" cluster %d", i),
				Members:    []string{fmt.Sprintf("mut-%04d", i), fmt.Sprintf("mut-%04d", i+20)},
				ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			}
		}
		// Private-skewed trigram entries so "skw" is a bitset while public DF stays low.
		for i := 0; i < 600; i++ {
			id := fmt.Sprintf("priv-mut-%04d", i)
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "life",
				Text:       "skwzzz private skew entry",
				ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			}
		}
		entries["pub-mut-skew"] = &entry.Entry{
			ID: "pub-mut-skew", Facet: entry.World, Status: entry.Stable, Domain: "work",
			Text:       "skwq " + rareCJK[0],
			ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
		return &store.State{
			Entries: entries,
			Contacts: map[string]*entry.Contact{
				"person:p1": {Person: "person:p1", Name: "Carol Wu", Aliases: []string{"Carol"}},
			},
		}
	}

	curState := makeState(700)
	curIn := RecallProjectionInputs{State: curState}
	curDerived := buildRecallSnapshotDerived(curIn, recallSnapshotKey{state: curState})
	inv := buildRecallLiveIndexCtx(context.Background(), curState, curDerived.entityNames, curDerived.excluded, 1, 0, 1)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"

	nextID := 700
	for step := 0; step < 250; step++ {
		// Copy-on-write state clone (sharing unchanged *entry.Entry pointers, just like Publish/Overlay).
		nextEntries := maps.Clone(curState.Entries)
		nextContacts := maps.Clone(curState.Contacts)
		nextState := &store.State{Entries: nextEntries, Contacts: nextContacts}

		op := rng.Intn(7)
		switch op {
		case 0: // Add new entry
			id := fmt.Sprintf("mut-%04d", nextID)
			nextID++
			nextEntries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text:       rareCJK[rng.Intn(len(rareCJK))] + " " + words[rng.Intn(len(words))] + " added",
				ActiveDays: []string{"2026-12-25"}, Sessions: 1, Count: 1,
				Last: "2026-12-25", Updated: "2026-12-25T10:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-25"}},
			}
		case 1: // Withdraw (mark wrong) via cloned entry (bias toward cluster members)
			target := rng.Intn(nextID)
			if rng.Intn(2) == 0 {
				target = rng.Intn(40)
			}
			id := fmt.Sprintf("mut-%04d", target)
			if e := nextEntries[id]; e != nil {
				cp := e.Clone()
				cp.Verdicts = append(cp.Verdicts, entry.Verdict{Mark: "wrong", At: "2026-12-25T10:00:00Z"})
				nextEntries[id] = cp
			}
		case 2: // Restore entry via cloned entry (bias toward cluster members)
			target := rng.Intn(nextID)
			if rng.Intn(2) == 0 {
				target = rng.Intn(40)
			}
			id := fmt.Sprintf("mut-%04d", target)
			if e := nextEntries[id]; e != nil {
				cp := e.Clone()
				cp.Status = entry.Stable
				cp.Verdicts = append(cp.Verdicts, entry.Verdict{Mark: "right", At: "2026-12-25T10:01:00Z"})
				cp.Deleted = false
				nextEntries[id] = cp
			}
		case 3: // Hard delete from map
			target := rng.Intn(nextID)
			if rng.Intn(3) == 0 {
				target = rng.Intn(40)
			}
			id := fmt.Sprintf("mut-%04d", target)
			delete(nextEntries, id)
		case 4: // Flip domain between work / life / health (bias toward cluster members)
			target := rng.Intn(nextID)
			if rng.Intn(2) == 0 {
				target = rng.Intn(40)
			}
			id := fmt.Sprintf("mut-%04d", target)
			if e := nextEntries[id]; e != nil {
				cp := e.Clone()
				doms := []string{"work", "life", "health"}
				cp.Domain = doms[rng.Intn(len(doms))]
				nextEntries[id] = cp
			}
		case 5: // Toggle contact exclusion / alias
			c := *nextContacts["person:p1"]
			if c.PortraitTier == "excluded" {
				c.PortraitTier = ""
			} else {
				c.PortraitTier = "excluded"
			}
			nextContacts["person:p1"] = &c
		case 6: // Mutate a cluster member's deleted flag while parent pointer stays unchanged
			id := fmt.Sprintf("mut-%04d", rng.Intn(40))
			if e := nextEntries[id]; e != nil {
				cp := e.Clone()
				cp.Deleted = !cp.Deleted
				nextEntries[id] = cp
			}
		}

		curState = nextState
		curIn = RecallProjectionInputs{State: curState}
		curDerived = buildRecallSnapshotDerived(curIn, recallSnapshotKey{state: curState})

		// Occasionally simulate async snapshot swap completing.
		if step%35 == 0 {
			inv = buildRecallLiveIndexCtx(context.Background(), curState, curDerived.entityNames, curDerived.excluded, uint64(step+2), 0, uint64(step+2))
		}

		// Run 4 queries immediately after mutation (without rebuilding inv!) and verify exact parity.
		for q := 0; q < 4; q++ {
			queryStr := rareCJK[rng.Intn(len(rareCJK))] + " " + words[rng.Intn(len(words))]
			if q == 3 {
				queryStr = "skwq " + rareCJK[0]
			}
			req := memsrc.RecallRequest{
				Trigger:             memsrc.RecallTriggerTurnOpen,
				Domain:              memsrc.WireDomainWork,
				IsOwnerPrivateSpace: rng.Intn(2) == 0,
				Query:               queryStr,
			}
			if rng.Intn(3) == 0 {
				req.ExitQuarantine = testExitQuarantine(t, fmt.Sprintf("mut-%04d", rng.Intn(nextID)))
			}
			gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, curIn, curDerived, req, opts)
			wantItems, wantStats := oracleQueryLiveRecallCandidates(curIn, curDerived, req, opts)
			assertLiveRecallParity(t, fmt.Sprintf("step=%d op=%d q=%d", step, op, q), gotItems, gotStats, wantItems, wantStats)
		}
	}
}

func TestRecallLiveIndex_MemoryAndSwapPeak60k(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 60k memory test in short mode")
	}
	entries, qShort, qLong, qMixed := buildCJK60kEntries()
	st := &store.State{Entries: entries}
	in := RecallProjectionInputs{State: st}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})

	runtime.GC()
	runtime.GC()
	var mBase runtime.MemStats
	runtime.ReadMemStats(&mBase)

	t0 := time.Now()
	inv1 := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)
	buildDur := time.Since(t0)

	runtime.GC()
	runtime.GC()
	var mAfter1 runtime.MemStats
	runtime.ReadMemStats(&mAfter1)
	residentDelta := int64(mAfter1.HeapAlloc) - int64(mBase.HeapAlloc)

	// Measure peak during old + new swap coexistence by keeping inv1 alive while building inv2.
	var peakHeap atomic.Uint64
	peakHeap.Store(mAfter1.HeapAlloc)
	stopSample := make(chan struct{})
	var sampleWG sync.WaitGroup
	sampleWG.Add(1)
	go func() {
		defer sampleWG.Done()
		var ms runtime.MemStats
		for {
			select {
			case <-stopSample:
				return
			default:
				runtime.ReadMemStats(&ms)
				for {
					cur := peakHeap.Load()
					if ms.HeapAlloc <= cur || peakHeap.CompareAndSwap(cur, ms.HeapAlloc) {
						break
					}
				}
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()
	inv2 := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 2, 0, 2)
	close(stopSample)
	sampleWG.Wait()

	var mDuringSwap runtime.MemStats
	runtime.ReadMemStats(&mDuringSwap)
	swapDelta := int64(max(peakHeap.Load(), mDuringSwap.HeapAlloc)) - int64(mBase.HeapAlloc)

	// Keep inv1 and inv2 live past measurement and verify parity on all 3 query shapes.
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	for name, q := range map[string]string{"short": qShort, "long": qLong, "mixed": qMixed} {
		req := memsrc.RecallRequest{
			Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
			IsOwnerPrivateSpace: true, TaskType: "solution_design", Query: q,
		}
		g1, s1 := queryLiveRecallCandidatesWithIndex(context.Background(), inv1, in, derived, req, opts)
		g2, s2 := queryLiveRecallCandidatesWithIndex(context.Background(), inv2, in, derived, req, opts)
		assertLiveRecallParity(t, "swap-"+name, g1, s1, g2, s2)
		if len(g1) == 0 {
			t.Fatalf("expected non-empty matches for %s", name)
		}
	}

	const maxResidentBytes = 30 * 1024 * 1024
	const maxSwapPeakBytes = 60 * 1024 * 1024
	t.Logf("60k inverted index: build=%v resident_delta=%.2f MiB swap_peak_delta=%.2f MiB (cjk_keys=%d cjk_multi=%d cjk_post=%.2fMiB tri_keys=%d tri_post=%.2fMiB words=%d)",
		buildDur,
		float64(residentDelta)/(1024*1024),
		float64(swapDelta)/(1024*1024),
		len(inv1.cjkBigrams.entries), len(inv1.cjkBigrams.multi), float64(len(inv1.cjkBigrams.postings))/(1024*1024),
		len(inv1.asciiTrigrams.entries), float64(len(inv1.asciiTrigrams.postings))/(1024*1024),
		len(inv1.asciiWords.slots),
	)
	if residentDelta > maxResidentBytes {
		t.Fatalf("resident heap delta %.2f MiB exceeds 30 MiB budget", float64(residentDelta)/(1024*1024))
	}
	if swapDelta > maxSwapPeakBytes {
		t.Fatalf("swap build peak delta %.2f MiB exceeds 60 MiB budget", float64(swapDelta)/(1024*1024))
	}
}

// TestRecallLiveIndex_NonWallClockSublinearRegression verifies that querying a
// rare CJK phrase on a 12,000-entry corpus performs sub-linear work (measured
// deterministically via allocations rather than wall-clock timings).
func TestRecallLiveIndex_NonWallClockSublinearRegression(t *testing.T) {
	const n = 12000
	entries := make(map[string]*entry.Entry, n)
	target := synthCJKWord(0x7a00, 6)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("reg-%05d", i)
		text := synthCJKWord(rune(0x4e00+(i%60)*9), 8) + " routine status log " + fmt.Sprintf("%d", i)
		if i < 5 {
			text = target + " dedicated deployment note " + fmt.Sprintf("%d", i)
		}
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work", Text: text,
			ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	st := &store.State{Entries: entries}
	in := RecallProjectionInputs{State: st}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
	inv := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	req := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		IsOwnerPrivateSpace: true, Query: target,
	}

	got, stats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, derived, req, opts)
	if len(got) != 5 || stats == nil || stats.TotalDocs != n {
		t.Fatalf("got=%d stats=%+v", len(got), stats)
	}
	allocs := testing.AllocsPerRun(50, func() {
		items, _ := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, derived, req, opts)
		if len(items) != 5 {
			t.Fatalf("unexpected items=%d", len(items))
		}
	})
	if allocs > 500 {
		t.Fatalf("expected bounded sub-linear allocations on 12k corpus, got %.1f allocs/op", allocs)
	}
}

func BenchmarkRecallLiveIndex_60k_Build(b *testing.B) {
	entries, _, _, _ := buildCJK60kEntries()
	st := &store.State{Entries: entries}
	in := RecallProjectionInputs{State: st}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		inv := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, uint64(i+1), 0, uint64(i+1))
		if inv == nil || inv.totalDocs == 0 {
			b.Fatal("empty index")
		}
	}
}

func runInv60kBench(b *testing.B, query string) {
	b.Helper()
	entries, _, _, _ := buildCJK60kEntries()
	st := &store.State{Entries: entries}
	in := RecallProjectionInputs{State: st}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
	inv := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	req := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		IsOwnerPrivateSpace: true, TaskType: "solution_design", Query: query,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		items, stats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, derived, req, opts)
		if len(items) == 0 || stats == nil || stats.TotalDocs == 0 {
			b.Fatalf("empty result items=%d stats=%+v", len(items), stats)
		}
	}
}

func BenchmarkRecallLiveIndex_60k_CJKShort(b *testing.B) {
	_, qShort, _, _ := buildCJK60kEntries()
	runInv60kBench(b, qShort)
}

func BenchmarkRecallLiveIndex_60k_CJKLong(b *testing.B) {
	_, _, qLong, _ := buildCJK60kEntries()
	runInv60kBench(b, qLong)
}

func BenchmarkRecallLiveIndex_60k_MixedCJKASCII(b *testing.B) {
	_, _, _, qMixed := buildCJK60kEntries()
	runInv60kBench(b, qMixed)
}

// BenchmarkRecallLiveIndex_60k_FirstQueryAfterPublish measures the very first
// query immediately after a CoW Publish adds/updates entries while the
// background inverted-index rebuild has not yet swapped in.
func BenchmarkRecallLiveIndex_60k_FirstQueryAfterPublish(b *testing.B) {
	entries, _, qLong, _ := buildCJK60kEntries()
	baseSt := &store.State{Entries: entries}
	baseIn := RecallProjectionInputs{State: baseSt}
	baseDerived := buildRecallSnapshotDerived(baseIn, recallSnapshotKey{state: baseSt})
	inv := buildRecallLiveIndexCtx(context.Background(), baseSt, baseDerived.entityNames, baseDerived.excluded, 1, 0, 1)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	req := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		IsOwnerPrivateSpace: true, TaskType: "solution_design", Query: qLong,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		// Create a fresh CoW snapshot sharing unchanged pointers with 20 added/modified entries.
		nextEntries := maps.Clone(entries)
		for k := 0; k < 20; k++ {
			id := fmt.Sprintf("pub-new-%d-%d", i, k)
			nextEntries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text:       "newly published entry " + id,
				ActiveDays: []string{"2026-12-26"}, Sessions: 1, Count: 1,
				Last: "2026-12-26", Updated: "2026-12-26T10:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-26"}},
			}
		}
		nextSt := &store.State{Entries: nextEntries}
		nextIn := RecallProjectionInputs{State: nextSt}
		nextDerived := buildRecallSnapshotDerived(nextIn, recallSnapshotKey{state: nextSt})
		inv.diffMu.Lock()
		inv.diffCache = nil
		inv.diffMu.Unlock()
		b.StartTimer()

		items, stats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, nextIn, nextDerived, req, opts)
		if len(items) == 0 || stats == nil || stats.TotalDocs == 0 {
			b.Fatalf("unexpected empty result")
		}
	}
}

// BenchmarkRecallLiveIndex_60k_FirstQueryAfterWithdraw measures the very first
// query immediately after a LiveDelta withdrawal on a 60k corpus, including
// ApplyLiveDeltaOverlay + diff + inverted-index query.
func BenchmarkRecallLiveIndex_60k_FirstQueryAfterWithdraw(b *testing.B) {
	entries, _, qLong, _ := buildCJK60kEntries()
	baseSt := &store.State{Entries: entries}
	baseIn := RecallProjectionInputs{State: baseSt}
	baseDerived := buildRecallSnapshotDerived(baseIn, recallSnapshotKey{state: baseSt})
	inv := buildRecallLiveIndexCtx(context.Background(), baseSt, baseDerived.entityNames, baseDerived.excluded, 1, 0, 1)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	req := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		IsOwnerPrivateSpace: true, TaskType: "solution_design", Query: qLong,
	}
	deltaSnap := &store.LiveDeltaSnapshot{
		Gen: 1,
		Events: []store.LiveDeltaEvent{{
			EventID:   "ev-withdraw-1",
			Kind:      store.LiveDeltaMarkWrong,
			TargetIDs: []string{"cjk-00000"},
		}},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		inv.diffMu.Lock()
		inv.diffCache = nil
		inv.diffMu.Unlock()
		b.StartTimer()

		overlaySt, _, _ := store.ApplyLiveDeltaOverlay(baseSt, deltaSnap)
		nextIn := RecallProjectionInputs{State: overlaySt}
		nextDerived := buildRecallSnapshotDerived(nextIn, recallSnapshotKey{state: overlaySt})
		items, _ := queryLiveRecallCandidatesWithIndex(context.Background(), inv, nextIn, nextDerived, req, opts)
		for _, it := range items {
			if it.ID == "cjk-00000" {
				b.Fatalf("withdrawn entry leaked in first query")
			}
		}
		if len(items) == 0 {
			b.Fatalf("expected remaining matching items")
		}
	}
}

// Suppress unused math import guard if needed.
var _ = math.Ceil

func buildHighVocabZipf60kEntries() map[string]*entry.Entry {
	const totalEntries = 60000
	rng := rand.New(rand.NewSource(20261228))
	// 2,500 distinct CJK runes with Zipfian-like power-law sampling to produce
	// tens of thousands of distinct CJK bigrams + realistic English vocabulary.
	const cjkAlpha = 2500
	enWords := make([]string, 8000)
	for i := range enWords {
		enWords[i] = fmt.Sprintf("term%x%s", i, []string{"sync", "node", "gate", "plan", "mesh", "task", "rule", "flow"}[i%8])
	}
	commonEn := []string{"routine", "config", "service", "deploy", "verify", "status", "update", "review", "api", "db", "v2", "go"}
	entries := make(map[string]*entry.Entry, totalEntries)
	domains := []string{"work", "work", "work", "life"}
	facets := []entry.Facet{entry.World, entry.Judgement, entry.Interaction, entry.People, entry.Persona}
	statuses := []entry.Status{entry.Stable, entry.Candidate, entry.Dormant}

	pickCJK := func() rune {
		// Power-law skew: hot head + long tail across 2,500 runes.
		u := rng.Float64()
		idx := int(math.Pow(u, 2.2) * cjkAlpha)
		if idx >= cjkAlpha {
			idx = cjkAlpha - 1
		}
		return rune(0x4e00 + idx)
	}
	var sb strings.Builder
	for i := 0; i < totalEntries; i++ {
		sb.Reset()
		// ~30 CJK runes (~26-29 bigrams) + ~6 English words per entry.
		for w := 0; w < 6; w++ {
			if w > 0 {
				sb.WriteByte(' ')
			}
			for k := 0; k < 5; k++ {
				sb.WriteRune(pickCJK())
			}
		}
		sb.WriteByte(' ')
		sb.WriteString(commonEn[i%len(commonEn)])
		sb.WriteByte(' ')
		sb.WriteString(commonEn[(i*3+1)%len(commonEn)])
		for w := 0; w < 4; w++ {
			u := rng.Float64()
			wi := int(math.Pow(u, 2.0) * float64(len(enWords)))
			if wi >= len(enWords) {
				wi = len(enWords) - 1
			}
			sb.WriteByte(' ')
			sb.WriteString(enWords[wi])
		}
		id := fmt.Sprintf("hv-%05d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: facets[i%len(facets)], Status: statuses[i%len(statuses)],
			Domain: domains[i%len(domains)], Text: sb.String(),
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	return entries
}

func TestRecallLiveIndex_MemoryAndSwapPeak60k_HighVocab(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 60k high-vocab memory test in short mode")
	}
	entries := buildHighVocabZipf60kEntries()
	st := &store.State{Entries: entries}
	in := RecallProjectionInputs{State: st}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})

	runtime.GC()
	runtime.GC()
	var mBase runtime.MemStats
	runtime.ReadMemStats(&mBase)

	t0 := time.Now()
	inv1 := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)
	buildDur := time.Since(t0)

	runtime.GC()
	runtime.GC()
	var mAfter1 runtime.MemStats
	runtime.ReadMemStats(&mAfter1)
	residentDelta := int64(mAfter1.HeapAlloc) - int64(mBase.HeapAlloc)

	var peakHeap atomic.Uint64
	peakHeap.Store(mAfter1.HeapAlloc)
	stopSample := make(chan struct{})
	var sampleWG sync.WaitGroup
	sampleWG.Add(1)
	go func() {
		defer sampleWG.Done()
		var ms runtime.MemStats
		for {
			select {
			case <-stopSample:
				return
			default:
				runtime.ReadMemStats(&ms)
				for {
					cur := peakHeap.Load()
					if ms.HeapAlloc <= cur || peakHeap.CompareAndSwap(cur, ms.HeapAlloc) {
						break
					}
				}
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()
	inv2 := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 2, 0, 2)
	close(stopSample)
	sampleWG.Wait()

	var mDuringSwap runtime.MemStats
	runtime.ReadMemStats(&mDuringSwap)
	swapDelta := int64(max(peakHeap.Load(), mDuringSwap.HeapAlloc)) - int64(mBase.HeapAlloc)

	if inv1 == nil || inv2 == nil || inv1.totalDocs != inv2.totalDocs {
		t.Fatalf("unexpected build mismatch")
	}

	const maxResidentBytes = 30 * 1024 * 1024
	const maxSwapPeakBytes = 60 * 1024 * 1024
	t.Logf("60k high-vocab Zipf inverted index: build=%v resident_delta=%.2f MiB swap_peak_delta=%.2f MiB (cjk_keys=%d cjk_multi=%d cjk_post=%.2fMiB cjk_bs=%.2fMiB tri_keys=%d tri_post=%.2fMiB tri_bs=%.2fMiB short_keys=%d words=%d word_bs=%.2fMiB)",
		buildDur,
		float64(residentDelta)/(1024*1024),
		float64(swapDelta)/(1024*1024),
		len(inv1.cjkBigrams.entries), len(inv1.cjkBigrams.multi), float64(len(inv1.cjkBigrams.postings))/(1024*1024), float64(len(inv1.cjkBigrams.bitsets)*8)/(1024*1024),
		len(inv1.asciiTrigrams.entries), float64(len(inv1.asciiTrigrams.postings))/(1024*1024), float64(len(inv1.asciiTrigrams.bitsets)*8)/(1024*1024),
		len(inv1.asciiShort.entries), len(inv1.asciiWords.slots), float64(len(inv1.asciiWords.bitsets)*8)/(1024*1024),
	)
	if residentDelta > maxResidentBytes {
		t.Fatalf("resident heap delta %.2f MiB exceeds 30 MiB budget", float64(residentDelta)/(1024*1024))
	}
	if swapDelta > maxSwapPeakBytes {
		t.Fatalf("swap build peak delta %.2f MiB exceeds 60 MiB budget", float64(swapDelta)/(1024*1024))
	}
}

func TestRecallLiveIndex_ConcurrentQueriesDuringRebuild(t *testing.T) {
	entries, _, qLong, qMixed := buildCJK60kEntries()
	subset := make(map[string]*entry.Entry, 4000)
	for i := 0; i < 4000; i++ {
		id := fmt.Sprintf("cjk-%05d", i)
		subset[id] = entries[id]
	}
	baseSt := &store.State{Entries: subset}
	baseIn := RecallProjectionInputs{State: baseSt}
	baseDerived := buildRecallSnapshotDerived(baseIn, recallSnapshotKey{state: baseSt})
	inv1 := buildRecallLiveIndexCtx(context.Background(), baseSt, baseDerived.entityNames, baseDerived.excluded, 1, 0, 1)

	nextEntries := maps.Clone(subset)
	cp := nextEntries["cjk-00000"].Clone()
	cp.Deleted = true
	nextEntries["cjk-00000"] = cp
	nextSt := &store.State{Entries: nextEntries}
	nextIn := RecallProjectionInputs{State: nextSt}
	nextDerived := buildRecallSnapshotDerived(nextIn, recallSnapshotKey{state: nextSt})

	var curIdx atomic.Pointer[recallLiveInvertedIndex]
	curIdx.Store(inv1)

	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"

	var wg sync.WaitGroup
	stop := make(chan struct{})
	errCh := make(chan error, 8)
	for g := 0; g < 4; g++ {
		wg.Add(1)
		q := qLong
		if g%2 == 1 {
			q = qMixed
		}
		go func(query string) {
			defer wg.Done()
			req := memsrc.RecallRequest{
				Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
				IsOwnerPrivateSpace: true, TaskType: "solution_design", Query: query,
			}
			for {
				select {
				case <-stop:
					return
				default:
					items, _ := queryLiveRecallCandidatesWithIndex(context.Background(), curIdx.Load(), nextIn, nextDerived, req, opts)
					for _, it := range items {
						if it.ID == "cjk-00000" {
							errCh <- fmt.Errorf("deleted entry cjk-00000 leaked during concurrent rebuild")
							return
						}
					}
					if len(items) == 0 {
						errCh <- fmt.Errorf("expected remaining target matches during concurrent rebuild")
						return
					}
				}
			}
		}(q)
	}

	for r := 0; r < 3; r++ {
		invNext := buildRecallLiveIndexCtx(context.Background(), nextSt, nextDerived.entityNames, nextDerived.excluded, uint64(r+2), 0, uint64(r+2))
		if invNext == nil {
			t.Fatalf("rebuild %d returned nil", r)
		}
		curIdx.Store(invNext)
	}
	close(stop)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

// TestRecallLiveIndex_Bug1_NonOwnerMixedBitsetAndVarintInline reproduces both
// non-owner mixed-storage failure modes where private entries push one key past
// bitsetThresh while another key stays inline or varint-encoded:
//   - Scenario A: varint posting offset > 0 previously panicked when indexed as a bitset.
//   - Scenario B: inline df==1 (offset==0) previously masked against bitsets[0] and dropped matches.
func TestRecallLiveIndex_Bug1_NonOwnerMixedBitsetAndVarintInline(t *testing.T) {
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"

	t.Run("scenario_A_bitset_plus_varint_no_panic", func(t *testing.T) {
		entries := make(map[string]*entry.Entry, 670)
		for i := 0; i < 600; i++ {
			id := fmt.Sprintf("priv-%04d", i)
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "life",
				Text:       "abczzz private filler",
				ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			}
		}
		for i := 0; i < 20; i++ {
			id := fmt.Sprintf("pub-bcd-%02d", i)
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text:       "qqqbcd public filler",
				ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			}
		}
		for i := 0; i < 40; i++ {
			id := fmt.Sprintf("pub-pad-%02d", i)
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text:       fmt.Sprintf("aa%02d padding token %d", i%10, i),
				ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			}
		}
		entries["pub-target"] = &entry.Entry{
			ID: "pub-target", Facet: entry.World, Status: entry.Stable, Domain: "work",
			Text:       "abcd target note",
			ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}

		st := &store.State{Entries: entries}
		in := RecallProjectionInputs{State: st}
		derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
		inv := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)

		// Verify precondition: "abc" is a bitset with dfPublic=1, "bcd" is non-bitset varint with offset > 0.
		sABC, ok1 := inv.asciiTrigrams.lookup(uint32('a')<<16 | uint32('b')<<8 | uint32('c'))
		sBCD, ok2 := inv.asciiTrigrams.lookup(uint32('b')<<16 | uint32('c')<<8 | uint32('d'))
		if !ok1 || !sABC.isBitset() || sABC.dfPublic != 1 || !ok2 || sBCD.isBitset() || sBCD.isInline || sBCD.offset == 0 {
			t.Fatalf("precondition failed: sABC=%+v ok=%v sBCD=%+v ok=%v", sABC, ok1, sBCD, ok2)
		}

		req := memsrc.RecallRequest{
			Trigger:             memsrc.RecallTriggerTurnOpen,
			Domain:              memsrc.WireDomainWork,
			IsOwnerPrivateSpace: false,
			Query:               "abcd",
		}
		gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, derived, req, opts)
		wantItems, wantStats := oracleQueryLiveRecallCandidates(in, derived, req, opts)
		assertLiveRecallParity(t, "bug1-scenario-A", gotItems, gotStats, wantItems, wantStats)
		if len(gotItems) != 1 || gotItems[0].ID != "pub-target" {
			t.Fatalf("expected pub-target, got %+v", gotItems)
		}
	})

	t.Run("scenario_B_bitset_plus_inline_no_silent_drop", func(t *testing.T) {
		entries := make(map[string]*entry.Entry, 605)
		for i := 0; i < 600; i++ {
			id := fmt.Sprintf("priv-%04d", i)
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "life",
				Text:       "000zzz abczzz private filler",
				ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			}
		}
		entries["pub-target"] = &entry.Entry{
			ID: "pub-target", Facet: entry.World, Status: entry.Stable, Domain: "work",
			Text:       "abcd target note",
			ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}

		st := &store.State{Entries: entries}
		in := RecallProjectionInputs{State: st}
		derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
		inv := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)

		sABC, ok1 := inv.asciiTrigrams.lookup(uint32('a')<<16 | uint32('b')<<8 | uint32('c'))
		sBCD, ok2 := inv.asciiTrigrams.lookup(uint32('b')<<16 | uint32('c')<<8 | uint32('d'))
		if !ok1 || !sABC.isBitset() || sABC.dfPublic != 1 || !ok2 || !sBCD.isInline {
			t.Fatalf("precondition failed: sABC=%+v ok=%v sBCD=%+v ok=%v", sABC, ok1, sBCD, ok2)
		}

		req := memsrc.RecallRequest{
			Trigger:             memsrc.RecallTriggerTurnOpen,
			Domain:              memsrc.WireDomainWork,
			IsOwnerPrivateSpace: false,
			Query:               "abcd",
		}
		gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, derived, req, opts)
		wantItems, wantStats := oracleQueryLiveRecallCandidates(in, derived, req, opts)
		assertLiveRecallParity(t, "bug1-scenario-B", gotItems, gotStats, wantItems, wantStats)
		if len(gotItems) != 1 || gotItems[0].ID != "pub-target" || gotStats.TermDF[0] != 1 {
			t.Fatalf("expected pub-target with TermDF=[1], got items=%+v stats=%+v", gotItems, gotStats)
		}
	})
}

// TestRecallLiveIndex_Bug2_ClusterMemberChangesInvalidateParent verifies that
// changes to a direct member's privacy, liveness, deletion, restoration, or
// contact exclusion immediately invalidate the unchanged parent cluster entry
// during the pre-rebuild incremental diff window.
func TestRecallLiveIndex_Bug2_ClusterMemberChangesInvalidateParent(t *testing.T) {
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	clusterPhrase := synthCJKWord(0x7300, 6)
	memberPhrase := synthCJKWord(0x7320, 4)

	makeEntry := func(id, dom, text, person string, members []string) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.World, Status: entry.Stable, Domain: dom,
			Text: text, Person: person, Members: members,
			ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}

	// Base state: cluster-1 is public with work member-1; blocked-cluster is
	// initially blocked by health member-2 (so absent from inv.docs).
	st0 := &store.State{
		Entries: map[string]*entry.Entry{
			"cluster-1":       makeEntry("cluster-1", "work", clusterPhrase+" deploy flow", "", []string{"member-1"}),
			"member-1":        makeEntry("member-1", "work", memberPhrase+" normal work member", "person:m1", nil),
			"blocked-cluster": makeEntry("blocked-cluster", "work", clusterPhrase+" blocked parent", "", []string{"member-2"}),
			"member-2":        makeEntry("member-2", "health", "clinical lab follow up", "person:m2", nil),
		},
		Contacts: map[string]*entry.Contact{
			"person:m1": {Person: "person:m1", Name: "Member One"},
			"person:m2": {Person: "person:m2", Name: "Member Two"},
		},
	}
	in0 := RecallProjectionInputs{State: st0}
	der0 := buildRecallSnapshotDerived(in0, recallSnapshotKey{state: st0})
	inv := buildRecallLiveIndexCtx(context.Background(), st0, der0.entityNames, der0.excluded, 1, 0, 1)

	checkBothSpaces := func(label string, st *store.State) {
		t.Helper()
		in := RecallProjectionInputs{State: st}
		der := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
		for _, priv := range []bool{false, true} {
			req := memsrc.RecallRequest{
				Trigger:             memsrc.RecallTriggerTurnOpen,
				Domain:              memsrc.WireDomainWork,
				IsOwnerPrivateSpace: priv,
				Query:               clusterPhrase,
			}
			gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, der, req, opts)
			wantItems, wantStats := oracleQueryLiveRecallCandidates(in, der, req, opts)
			assertLiveRecallParity(t, fmt.Sprintf("%s/priv=%v", label, priv), gotItems, gotStats, wantItems, wantStats)
		}
	}

	// 1. Member escalates to life (parent pointer unchanged): non-owner must drop cluster-1.
	stLife := &store.State{Entries: maps.Clone(st0.Entries), Contacts: maps.Clone(st0.Contacts)}
	m1Life := st0.Entries["member-1"].Clone()
	m1Life.Domain = "life"
	stLife.Entries["member-1"] = m1Life
	checkBothSpaces("member_escalate_life", stLife)

	// 2. Member escalates to health (parent pointer unchanged): both spaces must block cluster-1.
	stHealth := &store.State{Entries: maps.Clone(st0.Entries), Contacts: maps.Clone(st0.Contacts)}
	m1Health := st0.Entries["member-1"].Clone()
	m1Health.Domain = "health"
	stHealth.Entries["member-1"] = m1Health
	checkBothSpaces("member_escalate_health", stHealth)

	// 3. Health member withdrawn/deleted: blocked-cluster (absent from inv.docs) must immediately surface.
	stWithdraw := &store.State{Entries: maps.Clone(st0.Entries), Contacts: maps.Clone(st0.Contacts)}
	m2Dead := st0.Entries["member-2"].Clone()
	m2Dead.Deleted = true
	stWithdraw.Entries["member-2"] = m2Dead
	checkBothSpaces("member_withdrawn_unblocks_parent", stWithdraw)

	// 4. Health member restored (built from stWithdraw, then restored to live health): must re-block parent.
	inW := RecallProjectionInputs{State: stWithdraw}
	derW := buildRecallSnapshotDerived(inW, recallSnapshotKey{state: stWithdraw})
	invFromWithdrawn := buildRecallLiveIndexCtx(context.Background(), stWithdraw, derW.entityNames, derW.excluded, 2, 0, 2)
	stRestored := &store.State{Entries: maps.Clone(stWithdraw.Entries), Contacts: maps.Clone(stWithdraw.Contacts)}
	m2Live := m2Dead.Clone()
	m2Live.Deleted = false
	stRestored.Entries["member-2"] = m2Live
	inR := RecallProjectionInputs{State: stRestored}
	derR := buildRecallSnapshotDerived(inR, recallSnapshotKey{state: stRestored})
	for _, priv := range []bool{false, true} {
		req := memsrc.RecallRequest{
			Trigger:             memsrc.RecallTriggerTurnOpen,
			Domain:              memsrc.WireDomainWork,
			IsOwnerPrivateSpace: priv,
			Query:               clusterPhrase,
		}
		gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), invFromWithdrawn, inR, derR, req, opts)
		wantItems, wantStats := oracleQueryLiveRecallCandidates(inR, derR, req, opts)
		assertLiveRecallParity(t, fmt.Sprintf("member_restored_reblocks/priv=%v", priv), gotItems, gotStats, wantItems, wantStats)
	}

	// 5. Contact exclusion of health member unblocks blocked-cluster without cloning any entry.
	stExcludeM2 := &store.State{Entries: st0.Entries, Contacts: maps.Clone(st0.Contacts)}
	c2Ex := *st0.Contacts["person:m2"]
	c2Ex.PortraitTier = "excluded"
	stExcludeM2.Contacts["person:m2"] = &c2Ex
	checkBothSpaces("member_contact_excluded_unblocks_parent", stExcludeM2)

	// 6. Contact un-exclusion of life member re-restricts parent for non-owner queries.
	stLifeEx := &store.State{Entries: maps.Clone(stLife.Entries), Contacts: maps.Clone(stLife.Contacts)}
	c1Ex := *stLife.Contacts["person:m1"]
	c1Ex.PortraitTier = "excluded"
	stLifeEx.Contacts["person:m1"] = &c1Ex
	inLE := RecallProjectionInputs{State: stLifeEx}
	derLE := buildRecallSnapshotDerived(inLE, recallSnapshotKey{state: stLifeEx})
	invFromEx := buildRecallLiveIndexCtx(context.Background(), stLifeEx, derLE.entityNames, derLE.excluded, 3, 0, 3)
	inLife := RecallProjectionInputs{State: stLife}
	derLife := buildRecallSnapshotDerived(inLife, recallSnapshotKey{state: stLife})
	for _, priv := range []bool{false, true} {
		req := memsrc.RecallRequest{
			Trigger:             memsrc.RecallTriggerTurnOpen,
			Domain:              memsrc.WireDomainWork,
			IsOwnerPrivateSpace: priv,
			Query:               clusterPhrase,
		}
		gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), invFromEx, inLife, derLife, req, opts)
		wantItems, wantStats := oracleQueryLiveRecallCandidates(inLife, derLife, req, opts)
		assertLiveRecallParity(t, fmt.Sprintf("member_contact_unexcluded_restricts/priv=%v", priv), gotItems, gotStats, wantItems, wantStats)
	}
}

// TestRecallLiveIndex_InlineDF1DecodingAndAnchorBit covers df==1 inline slot
// decoding and inAnchor preservation (M2a/M2b) for both CJK bigrams and 2-3
// byte ASCII short words.
func TestRecallLiveIndex_InlineDF1DecodingAndAnchorBit(t *testing.T) {
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	cjkAnc := synthCJKWord(0x7500, 2)
	cjkBody := synthCJKWord(0x7510, 2)

	st := &store.State{
		Entries: map[string]*entry.Entry{
			"doc-0": {
				ID: "doc-0", Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text:       "filler entry zero",
				ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
			"doc-1-anc": {
				ID: "doc-1-anc", Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text:       "body text without terms",
				TaskHint:   cjkAnc + " q7",
				ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
			"doc-2-body": {
				ID: "doc-2-body", Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text:       cjkBody + " z9 body only",
				ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
		},
	}
	in := RecallProjectionInputs{State: st}
	der := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
	inv := buildRecallLiveIndexCtx(context.Background(), st, der.entityNames, der.excluded, 1, 0, 1)

	doc1ID, ok := inv.lookupDocID("doc-1-anc")
	if !ok {
		t.Fatal("missing doc-1-anc")
	}
	doc2ID, ok := inv.lookupDocID("doc-2-body")
	if !ok {
		t.Fatal("missing doc-2-body")
	}

	// Verify exact inline slot fields for CJK bigram anchor & body.
	rAnc := []rune(cjkAnc)
	sCJKAnc, ok := inv.cjkBigrams.lookup(cjkBigramKey(rAnc[0], rAnc[1]))
	if !ok || !sCJKAnc.isInline || sCJKAnc.inlineDoc != doc1ID || !sCJKAnc.inlineAnc {
		t.Fatalf("unexpected CJK anchor inline slot: %+v (want doc=%d anc=true)", sCJKAnc, doc1ID)
	}
	rBody := []rune(cjkBody)
	sCJKBody, ok := inv.cjkBigrams.lookup(cjkBigramKey(rBody[0], rBody[1]))
	if !ok || !sCJKBody.isInline || sCJKBody.inlineDoc != doc2ID || sCJKBody.inlineAnc {
		t.Fatalf("unexpected CJK body inline slot: %+v (want doc=%d anc=false)", sCJKBody, doc2ID)
	}

	// Verify exact inline slot fields for 2-char ASCII short word anchor & body.
	kQ7, _ := asciiShortKeyBytes("q7")
	sQ7, ok := inv.asciiShort.lookup(kQ7)
	if !ok || !sQ7.isInline || sQ7.inlineDoc != doc1ID || !sQ7.inlineAnc {
		t.Fatalf("unexpected ASCII anchor inline slot: %+v (want doc=%d anc=true)", sQ7, doc1ID)
	}
	kZ9, _ := asciiShortKeyBytes("z9")
	sZ9, ok := inv.asciiShort.lookup(kZ9)
	if !ok || !sZ9.isInline || sZ9.inlineDoc != doc2ID || sZ9.inlineAnc {
		t.Fatalf("unexpected ASCII body inline slot: %+v (want doc=%d anc=false)", sZ9, doc2ID)
	}

	// Verify end-to-end query parity & anchor rank boost on df==1 inline tokens.
	for _, q := range []string{cjkAnc, cjkBody, "q7", "z9", cjkAnc + " " + cjkBody, "q7 z9"} {
		req := memsrc.RecallRequest{
			Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
			IsOwnerPrivateSpace: true, Query: q,
		}
		gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, der, req, opts)
		wantItems, wantStats := oracleQueryLiveRecallCandidates(in, der, req, opts)
		assertLiveRecallParity(t, "inline-df1/"+q, gotItems, gotStats, wantItems, wantStats)
		if len(gotItems) == 0 {
			t.Fatalf("expected non-empty matches for %q", q)
		}
	}
}

// TestRecallLiveIndex_ScoringAndBitsetBoundaries covers mutation boundaries
// M6b (SuppressRecallBigramValleys), M6c (contentScore == minFloor),
// M6d (deferMaxScore >= minFloor), and M6e (df == bitsetThresh).
func TestRecallLiveIndex_ScoringAndBitsetBoundaries(t *testing.T) {
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"

	// M6b: SuppressRecallBigramValleys at totalDocs >= 500.
	t.Run("M6b_bigram_valley_suppression", func(t *testing.T) {
		r0, r1, r2, r3 := rune(0x7600), rune(0x7601), rune(0x7602), rune(0x7603)
		bLeft := string([]rune{r0, r1})
		bMid := string([]rune{r1, r2})
		bRight := string([]rune{r2, r3})
		queryRun := string([]rune{r0, r1, r2, r3})

		entries := make(map[string]*entry.Entry, 600)
		for i := 0; i < 600; i++ {
			id := fmt.Sprintf("val-%04d", i)
			txt := fmt.Sprintf("background item %d", i)
			if i < 18 {
				txt = bLeft + " outer left"
			} else if i < 36 {
				txt = bRight + " outer right"
			} else if i == 36 {
				txt = bMid + " valley only target"
			}
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text: txt, ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			}
		}
		st := &store.State{Entries: entries}
		in := RecallProjectionInputs{State: st}
		der := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
		inv := buildRecallLiveIndexCtx(context.Background(), st, der.entityNames, der.excluded, 1, 0, 1)

		req := memsrc.RecallRequest{
			Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
			IsOwnerPrivateSpace: true, Query: queryRun,
		}
		gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, der, req, opts)
		wantItems, wantStats := oracleQueryLiveRecallCandidates(in, der, req, opts)
		assertLiveRecallParity(t, "M6b-valley", gotItems, gotStats, wantItems, wantStats)
		for _, it := range gotItems {
			if it.ID == "val-0036" {
				t.Fatal("valley-only doc val-0036 must be suppressed by SuppressRecallBigramValleys")
			}
		}
	})

	// M6c: exact contentScore == minFloor admission boundary.
	t.Run("M6c_contentScore_equals_minFloor", func(t *testing.T) {
		// Find a deterministic (totalDocs >= 500, df) where 1 broad entity (weight=150)
		// plus 1 body term equals exact minFloor (820 -> term weight 670), or where
		// a single body term alone equals minFloor.
		foundN, foundDF, useBroadEnt := 0, 0, false
		for n := 500; n <= 1000 && foundN == 0; n++ {
			for d := 1; d <= 20; d++ {
				w := memsrc.RecallTermIDFWeight(d, n)
				if w == memsrc.RecallMinRelevanceFloor(n, w) {
					foundN, foundDF, useBroadEnt = n, d, false
					break
				}
				if w > 0 && w+150 == memsrc.RecallMinRelevanceFloor(n, w) {
					foundN, foundDF, useBroadEnt = n, d, true
					break
				}
			}
		}
		if foundN == 0 {
			t.Fatal("failed to locate exact contentScore == minFloor parameters")
		}
		entries := make(map[string]*entry.Entry, foundN)
		for i := 0; i < foundN; i++ {
			id := fmt.Sprintf("flr-%04d", i)
			txt := fmt.Sprintf("floor filler %d", i)
			if useBroadEnt {
				txt += " broadent"
			}
			if i < foundDF {
				txt += " exactfloorterm"
			}
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text: txt, ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			}
		}
		st := &store.State{Entries: entries}
		in := RecallProjectionInputs{State: st}
		der := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
		inv := buildRecallLiveIndexCtx(context.Background(), st, der.entityNames, der.excluded, 1, 0, 1)

		req := memsrc.RecallRequest{
			Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
			IsOwnerPrivateSpace: true, Query: "exactfloorterm",
		}
		if useBroadEnt {
			req.Entities = []string{"broadent"}
		}
		gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, der, req, opts)
		wantItems, wantStats := oracleQueryLiveRecallCandidates(in, der, req, opts)
		assertLiveRecallParity(t, "M6c-minFloor", gotItems, gotStats, wantItems, wantStats)
		if len(gotItems) != foundDF {
			t.Fatalf("expected %d items admitted at exact contentScore==minFloor, got %d", foundDF, len(gotItems))
		}
	})

	// M6d: deferMaxScore >= minFloor guard disables deferral so entity-only broad bitset matches are returned.
	t.Run("M6d_deferMaxScore_ge_minFloor", func(t *testing.T) {
		broadEnts := []string{"bentaa", "bentbb", "bentcc", "bentdd", "bentee", "bentff"}
		entries := make(map[string]*entry.Entry, 600)
		for i := 0; i < 600; i++ {
			id := fmt.Sprintf("def-%04d", i)
			txt := fmt.Sprintf("defer filler %d", i)
			if i < 550 {
				txt = strings.Join(broadEnts, " ") + fmt.Sprintf(" item %d", i)
			}
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text: txt, ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			}
		}
		st := &store.State{Entries: entries}
		in := RecallProjectionInputs{State: st}
		der := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
		inv := buildRecallLiveIndexCtx(context.Background(), st, der.entityNames, der.excluded, 1, 0, 1)

		// Verify all 6 entities are broad word bitsets so deferMaxScore = 6*150 = 900 >= 820.
		for _, ent := range broadEnts {
			if _, ok := inv.asciiWords.lookup(ent); !ok {
				t.Fatalf("expected %q to be in asciiWords bitset table", ent)
			}
		}
		req := memsrc.RecallRequest{
			Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
			IsOwnerPrivateSpace: true, Entities: broadEnts,
		}
		gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, der, req, opts)
		wantItems, wantStats := oracleQueryLiveRecallCandidates(in, der, req, opts)
		assertLiveRecallParity(t, "M6d-deferMaxScore", gotItems, gotStats, wantItems, wantStats)
		if len(gotItems) == 0 {
			t.Fatal("expected non-empty matches when deferMaxScore >= minFloor")
		}
	})

	// M6e: exact df == bitsetThresh (512 on 600-doc corpus) must be encoded as a bitset.
	t.Run("M6e_exact_bitset_threshold", func(t *testing.T) {
		bg := synthCJKWord(0x7650, 2)
		entries := make(map[string]*entry.Entry, 600)
		for i := 0; i < 600; i++ {
			id := fmt.Sprintf("bs-%04d", i)
			txt := fmt.Sprintf("filler %d", i)
			if i < 512 {
				txt = bg + fmt.Sprintf(" matched %d", i)
			}
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text: txt, ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			}
		}
		st := &store.State{Entries: entries}
		in := RecallProjectionInputs{State: st}
		der := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
		inv := buildRecallLiveIndexCtx(context.Background(), st, der.entityNames, der.excluded, 1, 0, 1)

		rs := []rune(bg)
		slot, ok := inv.cjkBigrams.lookup(cjkBigramKey(rs[0], rs[1]))
		if !ok || slot.dfTotal != 512 || !slot.isBitset() {
			t.Fatalf("expected df==bitsetThresh(512) to use bitset storage, got slot=%+v ok=%v", slot, ok)
		}
		req := memsrc.RecallRequest{
			Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
			IsOwnerPrivateSpace: true, Query: bg,
		}
		gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, der, req, opts)
		wantItems, wantStats := oracleQueryLiveRecallCandidates(in, der, req, opts)
		assertLiveRecallParity(t, "M6e-bitsetThresh", gotItems, gotStats, wantItems, wantStats)
	})
}

// TestRecallLiveIndex_BitWidthLimitPreservesOldIndex verifies that exceeding the
// document-count or postings-byte bit-width ceiling returns an explicit error
// and preserves the previously installed recall index bundle instead of silently
// overflowing or clobbering the active index.
func TestRecallLiveIndex_BitWidthLimitPreservesOldIndex(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	entries := make(map[string]*entry.Entry, 16)
	for i := 0; i < 16; i++ {
		id := fmt.Sprintf("lim-%02d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
			Text:       synthCJKWord(0x7700, 4) + fmt.Sprintf(" alpha beta item %d", i),
			ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	st.Replace(&store.State{Entries: entries})
	c := &curate.Curator{
		St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{},
		Now: func() time.Time { return time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC) },
	}
	c.Publish()

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.scheduleRecallIndexBuild()
	a.waitRecallIndexBuild()

	origBundle := a.recallIndex.Load()
	if origBundle == nil || origBundle.hot == nil || origBundle.live == nil {
		t.Fatal("expected initial recall index bundle")
	}

	// 1. Exceed document count limit -> explicit error, previous bundle preserved.
	prevDocLimit := invMaxDocsLimit
	invMaxDocsLimit = 10
	t.Cleanup(func() { invMaxDocsLimit = prevDocLimit })
	if inv, err := buildRecallLiveIndexCtxErr(context.Background(), c.Live.Snapshot().State, nil, nil, 2, 0, 2); inv != nil || !errors.Is(err, errInvIndexLimitExceeded) {
		t.Fatalf("expected errInvIndexLimitExceeded on doc limit, got inv=%v err=%v", inv, err)
	}
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
	if a.recallIndex.Load() != origBundle {
		t.Fatal("expected previous recallIndex bundle to be preserved after doc-limit rejection")
	}
	invMaxDocsLimit = prevDocLimit

	// 2. Exceed postings byte limit -> explicit error, previous bundle preserved.
	prevPostLimit := invMaxPostingBytesLimit
	invMaxPostingBytesLimit = 4
	t.Cleanup(func() { invMaxPostingBytesLimit = prevPostLimit })
	if inv, err := buildRecallLiveIndexCtxErr(context.Background(), c.Live.Snapshot().State, nil, nil, 3, 0, 3); inv != nil || !errors.Is(err, errInvIndexLimitExceeded) {
		t.Fatalf("expected errInvIndexLimitExceeded on postings limit, got inv=%v err=%v", inv, err)
	}
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
	if a.recallIndex.Load() != origBundle {
		t.Fatal("expected previous recallIndex bundle to be preserved after postings-limit rejection")
	}
	invMaxPostingBytesLimit = prevPostLimit
}

// TestRecallLiveIndex_QueryCtxCancelInDiffAndFallback verifies mid-loop context
// cancellation inside diffForState and resolveToken's zero-key fallback scan.
func TestRecallLiveIndex_QueryCtxCancelInDiffAndFallback(t *testing.T) {
	entries := make(map[string]*entry.Entry, 1024)
	for i := 0; i < 1024; i++ {
		id := fmt.Sprintf("qcx-%04d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
			Text:       fmt.Sprintf("item %d a b", i),
			ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	st0 := &store.State{Entries: entries}
	in0 := RecallProjectionInputs{State: st0}
	der0 := buildRecallSnapshotDerived(in0, recallSnapshotKey{state: st0})
	inv := buildRecallLiveIndexCtx(context.Background(), st0, der0.entityNames, der0.excluded, 1, 0, 1)

	// 1. Mid-loop cancel inside diffForState.
	st1 := &store.State{Entries: maps.Clone(entries)}
	diffCtx := newCountdownCancelCtx(3)
	if diff, ok := inv.diffForState(diffCtx, st1, der0.excluded, der0.entityNames); ok || diff != nil {
		t.Fatalf("expected diffForState to abort mid-loop, got ok=%v diff=%v", ok, diff)
	}
	if got := diffCtx.calls.Load(); got != 3 {
		t.Fatalf("diffForState ctx.Err calls=%d, want 3", got)
	}

	// 2. Mid-loop cancel inside resolveToken fallback scan ("a b" has zero indexable keys).
	fbCtx := newCountdownCancelCtx(3)
	var aBuf, bBuf [16]string
	rt := inv.resolveToken(fbCtx, "a b", true, nil, aBuf[:0], bBuf[:0])
	if rt.mode != invModeMissing {
		t.Fatalf("expected invModeMissing on mid-loop fallback cancel, got mode=%v", rt.mode)
	}
	if got := fbCtx.calls.Load(); got != 3 {
		t.Fatalf("resolveToken fallback ctx.Err calls=%d, want 3", got)
	}
}
