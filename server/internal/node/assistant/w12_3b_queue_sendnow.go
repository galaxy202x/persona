// Wave 12-3b Codex Send-now state machine: deliver the first/unique queued
// message immediately, steering the running turn or starting the stored
// submission on a paused/idle thread. The codexConn/proc mutexes and the node
// queue cache stay in the root; this package drives the narrow CodexSendNowDeps
// port and the raw-JSON call seam.
package assistant

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CodexSendNowDeps is the locked node state Send-now reads and mutates. Each
// accessor copies under the same lock the original code held.
type CodexSendNowDeps interface {
	ThreadSnapshot() (thread, turnID, endedTurn string)
	// TurnStarted records the turn Codex started and marks the conversation busy.
	TurnStarted(id string)
	CachedWant(thread string) ([]string, bool)
	RememberTexts(thread string, texts []string)
	RememberQueue(ctx context.Context, thread string)
	// SendNowDoubt returns the submission whose steer succeeded but whose
	// queue removal is unconfirmed. A retry only verifies/removes it.
	SendNowDoubt(thread string) (submissionID, clientMsgID string, ok bool)
	// SetSendNowDoubt records that submission; an empty submissionID clears it.
	SetSendNowDoubt(thread, submissionID, clientMsgID string)
}

// CodexSendNow runs the Send-now flow for one assistant conversation. A nil
// error means the queue or turn changed and the caller announces it.
func CodexSendNow(ctx context.Context, call CodexQueueCallFunc, d CodexSendNowDeps) error {
	thread, turnID, endedTurn := d.ThreadSnapshot()
	if thread == "" {
		return queueRefusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	// Read the unknown-delivery state before any queue read: a read failure
	// while removal is unconfirmed must keep delivered="unknown", not report
	// "none" and invite another steer (#44285).
	doubtID, doubtCID, hasDoubt := d.SendNowDoubt(thread)
	entries, err := ListCodexQueue(ctx, call, thread)
	if err != nil {
		if hasDoubt && doubtID != "" {
			return inDoubtRefusal("the Codex message was steered in but Persona could not read its queue to confirm removal: " + err.Error())
		}
		return queueRefusal("codex_read_only", "Persona could not read Codex's queue: "+err.Error(), nil)
	}
	// A previous steer was acknowledged but its removal is unconfirmed. Retry
	// only verifies or finishes that removal; steering again would insert the
	// same message twice (#44285).
	if hasDoubt && doubtID != "" {
		return reconcileSendNowDoubt(ctx, call, d, thread, doubtID, doubtCID, entries)
	}
	if len(entries) == 0 {
		return queueRefusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	want := ""
	if cached, fresh := d.CachedWant(thread); fresh && len(cached) > 0 {
		want = cached[0]
	}
	activeTurn := turnID != "" && turnID != endedTurn
	interrupted := false
	if !activeTurn {
		if id, paused, ok := CodexTurnState(ctx, call, thread); ok {
			interrupted = paused
			if id != "" {
				activeTurn, turnID = true, id
			}
		}
	}
	if want == "" && len(entries) > 0 {
		want = entries[0].Text()
	}
	if activeTurn {
		entry, perr := codexqueue.PlanCodexQueuedNow(want, entries)
		if perr != nil {
			return perr
		}
		steerFields := map[string]any{
			"threadId":       thread,
			"expectedTurnId": turnID,
			// Forward every original input item (text, image, file/video
			// references) in order. The planner validated them; never rebuild
			// from Text(), which would drop attachments and captions.
			"input": entry.Inputs(),
		}
		// Keep the original client message identity on the steer too.
		if cid := entry.ClientUserMessageID(); cid != "" {
			steerFields["clientUserMessageId"] = cid
		}
		steerParams, _ := json.Marshal(steerFields)
		if err := call(ctx, "turn/steer", steerParams, nil); err != nil {
			return err
		}
		if err := deleteCodexSubmission(ctx, call, thread, entry.ID()); err != nil {
			d.SetSendNowDoubt(thread, entry.ID(), entry.ClientUserMessageID())
			return inDoubtRefusal("the Codex message was sent into the running turn but could not be removed from its queue: " + err.Error())
		}
		// The delete receipt alone is not enough: verify the submission is actually gone, as the
		// shared driver does, so a stale entry cannot be delivered again at turn end.
		after, lerr := ListCodexQueue(ctx, call, thread)
		if lerr != nil {
			d.SetSendNowDoubt(thread, entry.ID(), entry.ClientUserMessageID())
			return inDoubtRefusal("the Codex message was steered in but Persona could not verify its queue removal: " + lerr.Error())
		}
		if codexQueueHasID(after, entry.ID()) {
			d.SetSendNowDoubt(thread, entry.ID(), entry.ClientUserMessageID())
			return inDoubtRefusal("the Codex message was steered in but the queue still lists it")
		}
		d.SetSendNowDoubt(thread, "", "")
		rememberCodexQueueTexts(d, thread, after)
		return nil
	}

	// No running turn. Codex pauses auto-drain only after an interrupted turn; a normally
	// completed turn already drained its queue, so there is nothing safe to start here.
	if !interrupted {
		return queueRefusal("send_now_unsupported",
			"the Codex turn just ended, so Send now cannot steer into it without starting a new turn", nil)
	}
	entry, perr := codexqueue.PlanCodexQueuedStart(want, entries)
	if perr != nil {
		return perr
	}
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	startParams, _ := json.Marshal(map[string]any{
		"threadId":           thread,
		"queuedSubmissionId": entry.ID(),
	})
	if err := call(ctx, "thread/queue/start", startParams, &started); err != nil {
		var rejected *nodekit.CodexError
		if errors.As(err, &rejected) {
			return queueRefusal("send_now_unsupported", rejected.Error(), nil)
		}
		return err
	}
	d.TurnStarted(started.Turn.ID)
	d.RememberQueue(ctx, thread)
	return nil
}

// reconcileSendNowDoubt resolves a previously steered submission whose queue
// removal was unconfirmed. The steer already succeeded, so it must never be
// sent again: this only re-checks the queue and finishes the delete. Other
// entries are left untouched and the next Send-now click handles them.
func reconcileSendNowDoubt(
	ctx context.Context,
	call CodexQueueCallFunc,
	d CodexSendNowDeps,
	thread, doubtID, doubtCID string,
	entries []CodexQueueEntry,
) error {
	if !codexQueueHasID(entries, doubtID) {
		// Codex drained the entry (turn end) or the earlier delete landed;
		// the acknowledged steer is the delivery record.
		d.SetSendNowDoubt(thread, "", "")
		rememberCodexQueueTexts(d, thread, entries)
		return nil
	}

	if err := deleteCodexSubmission(ctx, call, thread, doubtID); err != nil {
		// The delete response may have been lost while the server removed the
		// row. Re-list before giving up: an absent entry means it is done.
		after, lerr := ListCodexQueue(ctx, call, thread)
		if lerr == nil && !codexQueueHasID(after, doubtID) {
			d.SetSendNowDoubt(thread, "", "")
			rememberCodexQueueTexts(d, thread, after)
			return nil
		}
		d.SetSendNowDoubt(thread, doubtID, doubtCID)
		return inDoubtRefusal("the Codex message was steered in but its queue removal is still unconfirmed: " + err.Error())
	}

	after, lerr := ListCodexQueue(ctx, call, thread)
	if lerr != nil {
		d.SetSendNowDoubt(thread, doubtID, doubtCID)
		return inDoubtRefusal("the Codex message was steered in but Persona could not verify its queue removal: " + lerr.Error())
	}
	if codexQueueHasID(after, doubtID) {
		d.SetSendNowDoubt(thread, doubtID, doubtCID)
		return inDoubtRefusal("the Codex message was steered in but the queue still lists it")
	}
	d.SetSendNowDoubt(thread, "", "")
	rememberCodexQueueTexts(d, thread, after)
	return nil
}

func deleteCodexSubmission(ctx context.Context, call CodexQueueCallFunc, thread, submissionID string) error {
	deleteParams, _ := json.Marshal(map[string]any{
		"threadId":           thread,
		"queuedSubmissionId": submissionID,
	})
	return call(ctx, "thread/queue/delete", deleteParams, nil)
}

func codexQueueHasID(entries []CodexQueueEntry, id string) bool {
	for _, e := range entries {
		if e.ID() == id {
			return true
		}
	}
	return false
}

func rememberCodexQueueTexts(d CodexSendNowDeps, thread string, entries []CodexQueueEntry) {
	texts := make([]string, 0, len(entries))
	for _, e := range entries {
		if tx := e.Text(); tx != "" {
			texts = append(texts, tx)
		}
	}
	d.RememberTexts(thread, texts)
}

// inDoubtRefusal keeps delivered="unknown": the steer may have arrived.
func inDoubtRefusal(message string) error {
	return queueRefusal("send_now_in_doubt", message, map[string]any{"delivered": "unknown"})
}

// queueRefusal matches the node refusal envelope: delivery is never "none"
// because the message was not completed through this path.
func queueRefusal(code, message string, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	if _, ok := data["delivered"]; !ok {
		data["delivered"] = "none"
	}
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: b}
}
