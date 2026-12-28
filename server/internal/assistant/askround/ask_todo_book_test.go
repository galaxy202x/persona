package askround

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ID builds the to-do id from the interaction's own: the "ix_" prefix it carries is trimmed, an id without one is used
// as it is (an older runtime's), and a short id is no panic.
func TestID(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"ix_0123456789ab", "todo_ask_0123456789ab"},
		{"legacy", "todo_ask_legacy"},
		{"ix_", "todo_ask_"},
		{"", "todo_ask_"},
	} {
		if got := ID(proto.Interaction{ID: tc.in}); got != tc.want {
			t.Errorf("ID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if !IsAskTodo("todo_ask_x") || IsAskTodo("todo_other") {
		t.Fatal("IsAskTodo does not tell a question's to-do from another")
	}
}

// A question-to-do whose ask record is still open is kept past Keep; a settled record past Keep is pruned,
// including an asker-closed record whose to-do is currently closed, while an owner-reopened one is retained.
func TestAskTodoBookRetentionUsesLiveOpenState(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name      string
		rec       AskTodo
		stillOpen bool
		wantKept  bool
	}{
		{
			name:      "open record past Keep is kept",
			rec:       AskTodo{TodoID: "todo_ask_open", AskedAt: now.Add(-31 * 24 * time.Hour)},
			stillOpen: true,
			wantKept:  true,
		},
		{
			name:      "closed asker-closed record past Keep is pruned",
			rec:       AskTodo{TodoID: "todo_ask_closed", AskedAt: now.Add(-31 * 24 * time.Hour), AskerClosedAt: now.Add(-time.Hour)},
			stillOpen: false,
			wantKept:  false,
		},
		{
			name:      "reopened asker-closed record past Keep is kept",
			rec:       AskTodo{TodoID: "todo_ask_reopened", AskedAt: now.Add(-31 * 24 * time.Hour), AskerClosedAt: now.Add(-time.Hour)},
			stillOpen: true,
			wantKept:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &askBookHost{store: &platformtest.MemStore{}, stillOpen: func(string) (bool, bool) { return tc.stillOpen, true }}
			b := &AskTodoBook{loaded: true, list: []AskTodo{tc.rec}}
			if err := SaveAskTodos(context.Background(), h, b); err != nil {
				t.Fatal(err)
			}
			_, kept := FindAskTodo(b, string(tc.rec.TodoID))
			if kept != tc.wantKept {
				t.Fatalf("kept = %v, want %v", kept, tc.wantKept)
			}
		})
	}
}

func TestSnapshotNeedsRecheckSurvivesDemotion(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	for _, age := range []time.Duration{30 * time.Hour, 48 * time.Hour, 49 * time.Hour, 8 * 24 * time.Hour} {
		if !SnapshotNeedsRecheck(db.ItemLifecycleNeedsRecheck, time.Time{}, now.Add(-age), now) {
			t.Fatalf("unverified ask lost recheck at %s", age)
		}
	}
	if SnapshotNeedsRecheck(db.ItemLifecycleActive, time.Time{}, now.Add(-30*time.Hour), now) {
		t.Fatal("active item was marked")
	}
}

// askBookHost is the book's Host over a memory store and an explicit live open-state answer.
type askBookHost struct {
	Host
	store     platform.Store
	stillOpen func(id string) (open, known bool)
}

func (h *askBookHost) Store() platform.Store { return h.store }
func (h *askBookHost) AskTodoStillOpen(_ context.Context, id string) (bool, bool) {
	if h.stillOpen == nil {
		return true, true
	}
	return h.stillOpen(id)
}
func (h *askBookHost) Logf(string, ...any) {}

func TestWhyOwnerOfTheCardSource(t *testing.T) {
	for src, want := range map[string]string{
		"decision_outward":      "visible_to_others",
		"decision_irreversible": "irreversible",
		"plan_money":            "irreversible",
		"decision_owner_knows":  "only_owner_knows",
		"decision_direction":    "priority",
		"":                      "",
		"other":                 "",
	} {
		if got := (AskTodo{CardSource: src}).WhyOwner(); got != want {
			t.Errorf("WhyOwner of %q = %q, want %q", src, got, want)
		}
	}
}

func TestSourceCheckPersistsButNeverAgesOutOfRotation(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	rec := AskTodo{TodoID: "todo_ask_wait", MachineID: "m", SessionID: "s", AskedAt: now.Add(-8 * 24 * time.Hour), Questions: []string{"Choose?"}}
	h := &askBookHost{store: &platformtest.MemStore{}}
	b := &AskTodoBook{loaded: true, list: []AskTodo{rec}}
	changed := false
	if _, err := RecordCheck(t.Context(), h, b, "m", "s", string(rec.TodoID), []byte(`{"id":"todo_ask_wait","ask_valid":"source still asks"}`), now, func() { changed = true }, nil, ""); err != nil || !changed {
		t.Fatalf("save: %v, changed=%v", err, changed)
	}
	b = &AskTodoBook{}
	if !LoadAskTodos(t.Context(), h, b) {
		t.Fatal("reload failed")
	}
	a := b.list[0]
	if a.recheckDue(now.Add(23*time.Hour)) || !a.recheckDue(now.Add(24*time.Hour)) || a.CheckNote("other", "s", false) != "" || a.CheckNote("m", "s", true) != "" {
		t.Fatalf("reloaded check: %+v", a.Recheck)
	}
	b.list[0].AskerClosedAt = now
	if _, err := RecordCheck(t.Context(), h, b, "m", "s", string(rec.TodoID), []byte(`{"id":"todo_ask_wait","ask_unknown":"not reachable"}`), now.Add(25*time.Hour), func() {}, nil, ""); err == nil {
		t.Fatal("recorded a check on an owner-reopened ask")
	}
}

func TestRoutineReportBoundToOriginalAsk(t *testing.T) {
	now := time.Now()
	row := AskTodo{TodoID: "todo_ask_old", MachineID: "m", SessionID: "old", AskedAt: now.Add(-8 * 24 * time.Hour)}
	h := &askBookHost{store: &platformtest.MemStore{}}
	b := &AskTodoBook{loaded: true, list: []AskTodo{row}}
	_, err := RecordCheck(t.Context(), h, b, "m", "old", string(row.TodoID), []byte(`{"id":"todo_ask_old","ask_valid":"first report"}`), now.Add(-25*time.Hour), func() {}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	report := func(prior *AskTodo) error {
		_, err := RecordCheck(t.Context(), h, b, "m", "next", string(row.TodoID), []byte(`{"id":"todo_ask_old","ask_unknown":"source unavailable"}`), now, func() {}, prior, "")
		return err
	}
	reused := row
	reused.AskedAt = now.Add(-time.Hour)
	if report(nil) == nil || report(&reused) == nil {
		t.Fatal("unrelated or stale report accepted")
	}
	if err := report(&row); err != nil {
		t.Fatal(err)
	}
	if report(&row) == nil {
		t.Fatal("stale report overwrote a fresh result")
	}
	after, ok := FindAskTodoRecord(t.Context(), h, &AskTodoBook{}, string(row.TodoID))
	if !ok || after.Recheck == nil || after.Recheck.Basis != "first report" || after.SessionID != row.SessionID || !after.AnsweredAt.IsZero() || !after.AskerClosedAt.IsZero() ||
		!after.SourceCheck(nil).At.Equal(now) || after.CheckNote("other", "next", false) != "" || after.CheckNote("m", "next", true) != "" || after.CheckNote("m", "third", false) != "" {
		t.Fatal("handoff changed ownership, exposed a note, or lost the result")
	}
	old, next := after.CheckNote("m", "old", false), after.CheckNote("m", "next", false)
	if !strings.Contains(old, "first report") || strings.Contains(old, "source unavailable") ||
		!strings.Contains(next, "source unavailable") || strings.Contains(next, "first report") {
		t.Fatal("private notes crossed reporter boundaries")
	}
}

func TestScheduledQuestionChecksNeedPersistedReceipts(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	mine := AskTodo{TodoID: "todo_ask_mine", MachineID: "m", SessionID: "next", AskedAt: now.Add(-5 * 24 * time.Hour)}
	other := AskTodo{TodoID: "todo_ask_other", MachineID: "m", SessionID: "old", AskedAt: mine.AskedAt}
	h := &askBookHost{store: &platformtest.MemStore{}}
	b := &AskTodoBook{loaded: true, list: []AskTodo{mine, other}}
	run := schedule.ScheduleRun{ID: "run-1", MachineID: "m", SessionID: "next", At: now}
	run.QuestionChecks[0], run.QuestionChecks[1] = string(mine.TodoID), string(other.TodoID)
	record := func(a AskTodo, prior *AskTodo, runID string) {
		args := []byte(`{"id":"` + string(a.TodoID) + `","ask_unknown":"source unavailable"}`)
		if _, err := RecordCheck(ctx, h, b, "m", "next", string(a.TodoID), args, now, func() {}, prior, runID); err != nil {
			t.Fatal(err)
		}
	}
	record(mine, nil, "other-run")
	record(other, &other, run.ID)
	if checked, known := checksConfirmed(ctx, h, run); !known || checked {
		t.Fatal("a partial batch and a report from another run counted as completion")
	}
	h.stillOpen = func(id string) (bool, bool) { return id != string(mine.TodoID), true }
	if checked, known := checksConfirmed(ctx, h, run); !known || !checked {
		t.Fatal("a question closed concurrently still needed a check")
	}
	h.stillOpen = nil
	b.list[0].Recheck.RunID = assistantwire.ScheduleRunID(run.ID)
	if checked, known := checksConfirmed(ctx, h, run); !known || checked {
		t.Fatal("unpersisted change satisfied a scheduled run")
	}
	record(mine, nil, run.ID)
	if checked, known := checksConfirmed(ctx, h, run); !known || !checked {
		t.Fatal("both the original asker and its successor persisted checks")
	}
	h.stillOpen = func(string) (bool, bool) { return false, false }
	if _, known := checksConfirmed(ctx, h, run); known {
		t.Fatal("unreadable question state was treated as a missing report")
	}
	h.stillOpen = nil
	run.SessionID = "different"
	if checked, known := checksConfirmed(ctx, h, run); !known || checked {
		t.Fatal("a different session claimed the reports")
	}
}

type failingPutStore struct {
	*platformtest.MemStore
	putErr error
}

func (s *failingPutStore) PutSetting(ctx context.Context, key string, val any) error {
	if s.putErr != nil {
		return s.putErr
	}
	return s.MemStore.PutSetting(ctx, key, val)
}

func TestSaveAskTodosFailedPutPreservesBookForRollback(t *testing.T) {
	now := time.Now().UTC()
	putErr := errors.New("transient db write error")

	t.Run("claim drop older than Keep", func(t *testing.T) {
		st := &failingPutStore{MemStore: &platformtest.MemStore{}}
		rec := AskTodo{TodoID: "todo_ask_old_drop", MachineID: "m", SessionID: "s", AskedAt: now.Add(-31 * 24 * time.Hour)}
		if err := st.MemStore.PutSetting(t.Context(), Key, []AskTodo{rec}); err != nil {
			t.Fatal(err)
		}
		st.putErr = putErr
		h := &askBookHost{store: st}
		b := &AskTodoBook{}

		_, claimed, err := Claim(t.Context(), h, b, string(rec.TodoID), false, false, nil, nil, nil)
		if !errors.Is(err, putErr) || claimed {
			t.Fatalf("Claim = claimed=%v err=%v, want false and %v", claimed, err, putErr)
		}
		got, ok := FindAskTodo(b, string(rec.TodoID))
		if !ok {
			t.Fatalf("record %q was evicted from AskTodoBook after failed PutSetting", rec.TodoID)
		}
		if !got.DroppedAt.IsZero() {
			t.Fatalf("DroppedAt = %v, want zero after rollback", got.DroppedAt)
		}

		st.putErr = nil
		_, claimed, err = Claim(t.Context(), h, b, string(rec.TodoID), false, false, nil, nil, nil)
		if err != nil || !claimed {
			t.Fatalf("retry Claim after DB recovery = claimed=%v err=%v, want true, nil", claimed, err)
		}
	})

	t.Run("mark asker closed older than Keep", func(t *testing.T) {
		claimedAt := now.Add(-time.Minute).Truncate(time.Second)
		st := &failingPutStore{MemStore: &platformtest.MemStore{}, putErr: putErr}
		rec := AskTodo{TodoID: "todo_ask_old_close", MachineID: "m", SessionID: "s", AskedAt: now.Add(-31 * 24 * time.Hour), ClaimedAt: claimedAt}
		h := &askBookHost{store: st, stillOpen: func(string) (bool, bool) { return false, true }}
		b := &AskTodoBook{loaded: true, list: []AskTodo{rec}}

		MarkAskerClosed(t.Context(), h, b, string(rec.TodoID), nil)
		got, ok := FindAskTodo(b, string(rec.TodoID))
		if !ok {
			t.Fatalf("record %q was evicted from AskTodoBook after failed PutSetting", rec.TodoID)
		}
		if !got.AskerClosedAt.IsZero() || !got.ClaimedAt.Equal(claimedAt) {
			t.Fatalf("record after failed MarkAskerClosed = %+v, want zero AskerClosedAt and ClaimedAt=%v", got, claimedAt)
		}
	})

	t.Run("save failure preserves settled records past Keep", func(t *testing.T) {
		st := &failingPutStore{MemStore: &platformtest.MemStore{}, putErr: putErr}
		settled := AskTodo{TodoID: "todo_ask_settled", AskedAt: now.Add(-31 * 24 * time.Hour), AnsweredAt: now.Add(-time.Hour)}
		h := &askBookHost{store: st}
		b := &AskTodoBook{loaded: true, list: []AskTodo{settled}}

		if err := SaveAskTodos(t.Context(), h, b); !errors.Is(err, putErr) {
			t.Fatalf("SaveAskTodos err = %v, want %v", err, putErr)
		}
		if _, ok := FindAskTodo(b, string(settled.TodoID)); !ok {
			t.Fatal("settled record was dropped from memory despite failed PutSetting")
		}
	})
}
