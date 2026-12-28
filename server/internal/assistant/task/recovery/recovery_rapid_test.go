package recovery

// Property and state-machine tests for restart recovery through the exported
// Component API: attempt budget, cooldown, interruption epoch fencing, intent
// settlement, receipt replay, report reasons, blocker gates and concurrent
// sweep contention.
//
// Every required branch is covered by deterministic witness scripts and case
// tables first; rapid.Check then explores random event sequences and random
// values against the same assertions. No hit-count guard depends on random
// draws. The state machine replays events against the package's existing fake
// Host and recovery store, asserting ledger invariants after each sweep rather
// than predicting every branch from a duplicate implementation.
//
// Deterministic and self-contained: no database, network or real clock; only
// the concurrent contention test uses goroutines, to exercise the CAS/lease
// guard under -race.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type rapidRecoveryTB interface {
	Helper()
	Fatalf(string, ...any)
	Errorf(string, ...any)
}

func rapidRecoveryRig(t *testing.T) (*fakeHost, *recoveryStore, *proto.Session, *time.Time) {
	t.Helper()
	h := &fakeHost{FakeBase: platformtest.NewBase(t)}
	st := newRecoveryStore(db.TodoRecoveryState{
		TodoID: "task-1", MachineID: "mac", SessionID: "s-1", LastActiveBootEpoch: "boot-before",
	})
	h.SetStore(st)
	h.SetDevices(assistantwire.Device{ID: "mac", Name: "Mac", Online: true, Reachable: true})
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	session := proto.Session{MachineID: "mac", SessionID: "s-1", Status: proto.StatusInterrupted,
		UpdatedAt: now.Add(-time.Minute)}
	return h, st, &session, &now
}

func rapidSetRow(st *recoveryStore, edit func(*db.TodoRecoveryState)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	row := st.rows["task-1"]
	edit(&row)
	st.rows["task-1"] = row
}

func rapidCounts(h *fakeHost) (reports, resumes, feed int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.reports), len(h.resumes), len(h.feed)
}

func rapidLastReport(h *fakeHost) db.TodoRecoveryState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reports[len(h.reports)-1]
}

func lastRecoveredOrZero(rec db.TodoRecoveryState) time.Time {
	if rec.LastRecoveredAt == nil {
		return time.Time{}
	}
	return *rec.LastRecoveredAt
}

// rapidRecoveryState is one mutable recovery rig for the sweep state machine.
type rapidRecoveryState struct {
	tb      rapidRecoveryTB
	h       *fakeHost
	st      *recoveryStore
	session *proto.Session
	now     time.Time
	sends   int
	sendErr bool
	tick    int
}

func rapidNewRecoveryState(outer *testing.T, tb rapidRecoveryTB) *rapidRecoveryState {
	outer.Helper()
	h, st, session, nowp := rapidRecoveryRig(outer)
	s := &rapidRecoveryState{tb: tb, h: h, st: st, session: session, now: *nowp, tick: 1}
	h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		s.sends++
		if target != "mac" || method != assistantwire.DeviceSessionSend {
			tb.Fatalf("unexpected device call %s %s", target, method)
		}
		if s.sendErr {
			return nil, errors.New("send failed")
		}
		return nil, nil
	})
	return s
}

func (s *rapidRecoveryState) fresh(restartCause bool) {
	s.session.MachineID, s.session.SessionID = "mac", "s-1"
	s.session.Status = proto.StatusInterrupted
	s.session.State = ""
	s.session.PendingInteractions = 0
	s.session.Capabilities = nil
	if restartCause {
		s.session.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
	}
	s.session.UpdatedAt = s.now.Add(time.Duration(s.tick) * time.Minute)
	s.tick++
	s.h.SetDevices(assistantwire.Device{ID: "mac", Online: true, Reachable: true})
	s.h.notReady = false
	s.h.asked = nil
	s.h.starting = nil
	s.h.approval = nil
	s.h.taskErr = nil
	s.h.receipt = false
	s.h.unknown = false
	s.h.stopped = false
	s.sendErr = false
}

func (s *rapidRecoveryState) sessions(context.Context, string) ([]proto.Session, error) {
	return []proto.Session{*s.session}, nil
}

func (s *rapidRecoveryState) sweep(auto bool) error {
	return New(s.h).Sweep(context.Background(), auto, s.now, s.sessions)
}

func (s *rapidRecoveryState) cooldown(before db.TodoRecoveryState) bool {
	return before.OperationID == "" && before.RecoveryAttempts == 1 &&
		before.LastRecoveredAt != nil && s.now.Sub(*before.LastRecoveredAt) < time.Hour
}

// rapidRunRecoveryEvent executes one state-machine event and asserts the ledger invariants after it.
// Events 3-5 leave or act on a pending operation across steps, so the non-empty pending-operation
// invariants are exercised as well as the settled paths.
func rapidRunRecoveryEvent(tb rapidRecoveryTB, s *rapidRecoveryState, event int, advance time.Duration, restartCause bool, hits map[string]int) {
	tb.Helper()
	before := s.st.row("task-1")
	reportsBefore, resumesBefore, feedBefore := rapidCounts(s.h)
	sendsBefore := s.sends
	noAction := func(err error) {
		tb.Helper()
		after := s.st.row("task-1")
		reports, resumes, feed := rapidCounts(s.h)
		if err != nil || after.RecoveryAttempts != before.RecoveryAttempts || reports != reportsBefore ||
			resumes != resumesBefore || feed != feedBefore || s.sends != sendsBefore ||
			after.OperationID != "" || after.ReportReason != "" {
			tb.Fatalf("expected no action: err %v row %+v reports %d resumes %d feed %d sends %d",
				err, after, reports-reportsBefore, resumes-resumesBefore, feed-feedBefore, s.sends-sendsBefore)
		}
	}
	capReport := func(err error) {
		tb.Helper()
		after := s.st.row("task-1")
		reports, resumes, feed := rapidCounts(s.h)
		if err != nil || after.RecoveryAttempts != before.RecoveryAttempts || reports-reportsBefore != 1 ||
			resumes != resumesBefore || feed != feedBefore || s.sends != sendsBefore ||
			after.OperationID != "" || after.ReportReason != "" {
			tb.Fatalf("cap report mismatch: err %v row %+v reports %d sends %d",
				err, after, reports-reportsBefore, s.sends-sendsBefore)
		}
		if !strings.Contains(rapidLastReport(s.h).ReportReason, "2-attempt limit") {
			tb.Fatalf("cap report reason = %q", rapidLastReport(s.h).ReportReason)
		}
		if hits != nil {
			hits["cap_report"]++
		}
	}

	switch event {
	case 0: // live auto-resume sweep with a fresh interruption, or retry a pending intent
		if before.OperationID != "" {
			s.sendErr = false
			s.h.receipt = false
			s.h.unknown = false
			s.h.stopped = false
			err := s.sweep(true)
			after := s.st.row("task-1")
			reports, resumes, feed := rapidCounts(s.h)
			if err != nil || after.RecoveryAttempts != before.RecoveryAttempts+1 || after.OperationID != "" ||
				after.ReportReason != "" || s.sends-sendsBefore != 1 || reports != reportsBefore ||
				resumes != resumesBefore || feed-feedBefore != 1 {
				tb.Fatalf("pending retry mismatch: err %v row %+v sends %d reports %d feed %d",
					err, after, s.sends-sendsBefore, reports-reportsBefore, feed-feedBefore)
			}
			if after.LastRecoveredAt == nil || !after.LastRecoveredAt.Equal(s.now) {
				tb.Fatalf("pending retry LastRecoveredAt = %v, want %v", after.LastRecoveredAt, s.now)
			}
			if hits != nil {
				hits["pending_retry_settled"]++
			}
			break
		}
		s.fresh(restartCause)
		err := s.sweep(true)
		after := s.st.row("task-1")
		attempts := after.RecoveryAttempts - before.RecoveryAttempts
		reports, resumes, feed := rapidCounts(s.h)
		switch {
		case before.RecoveryAttempts >= 2:
			capReport(err)
		case s.cooldown(before):
			noAction(err)
			if hits != nil {
				hits["cooldown_suppressed"]++
			}
		default:
			if err != nil || attempts != 1 || s.sends-sendsBefore != 1 || reports-reportsBefore != 0 ||
				feed-feedBefore != 1 || resumes-resumesBefore != 0 || after.OperationID != "" || after.ReportReason != "" {
				tb.Fatalf("live resume mismatch: err %v attempts %d sends %d reports %d feed %d row %+v",
					err, attempts, s.sends-sendsBefore, reports-reportsBefore, feed-feedBefore, after)
			}
			if after.LastRecoveredAt == nil || !after.LastRecoveredAt.Equal(s.now) {
				tb.Fatalf("LastRecoveredAt = %v, want %v", after.LastRecoveredAt, s.now)
			}
			if hits != nil {
				hits["live_resume"]++
			}
		}
	case 1: // report-only sweep always reports the generic reason (and clears a pending intent)
		if before.OperationID == "" {
			s.fresh(restartCause)
		} else {
			s.sendErr = false
			s.h.receipt = false
			s.h.unknown = false
			s.h.stopped = false
		}
		err := s.sweep(false)
		after := s.st.row("task-1")
		reports, resumes, feed := rapidCounts(s.h)
		if err != nil || after.RecoveryAttempts != before.RecoveryAttempts ||
			reports-reportsBefore != 1 || s.sends != sendsBefore || resumes != resumesBefore || feed != feedBefore ||
			after.OperationID != "" || after.ReportReason != "" {
			tb.Fatalf("report-only mismatch: err %v attempts %d->%d reports %d sends %d row %+v",
				err, before.RecoveryAttempts, after.RecoveryAttempts, reports-reportsBefore, s.sends-sendsBefore, after)
		}
		if !strings.Contains(rapidLastReport(s.h).ReportReason, "Supervisor review is required") {
			tb.Fatalf("report reason = %q", rapidLastReport(s.h).ReportReason)
		}
		if hits != nil {
			hits["report_auto_off"]++
		}
	case 2: // advance past the cooldown window
		s.now = s.now.Add(advance)
		if hits != nil {
			hits["advance_time"]++
		}
	case 3: // leave a refused intent pending, or retain an existing pending operation
		if before.OperationID != "" {
			s.sendErr = true
			s.h.receipt = false
			s.h.unknown = false
			s.h.stopped = false
			err := s.sweep(true)
			after := s.st.row("task-1")
			reports, resumes, feed := rapidCounts(s.h)
			if err == nil || after.RecoveryAttempts != before.RecoveryAttempts ||
				after.OperationID == "" || after.OperationID != before.OperationID || after.ReportReason != "" ||
				s.sends-sendsBefore != 1 || reports != reportsBefore || resumes != resumesBefore || feed != feedBefore {
				tb.Fatalf("pending retain mismatch: err %v row %+v sends %d reports %d",
					err, after, s.sends-sendsBefore, reports-reportsBefore)
			}
			if hits != nil {
				hits["pending_retry_refused"]++
			}
			break
		}
		if before.RecoveryAttempts >= 2 {
			return
		}
		if s.cooldown(before) {
			s.now = s.now.Add(2 * time.Hour)
		}
		s.fresh(restartCause)
		s.sendErr = true
		s.h.receipt = false
		s.h.unknown = false
		s.h.stopped = false
		err := s.sweep(true)
		after := s.st.row("task-1")
		reports, resumes, feed := rapidCounts(s.h)
		if err == nil || after.RecoveryAttempts != before.RecoveryAttempts || after.OperationID == "" ||
			after.ReportReason != "" || s.sends-sendsBefore != 1 || reports != reportsBefore ||
			resumes != resumesBefore || feed != feedBefore {
			tb.Fatalf("leave pending mismatch: err %v row %+v sends %d reports %d",
				err, after, s.sends-sendsBefore, reports-reportsBefore)
		}
		if hits != nil {
			hits["refused_intent_kept"]++
		}
	case 4: // receipt settles a pending operation, else an unknown-outcome send spends the attempt
		if before.OperationID != "" {
			s.h.receipt = true
			s.sendErr = false
			s.h.unknown = false
			s.h.stopped = false
			err := s.sweep(true)
			after := s.st.row("task-1")
			reports, resumes, feed := rapidCounts(s.h)
			if err != nil || after.RecoveryAttempts != before.RecoveryAttempts+1 || after.OperationID != "" ||
				after.ReportReason != "" || s.sends != sendsBefore || reports != reportsBefore ||
				resumes != resumesBefore || feed != feedBefore {
				tb.Fatalf("receipt settle mismatch: err %v row %+v sends %d reports %d",
					err, after, s.sends-sendsBefore, reports-reportsBefore)
			}
			if hits != nil {
				hits["receipt_landed"]++
			}
			break
		}
		s.fresh(restartCause)
		s.sendErr = true
		s.h.unknown = true
		s.h.stopped = false
		s.h.receipt = false
		err := s.sweep(true)
		after := s.st.row("task-1")
		reports, resumes, feed := rapidCounts(s.h)
		switch {
		case before.RecoveryAttempts >= 2:
			capReport(err)
		case s.cooldown(before):
			noAction(err)
		default:
			if err == nil || after.RecoveryAttempts != before.RecoveryAttempts+1 || after.OperationID != "" ||
				after.ReportReason != "" || s.sends-sendsBefore != 1 || reports != reportsBefore ||
				resumes != resumesBefore || feed != feedBefore {
				tb.Fatalf("unknown send mismatch: err %v row %+v sends %d reports %d",
					err, after, s.sends-sendsBefore, reports-reportsBefore)
			}
			if hits != nil {
				hits["unknown_send_spent"]++
			}
		}
	case 5: // stale pending operation settles when the epoch moves, else stopped Agent resumes
		if before.OperationID != "" {
			s.session.UpdatedAt = s.now.Add(time.Hour)
			s.sendErr = false
			s.h.receipt = false
			s.h.unknown = false
			s.h.stopped = false
			err := s.sweep(true)
			after := s.st.row("task-1")
			reports, resumes, feed := rapidCounts(s.h)
			if err != nil || after.OperationID != "" || after.RecoveryAttempts != before.RecoveryAttempts ||
				reports != reportsBefore || s.sends != sendsBefore || resumes != resumesBefore || feed != feedBefore {
				tb.Fatalf("stale settle mismatch: err %v row %+v reports %d sends %d",
					err, after, reports-reportsBefore, s.sends-sendsBefore)
			}
			if hits != nil {
				hits["stale_intent_cleared"]++
			}
			break
		}
		s.fresh(restartCause)
		s.h.stopped = true
		s.sendErr = false
		s.h.receipt = false
		s.h.unknown = false
		err := s.sweep(true)
		after := s.st.row("task-1")
		reports, resumes, feed := rapidCounts(s.h)
		switch {
		case before.RecoveryAttempts >= 2:
			capReport(err)
		case s.cooldown(before):
			noAction(err)
		default:
			if err != nil || after.RecoveryAttempts != before.RecoveryAttempts+1 || resumes-resumesBefore != 1 ||
				s.sends != sendsBefore || reports != reportsBefore || feed != feedBefore ||
				after.OperationID != "" || after.ReportReason != "" {
				tb.Fatalf("stopped resume mismatch: err %v row %+v resumes %d sends %d",
					err, after, resumes-resumesBefore, s.sends-sendsBefore)
			}
			if hits != nil {
				hits["stopped_resume"]++
			}
		}
	}

	after := s.st.row("task-1")
	if after.RecoveryAttempts > 2 {
		tb.Fatalf("attempts exceeded limit: %d", after.RecoveryAttempts)
	}
	if after.OperationID != "" && after.ReportReason != "" {
		tb.Fatalf("row has both operation and report reason: %+v", after)
	}
	if after.OperationID != "" && before.OperationID != "" && after.OperationID != before.OperationID {
		tb.Fatalf("pending operation changed identity: %q -> %q", before.OperationID, after.OperationID)
	}
	if after.RecoveryAttempts < before.RecoveryAttempts {
		tb.Fatalf("attempts decreased: %d -> %d", before.RecoveryAttempts, after.RecoveryAttempts)
	}
	if hits != nil && after.OperationID != "" {
		hits["pending_observed"]++
	}
}

func TestRapidRecoverySweepStateMachine(t *testing.T) {
	outer := t
	hits := map[string]int{}
	scripts := [][]int{
		{0, 0, 1, 2, 0, 0}, // live resume, cooldown suppress, report-only, advance, second resume, cap report
		{3, 3, 4},          // leave pending, retain the same operation id, receipt settles
		{3, 5},             // leave pending, stale epoch clears it
		{3, 0},             // leave pending, retry settles it
		{3, 1},             // leave pending, report-only clears it
		{4},                // unknown send spends the attempt
		{5},                // stopped Agent resumes
	}
	for _, script := range scripts {
		s := rapidNewRecoveryState(outer, t)
		for i, event := range script {
			rapidRunRecoveryEvent(t, s, event, 90*time.Minute, i%2 == 0, hits)
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		s := rapidNewRecoveryState(outer, t)
		steps := rapid.IntRange(6, 16).Draw(t, "steps")
		for step := 0; step < steps; step++ {
			event := rapid.IntRange(0, 5).Draw(t, fmt.Sprintf("event_%d", step))
			advance := time.Duration(rapid.IntRange(61, 180).Draw(t, "advance")) * time.Minute
			rapidRunRecoveryEvent(t, s, event, advance, rapid.Bool().Draw(t, "restart_cause"), nil)
		}
	})
	for _, key := range []string{"live_resume", "stopped_resume", "report_auto_off", "cap_report",
		"cooldown_suppressed", "refused_intent_kept", "receipt_landed", "unknown_send_spent",
		"stale_intent_cleared", "pending_observed", "pending_retry_refused", "pending_retry_settled"} {
		if hits[key] == 0 {
			t.Fatalf("branch %q was never exercised by the deterministic scripts", key)
		}
	}
}

func rapidRunBlockerCase(outer *testing.T, tb rapidRecoveryTB, blocker int, hits map[string]int) {
	tb.Helper()
	h, st, session, nowp := rapidRecoveryRig(outer)
	now := *nowp
	session.UpdatedAt = now.Add(-time.Minute)
	sessions := func(context.Context, string) ([]proto.Session, error) { return []proto.Session{*session}, nil }
	var key string
	switch blocker {
	case 0:
		h.notReady = true
		key = "not_ready"
	case 1:
		h.starting = map[string]bool{"task-1": true}
		key = "start_on_way"
	case 2:
		h.asked = map[string]bool{"task-1": true}
		key = "open_ask"
	case 3:
		h.SetDevices(assistantwire.Device{ID: "mac"})
		key = "unreachable"
	case 4:
		session.State = proto.StateNeedsYou
		key = "needs_you"
	case 5:
		h.approval = map[string]bool{"mac/s-1": true}
		key = "approval"
	default:
		sessions = func(context.Context, string) ([]proto.Session, error) {
			return nil, errors.New("inventory not read yet")
		}
		key = "inventory_error"
	}
	sends := 0
	h.HandleCalls(func(context.Context, string, string, any) (any, error) {
		sends++
		return nil, nil
	})
	if err := New(h).Sweep(context.Background(), true, now, sessions); err != nil {
		tb.Fatalf("sweep error: %v", err)
	}
	rec := st.row("task-1")
	reports, resumes, feed := rapidCounts(h)
	if sends != 0 || reports != 0 || resumes != 0 || feed != 0 ||
		rec.RecoveryAttempts != 0 || rec.OperationID != "" || rec.ReportReason != "" {
		tb.Fatalf("blocked sweep acted: sends %d reports %d resumes %d feed %d row %+v",
			sends, reports, resumes, feed, rec)
	}
	if hits != nil {
		hits[key]++
	}
}

func TestRapidRecoveryBlockers(t *testing.T) {
	outer := t
	hits := map[string]int{}
	for blocker := 0; blocker <= 6; blocker++ {
		rapidRunBlockerCase(t, t, blocker, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidRunBlockerCase(outer, t, rapid.IntRange(0, 6).Draw(t, "blocker"), nil)
	})
	for _, key := range []string{"not_ready", "start_on_way", "open_ask", "unreachable", "needs_you",
		"approval", "inventory_error"} {
		if hits[key] == 0 {
			t.Fatalf("blocker %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidRunReportReasonCase(outer *testing.T, tb rapidRecoveryTB, reasonCase int, hits map[string]int) {
	tb.Helper()
	h, st, session, nowp := rapidRecoveryRig(outer)
	now := *nowp
	auto := true
	sessions := func(context.Context, string) ([]proto.Session, error) { return []proto.Session{*session}, nil }
	var wantReason, key string
	switch reasonCase {
	case 0:
		auto = false
		wantReason, key = "Supervisor review is required", "auto_off"
	case 1:
		rapidSetRow(st, func(r *db.TodoRecoveryState) { r.RecoveryAttempts = 2 })
		wantReason, key = "2-attempt limit", "attempt_limit"
	case 2:
		sessions = func(context.Context, string) ([]proto.Session, error) { return nil, nil }
		wantReason, key = "missing from its computer", "missing_session"
	default:
		session.Status = proto.StatusIdle
		session.Capabilities = nil
		wantReason, key = "went idle after a manager restart", "manager_idle"
	}
	sends := 0
	h.HandleCalls(func(context.Context, string, string, any) (any, error) {
		sends++
		return nil, nil
	})
	before := st.row("task-1")
	if err := New(h).Sweep(context.Background(), auto, now, sessions); err != nil {
		tb.Fatalf("sweep error: %v", err)
	}
	rec := st.row("task-1")
	reports, resumes, feed := rapidCounts(h)
	if sends != 0 || resumes != 0 || feed != 0 || reports != 1 {
		tb.Fatalf("report path acted: sends %d reports %d resumes %d feed %d", sends, reports, resumes, feed)
	}
	report := rapidLastReport(h)
	if !strings.Contains(report.ReportReason, wantReason) {
		tb.Fatalf("ReportReason = %q, want it to contain %q", report.ReportReason, wantReason)
	}
	if report.OperationID == "" || report.RecoveryAttempts != before.RecoveryAttempts {
		tb.Fatalf("report = %+v, want operation and unchanged attempts", report)
	}
	if rec.RecoveryAttempts != before.RecoveryAttempts || rec.OperationID != "" || rec.ReportReason != "" {
		tb.Fatalf("settled row = %+v, want attempts %d and cleared intent", rec, before.RecoveryAttempts)
	}
	if hits != nil {
		hits[key]++
	}
}

func TestRapidRecoveryReportReasons(t *testing.T) {
	outer := t
	hits := map[string]int{}
	for reasonCase := 0; reasonCase <= 3; reasonCase++ {
		rapidRunReportReasonCase(t, t, reasonCase, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidRunReportReasonCase(outer, t, rapid.IntRange(0, 3).Draw(t, "reason_case"), nil)
	})
	for _, key := range []string{"auto_off", "attempt_limit", "missing_session", "manager_idle"} {
		if hits[key] == 0 {
			t.Fatalf("report reason %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidCheckCheckpointCase(outer *testing.T, tb rapidRecoveryTB, todo, machine, session, boot string, hits map[string]int) {
	tb.Helper()
	h := &fakeHost{FakeBase: platformtest.NewBase(outer)}
	st := newRecoveryStore()
	h.SetStore(st)
	if err := New(h).RecordSupervisedTaskActive(context.Background(), todo, machine, session, boot); err != nil {
		tb.Fatalf("RecordSupervisedTaskActive: %v", err)
	}
	active := todo == "task-1" && machine == "mac" && session == "s-1"
	if active {
		want := db.TodoRecoveryState{TodoID: todo, MachineID: machine, SessionID: session, LastActiveBootEpoch: boot}
		if len(st.recorded) != 1 || st.recorded[0] != want {
			tb.Fatalf("recorded = %+v, want [%+v]", st.recorded, want)
		}
		if hits != nil {
			hits["recorded"]++
		}
	} else {
		if len(st.recorded) != 0 {
			tb.Fatalf("inactive agent recorded: %+v", st.recorded)
		}
		if hits != nil {
			hits["skipped"]++
		}
	}
	if err := New(h).ResetSupervisedTaskRecovery(context.Background(), todo); err != nil {
		tb.Fatalf("ResetSupervisedTaskRecovery: %v", err)
	}
	if len(st.resets) != 1 || st.resets[0] != todo {
		tb.Fatalf("resets = %v, want [%q]", st.resets, todo)
	}
}

func TestRapidRecoveryCheckpointAndReset(t *testing.T) {
	outer := t
	hits := map[string]int{}
	for _, witness := range []struct {
		todo, machine, session, boot string
	}{
		{"task-1", "mac", "s-1", "boot-a"},
		{"task-1", "mac", "s-1", ""},
		{"task-2", "mac", "s-1", "boot-a"},
		{"task-1", "pc", "s-1", "boot-a"},
		{"task-1", "mac", "s-2", "boot-a"},
		{"", "", "", ""},
	} {
		rapidCheckCheckpointCase(t, t, witness.todo, witness.machine, witness.session, witness.boot, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidCheckCheckpointCase(outer, t,
			rapid.SampledFrom([]string{"task-1", "task-2", ""}).Draw(t, "todo"),
			rapid.SampledFrom([]string{"mac", "pc", ""}).Draw(t, "machine"),
			rapid.SampledFrom([]string{"s-1", "s-2", ""}).Draw(t, "session"),
			rapid.SampledFrom([]string{"boot-a", "boot-b", ""}).Draw(t, "boot"),
			nil)
	})
	for _, key := range []string{"recorded", "skipped"} {
		if hits[key] == 0 {
			t.Fatalf("checkpoint branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

// rapidConcurrentStore models the production ledger's two guards: an exclusive background lease
// (AcquireManagerBackgroundLease returns nil while held) and a compare-and-swap on the full row
// state (UpdateTodoRecoveryState in internal/db/todo_recovery.go compares boot epoch, attempts,
// last_recovered_at, interrupt_epoch, operation_id and report_reason, not only operation_id).
// enforceLease=false models a lease that expired mid-sweep so the CAS alone must keep one winner.
type rapidConcurrentStore struct {
	*recoveryStore
	enforceLease bool
	leaseMu      sync.Mutex
	held         bool
}

func (s *rapidConcurrentStore) AcquireManagerBackgroundLease(_ context.Context, name, holder string, _ time.Duration) (*db.ManagerBackgroundLease, error) {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	if s.enforceLease && s.held {
		return nil, nil
	}
	s.held = true
	return &db.ManagerBackgroundLease{Name: name, Holder: holder}, nil
}

func (s *rapidConcurrentStore) CheckManagerBackgroundLease(context.Context, *db.ManagerBackgroundLease, time.Duration) error {
	return nil
}

func (s *rapidConcurrentStore) ReleaseManagerBackgroundLease(_ context.Context, lease *db.ManagerBackgroundLease) error {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	if lease != nil {
		s.held = false
	}
	return nil
}

func (s *rapidConcurrentStore) UpdateTodoRecoveryState(_ context.Context, before, after db.TodoRecoveryState) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.rows[before.TodoID]
	same := cur.OperationID == before.OperationID &&
		cur.RecoveryAttempts == before.RecoveryAttempts &&
		cur.LastActiveBootEpoch == before.LastActiveBootEpoch &&
		cur.InterruptEpoch == before.InterruptEpoch &&
		cur.ReportReason == before.ReportReason &&
		(cur.LastRecoveredAt == nil) == (before.LastRecoveredAt == nil) &&
		(cur.LastRecoveredAt == nil || cur.LastRecoveredAt.Equal(*before.LastRecoveredAt))
	if !same {
		return false, nil
	}
	s.rows[after.TodoID] = after
	return true, nil
}

func rapidRunConcurrentSweepCase(outer *testing.T, tb rapidRecoveryTB, auto, enforceLease bool, workers int, hits map[string]int) {
	tb.Helper()
	h, st, session, nowp := rapidRecoveryRig(outer)
	now := *nowp
	session.UpdatedAt = now.Add(-time.Minute)
	store := &rapidConcurrentStore{recoveryStore: st, enforceLease: enforceLease}
	h.SetStore(store)
	sessions := func(context.Context, string) ([]proto.Session, error) { return []proto.Session{*session}, nil }
	var sends atomic.Int64
	var opMu sync.Mutex
	ops := map[string]int{}
	h.HandleCalls(func(_ context.Context, _, _ string, params any) (any, error) {
		sends.Add(1)
		op, _ := params.(map[string]any)["client_msg_id"].(string)
		opMu.Lock()
		ops[op]++
		opMu.Unlock()
		return nil, nil
	})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	start := make(chan struct{})
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- New(h).Sweep(context.Background(), auto, now, sessions)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			tb.Fatalf("concurrent sweep error: %v", err)
		}
	}
	rec := st.row("task-1")
	reports, resumes, feed := rapidCounts(h)
	if auto {
		gotSends := sends.Load()
		if enforceLease {
			if gotSends != 1 || feed != 1 {
				tb.Fatalf("lease-serialized auto resume: sends %d feed %d, want 1/1", gotSends, feed)
			}
			if hits != nil {
				hits["auto_lease_single_winner"]++
			}
		} else {
			// A lease that expired mid-sweep lets another sweep replay the same pending intent; the
			// operation id stays identical so the node can deduplicate it, and only one settlement wins.
			if gotSends < 1 || gotSends > int64(workers) || feed != int(gotSends) {
				tb.Fatalf("replayed auto resume: sends %d feed %d workers %d", gotSends, feed, workers)
			}
			opMu.Lock()
			distinct := len(ops)
			for op := range ops {
				if op == "" {
					tb.Errorf("replayed send has empty operation id")
				}
			}
			opMu.Unlock()
			if distinct != 1 {
				tb.Fatalf("replayed sends used %d operation ids: %v", distinct, ops)
			}
			if hits != nil {
				hits["auto_replay_same_operation"]++
			}
		}
		if rec.RecoveryAttempts != 1 || reports != 0 || resumes != 0 ||
			rec.OperationID != "" || rec.ReportReason != "" {
			tb.Fatalf("concurrent auto resume row: attempts %d reports %d resumes %d row %+v",
				rec.RecoveryAttempts, reports, resumes, rec)
		}
		return
	}
	if sends.Load() != 0 {
		tb.Fatalf("report-only sweep sent %d times", sends.Load())
	}
	maxReports := workers
	if enforceLease {
		maxReports = 1
	}
	if rec.RecoveryAttempts != 0 || reports < 1 || reports > maxReports ||
		rec.OperationID != "" || rec.ReportReason != "" {
		tb.Fatalf("concurrent report-only: attempts %d reports %d workers %d lease %t row %+v",
			rec.RecoveryAttempts, reports, workers, enforceLease, rec)
	}
	if hits != nil {
		if enforceLease {
			hits["lease_single_report"]++
		} else {
			hits["cas_report_only"]++
		}
	}
}

func TestRapidRecoveryConcurrentSweeps(t *testing.T) {
	outer := t
	hits := map[string]int{}
	for _, auto := range []bool{true, false} {
		for _, enforceLease := range []bool{true, false} {
			rapidRunConcurrentSweepCase(t, t, auto, enforceLease, 4, hits)
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidRunConcurrentSweepCase(outer, t,
			rapid.Bool().Draw(t, "auto"),
			rapid.Bool().Draw(t, "enforce_lease"),
			rapid.IntRange(2, 8).Draw(t, "workers"),
			nil)
	})
	for _, key := range []string{"auto_lease_single_winner", "auto_replay_same_operation", "lease_single_report", "cas_report_only"} {
		if hits[key] == 0 {
			t.Fatalf("concurrent branch %q was not exercised by the deterministic witnesses", key)
		}
	}
}

type rapidGuardStore struct {
	*recoveryStore
	acquire func() (*db.ManagerBackgroundLease, error)
	listErr error
}

func (s *rapidGuardStore) AcquireManagerBackgroundLease(context.Context, string, string, time.Duration) (*db.ManagerBackgroundLease, error) {
	return s.acquire()
}

func (s *rapidGuardStore) ListTodoRecoveryStates(ctx context.Context) ([]db.TodoRecoveryState, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.recoveryStore.ListTodoRecoveryStates(ctx)
}

func rapidRunGuardCase(outer *testing.T, tb rapidRecoveryTB, guardCase int, hits map[string]int) {
	tb.Helper()
	h, st, session, nowp := rapidRecoveryRig(outer)
	now := *nowp
	session.UpdatedAt = now.Add(-time.Minute)
	sessions := func(context.Context, string) ([]proto.Session, error) { return []proto.Session{*session}, nil }
	var key string
	switch guardCase {
	case 0:
		h.SetStore(nil)
		if err := New(h).RecordSupervisedTaskActive(context.Background(), "task-1", "mac", "s-1", "boot"); err != nil {
			tb.Fatalf("RecordSupervisedTaskActive without store: %v", err)
		}
		if err := New(h).ResetSupervisedTaskRecovery(context.Background(), "task-1"); err != nil {
			tb.Fatalf("ResetSupervisedTaskRecovery without store: %v", err)
		}
		if err := New(h).Sweep(context.Background(), true, now, sessions); err != nil {
			tb.Fatalf("Sweep without store: %v", err)
		}
		key = "no_store"
	case 1:
		h.SetStore(&rapidGuardStore{recoveryStore: st, acquire: func() (*db.ManagerBackgroundLease, error) {
			return nil, nil
		}})
		if err := New(h).Sweep(context.Background(), true, now, sessions); err != nil {
			tb.Fatalf("Sweep with held lease: %v", err)
		}
		if rec := st.row("task-1"); rec.RecoveryAttempts != 0 || rec.OperationID != "" {
			tb.Fatalf("held lease still acted: %+v", rec)
		}
		key = "lease_held"
	case 2:
		wantErr := errors.New("lease unavailable")
		h.SetStore(&rapidGuardStore{recoveryStore: st, acquire: func() (*db.ManagerBackgroundLease, error) {
			return nil, wantErr
		}})
		if err := New(h).Sweep(context.Background(), true, now, sessions); !errors.Is(err, wantErr) {
			tb.Fatalf("Sweep lease error = %v, want %v", err, wantErr)
		}
		key = "lease_error"
	default:
		wantErr := errors.New("list unavailable")
		h.SetStore(&rapidGuardStore{recoveryStore: st,
			acquire: func() (*db.ManagerBackgroundLease, error) {
				return &db.ManagerBackgroundLease{Name: "n", Holder: "h"}, nil
			},
			listErr: wantErr,
		})
		if err := New(h).Sweep(context.Background(), true, now, sessions); !errors.Is(err, wantErr) {
			tb.Fatalf("Sweep list error = %v, want %v", err, wantErr)
		}
		key = "list_error"
	}
	if hits != nil {
		hits[key]++
	}
}

func TestRapidRecoveryNoStoreOrLease(t *testing.T) {
	outer := t
	hits := map[string]int{}
	for guardCase := 0; guardCase <= 3; guardCase++ {
		rapidRunGuardCase(t, t, guardCase, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidRunGuardCase(outer, t, rapid.IntRange(0, 3).Draw(t, "case"), nil)
	})
	for _, key := range []string{"no_store", "lease_held", "lease_error", "list_error"} {
		if hits[key] == 0 {
			t.Fatalf("branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}
