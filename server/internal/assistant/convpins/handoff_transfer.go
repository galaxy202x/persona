package convpins

import (
	"context"
	"encoding/json"
	"time"
)

// HandoffTransferTask captures the read-only fields needed to decide how to migrate one open task during handoff.
type HandoffTransferTask struct {
	id, origin, directionID, conversationID, supervisor string
	hasSupervision, agentSupervised                     bool
}

// NewHandoffTransferTask constructs an opaque transfer descriptor for one candidate task.
func NewHandoffTransferTask(id, origin, directionID, conversationID, supervisor string, hasSupervision, agentSupervised bool) HandoffTransferTask {
	return HandoffTransferTask{
		id:              id,
		origin:          origin,
		directionID:     directionID,
		conversationID:  conversationID,
		supervisor:      supervisor,
		hasSupervision:  hasSupervision,
		agentSupervised: agentSupervised,
	}
}

// HandoffTransferOps wires root-package todo and feed primitives into RunHandoffTransfer.
type HandoffTransferOps struct {
	ensureLoaded        func(context.Context) error
	candidates          func() []HandoffTransferTask
	lockRouting         func()
	unlockRouting       func()
	refreshTask         func(id string) (HandoffTransferTask, bool)
	transferSupervision func(ctx context.Context, taskID, oldID, newID string) (changed bool, reviewKey string, err error)
	editMetadata        func(ctx context.Context, taskID, newID string, setOrigin, setDirection, setConversation bool) error
	appendHandoverFeed  func(ctx context.Context, newID, taskID string, at time.Time) error
	retargetWaits       func(oldID, newID string, transferred map[string]bool)
	retargetSignals     func(ctx context.Context, oldID, newID string, transferred map[string]bool) error
	signalReview        func(taskID, newID, key string)
	handOverScheduled   func(ctx context.Context, oldID, newID, newMachine string) int
	logf                func(string, ...any)
}

// NewHandoffTransferOps constructs HandoffTransferOps with all root-package callbacks.
func NewHandoffTransferOps(
	ensureLoaded func(context.Context) error,
	candidates func() []HandoffTransferTask,
	lockRouting, unlockRouting func(),
	refreshTask func(id string) (HandoffTransferTask, bool),
	transferSupervision func(ctx context.Context, taskID, oldID, newID string) (bool, string, error),
	editMetadata func(ctx context.Context, taskID, newID string, setOrigin, setDirection, setConversation bool) error,
	appendHandoverFeed func(ctx context.Context, newID, taskID string, at time.Time) error,
	retargetWaits func(oldID, newID string, transferred map[string]bool),
	retargetSignals func(ctx context.Context, oldID, newID string, transferred map[string]bool) error,
	signalReview func(taskID, newID, key string),
	handOverScheduled func(ctx context.Context, oldID, newID, newMachine string) int,
	logf func(string, ...any),
) HandoffTransferOps {
	return HandoffTransferOps{
		ensureLoaded:        ensureLoaded,
		candidates:          candidates,
		lockRouting:         lockRouting,
		unlockRouting:       unlockRouting,
		refreshTask:         refreshTask,
		transferSupervision: transferSupervision,
		editMetadata:        editMetadata,
		appendHandoverFeed:  appendHandoverFeed,
		retargetWaits:       retargetWaits,
		retargetSignals:     retargetSignals,
		signalReview:        signalReview,
		handOverScheduled:   handOverScheduled,
		logf:                logf,
	}
}

// RunHandoffTransfer migrates open tasks, waits, signals, and scheduled tasks from oldID to newID.
func RunHandoffTransfer(ctx context.Context, oldID, shortOld, newID, shortNew, newMachine string, at time.Time, ops HandoffTransferOps) (int, error) {
	if err := ops.ensureLoaded(ctx); err != nil {
		return 0, err
	}
	candidates := ops.candidates()
	cardAt := at.Truncate(time.Millisecond).Add(-time.Millisecond)
	transferred := map[string]bool{}
	var pendingReviews [][2]string

	ops.lockRouting()
	for _, cand := range candidates {
		cur, ok := ops.refreshTask(cand.id)
		if !ok {
			continue
		}
		moved, supervised := false, false
		if cur.hasSupervision && (cur.supervisor == oldID || (cur.supervisor == "" && cur.origin == oldID)) {
			changed, reviewKey, err := ops.transferSupervision(ctx, cur.id, oldID, newID)
			if err != nil {
				ops.logf("direction handoff %s -> %s: task %s supervision: %v", shortOld, shortNew, cur.id, err)
				continue
			}
			if changed {
				moved, supervised = true, true
				cur.directionID = newID
				cur.supervisor = newID
				if reviewKey != "" {
					pendingReviews = append(pendingReviews, [2]string{cur.id, reviewKey})
				}
			}
		}
		owned := cur.supervisor == "" || cur.supervisor == oldID || cur.supervisor == newID
		setOrigin := cur.origin == oldID && owned
		setDirection := cur.directionID == oldID && (owned || cur.agentSupervised)
		setConversation := cur.conversationID == oldID && owned
		if setOrigin || setDirection || setConversation {
			if err := ops.editMetadata(ctx, cur.id, newID, setOrigin, setDirection, setConversation); err != nil {
				ops.logf("direction handoff %s -> %s: task %s metadata: %v", shortOld, shortNew, cur.id, err)
			} else {
				moved = true
			}
		}
		if moved {
			transferred[cur.id] = true
			if supervised {
				if err := ops.appendHandoverFeed(ctx, newID, cur.id, cardAt); err != nil {
					ops.logf("direction handoff %s -> %s: task %s feed: %v", shortOld, shortNew, cur.id, err)
				}
			}
		}
	}
	ops.retargetWaits(oldID, newID, transferred)
	retargetErr := ops.retargetSignals(ctx, oldID, newID, transferred)
	ops.unlockRouting()

	for _, pr := range pendingReviews {
		ops.signalReview(pr[0], newID, pr[1])
	}
	ops.handOverScheduled(ctx, oldID, newID, newMachine)
	if len(transferred) > 0 {
		ops.logf("direction handoff %s -> %s: transferred %d open task(s)", shortOld, shortNew, len(transferred))
	}
	return len(transferred), retargetErr
}

// MarshalJSON ensures HandoffTransferTask is not serialized directly on wire boundaries.
func (HandoffTransferTask) MarshalJSON() ([]byte, error) { return json.Marshal(struct{}{}) }
