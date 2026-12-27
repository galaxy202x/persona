package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/modapi"
)

type sceneRecordingExtensions struct {
	*recallTestExtensions
	sceneMu     sync.Mutex
	sceneParams []wire.MemoryEntriesParams
}

func (e *sceneRecordingExtensions) MemorySceneReads(ctx context.Context, b extmgr.MemoryReadBounds, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	e.sceneMu.Lock()
	e.sceneParams = append(e.sceneParams, p)
	e.sceneMu.Unlock()
	return e.recallTestExtensions.MemorySceneReads(ctx, b, p)
}

func (e *sceneRecordingExtensions) snapshotSceneParams() []wire.MemoryEntriesParams {
	e.sceneMu.Lock()
	defer e.sceneMu.Unlock()
	return slices.Clone(e.sceneParams)
}

func TestEndToEndCallerSceneIsolationAndConcurrentCacheRace(t *testing.T) {
	ctx := t.Context()
	mem := &platformtest.MemStore{}
	on := true
	if err := mem.PutSetting(ctx, settings.ProfileKey, map[string]any{
		"main":                   "qa-main",
		"leaders":                []string{"qa-leader", "qa-work-leader"},
		"memory_entity_non_main": on,
		"memory_applicability":   on,
	}); err != nil {
		t.Fatal(err)
	}
	makeKindCfg := func(domain string) []byte {
		raw, err := json.Marshal(assistantwire.TrackKindConfig{
			Schema:            assistantwire.TrackKindSchema,
			Template:          "space",
			Context:           "track",
			Domain:            domain,
			Assembly:          "track",
			Supervision:       "none",
			DefaultCategories: []string{},
			TagFocus:          []string{},
			Rhythms:           []assistantwire.TrackRhythm{},
			Attention:         assistantwire.TrackAttention{PushCap: assistantwire.LevelP0, DeepDefault: "quick", EnterMode: "none"},
			Usage:             []assistantwire.TrackUsageRule{},
			Channels:          []string{},
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	st := &activeQueryTestStore{
		recallTestStore: &recallTestStore{
			MemStore: mem,
			kinds: []db.TrackKind{
				{Slug: "work-kind", Title: "Work", Config: makeKindCfg("work"), Revision: 1},
				{Slug: "life-kind", Title: "Life", Config: makeKindCfg("life"), Revision: 1},
				{Slug: "health-kind", Title: "Health", Config: makeKindCfg("health"), Revision: 1},
			},
			tracks: []db.Track{
				{Slug: "ops-space", Kind: "work-kind", Title: "Ops", Template: "space"},
				{Slug: "life", Kind: "life-kind", Title: "Life", Template: "space"},
				{Slug: "health", Kind: "health-kind", Title: "Health", Template: "space"},
			},
			spaces: map[string]string{
				"qa-main":        "",
				"qa-leader":      "",
				"qa-work-leader": "ops-space",
				"qa-work":        "ops-space",
				"qa-life":        "life",
				"qa-health":      "health",
				"qa-side":        "",
			},
		},
	}

	// Unfiltered full pool and scene reads contain domain-only life and health entries
	// (Categories: nil) with both empty and non-empty OriginSpace alongside an ordinary work entry.
	mixedEntries := []wire.MemoryEntry{
		{ID: "e-work", Domain: "work", Text: "qa-work-entry: atlas-gateway rollout checklist", Subjects: []string{"atlas-gateway"}, Standing: true, Status: "active", Rank: 800},
		{ID: "e-life", Domain: "life", Text: "qa-life-secret: atlas-gateway family itinerary", Subjects: []string{"atlas-gateway"}, Standing: true, Status: "active", Rank: 950},
		{ID: "e-life-space", Domain: "life", OriginSpace: "life", Text: "qa-life-space-secret: atlas-gateway private space travel plan", Subjects: []string{"atlas-gateway"}, Standing: true, Status: "active", Rank: 940},
		{ID: "e-health", Domain: "health", Text: "qa-health-secret: atlas-gateway annual checkup", Subjects: []string{"atlas-gateway"}, Standing: true, Status: "active", Rank: 950},
		{ID: "e-health-space", Domain: "health", OriginSpace: "health", Text: "qa-health-space-secret: atlas-gateway clinic lab note", Subjects: []string{"atlas-gateway"}, Standing: true, Status: "active", Rank: 940},
	}
	mixedRecall := wire.MemoryRecallResult{
		Items: []wire.MemoryRecallItem{
			{ID: "r-work", Text: "qa-work-recall: run targeted checks", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
			{ID: "r-life", Text: "qa-life-recall: prefer morning flights", Domain: wire.MemoryBriefDomainLife, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindPersonProfile},
			{ID: "r-health", Text: "qa-health-recall: schedule dental checkup", Domain: wire.MemoryBriefDomainHealth, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindEntityFact},
		},
		TotalBytes: 256,
	}
	originRecall := wire.MemoryRecallResult{
		Items: []wire.MemoryRecallItem{
			{ID: "r-work-2", Text: "qa-work-recall-2: verify build artifacts", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
			{ID: "r-life-space", Text: "qa-life-space-recall: private space restaurant note", Domain: wire.MemoryBriefDomainLife, OriginSpace: "life", Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindPersonProfile},
			{ID: "r-health-space", Text: "qa-health-space-recall: annual clinic follow-up", Domain: wire.MemoryBriefDomainHealth, OriginSpace: "health", Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindEntityFact},
		},
		TotalBytes: 256,
	}

	ext := &sceneRecordingExtensions{
		recallTestExtensions: &recallTestExtensions{
			reads: []extmgr.MemorySourceRead{{
				Extension: "qa-memory",
				Name:      "QA Memory",
				Pages:     []wire.MemoryEntriesResult{{Tagged: true, Entries: mixedEntries}},
			}},
			sceneReads: []extmgr.MemorySourceRead{{
				Extension:    "qa-memory",
				Name:         "QA Memory",
				SceneMatched: true,
				Pages:        []wire.MemoryEntriesResult{{Tagged: true, Entries: mixedEntries}},
			}},
			res: mixedRecall,
		},
	}

	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     &recallTestHub{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	svc.SetExtensions(ext)

	// 1. With unified recall OFF, legacy sceneBatch + Combine + InfoUse must seal Leaks 1, 2, and 3:
	//    no standing or entity/space context may leak domain-only life/health entries into work or side sessions.
	t.Setenv(memrecall.EnvMemoryRecall, "0")
	for _, sid := range []string{"qa-work", "qa-work-leader", "qa-side"} {
		got := svc.Context(ctx, assistant.ContextParams{
			MachineID: "qa-machine",
			SessionID: sid,
			Query:     "Review atlas-gateway checklist and schedule",
		}).Text
		if strings.Contains(got, "qa-life-secret") || strings.Contains(got, "qa-health-secret") {
			t.Fatalf("%s leaked domain-only life/health entry via legacy sceneBatch:\n%s", sid, got)
		}
	}
	// Standing context in owner_main and owner_leader must also block standing life/health entries.
	for _, sid := range []string{"qa-main", "qa-leader"} {
		got := svc.Context(ctx, assistant.ContextParams{
			MachineID: "qa-machine",
			SessionID: sid,
		}).Text
		if strings.Contains(got, "qa-life-secret") || strings.Contains(got, "qa-health-secret") {
			t.Fatalf("standing context for %s leaked domain-only life/health entry:\n%s", sid, got)
		}
	}
	// Legacy decisions_query(tag=...) must propagate caller_scene on MemorySceneReads,
	// block domain-only life/health entries (empty or non-empty origin_space) in work_space,
	// and positively allow them in owner_main and owner_leader.
	workTagIDs, _ := decodeDecisionsQueryResult(t, svc.Tool(ctx, assistant.ToolCall{
		Name:      "decisions_query",
		Arguments: json.RawMessage(`{"tag":"atlas-gateway"}`),
		MachineID: "qa-machine",
		SessionID: "qa-work",
	}))
	for _, blocked := range []string{"e-life", "e-life-space", "e-health", "e-health-space"} {
		if slices.Contains(workTagIDs, blocked) {
			t.Fatalf("work decisions_query(tag) leaked sensitive entry %q: %v", blocked, workTagIDs)
		}
	}
	for _, ownerSID := range []string{"qa-main", "qa-leader"} {
		ownerTagIDs, _ := decodeDecisionsQueryResult(t, svc.Tool(ctx, assistant.ToolCall{
			Name:      "decisions_query",
			Arguments: json.RawMessage(`{"tag":"atlas-gateway"}`),
			MachineID: "qa-machine",
			SessionID: ownerSID,
		}))
		for _, want := range []string{"e-life", "e-life-space", "e-health", "e-health-space"} {
			if !slices.Contains(ownerTagIDs, want) {
				t.Fatalf("%s decisions_query(tag) missing %q in %v", ownerSID, want, ownerTagIDs)
			}
		}
	}
	// owner_private_space (qa-life, qa-health) decisions_query(tag=...) must recall same-domain entries
	// with both empty and non-empty origin_space while isolating cross-domain entries.
	lifeTagIDs, _ := decodeDecisionsQueryResult(t, svc.Tool(ctx, assistant.ToolCall{
		Name:      "decisions_query",
		Arguments: json.RawMessage(`{"tag":"atlas-gateway"}`),
		MachineID: "qa-machine",
		SessionID: "qa-life",
	}))
	for _, want := range []string{"e-life", "e-life-space"} {
		if !slices.Contains(lifeTagIDs, want) {
			t.Fatalf("qa-life decisions_query(tag) missing %q in %v", want, lifeTagIDs)
		}
	}
	for _, blocked := range []string{"e-health", "e-health-space"} {
		if slices.Contains(lifeTagIDs, blocked) {
			t.Fatalf("qa-life decisions_query(tag) leaked %q in %v", blocked, lifeTagIDs)
		}
	}
	healthTagIDs, _ := decodeDecisionsQueryResult(t, svc.Tool(ctx, assistant.ToolCall{
		Name:      "decisions_query",
		Arguments: json.RawMessage(`{"tag":"atlas-gateway"}`),
		MachineID: "qa-machine",
		SessionID: "qa-health",
	}))
	for _, want := range []string{"e-health", "e-health-space"} {
		if !slices.Contains(healthTagIDs, want) {
			t.Fatalf("qa-health decisions_query(tag) missing %q in %v", want, healthTagIDs)
		}
	}
	for _, blocked := range []string{"e-life", "e-life-space"} {
		if slices.Contains(healthTagIDs, blocked) {
			t.Fatalf("qa-health decisions_query(tag) leaked %q in %v", blocked, healthTagIDs)
		}
	}

	// 2. With unified recall and active recall ON, run concurrent cross-scene reads (-race):
	//    owner_main and owner_leader recall life+health; life space recalls life only;
	//    health space recalls health only; work_space / work-leader / side chat isolate both.
	t.Setenv(memrecall.EnvMemoryRecall, "1")
	t.Setenv(memrecall.EnvMemoryActiveRecall, "1")
	ext.resetCalls()

	sessionExpect := []struct {
		sid        string
		wantScene  wire.MemoryCallerScene
		wantLife   bool
		wantHealth bool
	}{
		{sid: "qa-main", wantScene: wire.MemoryCallerSceneOwnerMain, wantLife: true, wantHealth: true},
		{sid: "qa-leader", wantScene: wire.MemoryCallerSceneOwnerLeader, wantLife: true, wantHealth: true},
		{sid: "qa-life", wantScene: wire.MemoryCallerSceneOwnerPrivateSpace, wantLife: true, wantHealth: false},
		{sid: "qa-health", wantScene: wire.MemoryCallerSceneOwnerPrivateSpace, wantLife: false, wantHealth: true},
		{sid: "qa-work", wantScene: wire.MemoryCallerSceneWorkSpace, wantLife: false, wantHealth: false},
		{sid: "qa-work-leader", wantScene: wire.MemoryCallerSceneWorkSpace, wantLife: false, wantHealth: false},
		{sid: "qa-side", wantScene: wire.MemoryCallerSceneWorkSpace, wantLife: false, wantHealth: false},
	}

	ext.handle = func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
		if strings.Contains(p.Query, "origin-space") {
			return originRecall, nil
		}
		return mixedRecall, nil
	}

	var wg sync.WaitGroup
	for _, tc := range sessionExpect {
		wg.Add(2)
		go func() {
			defer wg.Done()
			res := svc.Tool(ctx, assistant.ToolCall{
				Name:      "decisions_query",
				Arguments: json.RawMessage(`{"query":"atlas-gateway schedule"}`),
				MachineID: "qa-machine",
				SessionID: tc.sid,
			})
			ids, _ := decodeDecisionsQueryResult(t, res)
			hasLife := slices.Contains(ids, "r-life")
			hasHealth := slices.Contains(ids, "r-health")
			if hasLife != tc.wantLife || hasHealth != tc.wantHealth {
				t.Errorf("%s active recall (empty origin) ids=%v (life=%v health=%v), want (life=%v health=%v)",
					tc.sid, ids, hasLife, hasHealth, tc.wantLife, tc.wantHealth)
			}
		}()
		go func() {
			defer wg.Done()
			res := svc.Tool(ctx, assistant.ToolCall{
				Name:      "decisions_query",
				Arguments: json.RawMessage(`{"query":"atlas-gateway origin-space check"}`),
				MachineID: "qa-machine",
				SessionID: tc.sid,
			})
			ids, _ := decodeDecisionsQueryResult(t, res)
			hasLife := slices.Contains(ids, "r-life-space")
			hasHealth := slices.Contains(ids, "r-health-space")
			if hasLife != tc.wantLife || hasHealth != tc.wantHealth {
				t.Errorf("%s active recall (non-empty origin) ids=%v (life=%v health=%v), want (life=%v health=%v)",
					tc.sid, ids, hasLife, hasHealth, tc.wantLife, tc.wantHealth)
			}
		}()
	}
	wg.Wait()

	// Every recorded MemoryRecall and MemorySceneReads call must carry a valid non-empty caller_scene.
	recallCalls := ext.snapshotCalls()
	if len(recallCalls) < len(sessionExpect) {
		t.Fatalf("expected at least %d recall calls, got %d", len(sessionExpect), len(recallCalls))
	}
	bySession := make(map[string]wire.MemoryCallerScene, len(recallCalls))
	for _, c := range recallCalls {
		if !c.CallerScene.Valid() {
			t.Fatalf("memory.recall sent invalid/empty caller_scene: %+v", c)
		}
		bySession[string(c.SessionID)] = c.CallerScene
	}
	for _, tc := range sessionExpect {
		if got := bySession[tc.sid]; got != tc.wantScene {
			t.Fatalf("session %s sent caller_scene=%q, want %q", tc.sid, got, tc.wantScene)
		}
	}
	for i, sp := range ext.snapshotSceneParams() {
		if !sp.CallerScene.Valid() {
			t.Fatalf("memory.entries scene read %d sent invalid/empty caller_scene: %+v", i, sp)
		}
	}
}
