package checkpointfork

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

type stopLossHost struct {
	*testHost
	calls atomic.Int64
	err   error
}

func (h *stopLossHost) CheckStopLossStart(context.Context, string, string, string, string) error {
	h.calls.Add(1)
	return h.err
}

type funcStopLoss func(ctx context.Context, todoID, machine, launcher, model string) error

func (f funcStopLoss) CheckStopLossStart(ctx context.Context, todoID, machine, launcher, model string) error {
	return f(ctx, todoID, machine, launcher, model)
}

func TestStopLossExplicitPortBlocksAndCleansWorktree(t *testing.T) {
	h, n := fixture(t, 1)
	var gotTodo, gotMachine, gotLauncher, gotModel string
	var mu sync.Mutex
	var calls atomic.Int64
	checker := funcStopLoss(func(_ context.Context, todoID, machine, launcher, model string) error {
		calls.Add(1)
		mu.Lock()
		gotTodo, gotMachine, gotLauncher, gotModel = todoID, machine, launcher, model
		mu.Unlock()
		return errors.New("stop-loss budget exceeded")
	})

	Routes(func(pattern string, fn http.HandlerFunc) { h.Handle(pattern, fn) }, h, WithStopLoss(checker))

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			w := do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost,
				"/api/v1/sessions/mac/s1/checkpoints/fork",
				map[string]string{"mid": "mac", "sid": "s1"},
				`{"turn":1,"parent_todo_id":"todo_budget"}`,
				nil,
			)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), proto.CodeStopLossBlocked) {
				t.Errorf("blocked fork = %d %s, want 409 %s", w.Code, w.Body.String(), proto.CodeStopLossBlocked)
			}
		})
	}
	wg.Wait()

	if calls.Load() != 4 {
		t.Fatalf("stop-loss calls = %d, want 4", calls.Load())
	}
	mu.Lock()
	if gotTodo != "todo_budget" || gotMachine != "mac" || gotLauncher != "claude" || gotModel != "opus" {
		t.Fatalf("stop-loss args = (%q,%q,%q,%q), want (todo_budget,mac,claude,opus)", gotTodo, gotMachine, gotLauncher, gotModel)
	}
	mu.Unlock()
	if starts := n.callsOf(assistantwire.DeviceSessionStart); len(starts) != 0 {
		t.Fatalf("blocked fork started %d sessions", len(starts))
	}
	if discards := n.callsOf(assistantwire.DeviceCheckpointDiscard); len(discards) != 4 {
		t.Fatalf("blocked fork cleanup discards = %d, want 4", len(discards))
	}
}

func TestStopLossNotAssertedImplicitlyFromHost(t *testing.T) {
	base, n := fixture(t, 1)
	h := &stopLossHost{testHost: base, err: errors.New("must not be asserted implicitly")}
	comp := New(h)

	resp, err := comp.Fork(t.Context(), "mac", "s1", assistantwire.CheckpointForkRequest{Turn: 1, ParentTodoID: "todo_1"})
	if err != nil {
		t.Fatalf("fork without WithStopLoss failed unexpectedly: %v", err)
	}
	if resp.Session.SessionID == "" || len(n.callsOf(assistantwire.DeviceSessionStart)) != 1 {
		t.Fatalf("expected candidate session start, got resp=%+v calls=%v", resp, n.methods())
	}
	if h.calls.Load() != 0 {
		t.Fatalf("CheckStopLossStart called %d times without WithStopLoss", h.calls.Load())
	}
}

func TestStopLossChecksInheritedTodoWhenParentTodoOmitted(t *testing.T) {
	h, n := fixture(t, 1)
	h.convSources = map[string]modelhttp.Source{
		"mac/s1": {Role: "task_agent", Todo: "todo_inherited_stop"},
	}
	var gotTodo string
	checker := funcStopLoss(func(_ context.Context, todoID, machine, launcher, model string) error {
		gotTodo = todoID
		if todoID == "todo_inherited_stop" {
			return errors.New("inherited todo stop-loss exceeded")
		}
		return nil
	})
	comp := New(h, WithStopLoss(checker))

	_, err := comp.Fork(t.Context(), "mac", "s1", assistantwire.CheckpointForkRequest{Turn: 1})
	if err == nil {
		t.Fatalf("expected fork to be blocked by inherited todo stop-loss (gotTodo=%q)", gotTodo)
	}
	var ae *apiError
	if !errors.As(err, &ae) || ae.code != proto.CodeStopLossBlocked {
		t.Fatalf("fork err = %v, want %s", err, proto.CodeStopLossBlocked)
	}
	if gotTodo != "todo_inherited_stop" {
		t.Fatalf("CheckStopLossStart todoID = %q, want %q", gotTodo, "todo_inherited_stop")
	}
	if starts := n.callsOf(assistantwire.DeviceSessionStart); len(starts) != 0 {
		t.Fatalf("blocked fork started %d sessions", len(starts))
	}
	if discards := n.callsOf(assistantwire.DeviceCheckpointDiscard); len(discards) != 1 {
		t.Fatalf("blocked fork discards = %d, want 1", len(discards))
	}
}
