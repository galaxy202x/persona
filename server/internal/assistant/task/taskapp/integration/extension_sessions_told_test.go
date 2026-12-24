package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// listeningHub is an apartHub that takes the lists of sessions the manager tells it, whole or as patches, as the hub does.
type listeningHub struct {
	apartHub
	heard *heardLists
}

type heardLists struct {
	sync.Mutex
	rows      map[string]string                  // the title of the to-do each session is on, by to-do
	completed map[string]string                  // the title of each session's completed_todo, by to-do
	named     map[string]map[wireids.TodoID]bool // by computer: the to-dos extensions may be told of
	taken     map[wireids.TodoID]int             // how many times each was taken back
	kept      map[wireids.TodoID]bool            // the ones the test put out of the extensions' sight
	mistakes  []string                           // what was named although it is kept
	cards     []assistantwire.FleetInteraction
}

func (h listeningHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.apartHub.Hello(ctx)
	hello.SessionsPatch, hello.TodosTold = true, true
	return hello, err
}

func (h listeningHub) Tell(event string, params any) error {
	if card, ok := params.(assistantwire.FleetInteraction); ok {
		h.heard.Lock()
		h.heard.cards = append(h.heard.cards, card)
		h.heard.Unlock()
	}
	raw, ok := params.(rpc.Marshaled)
	if !ok {
		return h.apartHub.Tell(event, params)
	}
	var machine wireids.MachineID
	var rows []json.RawMessage
	var told *[]wireids.TodoID
	switch event {
	case assistantwire.EventFleetSessions:
		var list struct {
			MachineID wireids.MachineID `json:"machine_id"`
			Sessions  []json.RawMessage `json:"sessions"`
			TodosTold []wireids.TodoID  `json:"todos_told"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			return err
		}
		machine, rows, told = list.MachineID, list.Sessions, &list.TodosTold
	case assistantwire.EventFleetSessionsPatch:
		var patch assistantwire.FleetSessionsPatch
		if err := json.Unmarshal(raw, &patch); err != nil {
			return err
		}
		machine, told = patch.MachineID, patch.TodosTold
		for _, row := range patch.Rows {
			rows = append(rows, json.RawMessage(row))
		}
	default:
		return nil
	}
	l := h.heard
	l.Lock()
	defer l.Unlock()
	for _, row := range rows {
		var s proto.Session
		if err := json.Unmarshal(row, &s); err != nil {
			return err
		}
		if s.Todo != nil {
			l.rows[s.Todo.ID] = s.Todo.Title
		}
		if ct := s.CompletedTodo(); ct != nil {
			if l.completed == nil {
				l.completed = map[string]string{}
			}
			l.completed[ct.ID] = ct.Title
		}
	}
	if told == nil {
		return nil
	}
	now := map[wireids.TodoID]bool{}
	for _, id := range *told {
		if now[id] = true; l.kept[id] {
			l.mistakes = append(l.mistakes, fmt.Sprintf("%s named %s", event, id))
		}
	}
	for id := range l.named[string(machine)] {
		if !now[id] {
			l.taken[id]++
		}
	}
	l.named[string(machine)] = now
	return nil
}

// newToldManager is a manager whose to-dos seed puts into its database first, with a hub that takes its lists.
func newToldManager(t *testing.T, seed func(database *db.DB)) (*assistant.Service, listeningHub) {
	t.Helper()
	database := openIsolatedManagerDB(t)
	store := repositorystore.New(database)
	mustSeedSetting(t, store.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": apartChat, "done_delay_ms": 1, "tasks_kernel": true, "covered_by_task": true}))
	if seed != nil {
		seed(database)
	}
	heard := &heardLists{rows: map[string]string{}, named: map[string]map[wireids.TodoID]bool{}, taken: map[wireids.TodoID]int{}, kept: map[wireids.TodoID]bool{}}
	hub := listeningHub{apartHub{&reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, "")}, &apartEvents{}}, heard}
	hub.setSessions("server", proto.Session{SessionID: apartChat, MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	svc := newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {},
		Devices: apartDevices{&settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}, hub.apartHub}})
	t.Cleanup(svc.Close)
	return svc, hub
}

// names reports whether extensions may be told of to-do id on computer box now.
func (l *heardLists) names(id string) bool {
	l.Lock()
	defer l.Unlock()
	return l.named["box"][wireids.TodoID(id)]
}

// The manager tells the hub, with the sessions, which of their to-dos extensions may be told of: each once it is judged, none
// that goes into a space kept from extensions from then on, and none taken back for a change that says nothing against it.
func TestTheHubIsToldWhichTodosOfSessionsExtensionsMayBeToldOf(t *testing.T) {
	svc, hub := newToldManager(t, nil)
	heard, names := hub.heard, hub.heard.names
	owner := func(what, method, path string, body any) {
		t.Helper()
		if code, raw := resumeHTTPJSON(t, svc, method, path, body); code != http.StatusOK {
			t.Fatalf("%s: %s %s: %d %s", what, method, path, code, raw)
		}
	}
	titled := func(id, title string) bool {
		heard.Lock()
		defer heard.Unlock()
		return heard.rows[id] == title
	}
	first, _ := startPlannedReopenTask(t, svc, "Count the chairs", map[string]bool{})
	second, _ := startPlannedReopenTask(t, svc, "Count the tables", map[string]bool{first: true})
	waitUntil(t, "both may be told of", func() bool { return names(first) && names(second) })
	// Changes that say nothing against a to-do: its title, its notes, a line about it in the main conversation.
	owner("a new title", http.MethodPatch, "/api/v1/todos/"+first, map[string]any{"title": "Count all the chairs", "notes": "Twice"})
	waitUntil(t, "the new title on its session", func() bool { return titled(first, "Count all the chairs") })
	if out, err := runToolJSON(t, svc, apartChat, "task_review", map[string]any{"todo_id": second, "verdict": "parked", "until": "2h",
		"waiting_on": "external_event", "reason": "The room is locked until noon.", "evidence": map[string]any{"kind": "external_event", "next_actor": "external", "target": "the room",
			"wake": "the room opens", "url": "https://example.com/rooms/1"}}); err != nil {
		t.Fatalf("a line about the other: %v %s", err, out)
	}

	// A run of the first in the private space.
	hub.resumeFakeHub.mu.Lock()
	hub.resumeFakeHub.sessions["box"] = append(hub.resumeFakeHub.sessions["box"], proto.Session{SessionID: "private", MachineID: "box",
		Cwd: identity.HealthDir("/example/home"), Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude"})
	hub.resumeFakeHub.mu.Unlock()
	owner("a run in the private space", http.MethodPut, "/api/v1/todos/"+first+"/agents/box/private", map[string]any{})
	waitUntil(t, "the first is taken back", func() bool { return !names(first) })
	heard.Lock()
	heard.kept[wireids.TodoID(first)] = true // from here on it is never named
	heard.Unlock()
	owner("its title once more", http.MethodPatch, "/api/v1/todos/"+first, map[string]any{"title": "Count no chairs"})
	waitUntil(t, "a list after it was taken back", func() bool { return titled(first, "Count no chairs") })
	owner("the other renamed", http.MethodPatch, "/api/v1/todos/"+second, map[string]any{"title": "Count some tables"})
	waitUntil(t, "a change of the other", func() bool { return titled(second, "Count some tables") && names(second) })

	heard.Lock()
	defer heard.Unlock()
	if len(heard.mistakes) > 0 {
		t.Errorf("a to-do kept from extensions: %v", heard.mistakes)
	}
	if n := heard.taken[wireids.TodoID(second)]; n != 0 {
		t.Errorf("a to-do nothing speaks against was taken back %d times", n)
	}
	if n := heard.taken[wireids.TodoID(first)]; n != 1 {
		t.Errorf("the first was taken back %d times, want once", n)
	}
}

// A space that keeps nothing from extensions says nothing against a to-do whose agent ran in it, and neither does an edit of another
// space. When it keeps its to-dos from them from then on, the to-do is taken back.
func TestATodoGoesByWhatItsSpaceKeepsFromExtensions(t *testing.T) {
	const work, garden, cellar = "todo_told_work", "garden", "cellar"
	dir := path.Join("/home/u/.persona", identity.TracksDirName(assistantwire.AssistantID), garden)
	if identity.SpaceAt(dir) != garden {
		t.Fatalf("%s is in no space", dir)
	}
	svc, hub := newToldManager(t, func(database *db.DB) {
		for _, slug := range []string{garden, cellar} {
			mustSeedSetting(t, database.InsertTrack(t.Context(), db.Track{Slug: slug, Title: slug, Kind: "orchestration", Template: "space"}))
		}
		at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
		mustSeedSetting(t, database.CreateTodo(t.Context(), db.TodoRow{ID: work, Title: work, CreatedAt: at, UpdatedAt: at, ItemType: db.ItemTypeTask}))
		_, err := database.LinkTodoAgent(t.Context(), work, "box", "worker", "Run", dir, "claude", "", at)
		mustSeedSetting(t, err)
	})
	hub.setSessions("box", proto.Session{SessionID: "worker", MachineID: "box", Cwd: "/code/app", Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude"})
	edit := func(slug string, change map[string]any) {
		t.Helper()
		_, raw := resumeHTTPJSON(t, svc, http.MethodGet, "/api/v1/assistant/tracks", nil)
		var now struct {
			Tracks []struct {
				Slug     string `json:"slug"`
				Revision int64  `json:"revision"`
			} `json:"tracks"`
		}
		if err := json.Unmarshal(raw, &now); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		for _, track := range now.Tracks {
			if track.Slug == slug {
				change["revision"] = track.Revision
			}
		}
		if code, raw := resumeHTTPJSON(t, svc, http.MethodPut, "/api/v1/assistant/tracks/"+slug, change); code != http.StatusOK {
			t.Fatalf("an edit of %s: %d %s", slug, code, raw)
		}
	}
	if code, raw := resumeHTTPJSON(t, svc, http.MethodPatch, "/api/v1/todos/"+work, map[string]any{"notes": "Twice"}); code != http.StatusOK {
		t.Fatalf("its notes: %d %s", code, raw)
	}
	waitUntil(t, "it may be told of", func() bool { return hub.heard.names(work) })
	edit(cellar, map[string]any{"title": "Wine"})
	edit(garden, map[string]any{"title": "Roses"})
	edit(cellar, map[string]any{"default_categories": []string{"health"}})
	edit(garden, map[string]any{"default_categories": []string{"health"}})
	waitUntil(t, "it is taken back", func() bool { return !hub.heard.names(work) })
	hub.heard.Lock()
	defer hub.heard.Unlock()
	if n := hub.heard.taken[work]; n != 1 {
		t.Errorf("it was taken back %d times, want once", n)
	}
}

// A to-do is hidden with the agent that follows it up, wherever that one ran for any to-do: when it is put on one in a space kept
// from extensions, the to-do it follows up is taken back though nothing of its own changed.
func TestATodoIsTakenBackWithTheAgentThatFollowsItUp(t *testing.T) {
	const work, lead, other = "todo_told_work", "todo_told_lead", "todo_told_other"
	svc, hub := newToldManager(t, func(database *db.DB) {
		at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
		for id, session := range map[string]string{work: "worker", lead: "leader", other: ""} {
			mustSeedSetting(t, database.CreateTodo(t.Context(), db.TodoRow{ID: id, Title: id, CreatedAt: at, UpdatedAt: at, ItemType: db.ItemTypeTask}))
			if session != "" {
				_, err := database.LinkTodoAgent(t.Context(), id, "box", session, "Run", "/code/app", "claude", "", at)
				mustSeedSetting(t, err)
			}
		}
		mustSeedSetting(t, database.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{TodoID: work, Supervisor: "box/leader", State: "working", Reviews: json.RawMessage(`[]`), UpdatedAt: at}))
	})
	row := func(id, cwd string) proto.Session {
		s := proto.Session{SessionID: id, MachineID: "box", Cwd: cwd, Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude"}
		if id == "worker" {
			s.SetCreationID(work)
		}
		return s
	}
	hub.setSessions("box", row("worker", "/code/app"), row("leader", "/code/app"))
	owner := func(what, method, path string, body any) {
		t.Helper()
		if code, raw := resumeHTTPJSON(t, svc, method, path, body); code != http.StatusOK {
			t.Fatalf("%s: %d %s", what, code, raw)
		}
	}
	for _, id := range []string{work, lead} { // a change of each: its session's row is told with it
		owner("the notes of "+id, http.MethodPatch, "/api/v1/todos/"+id, map[string]any{"notes": "Twice"})
	}
	waitUntil(t, "both may be told of", func() bool { return hub.heard.names(work) && hub.heard.names(lead) })
	// A card of a session that has no title is given its to-do's, and the hub is told that it is.
	if out, err := runToolOn(t, svc, "box", "leader", "ask_user", ownerAsk(lead)); err != nil {
		t.Fatalf("a card: %v %s", err, out)
	}
	var card assistantwire.FleetInteraction
	waitUntil(t, "the card", func() bool {
		hub.heard.Lock()
		defer hub.heard.Unlock()
		if n := len(hub.heard.cards); n > 0 {
			card = hub.heard.cards[n-1]
		}
		return card.Interaction.ID != ""
	})
	if card.Interaction.SessionTitle != lead || card.Titles != (proto.CardTitles{SessionTodo: lead, TaskTodo: card.Titles.TaskTodo}) {
		t.Errorf("the card's session title is %q, said to be %+v", card.Interaction.SessionTitle, card.Titles)
	}

	hub.setSessions("box", row("worker", "/code/app"), row("leader", identity.HealthDir("/example/home")))
	owner("the leader on another to-do, in the space", http.MethodPut, "/api/v1/todos/"+other+"/agents/box/leader", map[string]any{})
	waitUntil(t, "the one it follows up is taken back", func() bool { return !hub.heard.names(work) })
	hub.heard.Lock()
	if n := hub.heard.taken[work]; n != 1 {
		t.Errorf("it was taken back %d times, want once", n)
	}
	hub.heard.Unlock()

	// Its session, archived, is listed by the manager itself, and tells an extension of it neither there.
	owner("the worker archived", http.MethodPost, "/api/v1/sessions/box/worker/archive", map[string]any{})
	archived := func(role string) string {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/archived", nil)
		r.Header.Set(assistant.RoleHeader, role)
		w := httptest.NewRecorder()
		if svc.ServeHTTP(w, r); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"worker"`) {
			t.Fatalf("%s: the archived sessions: %d %s", role, w.Code, w.Body)
		}
		return w.Body.String()
	}
	if body := archived("full"); strings.Count(body, work) < 2 {
		t.Errorf("the owner reads no to-do on it: %s", body)
	}
	if body := archived("extension"); strings.Contains(body, work) || strings.Contains(body, "todo") {
		t.Errorf("an extension reads that it was on a to-do: %s", body)
	}
}

// FleetUp seeds durable todo links before publishing initial fleet.sessions, so an open or closed task's
// Session.todo / Session.completed_todo is present on the very first publication after restart/reconnect even
// before Resync runs.
func TestFleetUpSeedsTodoLinksBeforeFirstSessionListPublish(t *testing.T) {
	const openTodo, closedTodo = "todo_fleetup_open", "todo_fleetup_closed"
	now := time.Now().UTC().Truncate(time.Second)
	doneAt := now.Add(-10 * time.Minute)
	svc, hub := newToldManager(t, func(database *db.DB) {
		mustSeedSetting(t, database.CreateTodo(t.Context(), db.TodoRow{
			ID: openTodo, Title: "Open task", CreatedAt: now.Add(-time.Hour), UpdatedAt: now, ItemType: db.ItemTypeTask,
		}))
		_, err := database.LinkTodoAgent(t.Context(), openTodo, "box", "worker-open", "Open run", "/code/app", "claude", "", now.Add(-time.Hour))
		mustSeedSetting(t, err)
		mustSeedSetting(t, database.CreateTodo(t.Context(), db.TodoRow{
			ID: closedTodo, Title: "Closed task", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: doneAt, DoneAt: &doneAt, ItemType: db.ItemTypeTask,
		}))
		_, err = database.LinkTodoAgent(t.Context(), closedTodo, "box", "worker-closed", "Closed run", "/code/app", "claude", "", now.Add(-2*time.Hour))
		mustSeedSetting(t, err)
	})
	hub.setSessions("box",
		proto.Session{SessionID: "worker-open", MachineID: "box", Cwd: "/code/app", Status: proto.StatusWorking, State: proto.StateWorking, Agent: "claude"},
		proto.Session{SessionID: "worker-closed", MachineID: "box", Cwd: "/code/app", Status: proto.StatusDone, State: proto.StateIdle, Agent: "claude"},
	)

	// Run FleetUp directly (before Resync) as afterHelloStageB does on startup/reconnect.
	svc.FleetUp(t.Context())

	hub.heard.Lock()
	gotOpen := hub.heard.rows[openTodo]
	gotClosed := hub.heard.completed[closedTodo]
	hub.heard.Unlock()
	if gotOpen != "Open task" {
		t.Fatalf("first FleetUp fleet.sessions open todo link = %q, want %q", gotOpen, "Open task")
	}
	if gotClosed != "Closed task" {
		t.Fatalf("first FleetUp fleet.sessions completed_todo link = %q, want %q", gotClosed, "Closed task")
	}
}
