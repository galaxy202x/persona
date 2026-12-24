package projection

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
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

type noIOKey struct{}

// WithNoIO marks ctx for pure in-memory projection reads that must not perform DB or network I/O.
func WithNoIO(ctx context.Context) context.Context {
	return context.WithValue(ctx, noIOKey{}, true)
}

// IsNoIO reports whether ctx is marked by WithNoIO.
func IsNoIO(ctx context.Context) bool {
	v, _ := ctx.Value(noIOKey{}).(bool)
	return v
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

// StaleWorkersStopped reports whether every active agent session in the current read snapshot
// is confirmed stopped or archived without any unreachable machine.
func StaleWorkersStopped(agents []Agent, sessions map[[2]string]proto.Session, failed map[string]bool, stopped func(proto.Session) bool) bool {
	for _, a := range agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		if failed[a.MachineID] {
			return false
		}
		c, ok := sessions[[2]string{a.MachineID, a.SessionID}]
		if !ok || (!c.Archived && (stopped == nil || !stopped(c))) {
			return false
		}
	}
	return true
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
