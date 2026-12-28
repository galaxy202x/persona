package integration_test

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Hold the store's reply while the service still sees the previous work round.
type turnDuringReviewStore struct {
	*db.DB
	refuse          bool
	saving, release chan struct{}
	starts          atomic.Int32
}

func (st *turnDuringReviewStore) ReviewTodo(ctx context.Context, id, reason string, accepted bool, at time.Time, ledger *db.TodoSupervisionRow, notice *db.FeedRow, expected db.TodoReviewGuard, guard func() error) (*db.TodoRow, bool, error) {
	defer st.holdReply()
	if st.refuse {
		return nil, false, errors.New("review write refused")
	}
	return st.DB.ReviewTodo(ctx, id, reason, accepted, at, ledger, notice, expected, guard)
}

func (st *turnDuringReviewStore) PutTodoSupervision(ctx context.Context, row db.TodoSupervisionRow) error {
	err := st.DB.PutTodoSupervision(ctx, row)
	if row.State == "parked" {
		st.holdReply()
	}
	return err
}

func (st *turnDuringReviewStore) holdReply() {
	close(st.saving)
	<-st.release
}

func (st *turnDuringReviewStore) StartTodoWork(ctx context.Context, id string) error {
	st.starts.Add(1)
	return st.DB.StartTodoWork(ctx, id)
}

const reviewWorker = "01a27901-review-worker"

func taskForReview(t *testing.T, refuse bool) (*assistant.Service, *rrHub, *turnDuringReviewStore, string) {
	t.Helper()
	st := &turnDuringReviewStore{refuse: refuse, saving: make(chan struct{}), release: make(chan struct{})}
	s, hub, _, id := ledgerTask(t, "", func(d *db.DB) assistant.Store {
		st.DB = d
		return st
	}, reviewWorker)
	return s, hub, st, id
}

// Start a turn after the store has decided the write but before the result
// reaches the service. Synchronize on contention without naming a lock.
func (st *turnDuringReviewStore) runWithTurn(t *testing.T, s *assistant.Service, tool string, args map[string]any) error {
	t.Helper()
	release := sync.OnceFunc(func() { close(st.release) })
	defer release()
	result := make(chan error, 1)
	go func() {
		_, err := runToolOn(t, s, "server", "main0001", tool, args)
		result <- err
	}()
	select {
	case <-st.saving:
	case err := <-result:
		t.Fatalf("%s returned before the write: %v", tool, err)
	case <-time.After(8 * time.Second):
		t.Fatalf("%s did not reach the write", tool)
	}
	id, done := make(chan string, 1), make(chan struct{})
	go func() {
		defer close(done)
		id <- goroutineID()
		s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: reviewWorker})
	}()
	// Without serialization the turn can record work and return without
	// ever blocking. In that case let the same work-count and state checks run.
	waiting := []byte("goroutine " + <-id + " [sync.")
	buf := make([]byte, 1<<22)
	waitUntil(t, "turn contending or recording work", func() bool {
		return st.starts.Load() != 0 || bytes.Contains(buf[:runtime.Stack(buf, true)], waiting)
	})
	if n := st.starts.Load(); n != 0 {
		t.Errorf("%d work starts before the review write returned", n)
	}
	release()
	waitChan(t, "turn start after review", 8*time.Second, done)
	select {
	case err := <-result:
		return err
	case <-time.After(8 * time.Second):
		t.Fatalf("%s did not finish", tool)
		return nil
	}
}

func TestTurnDuringAcceptanceSeesTheReviewResult(t *testing.T) {
	for _, tc := range []struct {
		name       string
		refuse     bool
		wantStarts int32
	}{
		{"committed", false, 0},
		{"refused", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, st, id := taskForReview(t, tc.refuse)
			err := st.runWithTurn(t, s, "task_review", map[string]any{
				"todo_id": id, "verdict": "accepted", "reason": "Verified",
				"checks": []map[string]any{{"criterion": "tests pass", "met": true, "evidence": "Test suite passed"}},
			})
			if (err != nil) != tc.refuse {
				t.Fatalf("task_review: %v, want refusal %t", err, tc.refuse)
			}
			if n := st.starts.Load(); n != tc.wantStarts {
				t.Errorf("recorded %d starts, want %d", n, tc.wantStarts)
			}
			row, err := st.GetTodo(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			got := readStaleTodo(t, s, id)
			if got.Supervision == nil {
				t.Fatal("missing supervision after turn start")
			}
			if tc.refuse {
				if row.DoneAt != nil || got.DoneAt != nil || len(got.Supervision.Reviews) != 0 {
					t.Fatalf("refused review left a closure or review: stored %v, listed %+v", row.DoneAt, got)
				}
			} else if row.DoneBy != db.DoneByReview || row.DoneAt == nil || got.DoneAt == nil || got.Supervision.State != "accepted" || len(got.Supervision.Reviews) != 1 {
				t.Fatalf("accepted task lost its closure: stored %v, listed %+v", row.DoneAt, got)
			}
		})
	}
}

func TestTurnDuringHandoffResumesTheRecordedWait(t *testing.T) {
	s, hub, st, id := taskForReview(t, false)
	const peer = "01a27901-review-peer"
	at := time.Now().UTC().Add(-2 * time.Minute)
	hub.setSessions("box", rr5Codex(reviewWorker, "box", "Worker", proto.StatusIdle, proto.StateIdle, at, 10),
		rr5Codex(peer, "box", "Peer", proto.StatusIdle, proto.StateIdle, at, 10))
	hub.setItems(peer, closedCodexItems(at, "peer-turn", "Ready.")...)
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": peer, "text": "Check the release",
		"task": map[string]any{"title": "Release check", "done_when": []string{"release verified"}},
	}); err != nil {
		t.Fatal(err)
	}
	target, _, _, _, found := findTodoByTitle(t, s, "Release check")
	if !found {
		t.Fatal("receiving task missing")
	}
	err := st.runWithTurn(t, s, "agent_send", map[string]any{
		"machine": "box", "session_id": peer, "text": "Verify the report",
		"handoff": map[string]string{"todo_id": id, "receiving_todo_id": target,
			"artifact_ref": "reports/release.txt", "check": "Release checks passed", "until": "2h"},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := readStaleTodo(t, s, id)
	v := got.Supervision
	if st.starts.Load() != 1 || got.DoneAt != nil || v == nil || v.ResumedAt == nil || v.State == "parked" ||
		len(v.Reviews) != 1 || v.Reviews[0].Verdict != "parked" {
		t.Fatalf("new turn should end the handoff wait once: starts=%d task=%+v supervision=%+v", st.starts.Load(), got, v)
	}
}
