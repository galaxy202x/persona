package projection

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Class is what a client files a to-do's row under: its phase, section and reason, its asks by id and the card
// each is answered by (interaction: a card that lands after the run came to ask changes how its row answers it), its
// marks (Inactive, Can wait, seen) and its steps' count. Comparable: two rows filed alike are ==.
type Class struct {
	view            revisionView
	laterUntil      int64
	pipeline        assistantwire.RolePipelineEffectiveState
	freshnessReason string
}

// ClassOf is the classification of view v.
func ClassOf(v assistantwire.TodoSummary) Class {
	c := revisionView{Phase: v.Phase, Section: v.Section, Reason: v.Reason, CanWait: v.CanWait, Seen: v.Seen}
	if !v.Inactive.IsZero() {
		c.Inactive = v.Inactive.UnixNano()
	}
	if v.Steps != nil {
		c.Steps = *v.Steps
	}
	if len(v.Asks) > 0 {
		ids := make([]string, len(v.Asks))
		for i, a := range v.Asks {
			ids[i] = a.ID + " " + string(a.Interaction)
		}
		c.Asks = strings.Join(ids, "\n")
	}
	return Class{view: c}
}

// ForPush includes changes that prompt a refresh without changing the list validator.
func (c Class) ForPush(later time.Time, task *assistantwire.TaskSummary) Class {
	if !later.IsZero() {
		c.laterUntil = later.UnixNano()
	}
	if task != nil {
		c.freshnessReason = task.FreshnessReason
		if task.RolePipeline != nil {
			c.pipeline = task.RolePipeline.EffectiveState
		}
	}
	return c
}

// revisionView is the comparable part of a row's view, with its id, in a JSON-encodable form.
type revisionView struct {
	History  string                        `json:"history,omitempty"`
	ID       string                        `json:"id"`
	Phase    assistantwire.TodoPhase       `json:"phase"`
	Section  assistantwire.TodoListSection `json:"section"`
	Reason   assistantwire.TodoReason      `json:"reason"`
	Asks     string                        `json:"asks,omitempty"`
	Inactive int64                         `json:"inactive,omitempty"`
	CanWait  bool                          `json:"can_wait,omitempty"`
	Seen     bool                          `json:"seen,omitempty"`
	Steps    assistantwire.TodoStepCount   `json:"steps"`
}

// RevisionViews holds the stable row fields used to compute list validators.
type RevisionViews []revisionView

func (views *RevisionViews) Add(id string, c Class) {
	c.view.ID = id
	*views = append(*views, c.view)
}

func (views RevisionViews) Sort() {
	slices.SortFunc(views, func(a, b revisionView) int { return strings.Compare(a.ID, b.ID) })
}

// HistoryClass represents a set of immutable closed rows with one digest.
// The empty key is reserved for this internal validator, never a task ID.
func HistoryClass(digest string) Class {
	return Class{view: revisionView{History: digest}}
}
