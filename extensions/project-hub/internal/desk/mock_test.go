package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

// Outbound allowlist: any unlisted route (including outbound messages or hard deletes) immediately fails the test.
type fixture struct {
	mu            sync.Mutex
	onList        func(context.Context)
	t             *testing.T
	now           time.Time
	list          []ext.Todo
	rawTodos      []json.RawMessage
	kb            map[string]wire.KBDetail
	entries       map[string][]wire.KBEntry
	updates       []wire.KBUpdateParams
	messages      []wire.KBDayMessage
	model         func(wire.ModelCompleteParams) string
	starts        []hub.Start
	sent          []map[string]string
	leaders       []ext.Leader
	leaderProg    []ext.DirectionProgressRequest
	assistantConv []hub.StartConversation
	pinnedConvs   []string
	transcripts   map[string][]hub.TranscriptItem
	machines      []hub.Machine
	launchers     []hub.Launcher
	machineLaunch map[string][]hub.Launcher
	trackLaunched bool
	sessions      []hub.Session
	interactions  []hub.Interaction
	replies       map[string]string
	resolved      []map[string]any
	interrupted   []string
	calls         []string
	deny          string
	partial       bool
	closedLimited bool
	history       map[string]ext.Todo
}

func (f *fixture) KBList(_ context.Context, p wire.KBListParams) (wire.KBListResult, error) {
	return wire.KBListResult{Items: f.entries[p.Kind]}, nil
}

func (f *fixture) KBGet(_ context.Context, p wire.KBGetParams) (wire.KBGetResult, error) {
	x, ok := f.kb[p.Kind+"/"+p.ID]
	if !ok {
		return wire.KBGetResult{}, errors.New("未找到")
	}
	return wire.KBGetResult{Detail: x}, nil
}

func (f *fixture) KBDay(_ context.Context, p wire.KBDayParams) (wire.KBDayResult, error) {
	if p.ID != "room" {
		return wire.KBDayResult{}, errors.New("未知群")
	}
	return wire.KBDayResult{Day: p.Day, Messages: f.messages}, nil
}

func (f *fixture) KBOwner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{Name: "测试本人"}, nil
}

func (f *fixture) KBPutDoc(context.Context, wire.KBPutDocParams) (wire.KBPutDocResult, error) {
	return wire.KBPutDocResult{}, errors.New("未预期的文档发布")
}

func (f *fixture) KBUpdate(_ context.Context, p wire.KBUpdateParams) (wire.KBUpdateResult, error) {
	if _, ok := f.kb[p.Kind+"/"+p.ID]; !ok {
		f.t.Fatal("禁止新建项目")
	}
	f.updates = append(f.updates, p)
	return wire.KBUpdateResult{ID: p.ID}, nil
}

func (f *fixture) ModelComplete(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	if err := wire.Validate("ModelCompleteParams", p); err != nil {
		f.t.Error(err)
	}
	if f.model == nil {
		return wire.ModelCompleteResult{}, errors.New("无模型")
	}
	return wire.ModelCompleteResult{Text: f.model(p), StopReason: "end_turn"}, nil
}

func (f *fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" && r.URL.Path == "/" && r.Header.Get("Authorization") == "" {
		// The environment may probe ephemeral listening ports; never return test data to anonymous root requests.
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Authorization") == "" {
		f.t.Error("缺少授权头")
		w.WriteHeader(401)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	reply := func(v any) {
		if e := json.NewEncoder(w).Encode(v); e != nil {
			f.t.Error(e)
		}
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	key := r.Method + " " + path
	f.mu.Lock()
	f.calls = append(f.calls, key)
	f.mu.Unlock()
	if key == f.deny {
		http.Error(w, "denied", 403)
		return
	}
	parts := strings.Split(path, "/")
	switch {
	case len(parts) == 3 && parts[0] == "todos" && parts[2] == "decisions" && r.Method == "GET":
		reply(map[string]any{"decisions": []ext.TodoDecision{{ID: "d1", Choice: "按天汇总"}, {ID: "d0", Choice: "过期口径", SupersededBy: "d1"}}})
	case key == "GET todos":
		if f.onList != nil {
			f.onList(r.Context())
		}
		if len(f.rawTodos) > 0 {
			reply(map[string]any{"todos": f.rawTodos, "partial": f.partial || f.closedLimited, "closed_has_more": f.closedLimited})
			return
		}
		reply(ext.TodoListResult{Todos: f.list, Partial: f.partial || f.closedLimited, ClosedHasMore: f.closedLimited})
	case len(parts) == 2 && parts[0] == "todos" && r.Method == "GET":
		t, ok := f.history[parts[1]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		reply(ext.TodoDetail{Todo: t})
	case key == "POST todos":
		var x ext.CreateTodoRequest
		_ = json.NewDecoder(r.Body).Decode(&x)
		if x.Project != nil {
			f.t.Error("新建不应写原生项目")
		}
		t := ext.Todo{ID: fmt.Sprintf("node%d", len(f.list)+1), Title: x.Title, Notes: x.Notes, DirectionID: x.DirectionID, DueAt: x.DueAt, DueDate: x.DueDate}
		f.list = append(f.list, t)
		reply(map[string]any{"todo": t})
	case len(parts) == 2 && parts[0] == "todos" && r.Method == "PATCH":
		t := graph.Find(f.list, parts[1])
		if t == nil {
			w.WriteHeader(404)
			return
		}
		var x ext.UpdateTodoRequest
		if e := json.NewDecoder(r.Body).Decode(&x); e != nil {
			f.t.Error(e)
		}
		if x.After != nil {
			t.After = *x.After
		}
		if x.Project != nil {
			f.t.Error("禁止改写原生项目")
		}
		for dest, src := range map[*string]*string{&t.Project: x.Project, &t.Title: x.Title, &t.PartOf: x.PartOf, &t.Notes: x.Notes, &t.DueDate: x.DueDate, &t.DirectionID: x.DirectionID} {
			if src != nil {
				*dest = *src
			}
		}
		if x.Done != nil {
			t.DoneAt = nil
			if *x.Done {
				v := f.now
				t.DoneAt = &v
			}
		}
		reply(map[string]any{"todo": t})
	case key == "POST sessions":
		var start hub.Start
		_ = json.NewDecoder(r.Body).Decode(&start)
		f.mu.Lock()
		f.starts = append(f.starts, start)
		sid := fmt.Sprintf("session%d", len(f.starts))
		if f.trackLaunched {
			f.sessions = append(f.sessions, hub.Session{
				ID: sid, Machine: start.Machine, Title: clip(start.Prompt, 40), State: "working",
				Launcher: start.Launcher, Cwd: start.Cwd, Updated: f.now.Format(time.RFC3339),
			})
		}
		f.mu.Unlock()
		reply(map[string]any{"session": hub.Session{ID: sid}})
	case key == "GET sessions":
		f.mu.Lock()
		list := slices.Clone(f.sessions)
		f.mu.Unlock()
		if len(list) == 0 {
			list = []hub.Session{{ID: "session1", Machine: "lab", Title: "已有会话", State: "idle", Launcher: "claude-main", Model: "claude-opus-5-5"}}
		}
		reply(map[string]any{"sessions": list})
	case key == "GET interactions":
		f.mu.Lock()
		list := slices.Clone(f.interactions)
		f.mu.Unlock()
		reply(map[string]any{"interactions": list})
	case len(parts) == 3 && parts[0] == "interactions" && parts[2] == "resolve" && r.Method == "POST":
		var body hub.InteractionResolution
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.resolved = append(f.resolved, map[string]any{"id": parts[1], "approve": body.Approve, "feedback": body.Feedback})
		f.mu.Unlock()
		reply(struct{}{})
	case key == "GET machines":
		ms := f.machines
		if ms == nil {
			ms = []hub.Machine{{ID: "lab", Name: "Lab GPU", Online: true, OS: "linux", Kind: "ssh"}}
		}
		reply(map[string]any{"machines": ms})
	case key == "GET launchers":
		ls := f.launchers
		if ls == nil {
			ls = []hub.Launcher{{Name: "claude-main", DisplayName: "Claude 主力", Agent: "claude", Model: "claude-opus-5-5", Machines: []string{"lab"}}}
		}
		reply(map[string]any{"launchers": ls})
	case len(parts) == 3 && parts[0] == "machines" && parts[2] == "launchers" && r.Method == "GET":
		ls := f.machineLaunch[parts[1]]
		reply(map[string]any{"launchers": ls})
	case len(parts) == 4 && parts[0] == "sessions" && parts[3] == "messages" && r.Method == "POST":
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		body["machine"] = parts[1]
		body["session"] = parts[2]
		f.mu.Lock()
		f.sent = append(f.sent, body)
		f.mu.Unlock()
		reply(struct{}{})
	case len(parts) == 5 && parts[0] == "todos" && parts[2] == "agents" && (r.Method == "PUT" || r.Method == "DELETE"):
		t := graph.Find(f.list, parts[1])
		if r.Method == "PUT" {
			t.Agents = append(t.Agents, ext.TodoAgent{MachineID: parts[3], SessionID: parts[4]})
		} else {
			t.Agents = slices.DeleteFunc(t.Agents, func(a ext.TodoAgent) bool { return a.SessionID == parts[4] })
		}
		reply(struct{}{})
	case key == "POST notify":
		reply(struct{}{})
	case len(parts) == 4 && parts[0] == "sessions" && parts[3] == "interrupt" && r.Method == "POST":
		f.mu.Lock()
		f.interrupted = append(f.interrupted, parts[1]+"/"+parts[2])
		f.mu.Unlock()
		reply(struct{}{})
	case key == "GET assistant":
		reply(hub.AssistantView{MachineID: "lab", Main: "main-chat", Launcher: "claude-main"})
	case key == "POST assistant/conversations":
		var req hub.StartConversation
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.assistantConv = append(f.assistantConv, req)
		idx := len(f.assistantConv)
		f.mu.Unlock()
		reply(map[string]any{"session": hub.Session{Machine: "lab", ID: fmt.Sprintf("leader-sess-%d", idx), Title: "专属方向主管"}})
	case len(parts) == 4 && parts[0] == "assistant" && parts[1] == "conversations" && parts[3] == "pin" && r.Method == "POST":
		f.mu.Lock()
		f.pinnedConvs = append(f.pinnedConvs, parts[2])
		f.mu.Unlock()
		reply(struct{}{})
	case key == "POST assistant/directions":
		var req ext.CreateDirectionRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		ld := ext.Leader{ID: fmt.Sprintf("dir-%d", len(f.leaders)+1), Title: req.Name, Name: req.Name, Project: req.Project, External: true, MachineID: req.MachineID, SessionID: req.SessionID, By: "user", At: f.now}
		f.mu.Lock()
		f.leaders = append(f.leaders, ld)
		f.mu.Unlock()
		reply(map[string]any{"leader": ld})
	case len(parts) == 4 && parts[0] == "assistant" && parts[1] == "directions" && parts[3] == "make" && r.Method == "POST":
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		ld := ext.Leader{ID: parts[2], Title: body["title"], Name: body["title"], Project: body["project"], External: false, MachineID: "lab", SessionID: parts[2], By: "user", At: f.now}
		f.mu.Lock()
		f.leaders = append(f.leaders, ld)
		f.mu.Unlock()
		reply(map[string]any{"leader": ld})
	case len(parts) == 4 && parts[0] == "assistant" && parts[1] == "directions" && parts[3] == "progress" && r.Method == "POST":
		var req ext.DirectionProgressRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.leaderProg = append(f.leaderProg, req)
		f.mu.Unlock()
		reply(map[string]any{"leader": ext.Leader{ID: parts[2], Title: "方向", Progress: &ext.LeaderProgress{Reached: req.Reached, Doing: req.Doing, NeedsYou: req.NeedsYou, Links: req.Links, At: f.now}}})
	case key == "GET assistant/leaders":
		ls := f.leaders
		if len(ls) == 0 {
			ls = []ext.Leader{{ID: "lead", Project: "a", Title: "方向"}}
		}
		reply(map[string]any{"leaders": ls})
	case len(parts) == 4 && parts[0] == "sessions" && parts[3] == "items" && r.Method == "GET":
		f.mu.Lock()
		var custom []hub.TranscriptItem
		if f.transcripts != nil {
			custom = slices.Clone(f.transcripts[parts[1]+"/"+parts[2]])
		}
		txt := ""
		if f.replies != nil {
			txt = f.replies[parts[1]+"/"+parts[2]]
		}
		f.mu.Unlock()
		if len(custom) > 0 {
			reply(map[string]any{"items": custom})
			return
		}
		if txt == "" {
			txt = "异常：测试超时"
		}
		reply(map[string]any{"items": []any{args{"role": "assistant", "kind": "text", "text": txt}}})
	default:
		f.t.Errorf("意外请求 %s", key)
		w.WriteHeader(400)
	}
}

func setup(t *testing.T) (*Desk, *fixture) {
	f := &fixture{t: t, now: time.Date(2026, 5, 6, 10, 30, 0, 0, time.UTC), kb: map[string]wire.KBDetail{}, entries: map[string][]wire.KBEntry{}}
	for _, x := range []struct{ id, name string }{{"a", "方舟"}, {"b", "星云"}} {
		meta := map[string]any{"name": x.name, "goal": "测试目标", "dirs": []string{"lab:/sample/" + x.id}}
		if x.id == "a" {
			meta["chats"] = []string{"room"}
		}
		f.kb["projects/"+x.id] = wire.KBDetail{Kind: "projects", ID: x.id, Meta: json.RawMessage(toJSON(meta))}
		f.entries["projects"] = append(f.entries["projects"], wire.KBEntry{Kind: "projects", ID: x.id, Name: x.name})
	}
	f.kb["chats/room"] = wire.KBDetail{Kind: "chats", ID: "room", Meta: json.RawMessage(`{"source":"lark","kind":"group","source_id":"group-ref"}`)}
	h := httptest.NewServer(f)
	t.Cleanup(h.Close)
	c, e := hub.New(f, h.URL, store.ID())
	if e != nil {
		t.Fatal(e)
	}
	d, e := New(c, t.TempDir(), "UTC", Config{AI: true, MeetingEvents: true, Lark: true, Classify: true}, nil)
	if e != nil {
		t.Fatal(e)
	}
	d.now = func() time.Time { return f.now }
	for _, x := range f.entries["projects"] {
		p := d.state.For(x.ID)
		p.Name = x.Name
		p.Goal = "测试目标"
		p.Dirs = []string{"lab:/sample/" + x.ID}
		p.LinkedKBProjects = []string{x.ID}
	}
	d.state.For("a").Chats = []string{"room"}
	s := &d.state.For("a").Settings
	s.Machine = "lab"
	s.Leader = "lead"
	s.Policy = "green"
	s.Autonomous = true
	s.Contacts = []string{"协作方"}
	return d, f
}

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func do(t *testing.T, d *Desk, cmd string, a args) string {
	t.Helper()
	var id string
	must(t, d.with(t.Context(), true, func(o *op) error {
		p, e := o.profile("a")
		if e != nil {
			return e
		}
		id, e = o.command(p, cmd, a)
		return e
	}))
	return id
}

func fail(t *testing.T, d *Desk, cmd string, a args) {
	t.Helper()
	if e := d.with(t.Context(), true, func(o *op) error {
		p, e := o.profile("a")
		if e != nil {
			return e
		}
		_, e = o.command(p, cmd, a)
		return e
	}); e == nil {
		t.Fatalf("应拒绝 %s", cmd)
	}
}

func count(xs []string, x string) int {
	n := 0
	for _, v := range xs {
		if x == v {
			n++
		}
	}
	return n
}

func event(t *testing.T, d *Desk, name string, v any) {
	t.Helper()
	must(t, d.Event(t.Context(), name, []byte(toJSON(v))))
}
