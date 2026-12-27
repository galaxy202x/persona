package integration_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestInterruptedRoundIsNeverAcceptedOnTheEarlierEnd: after a rework, round 2 is interrupted with no end of its own.
// Round 1's end never stands for it, however its worker stands afterwards: a Claude Code session left open and idle,
// which could run again, or a worker on a computer that went offline. The supervisor's task_review(accepted) is
// refused, the refusal says what to do next (run the round again, or ask the owner; for the offline computer, whose
// transcript cannot be read, wait for it to reconnect or hand the work on), and the task stays open with round 2 still
// marked. Running the round again is no dead end: once the interrupted session has run it again and ended it, the round
// is judged and accepted.
func TestInterruptedRoundIsNeverAcceptedOnTheEarlierEnd(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	for _, tc := range []struct {
		name    string
		offline bool
		rerun   bool
		want    string
		child   func(parentID, childID string, at time.Time) proto.Session
	}{
		{name: "claude_code_left_idle", rerun: true, want: "run this round again, or ask the owner to decide", child: func(parentID, childID string, at time.Time) proto.Session {
			return proto.Session{SessionID: childID, MachineID: "box", Agent: "claude", Title: "Round 2 child",
				Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", IsSubagent: true, ParentSessionID: parentID,
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Attach: true, Terminal: true}, UpdatedAt: at, Rev: 8}
		}},
		{name: "computer_offline", offline: true, want: "wait for the machine to reconnect or re-dispatch work", child: func(parentID, childID string, at time.Time) proto.Session {
			return stoppedRow("box", childID, "Round 2 child", "codex", true, parentID, at, 8)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
			childID := "01a27901-interrupted-child"
			rr5BackdateLedger(t, database)
			s.Close()
			s = rr5Restart(t, hub, database, true)

			t1 := time.Now().UTC()
			hub.setItems(parentID, closedCodexItems(t1, "ir-p1", "Round 1 reply.")...)
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			linkSpawnedChild(t, s, todoID, "box", childID, "Round 2 child", "box/"+parentID)
			s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: childID})
			waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})

			t2 := time.Now().UTC().Add(time.Second)
			hub.setItems(childID, abortedCodexItems(t2, "ir-c2", "Round 2 child interrupted halfway")...)
			rows := []proto.Session{tc.child(parentID, childID, t2), stoppedRow("box", parentID, "Codex parent", "codex", false, "", t1, 10)}
			hub.setSessions("box", rows...)
			rr5NodeSessions(s, "box", rows...)
			runSupervisionSweeps(t, s, hub.settleIntegrationHub, 6)
			if tc.offline {
				hub.setRetainedOffline("box", true)
			}

			err := acceptTask(t, s, todoID)
			if err == nil {
				t.Fatal("task_review(accepted) succeeded on an interrupted round 2")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the refusal must say what to do next (%q): %v", tc.want, err)
			}
			cur := readStaleTodo(t, s, todoID)
			if cur.DoneAt != nil || cur.Supervision == nil || cur.Supervision.ResumedAt == nil {
				t.Fatalf("the refused review closed the task or dropped round 2: %+v", cur)
			}

			if !tc.rerun {
				return
			}
			// The round is run again on the session it was interrupted in, which ends it this time: it is judged on
			// that turn, and the acceptance answers the judged round.
			s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: childID})
			t3 := t2.Add(4 * time.Second)
			hub.setItems(childID, append(abortedCodexItems(t2, "ir-c2", "Round 2 child interrupted halfway"), closedCodexItems(t3, "ir-again", "Round 2 run again and finished")...)...)
			again := tc.child(parentID, childID, t3)
			again.Rev = 12
			rows = []proto.Session{again, stoppedRow("box", parentID, "Codex parent", "codex", false, "", t1, 10)}
			hub.setSessions("box", rows...)
			rr5NodeSessions(s, "box", rows...)
			s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: childID})
			runLoopUntil(t, s, "the round run again judged", func() bool {
				v := readStaleTodo(t, s, todoID).Supervision
				return v.ResumedAt == nil && v.State == "pending_review"
			})
			if err := acceptTask(t, s, todoID); err != nil {
				t.Fatalf("the round run again and ended stayed refused: %v", err)
			}
		})
	}
}

// TestRoundThatWroteNothingIsStillAccepted: round 2's runtime was lost after its prompt, before its worker wrote
// anything (#38776): the transcript reads and holds nothing of the worker's own since round 2 began, and the worker
// is read-only history. That round is not interrupted work; task_review(accepted) is not refused on it.
func TestRoundThatWroteNothingIsStillAccepted(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	childID := "01a27901-prompt-only-child"
	rr5BackdateLedger(t, database)
	s.Close()
	s = rr5Restart(t, hub, database, true)

	t1 := time.Now().UTC()
	hub.setItems(parentID, closedCodexItems(t1, "po-p1", "Round 1 reply.")...)
	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	linkSpawnedChild(t, s, todoID, "box", childID, "Round 2 child", "box/"+parentID)
	s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: childID})
	waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
	})

	t2 := time.Now().UTC().Add(time.Second)
	hub.setItems(childID, proto.Item{ID: "u-po-2", Role: "user", Kind: proto.KindText, Text: "One more change, please", TS: t2})
	rows := []proto.Session{stoppedRow("box", childID, "Round 2 child", "codex", true, parentID, t2, 8), stoppedRow("box", parentID, "Codex parent", "codex", false, "", t1, 10)}
	hub.setSessions("box", rows...)
	rr5NodeSessions(s, "box", rows...)
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 6)
	if err := acceptTask(t, s, todoID); err != nil {
		t.Fatalf("a round whose runtime was lost before it wrote anything was refused: %v", err)
	}
}

// TestInterruptedRoundRerunOnSecondComputer builds on TestInterruptedRoundIsNeverAcceptedOnTheEarlierEnd's
// setup: after round 2 is interrupted and refused, a new worker on a second computer (box2) runs the round
// again and ends it natively while the interrupted session stays idle or its computer stays offline. The round
// is judged on box2's end, the interrupted session is released, and task_review(accepted) succeeds.
func TestInterruptedRoundRerunOnSecondComputer(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	for _, tc := range []struct {
		name    string
		offline bool
		want    string
		child   func(parentID, childID string, at time.Time) proto.Session
	}{
		{name: "claude_code_left_idle", want: "run this round again, or ask the owner to decide", child: func(parentID, childID string, at time.Time) proto.Session {
			return proto.Session{SessionID: childID, MachineID: "box", Agent: "claude", Title: "Round 2 child",
				Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", IsSubagent: true, ParentSessionID: parentID,
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Attach: true, Terminal: true}, UpdatedAt: at, Rev: 8}
		}},
		{name: "computer_offline", offline: true, want: "wait for the machine to reconnect or re-dispatch work", child: func(parentID, childID string, at time.Time) proto.Session {
			return stoppedRow("box", childID, "Round 2 child", "codex", true, parentID, at, 8)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
			hub.devices = append(hub.devices, assistant.Device{ID: "box2", Name: "Box2", Online: true, Reachable: true})
			childID := "01a27901-interrupted-child"
			rr5BackdateLedger(t, database)
			s.Close()
			s = rr5Restart(t, hub, database, true)

			t1 := time.Now().UTC()
			hub.setItems(parentID, closedCodexItems(t1, "ir-p1", "Round 1 reply.")...)
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			linkSpawnedChild(t, s, todoID, "box", childID, "Round 2 child", "box/"+parentID)
			s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: childID})
			waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})

			t2 := time.Now().UTC().Add(time.Second)
			hub.setItems(childID, abortedCodexItems(t2, "ir-c2", "Round 2 child interrupted halfway")...)
			rows := []proto.Session{tc.child(parentID, childID, t2), stoppedRow("box", parentID, "Codex parent", "codex", false, "", t1, 10)}
			hub.setSessions("box", rows...)
			rr5NodeSessions(s, "box", rows...)
			runSupervisionSweeps(t, s, hub.settleIntegrationHub, 6)
			if tc.offline {
				hub.setRetainedOffline("box", true)
			}

			err := acceptTask(t, s, todoID)
			if err == nil {
				t.Fatal("task_review(accepted) succeeded on an interrupted round 2")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the refusal must say what to do next (%q): %v", tc.want, err)
			}

			otherID := "01a27902-box2-worker"
			t3 := t2.Add(4 * time.Second)
			hub.setSessions("box2", proto.Session{
				SessionID: otherID, MachineID: "box2", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Round 2 box2 worker", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t3.Add(-time.Second), Rev: 1,
			})
			if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box2/"+otherID, nil); code != http.StatusOK {
				t.Fatalf("PUT link box2 worker = %d: %s", code, body)
			}
			s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: otherID})
			hub.setItems(otherID, closedCodexItems(t3, "ir-box2-done", "Round 2 run again on box2 and finished.")...)
			otherDone := stoppedRow("box2", otherID, "Round 2 box2 worker", "codex", false, "", t3, 5)
			hub.setSessions("box2", otherDone)
			rr5NodeSessions(s, "box2", otherDone)
			s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: otherID})

			runLoopUntil(t, s, "round 2 rerun on box2 judged", func() bool {
				v := readStaleTodo(t, s, todoID).Supervision
				return v != nil && v.ResumedAt == nil && v.State == "pending_review"
			})
			cur := readStaleTodo(t, s, todoID)
			if found, released := agentReleased(cur, "box", childID); !found || !released {
				t.Fatalf("interrupted session box/%s must be marked released: found=%v released=%v", childID, found, released)
			}
			if err := acceptTask(t, s, todoID); err != nil {
				t.Fatalf("the round run again on box2 and ended stayed refused: %v", err)
			}
		})
	}
}
