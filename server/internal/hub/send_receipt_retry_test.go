package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
)

// receiptSentStore is sentStore with the apps' operation receipts (client_ops) as db.DB keeps them.
type receiptSentStore struct {
	*sentStore
	ops          *clientOpsStore
	beforeReopen func() // runs before a receipt is taken back
}

func newReceiptSentStore() *receiptSentStore {
	return &receiptSentStore{sentStore: newSentStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
}

func (s *receiptSentStore) BeginClientOp(ctx context.Context, op db.ClientOp) (*db.ClientOp, bool, error) {
	return s.ops.BeginClientOp(ctx, op)
}
func (s *receiptSentStore) ClientOp(ctx context.Context, id string) (*db.ClientOp, error) {
	return s.ops.ClientOp(ctx, id)
}
func (s *receiptSentStore) FinishClientOp(ctx context.Context, id, state string, result json.RawMessage) error {
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	if op, ok := s.ops.ops[id]; ok && op.State == "pending" { // WHERE state = 'pending'
		op.State, op.Result = state, result
		s.ops.ops[id] = op
	}
	return nil
}
func (s *receiptSentStore) ForgetClientOp(_ context.Context, id string) error {
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	if op, ok := s.ops.ops[id]; ok && op.State == "pending" {
		delete(s.ops.ops, id)
	}
	return nil
}
func (s *receiptSentStore) ReopenClientOp(_ context.Context, id, state string) (bool, error) {
	if s.beforeReopen != nil {
		s.beforeReopen()
	}
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	op, ok := s.ops.ops[id]
	if !ok || op.State != state || state == "pending" {
		return false, nil
	}
	op.State, op.Result = "pending", nil
	s.ops.ops[id] = op
	return true, nil
}

func TestMessageRetryAfterRefusalWithOpIDIsSent(t *testing.T) {
	clientoptest.CheckRetryWithOpID(t, func(reply func(context.Context) error) (http.Handler, string, clientoptest.OpReader) {
		store := newReceiptSentStore()
		h := newTestHub(t)
		h.store = store
		pipeNode(t, h, "box", reply)
		return h.routes(), h.cfg.Token, store
	})
}

func TestMessageReceiptDoesNotReopenUnknownOrDelivered(t *testing.T) {
	hub, node := quietRelayHub(t)
	clientoptest.CheckOwnerInputMark(t, func(device, extension, body string) map[string]any {
		who := principal{ID: device, Role: roleFull, Extension: extension}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/server/main-0001/messages", strings.NewReader(body))
		r.SetPathValue("sid", "main-0001")
		hub.sendMessage(httptest.NewRecorder(), r.WithContext(context.WithValue(r.Context(), principalKey{}, who)), node.m)
		node.mu.Lock()
		defer node.mu.Unlock()
		return node.sends[len(node.sends)-1]
	})
	store := newReceiptSentStore()
	h := &Hub{store: store}
	store.ops.ops["x"] = db.ClientOp{ID: "x", Kind: "message", State: "unknown"}
	if _, ok := h.reopenMessageOp(&db.ClientOp{ID: "x", Kind: "message", State: "unknown"}); ok {
		t.Fatal("reopened a receipt with no recorded answer")
	}
	if _, ok := h.reopenMessageOp(&db.ClientOp{ID: "x", Kind: "message", State: "done", Result: json.RawMessage(`{"status":200,"body":"e30="}`)}); ok {
		t.Fatal("reopened a delivered message")
	}
}

// Only a recorded failure that reached no session is reopened by its retry; one that may have typed something, a
// delivered message, and a receipt a restart left without an answer are answered from their receipt.
