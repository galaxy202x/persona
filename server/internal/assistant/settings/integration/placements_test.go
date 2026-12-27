package integration_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type layoutHub struct {
	*labsTestHub
	changes atomic.Int32
}

func (h *layoutHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.batchTestHub.Hello(ctx)
	hello.UIPlacementsOwner = w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "example", ManagerID: w.AssistantID}
	return hello, err
}

func (h *layoutHub) Broadcast(_ context.Context, b assistant.Broadcast) {
	var e w.UIPlacementChangedEvent
	if json.Unmarshal(b.Message, &e) == nil && e.Type == w.UIPlacementChangedType && e.Owner.HubScope == "example" && e.Revision != "" {
		h.changes.Add(1)
	}
}

const layoutTarget = `{"scope":"web:regular","region_id":"core/conversation.header","id":"core/conversation.tasks"}`
const layoutPatch = `{"operations":[{"op":"set_visibility","target":` + layoutTarget + `,"visibility":"hidden"}]}`

func TestLayoutSettingsApprovalAndAutomaticUndo(t *testing.T) {
	const key, target, patch = settings.UIPlacementsKey, layoutTarget, layoutPatch
	for _, action := range []string{"set", "reset"} {
		if settings.SettingRiskTier(key, action, false, true) != settings.Tier1InternalReversible {
			t.Fatal(action)
		}
	}
	for _, mode := range []string{"approval", "guided", "autonomous"} {
		automatic := mode != "approval"
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		h := &layoutHub{labsTestHub: &labsTestHub{batchTestHub: newBatchTestHub("en", automatic, assistant.Device{ID: "server", Online: true, Reachable: true})}}
		h.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "conv1", Assistant: true}}
		st := &labsTestStore{durableBatchMemStore: newDurableBatchMemStore()}
		if automatic {
			seedGuidedOwner(t, st, "conv1")
			if err := st.PutSetting(ctx, settings.ProfileKey, assistant.Settings{Main: "conv1", OrchestrationPolicy: mode, AutoApproveReversibleSettings: &automatic}); err != nil {
				t.Fatal(err)
			}
		}
		svc := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: safeBatchLogf(t)})
		for _, q := range []string{"appearance", "layout", "placement"} {
			got := callSettingsTool(ctx, svc, "conv1", map[string]string{"action": "list", "query": q})
			if got.IsError || !strings.Contains(toolText(got), key) {
				t.Fatalf("missing %s: %s", q, toolText(got))
			}
		}
		get := func() string {
			got := callSettingsTool(ctx, svc, "conv1", map[string]string{"action": "get", "key": key})
			if got.IsError || !json.Valid([]byte(toolText(got))) {
				t.Fatalf("invalid get (%d bytes)", len(toolText(got)))
			}
			return toolText(got)
		}
		before := get()
		if mode == "autonomous" {
			requireAutomaticLabSet(t, svc, h.labsTestHub, key, patch)
			if get() == before || h.changes.Load() != 1 {
				t.Fatal("autonomous edit failed")
			}
			var list w.AutonomousAuditList
			rec := layoutAuditRequest(ctx, svc, "GET", "")
			if json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list.Entries) != 1 || !list.Entries[0].Reversible {
				t.Fatalf("missing reversible audit: %s", rec.Body)
			}
			if rb := layoutAuditRequest(ctx, svc, "POST", "/"+string(list.Entries[0].ID)+"/rollback"); rb.Code != 200 || get() != before || h.changes.Load() != 2 {
				t.Fatalf("rollback: %s", rb.Body)
			}
			continue
		}
		if automatic {
			requireAutomaticLabSet(t, svc, h.labsTestHub, key, patch)
			if len(st.auditRecords()) != 1 || h.changes.Load() != 1 || get() == before {
				t.Fatal("missing audited change")
			}
			rec := st.auditRecords()[0]
			requireReversibleOutcome(t, rec, "saved")
			restore := requireReversibleRestore(t, rec)
			if r := callSettingsTool(ctx, svc, "conv1", restore.Arguments); r.IsError || get() != before {
				t.Fatalf("restore: %s", toolText(r))
			}
			if r := callSettingsTool(ctx, svc, "conv1", restore.Arguments); !r.IsError {
				t.Fatal("replayed restore")
			}
			requireAutomaticLabSet(t, svc, h.labsTestHub, key, patch)
			if r := callLabSetting(ctx, svc, "reset", key, target); r.IsError || get() != before || h.pendingCardCount() != 0 || h.changes.Load() != 4 {
				t.Fatalf("reset: %s", toolText(r))
			}
			continue
		}
		card := requireLabApproval(t, svc, h.labsTestHub, key, patch, false)
		if !strings.Contains(card.Summary, "Conversation header (web:regular) · Tasks · Pinned → Hidden") || h.changes.Load() != 0 || get() != before {
			t.Fatal(card.Summary)
		}
		requireLabApproval(t, svc, h.labsTestHub, key, patch, true)
		if h.changes.Load() != 1 || get() == before {
			t.Fatal("approved change not saved")
		}
		if r := callLabSetting(ctx, svc, "set", key, patch); r.IsError || !strings.Contains(toolText(r), "unchanged") || h.pendingCardCount() != 0 || h.changes.Load() != 1 {
			t.Fatal(toolText(r))
		}
	}
}

func layoutAuditRequest(ctx context.Context, svc *assistant.Service, method, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, method, "/api/v1/assistant/autonomy/audit"+path, nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func TestLayoutSettingDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name    string
		owner   w.UIPlacementOwnerRef
		visible bool
	}{
		{"owner", w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "example", ManagerID: w.AssistantID}, true},
		{"other manager", w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "example", ManagerID: "other"}, false},
		{"old hub", w.UIPlacementOwnerRef{}, false},
		{"missing scope", w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, ManagerID: w.AssistantID}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCatalogGuardHub()
			h.owner = tc.owner
			st := newDurableBatchMemStore()
			svc := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf})
			const key = settings.UIPlacementsKey
			list := callSettingsTool(t.Context(), svc, "conv1", map[string]string{"action": "list", "query": "layout"})
			if list.IsError || strings.Contains(toolText(list), key) != tc.visible {
				t.Fatalf("layout visibility = %t, list: %s", tc.visible, toolText(list))
			}
			if tc.visible {
				return
			}
			h.resetCalls()
			for action, value := range map[string]string{"get": "null", "set": layoutPatch, "reset": layoutTarget} {
				got := callSettingsTool(t.Context(), svc, "conv1", map[string]any{"action": action, "key": key, "value": json.RawMessage(value)})
				if !got.IsError || !strings.Contains(toolText(got), "unavailable") || len(h.snapshotCalls()) != 0 {
					t.Fatalf("%s: %s, hub calls %v", action, toolText(got), h.snapshotCalls())
				}
			}
		})
	}
}

func TestLayoutAutonomousBatchRollback(t *testing.T) {
	for _, mode := range []string{"layout only", "layout and trust", "mixed", "concurrent trust change"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			h := &layoutHub{labsTestHub: &labsTestHub{batchTestHub: newBatchTestHub("en", true, assistant.Device{ID: "server", Home: "/srv", Online: true, Reachable: true})}}
			h.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "conv1", Assistant: true}}
			st := &menuMCPStore{labsTestStore: &labsTestStore{durableBatchMemStore: newDurableBatchMemStore()}}
			seedGuidedOwner(t, st, "conv1")
			if err := st.PutSetting(ctx, settings.ProfileKey, assistant.Settings{Main: "conv1", PinnedDirectionsMigrated: true, OrchestrationPolicy: "autonomous"}); err != nil {
				t.Fatal(err)
			}
			svc := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: safeBatchLogf(t)})
			get := func(key string) string {
				t.Helper()
				got := callSettingsTool(ctx, svc, "conv1", map[string]string{"action": "get", "key": key})
				if got.IsError {
					t.Fatal(toolText(got))
				}
				return toolText(got)
			}
			const key, rounds, trust = settings.UIPlacementsKey, "assistant.max_rework_rounds", "tasks.trust"
			before, original := get(key), get(rounds)
			changes := []map[string]any{{"action": "set", "key": key, "value": json.RawMessage(layoutPatch)}}
			mixed := mode != "layout only"
			withProfile := mixed && mode != "layout and trust"
			if withProfile {
				changes = append(changes, map[string]any{"action": "set", "key": rounds, "value": 4})
			}
			if mixed {
				changes = append(changes, map[string]any{"action": "add", "key": trust, "value": map[string]string{"machine": "server", "directory": "/srv/project"}})
			}
			res := callSettingsTool(ctx, svc, "conv1", map[string]any{"changes": changes})
			if res.IsError || h.pendingCardCount() != 0 || h.changes.Load() != 1 || get(key) == before {
				t.Fatalf("autonomous batch failed: %s", toolText(res))
			}
			if withProfile && get(rounds) != "4" || mixed && !strings.Contains(get(trust), "/srv/project") {
				t.Fatal("missing settings or trust edit")
			}
			var list w.AutonomousAuditList
			rec := layoutAuditRequest(ctx, svc, "GET", "")
			if json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list.Entries) != 1 || !list.Entries[0].Reversible {
				t.Fatalf("audit: %s", rec.Body)
			}
			undo := func() *httptest.ResponseRecorder {
				return layoutAuditRequest(ctx, svc, "POST", "/"+string(list.Entries[0].ID)+"/rollback")
			}
			if mode == "concurrent trust change" {
				st.beforeCAS = func() {
					if err := st.PutSetting(ctx, trust, []string{"server|/srv/new|edit"}); err != nil {
						t.Fatal(err)
					}
				}
				if rb := undo(); rb.Code != 409 || get(rounds) != "4" || get(key) == before || h.changes.Load() != 1 || !strings.Contains(get(trust), "/srv/new") {
					t.Fatalf("partial rollback: %d %s", rb.Code, rb.Body)
				}
				return
			}
			if rb := undo(); rb.Code != 200 || get(key) != before || h.changes.Load() != 2 || get(rounds) != original || strings.Contains(get(trust), "/srv/project") {
				t.Fatalf("rollback: %d %s", rb.Code, rb.Body)
			}
			if undo().Code != 409 || h.changes.Load() != 2 {
				t.Fatal("duplicate rollback")
			}
		})
	}
}

// TestLayoutAdoptedTimelinePersonaSettingsBatchAndRollback exercises the persona_settings batch path when
// appearance.ui_placements modifies core/message.background-activity alongside another layout leaf and another
// setting on an adopted timeline with custom timeline positions, verifying full timeline preservation and rollback.
func TestLayoutAdoptedTimelinePersonaSettingsBatchAndRollback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	h := &layoutHub{labsTestHub: &labsTestHub{batchTestHub: newBatchTestHub("en", true, assistant.Device{ID: "server", Home: "/srv", Online: true, Reachable: true})}}
	h.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "conv1", Assistant: true}}
	st := &menuMCPStore{labsTestStore: &labsTestStore{durableBatchMemStore: newDurableBatchMemStore()}}
	seedGuidedOwner(t, st, "conv1")
	if err := st.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
		Main: "conv1", PinnedDirectionsMigrated: true, OrchestrationPolicy: "autonomous",
		MainBackgroundFolded: new(true),
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: safeBatchLogf(t)})
	defer svc.Close()

	const timelinePath = w.UIPlacementsPath + "?view=" + w.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"
	doPlacement := func(method string, body any) *httptest.ResponseRecorder {
		var raw string
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			raw = string(b)
		}
		req := httptest.NewRequestWithContext(ctx, method, timelinePath, strings.NewReader(raw))
		if raw != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set(assistant.RoleHeader, "full")
		req.Header.Set(w.UIPlacementHubHeader, "example")
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		return rec
	}

	getRec := doPlacement("GET", nil)
	if getRec.Code != 200 {
		t.Fatalf("GET placements -> %d: %s", getRec.Code, getRec.Body.String())
	}
	var initState w.UIPlacementState
	if err := json.Unmarshal(getRec.Body.Bytes(), &initState); err != nil {
		t.Fatal(err)
	}
	takeOverRec := doPlacement("PATCH", w.UIPlacementPatch{
		Owner:    initState.Layout.Owner,
		Revision: initState.Layout.Revision,
		Operations: []w.UIPlacementOp{
			{Op: w.UIPlacementOpTakeOverTimeline, Revision: initState.Layout.Revision, RecommendationDigest: initState.Recommendation.Digest},
			{Op: w.UIPlacementOpSetTimelinePosition, Scope: "global", ClassID: w.UIPlacementTimelineClassIDModeChange, Position: w.UIPlacementTimelinePositionInside},
			{Op: w.UIPlacementOpSetTimelinePosition, Scope: "web:regular", ClassID: w.UIPlacementTimelineClassIDPatrolFollowup, Position: w.UIPlacementTimelinePositionOutside},
		},
	})
	if takeOverRec.Code != 200 {
		t.Fatalf("take_over_timeline -> %d: %s", takeOverRec.Code, takeOverRec.Body.String())
	}

	readState := func() w.UIPlacementState {
		rec := doPlacement("GET", nil)
		if rec.Code != 200 {
			t.Fatalf("GET placements -> %d: %s", rec.Code, rec.Body.String())
		}
		var state w.UIPlacementState
		if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	posOf := func(state w.UIPlacementState, scope w.UIPlacementScope, class w.UIPlacementTimelineClassID) w.UIPlacementTimelinePosition {
		for _, b := range state.EffectiveTimeline {
			if b.Scope != scope {
				continue
			}
			for _, e := range b.Entries {
				if e.ClassID == class {
					return e.Position
				}
			}
		}
		return ""
	}
	readFold := func() bool {
		raw, ok := st.Raw(settings.ProfileKey)
		if !ok {
			t.Fatal("missing profile row")
		}
		var cfg assistant.Settings
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg.MainBackgroundFolded == nil || *cfg.MainBackgroundFolded
	}
	readMirrored := func() *bool {
		key := "ui_placements/" + string(initState.Layout.Owner.Kind) + "/" + initState.Layout.Owner.HubScope + "/" + initState.Layout.Owner.ManagerID.String()
		raw, ok := st.Raw(key)
		if !ok {
			t.Fatalf("missing layout row %s", key)
		}
		var doc struct {
			Timeline struct {
				MirroredFold *bool `json:"mirrored_fold"`
			} `json:"timeline"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Timeline.MirroredFold
	}

	const multiLayoutPatch = `{"operations":[{"op":"set_visibility","target":{"scope":"global","region_id":"core/message.process-blocks","id":"core/message.thinking-block"},"visibility":"hidden"},{"op":"set_visibility","target":{"scope":"global","region_id":"core/message.process-blocks","id":"core/message.background-activity"},"visibility":"pinned"}]}`
	res := callSettingsTool(ctx, svc, "conv1", map[string]any{
		"changes": []map[string]any{
			{"action": "set", "key": settings.UIPlacementsKey, "value": json.RawMessage(multiLayoutPatch)},
			{"action": "set", "key": "assistant.max_rework_rounds", "value": 4},
		},
	})
	if res.IsError {
		t.Fatalf("persona_settings batch failed: %s", toolText(res))
	}

	after := readState()
	for _, cl := range []w.UIPlacementTimelineClassID{
		w.UIPlacementTimelineClassIDSupervision, w.UIPlacementTimelineClassIDConversationRelay,
		w.UIPlacementTimelineClassIDPatrolFollowup, w.UIPlacementTimelineClassIDScheduledTask,
		w.UIPlacementTimelineClassIDSettledApproval, w.UIPlacementTimelineClassIDExtensionInfo,
		w.UIPlacementTimelineClassIDTaskDoneNotice,
	} {
		if got := posOf(after, "global", cl); got != w.UIPlacementTimelinePositionOutside {
			t.Fatalf("global %s after batch = %q, want outside", cl, got)
		}
	}
	if got := posOf(after, "global", w.UIPlacementTimelineClassIDModeChange); got != w.UIPlacementTimelinePositionInside {
		t.Fatalf("global mode_change after batch = %q, want inside", got)
	}
	if got := posOf(after, "web:regular", w.UIPlacementTimelineClassIDPatrolFollowup); got != w.UIPlacementTimelinePositionOutside {
		t.Fatalf("web:regular patrol_followup after batch = %q, want outside", got)
	}
	if readFold() {
		t.Fatal("main_background_folded after batch = true, want false")
	}
	if m := readMirrored(); m == nil || *m {
		t.Fatalf("mirrored_fold after batch = %v, want false", m)
	}

	// Autonomous rollback restores timeline (7 global classes back to inside, mode_change=inside),
	// main_background_folded=true, mirrored_fold=true, and max_rework_rounds atomically.
	var list w.AutonomousAuditList
	auditRec := layoutAuditRequest(ctx, svc, "GET", "")
	if json.Unmarshal(auditRec.Body.Bytes(), &list) != nil || len(list.Entries) != 1 || !list.Entries[0].Reversible {
		t.Fatalf("missing reversible audit: %s", auditRec.Body)
	}
	if rb := layoutAuditRequest(ctx, svc, "POST", "/"+string(list.Entries[0].ID)+"/rollback"); rb.Code != 200 {
		t.Fatalf("rollback failed: %d %s", rb.Code, rb.Body)
	}
	restored := readState()
	if got := posOf(restored, "global", w.UIPlacementTimelineClassIDSupervision); got != w.UIPlacementTimelinePositionInside {
		t.Fatalf("global supervision after rollback = %q, want inside", got)
	}
	if got := posOf(restored, "global", w.UIPlacementTimelineClassIDModeChange); got != w.UIPlacementTimelinePositionInside {
		t.Fatalf("global mode_change after rollback = %q, want inside", got)
	}
	if !readFold() {
		t.Fatal("main_background_folded after rollback = false, want true")
	}
	if m := readMirrored(); m == nil || !*m {
		t.Fatalf("mirrored_fold after rollback = %v, want true", m)
	}
}

func canonicalLayoutWithoutRevision(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal layout row: %v", err)
	}
	delete(m, "revision")
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal layout row: %v", err)
	}
	return string(out)
}

func canonicalLayoutSemantics(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal layout row: %v", err)
	}
	delete(m, "revision")
	delete(m, "protected_undo")
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal layout row: %v", err)
	}
	return string(out)
}

type adoptedFoldFixture struct {
	ctx       context.Context
	h         *layoutHub
	st        *menuMCPStore
	svc       *assistant.Service
	owner     w.UIPlacementOwnerRef
	layoutKey string
}

func newAdoptedFoldFixture(t *testing.T, adoptTimeline bool) *adoptedFoldFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	h := &layoutHub{labsTestHub: &labsTestHub{batchTestHub: newBatchTestHub("en", true, assistant.Device{ID: "server", Home: "/srv", Online: true, Reachable: true})}}
	h.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "conv1", Assistant: true}}
	st := &menuMCPStore{labsTestStore: &labsTestStore{durableBatchMemStore: newDurableBatchMemStore()}}
	seedGuidedOwner(t, st, "conv1")
	if err := st.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
		Main: "conv1", PinnedDirectionsMigrated: true, OrchestrationPolicy: "autonomous",
		MainBackgroundFolded: new(true),
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: safeBatchLogf(t)})
	t.Cleanup(func() { svc.Close() })

	f := &adoptedFoldFixture{ctx: ctx, h: h, st: st, svc: svc}
	initState := f.readState(t)
	f.owner = initState.Layout.Owner
	f.layoutKey = "ui_placements/" + string(f.owner.Kind) + "/" + f.owner.HubScope + "/" + f.owner.ManagerID.String()
	if adoptTimeline {
		rec := f.doPlacement(t, "PATCH", w.UIPlacementPatch{
			Owner:    initState.Layout.Owner,
			Revision: initState.Layout.Revision,
			Operations: []w.UIPlacementOp{
				{Op: w.UIPlacementOpTakeOverTimeline, Revision: initState.Layout.Revision, RecommendationDigest: initState.Recommendation.Digest},
				{Op: w.UIPlacementOpSetTimelinePosition, Scope: "global", ClassID: w.UIPlacementTimelineClassIDModeChange, Position: w.UIPlacementTimelinePositionInside},
				{Op: w.UIPlacementOpSetTimelinePosition, Scope: "global", ClassID: w.UIPlacementTimelineClassIDPatrolFollowup, Position: w.UIPlacementTimelinePositionOutside},
			},
		})
		if rec.Code != 200 {
			t.Fatalf("take_over_timeline -> %d: %s", rec.Code, rec.Body.String())
		}
		f.h.changes.Store(0)
	}
	return f
}

func (f *adoptedFoldFixture) doPlacement(t *testing.T, method string, body any) *httptest.ResponseRecorder {
	t.Helper()
	const timelinePath = w.UIPlacementsPath + "?view=" + w.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"
	var raw string
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
	}
	req := httptest.NewRequestWithContext(f.ctx, method, timelinePath, strings.NewReader(raw))
	if raw != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(assistant.RoleHeader, "full")
	req.Header.Set(w.UIPlacementHubHeader, "example")
	rec := httptest.NewRecorder()
	f.svc.ServeHTTP(rec, req)
	return rec
}

func (f *adoptedFoldFixture) readState(t *testing.T) w.UIPlacementState {
	t.Helper()
	rec := f.doPlacement(t, "GET", nil)
	if rec.Code != 200 {
		t.Fatalf("GET placements -> %d: %s", rec.Code, rec.Body.String())
	}
	var state w.UIPlacementState
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func (f *adoptedFoldFixture) layoutRaw(t *testing.T) json.RawMessage {
	t.Helper()
	raw, ok := f.st.Raw(f.layoutKey)
	if !ok {
		t.Fatalf("missing layout row %s", f.layoutKey)
	}
	return raw
}

func (f *adoptedFoldFixture) readFold(t *testing.T) bool {
	t.Helper()
	raw, ok := f.st.Raw(settings.ProfileKey)
	if !ok {
		t.Fatal("missing profile row")
	}
	var cfg assistant.Settings
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg.MainBackgroundFolded == nil || *cfg.MainBackgroundFolded
}

func (f *adoptedFoldFixture) readMirrored(t *testing.T) *bool {
	t.Helper()
	var doc struct {
		Timeline struct {
			MirroredFold *bool `json:"mirrored_fold"`
		} `json:"timeline"`
	}
	if err := json.Unmarshal(f.layoutRaw(t), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Timeline.MirroredFold
}

func timelinePosOf(state w.UIPlacementState, scope w.UIPlacementScope, class w.UIPlacementTimelineClassID) w.UIPlacementTimelinePosition {
	for _, b := range state.EffectiveTimeline {
		if b.Scope != scope {
			continue
		}
		for _, e := range b.Entries {
			if e.ClassID == class {
				return e.Position
			}
		}
	}
	return ""
}

func effectiveVisOf(state w.UIPlacementState, scope w.UIPlacementScope, region w.UIPlacementRegionID, id w.UIPlacementID) w.UIPlacementVisibility {
	for _, b := range state.Effective {
		if b.Scope != scope || b.RegionID != region {
			continue
		}
		for _, e := range b.Entries {
			if e.ID == id {
				return e.Visibility
			}
		}
	}
	return ""
}

// TestAdoptedBackgroundFoldAuditRollback covers item A:
// - standalone assistant.main_background_folded=false + rollback restores full pre-write layout & fold atomically;
// - batch with another setting (max_rework_rounds) + rollback restores both layout & all settings atomically;
// - concurrent layout change before rollback returns 409 with no partial restore;
// - unchanged fold value produces no write and no undo entry;
// - unadopted behavior remains unchanged.
func TestAdoptedBackgroundFoldAuditRollback(t *testing.T) {
	t.Run("standalone_fold_undo_restores_layout_and_fold", func(t *testing.T) {
		f := newAdoptedFoldFixture(t, true)
		beforeRaw := f.layoutRaw(t)
		beforeCanon := canonicalLayoutWithoutRevision(t, beforeRaw)

		res := callSettingsTool(f.ctx, f.svc, "conv1", map[string]any{
			"action": "set", "key": "assistant.main_background_folded", "value": false,
		})
		if res.IsError {
			t.Fatalf("set fold failed: %s", toolText(res))
		}
		if f.readFold(t) {
			t.Fatal("fold after set = true, want false")
		}
		if m := f.readMirrored(t); m == nil || *m {
			t.Fatalf("mirrored_fold after set = %v, want false", m)
		}
		afterSet := f.readState(t)
		for _, cl := range []w.UIPlacementTimelineClassID{
			w.UIPlacementTimelineClassIDSupervision, w.UIPlacementTimelineClassIDConversationRelay,
			w.UIPlacementTimelineClassIDPatrolFollowup, w.UIPlacementTimelineClassIDScheduledTask,
			w.UIPlacementTimelineClassIDSettledApproval, w.UIPlacementTimelineClassIDExtensionInfo,
			w.UIPlacementTimelineClassIDTaskDoneNotice,
		} {
			if got := timelinePosOf(afterSet, "global", cl); got != w.UIPlacementTimelinePositionOutside {
				t.Fatalf("global %s after set = %q, want outside", cl, got)
			}
		}
		if got := timelinePosOf(afterSet, "global", w.UIPlacementTimelineClassIDModeChange); got != w.UIPlacementTimelinePositionInside {
			t.Fatalf("global mode_change after set = %q, want inside", got)
		}
		if got := f.h.changes.Load(); got != 1 {
			t.Fatalf("layout change broadcasts after set = %d, want 1", got)
		}

		var list w.AutonomousAuditList
		auditRec := layoutAuditRequest(f.ctx, f.svc, "GET", "")
		if json.Unmarshal(auditRec.Body.Bytes(), &list) != nil || len(list.Entries) != 1 || !list.Entries[0].Reversible {
			t.Fatalf("audit list = %s", auditRec.Body.String())
		}
		rb := layoutAuditRequest(f.ctx, f.svc, "POST", "/"+string(list.Entries[0].ID)+"/rollback")
		if rb.Code != 200 {
			t.Fatalf("rollback -> %d: %s", rb.Code, rb.Body.String())
		}
		if afterCanon := canonicalLayoutWithoutRevision(t, f.layoutRaw(t)); afterCanon != beforeCanon {
			t.Fatalf("layout row mismatch after rollback:\ngot:  %s\nwant: %s", afterCanon, beforeCanon)
		}
		if !f.readFold(t) {
			t.Fatal("fold after rollback = false, want true")
		}
		if m := f.readMirrored(t); m == nil || !*m {
			t.Fatalf("mirrored_fold after rollback = %v, want true", m)
		}
		restored := f.readState(t)
		if got := timelinePosOf(restored, "global", w.UIPlacementTimelineClassIDPatrolFollowup); got != w.UIPlacementTimelinePositionOutside {
			t.Fatalf("patrol_followup after rollback = %q, want outside", got)
		}
		if got := timelinePosOf(restored, "global", w.UIPlacementTimelineClassIDSupervision); got != w.UIPlacementTimelinePositionInside {
			t.Fatalf("supervision after rollback = %q, want inside", got)
		}
		if got := f.h.changes.Load(); got != 2 {
			t.Fatalf("layout change broadcasts after rollback = %d, want 2", got)
		}
		if dup := layoutAuditRequest(f.ctx, f.svc, "POST", "/"+string(list.Entries[0].ID)+"/rollback"); dup.Code != 409 {
			t.Fatalf("duplicate rollback -> %d, want 409", dup.Code)
		}
	})

	t.Run("batch_with_other_setting_undo_restores_all", func(t *testing.T) {
		f := newAdoptedFoldFixture(t, true)
		beforeRaw := f.layoutRaw(t)
		beforeCanon := canonicalLayoutWithoutRevision(t, beforeRaw)
		origRounds := toolText(callSettingsTool(f.ctx, f.svc, "conv1", map[string]string{"action": "get", "key": "assistant.max_rework_rounds"}))

		res := callSettingsTool(f.ctx, f.svc, "conv1", map[string]any{
			"changes": []map[string]any{
				{"action": "set", "key": "assistant.main_background_folded", "value": false},
				{"action": "set", "key": "assistant.max_rework_rounds", "value": 4},
			},
		})
		if res.IsError {
			t.Fatalf("batch failed: %s", toolText(res))
		}
		if got := toolText(callSettingsTool(f.ctx, f.svc, "conv1", map[string]string{"action": "get", "key": "assistant.max_rework_rounds"})); got != "4" {
			t.Fatalf("max_rework_rounds = %q, want 4", got)
		}
		if f.readFold(t) {
			t.Fatal("fold after batch = true, want false")
		}

		var list w.AutonomousAuditList
		auditRec := layoutAuditRequest(f.ctx, f.svc, "GET", "")
		if json.Unmarshal(auditRec.Body.Bytes(), &list) != nil || len(list.Entries) != 1 || !list.Entries[0].Reversible {
			t.Fatalf("audit list = %s", auditRec.Body.String())
		}
		rb := layoutAuditRequest(f.ctx, f.svc, "POST", "/"+string(list.Entries[0].ID)+"/rollback")
		if rb.Code != 200 {
			t.Fatalf("rollback -> %d: %s", rb.Code, rb.Body.String())
		}
		if afterCanon := canonicalLayoutWithoutRevision(t, f.layoutRaw(t)); afterCanon != beforeCanon {
			t.Fatalf("layout row mismatch after batch rollback:\ngot:  %s\nwant: %s", afterCanon, beforeCanon)
		}
		if !f.readFold(t) {
			t.Fatal("fold after batch rollback = false, want true")
		}
		if m := f.readMirrored(t); m == nil || !*m {
			t.Fatalf("mirrored_fold after batch rollback = %v, want true", m)
		}
		if got := toolText(callSettingsTool(f.ctx, f.svc, "conv1", map[string]string{"action": "get", "key": "assistant.max_rework_rounds"})); got != origRounds {
			t.Fatalf("max_rework_rounds after rollback = %q, want %q", got, origRounds)
		}
	})

	t.Run("layout_modified_before_rollback_returns_conflict_without_partial_restore", func(t *testing.T) {
		for _, withBatch := range []bool{false, true} {
			name := "standalone"
			if withBatch {
				name = "batch"
			}
			t.Run(name, func(t *testing.T) {
				f := newAdoptedFoldFixture(t, true)
				var res proto.ToolResult
				if withBatch {
					res = callSettingsTool(f.ctx, f.svc, "conv1", map[string]any{
						"changes": []map[string]any{
							{"action": "set", "key": "assistant.main_background_folded", "value": false},
							{"action": "set", "key": "assistant.max_rework_rounds", "value": 4},
						},
					})
				} else {
					res = callSettingsTool(f.ctx, f.svc, "conv1", map[string]any{
						"action": "set", "key": "assistant.main_background_folded", "value": false,
					})
				}
				if res.IsError {
					t.Fatalf("write failed: %s", toolText(res))
				}

				// Mutate layout concurrently before rollback.
				cur := f.readState(t)
				patchRec := f.doPlacement(t, "PATCH", w.UIPlacementPatch{
					Owner:    cur.Layout.Owner,
					Revision: cur.Layout.Revision,
					Operations: []w.UIPlacementOp{
						{Op: w.UIPlacementOpSetTimelinePosition, Scope: "global", ClassID: w.UIPlacementTimelineClassIDModeChange, Position: w.UIPlacementTimelinePositionOutside},
					},
				})
				if patchRec.Code != 200 {
					t.Fatalf("concurrent PATCH -> %d: %s", patchRec.Code, patchRec.Body.String())
				}
				rawBeforeRollback := string(f.layoutRaw(t))

				var list w.AutonomousAuditList
				auditRec := layoutAuditRequest(f.ctx, f.svc, "GET", "")
				if json.Unmarshal(auditRec.Body.Bytes(), &list) != nil || len(list.Entries) != 1 {
					t.Fatalf("audit list = %s", auditRec.Body.String())
				}
				rb := layoutAuditRequest(f.ctx, f.svc, "POST", "/"+string(list.Entries[0].ID)+"/rollback")
				if rb.Code != 409 {
					t.Fatalf("rollback after concurrent layout edit -> %d (want 409): %s", rb.Code, rb.Body.String())
				}
				if string(f.layoutRaw(t)) != rawBeforeRollback {
					t.Fatal("layout row changed after conflict rollback")
				}
				if f.readFold(t) {
					t.Fatal("fold changed after conflict rollback (partial restore)")
				}
				if m := f.readMirrored(t); m == nil || *m {
					t.Fatalf("mirrored_fold = %v, want false", m)
				}
				if withBatch {
					if got := toolText(callSettingsTool(f.ctx, f.svc, "conv1", map[string]string{"action": "get", "key": "assistant.max_rework_rounds"})); got != "4" {
						t.Fatalf("max_rework_rounds changed after conflict rollback = %q, want 4", got)
					}
				}
			})
		}
	})

	t.Run("unchanged_fold_produces_no_undo_entry", func(t *testing.T) {
		f := newAdoptedFoldFixture(t, true)
		beforeRaw := string(f.layoutRaw(t))
		res := callSettingsTool(f.ctx, f.svc, "conv1", map[string]any{
			"action": "set", "key": "assistant.main_background_folded", "value": true,
		})
		if res.IsError || !strings.Contains(toolText(res), "unchanged") {
			t.Fatalf("unchanged set -> isError=%v %s", res.IsError, toolText(res))
		}
		if string(f.layoutRaw(t)) != beforeRaw || f.h.changes.Load() != 0 {
			t.Fatalf("unchanged fold modified layout or broadcast (changes=%d)", f.h.changes.Load())
		}
		var list w.AutonomousAuditList
		auditRec := layoutAuditRequest(f.ctx, f.svc, "GET", "")
		if json.Unmarshal(auditRec.Body.Bytes(), &list) != nil || len(list.Entries) != 0 {
			t.Fatalf("unchanged fold created audit entries: %s", auditRec.Body.String())
		}
	})

	t.Run("unadopted_fold_rollback_unchanged", func(t *testing.T) {
		f := newAdoptedFoldFixture(t, false)
		res := callSettingsTool(f.ctx, f.svc, "conv1", map[string]any{
			"action": "set", "key": "assistant.main_background_folded", "value": false,
		})
		if res.IsError || f.readFold(t) {
			t.Fatalf("unadopted set failed: isError=%v fold=%v %s", res.IsError, f.readFold(t), toolText(res))
		}
		var list w.AutonomousAuditList
		auditRec := layoutAuditRequest(f.ctx, f.svc, "GET", "")
		if json.Unmarshal(auditRec.Body.Bytes(), &list) != nil || len(list.Entries) != 1 || !list.Entries[0].Reversible {
			t.Fatalf("unadopted audit list = %s", auditRec.Body.String())
		}
		if rb := layoutAuditRequest(f.ctx, f.svc, "POST", "/"+string(list.Entries[0].ID)+"/rollback"); rb.Code != 200 || !f.readFold(t) {
			t.Fatalf("unadopted rollback -> %d fold=%v %s", rb.Code, f.readFold(t), rb.Body.String())
		}
	})
}

// TestAdoptedUnrelatedLayoutAndFoldBatch covers item B:
// - unrelated layout edit (hide thinking-block) + assistant.main_background_folded=false succeed in both orders;
// - both orders match sequential submission and commit in one transaction;
// - audit rollback restores both the layout edit and the pre-fold timeline + fold value atomically;
// - layout ops that themselves change the fold still conflict in both orders.
func TestAdoptedUnrelatedLayoutAndFoldBatch(t *testing.T) {
	const hideThinking = `{"operations":[{"op":"set_visibility","target":{"scope":"global","region_id":"core/message.process-blocks","id":"core/message.thinking-block"},"visibility":"hidden"}]}`
	const pinBackground = `{"operations":[{"op":"set_visibility","target":{"scope":"global","region_id":"core/message.process-blocks","id":"core/message.background-activity"},"visibility":"pinned"}]}`
	const hideBackground = `{"operations":[{"op":"set_visibility","target":{"scope":"global","region_id":"core/message.process-blocks","id":"core/message.background-activity"},"visibility":"hidden"}]}`

	// Sequential reference baselines in both orders: [layout, fold] and [fold, layout].
	seq1 := newAdoptedFoldFixture(t, true)
	if r := callSettingsTool(seq1.ctx, seq1.svc, "conv1", map[string]any{"action": "set", "key": settings.UIPlacementsKey, "value": json.RawMessage(hideThinking)}); r.IsError {
		t.Fatalf("seq1 layout failed: %s", toolText(r))
	}
	if r := callSettingsTool(seq1.ctx, seq1.svc, "conv1", map[string]any{"action": "set", "key": "assistant.main_background_folded", "value": false}); r.IsError {
		t.Fatalf("seq1 fold failed: %s", toolText(r))
	}
	seq2 := newAdoptedFoldFixture(t, true)
	if r := callSettingsTool(seq2.ctx, seq2.svc, "conv1", map[string]any{"action": "set", "key": "assistant.main_background_folded", "value": false}); r.IsError {
		t.Fatalf("seq2 fold failed: %s", toolText(r))
	}
	if r := callSettingsTool(seq2.ctx, seq2.svc, "conv1", map[string]any{"action": "set", "key": settings.UIPlacementsKey, "value": json.RawMessage(hideThinking)}); r.IsError {
		t.Fatalf("seq2 layout failed: %s", toolText(r))
	}
	seqSemantics := canonicalLayoutSemantics(t, seq1.layoutRaw(t))
	if got := canonicalLayoutSemantics(t, seq2.layoutRaw(t)); got != seqSemantics {
		t.Fatalf("sequential orders diverged:\nseq1: %s\nseq2: %s", seqSemantics, got)
	}

	for _, order := range []string{"layout_then_fold", "fold_then_layout"} {
		t.Run(order, func(t *testing.T) {
			f := newAdoptedFoldFixture(t, true)
			beforeCanon := canonicalLayoutWithoutRevision(t, f.layoutRaw(t))

			layoutItem := map[string]any{"action": "set", "key": settings.UIPlacementsKey, "value": json.RawMessage(hideThinking)}
			foldItem := map[string]any{"action": "set", "key": "assistant.main_background_folded", "value": false}
			changes := []map[string]any{layoutItem, foldItem}
			if order == "fold_then_layout" {
				changes = []map[string]any{foldItem, layoutItem}
			}

			res := callSettingsTool(f.ctx, f.svc, "conv1", map[string]any{"changes": changes})
			if res.IsError {
				t.Fatalf("%s failed: %s", order, toolText(res))
			}
			if got := f.h.changes.Load(); got != 1 {
				t.Fatalf("%s layout broadcasts = %d, want 1", order, got)
			}
			if gotSemantics := canonicalLayoutSemantics(t, f.layoutRaw(t)); gotSemantics != seqSemantics {
				t.Fatalf("%s layout semantics mismatch vs sequential:\ngot:  %s\nwant: %s", order, gotSemantics, seqSemantics)
			}
			after := f.readState(t)
			if vis := effectiveVisOf(after, "global", "core/message.process-blocks", "core/message.thinking-block"); vis != w.UIPlacementVisibilityHidden {
				t.Fatalf("%s thinking-block visibility = %q, want hidden", order, vis)
			}
			for _, cl := range []w.UIPlacementTimelineClassID{
				w.UIPlacementTimelineClassIDSupervision, w.UIPlacementTimelineClassIDConversationRelay,
				w.UIPlacementTimelineClassIDPatrolFollowup, w.UIPlacementTimelineClassIDScheduledTask,
				w.UIPlacementTimelineClassIDSettledApproval, w.UIPlacementTimelineClassIDExtensionInfo,
				w.UIPlacementTimelineClassIDTaskDoneNotice,
			} {
				if pos := timelinePosOf(after, "global", cl); pos != w.UIPlacementTimelinePositionOutside {
					t.Fatalf("%s global %s = %q, want outside", order, cl, pos)
				}
			}
			if pos := timelinePosOf(after, "global", w.UIPlacementTimelineClassIDModeChange); pos != w.UIPlacementTimelinePositionInside {
				t.Fatalf("%s global mode_change = %q, want inside", order, pos)
			}
			if f.readFold(t) {
				t.Fatalf("%s main_background_folded = true, want false", order)
			}
			if m := f.readMirrored(t); m == nil || *m {
				t.Fatalf("%s mirrored_fold = %v, want false", order, m)
			}

			// Audit rollback restores both thinking-block and pre-fold timeline + fold value atomically.
			var list w.AutonomousAuditList
			auditRec := layoutAuditRequest(f.ctx, f.svc, "GET", "")
			if json.Unmarshal(auditRec.Body.Bytes(), &list) != nil || len(list.Entries) != 1 || !list.Entries[0].Reversible {
				t.Fatalf("%s audit list = %s", order, auditRec.Body.String())
			}
			rb := layoutAuditRequest(f.ctx, f.svc, "POST", "/"+string(list.Entries[0].ID)+"/rollback")
			if rb.Code != 200 {
				t.Fatalf("%s rollback -> %d: %s", order, rb.Code, rb.Body.String())
			}
			if restoredCanon := canonicalLayoutWithoutRevision(t, f.layoutRaw(t)); restoredCanon != beforeCanon {
				t.Fatalf("%s layout mismatch after rollback:\ngot:  %s\nwant: %s", order, restoredCanon, beforeCanon)
			}
			if !f.readFold(t) {
				t.Fatalf("%s main_background_folded after rollback = false, want true", order)
			}
			if m := f.readMirrored(t); m == nil || !*m {
				t.Fatalf("%s mirrored_fold after rollback = %v, want true", order, m)
			}
			restored := f.readState(t)
			if pos := timelinePosOf(restored, "global", w.UIPlacementTimelineClassIDPatrolFollowup); pos != w.UIPlacementTimelinePositionOutside {
				t.Fatalf("%s patrol_followup after rollback = %q, want outside", order, pos)
			}
			if pos := timelinePosOf(restored, "global", w.UIPlacementTimelineClassIDSupervision); pos != w.UIPlacementTimelinePositionInside {
				t.Fatalf("%s supervision after rollback = %q, want inside", order, pos)
			}
			if vis := effectiveVisOf(restored, "global", "core/message.process-blocks", "core/message.thinking-block"); vis == w.UIPlacementVisibilityHidden {
				t.Fatalf("%s thinking-block remained hidden after rollback", order)
			}
		})
	}

	// Conflicting batches: when the layout op itself changes the fold value, reject in both orders with zero writes.
	for _, tc := range []struct {
		name    string
		changes []map[string]any
	}{
		{
			name: "layout_pin_bg_then_fold_false",
			changes: []map[string]any{
				{"action": "set", "key": settings.UIPlacementsKey, "value": json.RawMessage(pinBackground)},
				{"action": "set", "key": "assistant.main_background_folded", "value": false},
			},
		},
		{
			name: "fold_false_then_layout_pin_bg",
			changes: []map[string]any{
				{"action": "set", "key": "assistant.main_background_folded", "value": false},
				{"action": "set", "key": settings.UIPlacementsKey, "value": json.RawMessage(pinBackground)},
			},
		},
		{
			name: "fold_false_then_layout_hide_bg",
			changes: []map[string]any{
				{"action": "set", "key": "assistant.main_background_folded", "value": false},
				{"action": "set", "key": settings.UIPlacementsKey, "value": json.RawMessage(hideBackground)},
			},
		},
	} {
		t.Run("conflict_"+tc.name, func(t *testing.T) {
			f := newAdoptedFoldFixture(t, true)
			beforeRaw := string(f.layoutRaw(t))
			res := callSettingsTool(f.ctx, f.svc, "conv1", map[string]any{"changes": tc.changes})
			if !res.IsError || !strings.Contains(toolText(res), "conflicting background visibility changes") {
				t.Fatalf("%s -> isError=%v %s, want conflicting background visibility changes", tc.name, res.IsError, toolText(res))
			}
			if string(f.layoutRaw(t)) != beforeRaw || !f.readFold(t) || f.h.changes.Load() != 0 {
				t.Fatalf("%s mutated state on rejected conflict", tc.name)
			}
		})
	}
}
