package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

type staticWireSessionFetcher struct {
	mu   sync.Mutex
	data map[string]memsrc.WireSessionPlace
}

func (f *staticWireSessionFetcher) FetchSessionPlaces(_ context.Context, ids []string) (map[string]memsrc.WireSessionPlace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]memsrc.WireSessionPlace, len(ids))
	for _, id := range ids {
		if v, ok := f.data[id]; ok {
			out[id] = v
		}
	}
	return out, nil
}

// TestWirePlaceImpactInvalidationAndNewEntryReadsLatestCoords verifies:
//  1. Adding an unrelated project, session, or conversation swaps the full
//     WirePlaceIndex without invalidating memory caches or breaking cache hits.
//  2. Modifying a referenced project, session, or conversation invalidates
//     with named reason "wire_places" and serves updated coordinates.
//  3. Adding a new entry referencing a previously unrelated project/session/conv
//     reads the latest coordinates immediately.
func TestWirePlaceImpactInvalidationAndNewEntryReadsLatestCoords(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	memsrc.ClearPagePoolCache()
	t.Cleanup(memsrc.ClearPagePoolCache)

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	a := newApp()
	a.pubDebounce = -1
	a.dataDir = dir
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
	t.Cleanup(a.Close)

	var invMu sync.Mutex
	var invLogs []string
	a.memCacheMu.Lock()
	a.memCache.invLogWindow = time.Nanosecond
	a.memCache.invLogf = func(format string, args ...any) {
		invMu.Lock()
		invLogs = append(invLogs, strings.TrimSpace(fmt.Sprintf(format, args...)))
		invMu.Unlock()
	}
	a.memCacheMu.Unlock()

	cfg := curate.Defaults()
	cfg.ClaimsRead = "on"
	cfg.WireApplicability = true
	a.c = &curate.Curator{St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}, Lang: "en"}
	a.c.OnPublish = a.onPublish

	var fetchMu sync.Mutex
	curProjs := []entry.KBProject{
		{ID: "proj-alpha", Name: "Alpha", Dirs: []string{"host-a:/work/alpha"}},
	}
	curConvs := []convsrc.ConversationPlace{
		{ID: "conv-alpha", Space: "work", Project: "proj-alpha"},
	}
	sessFetcher := &staticWireSessionFetcher{data: map[string]memsrc.WireSessionPlace{
		"sess-alpha": {Found: true, Space: "work", Project: "proj-alpha"},
	}}
	a.wirePlaces.fetchProjects = func(context.Context) ([]entry.KBProject, error) {
		fetchMu.Lock()
		defer fetchMu.Unlock()
		return append([]entry.KBProject(nil), curProjs...), nil
	}
	a.wirePlaces.fetchConvs = func(context.Context) ([]convsrc.ConversationPlace, error) {
		fetchMu.Lock()
		defer fetchMu.Unlock()
		return append([]convsrc.ConversationPlace(nil), curConvs...), nil
	}
	a.wirePlaces.sessionFetcher = sessFetcher

	st.Lock()
	st.S.Exits = &entry.Exits{Projects: append([]entry.KBProject(nil), curProjs...)}
	// Seed > 64 entries so pagePoolCache enables the O(1) fast-path counter.
	for i := 0; i < 70; i++ {
		id := fmt.Sprintf("e-pad-%03d", i)
		st.S.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Count: 2,
			Text: fmt.Sprintf("Synthetic filler entry %03d", i), First: "2026-12-01", Last: "2026-12-25",
		}
	}
	mkEntryWithClaim := func(id, text string, sc entry.ClaimScope, evs []entry.Evidence) *entry.Entry {
		for i := range evs {
			evs[i].SessionClass = entry.SessionDirectHuman
			evs[i].Authority = entry.AuthDirectSelfStatement
		}
		e := &entry.Entry{
			ID: id, Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Count: 10,
			Text: text, First: "2026-12-01", Last: "2026-12-25",
			Scopes:   []entry.Scope{{Kind: sc.K, Name: sc.N}},
			Evidence: evs,
		}
		c := entry.NewClaims()
		if obs, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{sc}, Ss: entry.ClaimStated},
			"", "", evs[0].Ref, evs[0].Day, false,
			[]entry.ClaimCoord{{S: evs[0].Source, RK: "chat", Ws: evs[0].Workspace}},
		); err == nil && c.Apply(obs) == nil {
			c.SetSeen(evs)
			e.Claims = c
		}
		return e
	}
	st.S.Entries["e-alpha"] = mkEntryWithClaim("e-alpha", "Keep alpha build steps green",
		entry.ClaimScope{K: entry.ScopeProject, N: "proj-alpha"},
		[]entry.Evidence{
			{Source: entry.SrcAgent, Ref: "agents/host-a/sess-alpha", Day: "2026-12-24"},
			{Source: entry.SrcChat, Ref: "chats/persona-conv-alpha", Day: "2026-12-25"},
		})
	// Project alias unmapped in KB -> resolves via agent evidence -> lookupSession("sess-alpha").
	st.S.Entries["e-alpha-sess"] = mkEntryWithClaim("e-alpha-sess", "Keep alpha session rules aligned",
		entry.ClaimScope{K: entry.ScopeProject, N: "alpha-sess-alias"},
		[]entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/host-a/sess-alpha", Day: "2026-12-24", Workspace: "alpha-sess-alias"}})
	// Project alias unmapped in KB -> resolves via evidence chats/persona-conv-alpha -> lookupConversation("conv-alpha").
	st.S.Entries["e-alpha-conv"] = mkEntryWithClaim("e-alpha-conv", "Keep alpha conversation rules aligned",
		entry.ClaimScope{K: entry.ScopeProject, N: "alpha-local-alias"},
		[]entry.Evidence{{Source: entry.SrcChat, Ref: "chats/persona-conv-alpha", Day: "2026-12-25", Workspace: "alpha-local-alias"}})
	a.openWirePlaces(dir, st.S)
	a.c.Publish()
	st.Unlock()
	a.DrainPublish()
	a.waitRecallIndexBuild()

	warmRead := func(label string) {
		t.Helper()
		if _, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 50, AsOfDay: "2026-12-25"}); err != nil {
			t.Fatalf("%s memoryPage: %v", label, err)
		}
	}

	// Run initial refresh so session/conv sidecar is populated, then warm page cache.
	a.scheduleWirePlacesRefresh("init", false)
	a.waitWirePlacesIdle(t)
	warmRead("initial warm")

	genBefore := a.memCacheGeneration()
	idxBefore := a.wirePlaceIndexSnapshot()
	fastBefore, _, baseBefore := memsrc.PagePoolCacheStats()

	// 1. Add unrelated project, session, and conversation -> swap index, 0 invalidation, warm cache hit.
	fetchMu.Lock()
	curProjs = append(curProjs, entry.KBProject{ID: "proj-unrel", Name: "Unrelated", Dirs: []string{"host-a:/work/unrel"}})
	curConvs = append(curConvs, convsrc.ConversationPlace{ID: "conv-unrel", Space: "personal", Project: "proj-unrel"})
	fetchMu.Unlock()
	sessFetcher.mu.Lock()
	sessFetcher.data["sess-unrel"] = memsrc.WireSessionPlace{Found: true, Space: "personal", Project: "proj-unrel"}
	sessFetcher.mu.Unlock()

	a.noteKBProjectsFetched(curProjs)
	a.scheduleWirePlacesRefresh("unrelated-conv", false)
	a.waitWirePlacesIdle(t)

	idxAfterUnrel := a.wirePlaceIndexSnapshot()
	if idxAfterUnrel == idxBefore || idxAfterUnrel.Version == idxBefore.Version {
		t.Fatal("expected WirePlaceIndex pointer and full Version to swap after unrelated additions")
	}
	if idxAfterUnrel.EffectiveVersion() != idxBefore.EffectiveVersion() {
		t.Fatalf("unrelated place changes altered EffectiveVersion: %s -> %s", idxBefore.EffectiveVersion(), idxAfterUnrel.EffectiveVersion())
	}
	if a.memCacheGeneration() != genBefore {
		t.Fatalf("unrelated place changes invalidated memCache: gen %d -> %d", genBefore, a.memCacheGeneration())
	}
	warmRead("post-unrelated")
	fastAfter, _, baseAfter := memsrc.PagePoolCacheStats()
	if fastAfter <= fastBefore || baseAfter != baseBefore {
		t.Fatalf("expected warm fast-path hit after unrelated place swap: fast %d->%d base %d->%d", fastBefore, fastAfter, baseBefore, baseAfter)
	}

	// 2. New entry referencing previously unrelated project & conv reads latest coordinates immediately.
	if slug, ok := a.wirePlaceIndexSnapshot().LookupKBProject("unrel"); !ok || slug != "proj-unrel" {
		t.Fatalf("expected swapped index to resolve previously unrelated project unrel -> proj-unrel, got (%q, %v)", slug, ok)
	}
	st.Lock()
	st.S.Entries["e-unrel-new"] = &entry.Entry{
		ID: "e-unrel-new", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Count: 2,
		Text: "New entry targeting previously unrelated project", First: "2026-12-25", Last: "2026-12-25",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "unrel"}},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/persona-conv-unrel", Day: "2026-12-25"},
		},
	}
	a.c.Publish()
	st.Unlock()
	a.DrainPublish()
	a.waitRecallIndexBuild()

	idxWithNew := a.wirePlaceIndexSnapshot()
	if slug, ok := idxWithNew.LookupKBProject("unrel"); !ok || slug != "proj-unrel" {
		t.Fatalf("new entry project lookup failed: (%q, %v)", slug, ok)
	}
	if conv, ok := idxWithNew.Conversations["conv-unrel"]; !ok || conv.Project != "proj-unrel" {
		t.Fatalf("new entry conv lookup failed: (%+v, %v)", conv, ok)
	}

	// 3. Modifying referenced project, referenced session, and referenced conversation each invalidates
	//    after the active index has observed those lookups on a read.
	warmRead("before-proj-change")
	genP := a.memCacheGeneration()
	fetchMu.Lock()
	curProjs[0] = entry.KBProject{ID: "proj-alpha-renamed", Name: "Alpha", Dirs: []string{"host-a:/work/alpha"}}
	projsCopy := append([]entry.KBProject(nil), curProjs...)
	fetchMu.Unlock()
	a.noteKBProjectsFetched(projsCopy)
	if a.memCacheGeneration() <= genP {
		t.Fatal("modifying referenced project did not invalidate memCache")
	}

	warmRead("before-sess-change")
	genS := a.memCacheGeneration()
	sessFetcher.mu.Lock()
	sessFetcher.data["sess-alpha"] = memsrc.WireSessionPlace{Found: true, Space: "work", Project: "proj-alpha-v3"}
	sessFetcher.mu.Unlock()
	a.scheduleWirePlacesRefresh("ref-sess", false)
	a.waitWirePlacesIdle(t)
	if a.memCacheGeneration() <= genS {
		t.Fatal("modifying referenced session did not invalidate memCache")
	}
	if sp := a.wirePlaceIndexSnapshot().Sessions["sess-alpha"]; sp.Project != "proj-alpha-v3" {
		t.Fatalf("expected updated session project proj-alpha-v3, got %+v", sp)
	}

	warmRead("before-conv-change")
	genC := a.memCacheGeneration()
	fetchMu.Lock()
	curConvs[0] = convsrc.ConversationPlace{ID: "conv-alpha", Space: "work", Project: "proj-alpha-v4"}
	fetchMu.Unlock()
	a.scheduleWirePlacesRefresh("ref-conv", false)
	a.waitWirePlacesIdle(t)
	if a.memCacheGeneration() <= genC {
		t.Fatal("modifying referenced conversation did not invalidate memCache")
	}
	if cp := a.wirePlaceIndexSnapshot().Conversations["conv-alpha"]; cp.Project != "proj-alpha-v4" {
		t.Fatalf("expected updated conversation project proj-alpha-v4, got %+v", cp)
	}
	invMu.Lock()
	joinedInv := strings.Join(invLogs, "\n")
	invMu.Unlock()
	if !strings.Contains(joinedInv, "wire_places") || strings.Contains(joinedInv, "unspecified") {
		t.Fatalf("expected named wire_places invalidation reason without unspecified, got:\n%s", joinedInv)
	}
}

func (a *app) waitWirePlacesIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.wirePlaces.mu.Lock()
		busy := a.wirePlaces.running || a.wirePlaces.dirty
		a.wirePlaces.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for wire places worker to become idle")
}

// TestWarmPoolWithExitQuarantineAndPostRecallCatalogZeroSecondaryBuild verifies:
//  1. warmMemoryPoolForSnapshot runs after RecallCatalog is updated and sets
//     ExitQuarantine to match real memoryPage requests.
//  2. The first real memoryPage call after startup/publish hits the warmed
//     fast-path pool cache with 0 secondary builds.
func TestWarmPoolWithExitQuarantineAndPostRecallCatalogZeroSecondaryBuild(t *testing.T) {
	memsrc.ClearPagePoolCache()
	t.Cleanup(memsrc.ClearPagePoolCache)

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	day := "2026-12-25"
	entries := map[string]*entry.Entry{
		"wf-q-keep": {
			ID: "wf-q-keep", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			TaskType: "incident_debug", TaskHint: "valve calibration check",
			Steps: []string{"inspect gauge", "log reading"}, ActiveDays: []string{"2026-12-10", day},
			Sessions: 2, Count: 3, First: "2026-12-10", Last: day, Updated: day + "T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: day}},
		},
		"wf-q-drop": {
			ID: "wf-q-drop", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			TaskType: "incident_debug", TaskHint: "quarantined workflow",
			Steps: []string{"skip check"}, ActiveDays: []string{"2026-12-10", day},
			Sessions: 2, Count: 3, First: "2026-12-10", Last: day, Updated: day + "T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: day}},
		},
	}
	// Seed > 64 entries so pagePoolCache enables O(1) fast-path hit accounting.
	for i := 0; i < 70; i++ {
		id := fmt.Sprintf("e-warm-pad-%03d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Text: fmt.Sprintf("Warm pool entry %03d", i), Count: 2, First: "2026-12-10", Last: day,
		}
	}
	st.Replace(&store.State{Entries: entries})
	if err := st.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Write a non-empty exit-quarantine.json so ExitQuarantine fingerprint is non-empty.
	qBody := `{"version":1,"ids":["wf-q-drop"]}`
	if err := os.WriteFile(filepath.Join(dir, "exit-quarantine.json"), []byte(qBody), 0o600); err != nil {
		t.Fatalf("write exit-quarantine.json: %v", err)
	}

	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer st2.Close()

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.pubDebounce = -1
	cfg := curate.Defaults()
	cfg.StandingProfile = memsrc.StandingProfileNucleus4K
	a.c = &curate.Curator{
		St: st2, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}, Lang: "en",
		Now: func() time.Time { return time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC) },
	}
	a.c.OnPublish = a.onPublish
	a.exitQuarantineLoader().CheckInterval = 0

	st2.Lock()
	a.c.Publish()
	st2.Unlock()
	a.DrainPublish()
	a.waitRecallIndexBuild()

	if a.recallIndex.Load() == nil {
		t.Fatal("expected recallIndex to be populated before warm pool finished")
	}

	fast0, hash0, base0 := memsrc.PagePoolCacheStats()
	res, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 50})
	if err != nil {
		t.Fatalf("first real memoryPage: %v", err)
	}
	fast1, hash1, base1 := memsrc.PagePoolCacheStats()
	if fast1 != fast0+1 || hash1 != hash0 || base1 != base0 {
		t.Fatalf("first real read after warm triggered secondary build: fast %d->%d hash %d->%d base %d->%d",
			fast0, fast1, hash0, hash1, base0, base1)
	}
	for _, it := range res.Entries {
		if it.ID == "wf-q-drop" {
			t.Fatal("quarantined entry leaked into first real read")
		}
	}
}

// TestAllFiveWithdrawalEntriesImmediateZeroLeakAndNoInFlightBackfill verifies
// all five withdrawal entry groups via their real entry points:
//  1. mark_wrong
//  2. delete/forget
//  3. sensitive category addition + same-snapshot ExitQuarantine toggle
//  4. ledger retire + ledger pause (demote) via v4Action
//  5. contact removal (people:remove:) + portrait rejection (portrait:reject:) via v4Action
//
// plus an end-to-end in-flight pool build invalidated via invalidateMemoryCaches
// (ensuring ClearPagePoolCache() prevents stale backfill).
func TestAllFiveWithdrawalEntriesImmediateZeroLeakAndNoInFlightBackfill(t *testing.T) {
	memsrc.ClearPagePoolCache()
	t.Cleanup(memsrc.ClearPagePoolCache)

	a, st := toolApp(t)
	day := "2026-12-25"
	st.S.Entries = map[string]*entry.Entry{
		"w-mark-wrong": {
			ID: "w-mark-wrong", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Text: "WITHDRAWN_MARK_WRONG_TEXT", Count: 5, First: "2026-12-01", Last: day,
		},
		"w-delete": {
			ID: "w-delete", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Text: "WITHDRAWN_DELETE_TEXT", Count: 5, First: "2026-12-01", Last: day,
		},
		"w-quarantine": {
			ID: "w-quarantine", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Text: "WITHDRAWN_QUARANTINE_TEXT", Count: 5, First: "2026-12-01", Last: day,
		},
		"w-sens": {
			ID: "w-sens", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Text: "WITHDRAWN_SENSITIVE_TEXT", Count: 5, First: "2026-12-01", Last: day,
		},
		"w-contact": {
			ID: "w-contact", Facet: entry.People, Person: "person:synth-reject", Part: entry.PartFact,
			Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Text: "Contact collaboration pattern", Count: 5, First: "2026-12-01", Last: day,
		},
		"w-keep": {
			ID: "w-keep", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Text: "KEEP_THIS_ENTRY", Count: 5, First: "2026-12-01", Last: day,
		},
	}
	st.S.Contacts = map[string]*entry.Contact{
		"person:synth-reject": {
			Person: "person:synth-reject", Name: "SYNTH_REMOVED_CONTACT_NAME", Manual: "added",
		},
	}
	a.c.Live = &curate.Live{}
	a.c.OnPublish = a.onPublish
	a.dataDir = st.Dir
	a.exitQuarantineLoader().CheckInterval = 0
	st.Lock()
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("Save: %v", err)
	}
	a.c.Publish()
	st.Unlock()
	a.DrainPublish()
	a.waitRecallIndexBuild()

	// Seed ledger rules (one to retire, one to pause/demote) and a persisted portrait claim.
	led := a.ensureLedger()
	if err := led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["r-retire"] = &ledger.LedgerRule{
			ID: "r-retire", Kind: ledger.KindGuardrail, Scope: "global",
			Text: "WITHDRAWN_LEDGER_RETIRE_RULE", Status: ledger.StatusActive,
			Origin: ledger.OriginSeedConfirmed, GuardrailExempt: true, EvidenceCount: 3,
			FirstSeen: "2026-12-01", LastEvidenceAt: day,
		}
		ls.Rules["r-pause"] = &ledger.LedgerRule{
			ID: "r-pause", Kind: ledger.KindGuardrail, Scope: "global",
			Text: "WITHDRAWN_LEDGER_PAUSE_RULE", Status: ledger.StatusActive,
			Origin: ledger.OriginSeedConfirmed, GuardrailExempt: true, EvidenceCount: 3,
			FirstSeen: "2026-12-01", LastEvidenceAt: day,
		}
		return true, nil
	}); err != nil {
		t.Fatalf("seed ledger: %v", err)
	}
	pt := portrait.New("en")
	// Use ModeModel so the standalone synthetic portrait claim survives async
	// onPublish light refreshes (portraitRefreshLightCore preserves model-mode
	// confirmed claims while deterministic mode rebuilds strictly from st).
	pt.Mode = portrait.ModeModel
	pt.Day = day
	pt.GeneratedAt = day + "T08:00:00Z"
	pt.Sections = []portrait.DimensionSection{{
		Dimension: entry.PortraitDimThinkingDecision, Group: "general",
		Claims: []portrait.PortraitClaim{{
			ID: "pc-reject", Dimension: entry.PortraitDimThinkingDecision, Text: "WITHDRAWN_PORTRAIT_CLAIM", SourceKind: portrait.SourceSelfStatement, Status: entry.PortraitStatusConfirmed,
		}},
	}}
	if err := portrait.Save(st.Dir, pt); err != nil {
		t.Fatalf("portrait.Save: %v", err)
	}
	a.setPortrait(pt)
	a.invalidateMemoryCaches("curate")

	readAll := func() ([]memsrc.Entry, string) {
		res, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200, AsOfDay: day, ResidentBytes: 8192})
		if err != nil {
			t.Fatalf("memoryPage: %v", err)
		}
		b, _ := json.Marshal(res.Entries)
		return res.Entries, string(b)
	}
	readAllText := func() string {
		_, s := readAll()
		return s
	}

	// Warm initial cache and confirm target strings exist before withdrawal.
	initial := readAllText()
	for _, needle := range []string{
		"WITHDRAWN_MARK_WRONG_TEXT",
		"WITHDRAWN_DELETE_TEXT",
		"WITHDRAWN_QUARANTINE_TEXT",
		"WITHDRAWN_SENSITIVE_TEXT",
		"SYNTH_REMOVED_CONTACT_NAME",
		"WITHDRAWN_LEDGER_RETIRE_RULE",
		"WITHDRAWN_LEDGER_PAUSE_RULE",
		"WITHDRAWN_PORTRAIT_CLAIM",
	} {
		if !strings.Contains(initial, needle) {
			t.Fatalf("pre-withdrawal read missing %s", needle)
		}
	}

	// 1. mark_wrong
	st.Lock()
	if err := a.c.UserAct("w-mark-wrong", curate.ActWrong, "wrong"); err != nil {
		st.Unlock()
		t.Fatalf("mark_wrong: %v", err)
	}
	_ = st.Save()
	a.c.Publish()
	st.Unlock()
	if strings.Contains(readAllText(), "WITHDRAWN_MARK_WRONG_TEXT") {
		t.Fatal("mark_wrong entry leaked on immediate read")
	}

	// 2. delete / forget
	st.Lock()
	if err := a.c.UserAct("w-delete", curate.ActDelete, ""); err != nil {
		st.Unlock()
		t.Fatalf("delete: %v", err)
	}
	_ = st.Save()
	a.c.Publish()
	st.Unlock()
	if strings.Contains(readAllText(), "WITHDRAWN_DELETE_TEXT") {
		t.Fatal("deleted entry leaked on immediate read")
	}

	// 3a. same-snapshot ExitQuarantine toggle ON then OFF (without Publish / snapshot change).
	qPath := filepath.Join(st.Dir, "exit-quarantine.json")
	snapBeforeQ := a.c.Live.Snapshot()
	if err := os.WriteFile(qPath, []byte(`{"version":1,"ids":["w-quarantine"]}`), 0o600); err != nil {
		t.Fatalf("write quarantine: %v", err)
	}
	if strings.Contains(readAllText(), "WITHDRAWN_QUARANTINE_TEXT") {
		t.Fatal("quarantined entry leaked on same-snapshot immediate read")
	}
	if a.c.Live.Snapshot() != snapBeforeQ {
		t.Fatal("expected same live snapshot across ExitQuarantine toggle")
	}
	if err := os.Remove(qPath); err != nil {
		t.Fatalf("remove quarantine: %v", err)
	}
	if !strings.Contains(readAllText(), "WITHDRAWN_QUARANTINE_TEXT") {
		t.Fatal("unquarantined entry did not return on same-snapshot read")
	}

	// 3b. sensitive category addition -> immediate read reflects sensitive category.
	st.Lock()
	if e := st.MutateEntry("w-sens"); e != nil {
		e.Categories = append(e.Categories, entry.Category{Name: "health", By: entry.ByUser})
	}
	_ = st.Save()
	a.c.Publish()
	st.Unlock()
	entriesAfterSens, _ := readAll()
	var sawSensCat bool
	for _, it := range entriesAfterSens {
		if it.ID == "w-sens" {
			for _, c := range it.Categories {
				if c == "health" {
					sawSensCat = true
				}
			}
		}
	}
	if !sawSensCat {
		t.Fatal("sensitive category addition did not take effect on immediate read")
	}

	// 4. ledger retire + pause (demote) through real v4Action entry points.
	if _, handled, err := a.v4Action(context.Background(), &page{}, "ledger:retire:r-retire", nil, trOf("en", "en")); !handled || err != nil {
		t.Fatalf("v4Action ledger:retire: handled=%t err=%v", handled, err)
	}
	if strings.Contains(readAllText(), "WITHDRAWN_LEDGER_RETIRE_RULE") {
		t.Fatal("retired ledger rule leaked on immediate read")
	}
	if _, handled, err := a.v4Action(context.Background(), &page{}, "ledger:demote:r-pause", nil, trOf("en", "en")); !handled || err != nil {
		t.Fatalf("v4Action ledger:demote: handled=%t err=%v", handled, err)
	}
	if strings.Contains(readAllText(), "WITHDRAWN_LEDGER_PAUSE_RULE") {
		t.Fatal("paused/demoted ledger rule leaked on immediate read")
	}

	// 5. contact removal (people:remove:) and portrait rejection (portrait:reject:) through real v4Action entry points.
	if _, handled, err := a.v4Action(context.Background(), &page{}, "people:remove:person:synth-reject", nil, trOf("en", "en")); !handled || err != nil {
		t.Fatalf("v4Action people:remove: handled=%t err=%v", handled, err)
	}
	if strings.Contains(readAllText(), "SYNTH_REMOVED_CONTACT_NAME") {
		t.Fatal("removed contact name leaked on immediate read")
	}
	if _, handled, err := a.v4Action(context.Background(), &page{}, "portrait:reject:pc-reject", nil, trOf("en", "en")); !handled || err != nil {
		t.Fatalf("v4Action portrait:reject: handled=%t err=%v", handled, err)
	}
	afterAll := readAllText()
	if strings.Contains(afterAll, "WITHDRAWN_PORTRAIT_CLAIM") {
		t.Fatal("rejected portrait claim leaked on immediate read")
	}
	if !strings.Contains(afterAll, "KEEP_THIS_ENTRY") {
		t.Fatal("non-withdrawn entry unexpectedly disappeared")
	}

	// 6. End-to-end in-flight backfill protection via app.invalidateMemoryCaches (guards ClearPagePoolCache call).
	// Run on an isolated app so prior v4Action warmMemoryPoolAsync goroutines cannot race with PagePoolCacheStats.
	t.Run("inflight_invalidate_no_backfill", func(t *testing.T) {
		a2, st2 := toolApp(t)
		st2.S.Entries = map[string]*entry.Entry{
			"w-inf": {
				ID: "w-inf", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
				Text: "INFLIGHT_TARGET_ENTRY", Count: 5, First: "2026-12-01", Last: day,
			},
		}
		a2.c.Live = &curate.Live{}
		st2.Lock()
		a2.c.Publish()
		st2.Unlock()

		memsrc.ClearPagePoolCache()
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		restore := memsrc.SetStandingBuildHooksForTest(func() {
			once.Do(func() {
				close(entered)
				<-release
			})
		}, nil)
		defer restore()

		inFlightErr := make(chan error, 1)
		go func() {
			_, _, err := a2.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200, AsOfDay: day, ResidentBytes: 8192})
			inFlightErr <- err
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatal("in-flight memoryPage did not reach standing build hook")
		}
		a2.invalidateMemoryCaches("rule_update")
		close(release)
		if err := <-inFlightErr; err != nil {
			t.Fatalf("in-flight memoryPage error: %v", err)
		}
		_, _, baseBefore := memsrc.PagePoolCacheStats()
		if _, _, err := a2.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200, AsOfDay: day, ResidentBytes: 8192}); err != nil {
			t.Fatalf("post-invalidation memoryPage error: %v", err)
		}
		_, _, baseAfter := memsrc.PagePoolCacheStats()
		if baseAfter != baseBefore+1 {
			t.Fatalf("in-flight build backfilled pagePoolCache across invalidateMemoryCaches: base builds %d -> %d, want +1", baseBefore, baseAfter)
		}
	})
}
