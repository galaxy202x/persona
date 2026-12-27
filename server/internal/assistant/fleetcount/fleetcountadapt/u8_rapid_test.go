package fleetcountadapt_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetcount"
	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcountadapt"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection/needsyoutest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	outcomepkg "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestU8RapidCountsViewUnknownNotZero checks Fleet.View over randomized counts: an absent to-dos count stays
// unknown (omitted) while a supplied one is written with its total, and agents_needs_you stays available.
func TestU8RapidCountsViewUnknownNotZero(t *testing.T) {
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 4).Draw(rt, "agents")
		if n == 0 {
			genHits["agents:none"]++
		} else {
			genHits["agents:some"]++
		}
		at := time.Now().UTC().Truncate(time.Second)
		var fleet fleetcountadapt.Fleet
		for i := range n {
			sess := proto.Session{MachineID: "mac", SessionID: "s" + string(rune('a'+i)), State: proto.StateNeedsYou, StateSince: at, UpdatedAt: at}
			if _, failed := outcomepkg.Unpack(fleet.Agent("Mac", &sess, false)); failed != nil {
				rt.Fatal(fleetcountadapt.Log(failed))
			}
			ix := proto.Interaction{ID: "ix" + string(rune('a'+i)), MachineID: "mac", SessionID: sess.SessionID, Kind: proto.IxPermission, CreatedAt: at}
			if _, failed := outcomepkg.Unpack(fleet.Card(&ix, false)); failed != nil {
				rt.Fatal(fleetcountadapt.Log(failed))
			}
		}
		tally := fleetcount.AgentsNeedsYou(fleetcount.SurfaceBadge(), fleet.Agents(), fleet.Cards())
		unknown := fleet.View(tally, opt.None[assistantwire.TodoCounts]())
		if unknown.Counts.AgentsNeedsYou == nil || unknown.Counts.AgentsNeedsYou.N != n {
			rt.Fatalf("agents_needs_you = %+v, want n=%d", unknown.Counts.AgentsNeedsYou, n)
		}
		if unknown.Counts.TodosNeedsYou != nil || unknown.Totals.TodosNeedsYou != nil {
			rt.Fatalf("unknown todos_needs_you collapsed to a value: %+v", unknown.Counts.TodosNeedsYou)
		}
		raw, _ := json.Marshal(unknown)
		if json.Valid(raw) && containsSub(string(raw), "todos_needs_you") {
			rt.Fatalf("unknown todos_needs_you present in JSON: %s", raw)
		}
		genHits["unknown:absent"]++
		knownNeedsYou := rapid.IntRange(0, 4).Draw(rt, "todos")
		if knownNeedsYou == 0 {
			genHits["todos:none"]++
		} else {
			genHits["todos:some"]++
		}
		known := fleet.View(tally, opt.Some(assistantwire.TodoCounts{NeedsYou: knownNeedsYou}))
		if known.Counts.TodosNeedsYou == nil || known.Counts.TodosNeedsYou.N != knownNeedsYou ||
			known.Totals.TodosNeedsYou == nil || *known.Totals.TodosNeedsYou != knownNeedsYou {
			rt.Fatalf("todos_needs_you = %+v totals=%+v, want n=%d", known.Counts.TodosNeedsYou, known.Totals, knownNeedsYou)
		}
		genHits["known:present"]++
	})
	needsyoutest.RequireBranchHits(t, genHits, []string{
		"agents:none", "agents:some",
		"todos:none", "todos:some",
		"unknown:absent", "known:present",
	})
}

func containsSub(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
