package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// apart are the to-dos an extension is not shown in these tests. Their titles are found nowhere else.
type apart struct {
	open, closed, unstarted string
	names                   []string // every id and title
}

const (
	apartChat = "main0001" // the main conversation, as startPlannedReopenTask names it

	apartOpenTitle, apartClosedTitle, apartUnstartedTitle = "Zanzibar ledger review", "Quokka census wrap-up", "Marzipan stock count"
	apartRenamedTitle                                     = "Pelican harbour audit" // the open one, once the others name it
)

// namesAt are the fields of the encoded answer raw that hold one of names: path to what it says.
func namesAt(t *testing.T, raw []byte, names []string) map[string]string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("an answer that is no JSON: %v: %.200s", err, raw)
	}
	holds := func(s string) bool {
		return slices.ContainsFunc(names, func(name string) bool { return strings.Contains(s, name) })
	}
	out := map[string]string{}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for key, field := range v {
				if holds(key) {
					out[path+".<id>"], key = key, "<id>"
				}
				if strings.HasPrefix(key, "plan_") && path == ".plans" {
					key = "<plan>"
				}
				walk(path+"."+key, field)
			}
		case []any:
			for _, entry := range v {
				walk(path+"[]", entry)
			}
		case string:
			if holds(v) {
				out[path] = v
			}
		}
	}
	walk("", v)
	return out
}

// reads are the answers of every GET route an extension's token may call that the assistant serves, for the to-dos
// rows and the chats, as role reads them: the route and what it answered. A route whose parameters are none of those is
// in notRead, with the reason.
func reads(t *testing.T, svc http.Handler, role string, rows, chats []string) map[string][]byte {
	t.Helper()
	notRead := map[string]string{
		"/kb/": "the owner's files", "/kb-search": "the owner's files", "/space-md": "the owner's file", "/tracks/{slug}/": "a space's chats",
		"/health/": "samples", "/extensions/": "another extension's own answers", "/ws": "a socket", "/machines": "computers", "/push/": "pushes",
		"/model-config/": "models", "/execution/": "computers", "/inbox/": "one message", "/sessions/{mid}": "a run's own words", "/agents/": "an Agent's chats",
		"/bots/": "a chat bot", "/interactions": "cards", "/saved-agent-searches": "searches", "/activity/{revision}": "one revision",
		"/workspace-naming/plans/": "one operation", "/plans/{plan_id}": "one draft", "/decisions/{id}": "an extension's own question",
		"/meetings/": "meetings", "/entities/": "an extension's own links", "/style/": "writing", "/swarm": "a run's own", "/categories": "a chat's spaces",
	}
	paths := []string{}
	for route := range extwire.RouteScopes {
		method, path, _ := strings.Cut(route, " ")
		if method != http.MethodGet {
			continue
		}
		todos := strings.HasPrefix(path, "/api/v1/todos/{id}") || strings.HasPrefix(path, "/api/v1/tasks/{id}")
		if slices.ContainsFunc(slices.Collect(maps.Keys(notRead)), func(part string) bool { return strings.Contains(path, part) }) &&
			!(todos && strings.HasSuffix(path, "/decisions")) {
			continue
		}
		fill := chats
		if todos {
			fill = rows
		}
		if !strings.Contains(path, "{") {
			fill = []string{""}
		}
		for _, id := range fill {
			paths = append(paths, strings.Replace(path, "{id}", url.PathEscape(id), 1))
		}
	}
	for _, chat := range chats {
		paths = append(paths, "/api/v1/task-plans?conversation="+chat, "/api/v1/assistant/conversations/"+chat+"/feed?plans=ref&timeline_meta=1")
	}
	out := map[string][]byte{}
	for _, path := range paths {
		if strings.Contains(path, "{") {
			t.Errorf("GET %s: an extension may read it and this test does not know its parameters: read it here, or say in notRead why not", path)
			continue
		}
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set(assistant.RoleHeader, role)
		if role == "extension" {
			r.Header.Set(assistant.ExtensionHeader, "example")
		}
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, r)
		if raw := w.Body.Bytes(); json.Valid(raw) {
			out[path] = raw
			if w.Code != http.StatusOK && role == "extension" {
				t.Logf("%s reads %s: %d %.160s", role, path, w.Code, raw)
			}
		} else if w.Code != http.StatusNotFound {
			t.Logf("%s reads %s: %d, no JSON", role, path, w.Code)
		}
	}
	return out
}

// apartHub is a hub whose computers take a message sent to a run and know its folders, and which keeps the events it is
// given for extensions.
type apartHub struct {
	*reopenDeadlockHub
	events *apartEvents
}

type apartEvents struct {
	sync.Mutex
	told [][]byte
}

func (h apartHub) TodoEvent(event string, params any) error {
	raw, err := json.Marshal(map[string]any{"event": event, "params": params})
	h.events.Lock()
	h.events.told = append(h.events.told, raw)
	h.events.Unlock()
	return err
}

func (h apartHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistantwire.DeviceSessionSend:
		return json.RawMessage(`{"ok":true,"queued":true}`), nil
	case "workspace.resolve":
		var in struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(call.Params, &in); err != nil {
			return nil, err
		}
		return json.Marshal(proto.Workspace{ID: in.Path, Cwd: in.Path, Available: true})
	}
	return h.reopenDeadlockHub.DeviceCall(ctx, call)
}

type apartDevices struct {
	*settleIntegrationDevices
	hub apartHub
}

func (d apartDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

// apartService is a manager on store with the main conversation apartChat.
func apartService(t *testing.T, hub apartHub, store assistant.Store) *assistant.Service {
	t.Helper()
	svc := newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {},
		Devices: apartDevices{&settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}, hub}})
	t.Cleanup(svc.Close)
	return svc
}

// apartBus is a manager on store as the hub reaches it, over the bus: its answer to a read of path by role.
func apartBus(t *testing.T, hub apartHub, store assistant.Store) func(role, path string) []byte {
	t.Helper()
	ctx, peer := apartPeer(t, hub, store)
	return func(role, path string) []byte {
		t.Helper()
		var out assistantwire.HTTPResponse
		header := map[string][]string{assistant.RoleHeader: {role}}
		if role == "extension" {
			header[assistant.ExtensionHeader] = []string{"example"}
		}
		if err := peer.Call(ctx, assistantwire.MethodHTTP, assistantwire.HTTPRequest{Method: http.MethodGet, Path: path, Header: header}, &out); err != nil || out.Status != http.StatusOK {
			t.Fatalf("%s reads %s: %d %s %v", role, path, out.Status, out.Body, err)
		}
		return out.Body
	}
}

// apartPeer is the hub's end of the bus to an assistant on store.
func apartPeer(t *testing.T, hub apartHub, store assistant.Store) (context.Context, *rpc.Peer) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	up := make(chan *rpc.Peer, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("hub", conn)
		peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodHello:
				select {
				case up <- peer:
				default:
				}
				return assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistant.Placement{MachineID: "server", Machines: []string{"server", "box"}, Launcher: "claude"}}, nil
			case assistantwire.MethodDevice:
				var call assistant.DeviceCall
				if err := json.Unmarshal(params, &call); err != nil {
					return nil, err
				}
				return hub.DeviceCall(ctx, call)
			}
			return map[string]any{"ok": true}, nil
		}
		_ = peer.Serve(r.Context(), conn)
	}))
	devs := apartBusDevices{apartDevices{&settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}, hub}}
	link := assistant.NewBusHub(assistant.BusOptions{ID: "assistant", Hub: server.URL, Token: "test", Devices: devs, Logf: func(string, ...any) {}})
	svc := newService(assistant.Options{ID: "assistant", Hub: link, Devices: devs, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: func(string, ...any) {}})
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = link.Serve(ctx, svc)
	}()
	t.Cleanup(func() {
		cancel()
		server.Close()
		<-served
		svc.Close()
	})
	return ctx, <-up
}

// apartBusDevices are apartDevices whose routes are the manager's alone.
type apartBusDevices struct{ apartDevices }

func (apartBusDevices) Hello(json.RawMessage)                  {}
func (apartBusDevices) BusUp()                                 {}
func (apartBusDevices) SetKeep(map[string][]string)            {}
func (apartBusDevices) Event(string, json.RawMessage) bool     { return false }
func (apartBusDevices) Handler(next http.Handler) http.Handler { return next }
func (apartBusDevices) Request(context.Context, string, json.RawMessage) (any, bool, error) {
	return nil, false, nil
}

// apartRecords makes, through the tools and routes that make them in use, a record of each kind that names another
// to-do, and then puts the to-dos they name in a space kept from extensions. It answers the rows an extension still reads.
func apartRecords(t *testing.T, svc *assistant.Service, hub apartHub, hide bool) (apart, map[string]string) {
	t.Helper()
	tool := func(what, name string, args map[string]any) string {
		t.Helper()
		out, err := runToolJSON(t, svc, apartChat, name, args)
		if err != nil {
			t.Errorf("%s: %s: %v", what, name, err)
		}
		return out
	}
	owner := func(what, method, path string, body any) []byte {
		t.Helper()
		code, raw := resumeHTTPJSON(t, svc, method, path, body)
		if code != http.StatusOK {
			t.Errorf("%s: %s %s: %d %s", what, method, path, code, raw)
		}
		return raw
	}
	run := func(id, cwd string) {
		hub.resumeFakeHub.mu.Lock()
		hub.resumeFakeHub.sessions["box"] = append(hub.resumeFakeHub.sessions["box"], proto.Session{SessionID: id, MachineID: "box",
			Cwd: cwd, Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude"})
		hub.resumeFakeHub.mu.Unlock()
	}
	started := map[string]bool{}
	var list struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	mustSeedSetting(t, json.Unmarshal(owner("the to-dos before", http.MethodGet, "/api/v1/todos", nil), &list))
	for _, row := range list.Todos {
		started[row.ID] = true
	}
	work := func(title string) (id, session string) {
		t.Helper()
		id, session = startPlannedReopenTask(t, svc, title, started)
		started[id] = true
		return id, session
	}
	create := func(title string) string {
		t.Helper()
		id := staleTodoIDPattern.FindString(tool("a to-do", "task_create", map[string]any{"title": title, "notes": "Notes of its own"}))
		started[id] = true
		return id
	}

	open, openRun := work(apartOpenTitle)
	closed, _ := work(apartClosedTitle)
	unstarted := create(apartUnstartedTitle)
	rows := map[string]string{}
	var session string

	rows["handoff"], _ = work("Waits for a result")
	tool("a hand-off", "agent_send", map[string]any{"machine": "box", "session_id": openRun, "text": "Please check the package.",
		"handoff": map[string]string{"todo_id": rows["handoff"], "receiving_todo_id": open, "head": strings.Repeat("a", 40), "check": "The package", "until": "2h"}})
	rows["report"], session = work("Waits for a dependency")
	if out, err := runAgentToolOn(t, svc, "box", session, "report_to_supervisor", map[string]any{"kind": "blocked", "text": "Blocked by another task.",
		"wait_state": map[string]any{"waiting_on": "dependency", "wait_target": map[string]any{"ref": open, "summary": apartOpenTitle}, "reason": apartOpenTitle + " is not done"}}); err != nil {
		t.Errorf("a reported wait: %v %s", err, out)
	}
	rows["covered"], _ = work("Left to another task")
	tool("covered by another", "task_review", map[string]any{"todo_id": rows["covered"], "verdict": "parked", "covered_by_todo_id": open, "reason": "The other task carries the rest."})
	rows["merged"] = create("Merged into another")
	if code, raw := resumeHTTPJSON(t, svc, http.MethodPost, "/api/v1/todos/"+open+"/merge", map[string]any{"source_id": rows["merged"]}); code != http.StatusNotFound {
		t.Errorf("retired merge route should be 404: %d %s", code, raw)
	}

	// A request whose pieces wait for each other's accepted result.
	root := create("A request in pieces")
	owner("a request that is gated", http.MethodPatch, "/api/v1/todos/"+root, map[string]any{"require_accepted_after": true})
	owner("a piece", http.MethodPatch, "/api/v1/todos/"+open, map[string]any{"part_of": root})
	rows["piece"] = create("A piece that waits")
	owner("a piece that waits", http.MethodPatch, "/api/v1/todos/"+rows["piece"], map[string]any{"part_of": root, "after": []string{open}})

	rows["follow-up"], _ = work("Left something for later")
	owner("the piece with a follow-up", http.MethodPatch, "/api/v1/todos/"+rows["follow-up"], map[string]any{"part_of": root})
	owner("the follow-up", http.MethodPatch, "/api/v1/todos/"+open, map[string]any{"after": []string{rows["follow-up"]}})
	tool("a follow-up", "task_review", map[string]any{"todo_id": rows["follow-up"], "verdict": "accepted", "note": "Checked the summary.", "checks": []map[string]any{{"criterion": "tests pass", "met": true, "evidence": "Ran them."}},
		"deferred_scope": "The second half", "follow_up_todo_id": open})

	// Plans: one that goes on from a closed task, one that takes a to-do up again, one that waits, one whose place is taken.
	task := func(more map[string]any) map[string]any {
		out := map[string]any{"prompt": "Write down what changed.", "goal": "The change is written down", "done_when": []string{"It is written down"},
			"role": "worker", "machine": "box", "cwd": "/code/app", "workspace": "none", "readonly": true, "why": "The repository is there"}
		maps.Copy(out, more)
		return map[string]any{"tasks": []map[string]any{out}}
	}
	tool("a plan that goes on from a closed task", "task_plan", task(map[string]any{"title": "Go on from the census", "continues": closed,
		"continues_why": "The same work", "owner_step": "outward"}))
	tool("a plan that takes one up again", "task_plan", task(map[string]any{"title": "Take the count up again", "reuse_todo": unstarted, "owner_step": "outward"}))
	tool("a plan that waits", "task_plan", task(map[string]any{"title": "Write it down after the review", "after": []string{open}}))
	run("writer", "/code/lib")
	owner("the run that keeps a workspace", http.MethodPut, "/api/v1/todos/"+open+"/agents/box/writer", map[string]any{})
	taken := tool("a plan whose workspace is taken", "task_plan", task(map[string]any{"title": "Change the same files", "readonly": false, "permission": "bypassPermissions",
		"user_requested": true, "cwd": "/code/lib", "workspace": map[string]any{"existing": "/code/lib", "queue": true}}))
	if id := cleanupPlanID.FindString(taken); id != "" {
		owner("the start of a plan whose workspace is taken", http.MethodPost, taskPlansPath+id+"/start", map[string]any{})
	}
	tool("a plan told apart from another", "task_plan", task(map[string]any{"title": "Another ledger", "owner_step": "outward",
		"distinct_from": []map[string]string{{"todo_id": open, "reason": "Another subject"}}}))

	owner("the open one renamed", http.MethodPatch, "/api/v1/todos/"+open, map[string]any{"title": apartRenamedTitle})
	for i, id := range []string{open, closed, unstarted} {
		if !hide {
			break
		}
		private := fmt.Sprintf("private%d", i)
		run(private, identity.HealthDir("/example/home"))
		owner("a run in the private space", http.MethodPut, "/api/v1/todos/"+id+"/agents/box/"+private, map[string]any{})
	}
	owner("the closed one", http.MethodPatch, "/api/v1/todos/"+closed, map[string]any{"done": true})
	return apart{open: open, closed: closed, unstarted: unstarted,
		names: []string{open, closed, unstarted, apartOpenTitle, apartClosedTitle, apartUnstartedTitle, apartRenamedTitle}}, rows
}

// An extension reads nothing that tells which to-do another one is that it is not shown: no id and no title, in any
// field of any answer. The records are made as they are in use, and then every field left empty is filled with both, so
// a field added later is read here too. What the owner wrote of a row itself is what it is: its title and its notes.
func TestAnExtensionReadsNoNameOfATodoItIsNotShown(t *testing.T) {
	ctx := t.Context()
	database := openIsolatedManagerDB(t)
	store := repositorystore.New(database)
	mustSeedSetting(t, store.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": apartChat, "done_delay_ms": 1, "tasks_kernel": true, "covered_by_task": true}))
	hub := apartHub{&reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, "")}, &apartEvents{}}
	hub.setSessions("server", proto.Session{SessionID: apartChat, MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	svc := apartService(t, hub, store)
	apart, rows := apartRecords(t, svc, hub, true)

	check := func(t *testing.T, svc http.Handler, want map[string][]string) {
		t.Helper()
		ids := slices.Collect(maps.Values(rows))
		owner, extension := reads(t, svc, "full", ids, []string{apartChat}), reads(t, svc, "extension", ids, []string{apartChat})
		for _, id := range []string{apart.open, apart.closed, apart.unstarted} {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/todos/"+id, nil)
			r.Header.Set(assistant.RoleHeader, "extension")
			w := httptest.NewRecorder()
			if svc.ServeHTTP(w, r); w.Code != http.StatusNotFound {
				t.Fatalf("a to-do kept from extensions is shown to one: %d", w.Code)
			}
		}
		for path, raw := range extension {
			for _, at := range slices.Sorted(maps.Keys(namesAt(t, raw, apart.names))) {
				t.Errorf("GET %s: an extension reads which to-do it is at %s: %.200q", path, at, namesAt(t, raw, apart.names)[at])
			}
		}
		// The owner's app reads the names at these, so the records are there to be told.
		for path, fields := range want {
			said := namesAt(t, owner[path], apart.names)
			for _, field := range fields {
				if _, ok := said[field]; !ok {
					t.Errorf("GET %s: the owner's app reads no name at %s; it does at %q", path, field, slices.Sorted(maps.Keys(said)))
				}
			}
		}
	}
	row := func(kind string) string { return "/api/v1/todos/" + rows[kind] }
	const plans = "/api/v1/task-plans?conversation=" + apartChat
	want := map[string][]string{
		"/api/v1/tasks":              {".tasks[].wait.reason"},
		row("handoff") + "/timeline": {".rounds[].entries[].line.args.reason"},
		row("handoff"):               {".todo.supervision.parked.reason", ".todo.supervision.reviews[].reason", ".todo.supervision.reviews[].wait_reading.target", ".todo.wait.reason", ".todo.primary_wait.reason", ".todo.supervision.parked.handoff.title"},
		row("report"):                {".todo.wait_state.wait_target.ref", ".todo.wait_state.wait_target.summary", ".todo.wait_state.reason"},
		row("covered"):               {".todo.covered_by", ".todo.supervision.parked.evidence.target"},
		row("follow-up"):             {".todo.supervision.reviews[].follow_up_todo_id"},
		row("merged"):                {".todo.merged_into"},
		row("piece"):                 {".todo.after[]", ".todo.prerequisite_blockers[]", ".todo.prerequisites[].title"},
		plans: {".plans[].start.overlaps[].todo_title", ".plans[].tasks[].continues", ".plans[].tasks[].reuse_todo", ".plans[].tasks[].reserved_todo_id",
			".plans[].tasks[].distinct_from[].todo_id"},
		"/api/v1/assistant/conversations/" + apartChat + "/feed": {".plans.<plan>.tasks[].queue.blockers[]", ".plans.<plan>.tasks[].queue.reason",
			".plans.<plan>.tasks[].queue.workspace_wait.owner_title", ".plans.<plan>.tasks[].prerequisites[].title", ".task_cards[].reason"},
	}
	t.Run("as they are made", func(t *testing.T) { check(t, svc, want) })

	t.Run("in a line about no one to-do", func(t *testing.T) {
		lines := map[string]string{"feed_waiting": "Waiting for you:\n• " + apartRenamedTitle + " — which clinic", "feed_shown": "Waiting for you:\n• Waits for a result — which form"}
		for id, text := range lines {
			body, err := json.Marshal(map[string]string{"text": text})
			mustSeedSetting(t, err)
			mustSeedSetting(t, database.AppendFeed(ctx, db.FeedRow{ID: id, Conversation: apartChat, At: time.Now().UTC(), Kind: assistantwire.FeedNotice, Body: body}))
		}
		feed := "/api/v1/assistant/conversations/" + apartChat + "/feed"
		told := string(reads(t, svc, "extension", nil, []string{apartChat})[feed])
		if strings.Contains(told, "which clinic") || !strings.Contains(told, "which form") {
			t.Errorf("an extension's lines: %s", told)
		}
		if whole := string(reads(t, svc, "full", nil, []string{apartChat})[feed]); !strings.Contains(whole, "which clinic") {
			t.Error("the owner's app does not read the line")
		}
		// Read page by page, an item at a time: a page is empty where a line was left out, and the next goes on after it. Each
		// item comes once, in the order of the whole feed.
		type page struct {
			Items     []struct{ ID string } `json:"items"`
			Older     string                `json:"older_cursor"`
			Watermark time.Time             `json:"watermark"`
		}
		pages := func(role string) (ids []string, asked int) {
			for path := feed + "?tail=1"; asked < 200; {
				got := request[page](t, svc, http.MethodGet, path, role, nil, http.StatusOK)
				asked++
				for _, item := range got.Items {
					ids = append(ids, item.ID)
				}
				if got.Older == "" {
					return ids, asked
				}
				path = feed + "?older_cursor=" + url.QueryEscape(got.Older)
			}
			t.Fatalf("%s: the pages do not end: %v", role, ids)
			return nil, 0
		}
		whole, all := pages("full")
		kept, asked := pages("extension")
		if len(whole) < 4 || asked != all || len(slices.Compact(slices.Sorted(slices.Values(kept)))) != len(kept) {
			t.Errorf("an extension read %d items in %d pages, the owner's app %d in %d: %v", len(kept), asked, len(whole), all, kept)
		}
		if left := slices.DeleteFunc(slices.Clone(whole), func(id string) bool { return !slices.Contains(kept, id) }); !slices.Equal(left, kept) || slices.Contains(kept, "feed_waiting") || !slices.Contains(kept, "feed_shown") {
			t.Errorf("an extension's items %v are not the owner's %v without the lines it is not shown", kept, whole)
		}
		// What changed since a moment goes on from the same moment for both, so nothing is read twice or missed.
		since := feed + "?since=" + url.QueryEscape(time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))
		for _, role := range []string{"full", "extension"} {
			first := request[page](t, svc, http.MethodGet, since, role, nil, http.StatusOK)
			if first.Watermark.IsZero() || time.Since(first.Watermark) > time.Minute {
				t.Errorf("%s: the changes are read up to %v", role, first.Watermark)
			}
			next := request[page](t, svc, http.MethodGet, feed+"?since="+url.QueryEscape(first.Watermark.Format(time.RFC3339Nano)), role, nil, http.StatusOK)
			if len(next.Items) != 0 {
				t.Errorf("%s: read again after %v: %v", role, first.Watermark, next.Items)
			}
		}
	})

	t.Run("in the history of the cards", func(t *testing.T) {
		at := time.Now().UTC().Truncate(time.Microsecond)
		card := proto.Interaction{ID: "ix_apart", MachineID: "server", SessionID: apartChat, Cwd: "/work", Kind: proto.IxQuestion, Summary: "Which form?", CreatedAt: at,
			TaskTitle: apartRenamedTitle, TodoID: wireids.TodoID(apart.open), ToolInput: json.RawMessage(`{"todo_id":"` + apart.open + `","questions":[]}`)}
		mustSeedSetting(t, database.InsertInteraction(ctx, card))
		mustSeedSetting(t, database.FinishInteraction(ctx, card.ID, "resolved", &proto.Resolution{Answers: map[string]string{"Which form?": "The blue one"}}))
		// A card that is no question is kept without its to-do. Its session had no title, and was given its to-do's then.
		lent := proto.Interaction{ID: "ix_lent", MachineID: "server", SessionID: apartChat, Cwd: "/work", Kind: proto.IxPermission, Summary: "Run the check", CreatedAt: at.Add(time.Second),
			SessionTitle: apartRenamedTitle, ToolName: "Bash"}
		mustSeedSetting(t, database.InsertInteraction(ctx, lent))
		mustSeedSetting(t, database.FinishInteraction(ctx, lent.ID, "resolved", &proto.Resolution{}))
		// And one about a to-do that was deleted since.
		const gone, goneTitle = "todo_deleted_since", "Kestrel ledger"
		about := proto.Interaction{ID: "ix_gone", MachineID: "server", SessionID: apartChat, Cwd: "/work", Kind: proto.IxQuestion, Summary: "Which day?", CreatedAt: at.Add(2 * time.Second),
			TodoID: gone, TaskTitle: goneTitle, ToolInput: json.RawMessage(`{"todo_id":"` + gone + `"}`)}.WithTodoTitle(goneTitle, gone)
		mustSeedSetting(t, database.InsertInteraction(ctx, about))
		mustSeedSetting(t, database.FinishInteraction(ctx, about.ID, "resolved", &proto.Resolution{}))
		// The assistant asked before it deleted it, in words with its title.
		asked := proto.Interaction{ID: "ix_delete", MachineID: "server", SessionID: apartChat, Cwd: "/work", Kind: proto.IxPermission, ToolName: "todo_delete", SessionTitle: "Persona",
			Summary: "Delete the to-do “" + goneTitle + "”", CreatedAt: at.Add(3 * time.Second), ToolInput: json.RawMessage(`{"id":"` + gone + `"}`)}
		mustSeedSetting(t, database.InsertInteraction(ctx, asked))
		mustSeedSetting(t, database.FinishInteraction(ctx, asked.ID, "resolved", &proto.Resolution{}))
		namesGone := func(raw []byte) bool {
			return strings.Contains(string(raw), gone) || strings.Contains(string(raw), goneTitle)
		}
		call := apartBus(t, hub, store)
		if whole := call("full", "/api/v1/interactions/history"); len(namesAt(t, whole, apart.names)) == 0 || !namesGone(whole) {
			t.Fatalf("the owner's app reads no name on a card: %s", whole)
		}
		told := call("extension", "/api/v1/interactions/history")
		if at := namesAt(t, told, apart.names); len(at) != 0 {
			t.Errorf("an extension reads which to-do a card is about: %v", at)
		}
		if namesGone(told) {
			t.Errorf("an extension reads of a to-do that was deleted: %s", told)
		}
		if !strings.Contains(string(told), "Which form?") || !strings.Contains(string(told), "Run the check") || !strings.Contains(string(told), "Which day?") {
			t.Errorf("the card is gone: %s", told)
		}
	})

	t.Run("in an event", func(t *testing.T) {
		choice := "Do it after " + apartRenamedTitle + " (" + apart.open + ")"
		requireCleanupHTTP(t, svc, http.MethodPost, row("piece")+"/decisions", map[string]any{"question": "When?", "choice": choice})
		var told []byte
		waitUntil(t, "the decision to be told", func() bool {
			hub.events.Lock()
			defer hub.events.Unlock()
			for _, raw := range hub.events.told {
				if strings.Contains(string(raw), "Do it after ") {
					told = raw
				}
			}
			return told != nil
		})
		if at := namesAt(t, told, apart.names); len(at) != 0 {
			t.Errorf("an extension is told which to-do it is: %v", at)
		}
		if !strings.Contains(string(told), "Do it after Related to-do (Related to-do)") || !strings.Contains(string(told), rows["piece"]) {
			t.Errorf("the decision was told as %s", told)
		}
		// The hub's own events have words of the assistant too: a session's title, which may be its to-do's.
		ctx, peer := apartPeer(t, hub, store)
		for text, want := range map[string]bool{apartRenamedTitle: false, "Reminder: " + apartRenamedTitle: false, "Fix the build": true} {
			var answer assistantwire.ExtensionTextTold
			if err := peer.Call(ctx, assistantwire.MethodExtensionText, assistantwire.ExtensionText{Text: text}, &answer); err != nil || answer.Told != want {
				t.Errorf("an event with the words %q: told %v (%v), want %v", text, answer.Told, err, want)
			}
		}
	})

	t.Run("with every field filled", func(t *testing.T) {
		said := fmt.Sprintf("After %s (%s) is done", apartRenamedTitle, apart.open)
		mustSeedSetting(t, database.Transaction(context.WithoutCancel(ctx), func(tx pgx.Tx) error {
			for _, record := range []struct {
				table, key, column string
				kind               func() any
			}{
				{"task_plans", "id", "tasks", func() any { return new([]assistant.PlanTask) }},
				{"todo_supervision", "todo_id", "reviews", func() any { return new([]assistant.TaskReview) }},
				{"task_briefs", "id", "brief", func() any { return new(assistant.TaskBrief) }},
			} {
				list, err := tx.Query(ctx, "SELECT "+record.key+", "+record.column+" FROM "+record.table)
				if err != nil {
					return err
				}
				stored := map[string][]byte{}
				for list.Next() {
					var id string
					var raw []byte
					if err := list.Scan(&id, &raw); err != nil {
						return err
					}
					stored[id] = raw
				}
				if err := list.Err(); err != nil {
					return err
				}
				for id, raw := range stored {
					v := record.kind()
					if err := json.Unmarshal(raw, v); err != nil {
						return fmt.Errorf("%s %s: %w", record.table, id, err)
					}
					filled := fillEmpty(reflect.ValueOf(v).Elem(), "", said, 0)
					if filled == 0 {
						return fmt.Errorf("%s %s: nothing was filled", record.table, id)
					}
					next, err := json.Marshal(v)
					if err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, "UPDATE "+record.table+" SET "+record.column+" = $2 WHERE "+record.key+" = $1", id, next); err != nil {
						return err
					}
				}
			}
			_, err := tx.Exec(ctx, "UPDATE todos SET done_reason = $2 WHERE NOT (id = ANY($1))",
				[]string{apart.open, apart.closed, apart.unstarted}, said)
			return err
		}))
		again := apartService(t, hub, store)
		check(t, again, map[string][]string{
			row("handoff"): {".todo.supervision.reviews[].note", ".todo.brief.reason"},
			plans:          {".plans[].tasks[].error", ".plans[].tasks[].inbox_notice", ".plans[].tasks[].brief.log[].title_from"},
		})
	})
}

// ownWords are the fields fillEmpty leaves alone: what the owner wrote of the row itself, and what the visibility of the
// record hangs on (whose chat or run it is), which these tests settle otherwise.
var ownWords = map[string]bool{"notes": true, "todo_id": true, "cwd": true, "origin": true, "conversation": true, "supervisor": true,
	"by": true, "via": true, "session": true, "session_id": true, "machine": true, "machine_id": true, "covered_by": true, "schedule": true}

// fillEmpty puts said in every empty text v holds, field by field: a missing record and a missing list get one of their
// own first. It answers how many it filled.
func fillEmpty(v reflect.Value, name, said string, depth int) int {
	if ownWords[name] || depth > 6 {
		return 0
	}
	n := 0
	switch v.Kind() {
	case reflect.String:
		if v.CanSet() && v.Len() == 0 {
			v.SetString(said)
			return 1
		}
	case reflect.Pointer:
		if v.IsNil() {
			made := reflect.New(v.Type().Elem())
			if n = fillEmpty(made.Elem(), name, said, depth+1); n > 0 && v.CanSet() {
				v.Set(made)
			}
			return n
		}
		return fillEmpty(v.Elem(), name, said, depth+1)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return 0
		}
		for i := range v.NumField() {
			f := v.Type().Field(i)
			key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if key == "-" || !f.IsExported() && !f.Anonymous {
				continue
			}
			n += fillEmpty(v.Field(i), key, said, depth+1)
		}
	case reflect.Slice:
		if v.Type() == reflect.TypeFor[json.RawMessage]() {
			if v.CanSet() && v.Len() == 0 {
				raw, _ := json.Marshal(map[string]string{"said": said})
				v.SetBytes(raw)
				return 1
			}
			return 0
		}
		if v.Len() == 0 && v.CanSet() {
			made := reflect.New(v.Type().Elem()).Elem()
			if n = fillEmpty(made, name, said, depth+1); n > 0 {
				v.Set(reflect.Append(v, made))
			}
			return n
		}
		for i := range v.Len() {
			n += fillEmpty(v.Index(i), name, said, depth+1)
		}
	case reflect.Map:
		if v.CanSet() && v.IsNil() && v.Type().Key().Kind() == reflect.String && v.Type().Elem().Kind() == reflect.String {
			v.Set(reflect.MakeMap(v.Type()))
			v.SetMapIndex(reflect.ValueOf("said").Convert(v.Type().Key()), reflect.ValueOf(said).Convert(v.Type().Elem()))
			return 1
		}
	}
	return n
}

// untoldStore is a store that cannot tell where a to-do was written about: no to-do can be judged for an extension.
type untoldStore struct{ *repositorystore.Store }

func (untoldStore) FeedConversations(context.Context, []string, []string) (map[string][]string, error) {
	return nil, errors.New("the store is away")
}

// What hangs in the Inbox under a to-do an extension is not shown reads the same whether the to-do is kept from it, was deleted
// or never was.
func TestAnExtensionReadsTheSameUnderAnyTodoItIsNotShown(t *testing.T) {
	ctx := t.Context()
	store := repositorystore.New(openIsolatedManagerDB(t))
	mustSeedSetting(t, store.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": apartChat, "tasks_kernel": true}))
	for _, id := range []string{"shown", "hidden", "deleted", "never"} {
		raw, err := json.Marshal(assistant.InboxItem{ID: "item_" + id, Source: "github", Title: "Look at this", UpdatedAt: time.Now().UTC()})
		mustSeedSetting(t, err)
		mustSeedSetting(t, store.PutInboxItem(ctx, "item_"+id, raw, time.Now().UTC(), nil))
	}
	hub := apartHub{&reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, "")}, &apartEvents{}}
	hub.setSessions("server", proto.Session{SessionID: apartChat, MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	hub.setSessions("box", proto.Session{SessionID: "private", MachineID: "box", Cwd: identity.HealthDir("/example/home"),
		Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude"})
	svc := apartService(t, hub, store)
	owner := func(method, path string, body any) []byte {
		t.Helper()
		code, raw := resumeHTTPJSON(t, svc, method, path, body)
		if code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, code, raw)
		}
		return raw
	}
	ids := map[string]string{"never": "todo_00000000000000ff"}
	for _, name := range []string{"shown", "hidden", "deleted"} {
		out, err := runToolJSON(t, svc, apartChat, "task_create", map[string]any{"title": "The one that is " + name})
		if ids[name] = staleTodoIDPattern.FindString(out); err != nil || ids[name] == "" {
			t.Fatalf("%s: %v %s", name, err, out)
		}
	}
	for name, id := range ids {
		owner(http.MethodPut, "/api/v1/inbox/item_"+name+"/parent", map[string]any{"kind": "todo", "id": id})
	}
	owner(http.MethodPut, "/api/v1/todos/"+ids["hidden"]+"/agents/box/private", map[string]any{})
	owner(http.MethodDelete, "/api/v1/todos/"+ids["deleted"], nil)

	// Each read is the first a manager gets: what it knows of the to-dos is not in memory yet.
	extension := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set(assistant.RoleHeader, "extension")
		r.Header.Set(assistant.ExtensionHeader, "example")
		w := httptest.NewRecorder()
		apartService(t, hub, store).ServeHTTP(w, r)
		return w
	}
	for name, want := range map[string]int{"shown": http.StatusOK, "hidden": http.StatusNotFound, "deleted": http.StatusNotFound, "never": http.StatusNotFound} {
		if w := extension("/api/v1/todos/" + ids[name]); w.Code != want {
			t.Fatalf("the to-do that is %s, to an extension: %d %s, want %d", name, w.Code, w.Body, want)
		}
	}
	answers := map[string]string{}
	for name, id := range ids {
		path := "/api/v1/inbox/tree/todo/" + id
		if raw := owner(http.MethodGet, path, nil); !strings.Contains(string(raw), "item_"+name) {
			t.Fatalf("the owner reads nothing under the one that is %s: %s", name, raw)
		}
		w := extension(path)
		answers[name] = fmt.Sprintf("%d %s", w.Code, strings.ReplaceAll(w.Body.String(), id, "<id>"))
	}
	if !strings.Contains(answers["shown"], "item_shown") {
		t.Errorf("under a to-do it is shown: %s", answers["shown"])
	}
	for _, name := range []string{"hidden", "deleted"} {
		if answers[name] != answers["never"] {
			t.Errorf("an extension tells one that is %s from one that never was:\n got %s\nwant %s", name, answers[name], answers["never"])
		}
	}
	if strings.Contains(answers["never"], "item_") {
		t.Errorf("what hangs under none it is shown: %s", answers["never"])
	}
}

// A to-do an extension is not shown stays so once it is deleted: what still names it is told without it, after a restart too. One it was
// shown is still named where it was.
func TestAnExtensionIsNotToldOfATodoItWasNotShownOnceItIsDeleted(t *testing.T) {
	ctx := t.Context()
	store := repositorystore.New(openIsolatedManagerDB(t))
	mustSeedSetting(t, store.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": apartChat, "tasks_kernel": true}))
	hub := apartHub{&reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, "")}, &apartEvents{}}
	hub.setSessions("server", proto.Session{SessionID: apartChat, MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	hub.setSessions("box", proto.Session{SessionID: "private", MachineID: "box", Cwd: identity.HealthDir("/example/home"),
		Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude"})
	maker := apartService(t, hub, store)
	ids, titles := map[string]string{}, map[string]string{"shown": "Cormorant survey", "hidden": "Pelican harbour audit", "request": "Heron nest census"}
	for name, title := range titles {
		out, err := runToolJSON(t, maker, apartChat, "task_create", map[string]any{"title": title})
		if ids[name] = staleTodoIDPattern.FindString(out); err != nil || ids[name] == "" {
			t.Fatalf("%s: %v %s", name, err, out)
		}
		raw, err := json.Marshal(assistant.InboxItem{ID: "item_" + name, Source: "github", Title: "Look at this", UpdatedAt: time.Now().UTC(),
			TodoForward: &assistant.InboxTodoForward{TodoID: ids[name], TodoTitle: title, Status: assistant.TodoForwardSent, ForwardedAt: time.Now().UTC()}})
		mustSeedSetting(t, err)
		mustSeedSetting(t, store.PutInboxItem(ctx, "item_"+name, raw, time.Now().UTC(), nil))
	}
	svc := apartService(t, hub, store) // it reads the items with the to-dos
	owner := func(on *assistant.Service, method, path string, body any) string {
		t.Helper()
		code, raw := resumeHTTPJSON(t, on, method, path, body)
		if code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, code, raw)
		}
		return string(raw)
	}
	owner(svc, http.MethodPut, "/api/v1/todos/"+ids["hidden"]+"/agents/box/private", map[string]any{})
	// The request is hidden with a step of its own, and is deleted with it.
	out, err := runToolJSON(t, svc, apartChat, "task_create", map[string]any{"title": "Count the nests"})
	step := staleTodoIDPattern.FindString(out)
	if err != nil || step == "" {
		t.Fatalf("the step: %v %s", err, out)
	}
	owner(svc, http.MethodPatch, "/api/v1/todos/"+step, map[string]any{"part_of": ids["request"]})
	owner(svc, http.MethodPut, "/api/v1/todos/"+step+"/agents/box/private", map[string]any{})
	want := map[string]bool{"shown": true, "hidden": false, "request": false}
	read := func(on *assistant.Service) string {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
		r.Header.Set(assistant.RoleHeader, "extension")
		r.Header.Set(assistant.ExtensionHeader, "example")
		w := httptest.NewRecorder()
		on.ServeHTTP(w, r)
		return w.Body.String()
	}
	rows := func(on *assistant.Service) string { // the owner's
		t.Helper()
		var answer struct{ Items json.RawMessage }
		mustSeedSetting(t, json.Unmarshal([]byte(owner(on, http.MethodGet, "/api/v1/inbox", nil)), &answer))
		return string(answer.Items)
	}
	check := func(when string, on *assistant.Service) {
		t.Helper()
		told, whole := read(on), owner(on, http.MethodGet, "/api/v1/inbox", nil)
		for name, want := range want {
			if !strings.Contains(told, "item_"+name) {
				t.Errorf("%s: the item about the one that is %s is gone: %s", when, name, told)
			}
			if strings.Contains(told, ids[name]) != want || strings.Contains(told, titles[name]) != want {
				t.Errorf("%s: an extension is told of the one that is %s: %v, want %v: %s", when, name, !want, want, told)
			}
			if !strings.Contains(whole, ids[name]) || !strings.Contains(whole, titles[name]) {
				t.Errorf("%s: the owner does not read of the one that is %s: %s", when, name, whole)
			}
		}
	}
	check("before", svc)
	for _, id := range []string{ids["hidden"], ids["request"], step, ids["shown"]} {
		owner(svc, http.MethodDelete, "/api/v1/todos/"+id, nil)
	}
	for name, told := range want {
		if text := read(svc); !told && (strings.Contains(text, ids[name]) || strings.Contains(text, titles[name])) {
			t.Errorf("right after: an extension is told of the one that is %s: %s", name, text)
		}
	}
	first := rows(svc) // which what the extensions are told does not change
	waitUntil(t, "the deletions to be judged", func() bool { return strings.Contains(read(svc), ids["shown"]) })
	for when, on := range map[string]*assistant.Service{"once they are judged": svc, "after a restart": apartService(t, hub, store)} {
		check(when, on)
		if now := rows(on); now != first {
			t.Errorf("%s: the owner reads %s and read %s right after the deletion", when, now, first)
		}
	}
	bus, peer := apartPeer(t, hub, store)
	for name, want := range want {
		var answer assistantwire.ExtensionTextTold
		if err := peer.Call(bus, assistantwire.MethodExtensionText, assistantwire.ExtensionText{Text: "Look at " + ids[name]}, &answer); err != nil || answer.Told != want {
			t.Errorf("an event about the one that was %s: told %v (%v), want %v", name, answer.Told, err, want)
		}
	}
}

// A request that could not be judged when it was deleted, as nothing says where a run of its step works, stays unnamed however often it
// is judged again, until something does.
func TestADeletedRequestWaitsForItsStepToBeJudged(t *testing.T) {
	store := repositorystore.New(openIsolatedManagerDB(t))
	mustSeedSetting(t, store.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": apartChat, "tasks_kernel": true}))
	hub := apartHub{&reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, "")}, &apartEvents{}}
	hub.setSessions("server", proto.Session{SessionID: apartChat, MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	list := func(cwd string) { // the runs whose links keep no directory
		var runs []proto.Session
		for i := range 5 {
			runs = append(runs, proto.Session{SessionID: fmt.Sprintf("run%d", i), MachineID: "box", Cwd: cwd, Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude"})
		}
		hub.setSessions("box", runs...)
	}
	list("")
	maker := apartService(t, hub, store)
	var requests, steps, beacons []string
	create := func(on *assistant.Service, title string) string {
		t.Helper()
		out, err := runToolJSON(t, on, apartChat, "task_create", map[string]any{"title": title})
		id := staleTodoIDPattern.FindString(out)
		if err != nil || id == "" {
			t.Fatalf("%s: %v %s", title, err, out)
		}
		raw, err := json.Marshal(assistant.InboxItem{ID: "item_" + id, Source: "github", Title: "Look at this", UpdatedAt: time.Now().UTC(),
			TodoForward: &assistant.InboxTodoForward{TodoID: id, TodoTitle: title, Status: assistant.TodoForwardSent, ForwardedAt: time.Now().UTC()}})
		mustSeedSetting(t, err)
		mustSeedSetting(t, store.PutInboxItem(t.Context(), "item_"+id, raw, time.Now().UTC(), nil))
		return id
	}
	for i := range 5 { // their ids come in either order
		requests, steps = append(requests, create(maker, fmt.Sprintf("Request %d", i))), append(steps, create(maker, fmt.Sprintf("Step %d", i)))
	}
	for range 3 {
		beacons = append(beacons, create(maker, "Plan a trip"))
	}
	svc := apartService(t, hub, store)
	owner := func(method, path string, body any) {
		t.Helper()
		if code, raw := resumeHTTPJSON(t, svc, method, "/api/v1/todos/"+path, body); code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, code, raw)
		}
	}
	last := len(steps) - 1
	steps[last] = create(svc, "Made and deleted at once") // the extensions are never told of it
	for i, step := range steps {
		owner(http.MethodPatch, step, map[string]any{"part_of": requests[i]})
		owner(http.MethodPut, step+fmt.Sprintf("/agents/box/run%d", i), map[string]any{})
	}
	told := func() string {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
		r.Header.Set(assistant.RoleHeader, "extension")
		r.Header.Set(assistant.ExtensionHeader, "example")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, r)
		return w.Body.String()
	}
	judged := func(beacon string) { // one that is shown, deleted last, is told of again once all before it were judged
		t.Helper()
		owner(http.MethodDelete, beacon, nil)
		waitUntil(t, "the deletions to be judged", func() bool { return strings.Contains(told(), beacon) })
	}
	hub.setSessions("box") // nothing says any more where they run
	for i := range requests {
		owner(http.MethodDelete, requests[i], nil)
		owner(http.MethodDelete, steps[i], nil)
	}
	for i, beacon := range beacons[:2] {
		judged(beacon)
		for n := range requests {
			if text := told(); strings.Contains(text, requests[n]) || strings.Contains(text, steps[n]) {
				t.Errorf("judged %d times: an extension is told of request %d or its step: %s", i+1, n, text)
			}
		}
	}
	list("/code/app")
	judged(beacons[2])
	for n := range requests {
		if text := told(); !strings.Contains(text, requests[n]) || n != last && !strings.Contains(text, steps[n]) {
			t.Errorf("an extension is not told of request %d and its step, which were not hidden: %s", n, text)
		}
	}
}

// Of deleted to-dos kept from the extensions only one that was a request with pieces in order gates them: the record of deleted ones
// serves both, and one does not read as the other.
func TestADeletedTodoKeptFromExtensionsIsNoRequest(t *testing.T) {
	store := repositorystore.New(openIsolatedManagerDB(t))
	mustSeedSetting(t, store.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": apartChat, "tasks_kernel": true}))
	hub := apartHub{&reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, "")}, &apartEvents{}}
	hub.setSessions("server", proto.Session{SessionID: apartChat, MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	hub.setSessions("box", proto.Session{SessionID: "private", MachineID: "box", Cwd: identity.HealthDir("/example/home"),
		Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude"})
	svc := apartService(t, hub, store)
	edit := func(id string, with map[string]any) {
		t.Helper()
		if code, raw := resumeHTTPJSON(t, svc, http.MethodPatch, "/api/v1/todos/"+id, with); code != http.StatusOK {
			t.Fatalf("%v: %d %s", with, code, raw)
		}
	}
	gates := map[string]string{} // a piece that waits for another → its request, "" for one that is none
	for _, gated := range []bool{true, false} {
		var ids []string
		for _, title := range []string{"The request", "Its first piece", "Its second piece"} {
			out, err := runToolJSON(t, svc, apartChat, "task_create", map[string]any{"title": fmt.Sprintf("%s, %v", title, gated)})
			if ids = append(ids, staleTodoIDPattern.FindString(out)); err != nil || ids[len(ids)-1] == "" {
				t.Fatalf("%v %s", err, out)
			}
		}
		edit(ids[0], map[string]any{"require_accepted_after": gated})
		edit(ids[1], map[string]any{"part_of": ids[0]})
		edit(ids[2], map[string]any{"part_of": ids[0], "after": []string{ids[1]}})
		for _, step := range [][2]string{{http.MethodPut, ids[0] + "/agents/box/private"}, {http.MethodDelete, ids[0]}} {
			if code, raw := resumeHTTPJSON(t, svc, step[0], "/api/v1/todos/"+step[1], map[string]any{}); code != http.StatusOK {
				t.Fatalf("%v: %d %s", step, code, raw)
			}
		}
		if gates[ids[2]] = ""; gated {
			gates[ids[2]] = ids[0]
		}
	}
	for when, on := range map[string]*assistant.Service{"at once": svc, "after a restart": apartService(t, hub, store)} {
		for piece, request := range gates {
			out, err := runToolJSON(t, on, apartChat, "task_plan", map[string]any{"tasks": []map[string]any{{"title": "The second piece", "todo_id": piece, "owner_step": "outward",
				"prompt": "Write down what changed.", "goal": "The change is written down", "done_when": []string{"It is written down"}, "role": "worker", "machine": "box",
				"cwd": "/code/app", "workspace": "none", "readonly": true, "why": "The repository is there"}}})
			id := cleanupPlanID.FindString(out)
			if err != nil || id == "" {
				t.Fatalf("%s: a plan of a piece: %v %s", when, err, out)
			}
			_, raw := resumeHTTPJSON(t, on, http.MethodGet, taskPlansPath+id, nil)
			var got struct {
				Plan struct {
					Tasks []struct {
						ReuseTodo   string   `json:"reuse_todo"`
						PartOf      string   `json:"part_of"`
						After       []string `json:"after"`
						RequestGate string   `json:"request_gate"`
					} `json:"tasks"`
				} `json:"plan"`
			}
			if err := json.Unmarshal(raw, &got); err != nil || len(got.Plan.Tasks) != 1 || got.Plan.Tasks[0].ReuseTodo != piece || got.Plan.Tasks[0].RequestGate != request {
				t.Errorf("%s: the plan of a piece (%v): %+v, want it to wait for request %q", when, err, got.Plan.Tasks, request)
			}
		}
	}
}

// An extension puts an Inbox item under a to-do it is shown and under no other: it is answered the same whether the to-do is kept
// from it, was deleted or never was, and the item stays where it is. The owner's own devices put it anywhere, as before.
func TestAnExtensionPutsAnItemOnlyUnderATodoItIsShown(t *testing.T) {
	ctx := t.Context()
	store := repositorystore.New(openIsolatedManagerDB(t))
	mustSeedSetting(t, store.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": apartChat, "tasks_kernel": true}))
	raw, err := json.Marshal(assistant.InboxItem{ID: "item", Source: "github", Title: "Look at this", UpdatedAt: time.Now().UTC()})
	mustSeedSetting(t, err)
	mustSeedSetting(t, store.PutInboxItem(ctx, "item", raw, time.Now().UTC(), nil))
	hub := apartHub{&reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, "")}, &apartEvents{}}
	hub.setSessions("server", proto.Session{SessionID: apartChat, MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	hub.setSessions("box", proto.Session{SessionID: "private", MachineID: "box", Cwd: identity.HealthDir("/example/home"),
		Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude"})
	svc := apartService(t, hub, store)
	ids := map[string]string{"never": "todo_00000000000000ff"}
	for _, name := range []string{"first", "shown", "hidden", "deleted"} {
		out, err := runToolJSON(t, svc, apartChat, "task_create", map[string]any{"title": "The one that is " + name})
		if ids[name] = staleTodoIDPattern.FindString(out); err != nil || ids[name] == "" {
			t.Fatalf("%s: %v %s", name, err, out)
		}
	}
	for _, step := range [][2]string{{http.MethodPut, ids["hidden"] + "/agents/box/private"}, {http.MethodDelete, ids["deleted"]}} {
		if code, raw := resumeHTTPJSON(t, svc, step[0], "/api/v1/todos/"+step[1], map[string]any{}); code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", step[0], step[1], code, raw)
		}
	}
	// Each request is the first a manager gets: what it knows of the to-dos is not in memory yet.
	put := func(role, id string) (int, string) {
		r := httptest.NewRequest(http.MethodPut, "/api/v1/inbox/item/parent", strings.NewReader(`{"kind":"todo","id":"`+id+`"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(assistant.RoleHeader, role)
		if role == "extension" {
			r.Header.Set(assistant.ExtensionHeader, "example")
		}
		w := httptest.NewRecorder()
		apartService(t, hub, store).ServeHTTP(w, r)
		return w.Code, strings.ReplaceAll(w.Body.String(), id, "<id>")
	}
	under := func() string {
		var item assistant.InboxItem
		var raw []byte
		if err := store.DB.QueryRow(ctx, `SELECT data FROM inbox_items WHERE id = 'item'`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		mustSeedSetting(t, json.Unmarshal(raw, &item))
		if item.Parent == nil {
			return ""
		}
		return item.Parent.ID
	}
	if code, body := put("extension", ids["first"]); code != http.StatusOK || !strings.Contains(body, "<id>") || under() != ids["first"] {
		t.Fatalf("under a to-do it is shown: %d %s", code, body)
	}
	wantCode, want := put("extension", ids["never"])
	if wantCode != http.StatusNotFound || !strings.Contains(want, `"todo_not_found"`) {
		t.Errorf("under one that never was: %d %s", wantCode, want)
	}
	for _, name := range []string{"hidden", "deleted"} {
		if code, body := put("extension", ids[name]); code != wantCode || body != want {
			t.Errorf("under one that is %s:\n got %d %s\nwant %d %s", name, code, body, wantCode, want)
		}
	}
	if at := under(); at != ids["first"] {
		t.Errorf("a refused request moved the item under %s", at)
	}
	for _, name := range []string{"shown", "hidden", "deleted", "never"} {
		if code, body := put("full", ids[name]); code != http.StatusOK || !strings.Contains(body, "<id>") || under() != ids[name] {
			t.Errorf("the owner, under one that is %s: %d %s, now under %s", name, code, body, under())
		}
	}
}

// What an extension makes is its own: the reply says which to-do it is, also while no to-do can be judged, and also when it is
// the first a manager hears of its to-dos.
func TestAnExtensionIsToldTheTodoItMade(t *testing.T) {
	_, store := openTerminalTestDB(t)
	t.Cleanup(taskModuleService(t, store, inboxHub{}, modapi.PersonalTodosModule).Close) // the module's switch, for each manager below
	for i, path := range []string{"/api/v1/todos", "/api/v1/todos/from-source", assistantwire.PersonalTodoFromSourcePath} {
		for _, away := range []bool{false, true} {
			manager := newService(assistant.Options{Hub: inboxHub{}, ModulesOff: assistant.ReadModuleSwitch(t.Context(), store, t.Logf), Store: func() assistant.Store {
				if away {
					return untoldStore{store}
				}
				return store
			}})
			t.Cleanup(manager.Close)
			body := `{"title":"Renew the passport"}`
			if i > 0 {
				body = fmt.Sprintf(`{"source":"example","source_key":"message-%d-%v","title":"Buy the tickets"}`, i, away)
			}
			r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set(assistant.RoleHeader, "extension")
			r.Header.Set(assistant.ExtensionHeader, "example")
			w := httptest.NewRecorder()
			manager.ServeHTTP(w, r)
			if w.Code >= 300 || !strings.Contains(w.Body.String(), `id":"todo_`) {
				t.Errorf("POST %s, the store away %v: %d %s", path, away, w.Code, w.Body)
			}
		}
	}
}
