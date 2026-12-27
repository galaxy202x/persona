package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/leaderdown"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	rewoundChat = "main-conv"
	peerChat    = "peer-conv"
	refusedText = "the words the model refused"
)

// rewoundWorld is a supervising conversation and one that sends it messages, over the lives of several managers on one store.
type rewoundWorld struct {
	t     *testing.T
	st    *backlogStore
	hub   *backlogHub
	fails map[string]bool // the settings that cannot be read or written now
	links []db.TodoAgentRow
	off   string // the computer that does not answer
	left  string // what its sessions are listed as meanwhile, "" when nothing is listed
	part  string // the computer that answers with a part of its list
}

// failingHub is the hub while a computer does not answer. It lists what that one had before, as devices.Devices does.
type failingHub struct {
	*backlogHub
	off, left, part string
}

func (h failingHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	off := call.Device == h.off
	if off && (h.left == "" || call.Method != assistant.DeviceSessionsList) {
		return nil, errors.New("the computer does not answer")
	}
	raw, err := h.backlogHub.DeviceCall(ctx, call)
	if err != nil || call.Method != assistant.DeviceSessionsList || !off && call.Device != h.part {
		return raw, err
	}
	var list struct {
		Sessions   []proto.Session `json:"sessions"`
		Incomplete bool            `json:"incomplete"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	list.Incomplete = true
	for i := range list.Sessions {
		if off {
			list.Sessions[i].Status, list.Sessions[i].State = h.left, map[string]string{proto.StatusUnknown: proto.StateUnknown, proto.StatusOffline: proto.StateOffline}[h.left]
		}
	}
	return json.Marshal(list)
}

// failingStore is the store while the database does not answer for some settings.
type failingStore struct {
	*backlogStore
	fails map[string]bool
	links []db.TodoAgentRow
}

func (f failingStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return f.links, nil
}

var errNoAnswer = errors.New("the database does not answer")

func (f failingStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if f.fails[key] {
		return false, errNoAnswer
	}
	return f.backlogStore.Setting(ctx, key, out)
}

func (f failingStore) PutSetting(ctx context.Context, key string, v any) error {
	if f.fails[key] {
		return errNoAnswer
	}
	return f.backlogStore.PutSetting(ctx, key, v)
}

func (f failingStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	if f.fails[key] {
		return 0, false, errNoAnswer
	}
	return f.backlogStore.SettingWithRevision(ctx, key, out)
}

func (f failingStore) CompareSettingRevision(ctx context.Context, key string, rev int64, v any) (int64, bool, error) {
	if f.fails[key] {
		return 0, false, errNoAnswer
	}
	return f.backlogStore.CompareSettingRevision(ctx, key, rev, v)
}

func newRewoundWorld(t *testing.T, tasks map[string]string) *rewoundWorld {
	st := newBacklogStore(false)
	st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": rewoundChat, "auto_supervision_mode": "all", "timezone": "Asia/Tokyo"})
	at := time.Now().UTC()
	for id, state := range tasks {
		st.todos = append(st.todos, db.TodoRow{ID: id, Title: "Title of " + id, Origin: rewoundChat, CreatedAt: at, UpdatedAt: at})
		st.supervision = append(st.supervision, db.TodoSupervisionRow{TodoID: id, Supervisor: rewoundChat, SupervisorSource: "plan", State: state, UpdatedAt: at})
	}
	return &rewoundWorld{t: t, st: st, off: "none", hub: &backlogHub{transcript: map[string][]proto.Item{}, sessions: []proto.Session{
		{SessionID: rewoundChat, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main chat"},
		{SessionID: peerChat, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Peer"},
	}}}
}

// manager starts a manager, which knows the store alone.
func (w *rewoundWorld) manager() *assistant.Service {
	return assistant.New(assistant.Options{Hub: failingHub{w.hub, w.off, w.left, w.part}, Store: func() assistant.Store { return failingStore{w.st, w.fails, w.links} }})
}

// live is the life of a manager: its first look at everything, and the message that comes of it.
func (w *rewoundWorld) live() { w.liveThrough(func(*assistant.Service) {}) }

func (w *rewoundWorld) liveThrough(then func(*assistant.Service)) {
	w.liveFor(5, then)
}

// liveFor is a life of steps times five seconds, and what then does.
func (w *rewoundWorld) liveFor(steps int, then func(*assistant.Service)) {
	svc := w.manager()
	ctx, cancel := context.WithCancel(w.t.Context())
	done := make(chan struct{})
	go func() { defer close(done); svc.Run(ctx) }()
	w.wait(svc, steps)
	then(svc)
	cancel()
	<-done
	svc.Close()
}

// deliver puts a message into a conversation.
func (w *rewoundWorld) deliver(to, from, tool string, signals ...map[string]any) {
	w.t.Helper()
	raw := ""
	if len(signals) > 0 {
		raw = mustMarshalSignals(w.t, signals)
	}
	svc := w.manager()
	if _, err := svc.QueueWake(w.t.Context(), to, from, "Peer", tool, "", refusedText, time.Now().UTC(), raw); err != nil {
		w.t.Fatal(err)
	}
	w.idle(svc)
	svc.Close()
}

// raise leaves signals as raised and not told yet, which the next manager tells.
func (w *rewoundWorld) raise(signals ...map[string]any) {
	relay := map[string]json.RawMessage{}
	_ = json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay)
	pending := map[string]any{}
	for _, g := range signals {
		id := g["Todo"].(string) + "|" + g["Kind"].(string)
		if g["Kind"] == "report" {
			id += ":" + g["Report"].(string)
		} else if g["Kind"] == "leader_down" {
			id = leaderdown.ID("server", g["Session"].(string))
		} else if g["Kind"] == "direction_idle" {
			id = "direction_idle@" + g["Key"].(string)
		}
		pending[id] = g
	}
	relay["supervise_pending"], _ = json.Marshal(pending)
	w.st.seedSetting(relaySettingKey, relay)
}

func (w *rewoundWorld) idle(svc *assistant.Service) { w.wait(svc, 5) }

func (w *rewoundWorld) wait(svc *assistant.Service, steps int) {
	for range steps {
		svc.SessionsChanged(w.t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: w.hub.sessions})
		time.Sleep(5 * time.Second) // sleep-ok: advances only the synctest virtual clock
		synctest.Wait()
	}
}

// rewind takes everything out of a conversation and leaves what a rewind writes down before it reaches the computer.
func (w *rewoundWorld) rewind(conversation string) {
	w.hub.mu.Lock()
	items := w.hub.transcript[conversation]
	delete(w.hub.transcript, conversation)
	w.hub.mu.Unlock()
	var messages []map[string]any
	for _, it := range items {
		if src := prompts.ItemSource(it); src != nil {
			messages = append(messages, map[string]any{"id": prompts.RelayMessageID(it.Text), "from": src.ConversationID, "at": it.TS})
		}
	}
	w.st.seedSetting("assistant.rewinds", map[string]any{conversation: map[string]any{"machine": "server", "asked": time.Now().UTC().Add(-time.Minute), "messages": messages}})
}

// gather makes the signals that were told as new as they get, so that one raised again waits for others before it is told, and the watch
// looks at its task meanwhile.
func (w *rewoundWorld) gather() {
	now := time.Now().UTC()
	var anew func(v any)
	anew = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, x := range v {
				anew(x)
			}
		case map[string]any:
			if _, signal := v["Kind"]; signal {
				v["At"] = now
				return
			}
			for _, x := range v {
				anew(x)
			}
		}
	}
	found := false
	for _, key := range []string{"assistant.rewind_told", "assistant.rewind_told:" + rewoundChat} {
		var told any
		if json.Unmarshal(w.st.rawSetting(key), &told) == nil && told != nil {
			anew(told)
			w.st.seedSetting(key, told)
			found = true
		}
	}
	if !found {
		w.t.Fatal("nothing was noted as told")
	}
}

func (w *rewoundWorld) unsettled() string {
	var all map[string]json.RawMessage
	_ = json.Unmarshal(w.st.rawSetting("assistant.rewinds"), &all)
	return string(all[rewoundChat])
}

func (w *rewoundWorld) sentSince(n int) (texts []string) {
	for _, s := range w.hub.snapshotSends()[n:] {
		texts = append(texts, s.Text)
	}
	return texts
}

func signalOf(todo, kind, report string) map[string]any {
	now := time.Now().UTC()
	return map[string]any{"Todo": todo, "Kind": kind, "Key": now.Format(time.RFC3339Nano), "At": now, "Report": report,
		"Detail": refusedText, "Ask": refusedText, "Evidence": []string{refusedText}}
}

// What a rewound supervision message told is told once more while it stands, by the manager that starts afterwards: the title, the signal
// and the link, and never its words. What was dealt with since is left out, and nothing comes a third time, until that message is
// rewound as well.
func TestARewoundSupervisionMessageIsToldOnceMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, map[string]string{"todo_question": "", "todo_blocked": "", "todo_owner": "needs_user", "todo_notice": "",
			"todo_closed": "", "todo_answered": "", "todo_reviewed": "pending_review", "todo_handoff": "", "todo_stopped": "", "todo_result": "pending_review",
			"todo_covered": "", "todo_target": ""})
		started := time.Now().UTC()
		w.st.todos[slices.IndexFunc(w.st.todos, func(r db.TodoRow) bool { return r.ID == "todo_target" })].DoneAt = &started
		covered := signalOf("todo_covered", "covered_by_done", "")
		covered["covered_by_done"] = map[string]any{"target_id": "todo_target"}
		// One that is compared by its key alone, and two whose turn is on the ledger as told, one of them with a result that was delivered.
		handoff, stopped, result := signalOf("todo_handoff", "idle", ""), signalOf("todo_stopped", "idle", ""), signalOf("todo_result", "review", "")
		reviewed := signalOf("todo_reviewed", "review", "")
		reviewed["Key"] = taskapp.OrdinaryReviewKey(w.st.supervision[0].UpdatedAt) // as the watch raises it
		result["Key"] = reviewed["Key"]
		handoff["Handoff"] = true
		at := time.Now().UTC()
		turn := func(kind string, g map[string]any, deferred map[string]any) map[string]any {
			return map[string]any{"machine": "server", "session": "worker", "state": "done", "work": g["At"], "at": at,
				"judged": map[string]any{"at": at, "deferred": deferred}, "signal": map[string]any{"kind": kind, "key": g["Key"]}}
		}
		w.st.seedSetting("assistant.task_turns", map[string]any{"since": at, "turns": map[string]any{"todo_stopped": turn("idle", stopped, nil),
			"todo_result": turn("review", result, map[string]any{"result_id": "r1", "released": true, "outcome": "delivered", "parent": rewoundChat})}})
		question := signalOf("todo_question", "report", "question")
		w.raise(question, signalOf("todo_blocked", "report", "blocked"), signalOf("todo_owner", "undecidable", ""),
			signalOf("todo_notice", "started", ""), signalOf("todo_closed", "report", "question"), signalOf("todo_answered", "report", "question"),
			reviewed, handoff, stopped, result, covered)
		w.live()
		told := w.sentSince(0)
		if len(told) != 1 || !strings.Contains(told[0], refusedText) || !strings.Contains(told[0], "todo_closed") || !strings.Contains(told[0], "todo_reviewed") {
			t.Fatalf("told at first: %q", told)
		}
		if kept := string(w.st.rawSetting("assistant.rewind_told")); !strings.Contains(kept, "todo_question") || strings.Contains(kept, refusedText) {
			t.Fatalf("kept of it: %s", kept)
		}

		now := time.Now().UTC()
		for i := range w.st.todos {
			if w.st.todos[i].ID == "todo_closed" {
				w.st.todos[i].DoneAt = &now
			}
		}
		for i := range w.st.supervision {
			switch w.st.supervision[i].TodoID {
			case "todo_answered":
				w.st.supervision[i].FollowedUpAt = &now
			case "todo_reviewed":
				w.st.supervision[i].State = ""
			}
		}
		w.rewind(rewoundChat)
		w.live()
		again := w.sentSince(1)
		if len(again) != 1 || strings.Contains(again[0], refusedText) {
			t.Fatalf("told again: %q", again)
		}
		for id, want := range map[string]bool{"todo_question": true, "todo_blocked": true, "todo_owner": true, "todo_notice": true,
			"todo_handoff": true, "todo_stopped": true, "todo_result": true, "todo_covered": true, "todo_target": false, "todo_closed": false, "todo_answered": false, "todo_reviewed": false} {
			if strings.Contains(again[0], "Title of "+id) != want {
				t.Errorf("%s told again: %v, want %v\n%s", id, !want, want, again[0])
			}
		}
		if !strings.Contains(again[0], "signal=report") || !strings.Contains(again[0], "report=question") {
			t.Errorf("without the signal: %s", again[0])
		}
		if left := w.unsettled(); left != "" {
			t.Errorf("not settled: %s", left)
		}

		w.live()
		w.raise(question) // and the task's own watch says the same
		w.live()
		if more := w.sentSince(2); len(more) != 0 {
			t.Fatalf("told a third time: %q", more)
		}
		w.rewind(rewoundChat)
		w.live()
		if more := w.sentSince(2); len(more) != 1 || !strings.Contains(more[0], "Title of todo_question") {
			t.Fatalf("after another rewind: %q", more)
		}
	})
}

// A signal the task raised itself since is told by that alone, with its own words, whether it waits or was told by then. Only when that
// one is held back, because the message that is gone said the same, the rewound one is told.
func TestASignalRaisedAgainByItsTaskComesOnce(t *testing.T) {
	const next = "its next question"
	for name, words := range map[string]string{"it waits": next, "it was told": next, "it waits and says the same": refusedText} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newRewoundWorld(t, map[string]string{"todo_question": ""})
				first := signalOf("todo_question", "report", "question")
				first["Session"] = "agent-a"
				w.raise(first)
				w.live()
				newer := signalOf("todo_question", "report", "question")
				newer["Session"], newer["Detail"] = "agent-a", words
				if name != "it was told" {
					w.rewind(rewoundChat)
					w.raise(newer)
				} else {
					first := w.hub.transcript[rewoundChat]
					w.hub.transcript[rewoundChat] = nil
					w.raise(newer)
					w.live()
					second := w.hub.transcript[rewoundChat]
					w.hub.transcript[rewoundChat] = first
					w.rewind(rewoundChat)
					w.hub.transcript[rewoundChat] = second
				}
				w.live()
				w.live()
				since := w.sentSince(1)
				if len(since) != 1 || strings.Count(since[0], "signal=report") != 1 || strings.Contains(since[0], next) != (words == next) ||
					words != next && strings.Contains(since[0], refusedText) {
					t.Fatalf("told since: %q", since)
				}
			})
		})
	}
}

// The manager that told it raises it again as well, though it has it as told, and only once.
func TestARewoundSignalIsToldOnceMoreByTheSameManager(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, map[string]string{"todo_question": ""})
		w.raise(signalOf("todo_question", "report", "question"))
		w.liveThrough(func(svc *assistant.Service) {
			w.rewind(rewoundChat)
			w.idle(svc)
		})
		if told := w.sentSince(0); len(told) != 2 || strings.Contains(told[1], refusedText) || !strings.Contains(told[1], "Title of todo_question") {
			t.Fatalf("told: %q", told)
		}
	})
}

// The conversation that sent a message sees that it was rewound away with the next message it gets. It is not woken for that, and the
// message is not sent again.
func TestTheSenderOfARewoundMessageSeesIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, nil)
		w.deliver(rewoundChat, peerChat, "conversation_send")
		if sent := w.sentSince(0); len(sent) != 1 || !strings.Contains(sent[0], refusedText) {
			t.Fatalf("sent: %q", sent)
		}
		w.rewind(rewoundChat)
		w.live()
		if more := w.sentSince(1); len(more) != 0 {
			t.Fatalf("sent after the rewind: %q", more)
		}
		notices := func() (n int) {
			var relay struct {
				Later map[string][]struct{ Text string }
			}
			if err := json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay); err != nil {
				t.Fatal(err)
			}
			for _, m := range relay.Later[peerChat] {
				if strings.Contains(m.Text, "was rewound away there") && !strings.Contains(m.Text, refusedText) {
					n++
				}
			}
			return n
		}
		if notices() != 1 || w.unsettled() != "" {
			t.Fatalf("%d notices, not settled %q", notices(), w.unsettled())
		}
		w.live()
		if notices() != 1 {
			t.Fatalf("%d notices after a restart", notices())
		}
		w.deliver(peerChat, "another", "conversation_send")
		sends := w.hub.snapshotSends()
		if i := slices.IndexFunc(sends, func(s recordedSend) bool { return s.SessionID == peerChat }); len(sends) != 2 || i < 0 || !strings.Contains(sends[i].Text, "was rewound away there") {
			t.Fatalf("the sender's next message: %+v", sends)
		}
	})
}

// reviews gives a task its reviews.
func (w *rewoundWorld) reviews(todo string, reviews ...map[string]any) {
	for i := range w.st.supervision {
		if w.st.supervision[i].TodoID == todo {
			w.st.supervision[i].Reviews, _ = json.Marshal(reviews)
		}
	}
}

func (w *rewoundWorld) supervise(todo string, change func(*db.TodoSupervisionRow)) {
	for i := range w.st.supervision {
		if w.st.supervision[i].TodoID == todo {
			change(&w.st.supervision[i])
		}
	}
}

// about is how many messages since the nth name a task.
func (w *rewoundWorld) about(todo string, n int) (count int) {
	for _, text := range w.sentSince(n) {
		if strings.Contains(text, "Title of "+todo) {
			count++
		}
	}
	return count
}

// The watch looks at a task while its signal waits to be told once more, and raises what it sees. That brings no words back and loses
// nothing: the same signal, or a newer one that says the same, is told in short, and one that is news is told as it always is. Once what
// was told is not remembered any more, nobody knows whether a newer one is news, and it is told in short. So is one that is told in short
// and seen again by a manager that starts much later.
func TestTheWatchDoesNotReplaceARewoundSignal(t *testing.T) {
	observed := func(words string) map[string]any {
		return map[string]any{"verdict": "pending_review", "at": time.Now().UTC(),
			"watch_observation": map[string]any{"hit": true, "result": map[string]any{"exit_code": 1, "summary": words}}}
	}
	for name, c := range map[string]struct {
		state string
		later bool // the task began to wait anew while the signal waits
		short bool
		after time.Duration // the rewind comes, when what was told is not remembered any more
	}{
		"the same review":                    {"pending_review", false, true, 0},
		"the same undecidable, much later":   {"needs_user", false, true, 40 * time.Minute},
		"another review that says the same":  {"pending_review", true, true, 0},
		"another review, much later":         {"pending_review", true, true, 40 * time.Minute},
		"another time-out":                   {"timed_out", true, false, 0},
		"a parked task's summary of the day": {"parked", false, true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newRewoundWorld(t, map[string]string{"todo_task": c.state})
				if c.state == "parked" {
					at := time.Now().UTC().Add(-48 * time.Hour)
					w.reviews("todo_task", map[string]any{"verdict": "parked", "reason": refusedText, "waiting_on": "external_event", "until": at.Add(96 * time.Hour), "at": at,
						"automatic": map[string]any{"dependency": "dep-1", "first_at": at, "count": 2}})
				} else if c.state == "needs_user" {
					w.reviews("todo_task", map[string]any{"verdict": "needs_user", "reason": refusedText, "at": time.Now().UTC().Add(-20 * time.Minute)})
				} else {
					w.reviews("todo_task", observed(refusedText))
				}
				w.live()
				if first := w.sentSince(0); len(first) != 1 || c.state != "timed_out" && !strings.Contains(first[0], refusedText) {
					t.Fatalf("told at first: %q", first)
				}
				time.Sleep(c.after) // sleep-ok: advances only the synctest virtual clock
				w.rewind(rewoundChat)
				w.gather()
				w.liveFor(1, func(*assistant.Service) {}) // raised, and not told yet
				if c.later {
					w.supervise("todo_task", func(r *db.TodoSupervisionRow) { r.UpdatedAt = time.Now().UTC() })
				}
				w.liveFor(9, func(*assistant.Service) {})
				w.liveFor(9, func(*assistant.Service) {})
				again, kind := strings.Join(w.sentSince(1), "\n"), map[string]string{"pending_review": "review", "timed_out": "timed_out", "parked": "parked_summary", "needs_user": "undecidable"}[c.state]
				if strings.Count(again, "signal="+kind) != 1 || !strings.Contains(again, "Title of todo_task") {
					t.Fatalf("told since: %s", again)
				}
				if short := strings.Contains(again, "in a message that was rewound away"); short != c.short || short && strings.Contains(again, refusedText) {
					t.Fatalf("told in short: %v, want %v\n%s", short, c.short, again)
				}
				time.Sleep(40 * time.Minute) // sleep-ok: advances only the synctest virtual clock
				w.liveFor(9, func(*assistant.Service) {})
				if later := strings.Join(w.sentSince(1), "\n"); c.short && strings.Contains(later, refusedText) {
					t.Fatalf("the words are back after a while: %s", later)
				}
			})
		})
	}
}

// Each signal of a rewound message is settled for itself. One whose task has another supervisor by now is told once, there, though one
// beside it still waits, and not at all when that supervisor was told it since.
func TestARewoundSignalOfAnotherSupervisorComesOnce(t *testing.T) {
	const lead = "lead-conv"
	for _, told := range []bool{false, true} {
		t.Run(map[bool]string{false: "not told there", true: "told there since"}[told], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newRewoundWorld(t, map[string]string{"todo_moved": "", "todo_waits": ""})
				w.hub.sessions = append(w.hub.sessions, proto.Session{SessionID: lead, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Lead"})
				w.raise(signalOf("todo_moved", "report", "question"), signalOf("todo_waits", "report", "question"))
				w.live()
				w.supervise("todo_moved", func(r *db.TodoSupervisionRow) { r.Supervisor = lead })
				if told {
					w.raise(signalOf("todo_moved", "report", "question"))
					w.live()
				}
				n := len(w.sentSince(0))
				waits := signalOf("todo_waits", "report", "question")
				waits["NotBefore"] = time.Now().UTC().Add(10 * time.Minute)
				w.raise(waits)
				w.rewind(rewoundChat)
				w.live()
				w.live()
				if got, want := w.about("todo_moved", n), map[bool]int{false: 1, true: 0}[told]; got != want {
					t.Fatalf("told %d times, want %d: %q", got, want, w.sentSince(n))
				}
				if w.about("todo_waits", n) != 0 || w.unsettled() == "" {
					t.Fatalf("the one that waits is settled: %q", w.sentSince(n))
				}
			})
		})
	}
}

// A manager that ends right after it raised a signal, before it could write that down, does not have it told twice, also to another
// supervisor.
func TestAManagerThatEndsAfterItRaisedASignal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, map[string]string{"todo_task": ""})
		w.hub.sessions = append(w.hub.sessions, proto.Session{SessionID: "lead-conv", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Lead"})
		w.raise(signalOf("todo_task", "report", "question"))
		w.live()
		w.supervise("todo_task", func(r *db.TodoSupervisionRow) { r.Supervisor = "lead-conv" })
		w.rewind(rewoundChat)
		w.gather()
		read := w.st.rawSetting("assistant.rewinds")
		w.liveFor(1, func(*assistant.Service) {})
		if len(w.sentSince(1)) != 0 {
			t.Fatalf("told at once: %q", w.sentSince(1))
		}
		var all any
		if err := json.Unmarshal(read, &all); err != nil {
			t.Fatal(err)
		}
		w.st.seedSetting("assistant.rewinds", all) // as it was before
		w.live()
		w.live()
		w.live()
		if w.about("todo_task", 1) != 1 || w.unsettled() != "" {
			t.Fatalf("told: %q, not settled %q", w.sentSince(1), w.unsettled())
		}
	})
}

// What was dealt with since is not told again, whatever shows that: its supervisor followed up, or its Agent is at work again.
func TestARewoundSignalThatWasDealtWith(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, map[string]string{"todo_answered": "", "todo_open": "", "todo_works": "", "todo_stopped": ""})
		for _, id := range []string{"todo_works", "todo_stopped"} {
			w.agent(id, "agent of "+id, "overloaded")
		}
		w.raise(signalOf("todo_answered", "owner_cannot_answer", ""), signalOf("todo_open", "owner_cannot_answer", ""),
			signalOf("todo_works", "interrupted", ""), signalOf("todo_stopped", "interrupted", ""))
		w.live()
		now := time.Now().UTC()
		w.supervise("todo_answered", func(r *db.TodoSupervisionRow) { r.FollowedUpAt = &now })
		for i := range w.hub.sessions {
			if c := &w.hub.sessions[i]; c.SessionID == "agent of todo_works" {
				c.Status, c.State, c.UpdatedAt, c.TurnError = proto.StatusWorking, proto.StateWorking, now, ""
			}
		}
		w.rewind(rewoundChat)
		w.live()
		for id, want := range map[string]int{"todo_answered": 0, "todo_open": 1, "todo_works": 0, "todo_stopped": 1} {
			if w.about(id, 0) != 1+want {
				t.Errorf("%s is not told again %d times: %q", id, want, w.sentSince(0))
			}
		}
	})
}

// A direction that had another turn since, ended or was archived is not told of again. An error that cut that turn off changes nothing.
// Its leader is an Assistant conversation, whose turns leave no Work record.
func TestARewoundSignalOfADirection(t *testing.T) {
	for name, c := range map[string]struct {
		since func(w *rewoundWorld, lead *proto.Session, now time.Time)
		want  int
	}{
		"nothing since": {func(*rewoundWorld, *proto.Session, time.Time) {}, 1},
		"another turn":  {func(_ *rewoundWorld, lead *proto.Session, now time.Time) { lead.UpdatedAt = now }, 0},
		"a turn cut off": {func(_ *rewoundWorld, lead *proto.Session, now time.Time) {
			lead.UpdatedAt, lead.TurnError = now, "overloaded"
		}, 1},
		"its context is being compacted": {func(_ *rewoundWorld, lead *proto.Session, now time.Time) {
			lead.Status, lead.State, lead.UpdatedAt = proto.StatusWorking, proto.StateWorking, now
			lead.Compaction = &proto.Compaction{State: proto.CompactionRunning, StartedAt: now}
		}, 1},
		"its context was compacted just now": {func(_ *rewoundWorld, lead *proto.Session, now time.Time) {
			lead.Status, lead.State, lead.UpdatedAt = proto.StatusWorking, proto.StateWorking, now
			lead.Compaction = &proto.Compaction{State: proto.CompactionDone, StartedAt: now, FinishedAt: &now}
		}, 1},
		"it is archived": {func(w *rewoundWorld, _ *proto.Session, now time.Time) {
			w.st.seedSetting("assistant.archived", map[string]any{"lead": map[string]any{"machine_id": "server", "at": now, "by": "user"}})
		}, 0},
		"it ended": {func(w *rewoundWorld, _ *proto.Session, now time.Time) {
			w.st.seedSetting("assistant.directions", map[string]any{"lead": map[string]any{"by": "user", "at": now, "ended_at": now}})
		}, 0},
		"it still stands": {func(w *rewoundWorld, _ *proto.Session, now time.Time) {
			w.st.seedSetting("assistant.directions", map[string]any{"lead": map[string]any{"by": "user", "at": now}})
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newRewoundWorld(t, nil)
				start := time.Now().UTC()
				w.hub.sessions = append(w.hub.sessions, proto.Session{SessionID: "lead", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: start, Title: "Lead"})
				down, idle := signalOf("", "leader_down", ""), signalOf("", "direction_idle", "")
				down["To"], down["raised_by"], down["Machine"], down["Session"] = rewoundChat, "lead", "server", "lead"
				idle["To"], idle["raised_by"], idle["Key"] = rewoundChat, "lead", "lead@"+start.Format(time.RFC3339)
				w.raise(down, idle)
				w.live()
				c.since(w, &w.hub.sessions[2], time.Now().UTC())
				w.rewind(rewoundChat)
				w.live()
				for _, kind := range []string{"leader_down", "direction_idle"} {
					if n := strings.Count(strings.Join(w.sentSince(0), "\n"), "signal="+kind); n != 1+c.want {
						t.Errorf("%s is told %d times, want %d: %q", kind, n, 1+c.want, w.sentSince(0))
					}
				}
			})
		})
	}
}

// agent gives a task an Agent, which stopped; failed is the error that cut it off.
func (w *rewoundWorld) agent(todo, id, failed string) {
	at := time.Now().UTC()
	w.links = append(w.links, db.TodoAgentRow{TodoID: todo, MachineID: "server", SessionID: id, LinkedAt: at, Agent: "claude"})
	w.hub.sessions = append(w.hub.sessions, proto.Session{SessionID: id, MachineID: "server", Status: proto.StatusIdle, State: proto.StateIdle, TurnError: failed, UpdatedAt: at})
}

// A signal names the one of a task's Agents it is about. What another one does, or is told, settles nothing about it.
func TestARewoundSignalOfOneOfTwoAgents(t *testing.T) {
	for name, c := range map[string]struct {
		works    string
		wrote    bool // the supervisor wrote to the one that works
		reviewed bool // or reviewed the task before that
		want     int
	}{
		"the other one works":               {"agent-b", false, false, 1},
		"the other one works as it is told": {"agent-b", true, false, 1},
		"the task was reviewed":             {"agent-b", true, true, 0},
		"it works again":                    {"agent-a", false, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newRewoundWorld(t, map[string]string{"todo_task": ""})
				w.agent("todo_task", "agent-a", "overloaded")
				w.agent("todo_task", "agent-b", "")
				g := signalOf("todo_task", "interrupted", "")
				g["Machine"], g["Session"], g["Key"] = "server", "agent-a", "placeholder@turn-1"
				w.raise(g)
				w.live()
				if w.about("todo_task", 0) != 1 {
					t.Fatalf("told at first: %q", w.sentSince(0))
				}
				now := time.Now().UTC()
				for i := range w.hub.sessions {
					if s := &w.hub.sessions[i]; s.SessionID == c.works {
						s.Status, s.State, s.UpdatedAt, s.TurnError = proto.StatusWorking, proto.StateWorking, now, ""
					}
				}
				if c.reviewed {
					w.reviews("todo_task", map[string]any{"verdict": "rework", "at": now})
				}
				if c.wrote {
					w.supervise("todo_task", func(r *db.TodoSupervisionRow) { r.FollowedUpAt = &now })
				}
				w.rewind(rewoundChat)
				w.live()
				if n := w.about("todo_task", 1); n != c.want {
					t.Fatalf("told %d times, want %d: %q", n, c.want, w.sentSince(1))
				}
			})
		})
	}
}

// The task has a leader Agent by now that cannot be reached, and the signal goes to the conversation above that one. It is still a rewound
// one there: told in short while it stands, and not at all once it was dealt with.
func TestARewoundSignalOfALeaderNobodyReaches(t *testing.T) {
	for _, answered := range []bool{false, true} {
		t.Run(map[bool]string{false: "it stands", true: "answered since"}[answered], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newRewoundWorld(t, map[string]string{"todo_task": "", "todo_lead": ""})
				gone := time.Now().UTC()
				w.links = append(w.links, db.TodoAgentRow{TodoID: "todo_lead", MachineID: "server", SessionID: "leader", LinkedAt: gone, ReleasedAt: &gone, Agent: "claude", Source: "leader"})
				w.supervise("todo_task", func(r *db.TodoSupervisionRow) { r.SupervisorSource = "" }) // as a leader's worker has it
				w.raise(signalOf("todo_task", "report", "question"))
				w.live()
				w.supervise("todo_task", func(r *db.TodoSupervisionRow) {
					r.Supervisor = "server/leader"
					if now := time.Now().UTC(); answered {
						r.FollowedUpAt = &now
					}
				})
				w.rewind(rewoundChat)
				w.live()
				w.live()
				again := strings.Join(w.sentSince(1), "\n")
				if n, want := w.about("todo_task", 1), map[bool]int{false: 1, true: 0}[answered]; n != want || want == 1 && !strings.Contains(again, "in a message that was rewound away") {
					t.Fatalf("told %d times, want %d: %s", n, want, again)
				}
			})
		})
	}
}

// Two of a task's Agents were cut off one after the other, and both messages are rewound. That one of them works again settles its own.
func TestRewoundSignalsOfTwoAgents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, map[string]string{"todo_task": ""})
		for _, id := range []string{"agent-a", "agent-b"} {
			w.agent("todo_task", id, "overloaded")
			g := signalOf("todo_task", "interrupted", "")
			g["Machine"], g["Session"], g["Key"], g["Detail"] = "server", id, "placeholder@turn of "+id, refusedText+" by "+id
			w.raise(g)
			w.live()
		}
		if w.about("todo_task", 0) != 2 {
			t.Fatalf("told at first: %q", w.sentSince(0))
		}
		b := &w.hub.sessions[3]
		b.Status, b.State, b.UpdatedAt, b.TurnError = proto.StatusWorking, proto.StateWorking, time.Now().UTC(), ""
		w.rewind(rewoundChat)
		w.live()
		w.live()
		if n := w.about("todo_task", 2); n != 1 {
			t.Fatalf("told %d times, want once for the one that still stands: %q", n, w.sentSince(2))
		}
	})
}

// While the computer of the Agent a signal names does not answer, nobody knows what it did, and what the other Agent does says nothing about
// it: the signal is not raised, and is judged once that computer answers. When it never does, the rewind is given up like any other. When it
// goes off after the signal was raised, the signal is told once.
func TestARewoundSignalOfAnAgentWhoseComputerIsOff(t *testing.T) {
	for name, c := range map[string]struct {
		kind, report string
		first        string // the Agent that was linked first
		moved        bool   // the Agent worked while nobody could see it
		away         string // when its computer goes off, if it does not come back
		want         int
	}{
		"it was cut off":                      {"interrupted", "", "agent-b", false, "", 1},
		"it was cut off, linked first":        {"interrupted", "", "agent-a", false, "", 1},
		"it was cut off, and worked since":    {"interrupted", "", "agent-b", true, "", 0},
		"it asked, and another one is told":   {"report", "question", "agent-b", false, "", 1},
		"it asked, and moved after an answer": {"report", "question", "agent-b", true, "", 0},
		"it was cut off, and never answers":   {"interrupted", "", "agent-b", false, "before", 0},
		"it was cut off, and goes off later":  {"interrupted", "", "agent-b", false, "raised", 1},
		"it asked, and goes off later":        {"report", "question", "agent-b", false, "raised", 1},
	} {
		for left, listed := range map[string]string{"": "nothing", proto.StatusUnknown: "unknown", proto.StatusOffline: "offline"} {
			t.Run(name+"/listed "+listed, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					w := newRewoundWorld(t, map[string]string{"todo_task": ""})
					w.left = left
					w.agent("todo_task", "agent-a", "overloaded")
					w.agent("todo_task", "agent-b", "")
					w.links[0].MachineID, w.hub.sessions[2].MachineID = "laptop", "laptop"
					if c.first == "agent-b" {
						w.links[1].LinkedAt = w.links[0].LinkedAt.Add(-time.Minute)
					} else {
						w.links[1].LinkedAt = w.links[0].LinkedAt.Add(time.Minute)
					}
					g := signalOf("todo_task", c.kind, c.report)
					g["Machine"], g["Session"], g["Key"] = "laptop", "agent-a", "placeholder@turn-1"
					w.raise(g)
					w.live()
					if w.about("todo_task", 0) != 1 {
						t.Fatalf("told at first: %q", w.sentSince(0))
					}
					waiting := func() string {
						var relay struct {
							Pending map[string]json.RawMessage `json:"supervise_pending"`
						}
						_ = json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay)
						return strings.Join(slices.Collect(maps.Keys(relay.Pending)), " ")
					}
					if c.away == "raised" {
						w.rewind(rewoundChat)
						w.gather()
						w.liveFor(1, func(*assistant.Service) {})
						if waiting() == "" {
							t.Fatal("not raised")
						}
					}
					w.off = "laptop"
					now := time.Now().UTC()
					b := &w.hub.sessions[3]
					b.Status, b.State, b.UpdatedAt = proto.StatusWorking, proto.StateWorking, now
					if c.kind == "report" {
						w.supervise("todo_task", func(r *db.TodoSupervisionRow) { r.FollowedUpAt = &now })
					}
					if c.away == "raised" {
						w.liveFor(9, func(*assistant.Service) {})
					} else {
						w.rewind(rewoundChat)
						w.live()
						if n, raised := w.about("todo_task", 1), waiting(); n != 0 || raised != "" || w.unsettled() == "" {
							t.Fatalf("while its computer is off: told %d times, raised %q, still to settle %q", n, raised, w.unsettled())
						}
					}
					if c.away == "before" {
						time.Sleep(31 * 24 * time.Hour) // sleep-ok: advances only the synctest virtual clock
						w.live()
						if left := w.unsettled(); left != "" {
							t.Errorf("not given up: %s", left)
						}
					} else if c.away == "" {
						w.off = "none"
					}
					if a := &w.hub.sessions[2]; c.moved {
						a.UpdatedAt, a.TurnError = now.Add(time.Second), ""
					}
					w.live()
					w.live()
					if raised := waiting(); raised != "" {
						t.Errorf("still raised: %s", raised)
					}
					if n := strings.Count(strings.Join(w.sentSince(1), "\n"), "signal="+c.kind); n != c.want {
						t.Fatalf("told %d times at the end, want %d: %q", n, c.want, w.sentSince(1))
					}
				})
			})
		}
	}
}

// A computer that answers with a part of its list has answered for the sessions in it.
func TestARewoundSignalOfAnAgentWhoseComputerListsInPart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, map[string]string{"todo_task": ""})
		w.agent("todo_task", "agent-a", "overloaded")
		w.links[0].MachineID, w.hub.sessions[2].MachineID, w.part = "laptop", "laptop", "laptop"
		g := signalOf("todo_task", "interrupted", "")
		g["Machine"], g["Session"] = "laptop", "agent-a"
		w.raise(g)
		w.live()
		w.rewind(rewoundChat)
		w.live()
		if n := strings.Count(strings.Join(w.sentSince(1), "\n"), "signal=interrupted"); n != 1 || w.unsettled() != "" {
			t.Fatalf("told %d times, still to settle %q: %q", n, w.unsettled(), w.sentSince(1))
		}
	})
}

// One Agent's signal waits to be told once more, raised or in the queue, when another Agent of the task has one of the same kind. That one is
// told as it always is, with its words. It takes the place of the rewound one, as it takes that of any other. A newer one of the same Agent
// does too, and is told in short when it says the same. No slot has a name that an older manager would not give it.
func TestARewoundSignalBesideOneOfAnotherAgent(t *testing.T) {
	const next = "what the other one says"
	for name, c := range map[string]struct {
		queued bool
		from   string
		words  string
		short  int // told in short
		full   int // told with next
	}{
		"another one's, while it is raised":        {false, "agent-b", next, 0, 1},
		"another one's, while it is queued":        {true, "agent-b", next, 0, 1},
		"its own that says the same, while raised": {false, "agent-a", refusedText, 1, 0},
		"its own that is news, while it is raised": {false, "agent-a", next, 0, 1},
		"its own that says the same, while queued": {true, "agent-a", refusedText, 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newRewoundWorld(t, map[string]string{"todo_task": ""})
				w.agent("todo_task", "agent-a", "")
				w.agent("todo_task", "agent-b", "")
				hangs := func(id, at string, quiet time.Duration) { // the watch sees it at work, and nothing of it moved for so long
					s := &w.hub.sessions[map[string]int{"agent-a": 2, "agent-b": 3}[id]]
					s.Status, s.State, s.Activity, s.UpdatedAt = proto.StatusWorking, proto.StateWorking, at, time.Now().UTC().Add(-quiet)
				}
				hangs("agent-a", refusedText, 5*time.Hour)
				w.liveFor(9, func(*assistant.Service) {})
				if first := w.sentSince(0); len(first) != 1 || !strings.Contains(first[0], refusedText) {
					t.Fatalf("told at first: %q", first)
				}
				w.rewind(rewoundChat)
				w.gather()
				w.busy(c.queued)
				w.liveFor(map[bool]int{false: 1, true: 9}[c.queued], func(*assistant.Service) {})
				if !c.queued {
					w.pending("todo_task|stalled")
				}
				hangs(c.from, c.words, 4*time.Hour)
				w.liveFor(9, func(*assistant.Service) {})
				w.busy(false)
				w.liveFor(9, func(*assistant.Service) {})
				w.liveFor(9, func(*assistant.Service) {})
				again := strings.Join(w.sentSince(1), "\n")
				if short, full := strings.Count(again, "in a message that was rewound away"), strings.Count(again, next); short != c.short || full != c.full || strings.Contains(again, refusedText) {
					t.Fatalf("%d told in short, want %d; %d with their words, want %d: %s", short, c.short, full, c.full, again)
				}
			})
		})
	}
}

// A manager from before all this may take over while a rewound signal waits. It knows nothing of the additional fields, tells the signal
// once, and leaves nothing behind that the next one tells again.
func TestAnOlderManagerTellsAWaitingRewoundSignalOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, map[string]string{"todo_task": ""})
		w.agent("todo_task", "agent-a", "overloaded")
		g := signalOf("todo_task", "interrupted", "")
		g["Machine"], g["Session"] = "server", "agent-a"
		w.raise(g)
		w.live()
		w.rewind(rewoundChat)
		w.gather()
		w.liveFor(1, func(*assistant.Service) {}) // raised, and not told yet
		relay, pending := map[string]json.RawMessage{}, map[string]map[string]any{}
		if err := json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay); err != nil || json.Unmarshal(relay["supervise_pending"], &pending) != nil || len(pending) != 1 {
			t.Fatalf("raised: %v, %s", err, relay["supervise_pending"])
		}
		for _, g := range pending {
			maps.DeleteFunc(g, func(field string, _ any) bool { return strings.ToLower(field) == field }) // the fields from before have Go's names
			g["Detail"] = "what that manager says"
		}
		relay["supervise_pending"], _ = json.Marshal(pending)
		w.st.seedSetting(relaySettingKey, relay)
		for range 3 {
			w.live()
			time.Sleep(40 * time.Minute) // sleep-ok: advances only the synctest virtual clock
		}
		if n := strings.Count(strings.Join(w.sentSince(1), "\n"), "signal=interrupted"); n != 1 {
			t.Fatalf("told %d times, want once: %q", n, w.sentSince(1))
		}
	})
}

// busy has the supervising conversation in a turn, so that what it is told waits in its queue.
func (w *rewoundWorld) busy(in bool) {
	w.hub.sessions[0].Status, w.hub.sessions[0].State = proto.StatusIdle, proto.StateIdle
	if in {
		w.hub.sessions[0].Status, w.hub.sessions[0].State = proto.StatusWorking, proto.StateWorking
	}
}

// A review that says what the rewound one said, and takes its place or joins it on its way through the queue, does not bring the words
// back, and the task is told of once.
func TestANewerSignalOnItsWayThroughTheQueueBringsNoWordsBack(t *testing.T) {
	for _, name := range []string{"queued", "joins another message", "the rewound one is queued", "the rewound one comes back", "the rewound one comes back while it waits"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newRewoundWorld(t, map[string]string{"todo_task": "pending_review", "todo_other": ""})
				w.reviews("todo_task", map[string]any{"verdict": "pending_review", "at": time.Now().UTC(),
					"watch_observation": map[string]any{"hit": true, "result": map[string]any{"exit_code": 1, "summary": refusedText}}})
				w.live()
				if first := w.sentSince(0); len(first) != 1 || !strings.Contains(first[0], refusedText) {
					t.Fatalf("told at first: %q", first)
				}
				if name == "the rewound one is queued" {
					time.Sleep(40 * time.Minute) // sleep-ok: advances only the synctest virtual clock
				}
				w.rewind(rewoundChat)
				w.gather()
				w.liveFor(1, func(*assistant.Service) {}) // raised, and not told yet
				w.busy(true)
				switch name {
				case "joins another message":
					other := signalOf("todo_other", "report", "question")
					other["Detail"], other["Ask"], other["Evidence"] = "another question", "", nil
					w.queue(false, other)
				case "the rewound one is queued":
					w.liveFor(9, func(*assistant.Service) {})
				case "the rewound one comes back", "the rewound one comes back while it waits":
					w.queue(true, w.pending("todo_task|review"))
				}
				newer := time.Now().UTC()
				w.supervise("todo_task", func(r *db.TodoSupervisionRow) { r.UpdatedAt = newer })
				g, waits := signalOf("todo_task", "review", ""), name == "the rewound one comes back while it waits"
				g["Key"] = newer.Format(time.RFC3339Nano)
				if waits {
					g["NotBefore"] = newer.Add(20 * time.Second)
				}
				if waits || name == "the rewound one comes back" {
					w.raise(g)
					w.busy(waits)
				}
				w.liveFor(map[bool]int{false: 9, true: 2}[waits], func(svc *assistant.Service) {
					if waits {
						w.busy(false)
						w.wait(svc, 7)
					}
				})
				if kept := string(w.st.rawSetting(relaySettingKey)); strings.Contains(kept, refusedText) {
					t.Errorf("the words wait in the queue: %s", kept)
				}
				w.busy(false)
				w.liveFor(9, func(*assistant.Service) {})
				w.liveFor(9, func(*assistant.Service) {})
				n := 0
				for _, text := range w.sentSince(1) {
					n += strings.Count(text, "signal=review")
					if i := strings.Index(text, "Title of todo_task"); i >= 0 && (strings.Contains(text[i:], refusedText) || !strings.Contains(text, "in a message that was rewound away")) {
						t.Errorf("the words are back: %s", text)
					}
				}
				if n != 1 {
					t.Errorf("told %d times: %q", n, w.sentSince(1))
				}
			})
		})
	}
}

// What is news is told with its words, though it took the place of a rewound signal: also when it waits in the queue and
// comes back from it, and when its kind remembers each key apart, so that nothing is remembered of a new one.
func TestANewerSignalThatIsNewsKeepsItsWords(t *testing.T) {
	const next = "its next question"
	asked := func(url string, at time.Time) map[string]any {
		return map[string]any{"verdict": "parked", "reason": "waits", "waiting_on": "external_event", "until": at.Add(400 * time.Hour), "at": at,
			"evidence": map[string]any{"kind": "person_reply", "contact": map[string]any{"status": "sent", "sent_at": at.Add(-48 * time.Hour), "request": "asked", "url": url}}}
	}
	for _, name := range []string{"at once", "comes back from the queue", "each key apart"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				words, state := next, ""
				if name == "each key apart" {
					words, state = "https://example.com/issues/2", "parked"
				}
				w := newRewoundWorld(t, map[string]string{"todo_task": state})
				if name == "comes back from the queue" { // one that names how it got its supervisor counts as told once it is queued
					w.supervise("todo_task", func(r *db.TodoSupervisionRow) { r.SupervisorSource = "" })
				}
				first := signalOf("todo_task", "report", "question")
				if state == "parked" {
					w.reviews("todo_task", asked("https://example.com/issues/1", time.Now().UTC()))
				} else {
					w.raise(first)
				}
				w.live()
				if n := w.about("todo_task", 0); n != 1 {
					t.Fatalf("told at first %d times: %q", n, w.sentSince(0))
				}
				w.rewind(rewoundChat)
				if state == "parked" {
					w.gather()
					w.liveFor(1, func(*assistant.Service) {}) // raised, and not told yet
					w.reviews("todo_task", asked(words, time.Now().UTC()))
				} else {
					newer := signalOf("todo_task", "report", "question")
					newer["Detail"], newer["Ask"], newer["Evidence"] = next, "", nil
					newer["untold"], newer["PendingPredecessors"] = true, []any{first["Key"]} // it took the place of the rewound one
					w.raise(newer)
				}
				w.busy(name == "comes back from the queue")
				w.liveFor(9, func(*assistant.Service) {})
				if name == "comes back from the queue" {
					kept := string(w.st.rawSetting(relaySettingKey))
					var relay struct {
						Queue map[string][]struct{ Signals string } `json:"queue"`
					}
					var signals []map[string]any
					if err := json.Unmarshal([]byte(kept), &relay); err != nil || len(relay.Queue[rewoundChat]) != 1 ||
						json.Unmarshal([]byte(relay.Queue[rewoundChat][0].Signals), &signals) != nil || len(signals) != 1 || !strings.Contains(kept, next) {
						t.Fatalf("in the queue: %v, %s", err, kept)
					}
					w.queue(true, signals[0])
				}
				w.busy(false)
				w.liveFor(9, func(*assistant.Service) {})
				w.liveFor(9, func(*assistant.Service) {})
				again := strings.Join(w.sentSince(1), "\n")
				if strings.Count(again, words) != 1 || strings.Contains(again, "in a message that was rewound away") {
					t.Fatalf("told since: %s", again)
				}
			})
		})
	}
}

// So does a question that says the same, asked when what was told is not remembered any more and the rewound one is on its way in the queue.
func TestAQuestionAskedAgainBehindTheRewoundOneBringsNoWordsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, map[string]string{"todo_task": ""})
		w.raise(signalOf("todo_task", "report", "question"))
		w.live()
		time.Sleep(40 * time.Minute) // sleep-ok: advances only the synctest virtual clock
		w.rewind(rewoundChat)
		w.busy(true)
		w.live()
		if queued := string(w.st.rawSetting(relaySettingKey)); !strings.Contains(queued, "in a message that was rewound away") {
			t.Fatalf("not queued: %s", queued)
		}
		w.raise(signalOf("todo_task", "report", "question"))
		w.live()
		w.busy(false)
		w.live()
		if n := w.about("todo_task", 1); n != 1 || strings.Contains(strings.Join(w.sentSince(1), "\n"), refusedText) {
			t.Fatalf("told %d times: %q", n, w.sentSince(1))
		}
	})
}

// A manager that ends between writing down that it tells a newer signal in short and telling it leaves that to the next one.
func TestANewerSignalWhoseManagerEndedIsTold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, map[string]string{"todo_task": ""})
		first := signalOf("todo_task", "report", "question")
		w.raise(first)
		w.live()
		newer := signalOf("todo_task", "report", "question")
		newer["untold"], newer["PendingPredecessors"] = true, []any{first["Key"]}
		w.raise(newer)
		dedup := map[string]any{}
		if err := json.Unmarshal(w.st.rawSetting("assistant.supervision_dedup"), &dedup); err != nil || len(dedup) == 0 {
			t.Fatalf("what was told: %v, %v", dedup, err)
		}
		dedup["rewound|todo_task|report:question"] = map[string]any{"hash": newer["Key"], "at": time.Now().UTC(), "todo": "todo_task"}
		w.st.seedSetting("assistant.supervision_dedup", dedup)
		w.live()
		if n := w.about("todo_task", 1); n != 1 || strings.Contains(strings.Join(w.sentSince(1), "\n"), refusedText) {
			t.Fatalf("told %d times: %q", n, w.sentSince(1))
		}
	})
}

// pending is the signal of slot id that is raised and not told yet.
func (w *rewoundWorld) pending(id string) (g map[string]any) {
	w.t.Helper()
	var relay struct {
		Pending map[string]map[string]any `json:"supervise_pending"`
	}
	if err := json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay); err != nil || relay.Pending[id] == nil {
		w.t.Fatalf("%s is not raised: %v", id, err)
	}
	return relay.Pending[id]
}

// queue puts a supervision message at the head of the supervising conversation's queue; withdrawn is one that is taken out again.
func (w *rewoundWorld) queue(withdrawn bool, g map[string]any) {
	relay := map[string]json.RawMessage{}
	_ = json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay)
	relay["queue"], _ = json.Marshal(map[string]any{rewoundChat: []map[string]any{{"Tool": "supervise", "At": time.Now().UTC(), "Text": "a digest", "Withdrawn": withdrawn,
		"Signals": mustMarshalSignals(w.t, []map[string]any{g})}}})
	w.st.seedSetting(relaySettingKey, relay)
}

// While the database does not answer, the sender's notice waits. A sender that is deleted gets none.
func TestTheSendersNoticeOutlastsTheDatabase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, nil)
		w.deliver(rewoundChat, peerChat, "conversation_send")
		w.rewind(rewoundChat)
		w.fails = map[string]bool{relaySettingKey: true, "assistant.deleted_conversations": true}
		w.live()
		if w.unsettled() == "" {
			t.Error("settled without a notice")
		}
		w.fails = nil
		w.live()
		if kept := string(w.st.rawSetting(relaySettingKey)); strings.Count(kept, "was rewound away there") != 1 || w.unsettled() != "" {
			t.Fatalf("kept %s, not settled %q", kept, w.unsettled())
		}
	})
}

// A question asked while the rewound one was on its way, which says the same, is a repetition once that one is in the conversation's
// queue. While it is not, it is what is left of it, and is told.
func TestANewerSignalWhileARewoundOneIsOnItsWay(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(map[bool]string{false: "not queued", true: "queued"}[queued], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newRewoundWorld(t, map[string]string{"todo_task": ""})
				first := signalOf("todo_task", "report", "question")
				w.raise(first)
				w.live()
				first["rewound"], first["untold"] = time.Now().UTC(), true
				newer := signalOf("todo_task", "report", "question")
				newer["untold"], newer["PendingPredecessors"] = true, []any{first["Key"]}
				w.raise(newer)
				if queued {
					relay := map[string]json.RawMessage{}
					if err := json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay); err != nil {
						t.Fatal(err)
					}
					relay["queue"], _ = json.Marshal(map[string]any{rewoundChat: []map[string]any{{"Tool": "supervise", "At": time.Now().UTC(), "Text": "Title of todo_task",
						"Signals": mustMarshalSignals(t, []map[string]any{first})}}})
					w.st.seedSetting(relaySettingKey, relay)
				}
				w.live()
				w.live()
				if n := w.about("todo_task", 1); n != 1 {
					t.Fatalf("told %d times: %q", n, w.sentSince(1))
				}
			})
		})
	}
}
