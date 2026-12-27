package records

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/journey"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ListCriteria retains verification when the legacy list drops authors and evidence.
func ListCriteria(rows []db.TodoCriterion) []assistantwire.TodoListCriterion {
	out := make([]assistantwire.TodoListCriterion, len(rows))
	for i, c := range rows {
		out[i] = assistantwire.TodoListCriterion{Criterion: c.Criterion, State: assistantwire.TodoStoryCriterionState(c.State)}
		if slices.ContainsFunc(c.Artifacts, func(a assistantwire.CriterionArtifact) bool { return a.Stale }) {
			out[i].Artifacts = []assistantwire.TodoListArtifact{{Stale: true}}
		}
		if c.State == "met" && c.By != "" {
			out[i].Verification = journey.CriterionVerification(assistantwire.TodoStoryCriterionMet, c.By, c.Artifacts)
		}
	}
	return out
}

// StoryProgress reads only the current ledger already on the row. A tray page
// must not load a Journey (reviews, decisions and neighbours) per task.
func StoryProgress(criteria []db.TodoCriterion, scope []string, reopened *time.Time) *assistantwire.TaskStoryProgress {
	var latest assistantwire.TaskStoryProgress
	for _, c := range criteria {
		if c.State != "met" || c.At == nil || !c.At.After(latest.At) ||
			strings.TrimSpace(c.Criterion) == "" || scope != nil && !slices.Contains(scope, c.Criterion) {
			continue
		}
		proof := c.EvidenceAt
		if proof == nil {
			proof = c.At
		}
		if reopened != nil && !proof.After(*reopened) {
			continue
		}
		v := journey.CriterionVerification(assistantwire.TodoStoryCriterionMet, c.By, c.Artifacts)
		if v != assistantwire.TodoStoryVerificationVerified && v != assistantwire.TodoStoryVerificationReported {
			continue
		}
		latest = assistantwire.TaskStoryProgress{
			At: c.At.UTC(), Criterion: textfmt.Clip(textfmt.OneLine(c.Criterion), 160),
			Verification: assistantwire.TaskProgressVerification(v),
		}
	}
	if latest.At.IsZero() {
		return nil
	}
	return &latest
}
