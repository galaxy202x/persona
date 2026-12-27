package clientop

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// startDedupKey marks, in the stored target of an assistant_start receipt, that the request was claimed for a manager
// that deduplicates starts by operation id (assistantwire.CapabilityAssistantStartOpID). It is written with the
// claim, before anything is sent, so it is still there when a hub restart leaves the receipt without a result or the
// timeout settles it (#42570). It is not part of the digest, and it never leaves the hub (ReadView).
const startDedupKey = "start_dedup"

// ClaimTarget is the target stored with a new receipt: target itself, and for an assistant_start claimed for a
// deduplicating manager also the mark that says so. The digest is always taken over the unmarked target, so the same
// request matches its receipt whatever the manager advertises later.
func ClaimTarget(kind string, target json.RawMessage, startDedup bool) json.RawMessage {
	if kind != "assistant_start" || !startDedup {
		return target
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(target, &fields) != nil || fields == nil {
		return target
	}
	fields[startDedupKey] = json.RawMessage("true")
	marked, err := json.Marshal(fields)
	if err != nil {
		return target
	}
	return marked
}

func startDedup(target json.RawMessage) bool {
	var mark struct {
		StartDedup bool `json:"start_dedup"`
	}
	return json.Unmarshal(target, &mark) == nil && mark.StartDedup
}

// StartInDoubt reports whether a repeated assistant_start may be sent to its manager again instead of being answered
// from the receipt. That takes two things. The outcome is in doubt: no result (the hub restarted while the start
// ran), or an answer that says so (delivered "unknown": a lost reply, a computer that dropped out, a timeout). And
// every earlier dispatch went to a manager that deduplicates by operation id, which only the claim's mark or an older
// receipt's reconcile_start can show. A receipt with neither is replayed for good: its manager may have started a
// conversation it kept no record of, and a later upgrade does not change that.
func StartInDoubt(op *db.ClientOp, now time.Time) bool {
	if op == nil || op.Kind != "assistant_start" || op.State != "unknown" || MayStillFinish(op, now) {
		return false
	}
	if len(op.Result) == 0 {
		return startDedup(op.Target)
	}
	var result struct {
		Body           []byte `json:"body"`
		ReconcileStart bool   `json:"reconcile_start"`
	}
	if json.Unmarshal(op.Result, &result) != nil {
		return false
	}
	var reply struct {
		Code      string `json:"code"`
		Delivered string `json:"delivered"`
	}
	_ = json.Unmarshal(result.Body, &reply)
	return result.ReconcileStart ||
		startDedup(op.Target) && (reply.Delivered == "unknown" || reply.Code == assistantwire.CodeAssistantInDoubt)
}

// StartSettled reports whether the answer to a repeated assistant_start is the outcome of the first one. Only the
// manager's own answer can be, since it keeps starts by operation id: the conversation, or a refusal that says nothing
// was started (delivered "none") and does not ask for another try. Everything else is about the repeated request
// alone (the manager away, a refusal before its record was read, another doubt) and leaves the receipt as it was.
func StartSettled(fromManager bool, status int, body []byte) bool {
	if !fromManager {
		return false
	}
	var reply struct {
		Delivered string `json:"delivered"`
		Retryable bool   `json:"retryable"`
	}
	_ = json.Unmarshal(body, &reply)
	return State("assistant_start", status, body) == "done" || reply.Delivered == "none" && !reply.Retryable
}

type clientOpReopener interface {
	ReopenClientOp(ctx context.Context, id, state string) (bool, error)
}

// TakeBack takes a finished receipt back to pending for its operation to run again. Only the retry that took it,
// atomically and in the state it read, may contact the manager; false when another retry was first.
func TakeBack(store any, op *db.ClientOp) bool {
	re, ok := store.(clientOpReopener)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	taken, err := re.ReopenClientOp(ctx, op.ID, op.State)
	return err == nil && taken
}

// stripStartDedup removes the claim's mark from the target the apps read.
func stripStartDedup(op *db.ClientOp) *db.ClientOp {
	if op == nil || !startDedup(op.Target) {
		return op
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(op.Target, &fields) != nil {
		return op
	}
	delete(fields, startDedupKey)
	cleaned, err := json.Marshal(fields)
	if err != nil {
		return op
	}
	copyOp := *op
	copyOp.Target = cleaned
	return &copyOp
}
