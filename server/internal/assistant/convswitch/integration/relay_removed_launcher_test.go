package integration_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// relaySendHub is the handoff tests' hub, which keeps the messages its computer was sent and what the owner was told.
type relaySendHub struct {
	*handoffTestHub
	away   atomic.Bool // its computer can't be reached
	mu     sync.Mutex
	sends  []sentRelay
	pushes []assistantwire.Notification
	refuse map[string]string // session → the code its computer refuses a message with, without having taken it
	tries  map[string]int    // and how many it refused
}

type sentRelay struct {
	SessionID string `json:"session_id"`
	Launcher  string `json:"launcher"`
	Model     string `json:"model"`
	Text      string `json:"text"`
}

func (h *relaySendHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if h.away.Load() && (p.Method == assistant.DeviceAssistantSend || p.Method == "assistant.segment.check") {
		return nil, apierr.ErrOffline
	}
	if p.Method == "assistant.segment.prepare" { // the new session that a switch of chat makes
		return json.RawMessage(`{"session_id":"fresh","prepared":true}`), nil
	}
	if p.Method != assistant.DeviceAssistantSend {
		return h.handoffTestHub.DeviceCall(ctx, p)
	}
	var sent sentRelay
	if err := json.Unmarshal(p.Params, &sent); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if code := h.refuse[sent.SessionID]; code != "" {
		h.tries[sent.SessionID]++
		return nil, &rpc.Error{Code: code, Message: "refused: " + code, Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	h.sends = append(h.sends, sent)
	return json.Marshal(map[string]any{"session_id": sent.SessionID})
}

func (h *relaySendHub) NotifyRequest(_ context.Context, r assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pushes = append(h.pushes, r.Notification)
	return assistant.NotifyResult{OK: true}, nil
}

// sentTo is what session was sent, and how many times the owner was told that messages are held.
func (h *relaySendHub) sentTo(session string) (sent []sentRelay, told int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.sends {
		if s.SessionID == session {
			sent = append(sent, s)
		}
	}
	for _, n := range h.pushes {
		if strings.HasPrefix(n.ID, "relay_setup_") {
			told++
		}
	}
	return sent, told
}

// refuses has the computer refuse what session is sent with code, or take it again (""), and says how often it has refused.
func (h *relaySendHub) refuses(session, code string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.refuse == nil {
		h.refuse, h.tries = map[string]string{}, map[string]int{}
	}
	h.refuse[session] = code
	return h.tries[session]
}

func (h *relaySendHub) refused(session string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tries[session]
}

type relaySendDevices struct {
	*lookupTestDevices
	hub *relaySendHub
}

func (d relaySendDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: params})
}

// relayRig has conversations "chat" and "peer" on "server", switched to gateway gw, which was deleted since, and "main-chat",
// which writes to chat. Both are direction leads, so they follow the default. Another gateway on a key, gw-key, is there.
type relayRig struct {
	*assistant.Service
	st          *db.DB
	hub         *relaySendHub
	devs        *lookupTestDevices
	substitutes []string

	mu    sync.Mutex
	ahead time.Duration
	tries int      // refused tries of a message to chat
	log   []string // what the service said of its relays
}

func newRelayRig(t *testing.T, engine, def string, substitutes []string, pin string) *relayRig {
	t.Helper()
	ctx := t.Context()
	r := &relayRig{hub: &relaySendHub{handoffTestHub: newHandoffTestHub()}, substitutes: substitutes}
	r.hub.engines["gw-key"] = "claude"
	r.st, _, _ = pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	must(t, r.st.PutSetting(ctx, settings.ProfileKey, map[string]any{"machine_id": "server", "main": "main-chat", "main_machine_id": "server", "leaders": []string{"chat", "peer"}}))
	must(t, r.st.PutSetting(ctx, "assistant.segments", map[string]bool{"enabled": true}))
	r.setDefault(t, def, 1)
	must(t, r.st.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "gw-key", Agent: "claude", BaseURL: "https://gw-key.example"}, KeySealed: "sealed"},
	}))
	must(t, r.st.PutSetting(ctx, "launchers.removed", []map[string]any{{"name": "gw", "at": time.Now(), "profile": "key"}}))
	if pin != "" {
		must(t, r.st.PutSetting(ctx, models.DirectionPinsKey, map[string]assistantwire.ModelDirectionPin{"chat": {DirectionID: "chat", Provider: "launcher." + pin}}))
	}
	for id, session := range map[string]string{"chat": "active", "peer": "peer-active"} {
		must(t, r.st.AdoptConversation(ctx, "server", id, id+"-first", "claude", id+"-h-one"))
		must(t, r.st.BeginConversationSwitch(ctx, "server", id, db.ConversationSwitch{OperationID: id + "-op", ExpectedEpoch: 1, SourceSegment: id + "-first", Request: json.RawMessage(`{}`)}))
		must(t, r.st.PrepareConversationSegment(ctx, "server", id, id+"-op", logwire.Segment{ID: id + "-second", MachineID: "server", SessionID: session, Engine: engine, SourceHistory: id + "-h-two", Launcher: "gw"}, db.SegmentRoute{}, 0))
		must(t, r.st.ActivateConversationSegment(ctx, "server", id, id+"-op", 1))
		must(t, r.st.ResolveConversationSwitch(ctx, "server", id, id+"-op", "accepted", ""))
	}

	r.devs = &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{}}
	r.status(proto.StatusWorking)
	r.start()
	return r
}

// start starts the service, again after a stop: what it had only in memory is gone.
func (r *relayRig) start() {
	if r.Service != nil {
		r.Close()
	}
	r.Service = assistant.New(assistant.Options{Hub: recoveryRelayHub{r.hub, map[string][]string{"gw": r.substitutes}}, Devices: relaySendDevices{r.devs, r.hub},
		Store: func() assistant.Store { return r.st }, Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			line := fmt.Sprintf(format, args...)
			if !strings.HasPrefix(line, "relay ") {
				return
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.log = append(r.log, line); strings.HasPrefix(line, "relay to chat: ") && strings.Contains(line, "gw") {
				r.tries++
			}
		},
		RelayNow: func() time.Time {
			r.mu.Lock()
			defer r.mu.Unlock()
			return time.Now().Add(r.ahead)
		}})
}

type recoveryRelayHub struct {
	*relaySendHub
	substitutes map[string][]string
}

func (h recoveryRelayHub) Hello(ctx context.Context) (assistant.Hello, error) {
	v, err := h.relaySendHub.Hello(ctx)
	v.Models.LauncherRecovery = map[string]assistantwire.LauncherRecovery{"server": {Fallbacks: h.substitutes}}
	return v, err
}

func (r *relayRig) setDefault(t *testing.T, launcher string, revision int64) {
	t.Helper()
	must(t, r.st.PutSetting(t.Context(), models.ModelRecordKey("assistant"), models.ModelRecord{Revision: revision, Binding: assistantwire.ModelBinding{Provider: "launcher." + launcher}}))
}

// status is what the computer says of its sessions from now on; chat and peer have it.
func (r *relayRig) status(chat string) []proto.Session {
	var rows []proto.Session
	for id, status := range map[string]string{"main-chat": proto.StatusIdle, "chat": chat, "active": chat, "fresh": chat, "peer": chat, "peer-active": chat} {
		rows = append(rows, proto.Session{MachineID: "server", SessionID: id, Cwd: "/home/user/.persona/assistant", Assistant: true, Agent: "claude", Launcher: "claude", Status: status, Rev: 1})
	}
	r.devs.mu.Lock()
	r.devs.rows["server"] = rows
	r.devs.mu.Unlock()
	r.hub.handoffTestHub.mu.Lock()
	defer r.hub.handoffTestHub.mu.Unlock()
	for _, row := range rows {
		r.hub.sessions[[2]string{"server", row.SessionID}] = row
	}
	return rows
}

// idle has the computer say that chat is idle, after any gap between two tries.
func (r *relayRig) idle(t *testing.T) {
	r.later(t, 2*time.Hour)
}

// later is idle after d.
func (r *relayRig) later(t *testing.T, d time.Duration) {
	r.mu.Lock()
	r.ahead += d
	r.mu.Unlock()
	r.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: r.status(proto.StatusIdle)})
}

// again has what waits for chat be tried once more after d. tries counts the refused ones.
func (r *relayRig) again(t *testing.T, d time.Duration, tries func() int) {
	t.Helper()
	before, noted := tries(), r.ended()
	r.later(t, d)
	r.settle(t, fmt.Sprintf("another try after %v", d), func() bool {
		if tries() > before && r.ended() > noted { // refused, and noted with the time it was then
			return true
		}
		r.later(t, 0) // the last try may still have been going on
		return false
	})
}

// ended counts the tries of a message to chat that came to nothing and are over.
func (r *relayRig) ended() int {
	return r.said("relay to chat: ") + r.said(" to chat: refused for good")
}

// left counts the messages that left chat's queue, and what followed for those that were told.
func (r *relayRig) left() int { return r.said("relay to chat: queue head retired and saved") }

// pull is what the computer asks for when a tool of session has its result, and says that it has shown.
func (r *relayRig) pull(t *testing.T, session string) string {
	t.Helper()
	ask := func(receipt string) (reply assistantwire.InTurnReply) {
		raw, _ := json.Marshal(map[string]string{"session_id": session, "receipt": receipt})
		out, handled, err := r.NodeRequest(t.Context(), "server", assistantwire.NodeInTurn, raw)
		if raw, _ = json.Marshal(out); err != nil || !handled || json.Unmarshal(raw, &reply) != nil {
			t.Fatalf("asking for what goes in with a tool's result: %s %v %v", raw, handled, err)
		}
		return reply
	}
	reply := ask("")
	if reply.Receipt != "" {
		ask(reply.Receipt)
	}
	return reply.Block
}

// said counts the lines with words that the service logged of its relays.
func (r *relayRig) said(words string) (n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, line := range r.log {
		if strings.Contains(line, words) {
			n++
		}
	}
	return n
}

// missing counts the tries of a message to chat that found no launcher for it.
func (r *relayRig) missing() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tries
}

func (r *relayRig) relay(t *testing.T, text string) proto.ToolResult {
	return r.relayFrom(t, "main-chat", "chat", text)
}

func (r *relayRig) relayFrom(t *testing.T, from, to, text string) proto.ToolResult {
	raw, _ := json.Marshal(map[string]any{"id": to, "text": text})
	session := cmp.Or(map[string]string{"chat": "active", "peer": "peer-active"}[from], from) // the one that calls the tool
	return r.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: session, Name: "conversation_send", Arguments: raw})
}

// call is a request of the owner's app.
func (r *relayRig) call(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, "/api/v1/"+path, strings.NewReader(body)))
	return w.Code, w.Body.String()
}

func (r *relayRig) settle(t *testing.T, what string, ok func() bool) {
	t.Helper()
	look := time.NewTicker(20 * time.Millisecond)
	defer look.Stop()
	for timeout := time.After(20 * time.Second); !ok(); {
		select {
		case <-look.C:
		case <-timeout:
			sent, told := r.hub.sentTo("active")
			toSender, _ := r.hub.sentTo("main-chat")
			r.mu.Lock()
			defer r.mu.Unlock()
			t.Fatalf("%s: chat was sent %+v, its sender %+v, the owner told %d times; the service said\n%s", what, sent, toSender, told, strings.Join(r.log[max(0, len(r.log)-12):], "\n"))
		}
	}
}

// What another conversation sends there runs on what the owner's own message would run on, or is refused as that one is.
func TestRelayAfterItsGatewayIsDeletedGoesWhereATypedMessageGoes(t *testing.T) {
	for name, tc := range map[string]struct {
		engine, def string
		substitutes []string
		pin         string
		want        string // "" for a refusal: the relayed one waits
	}{
		"the default":                     {engine: "claude", def: "claude", want: "claude"},
		"the default before a substitute": {engine: "claude", def: "claude", substitutes: []string{"gw-key"}, want: "claude"},
		"a substitute":                    {engine: "claude", def: "codex", substitutes: []string{"gw-key"}, want: "gw-key"},
		"an engine of a runtime":          {engine: "agy|runtime:agy", def: "agy", want: "agy"},
		"its pin":                         {engine: "claude", def: "codex", pin: "gw-key", want: "gw-key"},
		"the default, its pin is another agent's": {engine: "claude", def: "claude", pin: "codex", want: "claude"},
		"nothing": {engine: "claude", def: "codex", substitutes: []string{"codex"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRelayRig(t, tc.engine, tc.def, tc.substitutes, tc.pin)
			typed, err := r.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: "chat", Params: map[string]any{"text": "typed"}})
			if launcher, _ := typed["launcher"].(string); err == nil && launcher != tc.want || err != nil && tc.want != "" {
				t.Fatalf("a typed message goes to %v (%v), want %q", typed["launcher"], err, tc.want)
			}
			r.status(proto.StatusIdle)
			res := r.relay(t, "relayed")
			sent, _ := r.hub.sentTo("active")
			if tc.want == "" {
				if res.IsError || !strings.Contains(res.Content[0].Text, "could not take the message now") || len(sent) != 0 {
					t.Fatalf("relayed: %+v, sent %+v, want it to wait", res, sent)
				}
				return
			}
			model, _ := typed["model"].(string)
			if res.IsError || len(sent) != 1 || sent[0].Launcher != tc.want || sent[0].Model != model {
				t.Fatalf("relayed: %+v, sent %+v, want it on %s with model %q", res, sent, tc.want, model)
			}
		})
	}
}

// While the computer can't be reached nothing is known of its launchers: the message waits for the computer, and nobody is told
// that a launcher is missing. Then it goes to the default, or to the conversation's pin.
func TestRelayAfterItsGatewayIsDeletedWhileTheComputerIsAway(t *testing.T) {
	for pin, want := range map[string]string{"": "claude", "gw-key": "gw-key"} {
		t.Run(want, func(t *testing.T) {
			r := newRelayRig(t, "claude", "claude", nil, pin)
			r.status(proto.StatusIdle)
			r.hub.away.Store(true)
			if res := r.relay(t, "words"); res.IsError {
				t.Fatalf("conversation_send: %+v, want it queued", res)
			}
			r.later(t, time.Minute)
			r.hub.away.Store(false)
			r.settle(t, "the message goes in", func() bool {
				r.later(t, time.Minute)
				sent, _ := r.hub.sentTo("active")
				return len(sent) == 1 && sent[0].Launcher == want
			})
			if toSender, told := r.hub.sentTo("main-chat"); told != 0 || len(toSender) != 0 {
				t.Fatalf("the owner is told %d times, the sender %+v", told, toSender)
			}
		})
	}
}

// A message from another conversation waits there while nothing can go on with the conversation: the owner and the sender are
// told, once each, however many messages wait and however often they are tried. When the default can take the conversation,
// they go in on the default.
func TestRelayToAConversationWhoseGatewayWasDeleted(t *testing.T) {
	r := newRelayRig(t, "claude", "codex", nil, "") // the default is another agent's
	for _, text := range []string{"first words", "second words"} {
		if res := r.relay(t, text); res.IsError {
			t.Fatalf("conversation_send: %+v", res)
		}
	}
	r.idle(t)
	r.settle(t, "both are told", func() bool {
		toSender, told := r.hub.sentTo("main-chat")
		return told == 1 && len(toSender) == 1
	})
	if toSender, _ := r.hub.sentTo("main-chat"); !strings.Contains(toSender[0].Text, "has not been delivered yet") || !strings.Contains(toSender[0].Text, "launcher_missing") {
		t.Fatalf("the sender is told %q", toSender[0].Text)
	}
	r.settle(t, "both messages are tried again", func() bool {
		r.idle(t)
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.tries >= 6
	})
	sent, told := r.hub.sentTo("active")
	if toSender, _ := r.hub.sentTo("main-chat"); len(sent) != 0 || told != 1 || len(toSender) != 1 {
		t.Fatalf("after more tries: chat was sent %+v, its sender told %d times, the owner %d", sent, len(toSender), told)
	}

	r.setDefault(t, "claude", 2)
	r.ProfileChanged(t.Context())
	r.settle(t, "the messages go in", func() bool {
		r.idle(t)
		sent, _ := r.hub.sentTo("active")
		return len(sent) == 2
	})
	sent, _ = r.hub.sentTo("active")
	if slices.ContainsFunc(sent, func(s sentRelay) bool { return s.Launcher != "claude" }) || !strings.Contains(sent[0].Text, "first words") || !strings.Contains(sent[1].Text, "second words") {
		t.Fatalf("sent %+v, want both on claude in order", sent)
	}
}
