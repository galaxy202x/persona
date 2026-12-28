// Package recordwire holds the shared JSON persistence shapes of a node session
// record that the node root, agentexec and the execution homes decode together:
// the queued model pick and the third-party MCP policy. The merge rules and the
// record itself stay in the parent record package; these are the wire records.
//
//persona:layer contract
package recordwire

import (
	"github.com/nwverse/persona/server/internal/proto"
)

// QueuedModel belongs to the process that was running when the model was picked.
// Only the embedded value leaves the node as part of a session row.
type QueuedModel struct {
	proto.QueuedModel
	Pane         string `json:"pane"`
	PID          int    `json:"pid,omitempty"`
	ProcessStart string `json:"process_start,omitempty"`
	ModelApplied bool   `json:"model_applied,omitempty"`
	// Non-nil after /model opened its own confirmation. Never type it twice
	// or answer the question. A negative offset means there was no transcript.
	ConfirmationOffset *int64 `json:"confirmation_offset,omitempty"`
}

func (q *QueuedModel) Failed(reason string) *QueuedModel {
	if q == nil {
		return nil
	}
	if q.Error != "" {
		return q
	}
	failed := *q
	if q.ConfirmationOffset != nil {
		off := *q.ConfirmationOffset
		failed.ConfirmationOffset = &off
	}
	failed.Error = reason
	return &failed
}
