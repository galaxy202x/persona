package roundbind

import (
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/db"
)

// A verdict stands while nothing happened to its task since: any one thing that did overtakes it, and what came before it,
// or with it, does not.
func TestVerdictOvertakenByWhatCameSince(t *testing.T) {
	judged := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	rapid.Check(t, func(t *rapid.T) {
		at := func(label string, min, max int) []time.Time {
			var out []time.Time
			for _, s := range rapid.SliceOfN(rapid.IntRange(min, max), 0, 4).Draw(t, label) {
				out = append(out, judged.Add(time.Duration(s)*time.Millisecond))
			}
			return out
		}
		earlier := at("earlier", -5000, 0)
		run := &db.TodoRun{ReopenEpoch: rapid.Int64Range(0, 3).Draw(t, "reopen"), RunEpoch: rapid.Int64Range(0, 3).Draw(t, "run")}
		if !rapid.Bool().Draw(t, "tracked") {
			run = nil
		}
		same := run
		if run != nil {
			copied := *run
			same = &copied
		}
		if VerdictOvertaken(judged, true, true, true, run, same, earlier...) {
			t.Fatal("overtaken, though nothing happened since")
		}
		open, sameWork, sameVerdict, now, newer := true, true, true, same, earlier
		switch what := rapid.SampledFrom([]string{"closed", "new work", "another verdict", "another run", "run gone", "something later"}).Draw(t, "what"); what {
		case "closed":
			open = false
		case "new work":
			sameWork = false
		case "another verdict":
			sameVerdict = false
		case "another run", "run gone":
			if run == nil {
				t.Skip("no run to change")
			}
			if now = nil; what == "another run" {
				now = &db.TodoRun{ReopenEpoch: run.ReopenEpoch, RunEpoch: run.RunEpoch + 1}
			}
		case "something later":
			newer = append(append([]time.Time{}, earlier...), judged.Add(time.Duration(rapid.IntRange(1, 5000).Draw(t, "later"))*time.Millisecond))
		}
		if !VerdictOvertaken(judged, open, sameWork, sameVerdict, run, now, newer...) {
			t.Fatal("still stands")
		}
	})
}
