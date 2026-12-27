package livesnapshot

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"pgregory.net/rapid"
)

func TestAskRotationKeepsAFirstTurnForEveryWaitingQuestion(t *testing.T) {
	rapid.Check(t, func(r *rapid.T) {
		size := rapid.IntRange(1, 24).Draw(r, "waiting")
		limit := rapid.IntRange(1, 10).Draw(r, "window")
		slots := min(limit, prompts.AskRecheckSlots)
		period := (size + slots - 1) / slots
		var rotation AskRotation
		rows := []prompts.SnapshotAsked{{TodoID: "foreign", Asker: "other", AskerMachine: "m", NeedsRecheck: true}}
		waiting := make(map[string]bool, size)
		add := func(id string) {
			rows = append(rows, prompts.SnapshotAsked{TodoID: id, Asker: "s", AskerMachine: "m", At: time.Unix(int64(rapid.IntRange(0, 10).Draw(r, "age")), 0), NeedsRecheck: true})
		}
		for i := range size {
			id := fmt.Sprintf("original-%d", i)
			waiting[id] = true
			add(id)
		}
		for turn := range period {
			if turn > 0 {
				for i := range rapid.IntRange(0, 6).Draw(r, "arrivals") {
					add(fmt.Sprintf("new-%d-%d", turn, i))
				}
			}
			rotation.Retain(rows)
			snap := prompts.Snapshot{Asked: rapid.Permutation(rows).Draw(r, "order")}
			if rapid.Bool().Draw(r, "read-only") {
				outward := snap
				rotation.Select(&outward, "m", "s", limit, true)
				if len(outward.AskChecks()) != 0 {
					r.Fatal("outward viewer received a check instruction")
				}
			}
			rotation.Select(&snap, "m", "s", limit, false)
			checks := snap.AskChecks()
			if len(snap.Asked) > limit || snap.AskedTotal != len(rows) || len(checks) != min(slots, len(rows)-1) {
				r.Fatalf("window %d/%d: %v", len(snap.Asked), len(rows), checks)
			}
			seen := map[string]bool{}
			for _, id := range checks {
				if seen[id] || id == "foreign" {
					r.Fatalf("duplicate or foreign check: %v", checks)
				}
				seen[id] = true
				delete(waiting, id)
			}
		}
		if len(waiting) != 0 {
			r.Fatalf("starved original questions: %v", waiting)
		}
		keep := rapid.IntRange(0, len(rows)).Draw(r, "retained")
		rotation.Retain(rows[:keep])
		live := AskedIDs(rows[:keep])
		for id := range rotation.offered {
			if !live[id] {
				r.Fatalf("removed question %s kept a slot", id)
			}
		}
	})
}
