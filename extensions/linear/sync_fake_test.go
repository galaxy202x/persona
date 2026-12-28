package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncWorld is a synthetic Linear workspace and a synthetic Persona hub that keep what is
// written to them, so a test can look at both sides after any number of runs.
type syncWorld struct {
	t   *testing.T
	mu  sync.Mutex
	dir string
	a   *app
	now time.Time

	org      string
	issues   map[string]*syncIssue
	mine     map[string]bool // created by the key's owner
	seq      int
	linear   []graphRequest // what Linear was asked
	lose     string         // carry out this mutation, then lose the answer
	drop     string         // lose this mutation before it is carried out
	limited  bool
	refuse   string
	attached map[string]string
	onWrite  func()
	outsider bool // titles are changed by someone else
	noTeam   bool // the key cannot see the team

	todos     map[string]map[string]any
	sources   map[string]string
	linked    map[string][]map[string]string // linked tasks of a personal item
	outcomes  map[string]string
	hubWrites []string
	hubBodies []map[string]any
	hubReads  []string
	hubLose   bool
	hubLoseAt string // lose every answer to a write whose path holds this
	hubDown   bool
	untold    map[string]bool
	noModule  bool // the hub's optional personal to-dos module is off: none of its routes exist
	// New-contract variants for the fallback tests.
	oldTasks     bool // the /api/v1/tasks twin is absent pre-handler
	versionless  bool // /tasks and the personal collection answer without state_revision
	noLedger     bool // the retired /api/v1/todos ledger is absent pre-handler
	personalFail int  // non-zero: the personal collection answers this status
	tasksFail    int  // non-zero: the task list answers this status

	projects   map[string]*syncProject
	directions map[string]*fakeDirection
	noMove     bool // Linear and the hub refuse every move
	noLeaders  bool // the owner has not agreed to directions being read

	hubURL, linearURL string
}

type fakeDirection struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Project  string `json:"project,omitempty"`
	Ended    bool   `json:"ended,omitempty"`
	External bool   `json:"external,omitempty"`
}

// project and direction make one end of a binding by hand.
func (w *syncWorld) project(id, name string) {
	w.edit(func() {
		w.projects[id] = &syncProject{ID: id, Name: name, Teams: connection[named]{Nodes: []named{{ID: "team-eng"}}}}
	})
}

func (w *syncWorld) direction(id, name string) {
	w.edit(func() { w.directions[id] = &fakeDirection{ID: id, Name: name, Project: "kb-home"} })
}

// end is what the hub does when a direction ends: it clears the label of its open to-dos.
func (w *syncWorld) end(id string) {
	w.edit(func() {
		w.directions[id].Ended = true
		for _, row := range w.todos {
			if row["direction_id"] == id && row["done_at"] == nil {
				row["direction_id"] = ""
			}
		}
	})
	w.a.sync.kicked = true // the test runs the sync itself
	w.a.sync.heardDirection(id)
}

func (w *syncWorld) in(issueID string) (project string) {
	w.edit(func() {
		if project = "(no issue)"; w.issues[issueID] != nil {
			project = w.issues[issueID].projectID()
		}
	})
	return project
}

func (w *syncWorld) moveIssue(id, project string) {
	w.edit(func() {
		if w.issues[id] == nil {
			w.t.Errorf("no issue %q to move", id)
			return
		}
		w.issues[id].Project = nil
		if project != "" {
			w.issues[id].Project = &struct{ ID string }{project}
		}
	})
}

func newSyncWorld(t *testing.T) *syncWorld {
	w := &syncWorld{t: t, dir: t.TempDir(), now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), org: "org-1",
		issues: map[string]*syncIssue{}, mine: map[string]bool{}, attached: map[string]string{}, todos: map[string]map[string]any{},
		sources: map[string]string{}, linked: map[string][]map[string]string{}, outcomes: map[string]string{}, untold: map[string]bool{},
		projects: map[string]*syncProject{}, directions: map[string]*fakeDirection{}}
	linear, hub := httptest.NewServer(http.HandlerFunc(w.serveLinear)), httptest.NewServer(http.HandlerFunc(w.serveHub))
	t.Cleanup(linear.Close)
	t.Cleanup(hub.Close)
	w.linearURL, w.hubURL = linear.URL, hub.URL
	w.restart()
	return w
}

// restart starts the program again on the same data directory.
func (w *syncWorld) restart() {
	hub, err := newHubTodos(w.hubURL, "synthetic-token")
	if err != nil {
		w.t.Fatal(err)
	}
	w.a = &app{client: newClient(w.linearURL, testKey), receipts: newWriteStore("")}
	w.a.sync = w.a.newSync(openSyncStore(w.dir), hub)
	w.a.sync.now = func() time.Time { return w.now }
}

func (w *syncWorld) on(mode string, notes, checklist bool) {
	w.t.Helper()
	if err := w.a.sync.configure(w.t.Context(), mode, "team-eng", notes, checklist); err != nil {
		w.t.Fatal(err)
	}
	w.now = w.now.Add(time.Minute)
}

func (w *syncWorld) run() error {
	w.now = w.now.Add(5 * time.Minute)
	return w.a.sync.run(w.t.Context())
}

func (w *syncWorld) mustRun() {
	w.t.Helper()
	if err := w.run(); err != nil {
		w.t.Fatal(err)
	}
}

func (w *syncWorld) todo(id, title string, over map[string]any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	at := w.now.Format(time.RFC3339)
	w.todos[id] = map[string]any{"id": id, "title": title, "notes": "", "created_at": at, "updated_at": at, "done_at": nil, "item_type": "personal", "owner_requested": true, "state_revision": 1.0}
	for k, v := range over {
		w.todos[id][k] = v
	}
}

// taskRows reports the IDs the Core Task collection lists on this hub. With the personal module
// loaded it is the rows carrying task work; with the module off the Core list also carries the
// checklist rows, matching the server's ListedTaskRow fallback.
func (w *syncWorld) isTaskRow(row map[string]any) bool {
	if s, _ := row["item_type"].(string); s == "task" {
		return true
	}
	for _, key := range []string{"agents", "plan_id", "origin", "part_of", "after", "external_run", "kind"} {
		if v, ok := row[key]; ok && v != nil {
			if arr, isArr := v.([]any); isArr && len(arr) == 0 {
				continue
			}
			if s, isStr := v.(string); isStr && s == "" {
				continue
			}
			return true
		}
	}
	return false
}

func (w *syncWorld) callsContaining(sub string) (n int) {
	w.edit(func() {
		for _, c := range append(append([]string{}, w.hubReads...), w.hubWrites...) {
			if strings.Contains(c, sub) {
				n++
			}
		}
	})
	return n
}

func (w *syncWorld) readsContaining(sub string) []string {
	var out []string
	w.edit(func() {
		for _, c := range w.hubReads {
			if strings.Contains(c, sub) {
				out = append(out, c)
			}
		}
	})
	return out
}

func (w *syncWorld) lastWriteBody() map[string]any {
	var body map[string]any
	w.edit(func() {
		if len(w.hubBodies) > 0 {
			body = w.hubBodies[len(w.hubBodies)-1]
		}
	})
	return body
}

func (w *syncWorld) edit(change func()) { w.mu.Lock(); defer w.mu.Unlock(); change() }

func (w *syncWorld) set(id, key string, value any) { w.edit(func() { w.todos[id][key] = value }) }

func (w *syncWorld) get(id, key string) (v any) { w.edit(func() { v = w.todos[id][key] }); return v }

// each changes every issue.
func (w *syncWorld) each(change func(*syncIssue)) {
	w.edit(func() {
		for _, it := range w.issues {
			change(it)
		}
	})
}

func (w *syncWorld) issue(id, title, state string) {
	w.edit(func() { w.newIssue(id, title, state); w.mine[id] = true })
}

func (w *syncWorld) newIssue(id, title, stateID string) *syncIssue {
	w.seq++
	it := &syncIssue{ID: id, Identifier: fmt.Sprintf("ENG-%d", w.seq), Title: title, CreatedAt: w.now.Format(time.RFC3339), UpdatedAt: w.now.Format(time.RFC3339)}
	it.URL = "https://linear.app/example/issue/" + it.Identifier
	it.State, it.Team.ID, it.Team.Key, it.Team.Name = syncStates[stateID], "team-eng", "ENG", "Engineering"
	w.issues[id] = it
	return it
}

func (w *syncWorld) only() syncIssue {
	w.t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.issues) != 1 {
		w.t.Fatalf("want one issue, have %d", len(w.issues))
	}
	for _, it := range w.issues {
		return *it
	}
	return syncIssue{}
}

func (w *syncWorld) state() syncState { st, _ := w.a.sync.store.snapshot(); return st }

func (w *syncWorld) link() syncLink {
	w.t.Helper()
	st := w.state()
	if len(st.Links) != 1 {
		w.t.Fatalf("want one link, have %d", len(st.Links))
	}
	for _, l := range st.Links {
		return l
	}
	return syncLink{}
}

// stop is what saving the settings does to a run in progress.
func (w *syncWorld) stop() {
	s := w.a.sync.store
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
}

func (w *syncWorld) press(change func(*syncState)) {
	w.t.Helper()
	if err := w.a.sync.store.update(change); err != nil {
		w.t.Fatal(err)
	}
}

func (w *syncWorld) choose(choice string) {
	w.t.Helper()
	id := w.link().IssueID
	if err := w.a.sync.store.update(func(st *syncState) { st.Choices = map[string]string{id: choice} }); err != nil {
		w.t.Fatal(err)
	}
	w.mustRun()
}

func (w *syncWorld) requests(op string) (out []graphRequest) {
	w.edit(func() {
		for _, r := range w.linear {
			if strings.Contains(r.Query, op) {
				out = append(out, r)
			}
		}
	})
	return out
}

func (w *syncWorld) count(op string) int { return len(w.requests(op)) }

func (w *syncWorld) writes() (n int) { w.edit(func() { n = len(w.hubWrites) }); return n }

// quiet runs the sync several more times and fails if anything is written.
func (w *syncWorld) quiet() {
	w.t.Helper()
	m, h := w.count("mutation "), w.writes()
	for range 4 {
		w.mustRun()
	}
	if w.count("mutation ") != m || w.writes() != h {
		w.t.Fatalf("still writing: %d mutations and %d hub writes more", w.count("mutation ")-m, w.writes()-h)
	}
}

var syncStates = map[string]state{
	"st-backlog": {ID: "st-backlog", Name: "Backlog", Type: "backlog"}, "st-todo": {ID: "st-todo", Name: "Todo", Type: "unstarted", Position: 1},
	"st-started": {ID: "st-started", Name: "Doing", Type: "started", Position: 2}, "st-done": {ID: "st-done", Name: "Done", Type: "completed", Position: 3},
	"st-canceled": {ID: "st-canceled", Name: "Canceled", Type: "canceled", Position: 4},
}

func (w *syncWorld) serveLinear(rw http.ResponseWriter, r *http.Request) {
	var req graphRequest
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.linear = append(w.linear, req)
	fail := func(status int, code, msg string) {
		rw.WriteHeader(status)
		_ = json.NewEncoder(rw).Encode(map[string]any{"errors": []any{map[string]any{"message": msg, "extensions": map[string]any{"code": code}}}})
	}
	if w.limited {
		fail(http.StatusBadRequest, "RATELIMITED", "slow down")
		return
	}
	if cost, err := queryComplexity(req.Query); err != nil || cost > maxQueryComplexity {
		fail(http.StatusBadRequest, "INPUT_ERROR", "too complex")
		return
	}
	op := strings.Fields(strings.NewReplacer("(", " ", "{", " ").Replace(req.Query))[1]
	answer := func(v any) {
		if w.lose == op {
			w.lose = ""
			rw.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(rw).Encode(map[string]any{"data": v})
	}
	if strings.HasPrefix(req.Query, "mutation") {
		if w.onWrite != nil {
			w.onWrite()
		}
		if w.drop == op {
			w.drop = ""
			rw.WriteHeader(http.StatusBadGateway)
			return
		}
		if w.refuse == op {
			fail(http.StatusOK, "INVALID_INPUT", "refused")
			return
		}
	}
	input, _ := req.Variables["input"].(map[string]any)
	switch op {
	case "SyncOrg":
		answer(map[string]any{"organization": map[string]any{"id": w.org}})
	case "Teams":
		var nodes []state
		for _, s := range syncStates {
			nodes = append(nodes, s)
		}
		teams := []any{map[string]any{"id": "team-b", "key": "B", "name": "Other", "states": map[string]any{"nodes": nodes}}}
		if !w.noTeam {
			teams = append(teams, map[string]any{"id": "team-eng", "key": "ENG", "name": "Engineering", "states": map[string]any{"nodes": nodes}})
		}
		answer(map[string]any{"teams": map[string]any{"nodes": teams}})
	case "SyncRenames":
		it := w.issues[req.Variables["id"].(string)]
		answer(map[string]any{"issue": map[string]any{"history": map[string]any{"nodes": []any{
			map[string]any{"createdAt": "2026-12-01T10:00:00Z", "toTitle": it.Title, "actor": map[string]any{"isMe": !w.outsider}},
			map[string]any{"createdAt": "2026-12-01T09:00:00Z", "toTitle": "Earlier", "actor": map[string]any{"isMe": true}},
		}}}})
	case "SyncIssues":
		filter := req.Variables["filter"].(map[string]any)
		out := []*syncIssue{}
		if ids, ok := filter["id"].(map[string]any); ok {
			for _, id := range ids["in"].([]any) {
				if it := w.issues[id.(string)]; it != nil {
					out = append(out, it)
				}
			}
		} else {
			since := filter["createdAt"].(map[string]any)["gte"].(string)
			for id, it := range w.issues {
				if w.mine[id] && it.CreatedAt >= since {
					out = append(out, it)
				}
			}
		}
		answer(map[string]any{"organization": map[string]any{"id": w.org}, "issues": map[string]any{"nodes": out}})
	case "SyncIssue":
		if it := w.issues[req.Variables["id"].(string)]; it != nil {
			answer(map[string]any{"issue": it})
			return
		}
		fail(http.StatusOK, "INPUT_ERROR", "Entity not found: Issue")
	case "SyncCreate":
		id := input["id"].(string)
		if w.issues[id] != nil {
			fail(http.StatusOK, "INVALID_INPUT", "id already used")
			return
		}
		project, _ := input["projectId"].(string)
		if project != "" && w.projects[project] == nil {
			fail(http.StatusOK, "INVALID_INPUT", "Entity not found: Project")
			return
		}
		it := w.newIssue(id, input["title"].(string), "st-backlog")
		w.mine[id] = true
		if project != "" {
			it.Project = &struct{ ID string }{project}
		}
		answer(map[string]any{"issueCreate": map[string]any{"success": true, "issue": it}})
	case "SyncUpdate":
		it := w.issues[req.Variables["id"].(string)]
		if _, moves := input["projectId"]; moves && w.noMove {
			fail(http.StatusOK, "INVALID_INPUT", "the issue's team is not in the project")
			return
		}
		if title, ok := input["title"].(string); ok {
			it.Title = title
		}
		if s, ok := input["stateId"].(string); ok {
			it.State = syncStates[s]
		}
		if p, ok := input["projectId"]; ok {
			it.Project = nil
			if p != nil {
				it.Project = &struct{ ID string }{p.(string)}
			}
		}
		it.UpdatedAt = w.now.Format(time.RFC3339)
		answer(map[string]any{"issueUpdate": map[string]any{"success": true, "issue": it}})
	case "SyncProjects":
		filter := req.Variables["filter"].(map[string]any)
		out := []*syncProject{}
		if ids, ok := filter["id"].(map[string]any); ok {
			for _, id := range ids["in"].([]any) {
				if p := w.projects[id.(string)]; p != nil {
					out = append(out, p)
				}
			}
		} else {
			for _, p := range w.projects {
				out = append(out, p)
			}
		}
		answer(map[string]any{"organization": map[string]any{"id": w.org}, "projects": map[string]any{"nodes": out}})
	case "ProjectCreate":
		id := input["id"].(string)
		if w.projects[id] != nil {
			fail(http.StatusOK, "INVALID_INPUT", "id already used")
			return
		}
		p := &syncProject{ID: id, Name: input["name"].(string)}
		for _, team := range input["teamIds"].([]any) {
			p.Teams.Nodes = append(p.Teams.Nodes, named{ID: team.(string)})
		}
		w.projects[id] = p
		answer(map[string]any{"projectCreate": map[string]any{"success": true, "project": map[string]any{"id": id, "name": p.Name}}})
	case "ProjectUpdate":
		p := w.projects[req.Variables["id"].(string)]
		p.Name = input["name"].(string)
		answer(map[string]any{"projectUpdate": map[string]any{"success": true, "project": map[string]any{"id": p.ID, "name": p.Name}}})
	case "SyncAttach":
		w.attached[input["issueId"].(string)] = input["url"].(string)
		answer(map[string]any{"attachmentCreate": map[string]any{"success": true}})
	default:
		fail(http.StatusOK, "INPUT_ERROR", "unexpected operation "+op)
	}
}

func (w *syncWorld) serveHub(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	fail := func(status int, code string) {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(status)
		_ = json.NewEncoder(rw).Encode(map[string]string{"code": code, "error": "synthetic"})
	}
	if w.hubDown || r.Header.Get("Authorization") != "Bearer synthetic-token" {
		fail(http.StatusServiceUnavailable, "unavailable")
		return
	}
	var body map[string]any
	if r.Method != http.MethodGet {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.hubWrites = append(w.hubWrites, r.Method+" "+r.URL.Path)
		w.hubBodies = append(w.hubBodies, body)
	} else {
		w.hubReads = append(w.hubReads, r.Method+" "+r.URL.Path)
	}
	answer := func(v any) {
		if r.Method != http.MethodGet && (w.hubLose || w.hubLoseAt != "" && strings.Contains(r.URL.Path, w.hubLoseAt)) {
			w.hubLose = false
			rw.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(rw).Encode(v)
	}
	revisionOf := func(id string) float64 {
		if v, ok := w.todos[id]["state_revision"].(float64); ok {
			return v
		}
		return 0
	}
	item := func(id string) map[string]any {
		row := w.todos[id]
		out := map[string]any{}
		for k, v := range row {
			out[k] = v
		}
		out["id"] = id
		out["title"] = row["title"]
		out["created_at"] = row["created_at"]
		out["updated_at"] = row["updated_at"]
		if l := w.linked[id]; l != nil {
			out["linked_tasks"] = l
		}
		if h := row["handoffs"]; h != nil {
			out["handoffs"] = h
		}
		if w.versionless {
			delete(out, "state_revision")
		} else {
			out["state_revision"] = revisionOf(id)
		}
		return out
	}
	taskView := func(id string) map[string]any {
		out := item(id)
		out["phase"] = taskPhase(w.todos[id])
		if se, _ := w.todos[id]["start_error"].(string); se != "" {
			out["failed_start_superseded"] = false
		}
		if revisionOf(id) == 0 { // the task summary omits zero, the checklist does not
			delete(out, "state_revision")
		}
		return out
	}
	path := r.URL.Path
	const items = "/api/v1/modules/personal-todos/items"
	if w.noModule && strings.HasPrefix(path, "/api/v1/modules/personal-todos/") {
		http.NotFound(rw, r)
		return
	}
	if w.noModule && path == "/api/v1/todos/from-source" {
		path = "/api/v1/modules/personal-todos/from-source" // the core route of the same command
	}
	switch {
	case r.Method == http.MethodGet && path == "/api/v1/tasks":
		if w.oldTasks {
			http.NotFound(rw, r) // the net/http fallback shape: no JSON object
			return
		}
		if w.tasksFail != 0 {
			fail(w.tasksFail, "synthetic")
			return
		}
		untoldTask := false
		for id, row := range w.todos {
			if w.untold[id] && (w.noModule || w.isTaskRow(row)) {
				untoldTask = true
			}
		}
		if untoldTask {
			fail(http.StatusServiceUnavailable, "todo_not_told_yet")
			return
		}
		filter := r.URL.Query().Get("filter")
		limit := 200
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 200 {
				limit = n
			}
		}
		offset := 0
		if c := r.URL.Query().Get("cursor"); c != "" {
			if n, err := strconv.Atoi(c); err == nil && n >= 0 {
				offset = n
			}
		}
		matched := []map[string]any{}
		for id, row := range w.todos {
			if !w.noModule && !w.isTaskRow(row) {
				continue
			}
			phase := taskPhase(row)
			closed := phase == "done" || phase == "cancelled"
			if filter == "active" && closed || filter == "closed" && !closed {
				continue
			}
			view := taskView(id)
			delete(view, "notes") // only the detail has them
			matched = append(matched, view)
		}
		slices.SortFunc(matched, func(a, b map[string]any) int {
			ta, _ := a["updated_at"].(string)
			tb, _ := b["updated_at"].(string)
			if ta != tb {
				if ta > tb {
					return -1
				}
				return 1
			}
			return strings.Compare(a["id"].(string), b["id"].(string))
		})
		next := ""
		end := min(offset+limit, len(matched))
		page := matched[offset:end]
		if end < len(matched) {
			next = strconv.Itoa(end)
		}
		answer(map[string]any{"tasks": page, "counts": map[string]int{"open": 0, "closed": 0}, "next_cursor": next})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/tasks/"):
		id := strings.TrimPrefix(path, "/api/v1/tasks/")
		row := w.todos[id]
		if w.untold[id] {
			fail(http.StatusServiceUnavailable, "todo_not_told_yet")
		} else if row != nil && (w.noModule || w.isTaskRow(row)) {
			answer(map[string]any{"task": taskView(id)})
		} else {
			fail(http.StatusNotFound, "task_not_found")
		}
	case w.noLedger && strings.HasPrefix(path, "/api/v1/todos"):
		http.NotFound(rw, r)
	case r.Method == http.MethodGet && path == "/api/v1/todos":
		rows := []any{}
		for id, row := range w.todos {
			if !w.untold[id] {
				rows = append(rows, row)
			}
		}
		answer(map[string]any{"todos": rows, "partial": len(w.untold) > 0})
	case r.Method == http.MethodGet && path == items:
		if w.personalFail != 0 {
			fail(w.personalFail, "synthetic")
			return
		}
		for id, row := range w.todos {
			if w.untold[id] && row["item_type"] == "personal" {
				fail(http.StatusServiceUnavailable, "todo_not_told_yet")
				return
			}
		}
		rows := []any{}
		for id, row := range w.todos {
			if row["item_type"] == "personal" && !w.untold[id] {
				rows = append(rows, item(id))
			}
		}
		answer(map[string]any{"items": rows})
	case strings.HasPrefix(path, "/api/v1/assistant/") && w.noLeaders:
		fail(http.StatusForbidden, "permission_denied")
	case r.Method == http.MethodGet && path == "/api/v1/assistant/leaders":
		rows := []any{}
		for _, d := range w.directions {
			rows = append(rows, d)
		}
		answer(map[string]any{"leaders": rows})
	case r.Method == http.MethodPost && path == "/api/v1/assistant/directions":
		d := &fakeDirection{ID: fmt.Sprintf("dir_new%d", len(w.directions)), Name: body["name"].(string), Project: body["project"].(string), External: true}
		w.directions[d.ID] = d
		answer(map[string]any{"leader": d})
	case r.Method == http.MethodPatch && (strings.HasPrefix(path, "/api/v1/todos/") || strings.HasPrefix(path, "/api/v1/tasks/")):
		id := path[strings.LastIndex(path, "/")+1:]
		row := w.todos[id]
		if row == nil {
			fail(http.StatusNotFound, "task_not_found")
			return
		}
		if _, moves := body["direction_id"]; moves && w.noMove {
			fail(http.StatusBadRequest, "invalid_request")
			return
		}
		if v, _ := row["state_revision"].(float64); body["expected_version"] != v {
			fail(http.StatusConflict, "version_conflict")
			return
		}
		for _, k := range []string{"direction_id", "item_type", "title"} {
			if v, ok := body[k]; ok {
				row[k] = v
			}
		}
		if done, ok := body["done"].(bool); ok {
			row["done_at"] = nil
			if done {
				row["done_at"] = w.now.Format(time.RFC3339)
			}
		}
		v, _ := row["state_revision"].(float64)
		row["state_revision"] = v + 1
		if kind, ok := body["item_type"]; ok {
			row["stored_type"] = kind // the lists show a derived type where none is stored
		}
		answer(map[string]any{"todo": row, "task": row})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/todos/"):
		id := strings.TrimPrefix(path, "/api/v1/todos/")
		if w.untold[id] {
			fail(http.StatusServiceUnavailable, "todo_not_told_yet")
		} else if row := w.todos[id]; row != nil {
			answer(map[string]any{"todo": row})
		} else {
			fail(http.StatusNotFound, "todo_not_found")
		}
	case r.Method == http.MethodPost && path == "/api/v1/modules/personal-todos/from-source":
		key := body["source_key"].(string)
		id, had := w.sources[key]
		if had && w.todos[id] == nil {
			fail(http.StatusGone, "todo_deleted")
			return
		}
		if !had {
			id = fmt.Sprintf("todo_from_%d", len(w.sources)+1)
			w.sources[key] = id
			at := w.now.Format(time.RFC3339)
			w.todos[id] = map[string]any{"id": id, "title": body["title"], "notes": body["notes"], "created_at": at, "updated_at": at, "item_type": "personal", "state_revision": 0.0}
		}
		answer(map[string]any{"todo_id": id, "created": !had})
	case r.Method == http.MethodPatch && strings.HasPrefix(path, items+"/"):
		id := strings.TrimPrefix(path, items+"/")
		row := w.todos[id]
		if row == nil || row["item_type"] != "personal" {
			fail(http.StatusNotFound, "personal_todo_not_found")
			return
		}
		if title, ok := body["title"]; ok {
			row["title"] = title
		}
		if done, ok := body["done"].(bool); ok {
			row["done_at"] = nil
			if done {
				row["done_at"] = w.now.Format(time.RFC3339)
			}
		}
		answer(map[string]any{"item": item(id)})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/decisions"):
		w.outcomes[strings.Split(path, "/")[4]] = body["choice"].(string)
		answer(map[string]any{"decision": map[string]any{"id": "dec_1"}, "inserted": true})
	default:
		fail(http.StatusForbidden, "permission_denied")
	}
}

// taskPhase mirrors the Core list projection the extension reads status from.
func taskPhase(row map[string]any) string {
	if row["cancelled_at"] != nil || row["done_by"] == "cancelled" {
		return "cancelled"
	}
	if row["done_at"] != nil {
		if se, _ := row["start_error"].(string); se != "" {
			return "idle"
		}
		return "done"
	}
	return "idle"
}
