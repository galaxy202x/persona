package entry

import (
	"slices"
	"strings"
)

// Workflow kinds describe what sort of process a workflow entry carries.
const (
	WorkflowActionFlow   = "action_flow"
	WorkflowThinkingFlow = "thinking_flow"
	WorkflowAffairFlow   = "affair_flow"
)

// WorkflowKinds is the closed set of workflow_kind values.
var WorkflowKinds = []string{WorkflowActionFlow, WorkflowThinkingFlow, WorkflowAffairFlow}

// Coarse task types are stable routing buckets; TaskHint remains open-ended.
const (
	TaskProblemDiscovery = "problem_discovery"
	TaskSolutionDesign   = "solution_design"
	TaskBuildAndShip     = "build_and_ship"
	TaskIncidentDebug    = "incident_debug"
	TaskCrossPartyCoord  = "cross_party_coord"
	TaskOpenDeliberation = "open_deliberation"
	TaskReviewAndRetro   = "review_and_retro"
	TaskPersonalAffair   = "personal_affair"
)

// WorkflowTaskTypes is the closed set of task_type values. The empty value is
// allowed for older answers and for cases that do not fit any bucket.
var WorkflowTaskTypes = []string{
	TaskProblemDiscovery,
	TaskSolutionDesign,
	TaskBuildAndShip,
	TaskIncidentDebug,
	TaskCrossPartyCoord,
	TaskOpenDeliberation,
	TaskReviewAndRetro,
	TaskPersonalAffair,
}

// NormalizeWorkflowKind trims kind and returns "" when it is not in the closed set.
func NormalizeWorkflowKind(kind string) string {
	kind = strings.TrimSpace(kind)
	if slices.Contains(WorkflowKinds, kind) {
		return kind
	}
	return ""
}

// NormalizeTaskType trims task type and returns "" when it is not in the closed set.
func NormalizeTaskType(taskType string) string {
	taskType = strings.TrimSpace(taskType)
	if slices.Contains(WorkflowTaskTypes, taskType) {
		return taskType
	}
	return ""
}

// FlagWorkflowDirectDemo marks a workflow admitted from a coding-agent session
// on the user's own direct, non-relayed step demonstration or correction. It is
// the narrow exception to the usual untrusted-agent-only storage gate.
const FlagWorkflowDirectDemo = "workflow_direct_demo"

// WorkflowPatch is the event-log payload for a workflow structure update. It
// carries the complete structure after a deterministic merge so replayed state
// has the same fields as the in-memory entry.
type WorkflowPatch struct {
	WorkflowKind string   `json:"workflow_kind,omitempty"`
	TaskType     string   `json:"task_type,omitempty"`
	TaskHint     string   `json:"task_hint,omitempty"`
	Steps        []string `json:"steps,omitempty"`
	AntiPatterns []string `json:"anti_patterns,omitempty"`
	ExitCriteria string   `json:"exit_criteria,omitempty"`
}

// WorkflowPatch returns a detached snapshot of e's workflow structure.
func (e *Entry) WorkflowPatch() *WorkflowPatch {
	if e == nil {
		return nil
	}
	return &WorkflowPatch{
		WorkflowKind: e.WorkflowKind,
		TaskType:     e.TaskType,
		TaskHint:     e.TaskHint,
		Steps:        slices.Clone(e.Steps),
		AntiPatterns: slices.Clone(e.AntiPatterns),
		ExitCriteria: e.ExitCriteria,
	}
}

// ApplyWorkflowPatch replaces e's workflow structure with a replayed snapshot.
func (e *Entry) ApplyWorkflowPatch(p *WorkflowPatch) {
	if e == nil || p == nil {
		return
	}
	e.WorkflowKind = p.WorkflowKind
	e.TaskType = p.TaskType
	e.TaskHint = p.TaskHint
	e.Steps = slices.Clone(p.Steps)
	e.AntiPatterns = slices.Clone(p.AntiPatterns)
	e.ExitCriteria = p.ExitCriteria
}

// MergeWorkflowStructure fills missing workflow structure on e from src without
// overwriting wording already present on e. Anti-patterns are unioned up to the
// two-item contract, keeping e's entries first. It reports whether e changed.
func (e *Entry) MergeWorkflowStructure(src *Entry) bool {
	if e == nil || src == nil || e.Facet != Workflow {
		return false
	}
	changed := false
	if e.WorkflowKind == "" && src.WorkflowKind != "" {
		e.WorkflowKind = src.WorkflowKind
		changed = true
	}
	if e.TaskType == "" && src.TaskType != "" {
		e.TaskType = src.TaskType
		changed = true
	}
	if e.TaskHint == "" && src.TaskHint != "" {
		e.TaskHint = src.TaskHint
		changed = true
	}
	if len(e.Steps) == 0 && len(src.Steps) > 0 {
		e.Steps = slices.Clone(src.Steps)
		changed = true
	}
	if e.ExitCriteria == "" && src.ExitCriteria != "" {
		e.ExitCriteria = src.ExitCriteria
		changed = true
	}
	for _, anti := range src.AntiPatterns {
		anti = strings.TrimSpace(anti)
		if anti == "" || len(e.AntiPatterns) >= 2 || slices.Contains(e.AntiPatterns, anti) {
			continue
		}
		e.AntiPatterns = append(e.AntiPatterns, anti)
		changed = true
	}
	return changed
}

// SanitizeWorkflowStructure applies the structure contract to an entry built
// from an answer that skips the daily observation check. Only workflow entries
// carry the structure, values outside the closed sets are dropped, a single step
// is not a flow, and both lists are clipped to their published limits.
func (e *Entry) SanitizeWorkflowStructure() {
	if e == nil {
		return
	}
	if e.Facet != Workflow {
		e.ApplyWorkflowPatch(&WorkflowPatch{})
		return
	}
	e.WorkflowKind = NormalizeWorkflowKind(e.WorkflowKind)
	e.TaskType = NormalizeTaskType(e.TaskType)
	e.TaskHint = strings.TrimSpace(e.TaskHint)
	e.ExitCriteria = strings.TrimSpace(e.ExitCriteria)
	e.Steps = boundedPhrases(e.Steps, 5)
	if len(e.Steps) < 2 {
		e.Steps = nil
	}
	e.AntiPatterns = boundedPhrases(e.AntiPatterns, 2)
}

// boundedPhrases returns at most limit trimmed, non-empty phrases, or nil.
func boundedPhrases(in []string, limit int) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" && len(out) < limit {
			out = append(out, s)
		}
	}
	return out
}

// classificationTexts returns the payload inspected for concrete environment
// bindings. A workflow's process structure (task hint, steps, anti-patterns,
// exit criteria) is already part of PayloadTexts, because a host, path,
// command or port may live in a step rather than in the summary text; its
// task object is added here, as it is excluded from the sensitivity payload.
func (e *Entry) classificationTexts() []string {
	texts := e.PayloadTexts()
	if e == nil || e.Facet != Workflow {
		return texts
	}
	return append(texts, e.Object)
}
