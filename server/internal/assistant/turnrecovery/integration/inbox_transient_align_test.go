package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type inboxTransientHub struct {
	mu            sync.Mutex
	agentEnabled  bool
	sessions      map[string][]proto.Session
	launchers     []proto.Launcher
	agentModels   map[string][]proto.AgentModel
	sends         []map[string]any
	sendNotify    chan struct{}
	inboxCfgCalls int
}

func newInboxTransientHub(agentEnabled bool, sessions ...proto.Session) *inboxTransientHub {
	return &inboxTransientHub{
		agentEnabled: agentEnabled,
		sessions:     map[string][]proto.Session{"box": slices.Clone(sessions)},
		launchers: []proto.Launcher{
			{Name: "super-relay", Agent: "claude", Source: "zshrc", Assistant: true},
			{Name: "ark-plan", Agent: "claude", Source: "zshrc", Assistant: true},
			{Name: "claude", Agent: "claude", Source: "zshrc", Assistant: true},
			{Name: "codex-old", Agent: "codex", Source: "zshrc", Assistant: true},
			{Name: "codex", Agent: "codex", Source: "zshrc", Assistant: true},
		},
		agentModels: map[string][]proto.AgentModel{
			"super-relay": {
				{ID: "sonnet-5-5", Default: true},
				{ID: "claude-opus-4-6"},
			},
			"ark-plan": {
				{ID: "claude-opus-4-6", Default: true},
			},
			"claude": {
				{ID: "claude-haiku-4-5", Default: true},
				{ID: "claude-opus-4-6"},
			},
			"codex-old": {
				{ID: "gpt-5.3-codex", Default: true},
			},
			"codex": {
				{ID: "gpt-5.3-codex", Default: true},
				{ID: "gpt-5.4-codex"},
			},
		},
		sendNotify: make(chan struct{}, 16),
	}
}

func (h *inboxTransientHub) setSessions(machine string, rows ...proto.Session) {
	h.mu.Lock()
	h.sessions[machine] = slices.Clone(rows)
	h.mu.Unlock()
}

func (h *inboxTransientHub) takeSends() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := slices.Clone(h.sends)
	h.sends = nil
	return out
}

func (h *inboxTransientHub) sendCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sends)
}

func (h *inboxTransientHub) inboxCfgCallCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.inboxCfgCalls
}

func (*inboxTransientHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Owner:     "owner",
		Locale:    "en",
		Assistant: assistant.Placement{MachineID: "box", Launcher: "claude"},
		Agents: assistantwire.AgentsConfig{
			Triage: assistantwire.TriageConfig{
				SettleSeconds:    1,
				RetryBaseSeconds: 1,
			},
		},
	}, nil
}

func (h *inboxTransientHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method == assistantwire.InboxConfigMethod {
		h.mu.Lock()
		enabled := h.agentEnabled
		h.inboxCfgCalls++
		h.mu.Unlock()
		return json.Marshal(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:        enabled,
				Concurrency:    4,
				TimeoutMinutes: 15,
			},
		})
	}
	return json.RawMessage(`{}`), nil
}

func (h *inboxTransientHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{
			"devices":  []assistant.Device{{ID: "box", Name: "box", Online: true, Reachable: true, ModelConfiguration: true}},
			"complete": true,
		})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": h.sessions[call.Device]})
	case assistant.DeviceSessionGet:
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &args)
		for _, sess := range h.sessions[call.Device] {
			if sess.SessionID == args.SessionID {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	case assistantwire.DeviceLaunchersList:
		return json.Marshal(map[string]any{"launchers": h.launchers})
	case assistantwire.DeviceLaunchersModels:
		var args struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(call.Params, &args)
		agent := "claude"
		for _, l := range h.launchers {
			if l.Name == args.Name && l.Agent != "" {
				agent = l.Agent
				break
			}
		}
		return json.Marshal(proto.LauncherModels{Agent: agent, Models: h.agentModels[args.Name]})
	case assistant.DeviceSessionSendOnce, assistant.DeviceSessionSend:
		var params map[string]any
		_ = json.Unmarshal(call.Params, &params)
		h.sends = append(h.sends, params)
		select {
		case h.sendNotify <- struct{}{}:
		default:
		}
		return json.RawMessage(`{"ok":true}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (*inboxTransientHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*inboxTransientHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*inboxTransientHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*inboxTransientHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*inboxTransientHub) Tell(string, any) error                                   { return nil }
func (*inboxTransientHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

type inboxTransientStore struct {
	*platformtest.MemStore
	mu           sync.Mutex
	works        map[[2]string]db.SessionWork
	putCh        chan db.SessionWork
	inboxItems   map[string][]byte
	failReadKeys map[string]error
}

func newInboxTransientStore() *inboxTransientStore {
	return &inboxTransientStore{
		MemStore:     &platformtest.MemStore{},
		works:        map[[2]string]db.SessionWork{},
		putCh:        make(chan db.SessionWork, 64),
		inboxItems:   map[string][]byte{},
		failReadKeys: map[string]error{},
	}
}

func (s *inboxTransientStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	s.mu.Lock()
	err := s.failReadKeys[key]
	s.mu.Unlock()
	if err != nil {
		return false, err
	}
	return s.MemStore.Setting(ctx, key, dst)
}

func (s *inboxTransientStore) PutSessionWork(_ context.Context, w db.SessionWork) error {
	s.mu.Lock()
	cp := w
	if w.WakeAt != nil {
		t := *w.WakeAt
		cp.WakeAt = &t
	}
	s.works[[2]string{w.MachineID, w.SessionID}] = cp
	s.mu.Unlock()
	select {
	case s.putCh <- cp:
	default:
	}
	return nil
}

func (s *inboxTransientStore) SessionWorks(_ context.Context, _ time.Time) ([]db.SessionWork, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.SessionWork, 0, len(s.works))
	for _, w := range s.works {
		cp := w
		if w.WakeAt != nil {
			t := *w.WakeAt
			cp.WakeAt = &t
		}
		out = append(out, cp)
	}
	return out, nil
}

func (*inboxTransientStore) PruneSessionWork(context.Context, time.Time) error { return nil }
func (*inboxTransientStore) AddWorkEvent(context.Context, db.WorkEvent) error  { return nil }
func (*inboxTransientStore) WorkEvents(context.Context, time.Time) ([]db.WorkEvent, error) {
	return nil, nil
}

func (s *inboxTransientStore) PutInboxItem(_ context.Context, id string, data []byte, _ time.Time, _ *time.Time) error {
	s.mu.Lock()
	cp := make([]byte, len(data))
	copy(cp, data)
	s.inboxItems[id] = cp
	s.mu.Unlock()
	return nil
}

func (s *inboxTransientStore) InboxItems(_ context.Context, _ time.Time, each func([]byte) error) error {
	s.mu.Lock()
	rows := make([][]byte, 0, len(s.inboxItems))
	for _, raw := range s.inboxItems {
		cp := make([]byte, len(raw))
		copy(cp, raw)
		rows = append(rows, cp)
	}
	s.mu.Unlock()
	for _, raw := range rows {
		if err := each(raw); err != nil {
			return err
		}
	}
	return nil
}

func (*inboxTransientStore) StoredInboxSources(context.Context) ([]string, error) { return nil, nil }
func (*inboxTransientStore) StoredInboxSourceLabels(context.Context) ([]db.InboxSourceLabel, error) {
	return nil, nil
}
func (*inboxTransientStore) DoneInboxItems(context.Context, db.InboxDoneQuery) ([]db.InboxRow, error) {
	return nil, nil
}
func (*inboxTransientStore) DoneInboxDays(context.Context, string, bool) ([]db.InboxDay, error) {
	return nil, nil
}
func (*inboxTransientStore) DoneInboxItemsByID(context.Context, []string) ([][]byte, error) {
	return nil, nil
}
func (*inboxTransientStore) PurgeInboxItems(context.Context, time.Time) (int64, error) {
	return 0, nil
}
func (*inboxTransientStore) DeleteInboxSource(context.Context, string, []string) ([]string, error) {
	return nil, nil
}

func (s *inboxTransientStore) seedInboxItem(t *testing.T, item map[string]any) {
	t.Helper()
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal inbox item: %v", err)
	}
	id, _ := item["id"].(string)
	if err := s.PutInboxItem(context.Background(), id, raw, time.Now().UTC(), nil); err != nil {
		t.Fatalf("PutInboxItem %s: %v", id, err)
	}
}

func (s *inboxTransientStore) seedOrigin(t *testing.T, machine, sid, origin, ref string) {
	t.Helper()
	origins := map[string]map[string]any{}
	_, _ = s.MemStore.Setting(context.Background(), "assistant.origins", &origins)
	origins[sid] = map[string]any{
		"machine_id": machine,
		"origin":     origin,
		"ref":        ref,
		"by":         "start",
		"at":         time.Now().UTC(),
	}
	if err := s.PutSetting(context.Background(), "assistant.origins", origins); err != nil {
		t.Fatalf("seed assistant.origins: %v", err)
	}
}

func (s *inboxTransientStore) seedDueTransientWork(t *testing.T, machine, sid string, turnAt time.Time, errText string, retries int) {
	t.Helper()
	due := time.Now().UTC().Add(-time.Second)
	w := db.SessionWork{
		MachineID: machine,
		SessionID: sid,
		TurnAt:    turnAt,
		WakeAt:    &due,
		Retries:   retries,
		Work: proto.WorkState{
			Phase:  proto.WorkBlocked,
			On:     proto.WaitTransient,
			By:     "rule",
			TurnAt: turnAt,
			At:     turnAt,
			WakeAt: due,
			Wait:   errText,
			Max:    4,
		},
	}
	if err := s.PutSessionWork(context.Background(), w); err != nil {
		t.Fatalf("seed due SessionWork: %v", err)
	}
}

func (s *inboxTransientStore) entry(machine, sid string) (db.SessionWork, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.works[[2]string{machine, sid}]
	return w, ok
}

func (s *inboxTransientStore) forceWakeDue(machine, sid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := [2]string{machine, sid}
	w, ok := s.works[k]
	if !ok || w.WakeAt == nil {
		return
	}
	due := time.Now().UTC().Add(-time.Second)
	w.WakeAt = &due
	w.Work.WakeAt = due
	s.works[k] = w
}

func (s *inboxTransientStore) drainPuts() {
	for {
		select {
		case <-s.putCh:
		default:
			return
		}
	}
}

func seedInboxTransientBaseSettings(t *testing.T, st *inboxTransientStore, policy string) {
	t.Helper()
	ctx := context.Background()
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":           "box",
		"launcher":             "claude",
		"orchestration_policy": policy,
	}); err != nil {
		t.Fatalf("seed assistant settings: %v", err)
	}
	if err := st.PutSetting(ctx, "agents.triage", map[string]any{
		"enabled":         false,
		"transient_retry": true,
	}); err != nil {
		t.Fatalf("seed triage settings: %v", err)
	}
}

func seedInboxAgentBinding(t *testing.T, st *inboxTransientStore, b assistantwire.ModelBinding) {
	t.Helper()
	if err := st.PutSetting(context.Background(), models.ModelRecordKey(models.PurposeAgent), models.ModelRecord{
		Revision: 1,
		Binding:  b,
	}); err != nil {
		t.Fatalf("seed inbox.agent binding: %v", err)
	}
}

func newInboxTransientService(t *testing.T, hub *inboxTransientHub, st *inboxTransientStore) *assistant.Service {
	t.Helper()
	var logMu sync.Mutex
	closed := false
	t.Cleanup(func() {
		logMu.Lock()
		closed = true
		logMu.Unlock()
	})
	return assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			logMu.Lock()
			defer logMu.Unlock()
			if !closed {
				t.Logf(format, args...)
			}
		},
	})
}

func queryInboxPurposeHealth(t *testing.T, svc *assistant.Service) assistantwire.PurposeHealthResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/model-config/health?purpose=inbox.agent", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/model-config/health: %d %s", rec.Code, rec.Body.String())
	}
	var resp assistantwire.PurposeHealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode PurposeHealthResponse: %v", err)
	}
	return resp
}

func sumFallbackRoutes(resp assistantwire.PurposeHealthResponse) int64 {
	var total int64
	for _, r := range resp.Records {
		total += r.FallbackRoutes
	}
	return total
}

func waitUntil(t *testing.T, timeout time.Duration, st *inboxTransientStore, hub *inboxTransientHub, desc string, cond func() bool) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !cond() {
		select {
		case <-st.putCh:
		case <-hub.sendNotify:
		case <-ticker.C:
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}
func runInboxServiceUntil(t *testing.T, hub *inboxTransientHub, st *inboxTransientStore, done func() bool) {
	t.Helper()
	svc := newInboxTransientService(t, hub, st)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		svc.Run(ctx)
	}()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !done() {
		select {
		case <-st.putCh:
		case <-hub.sendNotify:
		case <-ticker.C:
		case <-deadline.C:
			cancel()
			<-stopped
			t.Fatal("timed out waiting for inbox transient service pass")
		}
	}
	cancel()
	<-stopped
}

func inboxFailedSession(sid, ref, launcher, agent, model, errText string, turnAt time.Time) proto.Session {
	reqModel := model
	return proto.Session{
		MachineID:      "box",
		SessionID:      sid,
		Title:          sid,
		Assistant:      true,
		Origin:         assistant.OriginInbox,
		OriginRef:      ref,
		Status:         proto.StatusIdle,
		State:          proto.StateIdle,
		Launcher:       launcher,
		Agent:          agent,
		Model:          model,
		RequestedModel: &reqModel,
		TurnError:      errText,
		TurnErrorKind:  proto.TurnErrorTransient,
		UpdatedAt:      turnAt,
	}
}

// Layer 1: An open HandlingLooking inbox item is owned by sweepInboxAgents.
// agents_work must neither enroll it via backfill nor send a pre-existing stale WaitTransient wake.
func TestInboxLookingItemOwnedBySweepNotAgentsWork(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	turnAt := now.Add(-2 * time.Minute)
	const itemID, sid = "lark:f1:looking", "s-inbox-looking"
	const errText = "API Error: 503 Service Unavailable"

	t.Run("backfill_skips_active_looking_item", func(t *testing.T) {
		st := newInboxTransientStore()
		seedInboxTransientBaseSettings(t, st, "")
		st.seedOrigin(t, "box", sid, assistant.OriginInbox, itemID)
		st.seedInboxItem(t, map[string]any{
			"id": itemID, "source": "lark", "kind": "dm", "title": "Active item",
			"context": "hello", "tier": assistant.TierAction, "last": "m1",
			"updated_at": now, "arrived_at": now,
			"handling": map[string]any{
				"owner": "ai", "state": assistant.HandlingLooking,
				"machine_id": "box", "session_id": sid, "since": now,
			},
			"agent": map[string]any{
				"state": assistant.AgentRunning, "machine_id": "box", "session_id": sid,
				"of": "m1", "started_at": now,
			},
		})
		// Add an ordinary non-inbox session alongside so we know backfill actually ran.
		ordinary := proto.Session{
			MachineID: "box", SessionID: "s-ordinary", Title: "ord",
			Status: proto.StatusDone, State: proto.StateUnread,
			Launcher: "claude", Agent: "claude", Model: "claude-opus-4-6",
			TurnError: errText, TurnErrorKind: proto.TurnErrorTransient, UpdatedAt: turnAt,
		}
		hub := newInboxTransientHub(true, inboxFailedSession(sid, itemID, "super-relay", "claude", "sonnet-5-5", errText, turnAt), ordinary)

		runInboxServiceUntil(t, hub, st, func() bool {
			e, ok := st.entry("box", "s-ordinary")
			return ok && e.WakeAt != nil
		})
		if e, ok := st.entry("box", sid); ok && e.WakeAt != nil {
			t.Fatalf("active HandlingLooking inbox session enrolled in agents_work: %+v", e)
		}
		if sends := hub.takeSends(); len(sends) != 0 {
			t.Fatalf("unexpected sends during backfill: %+v", sends)
		}
	})

	t.Run("preexisting_due_wake_is_cleared_without_sending", func(t *testing.T) {
		st := newInboxTransientStore()
		seedInboxTransientBaseSettings(t, st, "")
		st.seedOrigin(t, "box", sid, assistant.OriginInbox, itemID)
		st.seedInboxItem(t, map[string]any{
			"id": itemID, "source": "lark", "kind": "dm", "title": "Active item",
			"context": "hello", "tier": assistant.TierAction, "last": "m1",
			"updated_at": now, "arrived_at": now,
			"handling": map[string]any{
				"owner": "ai", "state": assistant.HandlingLooking,
				"machine_id": "box", "session_id": sid, "since": now,
			},
			"agent": map[string]any{
				"state": assistant.AgentRunning, "machine_id": "box", "session_id": sid,
				"of": "m1", "started_at": now,
			},
		})
		st.seedDueTransientWork(t, "box", sid, turnAt, errText, 1)
		hub := newInboxTransientHub(true, inboxFailedSession(sid, itemID, "super-relay", "claude", "sonnet-5-5", errText, turnAt))

		runInboxServiceUntil(t, hub, st, func() bool {
			e, ok := st.entry("box", sid)
			return ok && e.WakeAt == nil
		})
		if sends := hub.takeSends(); len(sends) != 0 {
			t.Fatalf("pre-existing wake sent despite sweepInboxAgents ownership: %+v", sends)
		}
	})
}

// Layer 1: Closed, failed, settled, detached, evicted, or disabled inbox sessions retire stale
// transient wakes cleanly without sending.
func TestInboxTerminalDetachedAndDisabledRetireTransientWakes(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	turnAt := now.Add(-2 * time.Minute)
	const errText = "API Error: 503 Service Unavailable"

	cases := []struct {
		name         string
		agentEnabled bool
		ref          string
		seedItem     func(t *testing.T, st *inboxTransientStore)
	}{
		{
			name:         "closed_item",
			agentEnabled: true,
			ref:          "lark:f1:closed",
			seedItem: func(t *testing.T, st *inboxTransientStore) {
				doneAt := now.Add(-time.Minute)
				st.seedInboxItem(t, map[string]any{
					"id": "lark:f1:closed", "source": "lark", "kind": "dm", "title": "Closed",
					"done_at": doneAt, "done_by": "replied", "updated_at": now, "arrived_at": now,
					"handling": map[string]any{"owner": "ai", "state": assistant.HandlingDone, "machine_id": "box", "session_id": "s-retire"},
					"agent":    map[string]any{"state": assistant.AgentSkipped, "machine_id": "box", "session_id": "s-retire"},
				})
			},
		},
		{
			name:         "failed_item",
			agentEnabled: true,
			ref:          "lark:f1:failed",
			seedItem: func(t *testing.T, st *inboxTransientStore) {
				st.seedInboxItem(t, map[string]any{
					"id": "lark:f1:failed", "source": "lark", "kind": "dm", "title": "Failed",
					"updated_at": now, "arrived_at": now,
					"handling": map[string]any{"owner": "ai", "state": assistant.HandlingFailed, "machine_id": "box", "session_id": "s-retire"},
					"agent":    map[string]any{"state": assistant.AgentFailed, "machine_id": "box", "session_id": "s-retire"},
				})
			},
		},
		{
			name:         "settled_done_item",
			agentEnabled: true,
			ref:          "lark:f1:done",
			seedItem: func(t *testing.T, st *inboxTransientStore) {
				st.seedInboxItem(t, map[string]any{
					"id": "lark:f1:done", "source": "lark", "kind": "dm", "title": "Settled",
					"updated_at": now, "arrived_at": now,
					"handling": map[string]any{"owner": "ai", "state": assistant.HandlingDone, "machine_id": "box", "session_id": "s-retire"},
					"agent":    map[string]any{"state": assistant.AgentDrafted, "machine_id": "box", "session_id": "s-retire"},
				})
			},
		},
		{
			name:         "detached_session",
			agentEnabled: true,
			ref:          "lark:f1:detached",
			seedItem: func(t *testing.T, st *inboxTransientStore) {
				st.seedInboxItem(t, map[string]any{
					"id": "lark:f1:detached", "source": "lark", "kind": "dm", "title": "Detached",
					"updated_at": now, "arrived_at": now,
					"handling": map[string]any{"owner": "ai", "state": assistant.HandlingLooking, "machine_id": "box", "session_id": "s-replacement"},
					"agent":    map[string]any{"state": assistant.AgentRunning, "machine_id": "box", "session_id": "s-replacement", "lost": []string{"s-retire"}},
				})
			},
		},
		{
			name:         "evicted_origin_ref",
			agentEnabled: true,
			ref:          "lark:f1:evicted-old",
			seedItem:     func(*testing.T, *inboxTransientStore) {},
		},
		{
			name:         "inbox_agent_disabled",
			agentEnabled: false,
			ref:          "",
			seedItem:     func(*testing.T, *inboxTransientStore) {},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newInboxTransientStore()
			seedInboxTransientBaseSettings(t, st, "")
			st.seedOrigin(t, "box", "s-retire", assistant.OriginInbox, tc.ref)
			tc.seedItem(t, st)
			st.seedDueTransientWork(t, "box", "s-retire", turnAt, errText, 1)
			hub := newInboxTransientHub(tc.agentEnabled, inboxFailedSession("s-retire", tc.ref, "super-relay", "claude", "sonnet-5-5", errText, turnAt))

			runInboxServiceUntil(t, hub, st, func() bool {
				e, ok := st.entry("box", "s-retire")
				return ok && e.WakeAt == nil
			})
			if sends := hub.takeSends(); len(sends) != 0 {
				t.Fatalf("%s unexpectedly sent transient retry: %+v", tc.name, sends)
			}
		})
	}
}

// Layer 2 + Pitfall B: Same-engine inbox.agent switch (super-relay -> ark-plan) aligns the
// transient retry via PrepareInboxSessionSend even when stale c.Launcher ("super-relay") is marked
// unusable, preserves inbox_permission_mode without injecting permission_mode, and re-attests origin.
func TestInboxTransientRetryAlignsSameEngineModelEvenWhenOldLauncherUnusable(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	turnAt := now.Add(-2 * time.Minute)
	const sid = "s-inbox-same-engine"
	const errText = "API Error: 503 Service Unavailable"

	st := newInboxTransientStore()
	seedInboxTransientBaseSettings(t, st, "")
	st.seedOrigin(t, "box", sid, assistant.OriginInbox, "")
	seedInboxAgentBinding(t, st, assistantwire.ModelBinding{
		Provider:       "launcher.ark-plan",
		Model:          "claude-opus-4-6",
		Effort:         "high",
		PermissionMode: proto.ModeBypass,
	})
	// Pitfall B: mark the stale historical launcher unusable while the switched target launcher is healthy.
	if err := st.PutSetting(context.Background(), models.LaunchersHealthKey, models.HealthStore{
		Records: []models.LauncherHealth{{
			Machine:   "box",
			Launcher:  "super-relay",
			State:     models.HealthBlocked,
			Kind:      models.ErrKindUpstream,
			Error:     "no eligible upstream account",
			CheckedAt: now,
		}},
	}); err != nil {
		t.Fatalf("seed launchers.health: %v", err)
	}

	hub := newInboxTransientHub(true, inboxFailedSession(sid, "", "super-relay", "claude", "sonnet-5-5", errText, turnAt))

	// Step 1: triage via backfill must NOT prematurely kill the retry due to stale unusable super-relay.
	runInboxServiceUntil(t, hub, st, func() bool {
		e, ok := st.entry("box", sid)
		return ok && e.WakeAt != nil && e.Work.On == proto.WaitTransient
	})

	// Step 2: fire the due wake and verify aligned params + origin re-attestation.
	st.forceWakeDue("box", sid)
	st.drainPuts()
	runInboxServiceUntil(t, hub, st, func() bool {
		e, ok := st.entry("box", sid)
		return ok && e.WakeAt == nil && hub.sendCount() == 1
	})

	sends := hub.takeSends()
	if len(sends) != 1 {
		t.Fatalf("got %d sends, want 1: %+v", len(sends), sends)
	}
	got := sends[0]
	if got["session_id"] != sid || got["launcher"] != "ark-plan" || got["model"] != "claude-opus-4-6" || got["effort"] != "high" {
		t.Fatalf("transient retry did not align to updated inbox.agent binding: %+v", got)
	}
	if fp, _ := got["model_fingerprint"].(string); fp == "" {
		t.Fatalf("transient retry missing model_fingerprint: %+v", got)
	}
	if got["origin"] != assistant.OriginInbox || got["origin_known"] != true {
		t.Fatalf("transient retry lost OriginInbox attestation: origin=%v known=%v", got["origin"], got["origin_known"])
	}
	if got["inbox_permission_mode"] != proto.ModeBypass {
		t.Fatalf("transient retry inbox_permission_mode=%v, want %q", got["inbox_permission_mode"], proto.ModeBypass)
	}
	if _, hasPerm := got["permission_mode"]; hasPerm {
		t.Fatalf("transient retry must not inject permission_mode: %+v", got)
	}
}

// Layer 2 + Pitfall C: Explicit per-session model_pick takes precedence over inbox.agent,
// bare-400 retryModel never overwrites PrepareInboxSessionSend or model_pick, and matching bindings stay bare.
func TestInboxTransientRetryRespectsModelPickBare400AndMatchingBinding(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	turnAt := now.Add(-2 * time.Minute)

	t.Run("explicit_model_pick_wins_over_inbox_agent_and_bare400", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			sid     string
			errText string
			errCode string
			retries int
			wantN   int
		}{
			{
				name:    "503_uses_explicit_pick",
				sid:     "s-inbox-pick-503",
				errText: "API Error: 503 Service Unavailable",
				retries: 0,
				wantN:   1,
			},
			{
				name:    "bare400_attempt1_uses_explicit_pick",
				sid:     "s-inbox-pick-bare400-1",
				errText: bare400Err,
				errCode: proto.TurnErrorUpstreamInvalidArgument,
				retries: 0,
				wantN:   1,
			},
			{
				name:    "bare400_attempt2_stops_without_overwriting_pick",
				sid:     "s-inbox-pick-bare400-2",
				errText: bare400Err,
				errCode: proto.TurnErrorUpstreamInvalidArgument,
				retries: 1,
				wantN:   0,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := newInboxTransientStore()
				seedInboxTransientBaseSettings(t, st, "autonomous")
				st.seedOrigin(t, "box", tc.sid, assistant.OriginInbox, "")
				seedInboxAgentBinding(t, st, assistantwire.ModelBinding{
					Provider: "launcher.ark-plan",
					Model:    "claude-opus-4-6",
					Effort:   "high",
				})
				if err := st.PutSetting(context.Background(), models.ModelPicksKey, map[string]models.ModelPick{
					tc.sid: {MachineID: "box", Launcher: "claude", Model: "claude-haiku-4-5", Effort: "low", At: now},
				}); err != nil {
					t.Fatalf("seed model_picks: %v", err)
				}
				sess := inboxFailedSession(tc.sid, "", "super-relay", "claude", "sonnet-5-5", tc.errText, turnAt)
				sess.TurnErrorCode = tc.errCode
				st.seedDueTransientWork(t, "box", tc.sid, turnAt, tc.errText, tc.retries)
				hub := newInboxTransientHub(true, sess)

				runInboxServiceUntil(t, hub, st, func() bool {
					e, ok := st.entry("box", tc.sid)
					return ok && e.WakeAt == nil && hub.sendCount() == tc.wantN
				})
				sends := hub.takeSends()
				if len(sends) != tc.wantN {
					t.Fatalf("got %d sends, want %d: %+v", len(sends), tc.wantN, sends)
				}
				if tc.wantN == 1 {
					got := sends[0]
					if got["launcher"] != "claude" || got["model"] != "claude-haiku-4-5" || got["effort"] != "low" {
						t.Fatalf("explicit model_pick did not win: %+v", got)
					}
				}
			})
		}
	})

	t.Run("bare400_second_attempt_never_mutates_inbox_model", func(t *testing.T) {
		const sid = "s-inbox-bare400"
		st := newInboxTransientStore()
		seedInboxTransientBaseSettings(t, st, "autonomous")
		st.seedOrigin(t, "box", sid, assistant.OriginInbox, "")
		seedInboxAgentBinding(t, st, assistantwire.ModelBinding{
			Provider: "launcher.super-relay",
			Model:    "sonnet-5-5",
		})
		sess := inboxFailedSession(sid, "", "super-relay", "claude", "sonnet-5-5", bare400Err, turnAt)
		sess.TurnErrorCode = proto.TurnErrorUpstreamInvalidArgument
		// Retries=1 represents the second attempt where ordinary sessions would substitute retryModel.
		st.seedDueTransientWork(t, "box", sid, turnAt, bare400Err, 1)
		hub := newInboxTransientHub(true, sess)

		runInboxServiceUntil(t, hub, st, func() bool {
			e, ok := st.entry("box", sid)
			return ok && e.WakeAt == nil
		})
		if sends := hub.takeSends(); len(sends) != 0 {
			t.Fatalf("bare-400 second attempt must not override inbox session with alternative model: %+v", sends)
		}
	})

	t.Run("matching_binding_stays_bare_with_origin_attestation", func(t *testing.T) {
		const sid = "s-inbox-match"
		st := newInboxTransientStore()
		seedInboxTransientBaseSettings(t, st, "")
		st.seedOrigin(t, "box", sid, assistant.OriginInbox, "")
		seedInboxAgentBinding(t, st, assistantwire.ModelBinding{
			Provider: "launcher.ark-plan",
			Model:    "claude-opus-4-6",
			Effort:   "high",
		})
		sess := inboxFailedSession(sid, "", "ark-plan", "claude", "claude-opus-4-6", "API Error: 503 Service Unavailable", turnAt)
		sess.Effort = "high"
		st.seedDueTransientWork(t, "box", sid, turnAt, sess.TurnError, 0)
		hub := newInboxTransientHub(true, sess)

		runInboxServiceUntil(t, hub, st, func() bool {
			e, ok := st.entry("box", sid)
			return ok && e.WakeAt == nil && hub.sendCount() == 1
		})
		sends := hub.takeSends()
		if len(sends) != 1 {
			t.Fatalf("got %d sends, want 1", len(sends))
		}
		got := sends[0]
		for _, k := range []string{"launcher", "model", "effort", "model_fingerprint"} {
			if _, exists := got[k]; exists {
				t.Fatalf("matching binding should stay bare without %q: %+v", k, got)
			}
		}
		if got["origin"] != assistant.OriginInbox || got["origin_known"] != true {
			t.Fatalf("bare inbox retry missing origin attestation: %+v", got)
		}
	})
}

// Layer 2 + Pitfall A: Cross-engine inbox.agent switch (claude/super-relay -> codex) clears the
// work wake cleanly without sending to the old session and without entering DeliverWake's 2m loop.
func TestInboxTransientRetryCrossEngineClearsWakeWithoutLoop(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	turnAt := now.Add(-2 * time.Minute)
	const sid = "s-inbox-cross"
	const errText = "API Error: 503 Service Unavailable"

	st := newInboxTransientStore()
	seedInboxTransientBaseSettings(t, st, "")
	st.seedOrigin(t, "box", sid, assistant.OriginInbox, "")
	seedInboxAgentBinding(t, st, assistantwire.ModelBinding{
		Provider: "launcher.codex",
		Model:    "gpt-5.3-codex",
	})
	st.seedDueTransientWork(t, "box", sid, turnAt, errText, 0)
	hub := newInboxTransientHub(true, inboxFailedSession(sid, "", "super-relay", "claude", "sonnet-5-5", errText, turnAt))

	runInboxServiceUntil(t, hub, st, func() bool {
		e, ok := st.entry("box", sid)
		return ok && e.WakeAt == nil && e.Work.WakeAt.IsZero()
	})
	if sends := hub.takeSends(); len(sends) != 0 {
		t.Fatalf("cross-engine inbox retry sent to old session: %+v", sends)
	}
	e, ok := st.entry("box", sid)
	if !ok || e.WakeAt != nil || !e.Work.WakeAt.IsZero() || e.Work.Max != 0 {
		t.Fatalf("cross-engine inbox wake not cleared cleanly (would loop): %+v", e)
	}
}

// Layer 2 + Fail-closed: A ModelPicksKey store read error stops the inbox retry cleanly without
// sending bare stale params and without looping.
func TestInboxTransientRetryModelPickReadErrorFailsClosed(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	turnAt := now.Add(-2 * time.Minute)
	const sid = "s-inbox-pick-err"
	const errText = "API Error: 503 Service Unavailable"

	st := newInboxTransientStore()
	seedInboxTransientBaseSettings(t, st, "")
	st.seedOrigin(t, "box", sid, assistant.OriginInbox, "")
	seedInboxAgentBinding(t, st, assistantwire.ModelBinding{
		Provider: "launcher.ark-plan",
		Model:    "claude-opus-4-6",
	})
	st.failReadKeys[models.ModelPicksKey] = errors.New("db timeout reading model_picks")
	st.seedDueTransientWork(t, "box", sid, turnAt, errText, 0)
	hub := newInboxTransientHub(true, inboxFailedSession(sid, "", "super-relay", "claude", "sonnet-5-5", errText, turnAt))

	runInboxServiceUntil(t, hub, st, func() bool {
		e, ok := st.entry("box", sid)
		return ok && e.WakeAt == nil && e.Work.WakeAt.IsZero()
	})
	if sends := hub.takeSends(); len(sends) != 0 {
		t.Fatalf("fail-closed model_picks read error sent stale bare retry: %+v", sends)
	}
}

// Owner-continued turn on a closed inbox item: when the user explicitly sent a follow-up message
// in an older inbox conversation and that turn hit a transient error, agents_work still recovers
// the owner's turn while aligning it through PrepareInboxSessionSend.
func TestInboxOwnerContinuedClosedItemRecoversWithAlignedModel(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	turnAt := now.Add(-2 * time.Minute)
	const itemID, sid = "lark:f1:owner-cont", "s-inbox-owner-cont"
	const errText = "API Error: 503 Service Unavailable"

	st := newInboxTransientStore()
	seedInboxTransientBaseSettings(t, st, "")
	st.seedOrigin(t, "box", sid, assistant.OriginInbox, itemID)
	doneAt := now.Add(-10 * time.Minute)
	st.seedInboxItem(t, map[string]any{
		"id": itemID, "source": "lark", "kind": "dm", "title": "Already replied",
		"done_at": doneAt, "done_by": "replied", "updated_at": now, "arrived_at": now,
		"handling": map[string]any{"owner": "ai", "state": assistant.HandlingDone, "machine_id": "box", "session_id": sid},
		"agent":    map[string]any{"state": assistant.AgentSkipped, "machine_id": "box", "session_id": sid},
	})
	seedInboxAgentBinding(t, st, assistantwire.ModelBinding{
		Provider: "launcher.ark-plan",
		Model:    "claude-opus-4-6",
		Effort:   "high",
	})
	sess := inboxFailedSession(sid, itemID, "super-relay", "claude", "sonnet-5-5", errText, turnAt)
	hub := newInboxTransientHub(true, sess)

	svc := newInboxTransientService(t, hub, st)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		svc.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})

	// Simulate an owner-initiated follow-up turn in the closed inbox session.
	ref := assistant.SessionRef{MachineID: "box", SessionID: sid}
	svc.UserSpokeMessage(ctx, ref, "Please also summarize the timeline", "user-msg-1", true)
	working := sess
	working.Status, working.State, working.TurnError, working.TurnErrorKind = proto.StatusWorking, proto.StateWorking, "", ""
	hub.setSessions("box", working)
	svc.TurnStarted(ctx, ref)

	failed := sess
	failed.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	hub.setSessions("box", failed)
	svc.TurnEnded(ctx, ref)

	// Owner-continued turn on a closed inbox item must survive Attempt #1 (including across manager
	// restart), survive Attempt #2 after SourceAutoContinue overwrites in-memory availLastRound with
	// RoundOther, and clear OwnerContinued once a clean turn finishes.
	st.drainPuts()
	waitUntil(t, 10*time.Second, st, hub, "initial owner-continued triage", func() bool {
		e, ok := st.entry("box", sid)
		return ok && e.WakeAt != nil && e.Work.On == proto.WaitTransient && e.OwnerContinued
	})

	// Simulate manager restart before Attempt #1 fires (empty in-memory avail map).
	cancel()
	<-stopped
	st.forceWakeDue("box", sid)
	st.drainPuts()

	svc2 := newInboxTransientService(t, hub, st)
	ctx2, cancel2 := context.WithCancel(context.Background())
	stopped2 := make(chan struct{})
	go func() {
		defer close(stopped2)
		svc2.Run(ctx2)
	}()
	t.Cleanup(func() {
		cancel2()
		<-stopped2
	})

	waitUntil(t, 5*time.Second, st, hub, "attempt #1 send after restart", func() bool {
		e, ok := st.entry("box", sid)
		return ok && e.WakeAt == nil && e.Retries == 1 && e.OwnerContinued && hub.sendCount() == 1
	})
	sends := hub.takeSends()
	if len(sends) != 1 || sends[0]["launcher"] != "ark-plan" || sends[0]["model"] != "claude-opus-4-6" || sends[0]["effort"] != "high" {
		t.Fatalf("attempt #1 owner-continued retry did not align: %+v", sends)
	}

	// Simulate Attempt #1 failing with 503: TurnStarted/TurnEnded overwrite in-memory avail to RoundOther.
	working2 := sess
	working2.Status, working2.State, working2.TurnError, working2.TurnErrorKind = proto.StatusWorking, proto.StateWorking, "", ""
	hub.setSessions("box", working2)
	svc2.TurnStarted(ctx2, ref)

	failed2 := sess
	failed2.UpdatedAt = failed.UpdatedAt.Add(10 * time.Second)
	hub.setSessions("box", failed2)
	st.drainPuts()
	svc2.TurnEnded(ctx2, ref)

	waitUntil(t, 10*time.Second, st, hub, "attempt #2 owner-continued triage", func() bool {
		e, ok := st.entry("box", sid)
		return ok && e.WakeAt != nil && e.Retries == 1 && e.OwnerContinued && e.Work.On == proto.WaitTransient
	})

	// Fire Attempt #2 on a restarted manager as well to confirm durable OwnerContinued survives restart.
	cancel2()
	<-stopped2
	st.forceWakeDue("box", sid)
	st.drainPuts()

	svc3 := newInboxTransientService(t, hub, st)
	ctx3, cancel3 := context.WithCancel(context.Background())
	stopped3 := make(chan struct{})
	go func() {
		defer close(stopped3)
		svc3.Run(ctx3)
	}()
	t.Cleanup(func() {
		cancel3()
		<-stopped3
	})
	waitUntil(t, 5*time.Second, st, hub, "attempt #2 send with aligned model", func() bool {
		e, ok := st.entry("box", sid)
		return ok && e.WakeAt == nil && e.Retries == 2 && hub.sendCount() == 1
	})
	sends = hub.takeSends()
	if len(sends) != 1 || sends[0]["launcher"] != "ark-plan" || sends[0]["model"] != "claude-opus-4-6" || sends[0]["effort"] != "high" {
		t.Fatalf("attempt #2 owner-continued retry did not align: %+v", sends)
	}

	// A subsequent clean turn must clear OwnerContinued so later unrelated failures do not inherit it.
	clean := sess
	clean.Status, clean.State, clean.TurnError, clean.TurnErrorKind = proto.StatusDone, proto.StateUnread, "", ""
	clean.LastText = "Timeline summarized."
	clean.UpdatedAt = failed2.UpdatedAt.Add(10 * time.Second)
	hub.setSessions("box", clean)
	st.drainPuts()
	svc3.TurnEnded(ctx3, ref)
	waitUntil(t, 10*time.Second, st, hub, "clean turn clearing OwnerContinued", func() bool {
		e, ok := st.entry("box", sid)
		return ok && !e.OwnerContinued && e.Retries == 0
	})
}

// P1-1: actOn and early-exit workWake must use read-only target inspection without invoking
// PrepareInboxSessionSend (no HalfOpen probe leak or double fallback telemetry).
func TestInboxTransientNoProbeLeakInActOnOrEarlyExitWorkWake(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	turnAt := now.Add(-2 * time.Minute)
	const sid = "s-inbox-no-leak"
	const errText = "API Error: 503 Service Unavailable"

	seedFallbackChain := func(t *testing.T, st *inboxTransientStore) {
		t.Helper()
		fb := []assistantwire.PurposeFallbackBinding{{Provider: "launcher.claude", Model: "claude-opus-4-6"}}
		if err := st.PutSetting(context.Background(), models.ModelRecordKey(models.PurposeAgent), models.ModelRecord{
			Revision:  1,
			Binding:   assistantwire.ModelBinding{Provider: "launcher.super-relay", Model: "sonnet-5-5"},
			Fallbacks: &fb,
		}); err != nil {
			t.Fatalf("seed inbox.agent fallback chain: %v", err)
		}
		if err := st.PutSetting(context.Background(), models.LaunchersHealthKey, models.HealthStore{
			Records: []models.LauncherHealth{{
				Machine:   "box",
				Launcher:  "super-relay",
				State:     models.HealthBlocked,
				Kind:      models.ErrKindUpstream,
				Error:     "no eligible upstream account",
				CheckedAt: now,
			}},
		}); err != nil {
			t.Fatalf("seed launchers.health: %v", err)
		}
	}

	t.Run("actOn_schedules_without_fallback_telemetry_or_probe_claim", func(t *testing.T) {
		st := newInboxTransientStore()
		seedInboxTransientBaseSettings(t, st, "")
		st.seedOrigin(t, "box", sid, assistant.OriginInbox, "")
		seedFallbackChain(t, st)
		hub := newInboxTransientHub(true, inboxFailedSession(sid, "", "super-relay", "claude", "sonnet-5-5", errText, turnAt))

		svc := newInboxTransientService(t, hub, st)
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			svc.Run(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-stopped
		})
		waitUntil(t, 5*time.Second, st, hub, "actOn scheduling wake", func() bool {
			e, ok := st.entry("box", sid)
			return ok && e.WakeAt != nil && e.Work.On == proto.WaitTransient
		})
		if got := sumFallbackRoutes(queryInboxPurposeHealth(t, svc)); got != 0 {
			t.Fatalf("actOn mutated fallback telemetry without sending: fallback_routes=%d, want 0", got)
		}
	})

	t.Run("early_exit_workWake_does_not_mutate_fallback_telemetry_and_real_send_counts_once", func(t *testing.T) {
		st := newInboxTransientStore()
		seedInboxTransientBaseSettings(t, st, "")
		// Keep triage enabled so workLoop ticks and enters workWake, while transient_retry=false
		// causes workWake to exit early at !sw.wakes(e.Work) after peekInboxTransientTarget.
		if err := st.PutSetting(context.Background(), "agents.triage", map[string]any{
			"enabled":         true,
			"transient_retry": false,
		}); err != nil {
			t.Fatalf("disable transient_retry: %v", err)
		}
		st.seedOrigin(t, "box", sid, assistant.OriginInbox, "")
		seedFallbackChain(t, st)
		st.seedDueTransientWork(t, "box", sid, turnAt, errText, 0)
		hub := newInboxTransientHub(true, inboxFailedSession(sid, "", "super-relay", "claude", "sonnet-5-5", errText, turnAt))

		svc := newInboxTransientService(t, hub, st)
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			svc.Run(ctx)
		}()
		waitUntil(t, 5*time.Second, st, hub, "early-exit workWake clearing wake", func() bool {
			e, ok := st.entry("box", sid)
			return ok && e.WakeAt == nil
		})
		if sends := hub.takeSends(); len(sends) != 0 {
			t.Fatalf("disabled transient_retry unexpectedly sent: %+v", sends)
		}
		if got := sumFallbackRoutes(queryInboxPurposeHealth(t, svc)); got != 0 {
			t.Fatalf("early-exit workWake mutated fallback telemetry: fallback_routes=%d, want 0", got)
		}
		cancel()
		<-stopped

		// Now enable transient_retry and execute the real send: fallback telemetry must count exactly once.
		if err := st.PutSetting(context.Background(), "agents.triage", map[string]any{
			"enabled":         false,
			"transient_retry": true,
		}); err != nil {
			t.Fatalf("enable transient_retry: %v", err)
		}
		st.seedDueTransientWork(t, "box", sid, turnAt, errText, 0)
		svc2 := newInboxTransientService(t, hub, st)
		ctx2, cancel2 := context.WithCancel(context.Background())
		stopped2 := make(chan struct{})
		go func() {
			defer close(stopped2)
			svc2.Run(ctx2)
		}()
		t.Cleanup(func() {
			cancel2()
			<-stopped2
		})
		waitUntil(t, 5*time.Second, st, hub, "real fallback send", func() bool {
			e, ok := st.entry("box", sid)
			return ok && e.WakeAt == nil && hub.sendCount() == 1
		})
		sends := hub.takeSends()
		if len(sends) != 1 || sends[0]["launcher"] != "claude" || sends[0]["model"] != "claude-opus-4-6" {
			t.Fatalf("real send did not route to healthy backup: %+v", sends)
		}
		if got := sumFallbackRoutes(queryInboxPurposeHealth(t, svc2)); got != 1 {
			t.Fatalf("real send recorded fallback_routes=%d, want 1", got)
		}
	})
}

// P1-3: Existing Codex inbox session retries pass session_id to PrepareInboxSessionSend and never
// inject fresh-session service_tier.
func TestInboxTransientRetryExistingCodexSessionOmitsServiceTier(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	turnAt := now.Add(-2 * time.Minute)
	const sid = "s-inbox-codex"
	const errText = "API Error: 503 Service Unavailable"

	st := newInboxTransientStore()
	seedInboxTransientBaseSettings(t, st, "")
	st.seedOrigin(t, "box", sid, assistant.OriginInbox, "")
	seedInboxAgentBinding(t, st, assistantwire.ModelBinding{
		Provider: "launcher.codex",
		Model:    "gpt-5.4-codex",
	})
	st.seedDueTransientWork(t, "box", sid, turnAt, errText, 0)
	hub := newInboxTransientHub(true, inboxFailedSession(sid, "", "codex-old", "codex", "gpt-5.3-codex", errText, turnAt))

	runInboxServiceUntil(t, hub, st, func() bool {
		e, ok := st.entry("box", sid)
		return ok && e.WakeAt == nil && hub.sendCount() == 1
	})
	sends := hub.takeSends()
	if len(sends) != 1 {
		t.Fatalf("got %d sends, want 1", len(sends))
	}
	if sends[0]["session_id"] != sid || sends[0]["launcher"] != "codex" || sends[0]["model"] != "gpt-5.4-codex" {
		t.Fatalf("codex inbox retry did not align: %+v", sends[0])
	}
	if _, hasTier := sends[0]["service_tier"]; hasTier {
		t.Fatalf("existing codex session retry must not inject service_tier: %+v", sends[0])
	}
}

// P1-4: HTTP 429 on stale launcher/model + same-engine switch must not poison the healthy target
// launcher in ratePace, while AcquireWorkerWake paces against the updated target (launcher, model).
func TestInboxTransient429SwitchDoesNotPoisonTargetRatePace(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	turnAt := now.Add(-2 * time.Minute)
	const err429 = "API Error: 429 Too Many Requests; Retry-After: 120"

	t.Run("old_429_does_not_poison_new_healthy_target", func(t *testing.T) {
		const sid = "s-inbox-429-switch"
		st := newInboxTransientStore()
		seedInboxTransientBaseSettings(t, st, "")
		st.seedOrigin(t, "box", sid, assistant.OriginInbox, "")
		seedInboxAgentBinding(t, st, assistantwire.ModelBinding{
			Provider: "launcher.ark-plan",
			Model:    "claude-opus-4-6",
		})
		sess := inboxFailedSession(sid, "", "super-relay", "claude", "sonnet-5-5", err429, turnAt)
		sess.SetQuotaScope("stale-super-relay-scope")
		hub := newInboxTransientHub(true, sess)

		svc := newInboxTransientService(t, hub, st)
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			svc.Run(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-stopped
		})

		waitUntil(t, 5*time.Second, st, hub, "429 switch triage wake", func() bool {
			e, ok := st.entry("box", sid)
			return ok && e.WakeAt != nil && e.Work.On == proto.WaitTransient
		})
		e, _ := st.entry("box", sid)
		if wait := e.WakeAt.Sub(time.Now()); wait > 60*time.Second {
			t.Fatalf("switched target inherited old launcher's 120s Retry-After: wait=%s", wait)
		}

		// On the SAME running service (sharing in-memory ratePace), the switched wake must fire
		// instead of being deferred for 120s by a poisoned ark-plan ratePace entry.
		waitUntil(t, 25*time.Second, st, hub, "switched 429 send without target poisoning", func() bool {
			return hub.sendCount() == 1
		})
		sends := hub.takeSends()
		if len(sends) != 1 || sends[0]["launcher"] != "ark-plan" || sends[0]["model"] != "claude-opus-4-6" {
			t.Fatalf("switched 429 retry did not align to healthy ark-plan: %+v", sends)
		}
	})

	t.Run("target_pacing_defers_when_updated_target_model_is_rate_limited", func(t *testing.T) {
		const sid = "s-inbox-429-paced"
		const siblingSID = "s-ark-429-sibling"
		st := newInboxTransientStore()
		seedInboxTransientBaseSettings(t, st, "")
		st.seedOrigin(t, "box", sid, assistant.OriginInbox, "")
		seedInboxAgentBinding(t, st, assistantwire.ModelBinding{
			Provider: "launcher.ark-plan",
			Model:    "claude-opus-4-6",
		})
		inboxSess := inboxFailedSession(sid, "", "super-relay", "claude", "sonnet-5-5", err429, turnAt)
		inboxSess.SetQuotaScope("stale-super-relay-scope")
		// Sibling session on ark-plan/claude-opus-4-6 trips ark-plan's real 429 cooldown in ratePace.
		arkSibling := proto.Session{
			MachineID: "box", SessionID: siblingSID, Title: siblingSID,
			Status: proto.StatusDone, State: proto.StateUnread,
			Launcher: "ark-plan", Agent: "claude", Model: "claude-opus-4-6",
			TurnError: err429, TurnErrorKind: proto.TurnErrorTransient, UpdatedAt: turnAt,
		}
		hub := newInboxTransientHub(true, arkSibling)

		svc := newInboxTransientService(t, hub, st)
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			svc.Run(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-stopped
		})

		// First let sibling record ark-plan/claude-opus-4-6's 120s rate limit via actOn.
		waitUntil(t, 5*time.Second, st, hub, "ark-plan sibling recording 429 cooldown", func() bool {
			e, ok := st.entry("box", siblingSID)
			return ok && e.WakeAt != nil && e.WakeAt.Sub(time.Now()) > 60*time.Second
		})

		// Now introduce the inbox session switching from super-relay/sonnet-5-5 -> ark-plan/claude-opus-4-6
		// and trigger its wake via TurnEnded; AcquireWorkerWake must defer on ark-plan/claude-opus-4-6.
		st.seedDueTransientWork(t, "box", sid, turnAt, err429, 0)
		hub.setSessions("box", arkSibling, inboxSess)
		// Trigger a workTick on a due wake? Seed a fresh turn end so triage schedules a short wake,
		// then wait for workLoop to try delivering it and see AcquireWorkerWake push WakeAt > 60s out.
		inboxSess.UpdatedAt = time.Now().UTC().Truncate(time.Second)
		hub.setSessions("box", arkSibling, inboxSess)
		st.drainPuts()
		svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: sid})

		waitUntil(t, 25*time.Second, st, hub, "inbox retry deferred by ark-plan/claude-opus-4-6 cooldown", func() bool {
			e, ok := st.entry("box", sid)
			return ok && e.WakeAt != nil && e.WakeAt.Sub(time.Now()) > 60*time.Second
		})
		if sends := hub.takeSends(); len(sends) != 0 {
			t.Fatalf("inbox retry bypassed updated target model's 429 cooldown: %+v", sends)
		}
	})
}

// P2-1: User-triggered draft-agent handoffs (PendingSuggestion==true on an open item) keep
// transient recovery running even when inbox.agent is disabled, and retire once resolved or closed.
func TestInboxDraftAgentPendingSuggestionRecoversWhenInboxAgentDisabled(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	turnAt := now.Add(-2 * time.Minute)
	const errText = "API Error: 503 Service Unavailable"

	t.Run("open_pending_suggestion_recovers_with_aligned_model", func(t *testing.T) {
		const itemID, sid = "lark:f1:draft-open", "s-draft-open"
		st := newInboxTransientStore()
		seedInboxTransientBaseSettings(t, st, "")
		st.seedOrigin(t, "box", sid, assistant.OriginInbox, itemID)
		seedInboxAgentBinding(t, st, assistantwire.ModelBinding{
			Provider: "launcher.ark-plan",
			Model:    "claude-opus-4-6",
		})
		st.seedInboxItem(t, map[string]any{
			"id": itemID, "source": "lark", "kind": "dm", "title": "Draft me",
			"updated_at": now, "arrived_at": now,
			"handoffs": []map[string]any{
				{"machine_id": "box", "session_id": sid, "at": now, "pending_suggestion": true},
			},
		})
		st.seedDueTransientWork(t, "box", sid, turnAt, errText, 0)
		// inbox.agent is disabled, yet draft-agent is user-triggered and must still recover.
		hub := newInboxTransientHub(false, inboxFailedSession(sid, itemID, "super-relay", "claude", "sonnet-5-5", errText, turnAt))

		runInboxServiceUntil(t, hub, st, func() bool {
			e, ok := st.entry("box", sid)
			return ok && e.WakeAt == nil && hub.sendCount() == 1
		})
		sends := hub.takeSends()
		if len(sends) != 1 || sends[0]["launcher"] != "ark-plan" || sends[0]["model"] != "claude-opus-4-6" {
			t.Fatalf("draft-agent retry did not send with aligned model: %+v", sends)
		}
	})

	for _, tc := range []struct {
		name              string
		closed            bool
		pendingSuggestion bool
	}{
		{name: "resolved_suggestion_retires", closed: false, pendingSuggestion: false},
		{name: "closed_item_pending_suggestion_retires", closed: true, pendingSuggestion: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const itemID, sid = "lark:f1:draft-done", "s-draft-done"
			st := newInboxTransientStore()
			seedInboxTransientBaseSettings(t, st, "")
			st.seedOrigin(t, "box", sid, assistant.OriginInbox, itemID)
			item := map[string]any{
				"id": itemID, "source": "lark", "kind": "dm", "title": "Draft done",
				"updated_at": now, "arrived_at": now,
				"handoffs": []map[string]any{
					{"machine_id": "box", "session_id": sid, "at": now, "pending_suggestion": tc.pendingSuggestion},
				},
			}
			if tc.closed {
				item["done_at"] = now.Add(-time.Minute)
				item["done_by"] = "replied"
			}
			st.seedInboxItem(t, item)
			st.seedDueTransientWork(t, "box", sid, turnAt, errText, 0)
			hub := newInboxTransientHub(false, inboxFailedSession(sid, itemID, "super-relay", "claude", "sonnet-5-5", errText, turnAt))

			runInboxServiceUntil(t, hub, st, func() bool {
				e, ok := st.entry("box", sid)
				return ok && e.WakeAt == nil
			})
			if sends := hub.takeSends(); len(sends) != 0 {
				t.Fatalf("%s unexpectedly sent retry: %+v", tc.name, sends)
			}
		})
	}
}

// P2-2: An assistant.origins store read error on OriginInbox with empty OriginRef fails closed
// ("inbox state unavailable") and postpones the wake instead of falling through to a bare send.
func TestInboxOriginStoreErrorDefersSafelyWithoutBareSend(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	turnAt := now.Add(-2 * time.Minute)
	const sid = "s-inbox-origin-err"
	const errText = "API Error: 503 Service Unavailable"

	st := newInboxTransientStore()
	seedInboxTransientBaseSettings(t, st, "")
	st.failReadKeys["assistant.origins"] = errors.New("db timeout reading assistant.origins")
	st.seedDueTransientWork(t, "box", sid, turnAt, errText, 0)
	hub := newInboxTransientHub(true, inboxFailedSession(sid, "", "super-relay", "claude", "sonnet-5-5", errText, turnAt))

	runInboxServiceUntil(t, hub, st, func() bool {
		e, ok := st.entry("box", sid)
		return ok && e.WakeAt != nil && e.WakeAt.After(time.Now().Add(30*time.Second))
	})
	if sends := hub.takeSends(); len(sends) != 0 {
		t.Fatalf("origin store read error failed open and sent retry: %+v", sends)
	}
}

// P2-3: workView memoizes InboxConfigMethod to at most 1 fresh RPC across K failed historical inbox
// sessions scanned in a single backfillWork pass.
func TestInboxBackfillMemoizesInboxConfigPerPass(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	turnAt := now.Add(-2 * time.Minute)
	const errText = "API Error: 503 Service Unavailable"

	st := newInboxTransientStore()
	seedInboxTransientBaseSettings(t, st, "")
	const histCount = 8
	sessions := make([]proto.Session, 0, histCount+1)
	for i := 1; i <= histCount; i++ {
		itemID := fmt.Sprintf("lark:f1:hist-%d", i)
		sid := fmt.Sprintf("s-inbox-hist-%d", i)
		st.seedOrigin(t, "box", sid, assistant.OriginInbox, itemID)
		st.seedInboxItem(t, map[string]any{
			"id": itemID, "source": "lark", "kind": "dm", "title": "Old closed",
			"done_at": now.Add(-time.Hour), "done_by": "replied", "updated_at": now, "arrived_at": now,
			"handling": map[string]any{"owner": "ai", "state": assistant.HandlingDone, "machine_id": "box", "session_id": sid},
			"agent":    map[string]any{"state": assistant.AgentSkipped, "machine_id": "box", "session_id": sid},
		})
		sessions = append(sessions, inboxFailedSession(sid, itemID, "super-relay", "claude", "sonnet-5-5", errText, turnAt))
	}
	// Add an ordinary session at the end so we know backfill scanned all historical inbox rows.
	sessions = append(sessions, proto.Session{
		MachineID: "box", SessionID: "s-ordinary-sentinel", Title: "ord",
		Status: proto.StatusDone, State: proto.StateUnread,
		Launcher: "claude", Agent: "claude", Model: "claude-opus-4-6",
		TurnError: errText, TurnErrorKind: proto.TurnErrorTransient, UpdatedAt: turnAt,
	})
	hub := newInboxTransientHub(true, sessions...)

	runInboxServiceUntil(t, hub, st, func() bool {
		e, ok := st.entry("box", "s-ordinary-sentinel")
		return ok && e.WakeAt != nil
	})
	for i := 1; i <= histCount; i++ {
		if e, ok := st.entry("box", fmt.Sprintf("s-inbox-hist-%d", i)); ok && e.WakeAt != nil {
			t.Fatalf("historical closed inbox session %d enrolled in agents_work: %+v", i, e)
		}
	}
	// At most 1 startup inboxLoop call + 1 memoized workView call across all 8 historical inbox rows.
	if calls := hub.inboxCfgCallCount(); calls < 1 || calls > 2 {
		t.Fatalf("backfillWork made %d InboxConfigMethod RPCs for %d inbox sessions, want <=2 (1 per workView pass)", calls, histCount)
	}
}
