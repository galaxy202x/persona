package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// TodoStoryVerification describes the evidence behind a Story claim. Reported is an Agent-only claim, never a verification.
type TodoStoryVerification string

const (
	TodoStoryVerificationUnknown  TodoStoryVerification = "unknown"
	TodoStoryVerificationReported TodoStoryVerification = "reported"
	TodoStoryVerificationRecorded TodoStoryVerification = "recorded"
	TodoStoryVerificationObserved TodoStoryVerification = "observed"
	TodoStoryVerificationVerified TodoStoryVerification = "verified"
)

// TodoStoryDeliveryState is the recorded delivery state, or unknown when no delivery record exists.
type TodoStoryDeliveryState string

const TodoStoryDeliveryUnknown TodoStoryDeliveryState = "unknown"

// TodoStoryEvidenceKind identifies the existing record that supports a Story claim.
type TodoStoryEvidenceKind string

const (
	TodoStoryEvidenceTask          TodoStoryEvidenceKind = "task_record"
	TodoStoryEvidenceBrief         TodoStoryEvidenceKind = "brief_record"
	TodoStoryEvidencePlan          TodoStoryEvidenceKind = "plan_record"
	TodoStoryEvidenceJourneyEvent  TodoStoryEvidenceKind = "journey_event"
	TodoStoryEvidenceCriterion     TodoStoryEvidenceKind = "criterion_record"
	TodoStoryEvidenceBlocker       TodoStoryEvidenceKind = "blocker_record"
	TodoStoryEvidenceDecision      TodoStoryEvidenceKind = "decision_record"
	TodoStoryEvidenceAsk           TodoStoryEvidenceKind = "ask_record"
	TodoStoryEvidenceAgentReport   TodoStoryEvidenceKind = "agent_report"
	TodoStoryEvidenceAgentArtifact TodoStoryEvidenceKind = "agent_artifact"
	TodoStoryEvidenceConversation  TodoStoryEvidenceKind = "conversation_record"
	TodoStoryEvidencePR            TodoStoryEvidenceKind = "pr_record"
	TodoStoryEvidenceSession       TodoStoryEvidenceKind = "session_record"
)

// TodoStoryEvidence is a resolvable reference to an existing record or a typed Journey event. It carries no verdict.
type TodoStoryEvidence struct {
	Kind     TodoStoryEvidenceKind `json:"kind"`
	Ref      string                `json:"ref"`
	URL      string                `json:"url,omitempty"`
	DeepLink string                `json:"deep_link,omitempty"`
}

// TodoStoryTask is the task identity and existing tray assignment, not a new task lifecycle.
type TodoStoryTask struct {
	ID            TodoJourneyID          `json:"id"`
	Title         string                 `json:"title,omitempty"`
	TitleKnown    bool                   `json:"title_known"`
	Category      TodoCategoryAssignment `json:"category"`
	CategoryKnown bool                   `json:"category_known"`
	StateRevision int64                  `json:"state_revision,omitempty"`
	Evidence      []TodoStoryEvidence    `json:"evidence"`
}

// TodoStoryText keeps absent history distinguishable from a recorded value.
type TodoStoryText struct {
	Text     string              `json:"text,omitempty"`
	Known    bool                `json:"known"`
	Evidence []TodoStoryEvidence `json:"evidence"`
}

// TodoStoryRequest is the owner request preserved by the brief. It is not an approval or a criterion verdict.
type TodoStoryRequest struct {
	Text         string        `json:"text,omitempty"`
	At           time.Time     `json:"at,omitzero"`
	Conversation string        `json:"conversation,omitempty"`
	MessageID    TodoJourneyID `json:"message_id,omitempty"`
	Truncated    bool          `json:"truncated,omitempty"`
	Part         bool          `json:"part,omitempty"`
}

// TodoStoryOrigin combines the existing task and brief provenance. Known is false when none of those records says where it came from.
type TodoStoryOrigin struct {
	Known          bool                `json:"known"`
	BriefID        TodoJourneyID       `json:"brief_id,omitempty"`
	ConversationID TodoJourneyID       `json:"conversation_id,omitempty"`
	PlanID         TodoJourneyID       `json:"plan_id,omitempty"`
	StartedBy      string              `json:"started_by,omitempty"`
	Trigger        string              `json:"trigger,omitempty"`
	Reason         string              `json:"reason,omitempty"`
	Request        *TodoStoryRequest   `json:"request,omitempty"`
	Evidence       []TodoStoryEvidence `json:"evidence"`
}

// TodoStoryCriterionState is the recorded criterion state, never inferred from report wording.
type TodoStoryCriterionState string

const (
	TodoStoryCriterionUnknown   TodoStoryCriterionState = "unknown"
	TodoStoryCriterionPending   TodoStoryCriterionState = "pending"
	TodoStoryCriterionUnchecked TodoStoryCriterionState = "unchecked"
	TodoStoryCriterionMet       TodoStoryCriterionState = "met"
	TodoStoryCriterionNotMet    TodoStoryCriterionState = "not_met"
	TodoStoryCriterionDropped   TodoStoryCriterionState = "dropped"
)

// TodoListCriterion is the legacy compact checklist. Keep the lookup key whole
// (#22450), but leave the author's identity and raw evidence on the detail.
type TodoListCriterion struct {
	Criterion    string                  `json:"criterion"`
	State        TodoStoryCriterionState `json:"state"`
	Artifacts    []TodoListArtifact      `json:"artifacts,omitempty"`
	Verification TodoStoryVerification   `json:"verification,omitempty"`
}

type TodoListArtifact struct {
	Stale bool `json:"stale"`
}

// TodoStoryCriterion preserves the recorded criterion state separately from who supplied it. An Agent's met state remains reported.
type TodoStoryCriterion struct {
	Criterion    string                  `json:"criterion"`
	State        TodoStoryCriterionState `json:"state"`
	Verification TodoStoryVerification   `json:"verification"`
	EvidenceText string                  `json:"evidence_text,omitempty"`
	By           string                  `json:"by,omitempty"`
	At           time.Time               `json:"at,omitzero"`
	Change       string                  `json:"change,omitempty"`
	ChangedAt    time.Time               `json:"changed_at,omitzero"`
	Artifacts    []CriterionArtifact     `json:"artifacts,omitempty"`
	Evidence     []TodoStoryEvidence     `json:"evidence"`
}

// TodoStorySituation is the current deterministic task/lifecycle position. Delivery is never inferred from a stage or PR merge.
type TodoStorySituation struct {
	Status         TodoJourneyNodeStatus     `json:"status"`
	LifecycleState TodoJourneyLifecycleState `json:"lifecycle_state,omitempty"`
	Phase          TaskPhase                 `json:"phase,omitempty"`
	DeliveryState  TodoStoryDeliveryState    `json:"delivery_state"`
	DeliveryAt     time.Time                 `json:"delivery_at,omitzero"`
	Evidence       []TodoStoryEvidence       `json:"evidence"`
}

// TodoStoryNextAction is Journey's exact next action plus its supporting records; clients do not derive another status.
type TodoStoryNextAction struct {
	TodoJourneyNextAction
	Evidence []TodoStoryEvidence `json:"evidence"`
}

// TodoStoryChange is the latest material typed event or Agent report. Text is report wording only and never changes Code or Verification.
type TodoStoryChange struct {
	EventID      TodoJourneyEventID     `json:"event_id,omitempty"`
	Code         TodoJourneyEventCode   `json:"code"`
	At           time.Time              `json:"at"`
	Params       TodoJourneyEventParams `json:"params"`
	Text         string                 `json:"text,omitempty"`
	Verification TodoStoryVerification  `json:"verification"`
	Evidence     []TodoStoryEvidence    `json:"evidence"`
}

// TodoStoryBlocker is a current persisted blocker edge.
type TodoStoryBlocker struct {
	ID        TodoJourneyID           `json:"id"`
	Kind      TodoJourneyBlockerKind  `json:"kind"`
	TargetRef string                  `json:"target_ref"`
	State     TodoJourneyBlockerState `json:"state"`
	Attempts  int                     `json:"attempts"`
	CreatedAt time.Time               `json:"created_at,omitzero"`
	UpdatedAt time.Time               `json:"updated_at,omitzero"`
	Evidence  []TodoStoryEvidence     `json:"evidence"`
}

// TodoStoryVisualMetricStatus is the existing display-only metric status.
type TodoStoryVisualMetricStatus string

type TodoStoryVisualMetric struct {
	Metric string                      `json:"metric"`
	Before string                      `json:"before"`
	After  string                      `json:"after"`
	Delta  string                      `json:"delta,omitempty"`
	Status TodoStoryVisualMetricStatus `json:"status,omitempty"`
}

type TodoStoryVisualScreenshot struct {
	ImageURL    string `json:"image_url,omitempty"`
	Label       string `json:"label,omitempty"`
	Caption     string `json:"caption,omitempty"`
	ImgKey      string `json:"img_key,omitempty"`
	PreviewURL  string `json:"preview_url,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

// TodoStoryVisualEvidence is the existing sanitized ask evidence, never raw local paths or machine IDs.
type TodoStoryVisualEvidence struct {
	Screenshots []TodoStoryVisualScreenshot `json:"screenshots,omitempty"`
	Metrics     []TodoStoryVisualMetric     `json:"metrics,omitempty"`
	Links       []proto.TodoCardLink        `json:"links,omitempty"`
}

// TodoStoryPendingDecision is the existing answerable ask round, including its options and consequences.
type TodoStoryPendingDecision struct {
	AskID          TodoAskID                `json:"ask_id"`
	AskedAt        time.Time                `json:"asked_at"`
	Ask            TodoDecisionAsk          `json:"ask"`
	Questions      []proto.Question         `json:"questions,omitempty"`
	VisualEvidence *TodoStoryVisualEvidence `json:"visual_evidence,omitempty"`
	Evidence       []TodoStoryEvidence      `json:"evidence"`
}

// TodoStoryDecision is a prior decision ledger row and its recorded effects. Supersession is record-derived, not wording-derived.
type TodoStoryDecision struct {
	ID            TodoJourneyID         `json:"id"`
	Question      string                `json:"question"`
	Choice        string                `json:"choice"`
	Reason        string                `json:"reason,omitempty"`
	Source        string                `json:"source"`
	SourceMachine string                `json:"source_machine,omitempty"`
	SourceSession string                `json:"source_session,omitempty"`
	SourceMessage string                `json:"source_message,omitempty"`
	AskID         TodoAskID             `json:"ask_id,omitempty"`
	SupersedesID  TodoJourneyID         `json:"supersedes_id,omitempty"`
	SupersededBy  TodoJourneyID         `json:"superseded_by,omitempty"`
	InEffect      bool                  `json:"in_effect"`
	GrantsExecute bool                  `json:"grants_execute,omitempty"`
	ExecutionMode string                `json:"execution_mode,omitempty"`
	DropsFindings []string              `json:"drops_findings,omitempty"`
	CreatedAt     time.Time             `json:"created_at,omitzero"`
	Verification  TodoStoryVerification `json:"verification"`
	Evidence      []TodoStoryEvidence   `json:"evidence"`
}

// TodoStoryRelation is one typed plan/Journey edge with references to its endpoint records.
type TodoStoryRelation struct {
	From     TodoJourneyNodeID   `json:"from"`
	To       TodoJourneyNodeID   `json:"to"`
	Relation TodoJourneyRelation `json:"relation"`
	Evidence []TodoStoryEvidence `json:"evidence"`
}

// TodoStory is the read-only owner narrative shared by Web and Feishu. Empty slices are known-empty; Known fields and null
// LatestChange/PendingDecision preserve unavailable history. SourceRevision excludes AsOf and NextAction.AgeSeconds.
type TodoStory struct {
	Task                 TodoStoryTask             `json:"task"`
	Goal                 TodoStoryText             `json:"goal"`
	Origin               TodoStoryOrigin           `json:"origin"`
	CriteriaKnown        bool                      `json:"criteria_known"`
	Criteria             []TodoStoryCriterion      `json:"criteria"`
	Current              TodoStorySituation        `json:"current"`
	NextAction           TodoStoryNextAction       `json:"next_action"`
	LatestChange         *TodoStoryChange          `json:"latest_change"`
	BlockersKnown        bool                      `json:"blockers_known"`
	Blockers             []TodoStoryBlocker        `json:"blockers"`
	PendingDecisionKnown bool                      `json:"pending_decision_known"`
	PendingDecision      *TodoStoryPendingDecision `json:"pending_decision"`
	PriorDecisionsKnown  bool                      `json:"prior_decisions_known"`
	PriorDecisions       []TodoStoryDecision       `json:"prior_decisions"`
	Relations            []TodoStoryRelation       `json:"relations"`
	RelationsKnown       bool                      `json:"relations_known"`
	RelationsTruncated   bool                      `json:"relations_truncated"`
	AsOf                 time.Time                 `json:"as_of,omitzero"`
	SourceRevision       string                    `json:"source_revision"`
	HistoryLimits        []TodoJourneyHistoryLimit `json:"history_limits"`
}
