package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type routineRelayPushHub struct {
	*fleetTestHub
	items    []proto.Item
	pushes   []assistant.Notification
	donePush chan struct{}
}

type routineRelayPushDevices struct {
	*fleetTestDevices
	pushHub     *routineRelayPushHub
	connectedAt time.Time
}

func (d *routineRelayPushDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.pushHub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: params})
}

func (d *routineRelayPushDevices) ConnectedAt(string) time.Time {
	return d.connectedAt
}

func newRoutineRelayPushHub(internalFleetAutonomy bool) *routineRelayPushHub {
	dev := assistant.Device{ID: "server", Name: "Server", Home: "/home/u", Online: true, Reachable: true}
	return &routineRelayPushHub{
		fleetTestHub: newFleetTestHub(internalFleetAutonomy, dev),
		donePush:     make(chan struct{}, 8),
		items: []proto.Item{
			{
				ID:     "u1",
				Role:   "user",
				Kind:   proto.KindText,
				Text:   "Report the result.",
				Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "leader"},
			},
			{
				ID:   "a1",
				Role: "assistant",
				Kind: proto.KindText,
				Text: "Verification passed.",
			},
		},
	}
}

func (h *routineRelayPushHub) devices() assistant.Devices {
	return &routineRelayPushDevices{
		fleetTestDevices: &fleetTestDevices{hub: h.fleetTestHub},
		pushHub:          h,
		connectedAt:      time.Now().Add(-time.Minute),
	}
}

func (h *routineRelayPushHub) setItems(items ...proto.Item) {
	h.mu.Lock()
	h.items = slices.Clone(items)
	h.mu.Unlock()
}

func (h *routineRelayPushHub) setSessions(machine string, list ...proto.Session) {
	h.mu.Lock()
	h.sessions[machine] = slices.Clone(list)
	h.mu.Unlock()
}

func (h *routineRelayPushHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.fleetTestHub.Hello(ctx)
	hello.DoneDelayMS = 5
	hello.Notify = assistantwire.NotifyTimings{DoneDelayMS: 5, LongTurnMS: 60_000}
	hello.UIPlacementsOwner = assistantwire.UIPlacementOwnerRef{
		Kind:      assistantwire.UIPlacementOwnerKindHubPublic,
		HubScope:  "example",
		ManagerID: assistantwire.AssistantID,
	}
	return hello, err
}

func (h *routineRelayPushHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceSessionItems {
		h.mu.Lock()
		items := slices.Clone(h.items)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"items": items})
	}
	return h.fleetTestHub.DeviceCall(ctx, call)
}

func (h *routineRelayPushHub) NotifyRequest(_ context.Context, req assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.mu.Lock()
	h.pushes = append(h.pushes, req.Notification)
	h.mu.Unlock()
	if req.Notification.Kind == assistantwire.NotifyDone {
		select {
		case h.donePush <- struct{}{}:
		default:
		}
	}
	return assistant.NotifyResult{}, nil
}

func (h *routineRelayPushHub) donePushCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, p := range h.pushes {
		if p.Kind == assistantwire.NotifyDone {
			n++
		}
	}
	return n
}

func (h *routineRelayPushHub) resetPushes() {
	h.mu.Lock()
	h.pushes = nil
	h.mu.Unlock()
}

type routineRelayRevisionStore struct {
	*fleetTestStore
	rmu          sync.Mutex
	injected     bool
	onFirstWrite func()
	onAfterWrite func()
}

var _ settings.RevisionStore = (*routineRelayRevisionStore)(nil)

func newRoutineRelayRevisionStore() *routineRelayRevisionStore {
	return &routineRelayRevisionStore{fleetTestStore: newFleetTestStore()}
}

func (s *routineRelayRevisionStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	revs, err := s.MemStore.SettingsWithRevisions(ctx, map[string]any{key: out})
	if err != nil {
		return 0, false, err
	}
	_, found := s.MemStore.Raw(key)
	return revs[key], found, nil
}

func (s *routineRelayRevisionStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	s.rmu.Lock()
	shouldInject := !s.injected && values != nil && values[settings.ProfileKey] != nil
	if shouldInject {
		s.injected = true
	}
	hook := s.onFirstWrite
	after := s.onAfterWrite
	s.rmu.Unlock()
	if shouldInject && hook != nil {
		hook()
	}
	revs, ok, err := s.MemStore.CompareSettingsRevisions(ctx, expected, values)
	if err == nil && ok && values != nil && values[settings.ProfileKey] != nil && after != nil {
		after()
	}
	return revs, ok, err
}

func relayBoolLabel(v *bool) string {
	if v == nil {
		return "nil"
	}
	if *v {
		return "true"
	}
	return "false"
}

func relayBoolEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func relayReadStoredProfile(t *testing.T, st *routineRelayRevisionStore) (assistant.Settings, map[string]json.RawMessage) {
	t.Helper()
	raw, ok := st.Raw(settings.ProfileKey)
	if !ok {
		t.Fatalf("settings key %q missing", settings.ProfileKey)
	}
	var cfg assistant.Settings
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal Settings: %v (raw=%s)", err, raw)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal object: %v (raw=%s)", err, raw)
	}
	return cfg, obj
}

func relayDoHTTP(t *testing.T, svc *assistant.Service, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(assistantwire.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func relayPutAssistant(t *testing.T, svc *assistant.Service, body string) {
	t.Helper()
	rec := relayDoHTTP(t, svc, http.MethodPut, "/api/v1/assistant", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/assistant %s -> %d: %s", body, rec.Code, rec.Body.String())
	}
}

func relayGetAssistant(t *testing.T, svc *assistant.Service) map[string]json.RawMessage {
	t.Helper()
	rec := relayDoHTTP(t, svc, http.MethodGet, "/api/v1/assistant", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant -> %d: %s", rec.Code, rec.Body.String())
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &obj); err != nil {
		t.Fatalf("decode GET /api/v1/assistant: %v", err)
	}
	return obj
}

// observeRoutineRelayPush runs one working -> done transition for main-1 and returns whether
// an ordinary finished notification was emitted (false = quiet/suppressed, true = pushed).
func observeRoutineRelayPush(t *testing.T, st assistant.Store, seed assistant.Settings, migrateFirst bool, afterMigrate func(*assistant.Service, *routineRelayPushHub)) bool {
	t.Helper()
	ctx := context.Background()
	hub := newRoutineRelayPushHub(false)
	work := proto.Session{
		SessionID: "main-1",
		Title:     "Main",
		Cwd:       "/home/u/.persona/assistant",
		Assistant: true,
		Agent:     "codex",
		Status:    proto.StatusWorking,
	}
	hub.setSessions("server", work)
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: hub.devices(),
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    safeBatchLogf(t),
	})
	defer svc.Close()
	if migrateFirst {
		svc.MigrateRoutineRelayPushQuiet(ctx)
	}
	if afterMigrate != nil {
		afterMigrate(svc, hub)
	}
	sendSessions := func(s proto.Session) {
		hub.setSessions("server", s)
		raw, err := json.Marshal(map[string]any{"sessions": []proto.Session{s}})
		if err != nil {
			t.Fatal(err)
		}
		svc.NodeEvent("server", "sessions.changed", raw)
	}
	sendSessions(work)
	done := work
	done.Status = proto.StatusDone
	done.LastText = "Verification passed."
	done.UpdatedAt = time.Now()
	sendSessions(done)
	select {
	case <-hub.donePush:
		return true
	case <-time.After(150 * time.Millisecond):
		return hub.donePushCount() > 0
	}
}

func TestRoutineRelayPushMigrationMatrixAndIdempotency(t *testing.T) {
	ctx := context.Background()
	boolStates := []*bool{nil, new(false), new(true)}
	for _, relay := range boolStates {
		for _, folded := range boolStates {
			for _, strictMain := range []bool{false, true} {
				name := "relay=" + relayBoolLabel(relay) + "/folded=" + relayBoolLabel(folded) + "/strict=" + relayBoolLabel(new(strictMain))
				t.Run(name, func(t *testing.T) {
					seed := assistant.Settings{
						MachineID:                     "server",
						Main:                          "main-1",
						FoldRoutineRelayReplies:       relay,
						MainBackgroundFolded:          folded,
						MainBackgroundToNotifications: new(strictMain),
					}
					wantQuietPush := (relay != nil && *relay) && (folded == nil || *folded)
					wantPushed := !(wantQuietPush || strictMain)

					// Pre-migration eligibility (RoutineRelayPushQuiet is nil -> legacy coupled condition).
					stPre := newRoutineRelayRevisionStore()
					if err := stPre.PutSetting(ctx, settings.ProfileKey, seed); err != nil {
						t.Fatal(err)
					}
					if got := observeRoutineRelayPush(t, stPre, seed, false, nil); got != wantPushed {
						t.Fatalf("pre-migration pushed = %v, want %v", got, wantPushed)
					}

					// Post-migration eligibility must match pre-migration exactly without touching FoldRoutineRelayReplies.
					st := newRoutineRelayRevisionStore()
					if err := st.PutSetting(ctx, settings.ProfileKey, seed); err != nil {
						t.Fatal(err)
					}
					if got := observeRoutineRelayPush(t, st, seed, true, func(svc *assistant.Service, _ *routineRelayPushHub) {
						saved, rawObj := relayReadStoredProfile(t, st)
						if saved.RoutineRelayPushQuiet == nil || *saved.RoutineRelayPushQuiet != wantQuietPush {
							t.Fatalf("RoutineRelayPushQuiet = %s, want %v", relayBoolLabel(saved.RoutineRelayPushQuiet), wantQuietPush)
						}
						if !relayBoolEqual(saved.FoldRoutineRelayReplies, relay) {
							t.Fatalf("migration rewrote FoldRoutineRelayReplies: got %s, want %s", relayBoolLabel(saved.FoldRoutineRelayReplies), relayBoolLabel(relay))
						}
						if !relayBoolEqual(saved.MainBackgroundFolded, folded) {
							t.Fatalf("migration rewrote MainBackgroundFolded: got %s, want %s", relayBoolLabel(saved.MainBackgroundFolded), relayBoolLabel(folded))
						}
						if _, ok := rawObj["routine_relay_push_quiet"]; !ok {
							t.Fatalf("routine_relay_push_quiet missing from stored profile JSON: %v", rawObj)
						}
						if view := relayGetAssistant(t, svc); view["routine_relay_push_quiet"] != nil {
							t.Fatalf("GET /api/v1/assistant leaked routine_relay_push_quiet: %s", view["routine_relay_push_quiet"])
						}
						// Repeated startup migration must be a no-op (no write, no revision bump).
						putsAfterFirst := st.Puts()
						revAfterFirst, _, err := st.SettingWithRevision(ctx, settings.ProfileKey, &assistant.Settings{})
						if err != nil {
							t.Fatal(err)
						}
						svc.MigrateRoutineRelayPushQuiet(ctx)
						revAfterSecond, _, err := st.SettingWithRevision(ctx, settings.ProfileKey, &assistant.Settings{})
						if err != nil {
							t.Fatal(err)
						}
						if st.Puts() != putsAfterFirst || revAfterSecond != revAfterFirst {
							t.Fatalf("repeated migration wrote settings: puts %d->%d rev %d->%d", putsAfterFirst, st.Puts(), revAfterFirst, revAfterSecond)
						}
					}); got != wantPushed {
						t.Fatalf("post-migration pushed = %v, want %v", got, wantPushed)
					}

					// Flipping MainBackgroundFolded after migration must NOT change push eligibility or trigger re-migration.
					flippedFold := folded != nil && !*folded
					if got := observeRoutineRelayPush(t, st, seed, false, func(svc *assistant.Service, _ *routineRelayPushHub) {
						relayPutAssistant(t, svc, `{"main_background_folded":`+relayBoolLabel(new(flippedFold))+`}`)
						svc.MigrateRoutineRelayPushQuiet(ctx)
						afterFlip, _ := relayReadStoredProfile(t, st)
						if afterFlip.RoutineRelayPushQuiet == nil || *afterFlip.RoutineRelayPushQuiet != wantQuietPush {
							t.Fatalf("RoutineRelayPushQuiet drifted after fold flip: got %s, want %v", relayBoolLabel(afterFlip.RoutineRelayPushQuiet), wantQuietPush)
						}
					}); got != wantPushed {
						t.Fatalf("post-fold-flip pushed = %v, want %v", got, wantPushed)
					}
				})
			}
		}
	}
}

func TestRoutineRelayPushStartupRunMigrates(t *testing.T) {
	ctx := context.Background()
	st := newRoutineRelayRevisionStore()
	if err := st.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
		MachineID:               "server",
		Main:                    "main-1",
		FoldRoutineRelayReplies: new(true),
		MainBackgroundFolded:    new(false),
	}); err != nil {
		t.Fatal(err)
	}
	committed := make(chan struct{}, 1)
	st.onAfterWrite = func() {
		select {
		case committed <- struct{}{}:
		default:
		}
	}
	hub := newRoutineRelayPushHub(false)
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    safeBatchLogf(t),
	})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Run(runCtx)
	}()
	select {
	case <-committed:
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("Service.Run did not commit startup migration for routine_relay_push_quiet")
	}
	cancel()
	<-done
	saved, _ := relayReadStoredProfile(t, st)
	if saved.RoutineRelayPushQuiet == nil {
		t.Fatal("Service.Run did not persist RoutineRelayPushQuiet")
	}
	if *saved.RoutineRelayPushQuiet {
		t.Fatalf("Service.Run migrated RoutineRelayPushQuiet = true, want false")
	}
}

func TestRoutineRelayPushDecoupledFromBackgroundFoldAndLayout(t *testing.T) {
	ctx := context.Background()
	st := newRoutineRelayRevisionStore()
	seed := assistant.Settings{
		MachineID:               "server",
		Main:                    "main-1",
		FoldRoutineRelayReplies: new(true),
		MainBackgroundFolded:    new(true),
	}
	if err := st.PutSetting(ctx, settings.ProfileKey, seed); err != nil {
		t.Fatal(err)
	}
	// Migrate -> RoutineRelayPushQuiet = true (quiet, not pushed).
	if pushed := observeRoutineRelayPush(t, st, seed, true, nil); pushed {
		t.Fatal("expected quiet push after migration with both switches on")
	}
	// 1. PUT main_background_folded=false leaves push quiet.
	if pushed := observeRoutineRelayPush(t, st, seed, false, func(svc *assistant.Service, _ *routineRelayPushHub) {
		relayPutAssistant(t, svc, `{"main_background_folded":false}`)
	}); pushed {
		t.Fatal("PUT main_background_folded=false changed routine relay push eligibility")
	}
	// 2. Layout bridge JSON merge of main_background_folded leaves push quiet.
	if _, err := st.UpdateSetting(ctx, settings.ProfileKey, func(current json.RawMessage) (json.RawMessage, error) {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(current, &m); err != nil {
			return nil, err
		}
		m["main_background_folded"] = json.RawMessage("true")
		return json.Marshal(m)
	}); err != nil {
		t.Fatal(err)
	}
	if pushed := observeRoutineRelayPush(t, st, seed, false, nil); pushed {
		t.Fatal("layout bridge update changed routine relay push eligibility")
	}
	// 3. Direct PUT of routine_relay_push_quiet is ignored.
	if pushed := observeRoutineRelayPush(t, st, seed, false, func(svc *assistant.Service, _ *routineRelayPushHub) {
		relayPutAssistant(t, svc, `{"routine_relay_push_quiet":false}`)
		saved, _ := relayReadStoredProfile(t, st)
		if saved.RoutineRelayPushQuiet == nil || !*saved.RoutineRelayPushQuiet {
			t.Fatalf("direct PUT mutated RoutineRelayPushQuiet: %s", relayBoolLabel(saved.RoutineRelayPushQuiet))
		}
	}); pushed {
		t.Fatal("direct PUT routine_relay_push_quiet changed push eligibility")
	}

	// 4. Timeline takeover, post-takeover fold change, and takeover undo all leave
	// routine_relay_push_quiet, fold_routine_relay_replies, and push eligibility unchanged.
	const timelinePath = assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"
	doPlacement := func(svc *assistant.Service, method string, body any) *httptest.ResponseRecorder {
		var raw string
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			raw = string(b)
		}
		req := httptest.NewRequest(method, timelinePath, bytes.NewBufferString(raw))
		if raw != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set(assistantwire.RoleHeader, "full")
		req.Header.Set(assistantwire.UIPlacementHubHeader, "example")
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		return rec
	}
	assertPushFlagsUnchanged := func(step string, wantFold bool) {
		saved, _ := relayReadStoredProfile(t, st)
		if saved.RoutineRelayPushQuiet == nil || !*saved.RoutineRelayPushQuiet {
			t.Fatalf("%s mutated RoutineRelayPushQuiet: %s", step, relayBoolLabel(saved.RoutineRelayPushQuiet))
		}
		if saved.FoldRoutineRelayReplies == nil || !*saved.FoldRoutineRelayReplies {
			t.Fatalf("%s mutated FoldRoutineRelayReplies: %s", step, relayBoolLabel(saved.FoldRoutineRelayReplies))
		}
		if saved.MainBackgroundFolded == nil || *saved.MainBackgroundFolded != wantFold {
			t.Fatalf("%s MainBackgroundFolded = %s, want %v", step, relayBoolLabel(saved.MainBackgroundFolded), wantFold)
		}
	}

	// 4a. Take over timeline (seeding from fold=false and moving supervision inside to flip fold -> true in the same batch).
	var takenRev assistantwire.UIPlacementRevision
	var owner assistantwire.UIPlacementOwnerRef
	if pushed := observeRoutineRelayPush(t, st, seed, false, func(svc *assistant.Service, _ *routineRelayPushHub) {
		getRec := doPlacement(svc, http.MethodGet, nil)
		if getRec.Code != http.StatusOK {
			t.Fatalf("GET placements -> %d: %s", getRec.Code, getRec.Body.String())
		}
		var state assistantwire.UIPlacementState
		if err := json.Unmarshal(getRec.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		owner = state.Layout.Owner
		// Seed from fold=false via PUT first so a single trailing edit flips derived fold false -> true during takeover.
		relayPutAssistant(t, svc, `{"main_background_folded":false}`)
		patchRec := doPlacement(svc, http.MethodPatch, assistantwire.UIPlacementPatch{
			Owner:    owner,
			Revision: state.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{
				{
					Op:                   assistantwire.UIPlacementOpTakeOverTimeline,
					Revision:             state.Layout.Revision,
					RecommendationDigest: state.Recommendation.Digest,
				},
				{
					Op:       assistantwire.UIPlacementOpSetTimelinePosition,
					Scope:    "global",
					ClassID:  assistantwire.UIPlacementTimelineClassIDSupervision,
					Position: assistantwire.UIPlacementTimelinePositionInside,
				},
			},
		})
		if patchRec.Code != http.StatusOK {
			t.Fatalf("take_over_timeline -> %d: %s", patchRec.Code, patchRec.Body.String())
		}
		var receipt assistantwire.UIPlacementReceipt
		if err := json.Unmarshal(patchRec.Body.Bytes(), &receipt); err != nil {
			t.Fatal(err)
		}
		if receipt.Layout.Timeline == nil || !receipt.Layout.Timeline.Adopted || receipt.ProtectedUndo == nil {
			t.Fatalf("take_over_timeline receipt missing adopted/protected_undo: %+v", receipt)
		}
		takenRev = receipt.Layout.Revision
		assertPushFlagsUnchanged("take_over_timeline", true)
	}); pushed {
		t.Fatal("take_over_timeline changed routine relay push eligibility")
	}

	// 4b. Undo first takeover -> restores unadopted layout and pre-takeover fold=false without changing push flags or eligibility.
	if pushed := observeRoutineRelayPush(t, st, seed, false, func(svc *assistant.Service, _ *routineRelayPushHub) {
		undoRec := doPlacement(svc, http.MethodPatch, assistantwire.UIPlacementPatch{
			Owner:    owner,
			Revision: takenRev,
			Operations: []assistantwire.UIPlacementOp{
				{Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: takenRev},
			},
		})
		if undoRec.Code != http.StatusOK {
			t.Fatalf("undo_grouped_adoption -> %d: %s", undoRec.Code, undoRec.Body.String())
		}
		var receipt assistantwire.UIPlacementReceipt
		if err := json.Unmarshal(undoRec.Body.Bytes(), &receipt); err != nil {
			t.Fatal(err)
		}
		if receipt.Layout.Timeline == nil || receipt.Layout.Timeline.Adopted {
			t.Fatalf("undo_grouped_adoption did not restore unadopted timeline: %+v", receipt.Layout.Timeline)
		}
		assertPushFlagsUnchanged("undo_grouped_adoption", false)
	}); pushed {
		t.Fatal("undo_grouped_adoption changed routine relay push eligibility")
	}

	// 4c. Take over again and flip fold after takeover (both via PUT main_background_folded and via timeline edit).
	if pushed := observeRoutineRelayPush(t, st, seed, false, func(svc *assistant.Service, _ *routineRelayPushHub) {
		getRec := doPlacement(svc, http.MethodGet, nil)
		if getRec.Code != http.StatusOK {
			t.Fatalf("GET placements before re-takeover -> %d: %s", getRec.Code, getRec.Body.String())
		}
		var state assistantwire.UIPlacementState
		if err := json.Unmarshal(getRec.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		patchRec := doPlacement(svc, http.MethodPatch, assistantwire.UIPlacementPatch{
			Owner:    state.Layout.Owner,
			Revision: state.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{{
				Op:                   assistantwire.UIPlacementOpTakeOverTimeline,
				Revision:             state.Layout.Revision,
				RecommendationDigest: state.Recommendation.Digest,
			}},
		})
		if patchRec.Code != http.StatusOK {
			t.Fatalf("second take_over_timeline -> %d: %s", patchRec.Code, patchRec.Body.String())
		}
		// Flip fold false -> true via unified legacy PUT on adopted timeline.
		relayPutAssistant(t, svc, `{"main_background_folded":true}`)
		assertPushFlagsUnchanged("post-takeover PUT fold=true", true)
		// Flip fold true -> false via unified legacy PUT on adopted timeline.
		relayPutAssistant(t, svc, `{"main_background_folded":false}`)
		assertPushFlagsUnchanged("post-takeover PUT fold=false", false)
		// Mixed batch [background-activity=hidden, mode_change=inside] and [background-activity=pinned, supervision=inside]
		// plus undo must keep routine_relay_push_quiet and fold_routine_relay_replies unchanged.
		curRec := doPlacement(svc, http.MethodGet, nil)
		if curRec.Code != http.StatusOK {
			t.Fatalf("GET placements before mixed batch -> %d: %s", curRec.Code, curRec.Body.String())
		}
		var curState assistantwire.UIPlacementState
		if err := json.Unmarshal(curRec.Body.Bytes(), &curState); err != nil {
			t.Fatal(err)
		}
		mixRec := doPlacement(svc, http.MethodPatch, assistantwire.UIPlacementPatch{
			Owner:    curState.Layout.Owner,
			Revision: curState.Layout.Revision,
			PresetID: "compact_focus",
			Operations: []assistantwire.UIPlacementOp{
				{
					Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
					Revision:             curState.Layout.Revision,
					RecommendationDigest: curState.Recommendation.Digest,
					Confirmed: []assistantwire.UIPlacementConfirmation{{
						Target: assistantwire.UIPlacementTarget{Scope: "global", RegionID: "core/message.process-blocks", ID: "core/message.background-activity"},
						Leaf:   assistantwire.UIPlacementLeafBinding,
					}},
				},
				{
					Op:         assistantwire.UIPlacementOpSetVisibility,
					Target:     &assistantwire.UIPlacementTarget{Scope: "global", RegionID: "core/message.process-blocks", ID: "core/message.background-activity"},
					Visibility: assistantwire.UIPlacementVisibilityHidden,
				},
				{
					Op:       assistantwire.UIPlacementOpSetTimelinePosition,
					Scope:    "global",
					ClassID:  assistantwire.UIPlacementTimelineClassIDModeChange,
					Position: assistantwire.UIPlacementTimelinePositionInside,
				},
			},
		})
		if mixRec.Code != http.StatusOK {
			t.Fatalf("mixed fold+timeline PATCH -> %d: %s", mixRec.Code, mixRec.Body.String())
		}
		var mixReceipt assistantwire.UIPlacementReceipt
		if err := json.Unmarshal(mixRec.Body.Bytes(), &mixReceipt); err != nil {
			t.Fatal(err)
		}
		assertPushFlagsUnchanged("post-takeover mixed fold+timeline PATCH", true)
		undoMix := doPlacement(svc, http.MethodPatch, assistantwire.UIPlacementPatch{
			Owner:    curState.Layout.Owner,
			Revision: mixReceipt.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{
				{Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: mixReceipt.Layout.Revision},
			},
		})
		if undoMix.Code != http.StatusOK {
			t.Fatalf("undo mixed fold+timeline PATCH -> %d: %s", undoMix.Code, undoMix.Body.String())
		}
		assertPushFlagsUnchanged("undo mixed fold+timeline PATCH", false)
	}); pushed {
		t.Fatal("post-takeover fold change altered routine relay push eligibility")
	}
}

func TestRoutineRelayPushSyncedAcrossAllWritePaths(t *testing.T) {
	ctx := context.Background()

	t.Run("put_assistant", func(t *testing.T) {
		st := newRoutineRelayRevisionStore()
		seed := assistant.Settings{
			MachineID:               "server",
			Main:                    "main-1",
			MainBackgroundFolded:    new(false),
			FoldRoutineRelayReplies: new(true),
		}
		if err := st.PutSetting(ctx, settings.ProfileKey, seed); err != nil {
			t.Fatal(err)
		}
		if pushed := observeRoutineRelayPush(t, st, seed, true, nil); !pushed {
			t.Fatal("migrated relay=true + fold=false must keep notifications enabled")
		}
		// Same-value PUT (true -> true) must not flip the migrated push preference to quiet.
		if pushed := observeRoutineRelayPush(t, st, seed, false, func(svc *assistant.Service, _ *routineRelayPushHub) {
			relayPutAssistant(t, svc, `{"fold_routine_relay_replies":true}`)
			saved, _ := relayReadStoredProfile(t, st)
			if saved.RoutineRelayPushQuiet == nil || *saved.RoutineRelayPushQuiet {
				t.Fatalf("same-value PUT true mutated RoutineRelayPushQuiet: %s", relayBoolLabel(saved.RoutineRelayPushQuiet))
			}
		}); !pushed {
			t.Fatal("same-value PUT fold_routine_relay_replies=true must not suppress notifications")
		}
		// Toggling off and then back on changes the effective value and syncs RoutineRelayPushQuiet.
		if pushed := observeRoutineRelayPush(t, st, seed, false, func(svc *assistant.Service, _ *routineRelayPushHub) {
			relayPutAssistant(t, svc, `{"fold_routine_relay_replies":false}`)
			saved, _ := relayReadStoredProfile(t, st)
			if saved.RoutineRelayPushQuiet == nil || *saved.RoutineRelayPushQuiet {
				t.Fatalf("PUT false did not keep RoutineRelayPushQuiet=false: %s", relayBoolLabel(saved.RoutineRelayPushQuiet))
			}
		}); !pushed {
			t.Fatal("expected normal push after PUT fold_routine_relay_replies=false")
		}
		if pushed := observeRoutineRelayPush(t, st, seed, false, func(svc *assistant.Service, _ *routineRelayPushHub) {
			relayPutAssistant(t, svc, `{"fold_routine_relay_replies":true}`)
			saved, _ := relayReadStoredProfile(t, st)
			if saved.RoutineRelayPushQuiet == nil || !*saved.RoutineRelayPushQuiet {
				t.Fatalf("PUT true after false did not sync RoutineRelayPushQuiet: %s", relayBoolLabel(saved.RoutineRelayPushQuiet))
			}
		}); pushed {
			t.Fatal("expected quiet push after PUT fold_routine_relay_replies=true following false")
		}
		if pushed := observeRoutineRelayPush(t, st, seed, false, func(svc *assistant.Service, _ *routineRelayPushHub) {
			relayPutAssistant(t, svc, `{"fold_routine_relay_replies":false}`)
			saved, _ := relayReadStoredProfile(t, st)
			if saved.RoutineRelayPushQuiet == nil || *saved.RoutineRelayPushQuiet {
				t.Fatalf("PUT false after true did not sync RoutineRelayPushQuiet: %s", relayBoolLabel(saved.RoutineRelayPushQuiet))
			}
		}); !pushed {
			t.Fatal("expected normal push after PUT fold_routine_relay_replies=false following true")
		}
	})

	t.Run("settings_tool_single_and_restore", func(t *testing.T) {
		st := newRoutineRelayRevisionStore()
		seed := assistant.Settings{
			MachineID:             "server",
			Main:                  "main-1",
			MainBackgroundFolded:  new(false),
			RoutineRelayPushQuiet: new(false),
		}
		if err := st.PutSetting(ctx, settings.ProfileKey, seed); err != nil {
			t.Fatal(err)
		}
		hub := newRoutineRelayPushHub(true)
		hub.setItems(proto.Item{ID: "u0", Role: "user", Kind: proto.KindText, Text: "Update setting."})
		hub.setSessions("server", proto.Session{
			SessionID: "main-1",
			MachineID: "server",
			Assistant: true,
			Status:    proto.StatusIdle,
			Cwd:       "/home/u/code",
		})
		svc := assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    safeBatchLogf(t),
		})
		toolCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()

		res := svc.Tool(toolCtx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.fold_routine_relay_replies","value":true}`),
		})
		if res.IsError {
			t.Fatalf("persona_settings set true failed: %+v", res)
		}
		saved, _ := relayReadStoredProfile(t, st)
		if saved.FoldRoutineRelayReplies == nil || !*saved.FoldRoutineRelayReplies || saved.RoutineRelayPushQuiet == nil || !*saved.RoutineRelayPushQuiet {
			t.Fatalf("set true did not sync both fields: fold=%s push=%s", relayBoolLabel(saved.FoldRoutineRelayReplies), relayBoolLabel(saved.RoutineRelayPushQuiet))
		}
		if pushed := observeRoutineRelayPush(t, st, seed, false, nil); pushed {
			t.Fatal("expected quiet push after persona_settings set true")
		}

		// Execute the recorded restore arguments from the reversible audit entry.
		auditRec, ok := st.lastAudit()
		if !ok || auditRec.outcome != "saved" {
			t.Fatalf("expected saved reversible audit record, got ok=%v rec=%+v", ok, auditRec)
		}
		var audit struct {
			Restore struct {
				Arguments json.RawMessage `json:"arguments"`
			} `json:"restore"`
		}
		if err := json.Unmarshal(auditRec.ix.ToolInput, &audit); err != nil {
			t.Fatal(err)
		}
		restoreRes := svc.Tool(toolCtx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "main-1",
			Arguments: audit.Restore.Arguments,
		})
		if restoreRes.IsError {
			t.Fatalf("persona_settings restore failed: %+v (args=%s)", restoreRes, audit.Restore.Arguments)
		}
		saved, _ = relayReadStoredProfile(t, st)
		if saved.FoldRoutineRelayReplies == nil || *saved.FoldRoutineRelayReplies || saved.RoutineRelayPushQuiet == nil || *saved.RoutineRelayPushQuiet {
			t.Fatalf("restore did not sync both fields: fold=%s push=%s", relayBoolLabel(saved.FoldRoutineRelayReplies), relayBoolLabel(saved.RoutineRelayPushQuiet))
		}
		if pushed := observeRoutineRelayPush(t, st, seed, false, nil); !pushed {
			t.Fatal("expected normal push after restore")
		}
	})

	t.Run("settings_tool_batch", func(t *testing.T) {
		st := newRoutineRelayRevisionStore()
		seed := assistant.Settings{
			MachineID:             "server",
			Main:                  "main-1",
			MainBackgroundFolded:  new(true),
			RoutineRelayPushQuiet: new(false),
			OrchestrationPolicy:   "autonomous",
		}
		if err := st.PutSetting(ctx, settings.ProfileKey, seed); err != nil {
			t.Fatal(err)
		}
		hub := newRoutineRelayPushHub(false)
		hub.setSessions("server", proto.Session{SessionID: "main-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/code"})
		svc := assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    safeBatchLogf(t),
		})
		res := svc.Tool(ctx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.main_background_folded","value":false},{"action":"set","key":"assistant.fold_routine_relay_replies","value":true}]}`),
		})
		if res.IsError {
			t.Fatalf("batch failed: %+v", res)
		}
		saved, _ := relayReadStoredProfile(t, st)
		if saved.MainBackgroundFolded == nil || *saved.MainBackgroundFolded {
			t.Fatalf("batch did not save main_background_folded=false: %s", relayBoolLabel(saved.MainBackgroundFolded))
		}
		if saved.FoldRoutineRelayReplies == nil || !*saved.FoldRoutineRelayReplies || saved.RoutineRelayPushQuiet == nil || !*saved.RoutineRelayPushQuiet {
			t.Fatalf("batch did not sync RoutineRelayPushQuiet: fold=%s push=%s", relayBoolLabel(saved.FoldRoutineRelayReplies), relayBoolLabel(saved.RoutineRelayPushQuiet))
		}
		if pushed := observeRoutineRelayPush(t, st, seed, false, nil); pushed {
			t.Fatal("expected quiet push after batch set true")
		}
	})

	t.Run("autonomy_rollback", func(t *testing.T) {
		st := newRoutineRelayRevisionStore()
		seed := assistant.Settings{
			MachineID:             "server",
			Main:                  "main-1",
			MainBackgroundFolded:  new(false),
			RoutineRelayPushQuiet: new(false),
			OrchestrationPolicy:   "autonomous",
		}
		if err := st.PutSetting(ctx, settings.ProfileKey, seed); err != nil {
			t.Fatal(err)
		}
		hub := newRoutineRelayPushHub(false)
		hub.setSessions("server", proto.Session{SessionID: "main-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/code"})
		svc := assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    safeBatchLogf(t),
		})
		res := svc.Tool(ctx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.fold_routine_relay_replies","value":true}`),
		})
		if res.IsError {
			t.Fatalf("autonomous set failed: %+v", res)
		}
		if pushed := observeRoutineRelayPush(t, st, seed, false, nil); pushed {
			t.Fatal("expected quiet push after autonomous set true")
		}

		listRec := relayDoHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit", "")
		if listRec.Code != http.StatusOK {
			t.Fatalf("audit list -> %d: %s", listRec.Code, listRec.Body.String())
		}
		var list assistantwire.AutonomousAuditList
		if err := json.Unmarshal(listRec.Body.Bytes(), &list); err != nil || len(list.Entries) == 0 {
			t.Fatalf("audit list decode: %+v err=%v", list, err)
		}
		rbRec := relayDoHTTP(t, svc, http.MethodPost, "/api/v1/assistant/autonomy/audit/"+string(list.Entries[0].ID)+"/rollback", "")
		if rbRec.Code != http.StatusOK {
			t.Fatalf("rollback -> %d: %s", rbRec.Code, rbRec.Body.String())
		}
		saved, _ := relayReadStoredProfile(t, st)
		if saved.FoldRoutineRelayReplies != nil || saved.RoutineRelayPushQuiet == nil || *saved.RoutineRelayPushQuiet {
			t.Fatalf("autonomy rollback did not revert both fields: fold=%s push=%s", relayBoolLabel(saved.FoldRoutineRelayReplies), relayBoolLabel(saved.RoutineRelayPushQuiet))
		}
		if pushed := observeRoutineRelayPush(t, st, seed, false, nil); !pushed {
			t.Fatal("expected normal push after autonomy rollback")
		}
	})

	t.Run("template_settings", func(t *testing.T) {
		st := newRoutineRelayRevisionStore()
		seed := assistant.Settings{
			MachineID:             "server",
			Main:                  "main-1",
			MainBackgroundFolded:  new(false),
			RoutineRelayPushQuiet: new(false),
		}
		if err := st.PutSetting(ctx, settings.ProfileKey, seed); err != nil {
			t.Fatal(err)
		}
		hub := newRoutineRelayPushHub(false)
		svc := assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    safeBatchLogf(t),
		})
		rec := relayDoHTTP(t, svc, http.MethodPost, "/api/v1/templates/settings", `{"settings":[{"key":"assistant.fold_routine_relay_replies","value":true}]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("template settings -> %d: %s", rec.Code, rec.Body.String())
		}
		saved, _ := relayReadStoredProfile(t, st)
		if saved.RoutineRelayPushQuiet == nil || !*saved.RoutineRelayPushQuiet {
			t.Fatalf("template settings did not sync RoutineRelayPushQuiet: %s", relayBoolLabel(saved.RoutineRelayPushQuiet))
		}
		if pushed := observeRoutineRelayPush(t, st, seed, false, nil); pushed {
			t.Fatal("expected quiet push after template settings true")
		}
	})
}

func TestRoutineRelayPushLegacyDowngradeReMigrates(t *testing.T) {
	ctx := context.Background()

	t.Run("preserved_unknown_field_toggle_off_restores_push", func(t *testing.T) {
		st := newRoutineRelayRevisionStore()
		seed := assistant.Settings{
			MachineID:               "server",
			Main:                    "main-1",
			FoldRoutineRelayReplies: new(true),
			MainBackgroundFolded:    new(true),
		}
		if err := st.PutSetting(ctx, settings.ProfileKey, seed); err != nil {
			t.Fatal(err)
		}
		if pushed := observeRoutineRelayPush(t, st, seed, true, nil); pushed {
			t.Fatal("expected quiet push after initial migration")
		}

		// Real older server uses settingshape.Preserving, so unknown routine_relay_push_quiet stays true when the user
		// turns fold_routine_relay_replies off on the older version.
		st.SetRaw(settings.ProfileKey, []byte(`{"machine_id":"server","main":"main-1","fold_routine_relay_replies":false,"main_background_folded":true,"routine_relay_push_quiet":true}`))

		// Re-upgrading must not suppress notifications even though routine_relay_push_quiet is still true.
		if pushed := observeRoutineRelayPush(t, st, seed, true, nil); !pushed {
			t.Fatal("expected normal push after downgrade toggle-off and re-upgrade")
		}
	})

	t.Run("missing_field_remigrates", func(t *testing.T) {
		st := newRoutineRelayRevisionStore()
		seed := assistant.Settings{
			MachineID:               "server",
			Main:                    "main-1",
			FoldRoutineRelayReplies: new(true),
			MainBackgroundFolded:    new(true),
		}
		if err := st.PutSetting(ctx, settings.ProfileKey, seed); err != nil {
			t.Fatal(err)
		}
		if pushed := observeRoutineRelayPush(t, st, seed, true, nil); pushed {
			t.Fatal("expected quiet push after initial migration")
		}

		// When routine_relay_push_quiet is absent, startup migration recomputes from current values without rewriting
		// FoldRoutineRelayReplies.
		st.SetRaw(settings.ProfileKey, []byte(`{"machine_id":"server","main":"main-1","fold_routine_relay_replies":true,"main_background_folded":false}`))

		if pushed := observeRoutineRelayPush(t, st, seed, true, func(_ *assistant.Service, _ *routineRelayPushHub) {
			saved, _ := relayReadStoredProfile(t, st)
			if saved.RoutineRelayPushQuiet == nil || *saved.RoutineRelayPushQuiet {
				t.Fatalf("re-migration after missing field = %s, want false", relayBoolLabel(saved.RoutineRelayPushQuiet))
			}
			if saved.FoldRoutineRelayReplies == nil || !*saved.FoldRoutineRelayReplies {
				t.Fatalf("re-migration modified FoldRoutineRelayReplies = %s, want true", relayBoolLabel(saved.FoldRoutineRelayReplies))
			}
		}); !pushed {
			t.Fatal("expected normal push after re-migration with fold=false")
		}
	})
}

func TestRoutineRelayPushMigrationConcurrentWritePreserved(t *testing.T) {
	ctx := context.Background()

	t.Run("unrelated_concurrent_edit_preserved", func(t *testing.T) {
		st := newRoutineRelayRevisionStore()
		if err := st.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
			MachineID:               "server",
			Main:                    "main-1",
			FoldRoutineRelayReplies: new(true),
			MainBackgroundFolded:    new(true),
		}); err != nil {
			t.Fatal(err)
		}
		st.onFirstWrite = func() {
			_ = st.fleetTestStore.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
				MachineID:               "server",
				Main:                    "main-1",
				Timezone:                "Asia/Tokyo",
				FoldRoutineRelayReplies: new(true),
				MainBackgroundFolded:    new(true),
			})
		}
		svc := assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     newRoutineRelayPushHub(false),
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    safeBatchLogf(t),
		})
		svc.MigrateRoutineRelayPushQuiet(ctx)
		saved, _ := relayReadStoredProfile(t, st)
		if saved.Timezone != "Asia/Tokyo" {
			t.Fatalf("migration overwrote concurrent Timezone edit: got %q, want Asia/Tokyo", saved.Timezone)
		}
		if saved.RoutineRelayPushQuiet == nil || !*saved.RoutineRelayPushQuiet {
			t.Fatalf("migration did not persist RoutineRelayPushQuiet after retry: %s", relayBoolLabel(saved.RoutineRelayPushQuiet))
		}
	})

	t.Run("concurrent_relay_toggle_wins", func(t *testing.T) {
		st := newRoutineRelayRevisionStore()
		if err := st.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
			MachineID:               "server",
			Main:                    "main-1",
			FoldRoutineRelayReplies: new(true),
			MainBackgroundFolded:    new(false),
		}); err != nil {
			t.Fatal(err)
		}
		st.onFirstWrite = func() {
			_ = st.fleetTestStore.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
				MachineID:               "server",
				Main:                    "main-1",
				FoldRoutineRelayReplies: new(true),
				MainBackgroundFolded:    new(false),
				RoutineRelayPushQuiet:   new(true),
			})
		}
		svc := assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     newRoutineRelayPushHub(false),
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    safeBatchLogf(t),
		})
		svc.MigrateRoutineRelayPushQuiet(ctx)
		saved, _ := relayReadStoredProfile(t, st)
		if saved.RoutineRelayPushQuiet == nil || !*saved.RoutineRelayPushQuiet {
			t.Fatalf("migration overwrote concurrent RoutineRelayPushQuiet=true: got %s", relayBoolLabel(saved.RoutineRelayPushQuiet))
		}
	})
}
