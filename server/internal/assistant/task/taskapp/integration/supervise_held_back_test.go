package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// passStore tells of the end of each pass of the supervision watch, whose last step this write is, with the tasks that
// somebody attends to.
type passStore struct {
	*repositorystore.Store
	attended chan []string
}

func (p passStore) ReconcileMatters(ctx context.Context, seen, live []string, complete bool, now time.Time, hasMain bool) ([]db.MatterTransition, error) {
	out, err := p.Store.ReconcileMatters(ctx, seen, live, complete, now, hasMain)
	select {
	case p.attended <- slices.Clone(live):
	default:
	}
	return out, err
}

// watchedTasks are open tasks the watch has something to tell of, stalled ones and ones past their estimate. A manager
// that starts makes one pass over them.
type watchedTasks struct {
	hub   *stopGateHub
	store passStore
}

var toldOfTask = regexp.MustCompile(`todo_(stalled|estimate_due)_\w+|signal=(\w+)`)

func newWatchedTasks(t *testing.T, names ...string) watchedTasks {
	t.Helper()
	ctx := t.Context()
	w := watchedTasks{hub: newStopGateHub(t), store: passStore{repositorystore.New(openIsolatedManagerDB(t)), make(chan []string, 1)}}
	if err := w.store.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "main0001"}); err != nil {
		t.Fatal(err)
	}
	var conversation []proto.Item // a message the supervisor is sent stands in its conversation at once, and is answered
	w.hub.onDeviceCall = func(_ context.Context, p assistant.DeviceCall) (bool, json.RawMessage, error) {
		if p.Method == assistantwire.DeviceAssistantSend || p.Method == assistantwire.DeviceSessionSendOnce {
			var message struct{ Text string }
			raw, err := json.Marshal(p.Params)
			if err != nil || json.Unmarshal(raw, &message) != nil {
				t.Errorf("unreadable message: %v %s", err, raw)
			}
			w.hub.hookMu.Lock()
			defer w.hub.hookMu.Unlock()
			turn := closedCodexItems(time.Now().UTC(), fmt.Sprint("told-", len(conversation)), "Looked into it.")
			turn[0].Text = message.Text
			conversation = append(conversation, turn...)
			w.hub.setItems("main0001", conversation...)
		}
		return false, nil, nil
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	var sessions []proto.Session
	for _, kind := range []string{"stalled", "estimate_due"} {
		for _, name := range names {
			// silent for hours, with time left; or at work past the half hour it was given
			id, started, heard, expect, source := "todo_"+kind+"_"+name, now.Add(-4*time.Hour), now.Add(-3*time.Hour), 24*60, ""
			if kind == "estimate_due" {
				started, heard, expect, source = now.Add(-40*time.Minute), now, 30, "override"
			}
			session := proto.Session{SessionID: "session_" + id, MachineID: "box", Agent: "claude", Cwd: "/code/app", StartedByPersona: true,
				Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: heard}
			if name != "left" { // its Agent is gone
				sessions = append(sessions, session)
			}
			brief, err := json.Marshal(map[string]any{"id": "brief_" + id, "created_at": started, "started_by": "owner", "goal": "The example works",
				"done_when": []string{"The example works"}, "expect_minutes": expect, "estimate_source": source})
			if err != nil {
				t.Fatal(err)
			}
			for _, write := range []func() error{
				func() error {
					return w.store.CreateTodo(ctx, db.TodoRow{ID: id, Title: "An example task", ItemType: db.ItemTypeTask, Origin: "main0001", CreatedAt: started, UpdatedAt: started})
				},
				func() error {
					_, err := w.store.LinkTodoAgent(ctx, id, "box", session.SessionID, "", session.Cwd, session.Agent, "", started)
					return err
				},
				func() error {
					return w.store.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: id, Supervisor: "main0001", DoneWhen: []string{"The example works"}, UpdatedAt: started})
				},
				func() error {
					_, err := w.store.CreateTaskBrief(ctx, db.TaskBriefRow{ID: "brief_" + id, Brief: brief, CreatedAt: started, UpdatedAt: started})
					return err
				},
				func() error {
					_, err := w.store.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{TodoID: id, BriefID: "brief_" + id, LinkedAt: started})
					return err
				},
			} {
				if err := write(); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	w.hub.setSessions("box", sessions...)
	return w
}

// change rewrites the supervision of name's two tasks, as a write of the manager's would.
func (w watchedTasks) change(t *testing.T, name string, change func(row *db.TodoSupervisionRow, session string)) {
	t.Helper()
	rows, err := w.store.ListTodoSupervision(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.TodoID != "todo_stalled_"+name && row.TodoID != "todo_estimate_due_"+name {
			continue
		}
		change(&row, "session_"+row.TodoID)
		if err := w.store.PutTodoSupervision(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
}

// pass is one pass of the watch by a manager that starts and, once done says so, stops again. It answers the tasks
// somebody attends to.
func (w watchedTasks) pass(t *testing.T, done func() bool) (attended []string) {
	t.Helper()
	select {
	case <-w.store.attended:
	default:
	}
	s := newStopGateService(t, w.hub, w.store, nil, nil)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { defer close(stopped); s.Run(ctx) }()
	defer func() { cancel(); <-stopped; s.Close() }()
	select {
	case attended = <-w.store.attended:
	case <-time.After(20 * time.Second):
		t.Fatal("no pass of the watch")
	}
	pollUntil(10*time.Second, done)
	return attended
}

// waiting are the tasks with a signal of their kind saved and not told yet.
func (w watchedTasks) waiting(t *testing.T) []string {
	t.Helper()
	var state struct {
		Pending map[string]struct{ Todo, Kind string } `json:"supervise_pending"`
	}
	if _, err := w.store.Setting(t.Context(), "assistant.relay", &state); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, g := range state.Pending {
		if m := toldOfTask.FindStringSubmatch(g.Todo); m != nil && m[1] == g.Kind {
			out = append(out, g.Todo)
		}
	}
	slices.Sort(out)
	return out
}

// told is how many times the supervisor was told of each task's signal of its kind.
func (w watchedTasks) told() map[string]int {
	w.hub.resumeFakeHub.mu.Lock()
	defer w.hub.resumeFakeHub.mu.Unlock()
	out := map[string]int{}
	for _, message := range w.hub.resumeFakeHub.sends {
		task, kind := "", ""
		text, _ := message["text"].(string)
		for _, m := range toldOfTask.FindAllStringSubmatch(text, -1) {
			if m[2] == "" {
				task, kind = m[0], m[1]
			} else if m[2] == kind {
				out[task]++
			}
		}
	}
	return out
}

// A routine signal of a task that waits is not raised at each pass only to be dropped: nothing is saved for it, and
// a wait-suppressed held-back signal does not mask an unattended task. The first pass after the wait raises it,
// whether a write ended the wait or time did. It is told once, like that of a task that never waited, and none is lost.
func TestARoutineSignalComesOnceItsTaskNoLongerWaits(t *testing.T) {
	w := newWatchedTasks(t, "going_on", "rework", "waits", "owner_spoke", "left")
	raw := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	spoke := func(ago time.Duration) func(*db.TodoSupervisionRow, string) {
		return func(row *db.TodoSupervisionRow, session string) {
			row.OwnerWork = raw([]any{map[string]any{"machine_id": "box", "session_id": session,
				"instruction": map[string]any{"at": time.Now().UTC().Add(-ago), "source": "app"}}})
		}
	}
	w.change(t, "rework", func(row *db.TodoSupervisionRow, _ string) {
		at := time.Now().UTC().Add(-time.Hour)
		row.State, row.Round, row.UpdatedAt = "rework", 1, at
		row.Reviews = raw([]any{map[string]any{"at": at, "verdict": "rework", "note": "The example does not work yet"}})
	})
	w.change(t, "waits", func(row *db.TodoSupervisionRow, _ string) {
		at := time.Now().UTC()
		row.Waits = raw(map[string]any{"work": at, "at": at, "interaction_id": "ask_example"})
	})
	w.change(t, "owner_spoke", spoke(0))
	w.change(t, "left", func(row *db.TodoSupervisionRow, _ string) { // waits since long ago, as its supervisor knows
		at := time.Now().UTC().Add(-2 * time.Hour)
		row.Waits = raw(map[string]any{"work": at, "at": at, "cardless_told_at": at})
	})

	restore := assistant.SetSuperviseTimings(time.Hour, time.Hour, time.Hour) // what is raised stays where it is saved
	t.Cleanup(func() { restore() })
	raised := []string{"todo_estimate_due_going_on", "todo_estimate_due_rework", "todo_stalled_going_on", "todo_stalled_rework"}
	for i := range 2 {
		attended := w.pass(t, func() bool { return true })
		if left := "todo_estimate_due_left"; slices.Contains(attended, left) { // wait-suppressed held-back signals must not mask an unattended task (#40004)
			t.Errorf("pass %d: %s was masked as attended by a wait-suppressed signal; attended are %q", i, left, attended)
		}
		if got := w.waiting(t); !slices.Equal(got, raised) {
			t.Errorf("pass %d saved %q, want the signals of the tasks that do not wait: %q", i, got, raised)
		}
	}

	w.change(t, "waits", func(row *db.TodoSupervisionRow, _ string) { row.Waits = nil })
	w.change(t, "owner_spoke", spoke(3*time.Minute)) // time passes
	restore()
	restore = assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	want := map[string]int{}
	for _, name := range []string{"going_on", "rework", "waits", "owner_spoke"} {
		want["todo_stalled_"+name], want["todo_estimate_due_"+name] = 1, 1
	}
	w.pass(t, func() bool { return len(w.told()) == len(want) && len(w.waiting(t)) == 0 })
	if got := w.told(); !maps.Equal(got, want) {
		t.Errorf("told %v, want each once: %v", got, want)
	}
}
