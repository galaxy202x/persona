package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func setupCrossMachineRRTask(t *testing.T) (*assistant.Service, *rrHub, *resumeFakeStore, string, string) {
	t.Helper()
	store := newResumeFakeStore()
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "main0001",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, "assistant.task_turns", map[string]any{
		"since": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	hub := newRRHub(t, `{"verdict":"done","reason":"all criteria verified"}`)
	hub.devices = append(hub.devices, assistant.Device{ID: "box2", Name: "Box2", Online: true, Reachable: true})
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	parentID := "01a27900-parent"
	now := time.Now().UTC()
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 10,
	})
	hub.setItems(parentID, closedCodexItems(now, "turn-1", "Round 1 done.")...)

	baseDevs := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
	s := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Devices: &rrDevices{settleIntegrationDevices: baseDevs, rr: hub},
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(s.Close)

	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Fix the bug",
		"task": map[string]any{"title": "Fix bug", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send adopt: %v", err)
	}
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("expected 1 todo, got %d (%s)", len(list.Todos), body)
	}
	return s, hub, store, list.Todos[0].ID, parentID
}

func agentReleased(cur staleTodoDetail, machine, sid string) (found, released bool) {
	for _, a := range cur.Agents {
		if a.MachineID == machine && a.SessionID == sid {
			return true, a.ReleasedAt != nil
		}
	}
	return false, false
}

func startInterruptedRound2(
	t *testing.T,
	s *assistant.Service,
	hub *rrHub,
	todoID, parentID, childID string,
	childRow func(parentID, childID string, at time.Time) proto.Session,
	sweepBeforeRerun, offline bool,
) (t1, t2 time.Time) {
	t.Helper()
	t1 = time.Now().UTC()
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

	t2 = time.Now().UTC().Add(time.Second)
	hub.setItems(childID, abortedCodexItems(t2, "ir-c2", "Round 2 child interrupted halfway")...)
	rows := []proto.Session{childRow(parentID, childID, t2), stoppedRow("box", parentID, "Codex parent", "codex", false, "", t1, 10)}
	hub.setSessions("box", rows...)
	rr5NodeSessions(s, "box", rows...)
	if sweepBeforeRerun {
		runSupervisionSweeps(t, s, hub.settleIntegrationHub, 6)
	}
	if offline {
		hub.setRetainedOffline("box", true)
	}
	return t1, t2
}

func TestInterruptedRoundRerunOnAnotherComputer(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	idleChild := func(parentID, childID string, at time.Time) proto.Session {
		return proto.Session{
			SessionID: childID, MachineID: "box", Agent: "claude", Title: "Round 2 child",
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", IsSubagent: true, ParentSessionID: parentID,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Attach: true, Terminal: true}, UpdatedAt: at, Rev: 8,
		}
	}
	stoppedChild := func(parentID, childID string, at time.Time) proto.Session {
		return stoppedRow("box", childID, "Round 2 child", "codex", true, parentID, at, 8)
	}

	for _, tc := range []struct {
		name             string
		offline          bool
		sweepBeforeRerun bool
		otherStopped     bool
		sweepOnly        bool
		clockSkew        time.Duration
		wantRefusal      string
		child            func(parentID, childID string, at time.Time) proto.Session
	}{
		{
			name:             "claude_code_left_idle/other_live_turn_ended",
			sweepBeforeRerun: true,
			wantRefusal:      "run this round again, or ask the owner to decide",
			child:            idleChild,
		},
		{
			name:             "claude_code_left_idle/other_stopped_turn_ended",
			sweepBeforeRerun: true,
			otherStopped:     true,
			wantRefusal:      "run this round again, or ask the owner to decide",
			child:            idleChild,
		},
		{
			name:             "claude_code_left_idle/other_live_clock_skew_no_prior_sweep",
			sweepBeforeRerun: false,
			clockSkew:        -5 * time.Minute,
			wantRefusal:      "run this round again, or ask the owner to decide",
			child:            idleChild,
		},
		{
			name:             "claude_code_left_idle/other_stopped_sweep_only",
			sweepBeforeRerun: true,
			otherStopped:     true,
			sweepOnly:        true,
			wantRefusal:      "run this round again, or ask the owner to decide",
			child:            idleChild,
		},
		{
			name:             "computer_offline/other_live_turn_ended",
			offline:          true,
			sweepBeforeRerun: true,
			wantRefusal:      "wait for the machine to reconnect or re-dispatch work",
			child:            stoppedChild,
		},
		{
			name:             "computer_offline/other_stopped_turn_ended",
			offline:          true,
			sweepBeforeRerun: true,
			otherStopped:     true,
			wantRefusal:      "wait for the machine to reconnect or re-dispatch work",
			child:            stoppedChild,
		},
		{
			name:             "computer_offline/other_stopped_sweep_only",
			offline:          true,
			sweepBeforeRerun: true,
			otherStopped:     true,
			sweepOnly:        true,
			wantRefusal:      "wait for the machine to reconnect or re-dispatch work",
			child:            stoppedChild,
		},
		{
			name:             "computer_offline_idle_retained/other_live_turn_ended",
			offline:          true,
			sweepBeforeRerun: true,
			wantRefusal:      "run this round again, or ask the owner to decide",
			child:            idleChild,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, _, todoID, parentID := setupCrossMachineRRTask(t)
			childID := "01a27901-interrupted-child"
			_, t2 := startInterruptedRound2(t, s, hub, todoID, parentID, childID, tc.child, tc.sweepBeforeRerun, tc.offline)

			err := acceptTask(t, s, todoID)
			if err == nil {
				t.Fatal("task_review(accepted) succeeded on an interrupted round 2")
			}
			if !strings.Contains(err.Error(), tc.wantRefusal) {
				t.Fatalf("refusal before rerun must mention %q: %v", tc.wantRefusal, err)
			}
			callsBefore := hub.judgeCalls.Load()

			otherID := "01a27902-box2-worker"
			t3 := t2.Add(4 * time.Second).Add(tc.clockSkew)
			otherWorking := proto.Session{
				SessionID: otherID, MachineID: "box2", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Round 2 box2 worker", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t3.Add(-time.Second), Rev: 1,
			}
			hub.setSessions("box2", otherWorking)
			if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box2/"+otherID, nil); code != http.StatusOK {
				t.Fatalf("PUT link box2 worker = %d: %s", code, body)
			}
			if !tc.sweepOnly {
				s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: otherID})
			}

			const finalReply = "Round 2 run again on box2 and finished."
			hub.setItems(otherID, closedCodexItems(t3, "ir-box2-done", finalReply)...)
			var otherDone proto.Session
			if tc.otherStopped {
				otherDone = stoppedRow("box2", otherID, "Round 2 box2 worker", "codex", false, "", t3, 5)
			} else {
				otherDone = proto.Session{
					SessionID: otherID, MachineID: "box2", Agent: "codex", SourceKind: "codex_app_server",
					Title: "Round 2 box2 worker", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
					Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t3, Rev: 5,
				}
			}
			hub.setSessions("box2", otherDone)
			rr5NodeSessions(s, "box2", otherDone)
			if !tc.sweepOnly {
				s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: otherID})
			}

			runLoopUntil(t, s, "round 2 rerun on box2 judged", func() bool {
				v := readStaleTodo(t, s, todoID).Supervision
				return v != nil && v.ResumedAt == nil && v.State == "pending_review"
			})
			if got := hub.judgeCalls.Load() - callsBefore; got != 1 {
				t.Fatalf("round 2 rerun judge calls = %d, want 1", got)
			}
			body := lastJudgeBody(hub)
			if !strings.Contains(body, finalReply) {
				t.Fatalf("judge input did not use box2 worker's reply: %s", body)
			}
			if strings.Contains(body, "interrupted halfway") {
				t.Fatalf("judge input still included released interrupted session's reply: %s", body)
			}
			cur := readStaleTodo(t, s, todoID)
			if found, released := agentReleased(cur, "box", childID); !found || !released {
				t.Fatalf("interrupted session box/%s must be marked released: found=%v released=%v agents=%+v", childID, found, released, cur.Agents)
			}
			if found, released := agentReleased(cur, "box2", otherID); !found || released {
				t.Fatalf("finishing worker box2/%s must remain active: found=%v released=%v", otherID, found, released)
			}
			if err := acceptTask(t, s, todoID); err != nil {
				t.Fatalf("after box2 worker finished round 2, acceptTask stayed refused: %v", err)
			}
		})
	}
}

func TestInterruptedRoundCrossMachineSafetyGuards(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	idleChild := func(parentID, childID string, at time.Time) proto.Session {
		return proto.Session{
			SessionID: childID, MachineID: "box", Agent: "claude", Title: "Round 2 child",
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", IsSubagent: true, ParentSessionID: parentID,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Attach: true, Terminal: true}, UpdatedAt: at, Rev: 8,
		}
	}

	t.Run("other_worker_also_interrupted_stays_refused", func(t *testing.T) {
		s, hub, _, todoID, parentID := setupCrossMachineRRTask(t)
		childID := "01a27901-interrupted-child"
		_, t2 := startInterruptedRound2(t, s, hub, todoID, parentID, childID, idleChild, true, false)
		callsBefore := hub.judgeCalls.Load()

		otherID := "01a27902-box2-aborted"
		t3 := t2.Add(4 * time.Second)
		hub.setSessions("box2", proto.Session{
			SessionID: otherID, MachineID: "box2", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Box2 worker", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t3.Add(-time.Second), Rev: 1,
		})
		if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box2/"+otherID, nil); code != http.StatusOK {
			t.Fatalf("PUT link box2 worker = %d: %s", code, body)
		}
		s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: otherID})
		hub.setItems(otherID, abortedCodexItems(t3, "ir-box2-abort", "Box2 worker interrupted too")...)
		otherIdle := proto.Session{
			SessionID: otherID, MachineID: "box2", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Box2 worker", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t3, Rev: 5,
		}
		hub.setSessions("box2", otherIdle)
		rr5NodeSessions(s, "box2", otherIdle)
		s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: otherID})
		runSupervisionSweeps(t, s, hub.settleIntegrationHub, 6)

		if got := hub.judgeCalls.Load() - callsBefore; got != 0 {
			t.Fatalf("second interrupted worker must not be judged: calls=%d", got)
		}
		if err := acceptTask(t, s, todoID); err == nil {
			t.Fatal("task_review(accepted) succeeded after second worker was also interrupted")
		}
		cur := readStaleTodo(t, s, todoID)
		if cur.Supervision == nil || cur.Supervision.ResumedAt == nil {
			t.Fatalf("resumed_at must stay set: %+v", cur.Supervision)
		}
	})

	t.Run("other_worker_open_turn_stays_refused", func(t *testing.T) {
		s, hub, _, todoID, parentID := setupCrossMachineRRTask(t)
		childID := "01a27901-interrupted-child"
		_, t2 := startInterruptedRound2(t, s, hub, todoID, parentID, childID, func(p, c string, at time.Time) proto.Session {
			return stoppedRow("box", c, "Round 2 child", "codex", true, p, at, 8)
		}, true, true)
		callsBefore := hub.judgeCalls.Load()

		otherID := "01a27902-box2-open"
		t3 := t2.Add(4 * time.Second)
		hub.setSessions("box2", proto.Session{
			SessionID: otherID, MachineID: "box2", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Box2 open worker", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t3.Add(-time.Second), Rev: 1,
		})
		if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box2/"+otherID, nil); code != http.StatusOK {
			t.Fatalf("PUT link box2 worker = %d: %s", code, body)
		}
		s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: otherID})
		hub.setItems(otherID, openCodexItems(t3, "Still halfway through")...)
		otherStoppedOpen := stoppedRow("box2", otherID, "Box2 open worker", "codex", false, "", t3, 5)
		hub.setSessions("box2", otherStoppedOpen)
		rr5NodeSessions(s, "box2", otherStoppedOpen)
		s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: otherID})
		runSupervisionSweeps(t, s, hub.settleIntegrationHub, 6)

		if got := hub.judgeCalls.Load() - callsBefore; got != 0 {
			t.Fatalf("open-turn replacement worker must not be judged: calls=%d", got)
		}
		if err := acceptTask(t, s, todoID); err == nil {
			t.Fatal("task_review(accepted) succeeded on an open-turn replacement worker")
		}
	})

	t.Run("multi_worker_interleaved_ends_judged_on_final_clean_worker", func(t *testing.T) {
		s, hub, _, todoID, parentID := setupCrossMachineRRTask(t)
		childID := "01a27901-interrupted-child"
		_, t2 := startInterruptedRound2(t, s, hub, todoID, parentID, childID, idleChild, true, false)
		callsBefore := hub.judgeCalls.Load()

		// Worker 2 on box2 starts and is also interrupted (left idle).
		w2ID := "01a27902-box2-aborted"
		t3 := t2.Add(3 * time.Second)
		hub.setSessions("box2", proto.Session{
			SessionID: w2ID, MachineID: "box2", Agent: "claude",
			Title: "Box2 aborted worker", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t3.Add(-time.Second), Rev: 1,
		})
		if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box2/"+w2ID, nil); code != http.StatusOK {
			t.Fatalf("PUT link w2 = %d: %s", code, body)
		}
		s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: w2ID})
		hub.setItems(w2ID, abortedCodexItems(t3, "ir-w2-abort", "Worker 2 aborted too")...)
		w2Idle := proto.Session{
			SessionID: w2ID, MachineID: "box2", Agent: "claude",
			Title: "Box2 aborted worker", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t3, Rev: 4,
		}
		hub.setSessions("box2", w2Idle)
		rr5NodeSessions(s, "box2", w2Idle)
		s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: w2ID})
		runSupervisionSweeps(t, s, hub.settleIntegrationHub, 4)

		// Worker 3 on box2 takes over and finishes cleanly while box goes offline.
		hub.setRetainedOffline("box", true)
		w3ID := "01a27903-box2-clean"
		t4 := t3.Add(4 * time.Second)
		w3Working := proto.Session{
			SessionID: w3ID, MachineID: "box2", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Box2 final worker", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t4.Add(-time.Second), Rev: 1,
		}
		hub.setSessions("box2", w2Idle, w3Working)
		if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box2/"+w3ID, nil); code != http.StatusOK {
			t.Fatalf("PUT link w3 = %d: %s", code, body)
		}
		s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: w3ID})
		const w3Reply = "Worker 3 completed round 2 cleanly."
		hub.setItems(w3ID, closedCodexItems(t4, "ir-w3-done", w3Reply)...)
		w3Done := stoppedRow("box2", w3ID, "Box2 final worker", "codex", false, "", t4, 6)
		hub.setSessions("box2", w2Idle, w3Done)
		rr5NodeSessions(s, "box2", w2Idle, w3Done)
		s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: w3ID})

		runLoopUntil(t, s, "worker 3 clean round judged", func() bool {
			v := readStaleTodo(t, s, todoID).Supervision
			return v != nil && v.ResumedAt == nil && v.State == "pending_review"
		})
		if got := hub.judgeCalls.Load() - callsBefore; got != 1 {
			t.Fatalf("judge calls = %d, want 1", got)
		}
		if !strings.Contains(lastJudgeBody(hub), w3Reply) {
			t.Fatalf("judge did not evaluate worker 3: %s", lastJudgeBody(hub))
		}
		cur := readStaleTodo(t, s, todoID)
		for _, prev := range [][2]string{{"box", childID}, {"box2", w2ID}} {
			if found, released := agentReleased(cur, prev[0], prev[1]); !found || !released {
				t.Fatalf("interrupted worker %s/%s not released: found=%v released=%v", prev[0], prev[1], found, released)
			}
		}
		if err := acceptTask(t, s, todoID); err != nil {
			t.Fatalf("acceptTask refused after worker 3 finished: %v", err)
		}
	})

	t.Run("stopped_main_online_superseded_by_newer_stopped_clean_main", func(t *testing.T) {
		for _, sweepOnly := range []bool{false, true} {
			name := "turn_ended"
			if sweepOnly {
				name = "sweep_only"
			}
			t.Run(name, func(t *testing.T) {
				s, hub, _, todoID, parentID := setupCrossMachineRRTask(t)
				t1 := time.Now().UTC()
				hub.setItems(parentID, closedCodexItems(t1, "sm-p1", "Round 1 done.")...)
				runDoneCheck(t, s, todoID)
				waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
					return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
				})
				s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})
				waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
					return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
				})
				t2 := time.Now().UTC().Add(time.Second)
				hub.setItems(parentID, abortedCodexItems(t2, "sm-p2-abort", "Main worker aborted halfway")...)
				abortedMain := stoppedRow("box", parentID, "Codex parent", "codex", false, "", t2, 18)
				hub.setSessions("box", abortedMain)
				rr5NodeSessions(s, "box", abortedMain)
				runSupervisionSweeps(t, s, hub.settleIntegrationHub, 6)
				if err := acceptTask(t, s, todoID); err == nil {
					t.Fatal("task_review(accepted) succeeded on interrupted stopped main")
				}
				callsBefore := hub.judgeCalls.Load()

				otherID := "01a27902-box2-stopped-main"
				t3 := t2.Add(4 * time.Second)
				hub.setSessions("box2", proto.Session{
					SessionID: otherID, MachineID: "box2", Agent: "codex", SourceKind: "codex_app_server",
					Title: "Box2 replacement main", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
					Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t3.Add(-time.Second), Rev: 1,
				})
				if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box2/"+otherID, nil); code != http.StatusOK {
					t.Fatalf("PUT link box2 main = %d: %s", code, body)
				}
				if !sweepOnly {
					s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: otherID})
				}
				const reply = "Box2 replacement main finished round 2 cleanly."
				hub.setItems(otherID, closedCodexItems(t3, "sm-box2-done", reply)...)
				otherStopped := stoppedRow("box2", otherID, "Box2 replacement main", "codex", false, "", t3, 6)
				hub.setSessions("box2", otherStopped)
				rr5NodeSessions(s, "box2", otherStopped)
				if !sweepOnly {
					s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box2", SessionID: otherID})
				}
				runLoopUntil(t, s, "newer stopped main supersedes older interrupted main", func() bool {
					v := readStaleTodo(t, s, todoID).Supervision
					return v != nil && v.ResumedAt == nil && v.State == "pending_review"
				})
				if got := hub.judgeCalls.Load() - callsBefore; got != 1 {
					t.Fatalf("judge calls = %d, want 1", got)
				}
				if !strings.Contains(lastJudgeBody(hub), reply) {
					t.Fatalf("judge did not evaluate replacement main: %s", lastJudgeBody(hub))
				}
				if err := acceptTask(t, s, todoID); err != nil {
					t.Fatalf("acceptTask refused after replacement main finished: %v", err)
				}
			})
		}
	})

	t.Run("earlier_clean_stopped_main_does_not_release_later_aborted_stopped_main", func(t *testing.T) {
		s, hub, _, todoID, parentID := setupCrossMachineRRTask(t)
		t1 := time.Now().UTC()
		hub.setItems(parentID, closedCodexItems(t1, "ec-p1", "Round 1 done.")...)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
		})
		callsBefore := hub.judgeCalls.Load()

		// Link a later main worker on box2 before either finishes round 2.
		w2ID := "01a27902-box2-later-main"
		t2 := time.Now().UTC().Add(time.Second)
		hub.setSessions("box2", proto.Session{
			SessionID: w2ID, MachineID: "box2", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Box2 later main", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t2, Rev: 1,
		})
		if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box2/"+w2ID, nil); code != http.StatusOK {
			t.Fatalf("PUT link box2 later main = %d: %s", code, body)
		}
		// Earlier main closes cleanly and exits; later main is interrupted and exits.
		hub.setItems(parentID, closedCodexItems(t2.Add(time.Second), "ec-p2", "Earlier main finished its half.")...)
		hub.setItems(w2ID, abortedCodexItems(t2.Add(2*time.Second), "ec-w2-abort", "Later main interrupted halfway")...)
		pStopped := stoppedRow("box", parentID, "Codex parent", "codex", false, "", t2.Add(time.Second), 20)
		w2Stopped := stoppedRow("box2", w2ID, "Box2 later main", "codex", false, "", t2.Add(2*time.Second), 8)
		hub.setSessions("box", pStopped)
		hub.setSessions("box2", w2Stopped)
		rr5NodeSessions(s, "box", pStopped)
		rr5NodeSessions(s, "box2", w2Stopped)
		s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})
		runSupervisionSweeps(t, s, hub.settleIntegrationHub, 6)

		if got := hub.judgeCalls.Load() - callsBefore; got != 0 {
			t.Fatalf("earlier clean stopped main must not release later aborted stopped main: judge calls=%d", got)
		}
		if err := acceptTask(t, s, todoID); err == nil {
			t.Fatal("task_review(accepted) succeeded despite later interrupted stopped main")
		}
	})

	t.Run("stopped_clean_subagent_does_not_supersede_aborted_main", func(t *testing.T) {
		s, hub, _, todoID, parentID := setupCrossMachineRRTask(t)
		t1 := time.Now().UTC()
		hub.setItems(parentID, closedCodexItems(t1, "sc-p1", "Round 1 done.")...)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		childID := "01a27901-clean-sub"
		linkSpawnedChild(t, s, todoID, "box", childID, "Clean sub-agent", "box/"+parentID)
		s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
		})
		callsBefore := hub.judgeCalls.Load()

		t2 := time.Now().UTC().Add(time.Second)
		hub.setItems(parentID, abortedCodexItems(t2, "sc-p2-abort", "Main session aborted")...)
		hub.setItems(childID, closedCodexItems(t2.Add(time.Second), "sc-c2-done", "Sub-agent finished lint.")...)
		rows := []proto.Session{
			stoppedRow("box", childID, "Clean sub-agent", "codex", true, parentID, t2.Add(time.Second), 8),
			stoppedRow("box", parentID, "Codex parent", "codex", false, "", t2, 20),
		}
		hub.setSessions("box", rows...)
		rr5NodeSessions(s, "box", rows...)
		s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})
		runSupervisionSweeps(t, s, hub.settleIntegrationHub, 6)

		if got := hub.judgeCalls.Load() - callsBefore; got != 0 {
			t.Fatalf("clean stopped sub-agent must not supersede aborted main: judge calls=%d", got)
		}
		if err := acceptTask(t, s, todoID); err == nil {
			t.Fatal("task_review(accepted) succeeded on aborted main next to clean sub-agent")
		}
	})

	t.Run("live_idle_round1_parent_does_not_swallow_round2_interrupted_child", func(t *testing.T) {
		s, hub, _, todoID, parentID := setupCrossMachineRRTask(t)
		t1 := time.Now().UTC()
		hub.setItems(parentID, closedCodexItems(t1, "li-p1", "Round 1 done.")...)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		childID := "01a27901-round2-int-child"
		linkSpawnedChild(t, s, todoID, "box", childID, "Round 2 child", "box/"+parentID)
		s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: childID})
		waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
		})
		callsBefore := hub.judgeCalls.Load()

		// Parent stays live/idle with its Round 1 transcript; Round 2 child is interrupted and idle.
		t2 := time.Now().UTC().Add(time.Second)
		hub.setItems(childID, abortedCodexItems(t2, "li-c2-abort", "Round 2 child aborted")...)
		parentLiveIdle := proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "claude",
			Title: "Codex parent", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t1, Rev: 10,
		}
		rows := []proto.Session{idleChild(parentID, childID, t2), parentLiveIdle}
		hub.setSessions("box", rows...)
		rr5NodeSessions(s, "box", rows...)
		s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: childID})
		runSupervisionSweeps(t, s, hub.settleIntegrationHub, 6)

		if got := hub.judgeCalls.Load() - callsBefore; got != 0 {
			t.Fatalf("round 1 live idle parent must not trigger round 2 judgment: judge calls=%d", got)
		}
		err := acceptTask(t, s, todoID)
		if err == nil {
			t.Fatal("task_review(accepted) succeeded when round 2 child was interrupted next to round 1 live parent")
		}
		if !strings.Contains(err.Error(), "run this round again, or ask the owner to decide") {
			t.Fatalf("refusal must still report interrupted round: %v", err)
		}
	})
}
