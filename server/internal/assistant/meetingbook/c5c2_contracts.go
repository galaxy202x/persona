package meetingbook

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Wave C5c2 private host contracts (Tracking #36339). The recording extension reaches these through the Manager's
// authenticated session UDS; they are not Hub routes and carry no scopes of their own. Shapes stay unexported with
// exported aliases so this application package adds no exported-field ratchet record. The Manager transport names
// the aliases in its narrow backend interface; the Assistant adapter constructs them through the same aliases.
//
// Every request has a closed vocabulary and bounded values. There is deliberately no cwd, tool list, permission mode,
// arbitrary recipient, purpose, credential or model override: the host binds those to the current recording run.

// domainRef identifies the recording a bound session, todo or delivery belongs to.
type domainRef struct {
	RecordingID string `json:"recording_id"`
}

// DomainRef is the exported alias of DomainRef's wire shape.
type DomainRef = domainRef

// sessionRef is one conversation on one machine. The two ids are independent: a logical session may be reported with
// the machine that currently owns it.
type sessionRef struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
}

// SessionRef is the exported alias of a conversation coordinate.
type SessionRef = sessionRef

// Bound session modes. Anything else is refused before a backend call. "main" starts or sends to the owner's main
// conversation; "room" is a bound meeting room (sends only: EnsureRoom makes it); "followup" is the recording's bound follow-up; "agent" is a session the
// owner selected for this action and therefore also needs an opaque OwnerActionRef.
const (
	BoundModeMain     = "main"
	BoundModeRoom     = "room"
	BoundModeFollowup = "followup"
	BoundModeAgent    = "agent"
)

// BoundSourceMeeting is the source of a message that holds other people's words, or the host's about the meeting: only
// into its room, and never taken for the owner's. A message without a source is the owner's own.
const BoundSourceMeeting = "meeting"

// Resolve states: found gives the current Session; absent is a confirmed no-session answer; unknown means the host
// could not read the authoritative answer and the caller must keep any pending record.
const (
	BoundResolveFound   = "found"
	BoundResolveAbsent  = "absent"
	BoundResolveUnknown = "unknown"
)

// Send states: sent is a known accepted send; not_sent is a definite pre-send refusal (safe to roll back a provisional
// mark); unknown means the outcome cannot be established and the caller must not retry blindly.
const (
	BoundDeliverySent    = "sent"
	BoundDeliveryNotSent = "not_sent"
	BoundDeliveryUnknown = "unknown"
)

// Assigned model slots. The host maps each to exactly one existing Assistant model purpose; the request cannot name
// a purpose or candidate model.
const (
	ModelSlotMinutes    = "minutes"
	ModelSlotCompress   = "compress"
	ModelSlotTitle      = "title"
	ModelSlotAnswer     = "answer"
	ModelSlotExplainer  = "explainer"
	ModelSlotPrivateAsk = "private_ask"
)

// Model purpose IDs fixed by the host for the assigned slots.
const (
	ModelPurposeMinutes    = "meeting.minutes"
	ModelPurposeCompress   = "kb.compress"
	ModelPurposeTitle      = "meeting.title"
	ModelPurposeAnswer     = "meeting.answer"
	ModelPurposeExplainer  = "meeting.explainer"
	ModelPurposePrivateAsk = "meeting.private_ask"
)

// AssignedModelPurpose maps a closed slot to the only Assistant model purpose it may use. The bool is false for any
// other slot; no caller-supplied purpose is ever accepted.
func AssignedModelPurpose(slot string) (string, bool) {
	switch slot {
	case ModelSlotMinutes:
		return ModelPurposeMinutes, true
	case ModelSlotCompress:
		return ModelPurposeCompress, true
	case ModelSlotTitle:
		return ModelPurposeTitle, true
	case ModelSlotAnswer:
		return ModelPurposeAnswer, true
	case ModelSlotExplainer:
		return ModelPurposeExplainer, true
	case ModelSlotPrivateAsk:
		return ModelPurposePrivateAsk, true
	default:
		return "", false
	}
}

// assignedModelRequest is one completion on a host-assigned purpose. Input keeps the published model.complete
// message, schema, timeout and token fields; the transport rejects its Models/Candidates overrides.
type assignedModelRequest struct {
	Slot  string                            `json:"slot"`
	Input assistantwire.ModelCompleteParams `json:"input"`
}

// AssignedModelRequest is the exported alias of the model request.
type AssignedModelRequest = assignedModelRequest

// startBoundRequest starts a bound conversation. NewSessionID, origin, profile, cwd, launcher, tools and permission
// mode are host-owned and therefore absent.
type startBoundRequest struct {
	DomainRef       DomainRef     `json:"domain_ref"`
	Mode            string        `json:"mode"`
	ClientMessageID string        `json:"client_message_id"`
	Text            string        `json:"text"`
	Images          []proto.Image `json:"images,omitempty"`
	OwnerActionRef  string        `json:"owner_action_ref,omitempty"`
}

// StartBoundRequest is the exported alias of a bound start.
type StartBoundRequest = startBoundRequest

// sendBoundRequest sends into Target. Mode binds the host's authorization rule, not a routing choice made by the
// extension.
type sendBoundRequest struct {
	DomainRef       DomainRef     `json:"domain_ref"`
	Target          SessionRef    `json:"target"`
	Mode            string        `json:"mode"`
	Source          string        `json:"source,omitempty"` // BoundSourceMeeting, or the owner's
	ClientMessageID string        `json:"client_message_id"`
	Text            string        `json:"text"`
	Images          []proto.Image `json:"images,omitempty"`
	OwnerActionRef  string        `json:"owner_action_ref,omitempty"`
}

// SendBoundRequest is the exported alias of a bound send.
type SendBoundRequest = sendBoundRequest

// boundSendResult reports the delivery classification. Unknown is not a permission to resend.
type boundSendResult struct {
	State string `json:"state"`
}

// BoundSendResult is the exported alias of a send result.
type BoundSendResult = boundSendResult

// Room states of EnsureRoom and RoomStatus.
const (
	RoomReady       = "ready"
	RoomUnavailable = "unavailable"

	RoomStateIdle    = "idle"    // it can take a message
	RoomStateBusy    = "busy"    // a turn or a compaction runs, or something waits on it
	RoomStateOffline = "offline" // its computer cannot be reached
	RoomStateGone    = "gone"    // its computer lists no such session
)

// What came of asking for a compaction. Refused may be asked again later, unsupported never; unknown may run.
const (
	RoomCompactStarted     = "started"
	RoomCompactNotRunning  = "not_running"
	RoomCompactRefused     = "refused"
	RoomCompactUnsupported = "unsupported"
	RoomCompactUnknown     = "unknown"
)

// ensureRoomResult is the recording's room, or why it has none now (a recordingwire.Room* problem).
type ensureRoomResult struct {
	State   string      `json:"state"`
	Problem string      `json:"problem,omitempty"`
	Session *SessionRef `json:"session,omitempty"`
}

// EnsureRoomResult is the exported alias of what EnsureRoom answers.
type EnsureRoomResult = ensureRoomResult

// roomRequest names a recording's room.
type roomRequest struct {
	DomainRef DomainRef  `json:"domain_ref"`
	Target    SessionRef `json:"target"`
}

// RoomRequest is the exported alias of a request about a room.
type RoomRequest = roomRequest

// roomCompaction is the room's last compaction, as its computer says it.
type roomCompaction struct {
	State     string    `json:"state"` // running, done or failed
	Error     string    `json:"error,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

// RoomCompaction is the exported alias of a room's compaction.
type RoomCompaction = roomCompaction

// roomStatusResult is how a room is now.
type roomStatusResult struct {
	State         string          `json:"state"`
	Running       bool            `json:"running,omitempty"` // its process runs
	UpdatedAt     time.Time       `json:"updated_at,omitzero"`
	ContextTokens int32           `json:"context_tokens,omitempty"`
	Compaction    *RoomCompaction `json:"compaction,omitempty"`
}

// RoomStatusResult is the exported alias of a room's status.
type RoomStatusResult = roomStatusResult

// compactRoomResult says whether a compaction was started.
type compactRoomResult struct {
	State string `json:"state"`
}

// CompactRoomResult is the exported alias of what CompactRoom answers.
type CompactRoomResult = compactRoomResult

// roomTurnRequest identifies one sent room message, never the room's latest turn.
type roomTurnRequest struct {
	DomainRef       DomainRef  `json:"domain_ref"`
	Target          SessionRef `json:"target"`
	ClientMessageID string     `json:"client_message_id"`
}

// RoomTurnRequest is the exported alias of the exact-turn read request.
type RoomTurnRequest = roomTurnRequest

// roomTurnSource is one validated recording or project used by this turn.
type roomTurnSource struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
	When string `json:"when,omitempty"`
	// Start and End are the earlier meeting's span (recordingwire.AskSource).
	Start time.Time `json:"start,omitzero"`
	End   time.Time `json:"end,omitzero"`
}

// RoomTurnSource is the exported alias of a room answer source.
type RoomTurnSource = roomTurnSource

// roomTurnResult is the settled result of one exact room turn. OwnerActionable
// is set only for a current, non-transient turn error the owner must resolve.
type roomTurnResult struct {
	Text            string           `json:"text"`
	TurnError       string           `json:"turn_error,omitempty"`
	OwnerActionable bool             `json:"owner_actionable,omitempty"`
	Sources         []RoomTurnSource `json:"sources,omitempty"`
}

// RoomTurnResult is the exported alias of an exact room turn result.
type RoomTurnResult = roomTurnResult

// resolveBoundRequest asks whether the recording's bound conversation exists. Expected, when present, is the
// coordinate a pending creation named; the host may instead find the conversation by its origin.
type resolveBoundRequest struct {
	DomainRef DomainRef   `json:"domain_ref"`
	Expected  *SessionRef `json:"expected,omitempty"`
}

// ResolveBoundRequest is the exported alias of a bound lookup.
type ResolveBoundRequest = resolveBoundRequest

// resolveBoundResult is the authoritative-ish answer described by the state constants.
type resolveBoundResult struct {
	State   string      `json:"state"`
	Session *SessionRef `json:"session,omitempty"`
}

// ResolveBoundResult is the exported alias of a bound lookup result.
type ResolveBoundResult = resolveBoundResult

// Source todo states. deleted preserves the owner's deletion: a replay never resurrects the row.
const (
	SourceTodoCreated  = "created"
	SourceTodoExisting = "existing"
	SourceTodoDeleted  = "deleted"
)

// ensureSourceTodoRequest is one confirmed action item. SourceRef is the recording or day, Revision its minutes /
// recap version and ItemKey the stable action id. PriorTodoID is the old derived id when the caller has one; the host
// may claim an existing compatible legacy row but never recreates a deleted one.
type ensureSourceTodoRequest struct {
	SourceRef   string `json:"source_ref"`
	Revision    int    `json:"revision"`
	ItemKey     string `json:"item_key"`
	Title       string `json:"title"`
	Notes       string `json:"notes,omitempty"`
	DueDate     string `json:"due_date,omitempty"`
	PriorTodoID string `json:"prior_todo_id,omitempty"`
}

// EnsureSourceTodoRequest is the exported alias of a confirmed source to-do.
type EnsureSourceTodoRequest = ensureSourceTodoRequest

// sourceTodoItem is the bounded public view returned by EnsureSourceTodo. It deliberately carries no agents,
// provenance maps or raw waiting questions.
type sourceTodoItem struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Notes     string     `json:"notes"`
	Done      bool       `json:"done"`
	DoneAt    *time.Time `json:"done_at,omitempty"`
	DueDate   string     `json:"due_date,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// SourceTodoItem is the exported alias of the to-do view.
type SourceTodoItem = sourceTodoItem

// ensureSourceTodoResult reports the durable state and the current row when one exists.
type ensureSourceTodoResult struct {
	ID    string          `json:"id"`
	Item  *SourceTodoItem `json:"item,omitempty"`
	State string          `json:"state"`
}

// EnsureSourceTodoResult is the exported alias of the ensure result.
type EnsureSourceTodoResult = ensureSourceTodoResult

// guardPolicySnapshot is the quiet/long reminder configuration. Durations are seconds so the wire contract stays
// language- and duration-encoding-neutral; zero disables the corresponding reminder.
type guardPolicySnapshot struct {
	QuietSeconds int  `json:"quiet_seconds"`
	LimitSeconds int  `json:"limit_seconds"`
	AutoEnd      bool `json:"auto_end"`
}

// GuardPolicySnapshot is the exported alias of the guard policy.
type GuardPolicySnapshot = guardPolicySnapshot

// dayStagingSnapshot is the all-day audio staging switch and its bounded upload window in seconds.
type dayStagingSnapshot struct {
	UploadEnabled bool `json:"upload_enabled"`
	WindowSeconds int  `json:"window_seconds"`
}

// DayStagingSnapshot is the exported alias of the day-audio policy.
type DayStagingSnapshot = dayStagingSnapshot

// policySnapshot is one consistent read of the settings the recording rules need. Main is null when the owner has no
// main conversation on this Manager.
type policySnapshot struct {
	Main                   *SessionRef         `json:"main,omitempty"`
	Guard                  GuardPolicySnapshot `json:"guard"`
	DebugSpeakerImport     bool                `json:"debug_speaker_import"`
	RoomReadPolicy         bool                `json:"room_read_policy"`
	Glossary               []string            `json:"glossary"`
	DayStaging             DayStagingSnapshot  `json:"day_staging"`
	LiveExplainerSupported bool                `json:"live_explainer_supported,omitempty"`
	LiveExplainerEnabled   bool                `json:"live_explainer_enabled"`
	LiveExplainerContext   string              `json:"live_explainer_context,omitempty"`
	PrivateAskSupported    bool                `json:"private_ask_supported,omitempty"`
	PrivateAskEnabled      bool                `json:"private_ask_enabled"`
	PrivateAskMode         string              `json:"private_ask_mode,omitempty"`
	Owner                  OwnerSnapshot       `json:"owner"`
}

// ownerSnapshot is what the recording rules need to know of the owner: whose times, words and evening they go by. A
// field the host cannot tell is empty.
type ownerSnapshot struct {
	Zone     string `json:"zone,omitempty"`      // IANA name, or Local: this computer's
	Name     string `json:"name,omitempty"`      // as the prompts call the owner
	Language string `json:"language,omitempty"`  // of a recording that says none
	Evening  string `json:"evening,omitempty"`   // HH:MM, the evening routine's time, on or off
	TextDays int    `json:"text_days,omitempty"` // how many days a recording's text is kept, absent for ever
}

// OwnerSnapshot is the exported alias of the owner's part of the policy read.
type OwnerSnapshot = ownerSnapshot

// PolicySnapshot is the exported alias of the policy read.
type PolicySnapshot = policySnapshot

// Closed delivery kinds.
const (
	DeliverMinutes       = "minutes"
	DeliverMinutesFailed = "minutes_failed"
	DeliverDayRecap      = "day_recap"
	DeliverGuard         = "guard"
)

// Closed destination classes. "phone" is the Hub notification, "feishu" the keyed Feishu copy and "channels" the
// existing enabled plugin-channel fan-out; none names an arbitrary recipient.
const (
	DestinationPhone    = "phone"
	DestinationFeishu   = "feishu"
	DestinationChannels = "channels"
)

// deliverRequest asks the host to run its existing delivery semantics for Kind. OccurrenceKey makes retries
// idempotent. RecordingID, Link and RelatedKey preserve the legacy meeting fields that the public notify request
// does not carry. Destinations are host-bound classes, never free-form recipients.
type deliverRequest struct {
	Kind          string    `json:"kind"`
	OccurrenceKey string    `json:"occurrence_key"`
	Destinations  []string  `json:"destinations"`
	DomainRef     DomainRef `json:"domain_ref"`
	RecordingID   string    `json:"recording_id,omitempty"`
	Link          string    `json:"link,omitempty"`
	RelatedKey    string    `json:"related_key,omitempty"`
	Title         string    `json:"title"`
	Body          string    `json:"body"`
}

// DeliverRequest is the exported alias of a delivery request.
type DeliverRequest = deliverRequest

// destinationResult is one destination's settled outcome. State is "sent", "held", "refused" or "unknown".
type destinationResult struct {
	Destination string `json:"destination"`
	State       string `json:"state"`
	Detail      string `json:"detail,omitempty"`
}

// DestinationResult is the exported alias of one delivery result.
type DestinationResult = destinationResult

// deliverResult is the aggregate receipt. Accepted means the host durably accepted the work; it does not claim every
// independent copy was sent. Unknown outcomes must not be replayed blindly by the caller.
type deliverResult struct {
	Accepted bool                `json:"accepted"`
	Unknown  bool                `json:"unknown"`
	Results  []DestinationResult `json:"results"`
}

// DeliverResult is the exported alias of a delivery receipt.
type DeliverResult = deliverResult

// Bounds of what the extension sends, in bytes.
const (
	refMost       = 256
	boundTextMost = 32 << 10
	// A batch of a meeting holds up to 12,000 characters of its lines (livealgo.FeedBatchRunes), four bytes each at
	// most, and as much again for their times, the questions answered and the lists.
	roomTextMost    = 2 * 4 * 12000
	boundImagesMost = 8
)

func validRef(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= refMost && !strings.ContainsRune(s, 0)
}

// Valid: r names a recording.
func (r domainRef) Valid() bool { return validRef(r.RecordingID) }

// Valid: r names a session on a machine.
func (r sessionRef) Valid() bool { return validRef(r.MachineID) && validRef(r.SessionID) }

// Valid: r names a recording and a session.
func (r roomRequest) Valid() bool { return r.DomainRef.Valid() && r.Target.Valid() }

// Refused is why r is malformed, as a code and words; "" when it is not.
func (r startBoundRequest) Refused() (code, why string) {
	switch {
	case !r.DomainRef.Valid():
		return "invalid_request", "domain_ref.recording_id is required and bounded"
	case r.Mode == BoundModeRoom || !validBoundMode(r.Mode, r.OwnerActionRef):
		return "invalid_mode", "mode must be main, followup or agent; agent needs owner_action_ref and other modes reject it"
	case !validBoundMessage(r.Text, r.ClientMessageID, len(r.Images), boundTextMost):
		return "invalid_request", "text or images and a bounded client_message_id are required"
	}
	return "", ""
}

// Refused is why r is malformed, as a code and words; "" when it is not.
func (r sendBoundRequest) Refused() (code, why string) {
	most := boundTextMost
	if r.Mode == BoundModeRoom {
		most = roomTextMost
	}
	switch {
	case !r.DomainRef.Valid() || !r.Target.Valid():
		return "invalid_request", "domain_ref and target machine_id/session_id are required and bounded"
	case !validBoundMode(r.Mode, r.OwnerActionRef):
		return "invalid_mode", "mode must be main, room, followup or agent; agent needs owner_action_ref and other modes reject it"
	case r.Source != "" && (r.Source != BoundSourceMeeting || r.Mode != BoundModeRoom):
		return "invalid_request", "source is meeting, only into a room, or absent"
	case !validBoundMessage(r.Text, r.ClientMessageID, len(r.Images), most):
		return "invalid_request", "text or images and a bounded client_message_id are required"
	}
	return "", ""
}

// validBoundMode applies the closed mode set and the owner-action requirement for an arbitrary selected Agent.
func validBoundMode(mode, ownerActionRef string) bool {
	switch mode {
	case BoundModeMain, BoundModeRoom, BoundModeFollowup:
		return ownerActionRef == ""
	case BoundModeAgent:
		return validRef(ownerActionRef)
	}
	return false
}

func validBoundMessage(text, clientMessageID string, images, textMost int) bool {
	return validRef(clientMessageID) && len(text) <= textMost && !strings.ContainsRune(text, 0) &&
		images <= boundImagesMost && (images > 0 || strings.TrimSpace(text) != "")
}
