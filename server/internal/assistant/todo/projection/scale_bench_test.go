package projection

import (
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// hotPathBenchmarkSize reads an optional per-path size override. The shared small scale keeps a targeted benchmark
// run quick; ordinary tests use TestHotPathScaleSmoke below instead of constructing the large fixture.
func hotPathBenchmarkSize(tb testing.TB, env string, fallback, small int) int {
	tb.Helper()
	scale := os.Getenv("PERSONA_HOT_PATH_SCALE")
	if scale == "" {
		scale = "large"
	}
	if scale != "large" && scale != "small" {
		tb.Fatalf("PERSONA_HOT_PATH_SCALE = %q, want large or small", scale)
	}
	n := fallback
	if raw := os.Getenv(env); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 200000 {
			tb.Fatalf("%s = %q, want an integer from 1 to 200000", env, raw)
		}
		n = v
	} else if scale == "small" {
		n = small
	}
	return n
}

// hotPathTodoFacts makes mixed open and closed rows. Every row has three review rounds and some rows form parent
// links, so the projection exercises review handling, relation building, ranking and counts at list scale.
func hotPathTodoFacts(n int, now time.Time) []Facts {
	list := make([]Facts, n)
	for i := range list {
		created := now.Add(-time.Duration(2000+i) * time.Hour)
		updated := created.Add(time.Hour)
		conversation := fmt.Sprintf("conversation-%02d", i%24)
		f := Facts{
			ID:        fmt.Sprintf("todo-%06d", i),
			Title:     fmt.Sprintf("Synthetic task %06d", i),
			CreatedAt: created,
			UpdatedAt: updated,
			Origin:    conversation,
			Kind:      "task",
			Priority:  "normal",
		}
		if i%3 != 0 {
			doneAt := updated.Add(time.Hour)
			f.DoneAt = &doneAt
			f.DoneBy = "review"
		}
		if i%9 == 0 && i > 0 {
			f.PartOf = fmt.Sprintf("todo-%06d", i-1)
		}
		reviews := make([]Review, 3)
		for r := range reviews {
			verdict := "accepted"
			if r < 2 {
				verdict = "changes_requested"
			}
			reviews[r] = Review{
				At:      created.Add(time.Duration(r+1) * 10 * time.Minute),
				Verdict: verdict,
				By:      "synthetic-reviewer",
				Note:    "Synthetic review round",
			}
		}
		f.Supervision = &Supervision{
			Supervisor: conversation,
			State:      reviewAccepted,
			Reviews:    reviews,
			UpdatedAt:  updated,
		}
		list[i] = f
	}
	return list
}

func TestHotPathScaleSmoke(t *testing.T) {
	n := 64
	if testing.Short() {
		n = 16
	}
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	list := hotPathTodoFacts(n, now)
	views, waits := ViewsAndWaits(list, now)
	counts := Counts(list, views)
	if len(views) != n || len(waits) != n {
		t.Fatalf("projected %d views and %d waits for %d rows", len(views), len(waits), n)
	}
	if counts.Open == 0 || counts.Sections.Done == 0 {
		t.Fatalf("mixed fixture counts = %+v, want open and done rows", counts)
	}
}

func BenchmarkHotPathScaleViews(b *testing.B) {
	n := hotPathBenchmarkSize(b, "PERSONA_TODO_BENCH_ITEMS", 10000, 256)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	list := hotPathTodoFacts(n, now)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		views, waits := ViewsAndWaits(list, now)
		counts := Counts(list, views)
		if len(views) != n || len(waits) != n || counts.Open == 0 {
			b.Fatalf("projection returned %d views, %d waits, open=%d", len(views), len(waits), counts.Open)
		}
	}
}

func BenchmarkSparseReadRows(b *testing.B) {
	now := time.Unix(1700000000, 0).UTC()
	list := make([]Facts, 10000)
	for i := range list {
		list[i] = Facts{ID: strconv.Itoa(i), Title: "demo", CreatedAt: now, UpdatedAt: now}
	}
	visit := func(int, assistantwire.TodoSummary, *assistantwire.TodoWait, string, assistantwire.TodoBlockerID) {}
	run := func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			VisitReadRows(list, now, false, visit, visit)
		}
	}
	b.Run("flat", run)
	list[1].PartOf = list[0].ID
	b.Run("one-child", run)
}
