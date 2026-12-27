package clientop

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// PendingStaleAfter bounds how long a client operation may remain pending (or an abandoned
// recovered-without-result unknown receipt / pending to-do settlement may stay open) before the hub
// converges it to a terminal unknown outcome. It exceeds every legitimate hub relay and start wait
// (todoRelayWait 10m, startSettleWait 10m, relayHTTPTimeout 5m, LateFinish 30s).
const PendingStaleAfter = 15 * time.Minute

// TimeoutCode is the machine-readable error code recorded when a stale non-terminal client operation
// converges to a terminal unknown outcome.
const TimeoutCode = "op_timed_out"

type clientOpFinisher interface {
	FinishClientOp(ctx context.Context, id, state string, result json.RawMessage) error
}

type clientOpReader interface {
	ClientOp(ctx context.Context, id string) (*db.ClientOp, error)
}

// ActivityAt returns the latest lifecycle timestamp of op (UpdatedAt when set, falling back to CreatedAt).
// Using UpdatedAt protects a previously failed or unknown operation that was legitimately reopened to pending.
func ActivityAt(op *db.ClientOp) time.Time {
	if op == nil {
		return time.Time{}
	}
	if !op.UpdatedAt.IsZero() {
		return op.UpdatedAt
	}
	return op.CreatedAt
}

// IsStalePending reports whether op is stuck in pending past PendingStaleAfter.
// Operations with zero timestamps are never expired so synthetic fixtures are unaffected.
func IsStalePending(op *db.ClientOp, now time.Time) bool {
	if op == nil || op.State != "pending" {
		return false
	}
	ref := ActivityAt(op)
	return !ref.IsZero() && now.Sub(ref) >= PendingStaleAfter
}

// IsStaleRecovered reports whether op is an abandoned restart-recovered unknown receipt with no recorded
// result whose slot-switch grace (LateFinish) and PendingStaleAfter have both elapsed.
func IsStaleRecovered(op *db.ClientOp, now time.Time) bool {
	if op == nil || op.State != "unknown" || len(op.Result) != 0 || op.RecoveredAt == nil {
		return false
	}
	if now.Sub(*op.RecoveredAt) < LateFinish {
		return false
	}
	ref := ActivityAt(op)
	return !ref.IsZero() && now.Sub(ref) >= PendingStaleAfter
}

func hasPendingSettle(result json.RawMessage) bool {
	if len(result) == 0 {
		return false
	}
	var parsed struct {
		Settle json.RawMessage `json:"settle"`
	}
	if json.Unmarshal(result, &parsed) != nil {
		return false
	}
	trimmed := bytes.TrimSpace(parsed.Settle)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

// IsTerminal reports whether op's receipt state will no longer change spontaneously on subsequent polls.
// Active in-flight pending ops, recently recovered slot-switch ops (MayStillFinish), and active to-do
// delivery settlements return false.
func IsTerminal(op *db.ClientOp, now time.Time) bool {
	if op == nil {
		return false
	}
	switch op.State {
	case "done", "failed":
		return true
	case "pending":
		return IsStalePending(op, now)
	case "unknown":
		if MayStillFinish(op, now) {
			return false
		}
		if hasPendingSettle(op.Result) {
			ref := ActivityAt(op)
			return !ref.IsZero() && now.Sub(ref) >= PendingStaleAfter
		}
		return true
	default:
		return false
	}
}

func timeoutResultJSON() json.RawMessage {
	body, _ := json.Marshal(struct {
		Code      string `json:"code"`
		Delivered string `json:"delivered"`
		Error     string `json:"error"`
	}{
		Code:      TimeoutCode,
		Delivered: "unknown",
		Error:     "operation timed out before recording an outcome",
	})
	raw, _ := json.Marshal(struct {
		Status      int    `json:"status"`
		Body        []byte `json:"body"`
		ContentType string `json:"content_type,omitempty"`
	}{
		Status:      http.StatusGatewayTimeout,
		Body:        body,
		ContentType: "application/json",
	})
	return raw
}

// Converge durably settles a stale pending or abandoned recovered-unknown operation to state "unknown"
// with an explicit timeout result, using FinishClientOp's conditional guard so a concurrently recorded
// terminal outcome is never overwritten. Active in-flight operations are returned untouched.
func Converge(ctx context.Context, store any, op *db.ClientOp, now time.Time) *db.ClientOp {
	if !IsStalePending(op, now) && !IsStaleRecovered(op, now) {
		return op
	}
	result := timeoutResultJSON()
	if finisher, ok := store.(clientOpFinisher); ok {
		writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := finisher.FinishClientOp(writeCtx, op.ID, "unknown", result)
		cancel()
		if err == nil {
			if reader, ok := store.(clientOpReader); ok {
				readCtx, rcancel := context.WithTimeout(ctx, 5*time.Second)
				fresh, rerr := reader.ClientOp(readCtx, op.ID)
				rcancel()
				if rerr == nil && fresh != nil {
					return fresh
				}
			}
		}
	}
	copyOp := *op
	copyOp.State = "unknown"
	copyOp.Result = result
	copyOp.RecoveredAt = nil
	return &copyOp
}

func stripReconcileStart(op *db.ClientOp) *db.ClientOp {
	if op == nil || op.Kind != "assistant_start" || op.State != "unknown" || len(op.Result) == 0 {
		return op
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(op.Result, &fields) != nil {
		return op
	}
	rawFlag, ok := fields["reconcile_start"]
	if !ok {
		return op
	}
	var flag bool
	if json.Unmarshal(rawFlag, &flag) != nil || !flag {
		return op
	}
	delete(fields, "reconcile_start")
	cleaned, err := json.Marshal(fields)
	if err != nil {
		return op
	}
	copyOp := *op
	copyOp.Result = cleaned
	return &copyOp
}

// ReadView converges a stale operation if needed, strips internal-only receipt markers, and builds the
// GET /api/v1/ops/{id} JSON response including terminal status and message model-input proof.
func ReadView(ctx context.Context, store any, op *db.ClientOp, lang i18n.Lang, now time.Time) any {
	if op == nil {
		return nil
	}
	op = stripStartDedup(stripReconcileStart(Converge(ctx, store, op, now)))
	terminal := IsTerminal(op, now)
	if op.Kind != "message" {
		return struct {
			*db.ClientOp
			Terminal bool `json:"terminal,omitempty"`
		}{ClientOp: op, Terminal: terminal}
	}
	state := messageModelInput(ctx, store, op)
	reply := struct {
		*db.ClientOp
		Terminal         bool                       `json:"terminal,omitempty"`
		ModelInput       devicewire.ModelInputState `json:"model_input"`
		ModelInputNotice string                     `json:"model_input_notice,omitempty"`
	}{ClientOp: op, Terminal: terminal, ModelInput: state}
	if state == devicewire.ModelInputUnconfirmed {
		reply.ModelInputNotice = i18n.T(lang, "hub-send.model_input_unconfirmed")
	}
	return reply
}
