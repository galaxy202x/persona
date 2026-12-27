package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// RouteConversationBranch serves read-only historical branch snapshots on demand (#18238).
const RouteConversationBranch = "GET /api/v1/assistant/conversations/{mid}/{sid}/branches/{branch_id}"

// RouteSessionCheckpoints lists a session's turn checkpoints for the Rewind menu (Labs: workspace_checkpoint_rewind).
// The manager asks the computer's node; the hub relays this route like the others.
const RouteSessionCheckpoints = "GET /api/v1/sessions/{mid}/{sid}/checkpoints"

// RouteSessionContextDetail reads the current segment on demand.
const RouteSessionContextDetail = "GET /api/v1/sessions/{mid}/{sid}/context-detail"

// Node RPC methods invoked by the Assistant Manager for conversation rewind and history branches (#18238).
const (
	DeviceSessionRewind        = "session.rewind"
	DeviceSessionRewindPreview = "session.rewind_preview" // what a rewind to an item would do; changes nothing
	DeviceSessionItem          = "session.item"
	DeviceSessionBranches      = "session.branches"
	DeviceSessionBranchSubtree = "session.branch_subtree"
	// DeviceCheckpointList lists a session's turn checkpoints (refs/persona/checkpoints/<session>/<turn>); the
	// pre-check of an atomic code-and-conversation rewind and the rewind menu's source.
	DeviceCheckpointList = "checkpoint.list"
	// DeviceCheckpointRestore puts the working tree back to one turn's checkpoint after its conversation was
	// rewound, writing a pre-restore safety ref first (node/checkpoint.go).
	DeviceCheckpointRestore = "checkpoint.restore"
)

// CheckpointTurn is one turn the node captured.
type CheckpointTurn struct {
	Turn      int64     `json:"turn"`
	Ref       string    `json:"ref"`
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"created_at"`
	Changed   int       `json:"changed"`
}

// CheckpointsResponse is GET /api/v1/sessions/{mid}/{sid}/checkpoints.
type CheckpointsResponse struct {
	Checkpoints []CheckpointTurn `json:"checkpoints"`
}

func init() {
	Routes = append(Routes, RouteConversationBranch, RouteSessionCheckpoints, RouteSessionContextDetail)
}

// ConversationBranchResponse is the wire response for GET /api/v1/assistant/conversations/{mid}/{sid}/branches/{branch_id}.
type ConversationBranchResponse struct {
	BranchID           proto.BranchID      `json:"branch_id"`
	GroupID            proto.BranchGroupID `json:"group_id"`
	AnchorItemID       proto.ItemID        `json:"anchor_item_id"`
	ReplacedItemID     proto.ItemID        `json:"replaced_item_id"`
	SupersededByItemID proto.ItemID        `json:"superseded_by_item_id,omitempty"`
	VersionIndex       int                 `json:"version_index"`
	Total              int                 `json:"total,omitempty"`
	ReturnVersionIndex int                 `json:"return_version_index,omitempty"`
	Kind               proto.BranchKind    `json:"kind"`
	Source             proto.BranchSource  `json:"source"`
	ReadOnly           bool                `json:"read_only"`
	Partial            bool                `json:"partial"`
	ItemCount          int                 `json:"item_count"`
	CreatedAt          time.Time           `json:"created_at,omitzero"`
	Items              []proto.Item        `json:"items"`
	Feed               []FeedItem          `json:"feed"`
}

// RewindCut is what one rewind left out of a Claude transcript: its first and last line. Keep: the file alone does not show a
// later reader the same (transcript/rewind_point.go), so the node remembers it for the life of the file.
type RewindCut struct {
	From string `json:"from"`
	Last string `json:"last"`
	Keep bool   `json:"keep,omitempty"`
}

// RewindReport is what a rewind took out of the conversation, as the node that did it says in the answer ("cut", when it was asked for
// with report_cut). It is the one record of it: the manager keeps the branch from it and reads nothing back.
type RewindReport struct {
	Items []proto.Item `json:"items"`
	// Omitted are the ids of the items between the two halves of Items, when there are too many to say them all.
	Omitted []proto.ItemID `json:"omitted,omitempty"`
	// After is the item the conversation goes on after, "" for none in this transcript.
	After proto.ItemID `json:"after,omitempty"`
}

// RewindHeldID names a message for as long as it is held, to the manager too. It is a UUID, the one Claude Code gets the message under.
type RewindHeldID string

// RewindHeld is a message a rewind took back from Claude Code before it had started: it goes in again after the rewind, ahead of
// anything newer. The conversation's stored state keeps it until then, so neither a restart nor a lost connection drops it.
type RewindHeld struct {
	ID          RewindHeldID        `json:"id,omitempty"`
	Text        string              `json:"text,omitempty"`
	Images      []proto.Image       `json:"images,omitempty"`
	Supervision bool                `json:"supervision,omitempty"`
	ClientMsgID wireids.ClientMsgID `json:"client_msg_id,omitempty"`
	OnceID      RelayOnceID         `json:"once_id,omitempty"`
	// SkillOwner: whose skills Text picks from. The manager says it with a send, and a picked skill is not found without it.
	SkillOwner string `json:"skill_owner,omitempty"`
	// FailedAt is when the first try that did not go in began (Unix seconds), 0 before that, and Failure is why it did not.
	FailedAt int64  `json:"failed_at,omitempty"`
	Failure  string `json:"failure,omitempty"`
	// Refused is why it will never be sent: what is left is to give it to the manager.
	Refused string `json:"refused,omitempty"`
}

// NodeHeldRefused: HeldRefused → {}. A node's word that a conversation refuses for good a message a rewind took back; the manager
// keeps it with the owner's undelivered messages (proto.Session.Undelivered), and only then the node forgets it.
const NodeHeldRefused = "assistant.held_refused"

// HeldRefused is NodeHeldRefused's params; Reason is why, in words.
type HeldRefused struct {
	SessionID wireids.SessionID `json:"session_id"`
	Message   RewindHeld        `json:"message"`
	Reason    string            `json:"reason"`
}

// RewindPreviewParams names the item a preview is asked for.
type RewindPreviewParams struct {
	TargetItemID proto.ItemID `json:"target_item_id"`
}

// RewindPreview is what a rewind to an item would do, as the client shows it before asking for it.
type RewindPreview struct {
	TargetItemID proto.ItemID `json:"target_item_id"`          // the first item that goes
	Moved        bool         `json:"moved,omitempty"`         // that is earlier than the item asked for
	MidTurn      bool         `json:"mid_turn,omitempty"`      // the turn it is in keeps its beginning
	Turns        int          `json:"turns"`                   // how many turns start in what goes
	FirstMessage bool         `json:"first_message,omitempty"` // nothing is left
	Working      bool         `json:"working,omitempty"`       // a turn is running: the rewind has to stop it
	Supervision  int          `json:"supervision,omitempty"`   // of what goes: task supervision messages, not sent again
	Relayed      int          `json:"relayed,omitempty"`       // and messages relayed from another conversation
	Waiting      int          `json:"waiting,omitempty"`       // messages not started yet, sent again after the rewind
	// ToldAgain is the manager's word that what those messages told is not lost: a task that still needs attention is brought up once
	// more, and the conversation that sent one sees that it was rewound. An older manager does not do that, and does not say it.
	ToldAgain bool `json:"told_again,omitempty"`
	// Boundary is how far this looked: the rewind sends it back (expected_boundary) and is refused when more came since.
	Boundary string `json:"boundary,omitempty"`
}
