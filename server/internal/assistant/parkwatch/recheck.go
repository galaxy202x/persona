package parkwatch

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// RecheckAnswer renders the JSON receipt returned when a watch recheck is registered.
func RecheckAnswer(id string, until time.Time, state assistantwire.WaitRecheckState, instruction string) string {
	result, _ := json.Marshal(assistantwire.WaitRecheckReceipt{
		OK: true, TodoID: assistantwire.TaskID(id), Until: until.UTC(),
		State: state, WatchFallback: assistantwire.WatchFallbackApprovalRequired, Instruction: instruction,
	})
	return string(result)
}

// ExistingAnswer renders the receipt for a wait that is already registered. The recheck branch
// keeps the scheduled-recheck receipt shape; the ordinary branch is the idempotent waiting answer.
// It lives in parkwatch so the assistant root package can delegate the rendering and stay line-neutral.
func ExistingAnswer(id string, until time.Time, recheck bool) string {
	if recheck {
		return RecheckAnswer(id, until, assistantwire.WaitRecheckAlreadyWaiting, "This recheck is already registered. End this turn.")
	}
	result, _ := json.Marshal(struct {
		OK          bool   `json:"ok"`
		TodoID      string `json:"todo_id"`
		Until       string `json:"until"`
		State       string `json:"state"`
		Instruction string `json:"instruction"`
	}{
		OK:          true,
		TodoID:      id,
		Until:       until.Format(time.RFC3339),
		State:       "already_waiting",
		Instruction: "This wait is already registered. End this turn; do not poll.",
	})
	return string(result)
}
