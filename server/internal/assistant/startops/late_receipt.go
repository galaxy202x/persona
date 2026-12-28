package startops

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const lateReceiptWait = time.Minute

type lateReceiptKey struct{}

// ConversationContext keeps the original start budget. Only a single-dispatch
// start can be settled automatically. A task opens an empty session first and
// its explicit retry can still have to send the instruction.
func ConversationContext(parent context.Context, task bool) (context.Context, context.CancelFunc) {
	if !task && assistantwire.WaitsForStartReceipt(parent) {
		parent = context.WithValue(parent, lateReceiptKey{}, true)
	}
	return context.WithTimeout(parent, DefaultExecTimeout)
}

// lateReceipt runs inside the original flight, before its single finish write.
// Only a bound dispatch can have an answer on the node. Ask about it while the
// node explicitly reports pending. Never claim again or submit another input.
func lateReceipt(ctx context.Context, st Store, id proto.StartOpID, caller, digest string, original Outcome, reconcile reconcileFunc) Outcome {
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), lateReceiptWait)
	defer cancel()
	op, err := st.AssistantStartOp(check, id)
	if err != nil || op == nil || op.OpID != id ||
		op.Caller != caller || op.Digest != digest || op.TargetMachineID == "" {
		return original
	}
	original.lateTarget = op.TargetMachineID
	if !isUnfinished(*op) {
		return original
	}
	for delay := time.Second; check.Err() == nil; delay = min(2*delay, 8*time.Second) {
		out, ok := reconcile(check, op.TargetMachineID)
		if !ok {
			break
		}
		if out.disposition == dispositionDone {
			out.lateTarget = op.TargetMachineID
			return out
		}
		if out.disposition != dispositionUnknown || out.status != 0 {
			break
		}
		select {
		case <-check.Done():
			return original
		case <-time.After(delay):
		}
	}
	return original
}

// Finish and Reconcile both leave a competing slot's terminal result intact.
// Read back the winner within the same budget before reporting success. This
// never claims the operation again, even if the write or read failed.
func winningReceipt(ctx context.Context, st Store, lang i18n.Lang, id proto.StartOpID, caller, digest string, target wireids.MachineID, candidate Outcome) Outcome {
	op, err := st.AssistantStartOp(ctx, id)
	if err != nil || ctx.Err() != nil || op == nil || op.OpID != id || op.Caller != caller || op.Digest != digest ||
		target != "" && op.TargetMachineID != target {
		return inDoubtOutcome(lang, assistantwire.CodeAssistantInDoubt)
	}
	// A definite refusal before dispatch has no machine binding. Only a
	// matching refusal may be replayed without one, never a success.
	if op.TargetMachineID == "" && (op.State != db.AssistantStartOpFailed || candidate.disposition != dispositionFailed) {
		return inDoubtOutcome(lang, assistantwire.CodeAssistantInDoubt)
	}
	switch op.State {
	case db.AssistantStartOpDone:
		return decodeStoredOutcome(lang, op.Result, dispositionDone)
	case db.AssistantStartOpFailed:
		if refusal := decodeStoredOutcome(lang, op.Result, dispositionFailed); refusal.status >= 400 {
			return refusal
		}
	case db.AssistantStartOpUnknown:
		if candidate.disposition == dispositionUnknown {
			return candidate
		}
	}
	return inDoubtOutcome(lang, assistantwire.CodeAssistantInDoubt)
}
