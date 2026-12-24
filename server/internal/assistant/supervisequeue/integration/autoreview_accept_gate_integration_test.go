package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type reviewDispositionRecord struct {
	Kind            string `json:"kind"`
	Reason          string `json:"reason"`
	OwnerDecisionID string `json:"owner_decision_id"`
	ReviewID        string `json:"review_id"`
}

func (s *autoReviewStore) ListTodoDecisions(_ context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoDecisionRow
	for _, d := range s.decisions {
		if d.TodoID == todoID && (all || d.SupersededBy == "") {
			out = append(out, d)
		}
	}
	return out, nil
}

func (s *autoReviewStore) TodoRowForReview(_ context.Context, todoID string) (db.TodoRow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.todos {
		if row.ID == todoID {
			return row, true, nil
		}
	}
	return db.TodoRow{}, false, nil
}

func (s *autoReviewStore) TodoSupervisionForReview(_ context.Context, todoID string) (db.TodoSupervisionRow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.supervision {
		if row.TodoID == todoID {
			row.AutoReview, row.Reviews = slices.Clone(row.AutoReview), slices.Clone(row.Reviews)
			return row, true, nil
		}
	}
	return db.TodoSupervisionRow{}, false, nil
}

func (s *autoReviewStore) TodoDecisionsForReview(_ context.Context, todoID string) ([]db.TodoDecisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoDecisionRow
	for _, d := range s.decisions {
		if d.TodoID == todoID && d.SupersededBy == "" {
			out = append(out, d)
		}
	}
	return out, nil
}

func (s *autoReviewStore) ReviewTodo(ctx context.Context, id, reason string, accepted bool, now time.Time, review *db.TodoSupervisionRow, _ *db.FeedRow, expected db.TodoReviewGuard, guard func() error) (*db.TodoRow, bool, error) {
	if expected.CheckTx != nil {
		if err := expected.CheckTx(ctx, s); err != nil {
			return nil, false, err
		}
	}
	if expected.PriorSupervisionAt != nil {
		cur, ok, _ := s.TodoSupervisionForReview(ctx, id)
		if !ok || !cur.UpdatedAt.Equal(expected.PriorSupervisionAt.Truncate(time.Microsecond)) {
			return nil, false, db.ErrTodoSupervisionChanged
		}
	}
	if guard != nil {
		if err := guard(); err != nil {
			return nil, false, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if review != nil {
		review.AutoReview, review.Reviews = slices.Clone(review.AutoReview), slices.Clone(review.Reviews)
		found := false
		for i := range s.supervision {
			if s.supervision[i].TodoID == id {
				s.supervision[i], found = *review, true
				break
			}
		}
		if !found {
			s.supervision = append(s.supervision, *review)
		}
	}
	var row db.TodoRow
	for i := range s.todos {
		if s.todos[i].ID == id {
			if accepted {
				done := now
				s.todos[i].DoneAt, s.todos[i].DoneBy, s.todos[i].DoneReason = &done, db.DoneByReview, reason
			}
			if target := strings.TrimSpace(expected.CoveredBy); target != "" {
				s.todos[i].CoveredBy = target
			}
			row = s.todos[i]
		}
	}
	return &row, true, nil
}

func autoReviewAcceptWorker(now time.Time) proto.Session {
	return proto.Session{
		SessionID: arWorkerSess, MachineID: "box", Cwd: arWorktree, WorkspaceCwd: arWorktree,
		RepoRoot: arRepoRoot, Worktree: arWorktree, Launcher: "claude", Agent: "claude",
		Model: "claude-opus-5-5", Status: proto.StatusIdle, UpdatedAt: now,
	}
}

func autoReviewSeed(t *testing.T, id, state string, started, deadline, ended time.Time, outcome assistantwire.AutoReviewOutcome, errText string, round int) json.RawMessage {
	t.Helper()
	doc := map[string]any{
		"id": id, "state": state, "work": started.Format(time.RFC3339Nano), "round": round,
		"machine_id": "box", "cwd": arWorktree, "launcher": "codex", "model": "gpt-5",
		"started_at": started, "outcome": outcome, "error": errText,
	}
	if !deadline.IsZero() {
		doc["deadline_at"] = deadline
	}
	if !ended.IsZero() {
		doc["ended_at"] = ended
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func acceptAutoReview(t *testing.T, svc *assistant.Service, args map[string]any) (string, bool) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: arMainConv, Name: "task_review", Arguments: raw})
	var parts []string
	for _, c := range res.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n"), res.IsError
}

func autoReviewAcceptChecks() []map[string]any {
	return []map[string]any{{"criterion": "Unit tests pass", "met": true, "evidence": "go test ./... passed"}}
}

func TestAutoReviewAcceptGateRefusesSilentAcceptance(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name     string
		state    string
		started  time.Time
		deadline time.Time
		ended    time.Time
		outcome  assistantwire.AutoReviewOutcome
		errText  string
		want     string
	}{
		{"running active", "running", now.Add(-time.Minute), now.Add(29 * time.Minute), time.Time{}, "", "", "independent auto-review is still running"},
		{"running expired", "running", now.Add(-2 * time.Hour), now.Add(-time.Hour), time.Time{}, "", "", "independent auto-review is still running"},
		{"failed current round", "failed", now.Add(-5 * time.Minute), time.Time{}, now.Add(-4 * time.Minute), assistantwire.AutoReviewOutcomeTimedOut, "review timeout", "independent auto-review is failed"},
		{"failed missing started_at", "failed", time.Time{}, time.Time{}, now.Add(-4 * time.Minute), assistantwire.AutoReviewOutcomeTimedOut, "review timeout", "independent auto-review is failed"},
		{"blocking current round", "blocking", now.Add(-5 * time.Minute), time.Time{}, now.Add(-4 * time.Minute), assistantwire.AutoReviewOutcomeBlocking, "", "independent auto-review is blocking"},
		{"blocking missing started_at", "blocking", time.Time{}, time.Time{}, now.Add(-4 * time.Minute), assistantwire.AutoReviewOutcomeBlocking, "", "independent auto-review is blocking"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := autoReviewSeed(t, "rv_"+strings.ReplaceAll(tc.name, " ", "_"), tc.state, tc.started, tc.deadline, tc.ended, tc.outcome, tc.errText, 0)
			svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
			text, failed := acceptAutoReview(t, svc, map[string]any{
				"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
			})
			if !failed || !strings.Contains(text, tc.want) {
				t.Fatalf("bare accepted was not refused with %q: isErr=%v text=%s", tc.want, failed, text)
			}
			ar, ok := st.persistedAutoReview(arTodoID)
			if !ok || ar["state"] != tc.state {
				t.Fatalf("refused acceptance mutated auto-review: %+v", ar)
			}
			if _, has := ar["error"]; tc.state == "failed" && !has {
				t.Fatalf("refused acceptance mutated auto-review error: %+v", ar)
			}
		})
	}
}

func TestAutoReviewAcceptGateAllowsExplicitDispositions(t *testing.T) {
	now := time.Now().UTC()
	failed := autoReviewSeed(t, "rv_failed", "failed", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute), assistantwire.AutoReviewOutcomeTimedOut, "timeout", 0)
	blocking := autoReviewSeedFindings(t, "rv_blocking", "blocking", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute), assistantwire.AutoReviewOutcomeBlocking, "", "P1 auth token refresh race in auth.go", 0)
	clean := autoReviewSeed(t, "rv_clean", "clean", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute), assistantwire.AutoReviewOutcomeClean, "", 0)

	t.Run("failed review with user_check", func(t *testing.T) {
		svc, _, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, failed)
		if text, isErr := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "user_check": true, "note": "owner verifies", "checks": autoReviewAcceptChecks(),
		}); isErr {
			t.Fatalf("user_check disposition refused: %s", text)
		}
	})
	t.Run("failed review with structured auto_review_waiver", func(t *testing.T) {
		svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, failed)
		text, isErr := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
			"auto_review_waiver": map[string]any{"reason": "reviewer timed out; manually verified the diff"},
		})
		if isErr {
			t.Fatalf("structured auto_review_waiver refused: %s", text)
		}
		wantDisposition(t, st, "auto_review_waiver", "rv_failed", "reviewer timed out; manually verified the diff")
	})
	t.Run("blocking review with linked follow-up and deferred scope", func(t *testing.T) {
		svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, blocking)
		st.mu.Lock()
		st.todos = append(st.todos, db.TodoRow{
			ID: "todo_ar_follow", Title: "Follow up auth token refresh race", PartOf: arTodoID, Origin: arMainConv,
			CreatedAt: now, UpdatedAt: now,
		})
		st.mu.Unlock()
		text, isErr := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "split remaining review findings",
			"deferred_scope": "Fix auth token refresh race", "follow_up_todo_id": "todo_ar_follow", "checks": autoReviewAcceptChecks(),
		})
		if isErr {
			t.Fatalf("linked follow-up disposition refused: %s", text)
		}
		wantDisposition(t, st, "linked_follow_up", "rv_blocking", "")
	})
	t.Run("clean review normal path", func(t *testing.T) {
		svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, clean)
		if text, isErr := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "verified clean review", "checks": autoReviewAcceptChecks(),
		}); isErr {
			t.Fatalf("clean review normal path refused: %s", text)
		}
		if raw := latestReviewRaw(t, st); strings.Contains(raw, "auto_review_disposition") {
			t.Fatalf("clean review should not record an override disposition: %s", raw)
		}
	})
	t.Run("skipped no-change normal path", func(t *testing.T) {
		skipped := autoReviewSeed(t, "rv_no_change", "skipped", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute), assistantwire.AutoReviewOutcomeSkipped, codereview.WhyNoChange, 0)
		svc, _, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, skipped)
		if text, isErr := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "no code change to review", "checks": autoReviewAcceptChecks(),
		}); isErr {
			t.Fatalf("skipped no-change review refused: %s", text)
		}
	})
	t.Run("historical failed no-change record allowed", func(t *testing.T) {
		legacy := autoReviewSeed(t, "rv_no_change_legacy", "failed", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute), assistantwire.AutoReviewOutcomeFailed, codereview.WhyNoChange, 0)
		svc, _, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, legacy)
		if text, isErr := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "historical no-change record", "checks": autoReviewAcceptChecks(),
		}); isErr {
			t.Fatalf("historical failed no-change record refused: %s", text)
		}
	})
	t.Run("cannot outcome normal path", func(t *testing.T) {
		svc, _, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, failed)
		if text, isErr := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "outcome": "cannot", "reason": "not possible", "note": "cannot complete",
		}); isErr {
			t.Fatalf("cannot outcome normal path refused: %s", text)
		}
	})
}

func latestReviewRaw(t *testing.T, st *autoReviewStore) string {
	t.Helper()
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, row := range st.supervision {
		if row.TodoID != arTodoID {
			continue
		}
		var reviews []json.RawMessage
		if err := json.Unmarshal(row.Reviews, &reviews); err != nil || len(reviews) == 0 {
			return ""
		}
		return string(reviews[len(reviews)-1])
	}
	return ""
}

func wantDisposition(t *testing.T, st *autoReviewStore, kind, reviewID, reason string) {
	t.Helper()
	var review struct {
		AutoReviewDisposition *reviewDispositionRecord `json:"auto_review_disposition"`
	}
	if raw := latestReviewRaw(t, st); raw != "" {
		if err := json.Unmarshal([]byte(raw), &review); err != nil {
			t.Fatalf("decode latest review: %v (%s)", err, raw)
		}
	}
	d := review.AutoReviewDisposition
	if d == nil || d.Kind != kind || d.ReviewID != reviewID || d.Reason != reason {
		t.Fatalf("auto_review_disposition = %+v, want kind=%s review_id=%s reason=%q (review=%s)", d, kind, reviewID, reason, latestReviewRaw(t, st))
	}
}

func TestAutoReviewAcceptGateRejectsUnverifiedOwnerDecisionAndOrdinaryReason(t *testing.T) {
	now := time.Now().UTC()
	blockingGroup := func(t *testing.T) (json.RawMessage, *assistant.Service, *autoReviewStore) {
		t.Helper()
		raw := autoReviewSeed(t, "rv_blocking", "blocking", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute), assistantwire.AutoReviewOutcomeBlocking, "", 0)
		svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
		return raw, svc, st
	}
	t.Run("ordinary conclusion reason is not a disposition", func(t *testing.T) {
		_, svc, _ := blockingGroup(t)
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "reason": "Result delivered", "note": "Result delivered", "checks": autoReviewAcceptChecks(),
		})
		if !failed || !strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("ordinary reason bypassed blocking review: isErr=%v text=%s", failed, text)
		}
	})
	t.Run("forged owner_delivery_decision_id is not a disposition", func(t *testing.T) {
		_, svc, _ := blockingGroup(t)
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "owner_delivery_decision_id": "dec_forged", "note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if !failed || !strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("forged owner decision bypassed blocking review: isErr=%v text=%s", failed, text)
		}
	})
	t.Run("low-trust agent decision is not a disposition", func(t *testing.T) {
		_, svc, st := blockingGroup(t)
		st.mu.Lock()
		st.decisions = append(st.decisions, db.TodoDecisionRow{
			ID: "dec_agent", TodoID: arTodoID, Choice: "accept delivery", Source: db.DecisionAgent, CreatedAt: now,
		})
		st.mu.Unlock()
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "owner_delivery_decision_id": "dec_agent", "note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if !failed || !strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("agent decision bypassed blocking review: isErr=%v text=%s", failed, text)
		}
	})
	t.Run("verified owner decision is accepted and persisted", func(t *testing.T) {
		_, svc, st := blockingGroup(t)
		st.mu.Lock()
		st.decisions = append(st.decisions, db.TodoDecisionRow{
			ID: "dec_owner", TodoID: arTodoID, Question: "Accept and close?",
			Choice: "confirm delivery and close", Source: db.DecisionCard, SourceMachine: "box", SourceSession: arMainConv,
			AskID: "todo:decision@round", CreatedAt: now.Add(-time.Minute),
		})
		st.mu.Unlock()
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "owner_delivery_decision_id": "dec_owner", "note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if failed {
			t.Fatalf("verified owner decision refused: %s", text)
		}
		var review struct {
			AutoReviewDisposition *reviewDispositionRecord `json:"auto_review_disposition"`
		}
		if raw := latestReviewRaw(t, st); raw == "" || json.Unmarshal([]byte(raw), &review) != nil ||
			review.AutoReviewDisposition == nil || review.AutoReviewDisposition.Kind != "owner_decision" ||
			review.AutoReviewDisposition.OwnerDecisionID != "dec_owner" {
			t.Fatalf("owner decision disposition not persisted: %s", latestReviewRaw(t, st))
		}
	})
}

func TestAutoReviewAcceptGateReworkUnsentStaysBlockingUntilNewWorkConfirmed(t *testing.T) {
	now := time.Now().UTC()
	reworkSeed := func(extra map[string]any) json.RawMessage {
		t.Helper()
		doc := map[string]any{
			"id": "rv_rework_unsent", "state": "blocking", "work": now.Add(-10 * time.Minute).Format(time.RFC3339Nano),
			"round": 0, "rework_round": 1, "machine_id": "box", "cwd": arWorktree, "launcher": "codex", "model": "gpt-5",
			"started_at": now.Add(-9 * time.Minute), "ended_at": now.Add(-5 * time.Minute),
			"outcome": assistantwire.AutoReviewOutcomeBlocking,
		}
		for k, v := range extra {
			doc[k] = v
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	setRework := func(st *autoReviewStore) {
		st.mu.Lock()
		defer st.mu.Unlock()
		for i := range st.supervision {
			if st.supervision[i].TodoID == arTodoID {
				st.supervision[i].State = "rework"
				st.supervision[i].Round = 1
			}
		}
	}
	dispatch := map[string]any{
		"rework_dispatched_at":  now.Add(-time.Minute),
		"rework_target_session": arWorkerSess,
		"rework_target_machine": "box",
	}
	t.Run("round bump without delivered rework still refuses bare acceptance", func(t *testing.T) {
		svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, reworkSeed(nil))
		setRework(st)
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if !failed || !strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("unconfirmed rework round bypassed blocking review: isErr=%v text=%s", failed, text)
		}
	})
	t.Run("undispatched worker turn start does not record rework start", func(t *testing.T) {
		svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, reworkSeed(nil))
		setRework(st)
		svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: arWorkerSess})
		if ar, ok := st.persistedAutoReview(arTodoID); !ok {
			t.Fatal("missing persisted auto-review")
		} else if _, has := ar["rework_started_at"]; has {
			t.Fatalf("turn start without a confirmed rework dispatch stamped rework_started_at: %+v", ar)
		}
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if !failed || !strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("undispatched turn start bypassed blocking review: isErr=%v text=%s", failed, text)
		}
	})
	t.Run("worker turn start after confirmed dispatch records the confirmed rework round", func(t *testing.T) {
		svc, st, hub := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, reworkSeed(dispatch))
		setRework(st)
		svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: arWorkerSess})
		waitAutoReview(t, hub, "rework_started_at stamped by worker turn start", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			_, has := ar["rework_started_at"]
			return ok && has
		})
	})
	t.Run("confirmed new work round makes the old blocking review stale", func(t *testing.T) {
		svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, reworkSeed(map[string]any{"rework_started_at": now.Add(-3 * time.Minute)}))
		setRework(st)
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if failed && strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("confirmed new work round did not supersede old blocking review: %s", text)
		}
	})
}

func TestAutoReviewAcceptGateReworkDispatchRequiresSuccessfulSend(t *testing.T) {
	now := time.Now().UTC()
	worker := autoReviewAcceptWorker(now)
	worker.Status, worker.LastText = proto.StatusDone, "Done, tests pass."
	startReview := func(t *testing.T, sendErr error) (*assistant.Service, *autoReviewStore, *autoReviewHub, string) {
		t.Helper()
		svc, st, hub := newAutoReviewEnv(t, worker, nil, nil)
		hub.mu.Lock()
		hub.sendErr = sendErr
		hub.mu.Unlock()
		triggerDoneCheck(t, svc, arTodoID)
		var reviewerSID string
		waitAutoReview(t, hub, "reviewer start", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			sid, _ := ar["session_id"].(string)
			reviewerSID = sid
			return ok && sid != ""
		})
		hub.mu.Lock()
		hub.transcript[reviewerSID] = []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "P0 auth.go:1 refresh race\n<review-findings count=\"1\" blocking=\"1\"/>"}}
		hub.mu.Unlock()
		svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: reviewerSID})
		return svc, st, hub, reviewerSID
	}
	supervisionState := func(st *autoReviewStore) (string, int) {
		st.mu.Lock()
		defer st.mu.Unlock()
		for _, row := range st.supervision {
			if row.TodoID == arTodoID {
				return row.State, row.Round
			}
		}
		return "", 0
	}
	t.Run("failed send rolls back round and keeps blocking until a real dispatch", func(t *testing.T) {
		svc, st, hub, _ := startReview(t, errors.New("session send failed"))
		waitAutoReview(t, hub, "failed rework rollback", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			state, round := supervisionState(st)
			return ok && ar["state"] == "blocking" && ar["rework_dispatched_at"] == nil && state == "pending_review" && round == 0
		})
		svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: arWorkerSess})
		if ar, ok := st.persistedAutoReview(arTodoID); !ok {
			t.Fatal("missing persisted auto-review")
		} else if _, has := ar["rework_started_at"]; has {
			t.Fatalf("turn start after failed rework send stamped rework_started_at: %+v", ar)
		}
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if !failed || !strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("failed rework send bypassed blocking review: isErr=%v text=%s", failed, text)
		}
	})
	t.Run("successful send records dispatch and next worker turn unlocks acceptance", func(t *testing.T) {
		svc, st, hub, _ := startReview(t, nil)
		waitAutoReview(t, hub, "rework dispatch recorded", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			state, round := supervisionState(st)
			return ok && ar["state"] == "blocking" && ar["rework_dispatched_at"] != nil && ar["rework_target_session"] == arWorkerSess && state == "rework" && round == 1
		})
		sends := hub.snapshotSends()
		if len(sends) != 1 || sends[0].SessionID != arWorkerSess {
			t.Fatalf("rework was not delivered to the worker session: %+v", sends)
		}
		if text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
		}); !failed || !strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("delivered rework without a new turn bypassed blocking review: isErr=%v text=%s", failed, text)
		}
		svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: arWorkerSess})
		waitAutoReview(t, hub, "rework_started_at after delivered rework", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			_, has := ar["rework_started_at"]
			return ok && has
		})
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if failed && strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("confirmed delivered rework round did not supersede blocking review: %s", text)
		}
	})
}

func autoReviewSeedFindings(t *testing.T, id, state string, started, deadline, ended time.Time, outcome assistantwire.AutoReviewOutcome, errText, findings string, round int) json.RawMessage {
	t.Helper()
	raw := autoReviewSeed(t, id, state, started, deadline, ended, outcome, errText, round)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["findings"] = findings
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func startAutoReviewRework(t *testing.T, worker proto.Session, configure func(*assistant.Service, *autoReviewStore, *autoReviewHub)) (*assistant.Service, *autoReviewStore, *autoReviewHub) {
	t.Helper()
	svc, st, hub := newAutoReviewEnv(t, worker, nil, nil)
	if configure != nil {
		configure(svc, st, hub)
	}
	triggerDoneCheck(t, svc, arTodoID)
	var reviewerSID string
	waitAutoReview(t, hub, "reviewer start", func() bool {
		ar, ok := st.persistedAutoReview(arTodoID)
		sid, _ := ar["session_id"].(string)
		reviewerSID = sid
		return ok && sid != ""
	})
	hub.mu.Lock()
	hub.transcript[reviewerSID] = []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "P0 auth.go:1 refresh race\n<review-findings count=\"1\" blocking=\"1\"/>"}}
	hub.mu.Unlock()
	svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: reviewerSID})
	return svc, st, hub
}

func TestAutoReviewReworkDeliveryJoinsEarlyTurnAndSurvivesFeedFailure(t *testing.T) {
	now := time.Now().UTC()
	worker := autoReviewAcceptWorker(now)
	worker.Status, worker.LastText = proto.StatusDone, "Done, tests pass."

	t.Run("early worker turn before receipt is joined", func(t *testing.T) {
		svc, st, hub := startAutoReviewRework(t, worker, func(svc *assistant.Service, st *autoReviewStore, hub *autoReviewHub) {
			hub.mu.Lock()
			hub.onSendAccepted = func(sid string) {
				if sid == arWorkerSess {
					svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: arWorkerSess})
				}
			}
			hub.mu.Unlock()
		})
		waitAutoReview(t, hub, "early turn joined dispatch receipt", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			state, round := autoReviewSupervisionState(st)
			return ok && ar["rework_dispatched_at"] != nil && ar["rework_started_at"] != nil && state == "rework" && round == 1
		})
		if sends := hub.snapshotSends(); len(sends) != 1 || sends[0].SessionID != arWorkerSess {
			t.Fatalf("rework was not delivered to the worker session: %+v", sends)
		}
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if failed && strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("early joined rework round did not supersede blocking review: %s", text)
		}
	})

	t.Run("feed write failure after node accepted keeps delivered rework", func(t *testing.T) {
		svc, st, hub := startAutoReviewRework(t, worker, func(_ *assistant.Service, st *autoReviewStore, _ *autoReviewHub) {
			st.mu.Lock()
			st.failFeed = true
			st.mu.Unlock()
		})
		waitAutoReview(t, hub, "rework dispatch recorded despite feed failure", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			state, round := autoReviewSupervisionState(st)
			return ok && ar["rework_dispatched_at"] != nil && ar["rework_target_session"] == arWorkerSess && state == "rework" && round == 1
		})
		st.mu.Lock()
		st.failFeed = false
		st.mu.Unlock()
		svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: arWorkerSess})
		waitAutoReview(t, hub, "worker turn after feed-failed dispatch", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			_, has := ar["rework_started_at"]
			return ok && has
		})
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
		})
		if failed && strings.Contains(text, "independent auto-review is blocking") {
			t.Fatalf("feed-failed delivered rework did not supersede blocking review: %s", text)
		}
	})
}

func autoReviewSupervisionState(st *autoReviewStore) (string, int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, row := range st.supervision {
		if row.TodoID == arTodoID {
			return row.State, row.Round
		}
	}
	return "", 0
}

func TestManualReworkConfirmsNewRoundForOldAutoReview(t *testing.T) {
	now := time.Now().UTC()
	worker := autoReviewAcceptWorker(now)
	for _, tc := range []struct {
		name      string
		seed      json.RawMessage
		earlyTurn bool
	}{
		{
			name: "blocking review with turn after receipt",
			seed: autoReviewSeedFindings(t, "rv_manual_block", "blocking", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute),
				assistantwire.AutoReviewOutcomeBlocking, "", "P1 auth token refresh race in auth.go", 0),
		},
		{
			name: "failed review with early worker turn",
			seed: autoReviewSeed(t, "rv_manual_failed", "failed", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute),
				assistantwire.AutoReviewOutcomeTimedOut, "review timeout", 0),
			earlyTurn: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, st, hub := newAutoReviewEnv(t, worker, nil, tc.seed)
			if tc.earlyTurn {
				hub.mu.Lock()
				hub.onSendAccepted = func(sid string) {
					if sid == arWorkerSess {
						svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: arWorkerSess})
					}
				}
				hub.mu.Unlock()
			}
			text, failed := acceptAutoReview(t, svc, map[string]any{
				"todo_id": arTodoID, "verdict": "rework", "note": "Fix the review findings", "checks": autoReviewAcceptChecks(),
			})
			if failed {
				t.Fatalf("manual rework refused: %s", text)
			}
			waitAutoReview(t, hub, "manual rework dispatch recorded", func() bool {
				ar, ok := st.persistedAutoReview(arTodoID)
				state, round := autoReviewSupervisionState(st)
				return ok && ar["rework_dispatched_at"] != nil && ar["rework_target_session"] == arWorkerSess && state == "rework" && round == 1
			})
			if sends := hub.snapshotSends(); len(sends) != 1 || sends[0].SessionID != arWorkerSess {
				t.Fatalf("manual rework was not delivered to the worker: %+v", sends)
			}
			if !tc.earlyTurn {
				svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: arWorkerSess})
			}
			waitAutoReview(t, hub, "manual rework worker turn confirms new round", func() bool {
				ar, ok := st.persistedAutoReview(arTodoID)
				_, has := ar["rework_started_at"]
				return ok && has
			})
			text, failed = acceptAutoReview(t, svc, map[string]any{
				"todo_id": arTodoID, "verdict": "accepted", "note": "ok", "checks": autoReviewAcceptChecks(),
			})
			if failed && (strings.Contains(text, "independent auto-review is blocking") || strings.Contains(text, "independent auto-review is failed")) {
				t.Fatalf("confirmed manual rework round did not supersede old auto-review: %s", text)
			}
		})
	}
}

func TestAutoReviewAcceptGateCoveredByRecordsCarrierTargetAtomically(t *testing.T) {
	now := time.Now().UTC()
	raw := autoReviewSeedFindings(t, "rv_covered_by", "blocking", now.Add(-5*time.Minute), time.Time{}, now.Add(-4*time.Minute),
		assistantwire.AutoReviewOutcomeBlocking, "", "P1 auth token refresh race in auth.go", 0)
	svc, st, _ := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, raw)
	st.seedSetting("assistant", map[string]any{
		"machine_id": "server", "main": arMainConv, "main_machine_id": "server",
		"auto_supervision_mode": "all", "covered_by_task": true,
	})
	st.mu.Lock()
	st.todos = append(st.todos, db.TodoRow{
		ID: "todo_ar_cover", Title: "Carry auth token refresh race fix", PartOf: arTodoID,
		Origin: arMainConv, CreatedAt: now, UpdatedAt: now,
	})
	st.agents = append(st.agents, db.TodoAgentRow{
		TodoID: "todo_ar_cover", MachineID: "box", SessionID: "cover-sess",
		Title: "Carrier", Cwd: arWorktree, Agent: "claude", LinkedAt: now.Add(-time.Minute),
	})
	st.mu.Unlock()
	text, failed := acceptAutoReview(t, svc, map[string]any{
		"todo_id": arTodoID, "verdict": "accepted", "note": "carried by follow-up task",
		"covered_by_todo_id": "todo_ar_cover", "checks": autoReviewAcceptChecks(),
	})
	if failed {
		t.Fatalf("covered-by disposition refused: %s", text)
	}
	var review struct {
		AutoReviewDisposition *struct {
			Kind            string `json:"kind"`
			ReviewID        string `json:"review_id"`
			CoveredByTodoID string `json:"covered_by_todo_id"`
		} `json:"auto_review_disposition"`
	}
	if raw := latestReviewRaw(t, st); raw == "" || json.Unmarshal([]byte(raw), &review) != nil ||
		review.AutoReviewDisposition == nil || review.AutoReviewDisposition.Kind != "covered_by" ||
		review.AutoReviewDisposition.ReviewID != "rv_covered_by" || review.AutoReviewDisposition.CoveredByTodoID != "todo_ar_cover" {
		t.Fatalf("covered-by disposition missing carrier id: %s", latestReviewRaw(t, st))
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, row := range st.todos {
		if row.ID == arTodoID {
			if row.DoneAt == nil || row.CoveredBy != "todo_ar_cover" {
				t.Fatalf("closed task missing atomic covered_by relation: %+v", row)
			}
			return
		}
	}
	t.Fatal("accepted task missing from store")
}
