package closeoutgate

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

func TestBindPlanRepairsOpenSupervisedTarget(t *testing.T) {
	next := "Diagnose the missing log"
	target := NewFollowUp("todo_1", "todo_parent", "", "Follow-up", "some notes", "agent", "",
		nil, nil, nil, nil, false, false, true)
	plan := target.BindPlanFor(next)
	if !plan.SetPartOf() {
		t.Fatal("missing part_of must be repaired")
	}
	if !strings.Contains(plan.Note(), next) {
		t.Fatalf("note must carry exact next action, got %q", plan.Note())
	}
}

func TestBindPlanAlreadyLinkedOnlyAppendsNote(t *testing.T) {
	next := "Diagnose the missing log"
	target := NewFollowUp("todo_1", "todo_parent", "todo_parent", "Follow-up", "notes", "agent", "",
		nil, nil, nil, nil, false, false, true)
	plan := target.BindPlanFor(next)
	if plan.SetPartOf() {
		t.Fatal("part_of already correct: must not rewrite it")
	}
	if !strings.Contains(plan.Note(), next) {
		t.Fatalf("missing exact next in notes must still be appended, got %q", plan.Note())
	}
}

func TestBindPlanSkipsClosedOrUnsupervised(t *testing.T) {
	next := "do x"
	closedAt := time.Now()
	closed := NewFollowUp("todo_1", "p", "", "t", "", "", "", nil, nil, nil, &closedAt, false, false, true)
	if p := closed.BindPlanFor(next); p.SetPartOf() || p.Note() != "" {
		t.Fatalf("closed target must not be auto-bound, got %+v", p)
	}
	unsupervised := NewFollowUp("todo_2", "p", "", "t", "", "", "", nil, nil, nil, nil, false, false, false)
	if p := unsupervised.BindPlanFor(next); p.SetPartOf() || p.Note() != "" {
		t.Fatalf("unsupervised target must not be auto-bound, got %+v", p)
	}
}

// TestAutoBindThenOneClosePasses is the rule-level closed loop for the
// incident scenario: an open supervised follow-up that lacks the exact next
// action first produces one unbound gap; applying the structured auto-bind
// (part_of + note) makes the same finding closeable in one review call.
func TestAutoBindThenOneClosePasses(t *testing.T) {
	next := "Diagnose the missing log"
	openTarget := NewFollowUp("todo_1", "p", "", "Follow-up", "generic notes", "agent", "",
		nil, nil, nil, nil, false, false, true)

	before := ForFinding(NewFacts("f1", "Late freeze", next).
		FollowUp("todo_1", true, openTarget, false).Build())
	if len(before) != 1 || before[0].Kind() != KindFollowUpUnbound {
		t.Fatalf("unbound follow-up must report exactly one unbound gap, got %+v", before)
	}

	plan := openTarget.BindPlanFor(next)
	if !plan.SetPartOf() || !strings.Contains(plan.Note(), next) {
		t.Fatalf("auto-bind plan incomplete: %+v", plan)
	}
	// The executor writes part_of=parent and appends plan.Note() to notes;
	// rebuild the fact set the way the root adapter does after those writes.
	bound := NewFollowUp("todo_1", "p", "p", "Follow-up",
		strings.TrimRight("generic notes", "\n")+"\n"+plan.Note(), "agent", "",
		nil, nil, nil, nil, false, false, true)
	after := ForFinding(NewFacts("f1", "Late freeze", next).
		FollowUp("todo_1", true, bound, false).Build())
	if len(after) != 0 {
		t.Fatalf("after the structured auto-bind the finding must pass, got %+v", after)
	}
}

func TestOpenUnsupervisedFollowUpStillRejected(t *testing.T) {
	got := ForFinding(NewFacts("f2", "Block", "next y").
		FollowUp("todo_9", true, FollowUp{}, false).Build())
	if len(got) != 1 || got[0].Kind() != KindFollowUpUnsupervised {
		t.Fatalf("open unsupervised follow-up must still be rejected, got %+v", got)
	}
}

func TestFollowUpCriteriaSatisfyAndCompletedMet(t *testing.T) {
	next := "Fix retry backoff"
	metCriteria := []db.TodoCriterion{{
		Criterion: "PR merged and verified",
		State:     "met",
		Evidence:  "PR #42 merged",
		By:        "supervisor:conv1",
	}}
	// Open bound follow-up with supervisor-verified criteria satisfies closure check.
	openBound := NewFollowUp("todo_child", "todo_parent", "todo_parent", "Fix retry", "Finding: "+next, "", "",
		[]string{"PR merged and verified"}, metCriteria, nil, nil, false, false, true)
	if !openBound.CriteriaSatisfy(next) {
		t.Fatal("bound follow-up with supervisor-verified criteria must satisfy CriteriaSatisfy")
	}
	// Unverified criteria (or agent-only criteria) must stay blocked.
	agentOnly := NewFollowUp("todo_child", "todo_parent", "todo_parent", "Fix retry", "Finding: "+next, "", "",
		[]string{"PR merged and verified"}, []db.TodoCriterion{{Criterion: "PR merged and verified", State: "met", Evidence: "done", By: "agent"}},
		nil, nil, false, false, true)
	if agentOnly.CriteriaSatisfy(next) {
		t.Fatal("agent-only criteria must not satisfy CriteriaSatisfy")
	}
	// If next itself is a done_when criterion, it must be met explicitly.
	explicitUnmet := NewFollowUp("todo_child", "todo_parent", "todo_parent", "Fix retry", "", "", "",
		[]string{next}, []db.TodoCriterion{{Criterion: next, State: "open"}}, nil, nil, false, false, true)
	if explicitUnmet.CriteriaSatisfy(next) {
		t.Fatal("unmet explicit next criterion must not satisfy CriteriaSatisfy")
	}
	// Completed via task_complete (doneBy="") with supervisor-verified criteria satisfies CompletedMet,
	// while auto-closed (doneBy="auto") or cancelled never qualifies.
	now := time.Now().UTC()
	completedTool := NewFollowUp("todo_child", "todo_parent", "todo_parent", "Fix retry", "Finding: "+next, "", "",
		[]string{"PR merged and verified"}, metCriteria, nil, &now, false, false, true)
	if !completedTool.CompletedMet(next) {
		t.Fatal("supervisor-verified follow-up completed via tool should satisfy CompletedMet")
	}
	autoClosed := NewFollowUp("todo_child", "todo_parent", "todo_parent", "Fix retry", "Finding: "+next, db.DoneByAuto, "",
		[]string{"PR merged and verified"}, metCriteria, nil, &now, false, false, true)
	if autoClosed.CompletedMet(next) {
		t.Fatal("auto-closed follow-up must not satisfy CompletedMet")
	}
}

func TestBindPlanPieceUsesRequestRoot(t *testing.T) {
	next := "Inspect missing logs"
	unbound := NewFollowUp("todo_follow", "todo_piece", "", "Follow-up", "generic notes", "agent", "",
		nil, nil, nil, nil, false, false, true).WithBindRoot("todo_root")
	plan := unbound.BindPlanFor(next)
	if !plan.SetPartOf() {
		t.Fatal("unbound follow-up under a piece must request PartOf binding to the root")
	}
	if !strings.Contains(plan.Note(), next) {
		t.Fatalf("missing exact next in notes must still be appended, got %q", plan.Note())
	}

	sibling := NewFollowUp("todo_follow", "todo_piece", "todo_root", "Follow-up", "generic notes", "agent", "",
		nil, nil, nil, nil, false, false, true).WithBindRoot("todo_root")
	if sibling.BindPlanFor(next).SetPartOf() {
		t.Fatal("sibling already bound to request root must not rewrite PartOf")
	}
	if !sibling.HandoffBound(next) {
		t.Fatal("sibling bound to request root must satisfy HandoffBound")
	}

	rootTarget := NewFollowUp("todo_root", "todo_piece", "", "Request root", "generic notes", "agent", "",
		nil, nil, nil, nil, false, false, true).WithBindRoot("todo_root")
	if rootTarget.BindPlanFor(next).SetPartOf() {
		t.Fatal("follow-up targeting the request root itself must not set self PartOf")
	}
}

func TestInvestigationSuccessorAfterReview(t *testing.T) {
	const next = "Diagnose the missing log"
	after := []string{"review"}
	follow := NewFollowUp("follow", "review", "", "Follow up", "", "", "", nil, nil, after, nil, false, false, true)
	plan := follow.BindPlanFor(next)
	if plan.SetPartOf() || !strings.Contains(plan.Note(), next) {
		t.Fatalf("successor must remain independent and carry the action: %+v", plan)
	}
	bound := NewFollowUp("follow", "review", "", "Follow up", plan.Note(), "", "", nil, nil, after, nil, false, false, true)
	if !bound.OpenCovered(true, next) || bound.OpenCovered(false, next) {
		t.Fatal("only closing the review releases its successor")
	}
}

func TestBindPlanSkipsPartOfWhenTargetHasChildren(t *testing.T) {
	const next = "Diagnose the missing log"
	rootWithKids := NewFollowUp("todo_root_with_kids", "todo_parent", "", "Project root", "generic notes", "agent", "",
		nil, nil, nil, nil, false, false, true).WithHasChildren(true)

	before := ForFinding(NewFacts("f1", "Missing log", next).
		FollowUp("todo_root_with_kids", true, rootWithKids, false).Build())
	if len(before) != 1 || before[0].Kind() != KindFollowUpUnbound {
		t.Fatalf("unbound root with children must report one unbound gap, got %+v", before)
	}

	plan := rootWithKids.BindPlanFor(next)
	if plan.SetPartOf() {
		t.Fatal("root target with existing children must not set part_of")
	}
	if !strings.Contains(plan.Note(), next) {
		t.Fatalf("root target with existing children must still append fallback note, got %q", plan.Note())
	}

	// Applying only the note keeps part_of empty while satisfying HandoffBound and OpenCovered.
	bound := NewFollowUp("todo_root_with_kids", "todo_parent", "", "Project root", plan.Note(), "agent", "",
		nil, nil, nil, nil, false, false, true).WithHasChildren(true)
	if !bound.HandoffBound(next) {
		t.Fatal("root target with fallback note must satisfy HandoffBound")
	}
	if !bound.OpenCovered(false, next) || !bound.OpenCovered(true, next) {
		t.Fatal("root target with fallback note must satisfy OpenCovered")
	}
	if after := ForFinding(NewFacts("f1", "Missing log", next).
		FollowUp("todo_root_with_kids", true, bound, false).Build()); len(after) != 0 {
		t.Fatalf("after note-only bind the finding must pass, got %+v", after)
	}
	if second := bound.BindPlanFor(next); second.SetPartOf() || second.Note() != "" {
		t.Fatalf("re-running BindPlanFor on already-bound root with children must be a no-op, got %+v", second)
	}

	// When parent is itself a piece, a different root with children also skips part_of.
	underPiece := NewFollowUp("todo_other_root", "todo_piece", "", "Other root", "notes", "agent", "",
		nil, nil, nil, nil, false, false, true).WithBindRoot("todo_req_root").WithHasChildren(true)
	if p := underPiece.BindPlanFor(next); p.SetPartOf() || !strings.Contains(p.Note(), next) {
		t.Fatalf("piece parent targeting root with children must skip part_of and write note, got %+v", p)
	}

	// When done_when already names next, BindPlanFor is a complete no-op and HandoffBound holds.
	scoped := NewFollowUp("todo_root_with_kids", "todo_parent", "", "Project root", "notes", "agent", "",
		[]string{next}, nil, nil, nil, false, false, true).WithHasChildren(true)
	if p := scoped.BindPlanFor(next); p.SetPartOf() || p.Note() != "" {
		t.Fatalf("scoped root with children must need no bind edits, got %+v", p)
	}
	if !scoped.HandoffBound(next) {
		t.Fatal("scoped root with children must satisfy HandoffBound")
	}

	// Fail-closed: an unusable target with children (start error or cancelled) stays unbound.
	broken := NewFollowUp("todo_root_with_kids", "todo_parent", "", "Project root", plan.Note(), "agent", "launch failed",
		nil, nil, nil, nil, false, false, true).WithHasChildren(true)
	if broken.HandoffBound(next) {
		t.Fatal("target with start error must stay fail-closed even with fallback note")
	}
}

func TestBindPlanInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		id := rapid.SampledFrom([]string{"todo_a", "todo_b", "todo_root"}).Draw(rt, "id")
		parentID := rapid.SampledFrom([]string{"todo_parent", "todo_piece"}).Draw(rt, "parentID")
		parentPartOf := rapid.SampledFrom([]string{"", "todo_root"}).Draw(rt, "parentPartOf")
		partOf := rapid.SampledFrom([]string{"", "todo_parent", "todo_root", "todo_other"}).Draw(rt, "partOf")
		hasChildren := rapid.Bool().Draw(rt, "hasChildren")
		after := rapid.SliceOfN(rapid.SampledFrom([]string{"todo_parent", "todo_piece", "todo_root", "todo_x"}), 0, 2).Draw(rt, "after")
		next := rapid.SampledFrom([]string{"Diagnose missing logs", "Verify retry timeout", "Backfill migration check"}).Draw(rt, "next")
		hasDoneWhen := rapid.Bool().Draw(rt, "hasDoneWhen")
		var doneWhen []string
		if hasDoneWhen {
			doneWhen = []string{next}
		}
		notes := rapid.SampledFrom([]string{"", "existing notes", "Finding: " + next, "line1\n"}).Draw(rt, "notes")
		closed := rapid.Bool().Draw(rt, "closed")
		supervised := rapid.Bool().Draw(rt, "supervised")
		cancelled := rapid.Bool().Draw(rt, "cancelled")
		concern := rapid.Bool().Draw(rt, "concern")
		startError := rapid.SampledFrom([]string{"", "boom"}).Draw(rt, "startError")

		var doneAt *time.Time
		if closed {
			now := time.Now().UTC()
			doneAt = &now
		}

		f := NewFollowUp(id, parentID, partOf, "Title", notes, "", startError, doneWhen, nil, after, doneAt, cancelled, concern, supervised).
			WithBindRoot(parentPartOf).
			WithHasChildren(hasChildren)
		plan := f.BindPlanFor(next)

		if closed || !supervised {
			if plan.SetPartOf() || plan.Note() != "" {
				rt.Fatalf("closed or unsupervised target must produce empty plan, got %+v", plan)
			}
			return
		}
		if hasChildren && plan.SetPartOf() {
			rt.Fatalf("target with children must never request setPartOf: %+v", plan)
		}

		// Apply plan normally and verify HandoffBound + idempotence for usable targets.
		bindRoot := parentID
		if parentPartOf != "" {
			bindRoot = parentPartOf
		}
		appliedPartOf := partOf
		if plan.SetPartOf() {
			appliedPartOf = bindRoot
		}
		appliedNotes := notes
		if plan.Note() != "" {
			appliedNotes = plan.Note()
		}
		bound := NewFollowUp(id, parentID, appliedPartOf, "Title", appliedNotes, "", startError, doneWhen, nil, after, doneAt, cancelled, concern, supervised).
			WithBindRoot(parentPartOf).
			WithHasChildren(hasChildren)
		if id != parentID && !concern && !cancelled && startError == "" {
			if !bound.HandoffBound(next) {
				rt.Fatalf("usable target must satisfy HandoffBound after applying plan %+v", plan)
			}
			if again := bound.BindPlanFor(next); again.SetPartOf() || again.Note() != "" {
				rt.Fatalf("BindPlanFor must be idempotent after applying plan, got %+v", again)
			}
			// Even if setPartOf fails concurrently (e.g. a child was attached mid-flight),
			// applying plan.Note() alone must still satisfy HandoffBound.
			if plan.SetPartOf() {
				fallback := NewFollowUp(id, parentID, partOf, "Title", appliedNotes, "", startError, doneWhen, nil, after, doneAt, cancelled, concern, supervised).
					WithBindRoot(parentPartOf).
					WithHasChildren(true)
				if !fallback.HandoffBound(next) {
					rt.Fatalf("note-only fallback after concurrent part_of rejection must satisfy HandoffBound (plan=%+v)", plan)
				}
			}
		}
	})
}
