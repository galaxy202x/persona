package needsyoutest

import (
	"testing"
	"time"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TaskKind is the state a generated task is seeded in.
type TaskKind int

const (
	TaskActive TaskKind = iota
	TaskQuiet
	TaskCanWait
	TaskSupervisedFailed
	TaskUnsupervisedFailed
	TaskSupervisedInterrupted
	TaskDismissed
	TaskDeferred
	TaskSuperseded
	TaskResolved
	TaskParked
	TaskHeldCard
)

var taskKinds = []TaskKind{
	TaskActive, TaskQuiet, TaskCanWait, TaskSupervisedFailed, TaskUnsupervisedFailed,
	TaskSupervisedInterrupted, TaskDismissed, TaskDeferred, TaskSuperseded, TaskResolved, TaskParked,
	TaskHeldCard,
}

// taskKindName is the branch label for one generated task kind.
func taskKindName(kind TaskKind) string {
	switch kind {
	case TaskActive:
		return "active"
	case TaskQuiet:
		return "quiet"
	case TaskCanWait:
		return "can_wait"
	case TaskSupervisedFailed:
		return "supervised_failed"
	case TaskUnsupervisedFailed:
		return "unsupervised_failed"
	case TaskSupervisedInterrupted:
		return "supervised_interrupted"
	case TaskDismissed:
		return "dismissed"
	case TaskDeferred:
		return "deferred"
	case TaskSuperseded:
		return "superseded"
	case TaskResolved:
		return "resolved"
	case TaskParked:
		return "parked"
	case TaskHeldCard:
		return "held_card"
	}
	return "unknown"
}

// RequireBranchHits fails closed when a rapid generator collapsed and never reached a required branch. Only
// -short returns early so repeated short runs stay stable; no witness is injected outside rapid.Check.
func RequireBranchHits(t *testing.T, genHits map[string]int, required []string) {
	t.Helper()
	if testing.Short() {
		return
	}
	for _, branch := range required {
		if genHits[branch] == 0 {
			t.Fatalf("rapid generator never hit branch %q (hits=%v)", branch, genHits)
		}
	}
}

// TaskSpec is one generated task.
type TaskSpec struct {
	ID            string
	Kind          TaskKind
	Owner         string // "main" or "d1"
	Title         string
	PartOf        string
	hasChild      bool
	childAsk      bool
	heldEscalated bool // held card escalated to the owner instead of staying held
}

// Tasks is one generated set: the tasks, and the Agent sessions and pending cards of those that have one.
type Tasks struct {
	Specs       []TaskSpec
	Sessions    []proto.Session
	Cards       []proto.Interaction
	Now, Recent time.Time
}

// Conservation checks the needs-you properties over random task sets: conservation, no double counting,
// suppressed-zero with the pinned can_wait drift explicit, parent-child once and scope disjointness. read seeds a fresh
// server with one set and reads it back.
func Conservation(t *testing.T, read func(t *testing.T, tasks Tasks) (Reading, error)) {
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Now().UTC().Truncate(time.Second)
		recent := now.Add(-5 * time.Minute)
		n := rapid.IntRange(1, 5).Draw(rt, "tasks")
		specs := make([]TaskSpec, 0, n+1)
		for i := range n {
			kind := taskKinds[rapid.IntRange(0, len(taskKinds)-1).Draw(rt, "kind")]
			owner := []string{"main", "d1"}[rapid.IntRange(0, 1).Draw(rt, "owner")]
			genHits["kind:"+taskKindName(kind)]++
			genHits["owner:"+owner]++
			spec := TaskSpec{ID: "todo_" + string(rune('a'+i)), Kind: kind, Owner: owner}
			if kind == TaskHeldCard {
				spec.heldEscalated = rapid.Bool().Draw(rt, "heldEscalated")
				if spec.heldEscalated {
					genHits["held_card:escalated"]++
				} else {
					genHits["held_card:held"]++
				}
			}
			specs = append(specs, spec)
		}
		// Optionally attach a child to a waiting parent. The parent is drawn active so the parent-child branch is
		// always reachable from the generator.
		if n >= 2 && rapid.Bool().Draw(rt, "attachChild") {
			parentIdx := rapid.IntRange(0, n-2).Draw(rt, "parentIdx")
			parent := &specs[parentIdx]
			parent.Kind = TaskActive
			parent.hasChild = true
			parent.childAsk = rapid.Bool().Draw(rt, "childAsk")
			if parent.childAsk {
				genHits["child:ask"]++
			} else {
				genHits["child:no_ask"]++
			}
			childIdx := rapid.IntRange(parentIdx+1, n-1).Draw(rt, "childIdx")
			child := &specs[childIdx]
			child.PartOf = parent.ID
			if parent.childAsk {
				child.Kind = TaskActive
			} else {
				child.Kind = TaskResolved
			}
			genHits["rollup:waiting_parent"]++
		} else {
			genHits["rollup:none"]++
		}
		// Superseded failed starts need an open replacement with the same work identity (title) to be superseded.
		for i := range specs {
			if specs[i].Kind == TaskSuperseded {
				genHits["replacement:superseded"]++
				work := "Superseded work " + specs[i].ID
				specs[i].Title = work
				repl := TaskSpec{ID: specs[i].ID + "_repl", Kind: TaskActive, Owner: specs[i].Owner, Title: work}
				specs = append(specs, repl)
			}
		}
		var sessions []proto.Session
		var heldCards []proto.Interaction
		for _, spec := range specs {
			switch spec.Kind {
			case TaskSupervisedInterrupted:
				sessions = append(sessions, proto.Session{MachineID: "mac", SessionID: "s-" + spec.ID, Title: "Task " + spec.ID,
					Status: proto.StatusIdle, State: proto.StateIdle, StateSince: recent, UpdatedAt: recent,
					TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient})
			case TaskHeldCard:
				sid := "s-" + spec.ID
				sessions = append(sessions, proto.Session{MachineID: "mac", SessionID: sid, Title: "Task " + spec.ID,
					Status: proto.StatusBlocked, State: proto.StateNeedsYou, StateSince: recent, UpdatedAt: recent, PendingInteractions: 1})
				heldCards = append(heldCards, proto.Interaction{ID: "ix-" + spec.ID, MachineID: "mac", SessionID: sid,
					Kind: proto.IxPermission, ToolName: "Bash", Delegating: !spec.heldEscalated, CreatedAt: recent})
			}
		}
		r, err := read(t, Tasks{Specs: specs, Sessions: sessions, Cards: heldCards, Now: now, Recent: recent})
		if err != nil {
			rt.Fatal(err)
		}
		treeStates := map[string]string{}
		treeGroup := map[string]string{}
		treeTotal := 0
		treeNeedsTasks := 0
		for _, d := range r.Tree {
			treeTotal += d.NeedsYou
			for _, tk := range d.Tasks {
				treeStates[tk.ID] = tk.State
				treeGroup[tk.ID] = d.ID
				if tk.State == treeNeedsYou {
					treeNeedsTasks++
				}
			}
		}
		// Projection oracle: counted iff in Needs you, not quiet, not carried by an open parent.
		carried := map[string]bool{}
		counted := map[string]bool{}
		listedNeedsYou := 0
		for i := range r.Facts {
			f := &r.Facts[i]
			if f.PartOf == "" || f.PartOf == f.ID {
				continue
			}
			for j := range r.Facts {
				if r.Facts[j].ID != f.PartOf {
					continue
				}
				if r.Views[j].Phase == assistantwire.TodoPhaseDone {
					break
				}
				carried[f.ID] = r.Facts[j].Canonical == nil || r.Views[i].Section != assistantwire.TodoListSectionNeedsYou
				break
			}
		}
		for i := range r.Facts {
			f, v := &r.Facts[i], r.Views[i]
			if v.Section == assistantwire.TodoListSectionNeedsYou && !carried[f.ID] {
				listedNeedsYou++
			}
			counted[f.ID] = v.Section == assistantwire.TodoListSectionNeedsYou && !f.Quiet && !carried[f.ID]
		}
		projCounts := r.Counts
		expectedTotal := 0
		for _, v := range counted {
			if v {
				expectedTotal++
			}
		}
		if projCounts.NeedsYou != expectedTotal {
			rt.Fatalf("projection Counts.NeedsYou = %d, oracle = %d", projCounts.NeedsYou, expectedTotal)
		}
		if projCounts.Sections.Of(assistantwire.TodoListSectionNeedsYou) != listedNeedsYou {
			rt.Fatalf("projection Sections.NeedsYou = %d, oracle = %d", projCounts.Sections.Of(assistantwire.TodoListSectionNeedsYou), listedNeedsYou)
		}
		// Can wait rows: the to-do projection counts them (the pinned U8-P1-4-SERVER-COUNTS-CAN-WAIT drift), while
		// the legacy direction tree leaves them out of its open set. Count them first so the tree comparison below
		// accounts for that drift explicitly.
		canWaitEligible, canWaitCounted := 0, 0
		for i := range r.Facts {
			f, v := &r.Facts[i], r.Views[i]
			if v.Reason == assistantwire.TodoReasonCanWait && v.Section == assistantwire.TodoListSectionNeedsYou && !f.Quiet && !carried[f.ID] {
				canWaitEligible++
				if counted[f.ID] {
					canWaitCounted++
				}
			}
		}
		if canWaitCounted != canWaitEligible {
			rt.Fatalf("can_wait tasks counted %d of %d (pinned U8-P1-4-SERVER-COUNTS-CAN-WAIT drift)", canWaitCounted, canWaitEligible)
		}
		// The legacy direction tree agrees with the projection at convergence (legacy, no canonical states) except
		// for the pinned Can wait rows it leaves out.
		if treeTotal != expectedTotal-canWaitCounted {
			rt.Fatalf("direction tree NeedsYou total = %d, projection = %d minus can_wait %d", treeTotal, expectedTotal, canWaitCounted)
		}
		if treeNeedsTasks != treeTotal {
			rt.Fatalf("direction tree tasks with state needs_you = %d, count total = %d", treeNeedsTasks, treeTotal)
		}
		// Per-task clauses.
		byID := map[string]TaskSpec{}
		for _, spec := range specs {
			byID[spec.ID] = spec
		}
		for i := range r.Facts {
			f, v := &r.Facts[i], r.Views[i]
			spec := byID[f.ID]
			if f.Quiet && counted[f.ID] {
				rt.Fatalf("quiet task %s was counted", f.ID)
			}
			if f.Quiet && treeStates[f.ID] == treeNeedsYou {
				rt.Fatalf("quiet task %s is needs_you in the direction tree", f.ID)
			}
			if v.Reason == assistantwire.TodoReasonCanWait && v.Section == assistantwire.TodoListSectionNeedsYou {
				if treeStates[f.ID] == treeNeedsYou {
					rt.Fatalf("can_wait task %s appears as needs_you in the direction tree", f.ID)
				}
			}
			// Suppressed-zero: supervised failed starts/interruptions, superseded, dismissed, deferred, resolved and
			// parked (without a carried waiting child) count nowhere and are not needs_you in the tree.
			liftedParent := spec.hasChild && spec.childAsk
			switch spec.Kind {
			case TaskSupervisedFailed, TaskSupervisedInterrupted, TaskDismissed, TaskDeferred,
				TaskSuperseded, TaskResolved, TaskParked:
				if !liftedParent && (counted[f.ID] || treeStates[f.ID] == treeNeedsYou) {
					rt.Fatalf("suppressed task %s (kind %d) counted=%v treeState=%s, want suppressed", f.ID, spec.Kind, counted[f.ID], treeStates[f.ID])
				}
			}
			// Held cards: a card delegated to the supervisor stays working/persona_working and uncounted; the
			// escalated variant (Delegating=false) surfaces in Needs you and counts once.
			if spec.Kind == TaskHeldCard {
				if spec.heldEscalated {
					if !counted[f.ID] || treeStates[f.ID] != treeNeedsYou {
						rt.Fatalf("escalated held card %s counted=%v treeState=%s, want counted needs_you", f.ID, counted[f.ID], treeStates[f.ID])
					}
				} else if counted[f.ID] || treeStates[f.ID] == treeNeedsYou || v.Section == assistantwire.TodoListSectionNeedsYou {
					rt.Fatalf("held card %s view=%s/%s counted=%v treeState=%s, want suppressed working", f.ID, v.Section, v.Reason, counted[f.ID], treeStates[f.ID])
				}
			}
			// Conservation: every active non-quiet request is counted, or is a carried child of a counted parent.
			if spec.Kind == TaskActive && !f.Quiet && !counted[f.ID] {
				if !carried[f.ID] || !counted[f.PartOf] {
					rt.Fatalf("active task %s is neither counted nor carried by a counted parent (partOf=%q carried=%v)", f.ID, f.PartOf, carried[f.ID])
				}
			}
			// Core TaskSummary agreement: a counted row reads needs_you; suppressed rows do not.
			core := taskview.SummaryAt(assistantwire.TaskManagerID("assistant"), f, v, r.Waits[i], false, now)
			if counted[f.ID] && core.Phase != assistantwire.CoreTaskPhaseNeedsYou {
				rt.Fatalf("counted task %s Core phase = %s, want needs_you", f.ID, core.Phase)
			}
			if f.Quiet && spec.Kind == TaskQuiet && (core.Phase != assistantwire.CoreTaskPhaseNeedsYou || !core.Quiet) {
				rt.Fatalf("quiet task %s Core = %s quiet=%v, want needs_you/quiet", f.ID, core.Phase, core.Quiet)
			}
			switch spec.Kind {
			case TaskSupervisedFailed, TaskSupervisedInterrupted, TaskDismissed, TaskDeferred,
				TaskSuperseded, TaskResolved, TaskParked:
				if !liftedParent && core.Phase == assistantwire.CoreTaskPhaseNeedsYou {
					rt.Fatalf("suppressed task %s (kind %d) reads needs_you in Core TaskSummary", f.ID, spec.Kind)
				}
			}
			if spec.Kind == TaskHeldCard {
				if spec.heldEscalated && core.Phase != assistantwire.CoreTaskPhaseNeedsYou {
					rt.Fatalf("escalated held card %s Core phase = %s, want needs_you", f.ID, core.Phase)
				}
				if !spec.heldEscalated && core.Phase == assistantwire.CoreTaskPhaseNeedsYou {
					rt.Fatalf("held card %s reads needs_you in Core TaskSummary", f.ID)
				}
			}
			// Scope disjointness: a task appears in its owner's direction group (main = secretary conv_main).
			if group, ok := treeGroup[f.ID]; ok {
				genHits["tree_group:"+group]++
				want := "conv_main"
				if spec.Owner == "d1" {
					want = "conv_lead_a"
				}
				if group != want {
					rt.Fatalf("task %s (owner %s) in direction %s, want %s", f.ID, spec.Owner, group, want)
				}
			}
		}
		// Parent-child once: an attached pair with an active child ask counts exactly once.
		for _, spec := range specs {
			if !spec.hasChild || !spec.childAsk || spec.PartOf != "" {
				continue
			}
			pair := 0
			if counted[spec.ID] {
				pair++
			}
			for _, child := range specs {
				if child.PartOf == spec.ID && counted[child.ID] {
					pair++
				}
			}
			if pair != 1 {
				rt.Fatalf("parent %s pair counted %d times, want 1", spec.ID, pair)
			}
		}
	})
	RequireBranchHits(t, genHits, []string{
		"kind:active", "kind:quiet", "kind:can_wait", "kind:supervised_failed", "kind:unsupervised_failed",
		"kind:supervised_interrupted", "kind:dismissed", "kind:deferred", "kind:superseded", "kind:resolved",
		"kind:parked", "kind:held_card",
		"owner:main", "owner:d1",
		"rollup:none", "rollup:waiting_parent",
		"child:ask", "child:no_ask",
		"held_card:held", "held_card:escalated",
		"replacement:superseded",
		"tree_group:conv_main", "tree_group:conv_lead_a",
	})
}
