package hooks

import (
	"context"
	"encoding/json"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// ActiveAsks tracks live approvals by session. Withdrawal takes effect when
// the caller cancels, even while the interaction RPC is still unwinding.
type ActiveAsks struct {
	mu      sync.Mutex
	waiting map[string][]*activeAsk
}

type activeAsk struct {
	ctx       context.Context
	cardID    string
	question  bool
	toolUseID string
}

func (a *ActiveAsks) Enter(ctx context.Context, ix proto.Interaction) (firstForSession bool, leave func() bool) {
	id := ix.SessionID
	w := &activeAsk{ctx, ix.ID, ix.Kind == proto.IxQuestion || ix.ToolName == "AskUserQuestion", ix.ToolUseID}
	a.mu.Lock()
	firstForSession = !a.active(id)
	a.waiting = addHookWaiter(a.waiting, id, w)
	a.mu.Unlock()
	return firstForSession, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if !slices.Contains(a.waiting[id], w) {
			return false
		}
		a.waiting = removeHookWaiter(a.waiting, id, w)
		return len(a.waiting[id]) == 0
	}
}

func (a *ActiveAsks) active(id string) bool {
	return slices.ContainsFunc(a.waiting[id], func(w *activeAsk) bool { return w.ctx.Err() == nil })
}

func (a *ActiveAsks) Active(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.active(id)
}

// CancelNotice is the interaction.cancel to pass on for a runtime's own, params. The runtime names its request by the
// id it knows. While the request's second card (SecondCard) waits, the notice names that card; otherwise it goes on as
// it came.
func (a *ActiveAsks) CancelNotice(params json.RawMessage) json.RawMessage {
	var ix proto.Interaction
	if json.Unmarshal(params, &ix) != nil || ix.ID == "" {
		return params
	}
	second := SecondCard(ix).ID
	if !a.waits(second) {
		return params
	}
	notice, _ := json.Marshal(struct {
		ID string `json:"id"`
	}{second})
	return notice
}

// waits reports whether the ask of the card with this id is in progress.
func (a *ActiveAsks) waits(cardID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, asks := range a.waiting {
		if slices.ContainsFunc(asks, func(w *activeAsk) bool { return w.cardID == cardID && w.ctx.Err() == nil }) {
			return true
		}
	}
	return false
}

// CoversAsk suppresses a transcript card only for the same live question.
// An older hook with no tool ID cannot distinguish questions in its session.
func (a *ActiveAsks) CoversAsk(id, toolUseID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.ContainsFunc(a.waiting[id], func(w *activeAsk) bool {
		return w.question && (w.toolUseID == "" || w.toolUseID == toolUseID) && w.ctx.Err() == nil
	})
}

// PendingToolUseIDs returns the distinct tool-use ids of the session's live asks, for O(1) background-fold safety.
func (a *ActiveAsks) PendingToolUseIDs(id string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, w := range a.waiting[id] {
		if w.ctx.Err() != nil || w.toolUseID == "" || slices.Contains(out, w.toolUseID) {
			continue
		}
		out = append(out, w.toolUseID)
	}
	return out
}
