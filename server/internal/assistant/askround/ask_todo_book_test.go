package askround

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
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
	if _, err := RecordCheck(t.Context(), h, b, "m", "s", string(rec.TodoID), []byte(`{"id":"todo_ask_wait","ask_valid":"source still asks"}`), now, func() { changed = true }, nil); err != nil || !changed {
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
	if _, err := RecordCheck(t.Context(), h, b, "m", "s", string(rec.TodoID), []byte(`{"id":"todo_ask_wait","ask_unknown":"not reachable"}`), now.Add(25*time.Hour), func() {}, nil); err == nil {
		t.Fatal("recorded a check on an owner-reopened ask")
	}
}

func TestRoutineReportBoundToOriginalAsk(t *testing.T) {
	now := time.Now()
	row := AskTodo{TodoID: "todo_ask_old", MachineID: "m", SessionID: "old", AskedAt: now.Add(-8 * 24 * time.Hour)}
	h := &askBookHost{store: &platformtest.MemStore{}}
	b := &AskTodoBook{loaded: true, list: []AskTodo{row}}
	report := func(prior *AskTodo) error {
		_, err := RecordCheck(t.Context(), h, b, "m", "next", string(row.TodoID), []byte(`{"id":"todo_ask_old","ask_unknown":"source unavailable"}`), now, func() {}, prior)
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
	if !ok || after.Recheck == nil || after.SessionID != row.SessionID || !after.AnsweredAt.IsZero() || !after.AskerClosedAt.IsZero() ||
		after.CheckNote("m", "next", false) != "" {
		t.Fatal("handoff changed ownership, exposed a note, or lost the result")
	}
}
