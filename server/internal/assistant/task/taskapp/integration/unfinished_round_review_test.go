package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// reworkRound is a task sent back for rework whose round 2 ran on child, a worker of its own, and was judged by nobody:
// resumed_at is still set.
type reworkRound struct {
	s                       *assistant.Service
	hub                     *rrHub
	database                *db.DB
	todoID, parentID, child string
	t1, t2                  time.Time
	turn                    []proto.Item // round 2 as child's transcript has it, its earlier turn before it
}

// startReworkRound runs round 2 on agent: turn is what follows its prompt, and row what is left of the worker's row
// then. An automatic reviewer is on the task when reviewedAt is given: linked, and so released, then.
func startReworkRound(t *testing.T, agent string, turn func(at time.Time) []proto.Item, row func(*proto.Session), reviewedAt ...time.Time) reworkRound {
	t.Helper()
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	r := reworkRound{hub: hub, database: database, todoID: todoID, parentID: parentID, child: "01a27901-round2-child"}
	rr5BackdateLedger(t, database)
	for _, at := range reviewedAt {
		r.review(t, at)
	}
	s.Close()
	r.s = rr5Restart(t, hub, database, true)

	r.t1 = time.Now().UTC()
	hub.setItems(parentID, closedCodexItems(r.t1, "ur-p1", "Round 1 reply.")...)
	runDoneCheck(t, r.s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, r.s, todoID).Supervision.State == "pending_review"
	})
	rr5LinkPeer(t, r.s, todoID, "box", r.child, "Round 2 child", "box/"+parentID, agent, "")
	r.s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: r.child})
	waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
		return readStaleTodo(t, r.s, todoID).Supervision.ResumedAt != nil
	})

	r.t2 = time.Now().UTC().Add(time.Second)
	r.turn = append([]proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Earlier work", TS: r.t1.Add(-time.Minute)},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Earlier reply", TS: r.t1.Add(-time.Minute)},
		{ID: "u2", Role: "user", Kind: proto.KindText, Text: "Please change it", TS: r.t2.Add(-time.Second)},
	}, turn(r.t2)...)
	r.leaves(t, agent, r.t2, 8, row)
	runSupervisionSweeps(t, r.s, hub.settleIntegrationHub, 6)
	return r
}

// leaves is the worker's transcript and row as its node lists them from now on: exited, unless row says otherwise.
func (r reworkRound) leaves(t *testing.T, agent string, at time.Time, rev int64, row func(*proto.Session)) {
	t.Helper()
	child := proto.Session{SessionID: r.child, MachineID: "box", Agent: agent, Title: "Round 2 child",
		Status: proto.StatusOffline, State: proto.StateOffline, Cwd: "/code/app", IsSubagent: true, ParentSessionID: r.parentID,
		Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopExit}, UpdatedAt: at, Rev: rev}
	if row != nil {
		row(&child)
	}
	r.hub.setItems(r.child, r.turn...)
	rows := []proto.Session{child, stoppedRow("box", r.parentID, "Codex parent", "codex", false, "", r.t1, 10)}
	r.hub.setSessions("box", rows...)
	rr5NodeSessions(r.s, "box", rows...)
}

func atRest(row *proto.Session) {
	row.Status, row.State = proto.StatusIdle, proto.StateIdle
	row.Capabilities = &proto.SessionCapabilities{Read: true, Send: true}
}

func replied(at time.Time) []proto.Item {
	return []proto.Item{{ID: "a2", Role: "assistant", Kind: proto.KindText, Text: "Round 2 done.", TS: at}}
}

// refused reviews the task and wants it refused and still open in round 2, for a reason that says each of want.
func (r reworkRound) refused(t *testing.T, want ...string) {
	t.Helper()
	err := acceptTask(t, r.s, r.todoID)
	if err == nil {
		t.Fatal("task_review(accepted) succeeded on a round that did not show it finished")
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Fatalf("the refusal does not say %q: %v", w, err)
		}
	}
	if cur := readStaleTodo(t, r.s, r.todoID); cur.DoneAt != nil || cur.Supervision == nil || cur.Supervision.ResumedAt == nil {
		t.Fatalf("the refused review closed the task or dropped round 2: %+v", cur)
	}
}

// release takes both workers off the task: they are linked to another to-do.
func (r reworkRound) release(t *testing.T) {
	t.Helper()
	code, body := resumeHTTPJSON(t, r.s, http.MethodPost, "/api/v1/todos", map[string]any{"title": "Something else"})
	var other struct {
		Todo struct {
			ID string `json:"id"`
		} `json:"todo"`
	}
	if json.Unmarshal(body, &other) != nil || other.Todo.ID == "" {
		t.Fatalf("another to-do: %d %s", code, body)
	}
	for _, sid := range []string{r.parentID, r.child} {
		if code, body := resumeHTTPJSON(t, r.s, http.MethodPut, "/api/v1/todos/"+other.Todo.ID+"/agents/box/"+sid, nil); code != http.StatusOK {
			t.Fatalf("release %s: %d %s", sid, code, body)
		}
	}
}

// review links an automatic reviewer at at; it reads the change right after and ends. A manager started from here on
// has it on the task.
func (r *reworkRound) review(t *testing.T, at time.Time) {
	t.Helper()
	const reviewer = "01a27902-reviewer"
	if err := r.database.LinkTodoReviewer(t.Context(), r.todoID, "box", reviewer, "review", "/code/app", "codex", "", at); err != nil {
		t.Fatal(err)
	}
	r.hub.setItems(reviewer, closedCodexItems(at.Add(4*time.Second), "review-1", "Looks fine.")...)
}

// otherWork is a turn of other work the worker began just now and ended.
func (r *reworkRound) otherWork(t *testing.T, agent string) {
	t.Helper()
	at := time.Now().UTC().Add(5 * time.Second)
	r.turn = append(r.turn, proto.Item{ID: "u3", Role: "user", Kind: proto.KindText, Text: "The other work, please", TS: at},
		proto.Item{ID: "a3", Role: "assistant", Kind: proto.KindText, Text: "The other work is done.", TS: at.Add(time.Second)},
		proto.Item{ID: "d3", Role: "system", Kind: "turn_duration", TS: at.Add(time.Second), TurnDuration: &proto.TurnDuration{TurnID: "turn-other", UserItemID: "u3"}})
	r.leaves(t, agent, at.Add(time.Second), 12, atRest)
}

// markDone is the owner's Done in the app.
func (r reworkRound) markDone(t *testing.T) {
	t.Helper()
	if code, body := resumeHTTPJSON(t, r.s, http.MethodPatch, "/api/v1/todos/"+r.todoID, map[string]any{"done": true}); code != http.StatusOK {
		t.Fatalf("the owner's Done: %d %s", code, body)
	}
	if readStaleTodo(t, r.s, r.todoID).DoneAt == nil {
		t.Fatal("the task is still open after the owner's Done")
	}
}

// TestReworkRoundIsReadByItsRuntimesRules: what a round left tells the review whether it finished, also on a runtime
// whose transcript does not say so.
func TestReworkRoundIsReadByItsRuntimesRules(t *testing.T) {
	const boom = "API Error: Boom"
	t.Run("released at rest, no native end: accepted", func(t *testing.T) {
		r := startReworkRound(t, "opencode", replied, atRest)
		r.release(t)
		if err := acceptTask(t, r.s, r.todoID); err != nil {
			t.Fatalf("a finished round was refused: %v", err)
		}
	})
	t.Run("released halfway, then ended other work: refused", func(t *testing.T) {
		r := startReworkRound(t, "codex", replied, atRest)
		r.release(t)
		r.otherWork(t, "codex")
		r.refused(t, "cannot tell how box / 01a27901-round2-child ended its part of the latest round (it has gone on to other work since it was released", "mark the task done in the app")
	})
	t.Run("reviewed automatically meanwhile: accepted", func(t *testing.T) {
		// A reviewer is linked as already released, so its whole turn is from after its release. It did none of the round.
		reviewed := time.Now().UTC().Add(4 * time.Second)
		r := startReworkRound(t, "opencode", replied, atRest, reviewed)
		r.release(t)
		cur := readStaleTodo(t, r.s, r.todoID)
		if len(cur.Agents) != 3 || cur.Supervision.ResumedAt == nil || cur.Supervision.ResumedAt.After(reviewed) {
			t.Fatalf("the review must be on the task, from within an unjudged round: %+v %+v", cur.Agents, cur.Supervision)
		}
		if err := acceptTask(t, r.s, r.todoID); err != nil {
			t.Fatalf("a finished round with an automatic review was refused: %v", err)
		}
	})
	t.Run("Antigravity ended on a model error, exited: accepted", func(t *testing.T) {
		r := startReworkRound(t, "agy", func(at time.Time) []proto.Item {
			return []proto.Item{{ID: "a2", Role: "assistant", Kind: proto.KindText, Text: boom, IsError: true, TS: at}}
		}, func(row *proto.Session) { row.TurnError = boom })
		if err := acceptTask(t, r.s, r.todoID); err != nil {
			t.Fatalf("a round a model error ended was refused: %v", err)
		}
	})
	t.Run("the only end is its compaction's: refused", func(t *testing.T) {
		r := startReworkRound(t, "codex", func(at time.Time) []proto.Item {
			return append(replied(at), proto.Item{ID: "dc", Role: "system", Kind: "turn_duration", TS: at.Add(2 * time.Second), TurnDuration: &proto.TurnDuration{TurnID: "turn-compact"}})
		}, func(row *proto.Session) {
			finished := row.UpdatedAt.Add(3 * time.Second)
			row.Compaction = &proto.Compaction{State: proto.CompactionDone, StartedAt: row.UpdatedAt.Add(time.Second), FinishedAt: &finished}
		})
		r.refused(t, "box / Round 2 child")
	})
	t.Run("no native end, its process failed: refused", func(t *testing.T) {
		r := startReworkRound(t, "opencode", replied, func(row *proto.Session) { row.TurnError = "OpenCode execution process exited unexpectedly" })
		r.refused(t, "the latest round was interrupted before it ended", "run this round again, or ask the owner to decide")
	})
}

// TestJudgedReworkRoundDoesNotDependOnItsWorkerAnyMore: the usual way. The round ended and was judged, so its worker may
// be reviewed, given other work and end that before the supervisor accepts: the acceptance answers the judgment.
func TestJudgedReworkRoundDoesNotDependOnItsWorkerAnyMore(t *testing.T) {
	r := startReworkRound(t, "codex", func(at time.Time) []proto.Item {
		return append(replied(at), proto.Item{ID: "d2", Role: "system", Kind: "turn_duration", TS: at, TurnDuration: &proto.TurnDuration{TurnID: "turn-2", UserItemID: "u2"}})
	}, atRest)
	r.s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: r.child})
	runLoopUntil(t, r.s, "round 2 judged", func() bool {
		v := readStaleTodo(t, r.s, r.todoID).Supervision
		return v.ResumedAt == nil && v.State == "pending_review"
	})
	r.review(t, time.Now().UTC())
	r.s.Close()
	r.s = rr5Restart(t, r.hub, r.database, true)
	r.leaves(t, "codex", r.t2, 8, atRest)
	r.release(t)
	r.otherWork(t, "codex")
	if err := acceptTask(t, r.s, r.todoID); err != nil {
		t.Fatalf("a judged round was refused for what its worker did next: %v", err)
	}
}

// TestExitedWorkerWithoutNativeEndLeavesWaysOn: a worker whose runtime writes no turn end replied in round 2 and exited.
// Finished or cut off, its row and transcript are the same, so the acceptance is refused; the refusal says so and what
// to do, and each of those ways closes the task.
func TestExitedWorkerWithoutNativeEndLeavesWaysOn(t *testing.T) {
	refusal := []string{"cannot tell whether box / 01a27901-round2-child finished the latest round before it stopped, or was cut off in the middle of it",
		"the task was not accepted", "settle held by box / Round 2 child", "run this round again, or ask the owner to check the result and mark the task done in the app"}
	for name, on := range map[string]func(t *testing.T, r reworkRound){
		"the owner marks it done": func(t *testing.T, r reworkRound) { r.markDone(t) },
		"the supervisor asks the owner, who marks it done": func(t *testing.T, r reworkRound) {
			if _, err := runToolOn(t, r.s, "server", "main0001", "task_review", map[string]any{
				"todo_id": r.todoID, "verdict": "needs_user", "why_owner": "priority", "reason": "Is the change what you wanted?",
				"recommend": "Yes", "cost_of_waiting": "The task stays open", "prior_decision": "none", "new_context": "the worker exited after its reply",
				"options": []map[string]string{{"label": "Yes", "leads_to": "The task closes"}, {"label": "No", "leads_to": "The round runs again"}},
			}); err != nil {
				t.Fatalf("the decision could not be put to the owner: %v", err)
			}
			r.markDone(t)
		},
		"the round is run again and judged": func(t *testing.T, r reworkRound) {
			r.s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: r.child})
			t3 := r.t2.Add(4 * time.Second)
			r.turn = append(r.turn, proto.Item{ID: "u3", Role: "user", Kind: proto.KindText, Text: "Once more, please", TS: t3.Add(-time.Second)},
				proto.Item{ID: "a3", Role: "assistant", Kind: proto.KindText, Text: "Run again and finished.", TS: t3})
			r.leaves(t, "opencode", t3, 12, func(row *proto.Session) { atRest(row); row.Status, row.State = proto.StatusDone, proto.StateUnread })
			r.s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: r.child})
			runLoopUntil(t, r.s, "the round run again judged", func() bool {
				v := readStaleTodo(t, r.s, r.todoID).Supervision
				return v.ResumedAt == nil && v.State == "pending_review"
			})
			if err := acceptTask(t, r.s, r.todoID); err != nil {
				t.Fatalf("the round run again, ended and judged stayed refused: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := startReworkRound(t, "opencode", replied, nil)
			view, err := runToolOn(t, r.s, "server", "main0001", "task_get", map[string]any{"id": r.todoID})
			if err != nil || !strings.Contains(view, "task_review accepted then says why it is refused and what to do") {
				t.Fatalf("task_get does not lead to the reason: %v %s", err, view)
			}
			r.refused(t, refusal...)
			on(t, r)
		})
	}
}
