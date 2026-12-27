package memrecall_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
)

func TestCallerScenePropagationAcrossAllRecallPaths(t *testing.T) {
	mixedItems := []wire.MemoryRecallItem{
		{ID: "work-1", Text: "Use targeted verification queue.", DoInstead: "Use targeted verification queue.", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
		{ID: "life-1", Text: "Prefer window seat for family trips.", DoInstead: "Prefer window seat.", Domain: wire.MemoryBriefDomainLife, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindPersonProfile},
		{ID: "health-1", Text: "Annual dental checkup is in May.", DoInstead: "Annual dental checkup is in May.", Domain: wire.MemoryBriefDomainHealth, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindEntityFact},
	}

	cases := []struct {
		name        string
		own         memrecall.SpaceOwnership
		projects    []string
		wantScene   wire.MemoryCallerScene
		wantTiers   []string
		wantPrivate bool
		wantLife    bool
		wantHealth  bool
	}{
		{
			name:        "owner_main allows life and health",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main"),
			wantScene:   wire.MemoryCallerSceneOwnerMain,
			wantPrivate: true,
			wantLife:    true,
			wantHealth:  true,
		},
		{
			name:        "owner_leader with bound project allows life and health",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"),
			projects:    []string{"platform-core"},
			wantScene:   wire.MemoryCallerSceneOwnerLeader,
			wantPrivate: true,
			wantLife:    true,
			wantHealth:  true,
		},
		{
			name:        "owner_private_space life allows life and blocks health",
			own:         memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true),
			wantScene:   wire.MemoryCallerSceneOwnerPrivateSpace,
			wantPrivate: true,
			wantLife:    true,
			wantHealth:  false,
		},
		{
			name:        "owner_private_space health allows health and blocks life",
			own:         memrecall.NewSpaceOwnership("health", "health").WithOwnerPersonal(true).WithSpaceKnown(true),
			wantScene:   wire.MemoryCallerSceneOwnerPrivateSpace,
			wantPrivate: true,
			wantLife:    false,
			wantHealth:  true,
		},
		{
			name:        "work_space isolates life and health",
			own:         memrecall.NewSpaceOwnership("team-ops", "work").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"),
			wantScene:   wire.MemoryCallerSceneWorkSpace,
			wantPrivate: false,
			wantLife:    false,
			wantHealth:  false,
		},
		{
			name:        "dev_agent_handoff isolates life and health",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("worker"),
			wantScene:   wire.MemoryCallerSceneDevAgentHandoff,
			wantPrivate: false,
			wantLife:    false,
			wantHealth:  false,
		},
		{
			name:        "outward isolates life and health",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main").WithOutward(true),
			wantScene:   wire.MemoryCallerSceneOutward,
			wantPrivate: false,
			wantLife:    false,
			wantHealth:  false,
		},
		{
			name:        "lockscreen_push isolates life and health",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithCallerScene(wire.MemoryCallerSceneLockscreenPush),
			wantScene:   wire.MemoryCallerSceneLockscreenPush,
			wantPrivate: false,
			wantLife:    false,
			wantHealth:  false,
		},
		{
			name:        "third_party_ext without grants isolates life and health",
			own:         memrecall.NewSpaceOwnership("", "").WithCallerScene(wire.MemoryCallerSceneThirdPartyExt),
			wantScene:   wire.MemoryCallerSceneThirdPartyExt,
			wantPrivate: false,
			wantLife:    false,
			wantHealth:  false,
		},
		{
			name:        "third_party_ext with life grant allows only life",
			own:         memrecall.NewSpaceOwnership("", "").WithCallerScene(wire.MemoryCallerSceneThirdPartyExt).WithAuthorizedTiers([]string{"life"}),
			wantScene:   wire.MemoryCallerSceneThirdPartyExt,
			wantTiers:   []string{"life"},
			wantPrivate: false,
			wantLife:    true,
			wantHealth:  false,
		},
		{
			name:        "third_party_ext with health grant allows only health",
			own:         memrecall.NewSpaceOwnership("", "").WithCallerScene(wire.MemoryCallerSceneThirdPartyExt).WithAuthorizedTiers([]string{"health"}),
			wantScene:   wire.MemoryCallerSceneThirdPartyExt,
			wantTiers:   []string{"health"},
			wantPrivate: false,
			wantLife:    false,
			wantHealth:  true,
		},
		{
			name:        "unknown caller_scene fails closed to work_space",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main").WithCallerScene("future_unknown"),
			wantScene:   wire.MemoryCallerSceneWorkSpace,
			wantPrivate: false,
			wantLife:    false,
			wantHealth:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 1. Unified recall
			uCaller := &fakeRecallCaller{
				handle: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
					return wire.MemoryRecallResult{Items: mixedItems, TotalBytes: 256}, nil
				},
			}
			uIn := memrecall.NewUnifiedRecallInput(true, wire.MemoryBriefSessionID("u-"+tc.name), "Review checklist and upcoming travel", tc.own).
				WithProjects(tc.projects)
			uOut := memrecall.ExecuteUnifiedRecall(t.Context(), uCaller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), uIn, nil, nil)
			uCalls := uCaller.snapshot()
			if len(uCalls) != 1 {
				t.Fatalf("unified calls = %d, want 1", len(uCalls))
			}
			if uCalls[0].CallerScene != tc.wantScene || !slices.Equal(uCalls[0].AuthorizedTiers, tc.wantTiers) || uCalls[0].IsOwnerPrivateSpace != tc.wantPrivate {
				t.Fatalf("unified params = (scene=%q tiers=%v priv=%v), want (%q %v %v)",
					uCalls[0].CallerScene, uCalls[0].AuthorizedTiers, uCalls[0].IsOwnerPrivateSpace, tc.wantScene, tc.wantTiers, tc.wantPrivate)
			}
			hasLife := slices.Contains(uOut.ItemIDs(), wire.MemoryRecallItemID("life-1"))
			hasHealth := slices.Contains(uOut.ItemIDs(), wire.MemoryRecallItemID("health-1"))
			if hasLife != tc.wantLife || hasHealth != tc.wantHealth {
				t.Fatalf("unified item filter = (life=%v health=%v), want (%v %v); ids=%v", hasLife, hasHealth, tc.wantLife, tc.wantHealth, uOut.ItemIDs())
			}

			// 2. Tool-error recall
			tCaller := &fakeRecallCaller{
				handle: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
					return wire.MemoryRecallResult{Items: []wire.MemoryRecallItem{mixedItems[1], mixedItems[2], mixedItems[0]}, TotalBytes: 256}, nil
				},
			}
			tIn := memrecall.NewToolErrorInput(true, wire.MemoryBriefSessionID("t-"+tc.name), "cli:git", "exit_status_1", tc.own).
				WithProjects(tc.projects)
			tReply := memrecall.ExecuteToolErrorRecall(t.Context(), tCaller, memrecall.NewTurnRecallLedger(8), tIn)
			tCalls := tCaller.snapshot()
			if len(tCalls) != 1 {
				t.Fatalf("tool_error calls = %d, want 1", len(tCalls))
			}
			if tCalls[0].CallerScene != tc.wantScene || !slices.Equal(tCalls[0].AuthorizedTiers, tc.wantTiers) || tCalls[0].IsOwnerPrivateSpace != tc.wantPrivate {
				t.Fatalf("tool_error params = (scene=%q tiers=%v priv=%v), want (%q %v %v)",
					tCalls[0].CallerScene, tCalls[0].AuthorizedTiers, tCalls[0].IsOwnerPrivateSpace, tc.wantScene, tc.wantTiers, tc.wantPrivate)
			}
			if !tc.wantLife && tReply.ItemID == "life-1" {
				t.Fatalf("tool_error leaked life-1 for %s", tc.name)
			}
			if !tc.wantHealth && tReply.ItemID == "health-1" {
				t.Fatalf("tool_error leaked health-1 for %s", tc.name)
			}

			// 3. Active recall (for scenes permitted to initiate active queries)
			if tc.wantScene == wire.MemoryCallerSceneOutward {
				return
			}
			aCaller := &fakeRecallCaller{
				handle: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
					return wire.MemoryRecallResult{Items: mixedItems, TotalBytes: 256}, nil
				},
			}
			aIn := memrecall.NewActiveRecallInput(true, wire.MemoryBriefSessionID("a-"+tc.name), "checklist", tc.own).
				WithProjects(tc.projects)
			aOut := memrecall.ExecuteActiveRecall(t.Context(), aCaller, memrecall.NewTurnRecallLedger(8), aIn, nil, nil)
			aCalls := aCaller.snapshot()
			if len(aCalls) != 1 {
				t.Fatalf("active calls = %d, want 1", len(aCalls))
			}
			if aCalls[0].CallerScene != tc.wantScene || !slices.Equal(aCalls[0].AuthorizedTiers, tc.wantTiers) || aCalls[0].IsOwnerPrivateSpace != tc.wantPrivate {
				t.Fatalf("active params = (scene=%q tiers=%v priv=%v), want (%q %v %v)",
					aCalls[0].CallerScene, aCalls[0].AuthorizedTiers, aCalls[0].IsOwnerPrivateSpace, tc.wantScene, tc.wantTiers, tc.wantPrivate)
			}
			var aIDs []string
			for _, it := range aOut.Items() {
				aIDs = append(aIDs, it.ID())
			}
			if slices.Contains(aIDs, "life-1") != tc.wantLife || slices.Contains(aIDs, "health-1") != tc.wantHealth {
				t.Fatalf("active item filter = %v, want life=%v health=%v", aIDs, tc.wantLife, tc.wantHealth)
			}
		})
	}
}

func TestConcurrentRecallSceneIsolationRace(t *testing.T) {
	mixed := []wire.MemoryRecallItem{
		{ID: "work-item", Text: "Shared work checklist.", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
		{ID: "life-item", Text: "Owner life preference.", Domain: wire.MemoryBriefDomainLife, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindPersonProfile},
		{ID: "health-item", Text: "Owner health summary.", Domain: wire.MemoryBriefDomainHealth, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindEntityFact},
	}
	caller := &fakeRecallCaller{
		handle: func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			if !p.CallerScene.Valid() {
				t.Errorf("invalid caller_scene on wire: %q", p.CallerScene)
			}
			return wire.MemoryRecallResult{Items: mixed, TotalBytes: 256}, nil
		},
	}
	ledger := memrecall.NewTurnRecallLedger(32)
	ownerLeader := memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader")
	workSpace := memrecall.NewSpaceOwnership("team-ops", "work").WithOwnerPersonal(true).WithSpaceKnown(true)
	handoff := memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("worker")

	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(3)
		go func(idx int) {
			defer wg.Done()
			out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(),
				memrecall.NewUnifiedRecallInput(true, wire.MemoryBriefSessionID("leader-"+string(rune('a'+idx%10))), "Check schedule", ownerLeader), nil, nil)
			if !slices.Contains(out.ItemIDs(), wire.MemoryRecallItemID("life-item")) || !slices.Contains(out.ItemIDs(), wire.MemoryRecallItemID("health-item")) {
				t.Errorf("owner_leader missing life/health: %v", out.ItemIDs())
			}
		}(i)
		go func(idx int) {
			defer wg.Done()
			out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(),
				memrecall.NewUnifiedRecallInput(true, wire.MemoryBriefSessionID("work-"+string(rune('a'+idx%10))), "Check schedule", workSpace), nil, nil)
			if slices.Contains(out.ItemIDs(), wire.MemoryRecallItemID("life-item")) || slices.Contains(out.ItemIDs(), wire.MemoryRecallItemID("health-item")) {
				t.Errorf("work_space leaked sensitive items: %v", out.ItemIDs())
			}
		}(i)
		go func(idx int) {
			defer wg.Done()
			out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(),
				memrecall.NewUnifiedRecallInput(true, wire.MemoryBriefSessionID("handoff-"+string(rune('a'+idx%10))), "Check schedule", handoff), nil, nil)
			if slices.Contains(out.ItemIDs(), wire.MemoryRecallItemID("life-item")) || slices.Contains(out.ItemIDs(), wire.MemoryRecallItemID("health-item")) {
				t.Errorf("dev_agent_handoff leaked sensitive items: %v", out.ItemIDs())
			}
		}(i)
	}
	wg.Wait()
}
