package projection

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// NormalizeRepoGateURL canonicalizes a repository or pull-request URL for delivery-gate matching.
func NormalizeRepoGateURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if idx := strings.IndexAny(raw, "#?"); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.ToLower(strings.TrimRight(raw, "/"))
}

// MapIDs extracts an ID slice from items in order.
func MapIDs[T any](items []T, id func(T) string) []string {
	ids := make([]string, len(items))
	for i := range items {
		ids[i] = id(items[i])
	}
	return ids
}

// ProjectSlugs collects distinct non-empty project slugs from facts.
func ProjectSlugs(facts []Facts) map[string]bool {
	projects := map[string]bool{}
	for _, fact := range facts {
		if fact.Project != "" {
			projects[fact.Project] = true
		}
	}
	return projects
}

// ApplySLA applies owner-priority and SLA settings to f.
func (f *Facts) ApplySLA(prioritizeOwner bool, pendingReviewHours, canWaitHours int) {
	f.PrioritizeOwnerRequests = prioritizeOwner
	if pendingReviewHours == 0 {
		f.PendingReviewSLADisabled = true
	} else {
		f.PendingReviewSLAHours = pendingReviewHours
	}
	if canWaitHours == 0 {
		f.CanWaitSLADisabled = true
	} else {
		f.CanWaitSLAHours = canWaitHours
	}
}

// MarkInvestigationCloseGuard sets the corresponding close-blocker flag on f from an investigation guard i18n key.
func (f *Facts) MarkInvestigationCloseGuard(key string) {
	switch key {
	case "assistant-tasks.investigation_review_required", "assistant-tasks.investigation_review_required_by_supervisor":
		f.InvestigationReviewRequired = true
	case "assistant-tasks.investigation_findings_open", "assistant-tasks.investigation_findings_open_by_supervisor":
		f.InvestigationFindingsOpen = true
	case "assistant-tasks.investigation_handoff_open":
		f.InvestigationHandoffOpen = true
	}
}

// closeGuard projects the highest-priority deterministic close blocker for an open to-do,
// matching the guard order enforced by PATCH {done: true}.
func closeGuard(f *Facts) *assistantwire.TodoCloseGuard {
	if f == nil || f.closed() {
		return nil
	}
	switch {
	case f.OutsideDecisionPending:
		return &assistantwire.TodoCloseGuard{Code: assistantwire.TodoCloseGuardCodeOutsideDecisionPending}
	case f.InvestigationReviewRequired:
		return &assistantwire.TodoCloseGuard{Code: assistantwire.TodoCloseGuardCodeInvestigationReviewRequired}
	case f.InvestigationFindingsOpen:
		return &assistantwire.TodoCloseGuard{Code: assistantwire.TodoCloseGuardCodeInvestigationFindingsOpen}
	case f.InvestigationHandoffOpen:
		return &assistantwire.TodoCloseGuard{Code: assistantwire.TodoCloseGuardCodeInvestigationHandoffOpen}
	default:
		return nil
	}
}
