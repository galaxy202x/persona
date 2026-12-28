package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type recallTestHub struct {
	kb       *assistantwire.KBSettings
	mu       sync.Mutex
	seq      int
	opSids   map[string]string
	sessions []proto.Session
}

func (h *recallTestHub) Hello(context.Context) (assistantwire.Hello, error) {
	return assistantwire.Hello{
		Owner:     "owner",
		Locale:    "en",
		KB:        h.kb,
		Assistant: assistantwire.Placement{MachineID: "qa-machine", Machines: []string{"qa-machine"}},
	}, nil
}

func (h *recallTestHub) DeviceCall(_ context.Context, p assistantwire.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistantwire.DeviceDevicesList:
		return json.Marshal(map[string]any{
			"devices": []assistant.Device{
				{ID: "qa-machine", Name: "QA Machine", Home: "/home/owner", Online: true, Reachable: true},
			},
		})
	case assistantwire.DeviceSessionsList:
		h.mu.Lock()
		list := append([]proto.Session(nil), h.sessions...)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"sessions": list})
	case assistantwire.DeviceAssistantPrepare:
		var in struct {
			Dir string `json:"dir"`
		}
		_ = json.Unmarshal(p.Params, &in)
		cwd := "/home/owner/.persona/assistant"
		if in.Dir != "" {
			cwd = "/home/owner/" + in.Dir
		}
		return json.Marshal(map[string]any{"cwd": cwd})
	case assistantwire.DeviceAssistantSend:
		var in map[string]any
		if err := json.Unmarshal(p.Params, &in); err != nil {
			return nil, err
		}
		if in["session_id"] == nil || in["session_id"] == "" {
			h.mu.Lock()
			h.seq++
			sid := fmt.Sprintf("qa-task-sess-%d", h.seq)
			if op, _ := in["op_id"].(string); op != "" {
				if h.opSids == nil {
					h.opSids = map[string]string{}
				}
				h.opSids[op] = sid
			}
			sess := proto.Session{
				MachineID: p.Device,
				SessionID: sid,
				Assistant: true,
				Status:    proto.StatusIdle,
				UpdatedAt: time.Now().UTC(),
			}
			if sp, _ := in["space"].(string); sp != "" {
				sess.Space = sp
			}
			h.sessions = append(h.sessions, sess)
			h.mu.Unlock()
			return json.Marshal(map[string]any{"session_id": sid})
		}
	case proto.MethodStartStatus:
		var in proto.StartStatusParams
		_ = json.Unmarshal(p.Params, &in)
		h.mu.Lock()
		sid := h.opSids[string(in.OpID)]
		h.mu.Unlock()
		if sid != "" {
			return json.Marshal(proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(sid)})
		}
	case assistantwire.DeviceSessionSendOnce:
		return json.RawMessage(`{"ok":true}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (*recallTestHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }

func (*recallTestHub) AppCall(_ context.Context, p assistantwire.AppCall) (json.RawMessage, error) {
	if p.Method == "devices.list" {
		return json.RawMessage(`{"devices":[{"id":"qa-machine","name":"QA Machine","online":true,"reachable":true}]}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (*recallTestHub) NotifyRequest(context.Context, assistantwire.NotifyRequest) (assistantwire.NotifyResult, error) {
	return assistantwire.NotifyResult{OK: true}, nil
}

func (*recallTestHub) Broadcast(context.Context, assistantwire.Broadcast) {}

func (*recallTestHub) Snapshot(context.Context, assistantwire.Snapshot) (assistantwire.SnapshotResult, error) {
	return assistantwire.SnapshotResult{}, nil
}

func (*recallTestHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}

func (*recallTestHub) Tell(string, any) error { return nil }

type recallTestExtensions struct {
	assistant.ExtensionTools
	mu         sync.Mutex
	reads      []extmgr.MemorySourceRead
	sceneReads []extmgr.MemorySourceRead
	sceneCalls int
	calls      []wire.MemoryRecallParams
	res        wire.MemoryRecallResult
	handle     func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error)
}

func (e *recallTestExtensions) MemorySourceReads(context.Context, extmgr.MemoryReadBounds) []extmgr.MemorySourceRead {
	return e.reads
}

func (e *recallTestExtensions) MemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	e.mu.Lock()
	e.sceneCalls++
	reads := e.sceneReads
	e.mu.Unlock()
	return reads
}

func (*recallTestExtensions) MemorySourcesGeneration() uint64 { return 1 }

func (e *recallTestExtensions) MemoryRecall(ctx context.Context, provider string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	e.mu.Lock()
	e.calls = append(e.calls, p)
	handle := e.handle
	res := e.res
	e.mu.Unlock()
	if handle != nil {
		return handle(ctx, provider, p)
	}
	return res, nil
}

func (e *recallTestExtensions) snapshotCalls() []wire.MemoryRecallParams {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]wire.MemoryRecallParams(nil), e.calls...)
}

func (e *recallTestExtensions) snapshotSceneCalls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sceneCalls
}

func (e *recallTestExtensions) resetCalls() {
	e.mu.Lock()
	e.calls = nil
	e.sceneCalls = 0
	e.mu.Unlock()
}

type recallTestDevices struct {
	*platformtest.FakeDevices
}

func (recallTestDevices) Has(string) bool                   { return false }
func (recallTestDevices) NodeAnnounced(string, string) bool { return true }

type recallTestStore struct {
	*platformtest.MemStore
	kinds  []db.TrackKind
	tracks []db.Track
	spaces map[string]string
}

func (s *recallTestStore) TrackKinds(context.Context) ([]db.TrackKind, error) {
	return append([]db.TrackKind(nil), s.kinds...), nil
}

func (s *recallTestStore) Tracks(context.Context) ([]db.Track, error) {
	return append([]db.Track(nil), s.tracks...), nil
}

func (s *recallTestStore) ConversationSpaces(_ context.Context, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		if sp, ok := s.spaces[id]; ok {
			out[id] = sp
		}
	}
	return out, nil
}

func TestContextUnifiedRecallDecoupledFromEntityRecallOpen(t *testing.T) {
	ctx := t.Context()
	st := &recallTestStore{
		MemStore: &platformtest.MemStore{},
		spaces: map[string]string{
			"qa-main":   "",
			"qa-leader": "",
		},
	}
	if err := st.PutSetting(ctx, settings.ProfileKey, map[string]any{
		"main":    "qa-main",
		"leaders": []string{"qa-leader"},
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     &recallTestHub{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	ext := &recallTestExtensions{
		reads: []extmgr.MemorySourceRead{{
			Extension: "qa-memory",
			Pages: []wire.MemoryEntriesResult{{
				Tagged: true,
				Entries: []wire.MemoryEntry{
					{ID: "qa-gateway", Domain: "work", Text: "qa: acme-gateway runs on port 8443", Subjects: []string{"acme-gateway"}, Rank: 800, Status: "active"},
				},
			}},
		}},
		res: wire.MemoryRecallResult{
			Items: []wire.MemoryRecallItem{
				{ID: "rec-work-1", Text: "qa-recall: verify canary metrics before rollout", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
			},
			TotalBytes: 64,
		},
	}
	svc.SetExtensions(ext)

	t.Run("switch off keeps direction leader quiet when MemoryEntityNonMain is nil", func(t *testing.T) {
		t.Setenv(memrecall.EnvMemoryRecall, "")
		ext.resetCalls()
		got := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-leader", Query: "Review acme-gateway rollout"}).Text
		if calls := ext.snapshotCalls(); len(calls) != 0 {
			t.Fatalf("expected zero recall calls when switch off, got %d", len(calls))
		}
		if strings.Contains(got, "qa-recall:") || strings.Contains(got, "acme-gateway runs on port 8443") {
			t.Fatalf("unexpected memory injection when both switches off:\n%s", got)
		}
	})

	t.Run("switch on triggers unified recall for direction leader and side chat while keeping legacy entity gated", func(t *testing.T) {
		t.Setenv(memrecall.EnvMemoryRecall, "1")
		ext.resetCalls()
		leaderCtx := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-leader", Query: "Review acme-gateway rollout"}).Text
		calls := ext.snapshotCalls()
		if len(calls) != 1 {
			t.Fatalf("direction leader recall calls = %d, want 1", len(calls))
		}
		if calls[0].Domain != wire.MemoryBriefDomainGeneral || !calls[0].IsOwnerPrivateSpace || calls[0].CallerScene != wire.MemoryCallerSceneOwnerLeader {
			t.Fatalf("direction leader params = %+v, want domain=general private=true caller_scene=owner_leader", calls[0])
		}
		if !strings.Contains(leaderCtx, "qa-recall: verify canary metrics before rollout") {
			t.Fatalf("direction leader context missing unified recall item:\n%s", leaderCtx)
		}
		if strings.Contains(leaderCtx, "qa: acme-gateway runs on port 8443") {
			t.Fatalf("legacy entity entry leaked while MemoryEntityNonMain is nil:\n%s", leaderCtx)
		}

		ext.resetCalls()
		sideCtx := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-side", Query: "Check acme-gateway logs"}).Text
		calls = ext.snapshotCalls()
		if len(calls) != 1 || calls[0].IsOwnerPrivateSpace {
			t.Fatalf("side chat recall calls = %+v, want 1 non-private call", calls)
		}
		if !strings.Contains(sideCtx, "qa-recall: verify canary metrics before rollout") || strings.Contains(sideCtx, "qa: acme-gateway runs on port 8443") {
			t.Fatalf("side chat context unexpected:\n%s", sideCtx)
		}

		ext.resetCalls()
		_ = svc.Context(ctx, assistant.ContextParams{MachineID: "qa-other", SessionID: "qa-side", Query: "Check acme-gateway logs"})
		if calls := ext.snapshotCalls(); len(calls) != 0 {
			t.Fatalf("non-owner machine must make zero recall calls, got %d", len(calls))
		}
	})
}

type backfillFixture struct {
	svc *assistant.Service
	ext *recallTestExtensions
}

func newBackfillFixture(t *testing.T, nonMainLegacy bool) *backfillFixture {
	t.Helper()
	ctx := t.Context()

	kbDir := t.TempDir()
	kbStore, err := kb.NewStore(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := kbStore.PutPerson(&kb.Person{
		ID:                 kb.PersonID("lark", "u_synth_morgan"),
		Source:             "lark",
		SourceID:           "u_synth_morgan",
		Name:               "Morgan Avery",
		CommunicationStyle: "Lead with status then blockers",
	}); err != nil {
		t.Fatal(err)
	}

	spaceKindCfg, err := json.Marshal(assistantwire.TrackKindConfig{
		Schema:            assistantwire.TrackKindSchema,
		Template:          "space",
		Context:           "track",
		Domain:            "work",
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
	st := &recallTestStore{
		MemStore: &platformtest.MemStore{},
		kinds: []db.TrackKind{
			{Slug: "space", Title: "Space", Config: spaceKindCfg, Revision: 1},
		},
		tracks: []db.Track{
			{Slug: "qa-ops", Kind: "space", Title: "QA Ops", Template: "space"},
		},
		spaces: map[string]string{
			"qa-ops-1": "qa-ops",
		},
	}
	profile := map[string]any{
		"main": "qa-main",
	}
	if nonMainLegacy {
		profile["memory_entity_non_main"] = true
	}
	if err := st.PutSetting(ctx, settings.ProfileKey, profile); err != nil {
		t.Fatal(err)
	}

	hub := &recallTestHub{kb: &assistantwire.KBSettings{}}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: recallTestDevices{FakeDevices: &platformtest.FakeDevices{}},
		Store:   func() assistant.Store { return st },
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	t.Cleanup(svc.Close)

	ext := &recallTestExtensions{
		reads: []extmgr.MemorySourceRead{{
			Extension: "qa-memory",
			Pages: []wire.MemoryEntriesResult{{
				Tagged: true,
				Entries: []wire.MemoryEntry{
					{ID: "standing-rule", Text: "Standing rule: keep audit trail intact", Standing: true, Domain: "general", Rank: 950, Status: "active"},
					{ID: "legacy-entity", Text: "Legacy entity fact: service-alpha listens on port 9090", Domain: "work", Subjects: []string{"service-alpha"}, Rank: 800, Status: "active"},
					{ID: "legacy-body", Text: "Legacy body match: canary telemetry checklist verifies rollback latency", Domain: "work", Rank: 700, Status: "active"},
				},
			}},
		}},
		sceneReads: []extmgr.MemorySourceRead{{
			Extension:    "qa-memory",
			SceneMatched: true,
			Pages: []wire.MemoryEntriesResult{{
				Tagged: true,
				Entries: []wire.MemoryEntry{
					{ID: "legacy-scene", Text: "Legacy scene stance: freeze schema before release", Layer: "stance", Domain: "work", Topic: "rollout", Rank: 900, Status: "active"},
				},
			}},
		}},
	}
	svc.SetExtensions(ext)

	// Warm the asynchronous extension cache deterministically with switch off.
	t.Setenv(memrecall.EnvMemoryRecall, "")
	warmCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		warm := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-main", Query: "warmup"}).Text
		if strings.Contains(warm, "Standing rule: keep audit trail intact") {
			break
		}
		select {
		case <-warmCtx.Done():
			t.Fatalf("extension memory cache did not warm in time:\n%s", warm)
		case <-tick.C:
		}
	}
	ext.resetCalls()
	return &backfillFixture{svc: svc, ext: ext}
}

func startSyntheticTaskSession(t *testing.T, svc *assistant.Service, space, prompt string) string {
	t.Helper()
	req := map[string]any{
		"task":       true,
		"prompt":     prompt,
		"machine_id": "qa-machine",
	}
	if space != "" {
		req["space"] = space
	}
	body, _ := json.Marshal(req)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/assistant/conversations", strings.NewReader(string(body)))
	r.Header.Set(assistant.RoleHeader, "full")
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, r)
	var receipt struct {
		Session proto.Session `json:"session"`
		TaskID  string        `json:"task_id"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt.Session.SessionID == "" {
		t.Fatalf("start task conversation failed: code=%d body=%s", w.Code, w.Body.String())
	}
	return receipt.Session.SessionID
}

func TestContextUnifiedRecallNoLegacyBackfill(t *testing.T) {
	ctx := t.Context()
	const (
		standingMarker = "Standing rule: keep audit trail intact"
		recallMarker   = "Unified recall line: verify canary checklist before deploy"
		entityMarker   = "Legacy entity fact: service-alpha listens on port 9090"
		sceneMarker    = "Legacy scene stance: freeze schema before release"
		bodyMarker     = "Legacy body match: canary telemetry checklist verifies rollback latency"
		styleMarker    = "Lead with status then blockers"
		queryWithStyle = "Check service-alpha canary telemetry rollback checklist with Morgan Avery"
	)

	recallWithItems := func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
		return wire.MemoryRecallResult{
			Items: []wire.MemoryRecallItem{
				{ID: "rec-1", Text: recallMarker, Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
			},
			TotalBytes: len(recallMarker),
		}, nil
	}
	recallZeroItems := func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
		return wire.MemoryRecallResult{Items: []wire.MemoryRecallItem{}, TotalBytes: 0}, nil
	}
	recallTimeout := func(callCtx context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
		<-callCtx.Done()
		return wire.MemoryRecallResult{}, callCtx.Err()
	}
	recallError := func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
		return wire.MemoryRecallResult{}, errors.New("synthetic recall backend error")
	}
	recallUndeclared := func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
		return wire.MemoryRecallResult{}, extmgr.ErrMemoryMethodUndeclared
	}
	recallUnknown := func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
		return wire.MemoryRecallResult{}, extmgr.ErrMemoryMethodUnknown
	}

	t.Run("main snapshot path", func(t *testing.T) {
		t.Run("switch off golden compare", func(t *testing.T) {
			f1 := newBackfillFixture(t, false)
			f2 := newBackfillFixture(t, false)
			t.Setenv(memrecall.EnvMemoryRecall, "")
			params := assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-main", Query: queryWithStyle}
			var got1, got2 string
			for range 2 {
				minBefore := time.Now().Minute()
				got1 = f1.svc.Context(ctx, params).Text
				got2 = f2.svc.Context(ctx, params).Text
				if time.Now().Minute() == minBefore {
					break
				}
			}
			if got1 != got2 {
				t.Fatalf("switch-off golden mismatch:\ngot1:\n%s\ngot2:\n%s", got1, got2)
			}
			for _, want := range []string{standingMarker, styleMarker} {
				if !strings.Contains(got1, want) {
					t.Fatalf("switch-off main context missing %q:\n%s", want, got1)
				}
			}
			if strings.Contains(got1, entityMarker) {
				t.Fatalf("switch-off main context unexpectedly included legacy entity entry:\n%s", got1)
			}
			if len(f1.ext.snapshotCalls()) != 0 {
				t.Fatalf("expected 0 recall calls when switch off, got %d", len(f1.ext.snapshotCalls()))
			}
		})

		t.Run("normal with items suppresses legacy entity and keeps standing plus styles", func(t *testing.T) {
			f := newBackfillFixture(t, false)
			f.ext.handle = recallWithItems
			t.Setenv(memrecall.EnvMemoryRecall, "1")
			got := f.svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-main", Query: queryWithStyle}).Text
			for _, want := range []string{standingMarker, recallMarker, styleMarker} {
				if !strings.Contains(got, want) {
					t.Fatalf("main context missing %q:\n%s", want, got)
				}
			}
			if strings.Contains(got, entityMarker) || strings.Contains(got, sceneMarker) || strings.Contains(got, bodyMarker) {
				t.Fatalf("legacy channel leaked into main context on normal recall:\n%s", got)
			}
			if len(f.ext.snapshotCalls()) != 1 {
				t.Fatalf("expected 1 recall call, got %d", len(f.ext.snapshotCalls()))
			}
		})

		t.Run("normal with 0 items suppresses legacy entity and keeps standing plus styles", func(t *testing.T) {
			f := newBackfillFixture(t, false)
			f.ext.handle = recallZeroItems
			t.Setenv(memrecall.EnvMemoryRecall, "1")
			got := f.svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-main", Query: queryWithStyle}).Text
			for _, want := range []string{standingMarker, styleMarker} {
				if !strings.Contains(got, want) {
					t.Fatalf("main context on 0-item recall missing %q:\n%s", want, got)
				}
			}
			if strings.Contains(got, entityMarker) || strings.Contains(got, sceneMarker) || strings.Contains(got, bodyMarker) {
				t.Fatalf("legacy channel backfilled into main context on 0-item recall:\n%s", got)
			}
		})

		for _, tc := range []struct {
			name   string
			handle func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error)
		}{
			{name: "timeout", handle: recallTimeout},
			{name: "error", handle: recallError},
			{name: "unsupported undeclared", handle: recallUndeclared},
			{name: "unsupported unknown", handle: recallUnknown},
		} {
			t.Run(tc.name+" keeps standing and styles without legacy entity", func(t *testing.T) {
				f := newBackfillFixture(t, false)
				f.ext.handle = tc.handle
				t.Setenv(memrecall.EnvMemoryRecall, "1")
				got := f.svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-main", Query: queryWithStyle}).Text
				for _, want := range []string{standingMarker, styleMarker} {
					if !strings.Contains(got, want) {
						t.Fatalf("main context %s fallback missing %q:\n%s", tc.name, want, got)
					}
				}
				if strings.Contains(got, entityMarker) {
					t.Fatalf("main context %s fallback unexpectedly included legacy entity entry:\n%s", tc.name, got)
				}
			})
		}
	})

	t.Run("special-space track path", func(t *testing.T) {
		params := assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-ops-1", Query: queryWithStyle}

		t.Run("switch off golden compare", func(t *testing.T) {
			f1 := newBackfillFixture(t, false)
			f2 := newBackfillFixture(t, false)
			t.Setenv(memrecall.EnvMemoryRecall, "")
			var got1, got2 string
			for range 2 {
				minBefore := time.Now().Minute()
				got1 = f1.svc.Context(ctx, params).Text
				got2 = f2.svc.Context(ctx, params).Text
				if time.Now().Minute() == minBefore {
					break
				}
			}
			if got1 != got2 {
				t.Fatalf("switch-off special-space golden mismatch:\ngot1:\n%s\ngot2:\n%s", got1, got2)
			}
			for _, want := range []string{standingMarker} {
				if !strings.Contains(got1, want) {
					t.Fatalf("switch-off special-space context missing %q:\n%s", want, got1)
				}
			}
			for _, forbidden := range []string{sceneMarker, entityMarker, bodyMarker} {
				if strings.Contains(got1, forbidden) {
					t.Fatalf("switch-off special-space context included legacy %q:\n%s", forbidden, got1)
				}
			}
			if strings.Contains(got1, styleMarker) {
				t.Fatalf("special space must not include communication styles:\n%s", got1)
			}
			if f1.ext.snapshotSceneCalls() != 0 || len(f1.ext.snapshotCalls()) != 0 {
				t.Fatalf("sceneCalls=%d recallCalls=%d, want 0 and 0", f1.ext.snapshotSceneCalls(), len(f1.ext.snapshotCalls()))
			}
		})

		t.Run("normal with items omits scene, entity, body-match, and styles", func(t *testing.T) {
			f := newBackfillFixture(t, false)
			f.ext.handle = recallWithItems
			t.Setenv(memrecall.EnvMemoryRecall, "1")
			got := f.svc.Context(ctx, params).Text
			for _, want := range []string{standingMarker, recallMarker} {
				if !strings.Contains(got, want) {
					t.Fatalf("special-space context missing %q:\n%s", want, got)
				}
			}
			for _, forbidden := range []string{sceneMarker, entityMarker, bodyMarker, styleMarker} {
				if strings.Contains(got, forbidden) {
					t.Fatalf("forbidden line %q leaked into special-space context:\n%s", forbidden, got)
				}
			}
			if f.ext.snapshotSceneCalls() != 0 {
				t.Fatalf("expected 0 MemorySceneReads calls on normal recall, got %d", f.ext.snapshotSceneCalls())
			}
		})

		t.Run("normal with 0 items omits scene, entity, body-match, and styles", func(t *testing.T) {
			f := newBackfillFixture(t, false)
			f.ext.handle = recallZeroItems
			t.Setenv(memrecall.EnvMemoryRecall, "1")
			got := f.svc.Context(ctx, params).Text
			if !strings.Contains(got, standingMarker) {
				t.Fatalf("special-space context missing standing memory:\n%s", got)
			}
			for _, forbidden := range []string{sceneMarker, entityMarker, bodyMarker, styleMarker} {
				if strings.Contains(got, forbidden) {
					t.Fatalf("forbidden line %q backfilled on 0-item special-space recall:\n%s", forbidden, got)
				}
			}
			if f.ext.snapshotSceneCalls() != 0 {
				t.Fatalf("expected 0 MemorySceneReads calls on 0-item recall, got %d", f.ext.snapshotSceneCalls())
			}
		})

		for _, tc := range []struct {
			name   string
			handle func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error)
		}{
			{name: "timeout", handle: recallTimeout},
			{name: "error", handle: recallError},
			{name: "unsupported", handle: recallUndeclared},
		} {
			t.Run(tc.name+" keeps standing without legacy backfill", func(t *testing.T) {
				f := newBackfillFixture(t, false)
				f.ext.handle = tc.handle
				t.Setenv(memrecall.EnvMemoryRecall, "1")
				got := f.svc.Context(ctx, params).Text
				if !strings.Contains(got, standingMarker) {
					t.Fatalf("special-space %s fallback missing %q:\n%s", tc.name, standingMarker, got)
				}
				for _, forbidden := range []string{sceneMarker, entityMarker, bodyMarker} {
					if strings.Contains(got, forbidden) {
						t.Fatalf("special-space %s fallback included legacy %q:\n%s", tc.name, forbidden, got)
					}
				}
				if strings.Contains(got, styleMarker) {
					t.Fatalf("special-space %s fallback must not include styles:\n%s", tc.name, got)
				}
				if f.ext.snapshotSceneCalls() != 0 {
					t.Fatalf("special-space %s fallback sceneCalls = %d, want 0", tc.name, f.ext.snapshotSceneCalls())
				}
			})
		}
	})

	t.Run("task conversation path", func(t *testing.T) {
		t.Run("special-space task normal with items and 0 items suppress legacy; failures also omit it", func(t *testing.T) {
			runTask := func(env string, handle func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error)) (string, int) {
				f := newBackfillFixture(t, false)
				sid := startSyntheticTaskSession(t, f.svc, "qa-ops", "TASK_SYNTH_SPACE_MARKER")
				f.ext.resetCalls()
				f.ext.handle = handle
				t.Setenv(memrecall.EnvMemoryRecall, env)
				got := f.svc.Context(ctx, assistant.ContextParams{
					MachineID: "qa-machine",
					SessionID: sid,
					Query:     queryWithStyle,
				}).Text
				return got, f.ext.snapshotSceneCalls()
			}

			offA, sceneOffA := runTask("", nil)
			offB, _ := runTask("", nil)
			if offA != offB {
				t.Fatalf("switch-off task conversation golden mismatch:\noffA:\n%s\noffB:\n%s", offA, offB)
			}
			for _, want := range []string{"TASK_SYNTH_SPACE_MARKER", standingMarker} {
				if !strings.Contains(offA, want) {
					t.Fatalf("switch-off task context missing %q:\n%s", want, offA)
				}
			}
			for _, forbidden := range []string{sceneMarker, entityMarker, bodyMarker} {
				if strings.Contains(offA, forbidden) {
					t.Fatalf("switch-off task context included legacy %q:\n%s", forbidden, offA)
				}
			}
			if sceneOffA != 0 {
				t.Fatalf("switch-off task sceneCalls = %d, want 0", sceneOffA)
			}

			withItems, sceneItems := runTask("1", recallWithItems)
			for _, want := range []string{"TASK_SYNTH_SPACE_MARKER", standingMarker, recallMarker} {
				if !strings.Contains(withItems, want) {
					t.Fatalf("task context with items missing %q:\n%s", want, withItems)
				}
			}
			for _, forbidden := range []string{sceneMarker, entityMarker, bodyMarker, styleMarker} {
				if strings.Contains(withItems, forbidden) {
					t.Fatalf("task context with items leaked %q:\n%s", forbidden, withItems)
				}
			}
			if sceneItems != 0 {
				t.Fatalf("task context with items sceneCalls = %d, want 0", sceneItems)
			}

			zeroItems, sceneZero := runTask("1", recallZeroItems)
			if !strings.Contains(zeroItems, "TASK_SYNTH_SPACE_MARKER") || !strings.Contains(zeroItems, standingMarker) {
				t.Fatalf("task context with 0 items missing task/standing markers:\n%s", zeroItems)
			}
			for _, forbidden := range []string{sceneMarker, entityMarker, bodyMarker, styleMarker} {
				if strings.Contains(zeroItems, forbidden) {
					t.Fatalf("task context with 0 items backfilled %q:\n%s", forbidden, zeroItems)
				}
			}
			if sceneZero != 0 {
				t.Fatalf("task context with 0 items sceneCalls = %d, want 0", sceneZero)
			}

			for _, tc := range []struct {
				name   string
				handle func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error)
			}{
				{name: "timeout", handle: recallTimeout},
				{name: "error", handle: recallError},
				{name: "unsupported", handle: recallUndeclared},
			} {
				fb, sceneFB := runTask("1", tc.handle)
				for _, want := range []string{"TASK_SYNTH_SPACE_MARKER", standingMarker} {
					if !strings.Contains(fb, want) {
						t.Fatalf("task context %s fallback missing %q:\n%s", tc.name, want, fb)
					}
				}
				for _, forbidden := range []string{sceneMarker, entityMarker, bodyMarker} {
					if strings.Contains(fb, forbidden) {
						t.Fatalf("task context %s fallback included legacy %q:\n%s", tc.name, forbidden, fb)
					}
				}
				if sceneFB != 0 {
					t.Fatalf("task context %s fallback sceneCalls = %d, want 0", tc.name, sceneFB)
				}
			}
		})

		t.Run("main-space task preserves communication styles when Space==\"\" and suppresses legacy entity", func(t *testing.T) {
			f := newBackfillFixture(t, true)
			sid := startSyntheticTaskSession(t, f.svc, "", "TASK_SYNTH_MAIN_MARKER")
			f.ext.resetCalls()
			f.ext.handle = recallZeroItems
			t.Setenv(memrecall.EnvMemoryRecall, "1")
			got := f.svc.Context(ctx, assistant.ContextParams{
				MachineID: "qa-machine",
				SessionID: sid,
				Query:     queryWithStyle,
			}).Text
			for _, want := range []string{"TASK_SYNTH_MAIN_MARKER", standingMarker, styleMarker} {
				if !strings.Contains(got, want) {
					t.Fatalf("main-space task context missing %q:\n%s", want, got)
				}
			}
			if strings.Contains(got, entityMarker) || strings.Contains(got, sceneMarker) || strings.Contains(got, bodyMarker) {
				t.Fatalf("main-space task context backfilled legacy memory on 0-item recall:\n%s", got)
			}
		})
	})
}

// Restrict the provider's method set to entries when recall is absent.
type entriesOnly interface {
	assistant.ExtensionTools
	MemorySourceReads(context.Context, extmgr.MemoryReadBounds) []extmgr.MemorySourceRead
	MemorySourcesGeneration() uint64
}

func TestUnifiedRecallQueryPrivacy(t *testing.T) {
	for _, tc := range []struct {
		name, query, flag string
		entriesOnly       bool
		want              int
	}{
		{"credential", "my API key", "1", false, 0},
		{"credential with local match", "service-alpha my API key", "1", false, 0},
		{"ordinary", "service-alpha deployment", "1", false, 1},
		{"disabled", "service-alpha deployment", "", false, 0},
		{"undeclared", "service-alpha deployment", "1", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBackfillFixture(t, false)
			if tc.entriesOnly {
				f.svc.SetExtensions(struct{ entriesOnly }{f.ext})
			}
			t.Setenv(memrecall.EnvMemoryRecall, tc.flag)
			got := f.svc.Context(t.Context(), assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-main", Query: tc.query}).Text
			if calls := f.ext.snapshotCalls(); len(calls) != tc.want || tc.want == 1 && calls[0].Query != tc.query {
				t.Errorf("MemoryRecall calls = %d, want %d with original query", len(calls), tc.want)
			}
			if strings.Contains(got, "service-alpha listens on port 9090") {
				t.Error("non-space conversation included a legacy entity")
			}
		})
	}
}
