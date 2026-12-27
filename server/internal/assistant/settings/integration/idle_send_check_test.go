package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/mcpdiscovery/mcpdiscoverytest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var idleSendCheck = assistantwire.MCPToolsQuery{SessionID: "chat", Assistant: true, WithVisibility: true, CatalogOnly: true, IdleSendCheck: true}

// idleSendService is a manager whose Assistant runs on the computer "box", with its conversation "chat" started there.
func idleSendService(t *testing.T, hub assistant.Hub) *assistant.Service {
	t.Helper()
	store := &platformtest.MemStore{}
	must(t, store.PutSetting(t.Context(), settings.ProfileKey, map[string]any{"machine_id": "box"}))
	must(t, store.PutSetting(t.Context(), "assistant.origins", map[string]any{
		"chat": map[string]any{"machine_id": "box", "origin": assistant.OriginUser, "by": "start", "at": time.Now().UTC()},
	}))
	return assistant.New(assistant.Options{Hub: hub, Devices: &platformtest.FakeDevices{}, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
}

func discoverTools(t *testing.T, s *assistant.Service, q assistantwire.MCPToolsQuery) assistantwire.MCPToolsReply {
	t.Helper()
	raw, err := json.Marshal(q)
	must(t, err)
	reply := mcpdiscoverytest.Success(t, mcpdiscoverytest.Request(t, t.Context(), s.NodeRequest, "box", string(raw)))
	if reply.CatalogDigest == "" {
		t.Fatalf("no catalog digest: %+v", reply)
	}
	return reply
}

// wantTools checks a full list. conversation_read is only in an Assistant conversation's.
func wantTools(t *testing.T, reply assistantwire.MCPToolsReply, names ...string) {
	t.Helper()
	for _, name := range append(names, "conversation_read") {
		if !slices.ContainsFunc(reply.Tools, func(tool proto.Tool) bool { return tool.Name == name }) {
			t.Fatalf("the list lacks %s", name)
		}
	}
}

// phoneToolsHub counts the requests for the phones' tools that leave the manager.
type phoneToolsHub struct {
	visualAnswersTestHub
	asked atomic.Int32
	tool  atomic.Value // string
}

func (h *phoneToolsHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.AppID != assistantwire.AppPhone || call.Method != assistantwire.PhoneTools {
		return h.visualAnswersTestHub.AppCall(ctx, call)
	}
	h.asked.Add(1)
	return json.Marshal(map[string]any{"tools": []proto.Tool{{Name: h.tool.Load().(string)}}})
}

type upgradedExtension struct {
	platformtest.GuestExt
	schema atomic.Value // string
}

// AgentTools lists the tool for Assistant conversations only.
func (e *upgradedExtension) AgentTools(_ context.Context, assistant bool) (agents, assistantOnly []proto.Tool) {
	if !assistant {
		return nil, nil
	}
	return nil, []proto.Tool{{Name: "example_extension_read", InputSchema: json.RawMessage(e.schema.Load().(string))}}
}

// The check a node makes before each message to an idle conversation takes the phones' tools listed moments ago and
// works out the rest of the catalog; everything else asks the hub (#40169).
func TestIdleSendCheckTakesOnlyThePhoneToolsFromTheLastList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub, ext := &phoneToolsHub{}, &upgradedExtension{}
		hub.tool.Store("phone_notify")
		ext.schema.Store(`{"type":"object"}`)
		s := idleSendService(t, hub)
		s.SetExtensions(ext)
		wantAsked := func(want int32, ask func()) {
			t.Helper()
			before := hub.asked.Load()
			ask()
			if n := hub.asked.Load() - before; n != want {
				t.Fatalf("asked the hub for the phones' tools %d times, want %d", n, want)
			}
		}
		discover := func(q assistantwire.MCPToolsQuery, asked int32) (reply assistantwire.MCPToolsReply) {
			t.Helper()
			wantAsked(asked, func() { reply = discoverTools(t, s, q) })
			return reply
		}
		// stale is an older node's decision on an idle send, for a process started with the catalog startup: it counts a
		// difference only when the unmarked check finds it too. Nodes now keep a conversation's list and do not ask.
		stale := func(startup string, asked int32) (stale bool) {
			t.Helper()
			wantAsked(asked, func() {
				unmarked := idleSendCheck
				unmarked.IdleSendCheck = false
				stale = discoverTools(t, s, idleSendCheck).CatalogDigest != startup && discoverTools(t, s, unmarked).CatalogDigest != startup
			})
			return stale
		}

		first := discover(idleSendCheck, 1).CatalogDigest // the manager has no list yet
		hub.tool.Store("phone_reminders_create")
		for range 10 {
			time.Sleep(4 * time.Second) // sleep-ok: the bubble's clock
			if stale(first, 0) {
				t.Fatal("an unchanged catalog is stale")
			}
		}

		ext.schema.Store(`{"type":"object","required":["id"]}`)
		upgraded := discover(idleSendCheck, 0).CatalogDigest
		// The extension tool is fold-deferred: a schema change updates the search table and per-call validation but not
		// the advertised eager surface, so the catalog digest stays fixed and an idle worker is not restarted (#41245).
		if upgraded != first || discover(idleSendCheck, 0).CatalogDigest != upgraded {
			t.Fatalf("a deferred extension schema change moved the digest: %s after %s", upgraded, first)
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, assistantwire.ToolVisibilityRoute,
			strings.NewReader(`{"tool_visibility":{"roles":{"ordinary":{"denylist":["example_extension_read"]}}}}`))
		r.Header.Set(assistant.RoleHeader, "full")
		w := httptest.NewRecorder()
		if s.ServeHTTP(w, r); w.Code != http.StatusOK {
			t.Fatalf("save the tool visibility: HTTP %d, %s", w.Code, w.Body)
		}
		hidden := discover(idleSendCheck, 0)
		if hidden.CatalogDigest != upgraded || hidden.ToolVisibility == nil || hidden.ToolVisibility.Allows("example_extension_read") {
			t.Fatalf("hiding a deferred tool moved the digest %s after %s, visibility %+v", hidden.CatalogDigest, upgraded, hidden.ToolVisibility)
		}

		// Tightening visibility on an eager core tool changes the advertised surface and makes the idle check stale.
		r = httptest.NewRequestWithContext(t.Context(), http.MethodPut, assistantwire.ToolVisibilityRoute,
			strings.NewReader(`{"tool_visibility":{"roles":{"ordinary":{"denylist":["example_extension_read","ask_user"]}}}}`))
		r.Header.Set(assistant.RoleHeader, "full")
		w = httptest.NewRecorder()
		if s.ServeHTTP(w, r); w.Code != http.StatusOK {
			t.Fatalf("tighten visibility: HTTP %d, %s", w.Code, w.Body)
		}
		tightened := discover(idleSendCheck, 0)
		if tightened.CatalogDigest == hidden.CatalogDigest || tightened.ToolVisibility == nil ||
			tightened.ToolVisibility.Allows("ask_user") {
			t.Fatalf("hiding an eager tool did not move the digest or decision: %+v", tightened)
		}

		time.Sleep(5*time.Second + time.Nanosecond) // sleep-ok: the bubble's clock, now 45 seconds after the list
		if digest := discover(idleSendCheck, 1).CatalogDigest; digest != tightened.CatalogDigest {
			t.Fatalf("deferred phone tools changed the advertised digest: %s after %s", digest, tightened.CatalogDigest)
		}
		// An eager visibility tightening still differs: the idle probe and the unmarked confirmation both say so.
		if !stale(hidden.CatalogDigest, 1) {
			t.Fatal("an eager visibility tightening is not stale")
		}

		unmarked := idleSendCheck
		unmarked.IdleSendCheck = false // a start's check, a spare's or an older node's
		startup := discover(unmarked, 1).CatalogDigest
		list := unmarked
		list.CatalogOnly = false
		full := discover(list, 1)
		wantTools(t, full, "phone_reminders_create")
		list.Revision = full.Revision
		if reply := discover(list, 2); !reply.Unchanged { // at once and after the heartbeat
			t.Fatalf("the tool watch: %+v", reply)
		}
		time.Sleep(44 * time.Second) // sleep-ok: the bubble's clock
		if stale(startup, 0) {       // the watch's list is recent
			t.Fatal("an unchanged catalog is stale")
		}

		// The phones' tools change while a watch lists them and change back. The kept list differs, but it is
		// fold-deferred, so the advertised digest and the idle decision stay stable: the check does not even ask the
		// hub for a confirmation (#41245).
		hub.tool.Store("phone_notify")
		list.Revision = ""
		wantTools(t, discover(list, 1), "phone_notify")
		hub.tool.Store("phone_reminders_create")
		if stale(startup, 0) || stale(startup, 0) {
			t.Fatal("tools that changed and changed back make the catalog stale")
		}
		// They change for good; the full list notices, but the advertised digest and idle staleness stay stable.
		hub.tool.Store("phone_notify")
		wantTools(t, discover(list, 1), "phone_notify")
		if stale(startup, 0) {
			t.Fatal("deferred phone tool changes made the catalog stale")
		}
	})
}

// phoneToolsBus counts the manager's requests for the phones' tools, those without a connection included.
type phoneToolsBus struct {
	*assistant.BusHub
	asked atomic.Int32
}

func (h *phoneToolsBus) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.AppID == assistantwire.AppPhone && call.Method == assistantwire.PhoneTools {
		h.asked.Add(1)
	}
	return h.BusHub.AppCall(ctx, call)
}

// The phones may have registered other tools while the hub was away, so the kept list is too old as soon as a new
// connection begins, also for a check during its handshake: the nodes have their own connections to the manager.
func TestIdleSendCheckAsksAgainAfterAReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		p := rpc.New("h", conn)
		p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			var call assistantwire.AppCall
			if method == assistantwire.MethodApp && json.Unmarshal(params, &call) == nil && call.Method == assistantwire.PhoneTools {
				return map[string]any{"tools": []proto.Tool{{Name: "phone_notify"}}}, nil
			}
			return struct{}{}, nil
		}
		_ = p.Serve(r.Context(), conn)
	}))
	defer srv.Close()

	hub := &phoneToolsBus{BusHub: assistant.NewBusHub(assistant.BusOptions{Hub: srv.URL, Token: "test", Backoff: time.Millisecond})}
	handshakes := make(chan chan struct{}, 4) // each connection's, which goes on once its channel is closed
	connect := hub.Client().OnConnecting
	hub.Client().OnConnecting = func() (rpc.EventHandler, bus.HelloHandler) {
		events, keep := connect()
		return events, func(res json.RawMessage) error {
			finish := make(chan struct{})
			handshakes <- finish
			select {
			case <-finish:
			case <-ctx.Done():
			}
			return keep(res)
		}
	}
	handshake := func() (finish func()) {
		t.Helper()
		select {
		case c := <-handshakes:
			return func() {
				t.Helper()
				close(c)
				must(t, hub.WaitConnected(ctx))
			}
		case <-ctx.Done():
			t.Fatal("no connection", ctx.Err())
			return nil
		}
	}
	s := idleSendService(t, hub)
	served := make(chan error, 1)
	go func() { served <- hub.Serve(ctx, s) }()
	defer func() { cancel(); <-served }()

	check := func(want int32) {
		t.Helper()
		before := hub.asked.Load()
		discoverTools(t, s, idleSendCheck)
		if n := hub.asked.Load() - before; n != want {
			t.Fatalf("asked the hub for the phones' tools %d times, want %d", n, want)
		}
	}
	handshake()()
	list := idleSendCheck
	list.CatalogOnly, list.IdleSendCheck = false, false
	wantTools(t, discoverTools(t, s, list), "phone_notify")
	check(0)
	hub.Client().Peer().Close(errors.New("reconnect"))
	finish := handshake()
	check(3) // no connection takes a request yet: as often as any list asks before it takes the last one
	finish()
	check(1)
	check(0)
}
