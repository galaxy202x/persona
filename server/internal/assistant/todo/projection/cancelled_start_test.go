package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A failed start its supervisor cancelled before #5322 still has its start_error, no done_by and the ledger's
// cancellation: it reads Cancelled with the review's reason, never as a failed start waiting for a retry, however old
// (#24264). A cancellation from before the failure belongs to an earlier round of a reopened task and is not read.
func TestCancelledFailedStartReadsCancelled(t *testing.T) {
	failedAt := time.Date(2026, 11, 9, 15, 10, 58, 0, time.UTC)
	now := failedAt.Add(27 * 24 * time.Hour)
	note := "the directory does not exist there; dispatched again as todo_replacement"
	failed := func(reviews ...Review) Facts {
		return Facts{
			ID: "todo_failed", Title: "Deploy the panel", Origin: "conv_main", PlanID: "plan_1",
			CreatedAt: failedAt.Add(-7 * time.Second), UpdatedAt: failedAt, DoneAt: &failedAt,
			StartError: "directory <path> does not exist",
			Supervision: &Supervision{Supervisor: "conv_main", State: reviewCancelled, Reviews: reviews,
				UpdatedAt: failedAt.Add(2 * time.Minute)},
		}
	}
	cancelAfter := Review{At: failedAt.Add(2 * time.Minute), Verdict: reviewCancelled, Note: note + "\nmore detail"}
	cancelBefore := Review{At: failedAt.Add(-time.Hour), Verdict: reviewCancelled, Note: "an earlier round"}

	for _, tc := range []struct {
		name   string
		facts  Facts
		reason assistantwire.TodoReason
		closed bool
	}{
		{"cancelled after the failure", failed(cancelAfter), assistantwire.TodoReasonCanceled, true},
		{"cancelled in an earlier round", failed(cancelBefore), assistantwire.TodoReasonRest, false},
		{"ledger cancelled, last review another verdict", failed(cancelAfter, Review{At: failedAt.Add(time.Hour),
			Verdict: reviewAccepted}), assistantwire.TodoReasonRest, false},
		{"ledger cancelled with no review", failed(), assistantwire.TodoReasonRest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.facts
			if got := f.closed(); got != tc.closed {
				t.Fatalf("closed() = %v, want %v", got, tc.closed)
			}
			v := View(f, now)
			if v.Reason != tc.reason {
				t.Fatalf("view = %+v, want reason %s", v, tc.reason)
			}
			if !tc.closed {
				return
			}
			if v.Phase != assistantwire.TodoPhaseDone || v.Section != assistantwire.TodoListSectionDone || len(v.Asks) > 0 {
				t.Fatalf("cancelled failed start = %+v, want done/done with no retry", v)
			}
			if v.Line == nil || v.Line.Key != string(assistantwire.TodoLineKeyCanceled) || v.Line.Args["reason"] != note {
				t.Fatalf("line = %+v, want canceled with the review's first line", v.Line)
			}
		})
	}

	t.Run("cancellation wins over a covering to-do", func(t *testing.T) {
		f := failed(cancelAfter)
		f.Superseded, f.SupersededBy = true, "todo_replacement"
		if v := View(f, now); v.Reason != assistantwire.TodoReasonCanceled {
			t.Fatalf("superseded and cancelled = %+v, want canceled", v)
		}
	})

	t.Run("canonical start_failed", func(t *testing.T) {
		f := failed(cancelAfter)
		f.Canonical = &assistantwire.TodoDisplayState{Section: "needs_you", Lifecycle: "open", ExecutionState: "start_failed"}
		if !f.closed() {
			t.Fatal("canonical cancelled failed start is not closed")
		}
		var got assistantwire.TodoSummary
		var section string
		VisitRows([]Facts{f}, now, func(_ int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, s string, _ assistantwire.TodoBlockerID) {
			got, section = v, s
		})
		if got.Phase != assistantwire.TodoPhaseDone || got.Reason != assistantwire.TodoReasonCanceled || section != "cancelled" ||
			len(got.Asks) > 0 || got.Line == nil || got.Line.Args["reason"] != note {
			t.Fatalf("canonical = %s/%+v, want cancelled done/canceled with the review's reason and no retry", section, got)
		}
		f.Supervision.Reviews = []Review{cancelBefore}
		if f.closed() {
			t.Fatal("canonical failed start with an earlier round's cancellation reads closed")
		}
	})
}

func TestCancelledFailedStartRule(t *testing.T) {
	failedAt := time.Date(2026, 11, 9, 15, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		startError string
		doneBy     string
		doneAt     *time.Time
		verdict    string
		at         time.Time
		want       bool
	}{
		{"cancelled after", "no such directory", "", &failedAt, reviewCancelled, failedAt.Add(time.Minute), true},
		{"cancelled at the same moment", "no such directory", "", &failedAt, reviewCancelled, failedAt, true},
		{"cancelled before", "no such directory", "", &failedAt, reviewCancelled, failedAt.Add(-time.Second), false},
		{"accepted", "no such directory", "", &failedAt, reviewAccepted, failedAt.Add(time.Minute), false},
		{"no start error", "", "", &failedAt, reviewCancelled, failedAt.Add(time.Minute), false},
		{"closed by someone", "no such directory", doneByReview, &failedAt, reviewCancelled, failedAt.Add(time.Minute), false},
		{"no failure time", "no such directory", "", nil, reviewCancelled, failedAt, false},
	} {
		if got := CancelledFailedStart(tc.startError, tc.doneBy, tc.doneAt, tc.verdict, tc.at); got != tc.want {
			t.Errorf("%s: CancelledFailedStart = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCurrentCancellationReasonIgnoresEarlierRoundReview(t *testing.T) {
	t1 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	doneAfterReview := t1.Add(5 * time.Millisecond) // ordinary supervised cancellation stamps DoneAt after Review.At
	t2 := t1.Add(10 * time.Minute)
	t3 := t2.Add(10 * time.Minute)
	oldReview := Review{At: t1, Verdict: reviewCancelled, Note: "Old review cancel reason"}

	// Ordinary supervised review cancellation where DoneAt > Review.At MUST keep the closing review's note.
	activeReview := Facts{
		ID: "todo_review_cancel", Title: "Review cancelled",
		CreatedAt: t1.Add(-time.Hour), UpdatedAt: doneAfterReview,
		DoneAt: &doneAfterReview, CancelledAt: &doneAfterReview, DoneBy: doneByReview,
		Supervision: &Supervision{State: reviewCancelled, Reviews: []Review{oldReview}, UpdatedAt: doneAfterReview},
	}
	later := t3.Add(48 * time.Hour)
	got := View(activeReview, later)
	if got.Reason != assistantwire.TodoReasonCanceled || got.Line == nil || got.Line.Key != string(assistantwire.TodoLineKeyCanceled) || got.Line.Args["reason"] != "Old review cancel reason" {
		t.Fatalf("active review cancel (DoneAt > Review.At): got %+v (line=%+v), want Old review cancel reason", got, got.Line)
	}

	// Reopened at t2 then directly cancelled at t3 with an EMPTY reason (even after wire DoneBy rewrite to review): must NOT leak oldReview.Note.
	directEmpty := Facts{
		ID: "todo_direct_empty", Title: "Reopened then cancelled without reason",
		CreatedAt: t1.Add(-time.Hour), UpdatedAt: t3,
		DoneAt: &t3, CancelledAt: &t3, ReopenedAt: &t2, DoneBy: doneByReview, DirectCancel: true, CancelledReason: "",
		Supervision: &Supervision{State: reviewCancelled, Reviews: []Review{oldReview}, UpdatedAt: t1},
	}
	got = View(directEmpty, later)
	if got.Reason != assistantwire.TodoReasonCanceled || got.Line == nil || got.Line.Key != string(assistantwire.TodoLineKeyCanceled) || got.Line.Args["reason"] != "" {
		t.Fatalf("reopen + empty direct cancel: got reason=%q (%+v), want empty", got.Line.Args["reason"], got)
	}

	// Reopened at t2 then directly cancelled at t3 with a NEW reason: must prefer the new reason.
	directNew := directEmpty
	directNew.ID = "todo_direct_new"
	directNew.CancelledReason = "Superseded by v2"
	got = View(directNew, later)
	if got.Reason != assistantwire.TodoReasonCanceled || got.Line == nil || got.Line.Key != string(assistantwire.TodoLineKeyCanceled) || got.Line.Args["reason"] != "Superseded by v2" {
		t.Fatalf("reopen + direct cancel: got reason=%q (%+v), want Superseded by v2", got.Line.Args["reason"], got)
	}

	// Direct cancel without reopen (DirectCancel=true) also prefers its own CancelledReason over older review notes.
	directNoReopen := activeReview
	directNoReopen.ID = "todo_direct_no_reopen"
	directNoReopen.DirectCancel = true
	directNoReopen.CancelledReason = "Direct override"
	got = View(directNoReopen, later)
	if got.Reason != assistantwire.TodoReasonCanceled || got.Line == nil || got.Line.Args["reason"] != "Direct override" {
		t.Fatalf("direct cancel without reopen: got reason=%q (%+v), want Direct override", got.Line.Args["reason"], got)
	}

	// Modern task_review(verdict="cancelled") stores DoneBy=doneByCancelled alongside a prefixed DoneReason (or empty
	// reason in fixtures) and MUST still prefer the current cancelling review's clean note.
	for _, tc := range []struct {
		name   string
		reason string
		want   string
	}{
		{name: "empty_reason_uses_review", reason: "", want: "Old review cancel reason"},
		{name: "prefixed_review_reason_uses_review", reason: "取消：Old review cancel reason", want: "Old review cancel reason"},
		{name: "explicit_direct_override_wins", reason: "Direct override", want: "Direct override"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := activeReview
			f.ID = "todo_" + tc.name
			f.DoneBy = doneByCancelled
			f.CancelledReason = tc.reason
			got := View(f, later)
			if got.Reason != assistantwire.TodoReasonCanceled || got.Line == nil || got.Line.Args["reason"] != tc.want {
				t.Fatalf("%s: got reason=%q (%+v), want %q", tc.name, got.Line.Args["reason"], got, tc.want)
			}
		})
	}
	if DirectCancelOverride(doneByCancelled, "") || DirectCancelOverride(doneByCancelled, "取消：Old") ||
		!DirectCancelOverride(doneByCancelled, "Direct override") || !DirectCancelOverride(doneByCancelled, "merged into todo_2") ||
		DirectCancelOverride(doneByReview, "Direct override") {
		t.Fatal("DirectCancelOverride misclassified stored cancellation reason")
	}
}
