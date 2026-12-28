package agentexec

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// SendRequest is one message to a session and what goes with it. A zero field is not sent. Where an empty value says
// something of its own the field is a pointer, or its comment says so. The session is the Binding's.
type SendRequest struct {
	Delivery
	// EmptyID: an empty ClientMsgID is sent as an empty one instead of being left out.
	EmptyID bool
	// OnceID is a relayed message's own id, beside the ClientMsgID.
	OnceID assistantwire.RelayOnceID
	// Unseen: the message was sent before and the node found that it never arrived.
	Unseen bool
	// Steer: the message joins the running turn. WakeOnSend: another session's message may wake this one.
	Steer, WakeOnSend bool
	// EchoSession is the companion session alias a pane send's echo record is keyed by, when the call addressed a pane
	// through that alias.
	EchoSession string
	// Source is the provenance attached to the owner's echo record.
	Source *proto.MessageSource

	Model, Effort string
	Orchestrator  *proto.OrchestratorConfig
	// FallbackModel and FallbackEffort are for an owner that does not know what the session ran on.
	FallbackModel, FallbackEffort string
	// Mode is the permission mode of the turn, PermissionMode the one the session is held to.
	Mode, PermissionMode string

	// EnforceReadonly: the turn must not write. ReadonlySandbox is the command prefix that keeps it from writing.
	EnforceReadonly bool
	ReadonlySandbox []string
	Channel         *ChannelSpec
	// NativeChannel: the session leaves the account it was routed to, for the owner's own.
	NativeChannel bool

	// RequireIdle refuses the message unless the session is idle, RequireCompaction unless that compaction was its last.
	RequireIdle       bool
	RequireCompaction string
	// CompactOnly, SilentCompaction and Compaction belong to a message that compacts the conversation: Compaction is
	// the one the owner reports when it settles.
	CompactOnly, SilentCompaction bool
	Compaction                    string

	// Assistant: the session is an assistant conversation. AssistantSession is its id, for an owner that asks for it.
	Assistant        bool
	AssistantSession string
	Env              map[string]string // sent when not nil
	Context          string
	Lang             string // of the notices the owner writes
	Supervision      *string
	Opening          *Opening
	MemoryDir        *string
	MemoryRules      string
	Profile          string
	BuiltinTools     []string // sent when not nil: an empty list allows none
	RestartWorker    bool
	Writes           *WriteBoundary

	Guest       *GuestIsolation
	Origin      *string
	OriginToken string
	InboxPolicy *InboxPolicy

	Reading AnswerReading
}

// ChannelID names an account: a launcher's name, or "native" for the owner's own sign-in.
type ChannelID string

// ChannelSpec is the account a session or a probe runs on, and its credentials: they stay in memory and on the local
// socket, never in a process's environment or arguments, a file or a log.
type ChannelSpec struct {
	ID       ChannelID         `json:"id"`
	AuthMode string            `json:"auth_mode"`
	Rev      string            `json:"rev,omitempty"`
	Scope    string            `json:"scope,omitempty"`
	Migrate  bool              `json:"migrate,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
}

// InboxPolicy is what the owner holds an Inbox conversation to.
type InboxPolicy struct {
	DenyReadPaths     []string `json:"deny_read_paths,omitempty"`
	ForbidElicitation bool     `json:"forbid_elicitation"`
	ForceCommandAsk   bool     `json:"force_command_ask"`
}

// Opening is the record an assistant conversation opened with: a new Revision makes the owner load the session again.
type Opening struct {
	Revision   int64    `json:"revision"`
	HideSkills []string `json:"hide_skills,omitempty"` // the skill directories the record lists already
}

// WriteBoundary is where an assistant conversation may write. Active is sent either way.
type WriteBoundary struct {
	Active     bool
	Sandbox    []string
	Profile    string
	Generation int64
}

// NewWriteBoundary takes a boundary as its policy gives it.
func NewWriteBoundary(active bool, sandbox []string, profile string, generation int64) *WriteBoundary {
	return &WriteBoundary{Active: active, Sandbox: sandbox, Profile: profile, Generation: generation}
}

// GuestIsolation keeps a guest's session apart. The owner proves with Token that it applies Policy.
type GuestIsolation struct {
	Token  string
	Policy GuestPolicy
}

// GuestPolicy is the isolation contract of a guest's session, the same for every owner (#20011).
type GuestPolicy struct {
	Kind              string   `json:"kind,omitempty"`
	Tools             []string `json:"tools"`
	Cwd               string   `json:"cwd"`
	StripBuiltinTools bool     `json:"strip_builtin_tools"`
	IsolateOwnerSetup bool     `json:"isolate_owner_setup"`
}

// AnswerReading is how a caller takes an answer that is not the object it should be.
type AnswerReading uint8

const (
	// ReadLoosely: whatever the owner answered, it took the message. What cannot be read was not said.
	ReadLoosely AnswerReading = iota
	// ReadCompaction fails when queued or the permission mode cannot be read.
	ReadCompaction
	// ReadAcknowledged fails when ok or queued cannot be read.
	ReadAcknowledged
)

// SendOutcome is how far an accepted message got. The zero value is no outcome: the message failed.
type SendOutcome uint8

const (
	// SendDelivered: the owner took the message in.
	SendDelivered SendOutcome = iota + 1
	// SendQueued: the owner holds the message behind the running turn.
	SendQueued
)

// SendAnswer is what the owner said of an accepted message. The zero value is no answer.
type SendAnswer struct {
	Outcome SendOutcome
	// QueuedDurable: the owner keeps the queued message over a restart.
	QueuedDurable bool
	// ContextReset: the owner started a new session for the message, which knows nothing of the conversation.
	ContextReset bool
	// PermissionMode is the mode the turn runs in, "" when the owner did not say.
	PermissionMode string
	// RouterIsolated: the owner confirms that the session is kept apart as a router's.
	RouterIsolated bool
	// Timing is the owner's own clock, in milliseconds by phase.
	Timing map[string]float64
}

// Queued reports whether the message only waits behind the running turn.
func (a SendAnswer) Queued() bool { return a.Outcome == SendQueued }
