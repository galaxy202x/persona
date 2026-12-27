package assistantwire

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The multi-role stage pipeline (Labs: collaboration_roles). A to-do may carry an ordered list of role stages:
// investigate (read-only, hands an artifact on) → implement (in an isolated worktree, hands a commit on) → review
// (checks that same commit and either passes or sends the work back). The manager keeps one document per to-do; the
// stages' agents report through report_to_supervisor's head, artifact_ref and verdict fields.
const (
	RouteTodoRolePipeline            = "GET /api/v1/todos/{id}/pipeline"
	RouteTodoRolePipelineStart       = "POST /api/v1/todos/{id}/pipeline"
	RouteTodoRolePipelineReceipt     = "POST /api/v1/todos/{id}/pipeline/receipt"
	RouteTodoRolePipelineHotSwap     = "POST /api/v1/todos/{id}/pipeline/hot-swap"
	RouteTodoRolePipelineDispatch    = "POST /api/v1/todos/{id}/pipeline/dispatch"
	RouteTodoRolePipelineResume      = "POST /api/v1/todos/{id}/pipeline/resume"
	RouteTodoRolePipelineCancel      = "POST /api/v1/todos/{id}/pipeline/cancel"
	RouteTodoRolePipelineRecover     = "POST /api/v1/todos/{id}/pipeline/recover"
	RouteTodoRolePipelineRoleCatalog = "GET /api/v1/assistant/collaboration-roles"
	RouteTodoRolePipelineRoleConfig  = "PUT /api/v1/assistant/collaboration-roles"
)

func init() {
	Routes = append(Routes, todoRolePipelineRoutes...)
}

var todoRolePipelineRoutes = []string{
	RouteTodoRolePipeline,
	RouteTodoRolePipelineStart,
	RouteTodoRolePipelineReceipt,
	RouteTodoRolePipelineHotSwap,
	RouteTodoRolePipelineDispatch,
	RouteTodoRolePipelineResume,
	RouteTodoRolePipelineCancel,
	RouteTodoRolePipelineRecover,
	RouteTodoRolePipelineRoleCatalog,
	RouteTodoRolePipelineRoleConfig,
}

// The stage kinds. The closed set is the generated RolePipelineStageKind (schema/wire/task-core.schema.json); these
// untyped constants keep the manager's call sites and the plain-string Capability field assignable. A stage's contract
// follows from its kind unless stated.
const (
	RoleStageInvestigate = "investigate" // read-only; hands on an artifact reference
	RoleStageDesign      = "design"      // reads and writes a design/plan artifact
	RoleStageImplement   = "implement"   // may write; hands on a commit head
	RoleStageVerify      = "verify"      // checks a commit/artifact; can pass or send back
	RoleStageReview      = "review"      // reads that same commit; passes it or sends it back
	RoleStageCustom      = "custom"      // a user-defined role's own capability
)

// The pipeline states. RolePipelineState and the RolePipelineState* constants are generated from the schema;
// RolePipelineStateRework is that generated constant. The short RolePipeline* names below stay untyped so they assign
// to both the typed State fields and any plain-string helper.
const (
	RolePipelineReady         = "ready"          // created, no stage started
	RolePipelineRunning       = "running"        // a stage's agent works
	RolePipelinePendingReview = "pending_review" // the final stage's receipt satisfied its contract
	RolePipelineCompleted     = "completed"      // the owner/supervisor accepted the pending result
	RolePipelineNeedsUser     = "needs_user"     // blocked, or rework rounds ran out
	RolePipelineCancelled     = "cancelled"
)

// Closure reasons recorded when a task accepts, cancels, closes or takes over an active pipeline. The document keeps
// every attempt and accepted receipt as they were; closing never invents a stage receipt. Temporary waits (parking)
// are task facts and never close the pipeline.
const (
	RolePipelineClosedTaskAccepted   = "task_accepted"
	RolePipelineClosedTaskCancelled  = "task_cancelled"
	RolePipelineClosedTaskClosed     = "task_closed"
	RolePipelineClosedTaskTakenOver  = "task_taken_over"
	RolePipelineClosedTaskCompleted  = "task_completed"
	RolePipelineClosedTaskSuperseded = "task_superseded"
	RolePipelineClosedArchived       = "archived"
)

// RolePipelineRecoveryAction is the wire name for the recovery action values; the schema definition is
// RolePipelineRecoveryKind so the generated Web array is not mistaken for an unregistered action list.
type RolePipelineRecoveryAction = RolePipelineRecoveryKind

const (
	RolePipelineRecoveryActionRetryStage        = RolePipelineRecoveryKindRetryStage
	RolePipelineRecoveryActionRetryStart        = RolePipelineRecoveryKindRetryStart
	RolePipelineRecoveryActionNudgeReceipt      = RolePipelineRecoveryKindNudgeReceipt
	RolePipelineRecoveryActionUnblock           = RolePipelineRecoveryKindUnblock
	RolePipelineRecoveryActionSkipReview        = RolePipelineRecoveryKindSkipReview
	RolePipelineRecoveryActionHandoffSupervisor = RolePipelineRecoveryKindHandoffSupervisor
	RolePipelineRecoveryActionArchive           = RolePipelineRecoveryKindArchive
)

// RoleReceiptKind is the closed set of a stage receipt's outcome (distinct from RolePipelineStageKind).
type RoleReceiptKind string

const (
	RoleReceiptDone    RoleReceiptKind = "done"
	RoleReceiptBlocked RoleReceiptKind = "blocked"
)

// Valid reports whether k is a known receipt kind.
func (k RoleReceiptKind) Valid() bool {
	return k == RoleReceiptDone || k == RoleReceiptBlocked
}

// The receipt verdicts (the Verdict field stays a free wire string; the manager validates the closed pair).
const (
	RoleVerdictPass    = "pass"
	RoleVerdictChanges = "changes"
)

// OptionalBool is a saved role flag with three states: a nil pointer inherits the role default, while a non-nil
// pointer forces true or false. It is a named type (not *bool) so the wire ratchet counts it as a typed contract.
// Its JSON form is unchanged: omitted when nil, otherwise the boolean.
type OptionalBool bool

// OptionalBoolPtr returns an OptionalBool pointer to v.
func OptionalBoolPtr(v bool) *OptionalBool {
	b := OptionalBool(v)
	return &b
}

// RolePipelineStageContract is what a stage's receipt must carry to be accepted.
type RolePipelineStageContract struct {
	// Commit: a full 40- or 64-character commit id is required, and a review must name the exact head the
	// implementing stage reported.
	Commit bool `json:"commit,omitempty"`
	// Artifact: a non-empty artifact_ref is required.
	Artifact bool `json:"artifact,omitempty"`
	// Verdict: a verdict (pass, changes) is required; with Commit it is checked against the produced commit.
	Verdict bool `json:"verdict,omitempty"`
	// Summary: a non-empty summary is required. A stage with no commit, artifact or verdict requires one too.
	Summary bool `json:"summary,omitempty"`
}

// A personal Agent is an executor of a role, not a new model role. An empty
// session key asks the account for a fresh conversation.
type PersonalAccountID string
type PersonalSessionKey string
type RolePersonalAgent struct {
	AccountID  PersonalAccountID  `json:"account_id"`
	SessionKey PersonalSessionKey `json:"session_key,omitempty"`
	Name       string             `json:"name"`
	Background bool               `json:"background,omitempty"`
}

// The active turn belongs to one dispatch, including across a manager restart.
type RoleTurnID string
type RolePersonalTurn struct {
	ID          RoleTurnID         `json:"id"`
	SessionKey  PersonalSessionKey `json:"session_key,omitempty"`
	StartedAt   time.Time          `json:"started_at"`
	Waiting     bool               `json:"waiting,omitempty"`
	RecoveryKey string             `json:"recovery_key,omitempty"`
	SendPending bool               `json:"send_pending,omitempty"`
}

// RolePipelineVerifySeat is one read-only seat of a parallel verification stage. The stage locks the exact upstream
// commit in Head; State is the closed set generated from schema/wire/task-core.schema.json.
type RolePipelineVerifySeat struct {
	// StartKey identifies the logical seat for receipts across task waits.
	// With StartReservedAt set, an empty StartRPCKey means no device call
	// has been submitted. Older assigned seats used StartKey for both.
	StartKey        proto.StartIdempotencyKey `json:"start_key,omitempty"`
	StartReservedAt time.Time                 `json:"start_reserved_at,omitzero"`
	StartRPCKey     proto.StartIdempotencyKey `json:"start_rpc_key,omitempty"`
	// PendingAgent is kept with a started session until its task link commits.
	PendingAgent string                `json:"pending_agent,omitempty"`
	Role         CollaborationRoleSlug `json:"role"`
	State        RolePipelineSeatState `json:"state"`
	SessionID    RolePipelineSessionID `json:"session_id,omitempty"`
	MachineID    RolePipelineMachineID `json:"machine_id,omitempty"`
	Head         string                `json:"head,omitempty"`
	Summary      string                `json:"summary,omitempty"`
	Findings     []string              `json:"findings,omitempty"`
	// StartedAt: when this seat's read-only Agent was started, for the bounded timeout.
	StartedAt time.Time `json:"started_at,omitzero"`
}

// RolePipelineStage is one ordered stage of a to-do's pipeline.
type RolePipelineStage struct {
	PersonalAgent *RolePersonalAgent    `json:"personal_agent,omitempty"`
	ID            RolePipelineStageID   `json:"id"`
	Kind          RolePipelineStageKind `json:"kind"`
	Role          CollaborationRoleSlug `json:"role"` // @codeinsight, @dev, @fast, @review …
	Runtime       string                `json:"runtime,omitempty"`
	Model         string                `json:"model,omitempty"`
	Launcher      string                `json:"launcher,omitempty"`
	// Worktree: the stage runs in an isolated worktree (implement's default).
	Worktree bool `json:"worktree,omitempty"`
	// ReadOnly: the stage may only read (investigate's default).
	ReadOnly bool                      `json:"readonly,omitempty"`
	Prompt   string                    `json:"prompt,omitempty"`
	Contract RolePipelineStageContract `json:"contract"`
	// ParallelRoles: optional read-only verification seats (2 to 4 unique @roles) for a review or verify stage.
	// Every seat is forced read-only and worktree-free and checks the same upstream commit.
	ParallelRoles []CollaborationRoleSlug `json:"parallel_roles,omitempty"`
	// VerifySeats: the persisted per-seat state of this stage's parallel verification group.
	VerifySeats []RolePipelineVerifySeat `json:"verify_seats,omitempty"`
	// VerifyGeneration increments whenever the parallel verification seats are reset for a fresh round or recovery,
	// isolating in-flight starts, reports and timers from the previous dispatch.
	VerifyGeneration int `json:"verify_generation,omitempty"`
}

// RolePipelineReceipt is one stage's report. A manager accepts it only when the stage's contract holds; the
// commit/artifact evidence is kept with the attempt.
type RolePipelineReceipt struct {
	StageIndex  int             `json:"stage_index"`
	Kind        RoleReceiptKind `json:"kind"`
	Head        string          `json:"head,omitempty"`
	ArtifactRef string          `json:"artifact_ref,omitempty"`
	Verdict     string          `json:"verdict,omitempty"`
	Summary     string          `json:"summary,omitempty"`
	Findings    []string        `json:"findings,omitempty"`
	Evidence    []string        `json:"evidence,omitempty"`
	// ReworkToStage: an explicit earlier stage a changes verdict returns to. Omitted: the nearest preceding
	// commit-producing stage, else the stage before it.
	ReworkToStage *int `json:"rework_to_stage,omitempty"`
	// SeatRole: the parallel verification seat this receipt belongs to, when it is not sent from the seat's session.
	SeatRole CollaborationRoleSlug `json:"seat_role,omitempty"`
	// NotStarted: why the manager could not start the stage at all. Never read from a request.
	NotStarted string `json:"-"`
	// StartRefusal goes with NotStarted (RolePipelineAttempt.StartRefusal). Never read from a request.
	StartRefusal RolePipelineStartRefusal `json:"-"`
	// Supervisor: the task's supervising conversation, when it hands in the result instead of the stage's Agent. Never
	// read from a request.
	Supervisor RolePipelineSessionID `json:"-"`
}

// RolePipelineStageResult is what a task's supervisor hands in for a stage that did not start, or that was handed to it.
type RolePipelineStageResult struct {
	StageIndex int `json:"stage_index"`
	// Round is the stage's round, 1 at first and one more after each rework: a result of an earlier round is refused.
	Round   int    `json:"round"`
	Verdict string `json:"verdict"`
	// Reviewed says what the supervisor looked at. It is kept as the result's summary.
	Reviewed    string   `json:"reviewed"`
	Head        string   `json:"head,omitempty"`
	ArtifactRef string   `json:"artifact_ref,omitempty"`
	Findings    []string `json:"findings,omitempty"`
}

// Why a stage could not be started at all (RolePipelineAttempt.NotStarted).
const (
	// RolePipelineNoReadonlyAgent: no Agent on the computer that enforces read-only could start the stage.
	RolePipelineNoReadonlyAgent = "no_readonly_agent"
	// RolePipelineStartRefused: any other refusal before an Agent had the stage.
	RolePipelineStartRefused = "start_refused"
	// RolePipelineAgentNotTaken: an Agent is there, but failed its check after it started or did not get the message.
	RolePipelineAgentNotTaken = "agent_not_taken"
)

// RolePipelineStartRefusal says more about a RolePipelineStartRefused. It has a field of its own because an older manager
// would not know another value of NotStarted, and refuse the supervisor's result; this it leaves out.
type RolePipelineStartRefusal string

const (
	// RolePipelineStartRefusalUnset: nobody said more.
	RolePipelineStartRefusalUnset RolePipelineStartRefusal = ""
	// RolePipelineStartRefusalAgentNotReadonly: the Agent chosen for a read-only stage cannot be held to it on that computer.
	RolePipelineStartRefusalAgentNotReadonly RolePipelineStartRefusal = "agent_not_readonly"
	// RolePipelineStartRefusalUnknown: a value of a newer manager.
	RolePipelineStartRefusalUnknown RolePipelineStartRefusal = "unknown"
)

// UnmarshalJSON reads whatever this version does not know as RolePipelineStartRefusalUnknown, and never fails: the detail
// must not make its pipeline unreadable.
func (r *RolePipelineStartRefusal) UnmarshalJSON(data []byte) error {
	*r = RolePipelineStartRefusalUnknown
	var value string
	if json.Unmarshal(data, &value) != nil {
		return nil
	}
	switch known := RolePipelineStartRefusal(value); known {
	case RolePipelineStartRefusalUnset, RolePipelineStartRefusalAgentNotReadonly:
		*r = known
	}
	return nil
}

// NoReadonlyAgentError is the refusal of read-only work that was tried on every Agent of its computer.
type NoReadonlyAgentError struct {
	Refusal error `json:"-"`
}

func (e *NoReadonlyAgentError) Error() string { return e.Refusal.Error() }
func (e *NoReadonlyAgentError) Unwrap() error { return e.Refusal }

// ReadonlySearchCutError is the refusal of read-only work when the search for another Agent on its computer was cut short:
// a read failed, the time was up, or it is not sure that one may be looked for. Trying again may find one.
type ReadonlySearchCutError struct {
	Refusal error `json:"-"`
}

func (e *ReadonlySearchCutError) Error() string { return e.Refusal.Error() }
func (e *ReadonlySearchCutError) Unwrap() error { return e.Refusal }

// RolePipelineAttempt is one receipt and what the manager decided about it.
type RolePipelineAttempt struct {
	PersonalSession PersonalSessionKey    `json:"personal_session,omitempty"`
	StageIndex      int                   `json:"stage_index"`
	Role            CollaborationRoleSlug `json:"role"`
	Kind            RoleReceiptKind       `json:"kind"`
	Round           int                   `json:"round"`
	Head            string                `json:"head,omitempty"`
	ArtifactRef     string                `json:"artifact_ref,omitempty"`
	Verdict         string                `json:"verdict,omitempty"`
	Summary         string                `json:"summary,omitempty"`
	Findings        []string              `json:"findings,omitempty"`
	Accepted        bool                  `json:"accepted"`
	Reason          string                `json:"reason,omitempty"`
	// NotStarted: why the manager could not start the stage at all (RolePipelineNoReadonlyAgent and the ones after it), on
	// a blocked one.
	NotStarted string `json:"not_started,omitempty"`
	// StartRefusal: what refused a RolePipelineStartRefused, when that is known.
	StartRefusal RolePipelineStartRefusal `json:"start_refusal,omitempty"`
	// Supervisor: the supervising conversation that handed in this result; empty when the stage's own Agent did.
	Supervisor RolePipelineSessionID `json:"supervisor,omitempty"`
	At         time.Time             `json:"at"`
}

// RolePipelineRework is one bounded round back to a prior stage, carrying the review's findings and the evidence
// they were about.
type RolePipelineRework struct {
	FromStage   int           `json:"from_stage"`
	ToStage     int           `json:"to_stage"`
	Round       int           `json:"round"`
	Findings    []string      `json:"findings"`
	Checks      []ReviewCheck `json:"checks,omitempty"`
	Head        string        `json:"head,omitempty"`
	ArtifactRef string        `json:"artifact_ref,omitempty"`
	Summary     string        `json:"summary,omitempty"`
	// RequestKey is a server-internal idempotency key for the owner acceptance round or review request, persisted
	// with the rework so a retry does not append a second round. Clients may receive it as optional metadata.
	RequestKey string    `json:"request_key,omitempty"`
	At         time.Time `json:"at"`
}

// RolePipelineHotSwap is one in-task role switch: the current stage's role changes without a new session, so the
// workspace, the worktree and the permission ceiling stay.
type RolePipelineHotSwap struct {
	StageIndex int                   `json:"stage_index"`
	FromRole   CollaborationRoleSlug `json:"from_role"`
	ToRole     CollaborationRoleSlug `json:"to_role"`
	Runtime    string                `json:"runtime,omitempty"`
	Model      string                `json:"model,omitempty"`
	Launcher   string                `json:"launcher,omitempty"`
	Reason     string                `json:"reason,omitempty"`
	// RequestKey is the server-internal idempotency key of the hot-swap request that recorded this switch.
	RequestKey         string    `json:"request_key,omitempty"`
	RequestFingerprint string    `json:"request_fingerprint,omitempty"`
	HandoffSent        bool      `json:"handoff_sent"`
	At                 time.Time `json:"at"`
}

// RolePipeline is one to-do's pipeline document (the durable row's body).
type RolePipelineTodoID string

// RoleWorkspaceProtocol records the node capability chosen before checkout creation.
type RoleWorkspaceProtocol string

const (
	WorkspacePreparing RoleWorkspaceProtocol = "preparing"
	WorkspaceLegacy    RoleWorkspaceProtocol = "legacy"
	WorkspaceReceipts  RoleWorkspaceProtocol = "receipts"
)

// RoleStageDelivery is the one outstanding handoff for this document.
// Target.SessionID is set for a message to an existing worker, empty for a new start.
type RoleStageDelivery struct {
	HotSwapKey string                    `json:"hot_swap_key,omitempty"`
	PriorState RolePipelineState         `json:"prior_state"`
	Key        proto.StartIdempotencyKey `json:"key"`
	Target     RolePipelineStageSession  `json:"target"`
	Previous   RolePipelineSessionID     `json:"previous,omitempty"`
	// StartFrom pins the checkout and authority source from which to rebuild a
	// worker launch. A legacy claim without this input is observation-only.
	StartFrom           *RolePipelineStageSession `json:"start_from,omitempty"`
	WorkspaceProtocol   RoleWorkspaceProtocol     `json:"workspace_protocol,omitempty"`
	WorkspaceKey        string                    `json:"workspace_key,omitempty"`
	WorkspaceLeaseUntil time.Time                 `json:"workspace_lease_until,omitzero"`
	WorkspaceReadyAt    time.Time                 `json:"workspace_ready_at,omitzero"`
	// Key is the stable operation identity. StartKey overrides the node
	// request key only after that node proves the old request did not run.
	StartKey         proto.StartIdempotencyKey `json:"start_key,omitempty"`
	StartAttemptedAt time.Time                 `json:"start_attempted_at,omitzero"`
	// SendPending means a bound-session delivery was claimed locally but has not submitted its send RPC yet.
	SendPending bool `json:"send_pending,omitempty"`
	// TargetLinkedAt pins the active task-agent link generation observed when claiming an existing-session delivery.
	TargetLinkedAt time.Time `json:"target_linked_at,omitzero"`
}

// RolePipelineReceiptNudge tracks the bounded, idempotent automatic reminder for a stage that stopped without a
// receipt, and the escalation to needs_user when the reminder budget is spent.
type RolePipelineReceiptNudge struct {
	StageIndex int                   `json:"stage_index"`
	Round      int                   `json:"round"`
	MachineID  RolePipelineMachineID `json:"machine_id,omitempty"`
	SessionID  RolePipelineSessionID `json:"session_id,omitempty"`
	Count      int                   `json:"count"`
	Max        int                   `json:"max"`
	// A queued reminder owns LastKey until the device confirms delivery.
	// RetryUnseen keeps the node-side echo guard across interrupted retries.
	Delivery    proto.SessionDeliveryState `json:"delivery,omitempty"`
	RetryUnseen bool                       `json:"retry_unseen,omitempty"`
	// Dispatching reserves the key without assuming the RPC left the manager.
	// Reconcile a lost result through the hub's durable send-once ledger.
	Dispatching bool `json:"dispatching,omitempty"`
	// DeferredChecks backs off late task or session gates independently of RPC attempts.
	DeferredChecks int `json:"deferred_checks,omitempty"`
	// Attempts counts the send attempts spent on the current reminder, including retries of an unconfirmed one.
	Attempts    int               `json:"attempts,omitempty"`
	LastKey     string            `json:"last_key,omitempty"`
	LastAt      time.Time         `json:"last_at,omitzero"`
	SentAt      time.Time         `json:"sent_at,omitzero"`
	NextAt      time.Time         `json:"next_at,omitzero"`
	Escalated   bool              `json:"escalated,omitempty"`
	EscalatedAt time.Time         `json:"escalated_at,omitzero"`
	PriorState  RolePipelineState `json:"prior_state,omitempty"`
}

// RolePipelineRecoveryOp records one applied recovery request by its idempotency key, so a retry returns the same
// outcome without applying the action twice.
type RolePipelineRecoveryOp struct {
	Key      string                     `json:"key"`
	Action   RolePipelineRecoveryAction `json:"action"`
	Revision int64                      `json:"revision"`
	At       time.Time                  `json:"at"`
	// Pending marks an operation whose state change is persisted but whose side effect has not completed yet.
	Pending          bool                       `json:"pending,omitempty"`
	NudgeAttempts    int                        `json:"nudge_attempts,omitempty"`
	NudgeChecks      int                        `json:"nudge_checks,omitempty"`
	NudgeRetryAt     time.Time                  `json:"nudge_retry_at,omitzero"`
	NudgeDispatching bool                       `json:"nudge_dispatching,omitempty"`
	NudgeSubmitted   bool                       `json:"nudge_submitted,omitempty"`
	NudgeDelivery    proto.SessionDeliveryState `json:"nudge_delivery,omitempty"`
	NudgeRetryUnseen bool                       `json:"nudge_retry_unseen,omitempty"`
	// Target binding: the document identity and stage the operation was applied to, so a pending operation is never
	// resumed against a task that has since advanced or a new document.
	DocCreatedAt    time.Time             `json:"doc_created_at,omitzero"`
	StageIndex      int                   `json:"stage_index,omitempty"`
	StageID         RolePipelineStageID   `json:"stage_id,omitempty"`
	ReworkRounds    int                   `json:"rework_rounds,omitempty"`
	StageGeneration int                   `json:"stage_generation,omitempty"`
	MachineID       RolePipelineMachineID `json:"machine_id,omitempty"`
	SessionID       RolePipelineSessionID `json:"session_id,omitempty"`
	Supervisor      string                `json:"supervisor,omitempty"`
	Note            string                `json:"note,omitempty"`
	// EffectKey is the stable idempotency key of the side effect (delivery message/start key, receipt reminder key or
	// handoff signal key), reused across retries so an interrupted send is never issued under a new key.
	EffectKey string `json:"effect_key,omitempty"`
	// StartFailedAt binds a start retry to the failed task instance the owner saw.
	StartFailedAt time.Time `json:"start_failed_at,omitzero"`
	// DeliveryTarget keeps the original delivery kind (empty session for start, bound session for send).
	// The successful receipt is committed together with the new stage binding.
	DeliveryTarget   *RolePipelineStageSession `json:"delivery_target,omitempty"`
	DeliveredAt      time.Time                 `json:"delivered_at,omitzero"`
	DeliveredSession RolePipelineSessionID     `json:"delivered_session,omitempty"`
	// RetiredSeats are the previous parallel verification seats replaced by this operation, released exactly once
	// even when the operation is resumed after a restart.
	RetiredSeats    []RolePipelineVerifySeat `json:"retired_seats,omitempty"`
	SeatsReleasedAt time.Time                `json:"seats_released_at,omitzero"`
	// ClaimedAt and ClaimUntil lease side-effect execution to exactly one caller; an expired lease may be reclaimed
	// after a crash. CompletedAt and Stale mark terminal operation outcomes.
	ClaimedAt   time.Time `json:"claimed_at,omitzero"`
	ClaimUntil  time.Time `json:"claim_until,omitzero"`
	CompletedAt time.Time `json:"completed_at,omitzero"`
	Stale       bool      `json:"stale,omitempty"`
}

// RolePipelineRecoveryReceipt retains the result of a compacted recovery.
type RolePipelineRecoveryReceipt struct {
	Action RolePipelineRecoveryAction `json:"action"`
	Stale  bool                       `json:"stale,omitempty"`
}

type RolePipeline struct {
	// BlockedAt identifies the current blocked occurrence independently of later writes.
	BlockedAt time.Time          `json:"blocked_at,omitzero"`
	Delivery  *RoleStageDelivery `json:"delivery,omitempty"`
	// HandoffPending records that the current stage entered running or rework (from a receipt advance, rework,
	// or current-stage role swap) and still owes its handoff claim before an Agent is bound for this round.
	HandoffPending  bool                  `json:"handoff_pending,omitempty"`
	PersonalTurn    *RolePersonalTurn     `json:"personal_turn,omitempty"`
	TodoID          RolePipelineTodoID    `json:"todo_id"`
	Title           string                `json:"title,omitempty"`
	Stages          []RolePipelineStage   `json:"stages"`
	MaxReworkRounds int                   `json:"max_rework_rounds"`
	State           RolePipelineState     `json:"state"`
	ClosedReason    string                `json:"closed_reason,omitempty"`
	ClosedAt        time.Time             `json:"closed_at,omitzero"`
	Current         int                   `json:"current"`
	ReworkRounds    int                   `json:"rework_rounds"`
	Attempts        []RolePipelineAttempt `json:"attempts,omitempty"`
	Reworks         []RolePipelineRework  `json:"reworks,omitempty"`
	HotSwaps        []RolePipelineHotSwap `json:"hot_swaps,omitempty"`
	// HotSwapReceipts preserves settled or superseded request fingerprints
	// after their detailed history leaves the document.
	HotSwapReceipts map[string]string `json:"hot_swap_receipts,omitempty"`
	// StageHeads keeps the last accepted commit head by stage index, so a review can be held to the exact commit.
	StageHeads []string `json:"stage_heads,omitempty"`
	// StageSessions: the Agent each stage started on, for no-duplicate Stage 0 dispatch and compatible handoff.
	StageSessions []RolePipelineStageSession `json:"stage_sessions,omitempty"`
	CreatedAt     time.Time                  `json:"created_at"`
	UpdatedAt     time.Time                  `json:"updated_at"`
	Revision      int64                      `json:"revision,omitempty"`
	// ReceiptNudge is the bounded automatic reminder progress for the current stage's missing receipt.
	ReceiptNudge *RolePipelineReceiptNudge `json:"receipt_nudge,omitempty"`
	// RecoveryOps keeps the last applied recovery requests by idempotency key.
	RecoveryOps []RolePipelineRecoveryOp `json:"recovery_ops,omitempty"`
	// RecoveryReceipts preserves older settled keys for this document's lifetime.
	RecoveryReceipts map[string]RolePipelineRecoveryReceipt `json:"recovery_receipts,omitempty"`
	// HandedOffToSupervisor stops automatic stage dispatch until the supervisor or the owner resumes the pipeline.
	HandedOffToSupervisor bool              `json:"handed_off_to_supervisor,omitempty"`
	HandoffPriorState     RolePipelineState `json:"handoff_prior_state,omitempty"`
	Supervisor            string            `json:"supervisor,omitempty"`
	HandoffNote           string            `json:"handoff_note,omitempty"`
	// HandoffNotifiedAt records when the supervisor was actually notified; until then a handoff is not active.
	HandoffNotifiedAt time.Time `json:"handoff_notified_at,omitzero"`
	// ArchivedAt hides the pipeline from the task dock while keeping its evidence.
	ArchivedAt time.Time `json:"archived_at,omitzero"`
	// CancelKey records the idempotency key of the cancel request that closed this pipeline.
	CancelKey string `json:"cancel_key,omitempty"`
	// CancelReceipts keeps older cancellations from closing a reopened document.
	CancelReceipts map[string]bool `json:"cancel_receipts,omitempty"`
	// ReopenPending keeps the task's reopen until the previous operation releases its assignments.
	ReopenPending bool `json:"reopen_pending,omitempty"`
	// RetiredSeats keeps cancelled assignments until their exact links have been released.
	RetiredSeats []RolePipelineVerifySeat `json:"retired_seats,omitempty"`
}

// RolePipelineStageSession records the Agent a stage actually ran or started on. It lets a newly launched Stage 0
// skip a duplicate prompt and tells a later stage whether the live session is compatible.
type RolePipelineMachineID string

type RolePipelineSessionID string

type RolePipelineStageSession struct {
	StageIndex int                   `json:"stage_index"`
	MachineID  RolePipelineMachineID `json:"machine_id"`
	SessionID  RolePipelineSessionID `json:"session_id"`
	// Agent is the runtime that answered; Launcher is the configured launcher it was started on, which can be an
	// alias that runs the same agent.
	Agent    string    `json:"agent,omitempty"`
	Launcher string    `json:"launcher,omitempty"`
	Model    string    `json:"model,omitempty"`
	Effort   string    `json:"effort,omitempty"`
	Channel  string    `json:"channel,omitempty"`
	Cwd      string    `json:"cwd,omitempty"`
	ReadOnly bool      `json:"readonly,omitempty"`
	Worktree bool      `json:"worktree,omitempty"`
	At       time.Time `json:"at"`
	// InsteadOf names the role's Agent that cannot enforce read-only on this computer, and Used the one that ran the
	// stage in its place; both are empty when the role's own choice ran.
	InsteadOf string `json:"instead_of,omitempty"`
	Used      string `json:"used,omitempty"`
}

// RolePipelinePlanSpec is a planned task's request for a pipeline, from task_plan or the plan card's edit. Stages
// omitted mean the default investigate → implement → review template; Enabled false leaves the task single-agent.
type RolePipelinePlanSpec struct {
	Enabled         bool                `json:"enabled"`
	Stages          []RolePipelineStage `json:"stages,omitempty"`
	MaxReworkRounds *int                `json:"max_rework_rounds,omitempty"`
}

// RolePipelineStartRequest is POST /api/v1/todos/{id}/pipeline: replace (default) or amend the document.
type RolePipelineStartRequest struct {
	Title           string              `json:"title,omitempty"`
	Stages          []RolePipelineStage `json:"stages"`
	MaxReworkRounds *int                `json:"max_rework_rounds,omitempty"`
}

// RolePipelineReceiptRequest is POST /api/v1/todos/{id}/pipeline/receipt.
type RolePipelineReceiptRequest struct {
	Receipt RolePipelineReceipt `json:"receipt"`
	// A parallel receipt needs either the exact revision or the seat's unique
	// start key. The key remains valid while sibling seats commit their reports.
	SeatStartKey     proto.StartIdempotencyKey `json:"seat_start_key,omitempty"`
	ExpectedRevision int64                     `json:"expected_revision,omitempty"`
}

// RolePipelineHotSwapRequest is POST /api/v1/todos/{id}/pipeline/hot-swap: the role (and optional runtime, model or
// launcher) the current stage switches to, in place.
type RolePipelineHotSwapRequest struct {
	StageIndex       int                   `json:"stage_index,omitempty"`
	Role             CollaborationRoleSlug `json:"role"`
	Runtime          string                `json:"runtime,omitempty"`
	Model            string                `json:"model,omitempty"`
	Launcher         string                `json:"launcher,omitempty"`
	Reason           string                `json:"reason,omitempty"`
	ExpectedRevision int64                 `json:"expected_revision,omitempty"`
	IdempotencyKey   string                `json:"idempotency_key,omitempty"`
}

// RolePipelineDecision is the manager's answer about one receipt.
type RolePipelineDecision struct {
	Accepted    bool              `json:"accepted"`
	Reason      string            `json:"reason,omitempty"`
	Rework      bool              `json:"rework,omitempty"`
	NextStage   int               `json:"next_stage"`
	WaitReview  bool              `json:"wait_review,omitempty"`
	State       RolePipelineState `json:"state"`
	ReworkRound int               `json:"rework_round,omitempty"`
	// Waiting: a parallel verification seat's receipt was recorded and the group still waits for other seats.
	Waiting bool `json:"waiting,omitempty"`
}

// RolePipelineRecoverRequest is POST /api/v1/todos/{id}/pipeline/recover: one user recovery action with an optional
// optimistic-concurrency revision and idempotency key.
type RolePipelineRecoverRequest struct {
	Action           RolePipelineRecoveryAction `json:"action"`
	ExpectedRevision int64                      `json:"expected_revision,omitempty"`
	IdempotencyKey   string                     `json:"idempotency_key,omitempty"`
	Note             string                     `json:"note,omitempty"`
}

// RolePipelineResponse is the pipeline read and every write's answer.
type RolePipelineResponse struct {
	Pipeline *RolePipeline         `json:"pipeline,omitempty"`
	Decision *RolePipelineDecision `json:"decision,omitempty"`
	Summary  *RolePipelineSummary  `json:"summary,omitempty"`
	Replayed bool                  `json:"replayed,omitempty"`
}

// CollaborationRole is one resolved role of the catalog (Settings › Models › Collaboration roles): the display name
// and the real launcher/runtime/channel/model/effort a stage using it starts on, projected from the live worker
// roles of /model-roles. PipelineKind, PipelineWorktree and PipelineContract are that role's stage defaults.
type CollaborationRole struct {
	Role             CollaborationRoleSlug     `json:"role"`
	Name             string                    `json:"name"`
	Purpose          string                    `json:"purpose"`
	Avoid            string                    `json:"avoid,omitempty"`
	Kind             RolePipelineStageKind     `json:"kind"`
	Capability       string                    `json:"capability"`
	DefaultKind      RolePipelineStageKind     `json:"default_kind"`
	Launcher         string                    `json:"launcher,omitempty"`
	Runtime          string                    `json:"runtime"`
	Channel          string                    `json:"channel,omitempty"`
	Model            string                    `json:"model,omitempty"`
	Effort           string                    `json:"effort,omitempty"`
	DelegationMode   string                    `json:"delegation_mode,omitempty"`
	ReadOnly         bool                      `json:"readonly"`
	Worktree         bool                      `json:"worktree"`
	DefaultContract  RolePipelineStageContract `json:"default_contract"`
	PipelineKind     RolePipelineStageKind     `json:"pipeline_kind"`
	PipelineWorktree bool                      `json:"pipeline_worktree"`
	PipelineContract RolePipelineStageContract `json:"pipeline_contract"`
	Custom           bool                      `json:"custom,omitempty"`
}

// CollaborationRoleConfig is the owner's saved definition of one collaboration role. Nil capability fields are the
// defaults of the slug's generic role, or of its capability when the slug is new.
type CollaborationRoleConfig struct {
	Role            CollaborationRoleSlug      `json:"role"`
	Name            string                     `json:"name"`
	Purpose         string                     `json:"purpose"`
	Avoid           string                     `json:"avoid,omitempty"`
	Kind            RolePipelineStageKind      `json:"kind,omitempty"`
	Capability      string                     `json:"capability,omitempty"`
	Runtime         string                     `json:"runtime,omitempty"`
	Model           string                     `json:"model,omitempty"`
	DelegationMode  string                     `json:"delegation_mode,omitempty"`
	ReadOnly        *OptionalBool              `json:"readonly,omitempty"`
	Worktree        *OptionalBool              `json:"worktree,omitempty"`
	DefaultContract *RolePipelineStageContract `json:"default_contract,omitempty"`
}

// CollaborationRolesConfigRequest is PUT /api/v1/assistant/collaboration-roles.
type CollaborationRolesConfigRequest struct {
	Roles []CollaborationRoleConfig `json:"roles"`
}

// CollaborationRolesResponse is GET /api/v1/assistant/collaboration-roles.
type CollaborationRolesResponse struct {
	PersonalAgents []RolePersonalAgent `json:"personal_agents,omitempty"`
	Roles          []CollaborationRole `json:"roles"`
}
