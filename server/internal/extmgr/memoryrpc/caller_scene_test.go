package memoryrpc

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPrepareSceneAndRecallParamsFailClosedCallerScene(t *testing.T) {
	allScenes := []wire.MemoryCallerScene{
		wire.MemoryCallerSceneOwnerMain,
		wire.MemoryCallerSceneOwnerLeader,
		wire.MemoryCallerSceneOwnerPrivateSpace,
		wire.MemoryCallerSceneWorkSpace,
		wire.MemoryCallerSceneDevAgentHandoff,
		wire.MemoryCallerSceneOutward,
		wire.MemoryCallerSceneLockscreenPush,
		wire.MemoryCallerSceneThirdPartyExt,
	}

	var wg sync.WaitGroup
	for _, sc := range allScenes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sp := wire.MemoryEntriesParams{
				Query:           "milestone",
				CallerScene:     sc,
				AuthorizedTiers: []string{" LIFE ", "health", "invalid", "life"},
			}
			PrepareSceneParams(&sp, "memory")
			if sp.Contribution != "memory" || sp.CallerScene != sc {
				t.Errorf("PrepareSceneParams(%q) = %+v", sc, sp)
			}
			if sc == wire.MemoryCallerSceneThirdPartyExt {
				if !slices.Equal(sp.AuthorizedTiers, []string{"life", "health"}) {
					t.Errorf("PrepareSceneParams(third_party_ext) tiers = %v", sp.AuthorizedTiers)
				}
			} else if len(sp.AuthorizedTiers) != 0 {
				t.Errorf("PrepareSceneParams(%q) leaked tiers = %v", sc, sp.AuthorizedTiers)
			}

			rp := wire.MemoryRecallParams{
				Trigger:         wire.MemoryRecallTriggerTurnOpen,
				CallerScene:     sc,
				AuthorizedTiers: []string{"health", "life"},
			}
			if err := ValidateRecallParams(rp); err != nil {
				t.Errorf("ValidateRecallParams(%q) unexpected err: %v", sc, err)
			}
			PrepareRecallParams(&rp, "memory", context.Background(), 200*time.Millisecond)
			if rp.Contribution != "memory" || rp.CallerScene != sc {
				t.Errorf("PrepareRecallParams(%q) = %+v", sc, rp)
			}
			if sc == wire.MemoryCallerSceneThirdPartyExt {
				if !slices.Equal(rp.AuthorizedTiers, []string{"health", "life"}) {
					t.Errorf("PrepareRecallParams(third_party_ext) tiers = %v", rp.AuthorizedTiers)
				}
			} else if len(rp.AuthorizedTiers) != 0 {
				t.Errorf("PrepareRecallParams(%q) leaked tiers = %v", sc, rp.AuthorizedTiers)
			}
		}()
	}
	wg.Wait()

	// Empty and unrecognized caller_scene always fail closed to work_space (never empty) and drop authorized_tiers.
	for _, raw := range []wire.MemoryCallerScene{"", "   ", "unknown_future_scene"} {
		sp := wire.MemoryEntriesParams{CallerScene: raw, AuthorizedTiers: []string{"life"}}
		PrepareSceneParams(&sp, "memory")
		if sp.CallerScene != wire.MemoryCallerSceneWorkSpace || len(sp.AuthorizedTiers) != 0 {
			t.Fatalf("PrepareSceneParams(%q) = %+v, want work_space with empty tiers", raw, sp)
		}
		rp := wire.MemoryRecallParams{Trigger: wire.MemoryRecallTriggerTurnOpen, CallerScene: raw, AuthorizedTiers: []string{"health"}}
		PrepareRecallParams(&rp, "memory", context.Background(), 200*time.Millisecond)
		if rp.CallerScene != wire.MemoryCallerSceneWorkSpace || len(rp.AuthorizedTiers) != 0 {
			t.Fatalf("PrepareRecallParams(%q) = %+v, want work_space with empty tiers", raw, rp)
		}
	}

	// ValidateRecallParams rejects oversized caller_scene and >8 authorized_tiers.
	if err := ValidateRecallParams(wire.MemoryRecallParams{
		Trigger:         wire.MemoryRecallTriggerTurnOpen,
		CallerScene:     wire.MemoryCallerSceneThirdPartyExt,
		AuthorizedTiers: []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"},
	}); err == nil {
		t.Fatal("ValidateRecallParams accepted >8 authorized_tiers")
	}
	if err := ValidateRecallParams(wire.MemoryRecallParams{
		Trigger:     wire.MemoryRecallTriggerTurnOpen,
		CallerScene: wire.MemoryCallerScene("xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"),
	}); err == nil {
		t.Fatal("ValidateRecallParams accepted >64-byte caller_scene")
	}
}
