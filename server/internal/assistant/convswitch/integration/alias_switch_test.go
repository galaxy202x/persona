package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type aliasHub struct{ *handoffTestHub }

func (h aliasHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceDevicesList {
		return json.Marshal(map[string]any{"devices": []assistantwire.Device{{ID: "server", Online: true, Reachable: true}, {ID: "former", Online: true, Reachable: true}}})
	}
	return h.handoffTestHub.DeviceCall(ctx, call)
}

type switchAliasDevices struct {
	*lookupTestDevices
	hub     *handoffTestHub
	current string
}

func (d *switchAliasDevices) Canonical(id string) string {
	if d.current != "" && (id == "former" || id == "server") {
		return d.current
	}
	return id
}

func (d *switchAliasDevices) PhysicalAliases(id string) []string {
	if d.current != "" && d.Canonical(id) == d.current {
		return []string{"former", "server"}
	}
	return []string{id}
}

func (d *switchAliasDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: d.Canonical(machine), Method: method, Params: params})
}

func switchAliasService(store assistant.Store) *assistant.Service {
	return switchServiceOn(store, "server", "claude")
}

func switchServiceOn(store assistant.Store, current, launcher string) *assistant.Service {
	hub := newHandoffTestHub()
	hub.engines["gateway"] = "codex"
	hub.engines["gw"] = "claude"
	row := proto.Session{MachineID: "server", SessionID: "chat", Cwd: "/home/user/.persona/assistant", Assistant: true, Agent: "claude", Launcher: launcher, Status: proto.StatusIdle}
	active := row
	active.SessionID = "active"
	rows := map[string][]proto.Session{"server": {row, active}, "former": {row, active}}
	if current == "" {
		row.MachineID = "former"
		rows["former"][0] = row
	}
	for machine := range rows {
		hub.sessions[[2]string{machine, "chat"}] = rows[machine][0]
	}
	devs := &switchAliasDevices{&lookupTestDevices{Devices: devices.New(devices.Options{}), rows: rows}, hub, current}
	return assistant.New(assistant.Options{Hub: aliasHub{hub}, Devices: devs, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
}

func aliasRoot(machine string) *db.LogicalConversation {
	return &db.LogicalConversation{MachineID: machine, SessionID: "chat", Epoch: 1, Segments: []logwire.Segment{
		makeTestSegment("first", 1, machine, "chat", "claude", "claude", "", "", "history", "active"),
	}}
}

func aliasRequest(s *assistant.Service, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/assistant/"+path, strings.NewReader(body)))
	return w
}

func startAliasSwitch(s *assistant.Service, machine string) *httptest.ResponseRecorder {
	return aliasRequest(s, http.MethodPost, "conversations/chat/switch", `{"source_machine_id":"`+machine+`","operation_id":"change","expected_epoch":1,"machine_id":"server","launcher":"codex"}`)
}

func TestLogicalSwitchMachineAlias(t *testing.T) {
	for _, pair := range [][2]string{{"former", "server"}, {"server", "former"}} {
		root, alias := pair[0], pair[1]
		t.Run(root+"-via-"+alias, func(t *testing.T) {
			st := newHandoffTestStore()
			st.putConv(aliasRoot(root))
			s := switchAliasService(st)
			for _, machine := range []string{alias, root, alias} {
				w := startAliasSwitch(s, machine)
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
					t.Fatalf("switch via %s: %d %s", machine, w.Code, w.Body)
				}
			}
			ops := st.startedSwitches()
			if len(ops) != 1 || decodeSwitchReq(t, ops[0]).Launcher != "codex" {
				t.Fatalf("started %+v", ops)
			}
			op, err := st.ConversationSwitch(t.Context(), root, "chat", "change")
			if err != nil || op == nil {
				t.Fatalf("missing root operation: %+v %v", op, err)
			}
			s = switchAliasService(st)
			for _, machine := range []string{alias, root} {
				w := aliasRequest(s, http.MethodGet, "conversations/chat/switch/change?machine_id="+machine, "")
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
					t.Fatalf("observe via %s: %d %s", machine, w.Code, w.Body)
				}
			}
		})
	}
}

// A saved batch keeps the caller's address even if a restart loses the progress
// write. The operation itself and its epoch fence belong to the registered root.
func TestLogicalSwitchAliasBatchRecovery(t *testing.T) {
	for _, pair := range [][2]string{{"former", "server"}, {"server", "former"}} {
		root, alias := pair[0], pair[1]
		for _, cancel := range []bool{false, true} {
			action, phase := "accept", "accepted"
			if cancel {
				action, phase = "cancel", "rejected"
			}
			t.Run(root+"/"+action, func(t *testing.T) {
				ctx := t.Context()
				st, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
				must(t, st.AdoptConversation(ctx, root, "chat", "first", "claude", "history"))
				item := convswitch.ConversationSwitchItem{Machine: alias, ConversationID: "chat", OperationID: "change", ExpectedEpoch: 1, Outcome: convswitch.Queued,
					Before: models.ConversationExecution{Machine: alias, Launcher: "claude"}, Target: models.ConversationExecution{Machine: "server", Launcher: "codex"}}
				run := func(want string) {
					t.Helper()
					batch := convswitch.ConversationSwitchBatch{ID: "batch", Items: []convswitch.ConversationSwitchItem{item}}
					must(t, st.PutSetting(ctx, convswitch.SwitchesKey, convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{batch}}))
					w := aliasRequest(switchAliasService(st), http.MethodGet, "conversation-switches/batch", "")
					var report convswitch.ConversationSwitchReport
					if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &report) != nil || len(report.Items) != 1 || report.Items[0].Outcome != want {
						t.Fatalf("want %s, got %d %s", want, w.Code, w.Body)
					}
				}
				run(convswitch.Switching)
				if cancel {
					item.Cancel = true
				} else {
					target := logwire.Segment{ID: "second", MachineID: "server", SessionID: "target", Engine: "codex", Launcher: "codex", SourceHistory: "next"}
					must(t, st.PrepareConversationSegment(ctx, root, "chat", "change", target, db.SegmentRoute{}, 7))
					must(t, st.ActivateConversationSegment(ctx, root, "chat", "change", 1))
				}
				run(convswitch.Switched)
				// Lose the settlement write too. The next pass must recognize its own cancellation or acceptance.
				run(convswitch.Switched)
				op, err := st.ConversationSwitch(ctx, root, "chat", "change")
				must(t, err)
				if op == nil || op.Phase != phase {
					t.Fatalf("root receipt: %+v, want %s", op, phase)
				}
				other, err := st.ConversationSwitch(ctx, alias, "chat", "change")
				must(t, err)
				if other != nil {
					t.Fatalf("duplicate receipt under alias: %+v", other)
				}
				s := switchAliasService(st)
				for _, machine := range pair {
					w := aliasRequest(s, http.MethodGet, "conversations/chat/switch/change?machine_id="+machine, "")
					if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"`+phase+`"`) {
						t.Fatalf("settled receipt via %s: %d %s", machine, w.Code, w.Body)
					}
				}
			})
		}
	}
}

func TestLogicalSwitchAliasRefusals(t *testing.T) {
	for _, scenario := range []string{"private segment", "deleted", "other computer", "conflicting roots", "index error"} {
		t.Run(scenario, func(t *testing.T) {
			st := &failingLogicalStore{handoffTestStore: newHandoffTestStore()}
			root := aliasRoot("former")
			machine := "server"
			switch scenario {
			case "private segment":
				root.SessionID = "public"
			case "deleted":
				root.Deleted = true
			case "other computer":
				machine = "elsewhere"
			case "conflicting roots":
				st.putConv(aliasRoot("server"))
			case "index error":
				failure := errors.New("logical index unavailable")
				st.failErr.Store(&failure)
			}
			st.putConv(root)
			s := switchAliasService(st)
			w := startAliasSwitch(s, machine)
			if w.Code < 400 || len(st.startedSwitches()) != 0 {
				t.Fatalf("switch: %d %s", w.Code, w.Body)
			}
			read := aliasRequest(s, http.MethodGet, "conversations/chat/switch/change?machine_id="+machine, "")
			if read.Code < 400 {
				t.Fatalf("unexpected receipt: %d %s", read.Code, read.Body)
			}
			if scenario == "index error" {
				if read.Code != http.StatusBadGateway || w.Code != http.StatusBadGateway {
					t.Fatalf("index failure mistaken for absence: start %d %s, read %d %s", w.Code, w.Body, read.Code, read.Body)
				}
			}
		})
	}
}

func TestLogicalSwitchAliasFallbackQueue(t *testing.T) {
	for _, pair := range [][2]string{{"former", "server"}, {"server", "former"}} {
		root, alias := pair[0], pair[1]
		t.Run(root, func(t *testing.T) {
			ctx := t.Context()
			st, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
			must(t, st.AdoptConversation(ctx, root, "chat", "first", "claude", "history"))
			must(t, st.BeginConversationSwitch(ctx, root, "chat", db.ConversationSwitch{OperationID: "change", ExpectedEpoch: 1, SourceSegment: "first", Request: json.RawMessage(`{"launcher":"codex"}`)}))
			must(t, st.EnqueueConversationInput(ctx, root, "chat", "owner", 1, json.RawMessage(`{"params":{"text":"keep going"}}`)))
			item := convswitch.ConversationSwitchItem{Machine: alias, ConversationID: "chat", OperationID: "change", ExpectedEpoch: 1, Outcome: convswitch.Switching}
			batch := convswitch.ConversationSwitchBatch{ID: "fallback", FirstTurn: true, Items: []convswitch.ConversationSwitchItem{item}, Fallback: &convswitch.ConversationSwitchFallback{ContinueID: "automatic", ResetsAt: time.Now().Add(time.Hour)}}
			must(t, st.PutSetting(ctx, convswitch.SwitchesKey, convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{batch}}))
			w := aliasRequest(switchAliasService(st), http.MethodGet, "conversation-switches/fallback", "")
			if w.Code != http.StatusOK {
				t.Fatalf("batch: %d %s", w.Code, w.Body)
			}
			inputs, err := st.ConversationUndeliveredInputs(ctx, 10)
			must(t, err)
			var ids []string
			for _, u := range inputs {
				ids = append(ids, u.Input.ClientMsgID)
			}
			if len(ids) != 1 || ids[0] != "owner" {
				t.Fatalf("queued inputs %v, want only the owner's message", ids)
			}
			var state convswitch.ConversationSwitchState
			_, err = st.Setting(ctx, convswitch.SwitchesKey, &state)
			must(t, err)
			if len(state.Batches) != 1 || !state.Batches[0].Fallback.Continued {
				t.Fatal("continuation was not settled")
			}
		})
	}
}

func switchedAliasRoot(root string) *db.LogicalConversation {
	c := aliasRoot(root)
	c.Epoch = 2
	c.Segments[0].State = "retired"
	c.Segments = append(c.Segments, makeTestSegment("second", 2, "server", "active", "claude", "claude", "", "", "next", "active"))
	return c
}

func TestLogicalSwitchAliasFollowDefaults(t *testing.T) {
	for _, pair := range [][2]string{{"former", "server"}, {"server", "former"}} {
		root, alias := pair[0], pair[1]
		t.Run(root, func(t *testing.T) {
			ctx := t.Context()
			st := newHandoffTestStore()
			must(t, st.PutSetting(ctx, settings.ProfileKey, map[string]any{"machine_id": alias, "leaders": []string{"chat"}, "follow_defaults_across_agents": true}))
			must(t, st.PutSetting(ctx, models.ModelRecordKey("assistant"), models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.codex", Model: "gpt-5"}}))
			st.putConv(switchedAliasRoot(root))
			svc := switchAliasService(st)
			_, err := svc.SendParams(ctx, assistant.SendParams{MachineID: alias, SessionID: "chat", Params: map[string]any{"text": "continue"}})
			must(t, err)
			ops := st.startedSwitches()
			if len(ops) != 1 {
				t.Fatalf("got %d handoffs, want one at epoch 2", len(ops))
			}
			req := decodeSwitchReq(t, ops[0])
			if req.ExpectedEpoch != 2 || !req.FollowsDefault || req.Launcher != "codex" || req.MachineID != "server" || ops[0].SourceSegment != "second" {
				t.Fatalf("unexpected handoff %+v from %s", req, ops[0].SourceSegment)
			}
		})
	}
}

type unreadableQueueStore struct {
	*failingLogicalStore
	checked bool
}

func (s *unreadableQueueStore) ConversationInputPending(context.Context, string, string) (bool, error) {
	s.checked = true
	return false, errors.New("unexpected queue lookup")
}

func TestLogicalSwitchAliasFallbackQueueIndexError(t *testing.T) {
	ctx := t.Context()
	st := &unreadableQueueStore{failingLogicalStore: &failingLogicalStore{handoffTestStore: newHandoffTestStore(), readCh: make(chan struct{}, 1)}}
	st.putConv(aliasRoot("former"))
	failure := errors.New("logical index unavailable")
	st.failErr.Store(&failure)
	item := convswitch.ConversationSwitchItem{Machine: "server", ConversationID: "chat", OperationID: "change", Outcome: convswitch.Switched}
	fb := &convswitch.ConversationSwitchFallback{ContinueID: "automatic", RestoreAt: time.Now().Add(time.Hour)}
	batch := convswitch.ConversationSwitchBatch{ID: "fallback", FirstTurn: true, Items: []convswitch.ConversationSwitchItem{item}, Fallback: fb}
	must(t, st.PutSetting(ctx, convswitch.SwitchesKey, convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{batch}}))
	w := aliasRequest(switchAliasService(st), http.MethodGet, "conversation-switches/fallback", "")
	if w.Code != http.StatusOK || len(st.readCh) == 0 || st.checked {
		t.Fatalf("expected to stop at the unreadable index: status=%d, queue checked=%v", w.Code, st.checked)
	}
	var state convswitch.ConversationSwitchState
	_, err := st.Setting(ctx, convswitch.SwitchesKey, &state)
	must(t, err)
	got := state.Batches[0].Fallback
	if got.Continued || got.ContinueTries != 0 {
		t.Fatalf("unreadable queue triggered a continuation: %+v", got)
	}
}

// Capture the same switch port the chat command uses, without a live chat module.
type aliasChatLayer struct {
	larkhost.None
	host larkhost.Host
}

func init() {
	larkhost.Provide(larkhost.ModuleID, func(h larkhost.Host, _ larkhost.Start) larkhost.Layer {
		return aliasChatLayer{host: h}
	})
}

type aliasChatKey struct{}

func (l aliasChatLayer) View(ctx context.Context) assistantwire.FeishuView {
	if dst, ok := ctx.Value(aliasChatKey{}).(*larkhost.Host); ok {
		*dst = l.host
	}
	return l.None.View(ctx)
}

func TestLogicalSwitchAliasChat(t *testing.T) {
	for _, pair := range [][2]string{{"former", "server"}, {"server", "former"}} {
		root, alias := pair[0], pair[1]
		for _, epoch := range []int64{1, 2} {
			t.Run(fmt.Sprintf("%s/epoch%d", root, epoch), func(t *testing.T) {
				ctx := t.Context()
				st := newHandoffTestStore()
				must(t, st.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{
					{ManagedLauncher: proto.ManagedLauncher{Name: "gateway", Agent: "codex", BaseURL: "https://gateway.example", Model: "gpt"}},
				}))
				c := aliasRoot(root)
				if epoch > 1 {
					c = switchedAliasRoot(root)
				}
				st.putConv(c)
				s := switchAliasService(st)
				var chat larkhost.Host
				s.FeishuView(context.WithValue(ctx, aliasChatKey{}, &chat))
				if chat == nil {
					t.Fatal("missing chat switch port")
				}
				q := assistantwire.ChatModelSwitchReq{
					Target:    assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, SessionID: "chat"},
					MessageID: "change",
					Patch:     assistantwire.ChatModelPatch{Runtime: "codex", Channel: "gateway", Model: "gpt"},
				}
				for _, machine := range []string{alias, alias, root} {
					q.Target.MachineID = machine
					got, err := chat.SwitchSessionModel(ctx, q)
					must(t, err)
					if got.Outcome != assistantwire.ChatSwitching {
						t.Fatalf("chat switch via %s: %+v, starts=%d", machine, got, len(st.startedSwitches()))
					}
				}
				var state convswitch.ConversationSwitchState
				_, err := st.Setting(ctx, convswitch.SwitchesKey, &state)
				must(t, err)
				if len(state.Batches) != 1 || len(state.Batches[0].Items) != 1 || len(st.startedSwitches()) != 1 {
					t.Fatalf("got %d batches and %d starts", len(state.Batches), len(st.startedSwitches()))
				}
				op, err := st.ConversationSwitch(ctx, root, "chat", "fb_sw_change")
				must(t, err)
				if op == nil || op.ExpectedEpoch != epoch || decodeSwitchReq(t, *op).Launcher != "gateway" {
					t.Fatalf("root receipt: %+v", op)
				}
				other, err := st.ConversationSwitch(ctx, alias, "chat", "fb_sw_change")
				must(t, err)
				if other != nil {
					t.Fatalf("receipt under alias: %+v", other)
				}
			})
		}
	}
}
