package uiplacementsadapt

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

type rawTestLayout struct {
	Owner     assistantwire.UIPlacementOwnerRef `json:"owner"`
	Revision  assistantwire.UIPlacementRevision `json:"revision"`
	Baseline  []rawTestBucket                   `json:"baseline"`
	Overrides []rawTestBucket                   `json:"overrides"`
}

type rawTestBucket struct {
	Scope           assistantwire.UIPlacementScope    `json:"scope"`
	RegionID        assistantwire.UIPlacementRegionID `json:"region_id"`
	Entries         []assistantwire.UIPlacementEntry  `json:"entries,omitempty"`
	Order           []assistantwire.UIPlacementID     `json:"order,omitempty"`
	StatusPositions []int                             `json:"composer_status_positions,omitempty"`
}

type staticReleasedSource map[assistantwire.UIPlacementHost][]assistantwire.UIPlacementResolvedBucket

func (s staticReleasedSource) ReleasedForHost(host assistantwire.UIPlacementHost) []assistantwire.UIPlacementResolvedBucket {
	src := s[host]
	out := make([]assistantwire.UIPlacementResolvedBucket, len(src))
	for i, b := range src {
		b.Entries = slices.Clone(b.Entries)
		out[i] = b
	}
	return out
}

func (s staticReleasedSource) OrderGroups() map[assistantwire.UIPlacementRegionID][][]assistantwire.UIPlacementID {
	return nil
}

type emptyPlanCatalogSource struct{}

func (emptyPlanCatalogSource) PresetGlobalTargets(assistantwire.UIPlacementPresetID) []assistantwire.UIPlacementTarget {
	return nil
}
func (emptyPlanCatalogSource) ProtectedEntries() []assistantwire.UIPlacementTarget        { return nil }
func (emptyPlanCatalogSource) VisibilityLockedEntries() []assistantwire.UIPlacementTarget { return nil }
func (emptyPlanCatalogSource) LegacyFoldTarget() *assistantwire.UIPlacementTarget         { return nil }

func composerAndBotsTestFixture() (assistantwire.UIPlacementOwnerRef, assistantwire.UIPlacementRecommendation, staticReleasedSource) {
	owner := assistantwire.UIPlacementOwnerRef{
		Kind:      assistantwire.UIPlacementOwnerKindHubPublic,
		HubScope:  "example-hub",
		ManagerID: "carrier",
	}
	webBind := &assistantwire.UIPlacementBinding{Hosts: []string{"web"}}
	androidBind := &assistantwire.UIPlacementBinding{Hosts: []string{"android"}}

	rec := assistantwire.UIPlacementRecommendation{
		Digest: "rec-composer-bots-v1",
		Baseline: ComposerBaseline([]assistantwire.UIPlacementBucket{
			{
				Scope:    "global",
				RegionID: composerStatus,
				Entries: []assistantwire.UIPlacementEntry{
					{ID: "core/composer.status-source", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "bottom-bar", Variant: "label"},
					{ID: "core/composer.status-workspace", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "bottom-bar", Variant: "workspace-branch"},
					{ID: "core/composer.status-quota", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "bottom-bar", Variant: "summary"},
				},
			},
			{
				Scope:    "global",
				RegionID: composerActions,
				Entries: []assistantwire.UIPlacementEntry{
					{ID: "core/composer.open-attachments", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: composerLeftSlot},
					{ID: "core/composer.permission-mode", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: composerLeftSlot},
					{ID: "core/composer.model", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: composerRightSlot},
					{ID: "core/composer.voice", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityMore, Slot: composerRightSlot},
				},
			},
			{
				Scope:    "global",
				RegionID: "core/conversation.header",
				Entries: []assistantwire.UIPlacementEntry{
					{ID: "core/conversation.tasks", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned},
					{ID: "core/conversation.files", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned},
					{ID: "core/conversation.search", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityMore},
					{ID: "core/conversation.new-chat", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned},
				},
			},
			{
				Scope:    "global",
				RegionID: agentsDirectoryRegion,
				Entries: []assistantwire.UIPlacementEntry{
					{ID: "core/agents.directory-filters", Binding: androidBind, Visibility: assistantwire.UIPlacementVisibilityPinned},
					{ID: "core/agents.directory-sort", Binding: androidBind, Visibility: assistantwire.UIPlacementVisibilityMore},
					{ID: agentsBotsEntry, Binding: androidBind, Visibility: assistantwire.UIPlacementVisibilityHidden},
				},
			},
		}),
		EntryChoices: []assistantwire.UIPlacementEntryChoices{
			{Scope: "global", RegionID: composerActions, ID: "core/composer.status-source", Slots: []assistantwire.UIPlacementSlotID{"bottom-bar", "more-menu"}, Variants: []assistantwire.UIPlacementEntryVariantID{"label", "icon"}},
			{Scope: "global", RegionID: composerActions, ID: "core/composer.status-workspace", Slots: []assistantwire.UIPlacementSlotID{"bottom-bar", "more-menu"}, Variants: []assistantwire.UIPlacementEntryVariantID{"workspace-branch", "compact"}},
			{Scope: "global", RegionID: composerActions, ID: "core/composer.status-quota", Slots: []assistantwire.UIPlacementSlotID{"bottom-bar", "more-menu"}, Variants: []assistantwire.UIPlacementEntryVariantID{"summary", "percent"}},
			{Scope: "global", RegionID: composerActions, ID: "core/composer.open-attachments", Slots: []assistantwire.UIPlacementSlotID{composerLeftSlot, composerRightSlot, "more-menu"}},
			{Scope: "global", RegionID: composerActions, ID: "core/composer.permission-mode", Slots: []assistantwire.UIPlacementSlotID{composerLeftSlot, composerRightSlot, "more-menu"}},
			{Scope: "global", RegionID: composerActions, ID: "core/composer.model", Slots: []assistantwire.UIPlacementSlotID{composerLeftSlot, composerRightSlot, "more-menu"}},
			{Scope: "global", RegionID: composerActions, ID: "core/composer.voice", Slots: []assistantwire.UIPlacementSlotID{composerLeftSlot, composerRightSlot, "more-menu"}},
		},
		Presets: []assistantwire.UIPlacementPreset{
			{
				ID: "hide_status_and_bots",
				Overrides: []assistantwire.UIPlacementBucket{
					{
						Scope:    "global",
						RegionID: composerActions,
						Entries: []assistantwire.UIPlacementEntry{
							{ID: "core/composer.status-quota", Visibility: assistantwire.UIPlacementVisibilityHidden},
						},
					},
					{
						Scope:    "global",
						RegionID: agentsDirectoryRegion,
						Entries: []assistantwire.UIPlacementEntry{
							{ID: agentsBotsEntry, Visibility: assistantwire.UIPlacementVisibilityHidden},
						},
					},
				},
			},
			{
				ID: "pin_bots",
				Overrides: []assistantwire.UIPlacementBucket{
					{
						Scope:    "global",
						RegionID: agentsDirectoryRegion,
						Entries: []assistantwire.UIPlacementEntry{
							{ID: agentsBotsEntry, Visibility: assistantwire.UIPlacementVisibilityPinned},
						},
					},
				},
			},
		},
	}

	makeWebReleased := func(scope assistantwire.UIPlacementScope) []assistantwire.UIPlacementResolvedBucket {
		return []assistantwire.UIPlacementResolvedBucket{
			{
				Scope:     scope,
				RegionID:  composerStatus,
				CountRule: assistantwire.UIPlacementCountRuleOverflow,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: "core/composer.status-source", Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "bottom-bar", Variant: "label", Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: "core/composer.status-workspace", Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "bottom-bar", Variant: "workspace-branch", Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: "core/composer.status-quota", Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "bottom-bar", Variant: "summary", Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
			{
				Scope:     scope,
				RegionID:  composerActions,
				CountRule: assistantwire.UIPlacementCountRuleOverflow,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: "core/composer.open-attachments", Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: composerLeftSlot, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: "core/composer.permission-mode", Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: composerLeftSlot, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: "core/composer.model", Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: composerRightSlot, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: "core/composer.voice", Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: composerRightSlot, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
			{
				Scope:     scope,
				RegionID:  "core/conversation.header",
				CountRule: assistantwire.UIPlacementCountRuleOverflow,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: "core/conversation.tasks", Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: "core/conversation.files", Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: "core/conversation.search", Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: "core/conversation.new-chat", Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
		}
	}
	makeAndroidReleased := func(scope assistantwire.UIPlacementScope) []assistantwire.UIPlacementResolvedBucket {
		return []assistantwire.UIPlacementResolvedBucket{
			{
				Scope:     scope,
				RegionID:  agentsDirectoryRegion,
				CountRule: assistantwire.UIPlacementCountRuleOverflow,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: "core/agents.directory-filters", Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: "core/agents.directory-sort", Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: agentsBotsEntry, Visibility: assistantwire.UIPlacementVisibilityHidden, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
		}
	}

	released := staticReleasedSource{
		assistantwire.UIPlacementHostWeb:     slices.Concat(makeWebReleased("web:compact"), makeWebReleased("web:regular")),
		assistantwire.UIPlacementHostAndroid: slices.Concat(makeAndroidReleased("android:compact"), makeAndroidReleased("android:regular")),
	}
	return owner, rec, released
}

type testTB interface {
	Helper()
	Fatalf(string, ...any)
}

func readResolvedWithBots(t testTB, rec Record, recommendation assistantwire.UIPlacementRecommendation, host assistantwire.UIPlacementHost, released ReleasedSource) assistantwire.UIPlacementState {
	t.Helper()
	state, err := ReadResolved(rec, recommendation, host, released)
	if err != nil {
		t.Fatalf("ReadResolved(%s): %v", host, err)
	}
	if rec.BotsListed && host == assistantwire.UIPlacementHostAndroid {
		row, _, err := decodeRow(rec)
		if err != nil {
			t.Fatalf("decodeRow: %v", err)
		}
		for _, scope := range []assistantwire.UIPlacementScope{"android:compact", "android:regular"} {
			if !botsChosenInStored(row.Value(), scope) {
				applyTransientBotsDefault(state.Resolved, scope)
			}
		}
	}
	return state
}

func findResolvedEntryForPlan(buckets []assistantwire.UIPlacementResolvedBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID, id assistantwire.UIPlacementID) (assistantwire.UIPlacementResolvedEntry, bool) {
	for _, b := range buckets {
		if b.Scope == scope && b.RegionID == region && b.Mount == "" {
			for _, e := range b.Entries {
				if e.ID == id {
					return e, true
				}
			}
		}
	}
	if region == composerActions {
		for _, b := range buckets {
			if b.Scope == scope && b.RegionID == composerStatus && b.Mount == "" {
				for _, e := range b.Entries {
					if e.ID == id {
						return e, true
					}
				}
			}
		}
	}
	return assistantwire.UIPlacementResolvedEntry{}, false
}

func activeOrderInResolved(buckets []assistantwire.UIPlacementResolvedBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID) []assistantwire.UIPlacementID {
	var out []assistantwire.UIPlacementID
	for _, b := range buckets {
		if b.Scope == scope && b.RegionID == region && b.Mount == "" {
			for _, e := range b.Entries {
				if e.Source != assistantwire.UIPlacementResolvedSourceReleased {
					out = append(out, e.ID)
				}
			}
			break
		}
	}
	return out
}

func assertComposerBucketSplitRule(t testTB, resolved []assistantwire.UIPlacementResolvedBucket, scope assistantwire.UIPlacementScope) {
	t.Helper()
	var actionsBucket, statusBucket *assistantwire.UIPlacementResolvedBucket
	for i := range resolved {
		b := &resolved[i]
		if b.Scope != scope || b.Mount != "" {
			continue
		}
		if b.RegionID == composerActions {
			actionsBucket = b
		}
		if b.RegionID == composerStatus {
			statusBucket = b
		}
	}
	if actionsBucket == nil {
		return
	}
	statusIDs := map[assistantwire.UIPlacementID]bool{
		"core/composer.status-source":    true,
		"core/composer.status-workspace": true,
		"core/composer.status-quota":     true,
	}
	seen := make(map[assistantwire.UIPlacementID]bool)
	activeStatusCount := 0
	for _, e := range actionsBucket.Entries {
		if seen[e.ID] {
			t.Fatalf("duplicate entry %s in %s %s", e.ID, scope, composerActions)
		}
		seen[e.ID] = true
		if statusIDs[e.ID] && e.Source != assistantwire.UIPlacementResolvedSourceReleased {
			activeStatusCount++
		}
	}
	if statusBucket != nil {
		for _, e := range statusBucket.Entries {
			if seen[e.ID] {
				t.Fatalf("duplicate entry %s across %s and %s in %s", e.ID, composerActions, composerStatus, scope)
			}
			seen[e.ID] = true
			if e.Source != assistantwire.UIPlacementResolvedSourceReleased {
				t.Fatalf("separate %s bucket in %s contains active entry %+v", composerStatus, scope, e)
			}
		}
		if activeStatusCount > 0 {
			t.Fatalf("separate %s bucket present while %d status entries are active in %s", composerStatus, activeStatusCount, scope)
		}
	} else {
		if activeStatusCount == 0 {
			t.Fatalf("merged %s bucket without %s while zero status entries are active in %s", composerActions, composerStatus, scope)
		}
	}
}

func TestPlanComposerStatusBarNormalizationAndOrdering(t *testing.T) {
	owner, rec, released := composerAndBotsTestFixture()
	webBind := &assistantwire.UIPlacementBinding{Hosts: []string{"web"}}

	t.Run("zero_status_adopted_reads_current_from_separate_status_bar_and_merges_on_apply", func(t *testing.T) {
		raw, err := json.Marshal(assistantwire.UIPlacementLayout{
			Owner:    owner,
			Revision: "r0",
		})
		if err != nil {
			t.Fatal(err)
		}
		record := Record{Stored: raw, EntryPresentation: true, ComposerSlots: true}
		before := readResolvedWithBots(t, record, rec, assistantwire.UIPlacementHostWeb, released)
		assertComposerBucketSplitRule(t, before.Resolved, "web:regular")

		// Recommendation matches released for all three status-bar entries: zero spurious changes for status-bar entries.
		recPlan, rej, err := Plan(record, rec, released, emptyPlanCatalogSource{}, "web:regular", assistantwire.UIPlacementPlanSource{
			Kind: assistantwire.UIPlacementPlanSourceKindRecommendation,
		})
		if err != nil || rej != nil {
			t.Fatalf("Plan(recommendation): err=%v rej=%+v", err, rej)
		}
		for _, ch := range recPlan.Changes {
			if ch.RegionID == composerActions && (ch.ID == "core/composer.status-source" || ch.ID == "core/composer.status-workspace" || ch.ID == "core/composer.status-quota") {
				t.Fatalf("unexpected spurious change for status entry matching released: %+v", ch)
			}
		}

		// Preset hiding status-quota must report current.visibility=pinned from ReadResolved's status-bar bucket.
		presetPlan, rej, err := Plan(record, rec, released, emptyPlanCatalogSource{}, "web:regular", assistantwire.UIPlacementPlanSource{
			Kind:     assistantwire.UIPlacementPlanSourceKindPreset,
			PresetID: "hide_status_and_bots",
		})
		if err != nil || rej != nil {
			t.Fatalf("Plan(preset): err=%v rej=%+v", err, rej)
		}
		if len(presetPlan.Changes) != 1 || presetPlan.Changes[0].ID != "core/composer.status-quota" {
			t.Fatalf("preset changes = %+v, want single change for status-quota", presetPlan.Changes)
		}
		ch := presetPlan.Changes[0]
		if ch.Current == nil || ch.Current.Visibility != assistantwire.UIPlacementVisibilityPinned || ch.Target.Visibility != assistantwire.UIPlacementVisibilityHidden {
			t.Fatalf("status-quota change = %+v, want current=pinned target=hidden", ch)
		}

		applied, err := ApplyPlan(record, rec, released, emptyPlanCatalogSource{}, assistantwire.UIPlacementPatch{
			Owner:    owner,
			Revision: "r0",
			Operations: []assistantwire.UIPlacementOp{{
				Op:         assistantwire.UIPlacementOpApplyPlan,
				Revision:   "r0",
				PlanDigest: presetPlan.PlanDigest,
				Scope:      "web:regular",
				Source:     &presetPlan.Source,
				Selected:   []string{ch.Key},
			}},
		}, "r1")
		if err != nil || applied.Rejection != nil {
			t.Fatalf("ApplyPlan: err=%v rej=%+v", err, applied.Rejection)
		}
		after := readResolvedWithBots(t, Record{Stored: applied.Stored, EntryPresentation: true, ComposerSlots: true}, rec, assistantwire.UIPlacementHostWeb, released)
		assertComposerBucketSplitRule(t, after.Resolved, "web:regular")
		gotQuota, ok := findResolvedEntryForPlan(after.Resolved, "web:regular", composerActions, "core/composer.status-quota")
		if !ok || gotQuota.Visibility != assistantwire.UIPlacementVisibilityHidden || gotQuota.Source != assistantwire.UIPlacementResolvedSourceOverride {
			t.Fatalf("post-apply status-quota = %+v (ok=%v), want hidden/override", gotQuota, ok)
		}
		// Unadopted siblings stay released inside the merged core/composer.actions bucket.
		gotSource, ok := findResolvedEntryForPlan(after.Resolved, "web:regular", composerActions, "core/composer.status-source")
		if !ok || gotSource.Visibility != assistantwire.UIPlacementVisibilityPinned || gotSource.Source != assistantwire.UIPlacementResolvedSourceReleased {
			t.Fatalf("post-apply status-source = %+v (ok=%v), want pinned/released", gotSource, ok)
		}
	})

	t.Run("partial_status_adopted_at_narrower_scope_uses_arranged_resolved_order", func(t *testing.T) {
		// Global adopted actions; web:regular adopted status-source later without StatusPositions.
		// ReadResolved arranges active status-source before active actions via arrangeResolvedComposer.
		raw, err := json.Marshal(assistantwire.UIPlacementLayout{
			Owner:    owner,
			Revision: "r0",
			Baseline: []assistantwire.UIPlacementBucket{
				{
					Scope:    "global",
					RegionID: composerActions,
					Entries: []assistantwire.UIPlacementEntry{
						{ID: "core/composer.model", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: composerRightSlot},
						{ID: "core/composer.voice", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityMore, Slot: composerRightSlot},
					},
				},
				{
					Scope:    "web:regular",
					RegionID: composerStatus,
					Entries: []assistantwire.UIPlacementEntry{
						{ID: "core/composer.status-source", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "bottom-bar", Variant: "label"},
					},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		record := Record{Stored: raw, EntryPresentation: true, ComposerSlots: true}
		before := readResolvedWithBots(t, record, rec, assistantwire.UIPlacementHostWeb, released)
		assertComposerBucketSplitRule(t, before.Resolved, "web:regular")
		wantActive := []assistantwire.UIPlacementID{"core/composer.status-source", "core/composer.model", "core/composer.voice"}
		if got := activeOrderInResolved(before.Resolved, "web:regular", composerActions); !slices.Equal(got, wantActive) {
			t.Fatalf("before resolved active order = %v, want %v", got, wantActive)
		}

		// Recommendation matches arranged order: plan must NOT emit a phantom order change.
		plan, rej, err := Plan(record, rec, released, emptyPlanCatalogSource{}, "web:regular", assistantwire.UIPlacementPlanSource{
			Kind: assistantwire.UIPlacementPlanSourceKindRecommendation,
		})
		if err != nil || rej != nil {
			t.Fatalf("Plan: err=%v rej=%+v", err, rej)
		}
		for _, ch := range plan.Changes {
			if ch.RegionID == composerActions && ch.Leaf == assistantwire.UIPlacementLeafOrder {
				t.Fatalf("unexpected phantom order change when resolved already matches recommendation: %+v", ch)
			}
		}
	})

	t.Run("status_positions_interleaving_preserved_when_order_permutes_only_actions_group", func(t *testing.T) {
		// overrides[web:regular] interleaves status-source (bottom-bar) between voice and model (in-composer-right).
		// Plan reorders only {voice, model} -> [model, voice], keeping status-source at index 1.
		storedObj := rawTestLayout{
			Owner:    owner,
			Revision: "r0",
			Baseline: []rawTestBucket{
				{
					Scope:    "global",
					RegionID: composerActions,
					Entries: []assistantwire.UIPlacementEntry{
						{ID: "core/composer.model", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: composerRightSlot},
						{ID: "core/composer.voice", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityMore, Slot: composerRightSlot},
					},
				},
				{
					Scope:    "web:regular",
					RegionID: composerStatus,
					Entries: []assistantwire.UIPlacementEntry{
						{ID: "core/composer.status-source", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "bottom-bar", Variant: "label"},
					},
				},
			},
			Overrides: []rawTestBucket{
				{
					Scope:           "web:regular",
					RegionID:        composerActions,
					Order:           []assistantwire.UIPlacementID{"core/composer.voice", "core/composer.model"},
					StatusPositions: []int{1},
				},
				{
					Scope:    "web:regular",
					RegionID: composerStatus,
					Order:    []assistantwire.UIPlacementID{"core/composer.status-source"},
				},
			},
		}
		raw, err := json.Marshal(storedObj)
		if err != nil {
			t.Fatal(err)
		}
		record := Record{Stored: raw, EntryPresentation: true, ComposerSlots: true}
		before := readResolvedWithBots(t, record, rec, assistantwire.UIPlacementHostWeb, released)
		wantBefore := []assistantwire.UIPlacementID{"core/composer.voice", "core/composer.status-source", "core/composer.model"}
		if got := activeOrderInResolved(before.Resolved, "web:regular", composerActions); !slices.Equal(got, wantBefore) {
			t.Fatalf("before resolved active order = %v, want %v", got, wantBefore)
		}

		plan, rej, err := Plan(record, rec, released, emptyPlanCatalogSource{}, "web:regular", assistantwire.UIPlacementPlanSource{
			Kind: assistantwire.UIPlacementPlanSourceKindRecommendation,
		})
		if err != nil || rej != nil {
			t.Fatalf("Plan: err=%v rej=%+v", err, rej)
		}
		var orderChange assistantwire.UIPlacementPlanChange
		found := false
		for _, ch := range plan.Changes {
			if ch.RegionID == composerActions && ch.Leaf == assistantwire.UIPlacementLeafOrder {
				orderChange = ch
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected order change for %s, got changes=%+v", composerActions, plan.Changes)
		}
		wantTarget := []assistantwire.UIPlacementID{"core/composer.model", "core/composer.status-source", "core/composer.voice"}
		if orderChange.Current == nil || !slices.Equal(orderChange.Current.Order, wantBefore) {
			t.Fatalf("order current = %+v, want %v", orderChange.Current, wantBefore)
		}
		if !slices.Equal(orderChange.Target.Order, wantTarget) {
			t.Fatalf("order target = %v, want %v", orderChange.Target.Order, wantTarget)
		}

		applied, err := ApplyPlan(record, rec, released, emptyPlanCatalogSource{}, assistantwire.UIPlacementPatch{
			Owner:    owner,
			Revision: "r0",
			Operations: []assistantwire.UIPlacementOp{{
				Op:         assistantwire.UIPlacementOpApplyPlan,
				Revision:   "r0",
				PlanDigest: plan.PlanDigest,
				Scope:      "web:regular",
				Source:     &plan.Source,
				Selected:   []string{orderChange.Key},
			}},
		}, "r1")
		if err != nil || applied.Rejection != nil {
			t.Fatalf("ApplyPlan: err=%v rej=%+v", err, applied.Rejection)
		}
		after := readResolvedWithBots(t, Record{Stored: applied.Stored, EntryPresentation: true, ComposerSlots: true}, rec, assistantwire.UIPlacementHostWeb, released)
		if got := activeOrderInResolved(after.Resolved, "web:regular", composerActions); !slices.Equal(got, wantTarget) {
			t.Fatalf("post-apply resolved active order = %v, want %v (StatusPositions must stay preserved)", got, wantTarget)
		}
	})

	t.Run("narrower_scope_adopted_later_with_ancestor_override_order", func(t *testing.T) {
		raw, err := json.Marshal(assistantwire.UIPlacementLayout{
			Owner:    owner,
			Revision: "r0",
			Baseline: []assistantwire.UIPlacementBucket{
				{
					Scope:    "global",
					RegionID: "core/conversation.header",
					Entries: []assistantwire.UIPlacementEntry{
						{ID: "core/conversation.tasks", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned},
						{ID: "core/conversation.search", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityMore},
					},
				},
				{
					Scope:    "web:regular",
					RegionID: "core/conversation.header",
					Entries: []assistantwire.UIPlacementEntry{
						{ID: "core/conversation.new-chat", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned},
					},
				},
			},
			Overrides: []assistantwire.UIPlacementBucket{
				{
					Scope:    "global",
					RegionID: "core/conversation.header",
					Order:    []assistantwire.UIPlacementID{"core/conversation.search", "core/conversation.tasks"},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		record := Record{Stored: raw, EntryPresentation: true, ComposerSlots: true}
		before := readResolvedWithBots(t, record, rec, assistantwire.UIPlacementHostWeb, released)
		plan, rej, err := Plan(record, rec, released, emptyPlanCatalogSource{}, "web:regular", assistantwire.UIPlacementPlanSource{
			Kind: assistantwire.UIPlacementPlanSourceKindRecommendation,
		})
		if err != nil || rej != nil {
			t.Fatalf("Plan: err=%v rej=%+v", err, rej)
		}
		var orderChange assistantwire.UIPlacementPlanChange
		found := false
		for _, ch := range plan.Changes {
			if ch.RegionID == "core/conversation.header" && ch.Leaf == assistantwire.UIPlacementLeafOrder {
				orderChange = ch
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected order change on core/conversation.header, got %+v", plan.Changes)
		}
		if orderChange.Current == nil || !slices.Equal(orderChange.Current.Order, activeOrderInResolved(before.Resolved, "web:regular", "core/conversation.header")) {
			t.Fatalf("order current %+v != before resolved %v", orderChange.Current, activeOrderInResolved(before.Resolved, "web:regular", "core/conversation.header"))
		}

		applied, err := ApplyPlan(record, rec, released, emptyPlanCatalogSource{}, assistantwire.UIPlacementPatch{
			Owner:    owner,
			Revision: "r0",
			Operations: []assistantwire.UIPlacementOp{{
				Op:         assistantwire.UIPlacementOpApplyPlan,
				Revision:   "r0",
				PlanDigest: plan.PlanDigest,
				Scope:      "web:regular",
				Source:     &plan.Source,
				Selected:   []string{orderChange.Key},
			}},
		}, "r1")
		if err != nil || applied.Rejection != nil {
			t.Fatalf("ApplyPlan: err=%v rej=%+v", err, applied.Rejection)
		}
		after := readResolvedWithBots(t, Record{Stored: applied.Stored, EntryPresentation: true, ComposerSlots: true}, rec, assistantwire.UIPlacementHostWeb, released)
		if got := activeOrderInResolved(after.Resolved, "web:regular", "core/conversation.header"); !slices.Equal(got, orderChange.Target.Order) {
			t.Fatalf("post-apply resolved active order = %v, want %v", got, orderChange.Target.Order)
		}
		// Unadopted core/conversation.files must remain fixed at its released index (1).
		for _, b := range after.Resolved {
			if b.Scope == "web:regular" && b.RegionID == "core/conversation.header" {
				if b.Entries[1].ID != "core/conversation.files" || b.Entries[1].Source != assistantwire.UIPlacementResolvedSourceReleased {
					t.Fatalf("unadopted entry displaced from index 1: %+v", b.Entries)
				}
			}
		}
	})
}

func TestRapidPlanApplyMatchesReadResolved(t *testing.T) {
	owner, rec, released := composerAndBotsTestFixture()
	webBind := &assistantwire.UIPlacementBinding{Hosts: []string{"web"}}
	androidBind := &assistantwire.UIPlacementBinding{Hosts: []string{"android"}}

	statusEntries := []assistantwire.UIPlacementEntry{
		{ID: "core/composer.status-source", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "bottom-bar", Variant: "label"},
		{ID: "core/composer.status-workspace", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "bottom-bar", Variant: "workspace-branch"},
		{ID: "core/composer.status-quota", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "bottom-bar", Variant: "summary"},
	}
	actionEntries := []assistantwire.UIPlacementEntry{
		{ID: "core/composer.open-attachments", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: composerLeftSlot},
		{ID: "core/composer.permission-mode", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: composerLeftSlot},
		{ID: "core/composer.model", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: composerRightSlot},
		{ID: "core/composer.voice", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: composerRightSlot},
	}
	headerEntries := []assistantwire.UIPlacementEntry{
		{ID: "core/conversation.tasks", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned},
		{ID: "core/conversation.files", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned},
		{ID: "core/conversation.search", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned},
		{ID: "core/conversation.new-chat", Binding: webBind, Visibility: assistantwire.UIPlacementVisibilityPinned},
	}
	androidEntries := []assistantwire.UIPlacementEntry{
		{ID: "core/agents.directory-filters", Binding: androidBind, Visibility: assistantwire.UIPlacementVisibilityPinned},
		{ID: "core/agents.directory-sort", Binding: androidBind, Visibility: assistantwire.UIPlacementVisibilityPinned},
		{ID: agentsBotsEntry, Binding: androidBind, Visibility: assistantwire.UIPlacementVisibilityHidden},
	}

	rapid.Check(t, func(rt *rapid.T) {
		isAndroid := rapid.Bool().Draw(rt, "isAndroid")
		var host assistantwire.UIPlacementHost
		var scope assistantwire.UIPlacementScope
		var formScope assistantwire.UIPlacementScope
		if isAndroid {
			host = assistantwire.UIPlacementHostAndroid
			if rapid.Bool().Draw(rt, "compact") {
				scope = "android:compact"
				formScope = "compact"
			} else {
				scope = "android:regular"
				formScope = "regular"
			}
		} else {
			host = assistantwire.UIPlacementHostWeb
			if rapid.Bool().Draw(rt, "compact") {
				scope = "web:compact"
				formScope = "compact"
			} else {
				scope = "web:regular"
				formScope = "regular"
			}
		}
		scopes := []assistantwire.UIPlacementScope{"global", formScope, scope}
		botsListed := isAndroid && rapid.Bool().Draw(rt, "botsListed")

		layout := rawTestLayout{Owner: owner, Revision: "r0"}
		appendBucket := func(target *[]rawTestBucket, sc assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID, entries []assistantwire.UIPlacementEntry, order []assistantwire.UIPlacementID, statusPos []int) {
			if len(entries) == 0 && len(order) == 0 {
				return
			}
			*target = append(*target, rawTestBucket{
				Scope:           sc,
				RegionID:        region,
				Entries:         entries,
				Order:           order,
				StatusPositions: statusPos,
			})
		}

		visChoices := []assistantwire.UIPlacementVisibility{
			assistantwire.UIPlacementVisibilityPinned,
			assistantwire.UIPlacementVisibilityMore,
			assistantwire.UIPlacementVisibilityHidden,
		}
		botsVisChoices := []assistantwire.UIPlacementVisibility{
			assistantwire.UIPlacementVisibilityPinned,
			assistantwire.UIPlacementVisibilityHidden,
		}

		if !isAndroid {
			// Generate random partial adoption & overrides across scopes for composer status-bar, composer actions, and header.
			for _, sc := range scopes {
				var baseStatus, ovStatus []assistantwire.UIPlacementEntry
				var baseActions, ovActions []assistantwire.UIPlacementEntry
				var baseStatusOrder, baseActionsOrder []assistantwire.UIPlacementID
				var ovStatusOrder, ovActionsOrder []assistantwire.UIPlacementID

				for _, e := range statusEntries {
					if rapid.IntRange(0, 3).Draw(rt, "adoptStatus") == 0 {
						baseStatus = append(baseStatus, assistantwire.UIPlacementEntry{
							ID: e.ID, Binding: e.Binding,
							Visibility: rapid.SampledFrom(visChoices).Draw(rt, "baseStatusVis"),
							Slot:       rapid.SampledFrom([]assistantwire.UIPlacementSlotID{"bottom-bar", "more-menu"}).Draw(rt, "baseStatusSlot"),
							Variant:    e.Variant,
						})
					}
					if rapid.IntRange(0, 4).Draw(rt, "ovStatus") == 0 {
						ovStatus = append(ovStatus, assistantwire.UIPlacementEntry{
							ID:         e.ID,
							Visibility: rapid.SampledFrom(visChoices).Draw(rt, "ovStatusVis"),
						})
					}
				}
				for _, e := range actionEntries {
					if rapid.IntRange(0, 2).Draw(rt, "adoptAction") == 0 {
						baseActions = append(baseActions, assistantwire.UIPlacementEntry{
							ID: e.ID, Binding: e.Binding,
							Visibility: rapid.SampledFrom(visChoices).Draw(rt, "baseActionVis"),
							Slot:       e.Slot,
						})
					}
					if rapid.IntRange(0, 4).Draw(rt, "ovAction") == 0 {
						ovActions = append(ovActions, assistantwire.UIPlacementEntry{
							ID:         e.ID,
							Visibility: rapid.SampledFrom(visChoices).Draw(rt, "ovActionVis"),
						})
					}
				}
				if rapid.IntRange(0, 2).Draw(rt, "hasOvOrder") == 0 {
					allStatus := rapid.Permutation([]assistantwire.UIPlacementID{"core/composer.status-source", "core/composer.status-workspace", "core/composer.status-quota"}).Draw(rt, "ovStatusPerm")
					allActions := rapid.Permutation([]assistantwire.UIPlacementID{"core/composer.open-attachments", "core/composer.permission-mode", "core/composer.model", "core/composer.voice"}).Draw(rt, "ovActionPerm")
					kS := rapid.IntRange(0, len(allStatus)).Draw(rt, "ovStatusLen")
					kA := rapid.IntRange(0, len(allActions)).Draw(rt, "ovActionLen")
					ovStatusOrder = allStatus[:kS]
					ovActionsOrder = allActions[:kA]
				}
				var ovStatusPos []int
				if len(ovStatusOrder) > 0 && len(ovActionsOrder) > 0 && rapid.Bool().Draw(rt, "interleaveOv") {
					total := len(ovStatusOrder) + len(ovActionsOrder)
					indices := rapid.Permutation(makeRange(total)).Draw(rt, "ovPosPerm")[:len(ovStatusOrder)]
					slices.Sort(indices)
					if indices[len(indices)-1] >= len(ovStatusOrder) {
						ovStatusPos = indices
					}
				}
				if rapid.IntRange(0, 3).Draw(rt, "hasBaseOrder") == 0 {
					allActions := rapid.Permutation([]assistantwire.UIPlacementID{"core/composer.open-attachments", "core/composer.permission-mode", "core/composer.model", "core/composer.voice"}).Draw(rt, "baseActionPerm")
					baseActionsOrder = allActions[:rapid.IntRange(0, len(allActions)).Draw(rt, "baseActionLen")]
				}
				appendBucket(&layout.Baseline, sc, composerStatus, baseStatus, baseStatusOrder, nil)
				appendBucket(&layout.Baseline, sc, composerActions, baseActions, baseActionsOrder, nil)
				appendBucket(&layout.Overrides, sc, composerStatus, ovStatus, ovStatusOrder, nil)
				appendBucket(&layout.Overrides, sc, composerActions, ovActions, ovActionsOrder, ovStatusPos)

				var baseHeader, ovHeader []assistantwire.UIPlacementEntry
				for _, e := range headerEntries {
					if rapid.IntRange(0, 2).Draw(rt, "adoptHeader") == 0 {
						baseHeader = append(baseHeader, assistantwire.UIPlacementEntry{
							ID: e.ID, Binding: e.Binding,
							Visibility: rapid.SampledFrom(visChoices).Draw(rt, "baseHeaderVis"),
						})
					}
					if rapid.IntRange(0, 4).Draw(rt, "ovHeader") == 0 {
						ovHeader = append(ovHeader, assistantwire.UIPlacementEntry{
							ID:         e.ID,
							Visibility: rapid.SampledFrom(visChoices).Draw(rt, "ovHeaderVis"),
						})
					}
				}
				var ovHeaderOrder []assistantwire.UIPlacementID
				if rapid.IntRange(0, 2).Draw(rt, "hasHeaderOrder") == 0 {
					perm := rapid.Permutation([]assistantwire.UIPlacementID{"core/conversation.tasks", "core/conversation.files", "core/conversation.search", "core/conversation.new-chat"}).Draw(rt, "headerPerm")
					ovHeaderOrder = perm[:rapid.IntRange(2, len(perm)).Draw(rt, "headerOrderLen")]
				}
				appendBucket(&layout.Baseline, sc, "core/conversation.header", baseHeader, nil, nil)
				appendBucket(&layout.Overrides, sc, "core/conversation.header", ovHeader, ovHeaderOrder, nil)
			}
		} else {
			for _, sc := range scopes {
				var baseDir, ovDir []assistantwire.UIPlacementEntry
				for _, e := range androidEntries {
					if rapid.IntRange(0, 2).Draw(rt, "adoptAndroid") == 0 {
						vis := rapid.SampledFrom(visChoices).Draw(rt, "baseAndroidVis")
						if e.ID == agentsBotsEntry {
							vis = assistantwire.UIPlacementVisibilityHidden
						}
						baseDir = append(baseDir, assistantwire.UIPlacementEntry{ID: e.ID, Binding: e.Binding, Visibility: vis})
					}
					if rapid.IntRange(0, 3).Draw(rt, "ovAndroid") == 0 {
						vis := rapid.SampledFrom(visChoices).Draw(rt, "ovAndroidVis")
						if e.ID == agentsBotsEntry {
							vis = rapid.SampledFrom(botsVisChoices).Draw(rt, "ovBotsVis")
						}
						ovDir = append(ovDir, assistantwire.UIPlacementEntry{ID: e.ID, Visibility: vis})
					}
				}
				appendBucket(&layout.Baseline, sc, agentsDirectoryRegion, baseDir, nil, nil)
				appendBucket(&layout.Overrides, sc, agentsDirectoryRegion, ovDir, nil, nil)
			}
		}

		raw, err := json.Marshal(layout)
		if err != nil {
			rt.Fatal(err)
		}
		record := Record{Stored: raw, EntryPresentation: true, ComposerSlots: true, BotsListed: botsListed}
		before := readResolvedWithBots(rt, record, rec, host, released)
		if !isAndroid {
			assertComposerBucketSplitRule(rt, before.Resolved, scope)
		}

		sourceChoices := []assistantwire.UIPlacementPlanSource{
			{Kind: assistantwire.UIPlacementPlanSourceKindRecommendation},
			{Kind: assistantwire.UIPlacementPlanSourceKindPreset, PresetID: "hide_status_and_bots"},
			{Kind: assistantwire.UIPlacementPlanSourceKindPreset, PresetID: "pin_bots"},
		}
		source := rapid.SampledFrom(sourceChoices).Draw(rt, "source")
		plan, rej, err := Plan(record, rec, released, emptyPlanCatalogSource{}, scope, source)
		if err != nil || rej != nil {
			rt.Fatalf("Plan(%s, %+v): err=%v rej=%+v", scope, source, err, rej)
		}

		// Invariant 1: Every change's Current matches ReadResolved before apply.
		for _, ch := range plan.Changes {
			if ch.Leaf == assistantwire.UIPlacementLeafOrder {
				wantOrder := activeOrderInResolved(before.Resolved, scope, ch.RegionID)
				if ch.Current == nil || !slices.Equal(ch.Current.Order, wantOrder) {
					rt.Fatalf("before order mismatch on %s (%s): plan=%+v resolved=%v", ch.RegionID, scope, ch.Current, wantOrder)
				}
				continue
			}
			if ch.ID != "" {
				entry, ok := findResolvedEntryForPlan(before.Resolved, scope, ch.RegionID, ch.ID)
				if !ok {
					rt.Fatalf("missing resolved entry for %s:%s in %s", ch.RegionID, ch.ID, scope)
				}
				if ch.Current != nil {
					if ch.Current.Visibility != "" && ch.Current.Visibility != entry.Visibility {
						rt.Fatalf("before visibility mismatch on %s:%s: plan=%s resolved=%s", ch.RegionID, ch.ID, ch.Current.Visibility, entry.Visibility)
					}
					if ch.Current.Slot != "" && ch.Current.Slot != entry.Slot {
						rt.Fatalf("before slot mismatch on %s:%s: plan=%s resolved=%s", ch.RegionID, ch.ID, ch.Current.Slot, entry.Slot)
					}
					if ch.Current.EntryVariant != "" && ch.Current.EntryVariant != entry.Variant {
						rt.Fatalf("before entry_variant mismatch on %s:%s: plan=%s resolved=%s", ch.RegionID, ch.ID, ch.Current.EntryVariant, entry.Variant)
					}
				}
			}
		}

		if len(plan.Changes) == 0 {
			return
		}

		// Pick a random non-empty subset of changes to apply.
		var selected []assistantwire.UIPlacementPlanChange
		var selectedKeys []string
		selectAll := rapid.Bool().Draw(rt, "selectAll")
		for _, ch := range plan.Changes {
			if selectAll || rapid.Bool().Draw(rt, "pick:"+ch.Key) {
				selected = append(selected, ch)
				selectedKeys = append(selectedKeys, ch.Key)
			}
		}
		if len(selected) == 0 {
			pick := rapid.IntRange(0, len(plan.Changes)-1).Draw(rt, "pickOne")
			selected = append(selected, plan.Changes[pick])
			selectedKeys = append(selectedKeys, plan.Changes[pick].Key)
		}

		beforeRow, _, err := decodeRow(record)
		if err != nil {
			rt.Fatal(err)
		}
		botsChosenBefore := isAndroid && botsChosenInStored(beforeRow.Value(), scope)

		applied, err := ApplyPlan(record, rec, released, emptyPlanCatalogSource{}, assistantwire.UIPlacementPatch{
			Owner:    owner,
			Revision: "r0",
			Operations: []assistantwire.UIPlacementOp{{
				Op:         assistantwire.UIPlacementOpApplyPlan,
				Revision:   "r0",
				PlanDigest: plan.PlanDigest,
				Scope:      scope,
				Source:     &plan.Source,
				Selected:   selectedKeys,
			}},
		}, "r1")
		if err != nil || applied.Rejection != nil {
			rt.Fatalf("ApplyPlan(%s, %+v): err=%v rej=%+v", scope, source, err, applied.Rejection)
		}

		postStored := applied.Stored
		if len(postStored) == 0 {
			postStored = raw
		}
		postRecord := Record{Stored: postStored, EntryPresentation: true, ComposerSlots: true, BotsListed: botsListed}
		after := readResolvedWithBots(rt, postRecord, rec, host, released)
		if !isAndroid {
			assertComposerBucketSplitRule(rt, after.Resolved, scope)
		}

		// Track whether a binding change was also applied in each region.
		boundInRegion := make(map[assistantwire.UIPlacementRegionID]bool)
		for _, ch := range selected {
			if ch.Leaf == assistantwire.UIPlacementLeafBinding {
				boundInRegion[ch.RegionID] = true
			}
		}

		// Invariant 2: Every selected change's Target matches ReadResolved after apply.
		for _, ch := range selected {
			if ch.Leaf == assistantwire.UIPlacementLeafOrder {
				gotOrder := activeOrderInResolved(after.Resolved, scope, ch.RegionID)
				if !boundInRegion[ch.RegionID] {
					if !slices.Equal(gotOrder, ch.Target.Order) {
						rt.Fatalf("after order mismatch on %s (%s): got=%v want=%v", ch.RegionID, scope, gotOrder, ch.Target.Order)
					}
				} else {
					targetSet := make(map[assistantwire.UIPlacementID]bool, len(ch.Target.Order))
					for _, id := range ch.Target.Order {
						targetSet[id] = true
					}
					var sub []assistantwire.UIPlacementID
					for _, id := range gotOrder {
						if targetSet[id] {
							sub = append(sub, id)
						}
					}
					if !slices.Equal(sub, ch.Target.Order) {
						rt.Fatalf("after relative order mismatch on %s (%s): gotSub=%v want=%v full=%v", ch.RegionID, scope, sub, ch.Target.Order, gotOrder)
					}
				}
				continue
			}
			if ch.ID != "" {
				entry, ok := findResolvedEntryForPlan(after.Resolved, scope, ch.RegionID, ch.ID)
				if !ok {
					rt.Fatalf("missing post-apply resolved entry %s:%s in %s", ch.RegionID, ch.ID, scope)
				}
				if ch.Target.Visibility != "" && entry.Visibility != ch.Target.Visibility {
					rt.Fatalf("after visibility mismatch on %s:%s: got=%s want=%s", ch.RegionID, ch.ID, entry.Visibility, ch.Target.Visibility)
				}
				if ch.Target.Slot != "" && entry.Slot != ch.Target.Slot {
					rt.Fatalf("after slot mismatch on %s:%s: got=%s want=%s", ch.RegionID, ch.ID, entry.Slot, ch.Target.Slot)
				}
				if ch.Target.EntryVariant != "" && entry.Variant != ch.Target.EntryVariant {
					rt.Fatalf("after entry_variant mismatch on %s:%s: got=%s want=%s", ch.RegionID, ch.ID, entry.Variant, ch.Target.EntryVariant)
				}
			}
		}

		// Invariant 3: Android transient bots default (pinned) is never persisted into stored layout when user had not chosen it.
		if isAndroid && botsListed && !botsChosenBefore {
			afterRow, _, err := decodeRow(postRecord)
			if err != nil {
				rt.Fatal(err)
			}
			for _, sheet := range [][]assistantwire.UIPlacementBucket{afterRow.Value().wire().Baseline, afterRow.Value().wire().Overrides} {
				for _, b := range sheet {
					if b.RegionID != agentsDirectoryRegion {
						continue
					}
					for _, e := range b.Entries {
						if e.ID == agentsBotsEntry && e.Visibility == assistantwire.UIPlacementVisibilityPinned {
							rt.Fatalf("apply_plan persisted transient Android bots default (pinned) into stored layout: %+v", b)
						}
					}
				}
			}
		}
	})
}

func makeRange(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}
