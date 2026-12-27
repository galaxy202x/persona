package modapi

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ScheduledScript is the module-facing view of the reviewed node program
// contract; modules never import internal/proto directly.
type ScheduledScript = proto.ScheduledScript

// ScriptJSON is the only artifact output format a module may request.
const ScriptJSON = proto.ScriptJSON

// ManualRequestID is the module-scoped idempotency identity of one
// owner-requested collection run. The client supplies it; the scheduler
// never derives or accepts a task/script/destination from it.
type ManualRequestID string

// ScheduleRunID is the scheduler's durable identity for one occurrence of an
// owned task. It is the only occurrence identity a consumer may use for
// idempotency.
type ScheduleRunID string

// OwnedScheduleID identifies the underlying scheduled task.
type OwnedScheduleID = assistantwire.ScheduledTaskID

// ErrScheduleUnavailable means the built-in schedules slot is not live for the
// calling module: it is unloaded, the slot is not declared, or its consumer
// is gone. Calls fail closed; a stale registration never silently succeeds.
var ErrScheduleUnavailable = errors.New("module schedule slot is not live")

// ErrScheduleNotEligible means a registered slot consumer admitted an
// occurrence only to find the tenure, cycle, permission or binding stale.
// The scheduler settles the occurrence as a quiet skip, not a failure retry.
var ErrScheduleNotEligible = errors.New("schedule occurrence is not eligible")

// ErrOwnedRunBusy means another occurrence of the same owned task is still
// running. The caller coalesces against the in-flight request identity rather
// than starting a second execution.
var ErrOwnedRunBusy = errors.New("owned schedule occurrence is already running")

// OwnedScheduleReader is scoped by the host to one manager, loaded module and
// declared schedule slot. Inspect looks up a reverse binding by the owner's
// opaque key. A stale registration must return an error on every call.
type OwnedScheduleReader interface {
	Inspect(context.Context, string) (OwnedSchedule, error)
}

// OwnedSchedule is a live projection. Generation identifies the approved
// task definition. Activation changes when the module is unloaded and reloaded.
type OwnedSchedule struct {
	// GrantedEvent is empty unless the current script approval covers this exact
	// task, generation and module slot. Approved alone only describes the slot.
	GrantedEvent string
	EventSince   time.Time

	OwnerKey   string
	TaskID     OwnedScheduleID
	Generation uint64
	Activation uint64
	Enabled    bool
	Approved   bool
	// Timing belongs to the scheduler. An attempt is not a measurement receipt.
	NextRunAt     time.Time
	LastAttemptAt time.Time
	// Collector describes the approved program bound to this task. Internal
	// to the manager/module boundary; never project its machine or digest.
	Collector CollectorGrant
}

// ScheduleOccurrence is the scheduler-admitted occurrence handed to a slot
// consumer. RunID is the scheduler's durable run identity; it is the only
// occurrence identity a consumer may use for idempotency.
type ScheduleOccurrence struct {
	OwnerKey string
	TaskID   OwnedScheduleID
	RunID    ScheduleRunID
	// RequestID is the module's durable manual-admission identity for an
	// on-demand run. It is empty for scheduled occurrences. A retry with the
	// same request identity must never start a second execution.
	RequestID ManualRequestID
	// EventKey is the module's durable event-admission identity for an
	// event-triggered occurrence. It is empty for scheduled and manual runs.
	// A retry with the same event key must never start a second execution.
	EventKey string
}

// ScheduleArtifactConsumer is the optional consumer extension for an
// approved json_v1 script: the scheduler executes the pinned program and
// hands its validated artifact payload to the module, which owns admission
// and the guarded ledger commit.
type ScheduleArtifactConsumer interface {
	DispatchArtifact(context.Context, ScheduleOccurrence, json.RawMessage) error
}

// CollectorMachineID is the node identity a module's collector program is pinned to, passed through the SPI as an
// alias of wireids.MachineID so modules do not import internal/wireids directly. It keeps the schema wire name out
// of this package's own declarations.
type CollectorMachineID = wireids.MachineID

// CollectorGrant is the internal, manager-scoped projection of the immutable
// collector approval bound to an owned task. It never leaves the module host
// boundary: the web board projection omits machine, source and digest.
type CollectorGrant struct {
	Approved    bool
	AllowManual bool
	MachineID   CollectorMachineID
	Consumer    string
	Generation  uint64
	// Manifest is the owner-approved specification text verified against the
	// current approval digest. Empty unless approved with a manifest.
	Manifest string
}

// CollectorSpec is the module-owned reviewed program the owner authorizes
// for one owned task. The module supplies the fixed source; the caller cannot
// choose an existing approval digest or a destination.
type CollectorSpec struct {
	// MachineID is the pinned node that must run the program.
	MachineID wireids.MachineID
	// Directory is the symlink-free absolute working directory verified on node.
	Directory string
	// Program is the complete immutable scope (interpreter, source, args, output).
	Program proto.ScheduledScript
	// EveryMinutes optionally updates the owned interval cadence together with
	// owner approval. Zero preserves the task's existing cadence.
	EveryMinutes int
	// Manifest is optional human-readable specification text displayed on the
	// owner approval card and pinned into the approval digest. The scheduler
	// never interprets it.
	Manifest string
	// AllowManual permits owner-requested runs in addition to scheduled ticks.
	AllowManual bool
	// EventSource names the single internal event source the owner review may
	// approve for event-triggered runs. Empty leaves the event grant absent;
	// manual and scheduled approvals never imply it.
	EventSource string
	// CallerMachine and CallerSession target the owner review card when the
	// request came from a live device session; empty addresses the owner in person.
	CallerMachine string
	CallerSession string
}

// OwnedManualRun is the outcome of one synchronous owned manual dispatch.
// Unknown means the node call outcome was lost; the module must keep the
// admission open and never blindly execute again.
type OwnedManualRun struct {
	RunID   ScheduleRunID
	Unknown bool
}

// OwnedEventRun is the outcome of one synchronous owned event dispatch.
// Unknown means the node call outcome was lost; the module must keep the event
// admission terminal-unknown and never replay the same event key.
type OwnedEventRun struct {
	RunID   ScheduleRunID
	Unknown bool
}

// Manual admission states persisted by the module. They are distinct from the
// scheduler run status and from the ledger measurement timestamp.
const (
	ManualStateAccepted  = "accepted"
	ManualStateExecution = "execution"
	ManualStateCommitted = "committed"
	ManualStateFailed    = "failed"
	ManualStateUnknown   = "unknown"
)

// ScheduleConsumer receives admitted occurrences for one declared slot. It
// performs the module's own admission and ledger commit; the scheduler stays
// the authority for timing and recovery.
type ScheduleConsumer interface {
	DispatchSchedule(context.Context, ScheduleOccurrence) error
}

// OwnedTaskSpec is the module policy for its one dedicated task. The host owns
// the task definition and generic task APIs cannot change it.
type OwnedTaskSpec struct {
	Slot string
	Key  string
	// Direction and Tenure name the authoritative seat the key belongs to. The
	// host stores them for the commit-boundary fence; the module cannot alter
	// them through the scheduler.
	Direction    string
	Tenure       string
	Title        string
	Repeat       string
	Time         string
	EveryMinutes int
	Cron         string
	Until        time.Time
}

// SchedulePort is the manager- and module-scoped built-in schedules port. It
// registers the module's live consumer and manages the reverse-bound task for
// one opaque owner key (a direction tenure).
type SchedulePort interface {
	// RegisterSlot binds a consumer to a slot declared in the module manifest.
	// The registration is live only while the module is loaded.
	RegisterSlot(slot string, consumer ScheduleConsumer) error
	// EnsureTask creates the dedicated task disabled on first use and returns
	// the reverse projection. Repeating the call for the same key is idempotent.
	EnsureTask(ctx context.Context, spec OwnedTaskSpec) (OwnedSchedule, error)
	// Inspect returns the current reverse binding for the owner key.
	Inspect(ctx context.Context, ownerKey string) (OwnedSchedule, error)
	// SetEnabled arms or disarms the task only when the exact reverse binding
	// still matches. Arming a task never replays disabled periods.
	SetEnabled(ctx context.Context, ownerKey string, enabled bool) (OwnedSchedule, error)
	// Retire disables the task only when key and task id match exactly.
	Retire(ctx context.Context, ownerKey string, taskID OwnedScheduleID) error
	// AuthorizeCollector presents the owner-only review card for the
	// module-owned immutable collector scope and binds the digest to the exact
	// owned task generation. The module cannot supply a digest or widen scope.
	AuthorizeCollector(ctx context.Context, ownerKey string, spec CollectorSpec) (OwnedSchedule, error)
	// RunOwnedManual durably admits and executes one on-demand occurrence for
	// the bound task under requestID. It never advances the scheduled cursor and
	// refuses while another occurrence is running. The live slot consumer
	// performs module admission and the guarded artifact commit.
	RunOwnedManual(ctx context.Context, ownerKey, requestID string) (OwnedManualRun, error)
	// RunOwnedEvent durably claims and executes one event-triggered occurrence
	// for the bound task under eventKey. The approved event grant must name
	// eventName and mergedAt must fall inside the current enabled period. It
	// never advances the scheduled cursor and never infers event permission
	// from the manual grant or slot registration.
	RunOwnedEvent(ctx context.Context, ownerKey, eventKey, eventName string, mergedAt time.Time) (OwnedEventRun, error)
}

// ScheduleBackend is the manager-wide core implementation of owned-task
// storage. The kernel binds ModuleID before handing it to a module.
type ScheduleBackend interface {
	EnsureOwnedTask(ctx context.Context, moduleID ModuleID, spec OwnedTaskSpec) (OwnedSchedule, error)
	InspectOwnedTask(ctx context.Context, moduleID ModuleID, ownerKey string) (OwnedSchedule, error)
	SetOwnedTaskEnabled(ctx context.Context, moduleID ModuleID, ownerKey string, enabled bool) (OwnedSchedule, error)
	RetireOwnedTask(ctx context.Context, moduleID ModuleID, ownerKey string, taskID OwnedScheduleID) error
	AuthorizeOwnedCollector(ctx context.Context, moduleID ModuleID, ownerKey string, spec CollectorSpec) (OwnedSchedule, error)
	RunOwnedManual(ctx context.Context, moduleID ModuleID, ownerKey, requestID string) (OwnedManualRun, error)
	RunOwnedEvent(ctx context.Context, moduleID ModuleID, ownerKey, eventKey, eventName string, mergedAt time.Time) (OwnedEventRun, error)
}

// RecordOwnershipFence is the host commit-boundary token for a module batch
// that belongs to one owned schedule. The kernel fills ModuleID from the
// caller's record space; the module supplies the binding identity it admitted.
type RecordOwnershipFence struct {
	OwnerKey   string
	TaskID     OwnedScheduleID
	Generation uint64
	Activation uint64
	TenureID   WorkspaceTenureID
}
