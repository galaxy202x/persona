package rules

import (
	"math"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

func TestRosterHandlesNonFinitePeriodWithoutLooping(t *testing.T) {
	for _, every := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		h := &model.Home{Chores: []model.Chore{{
			ID: "c1", Title: "拖地", Next: planDay, Every: every, Minutes: 20,
		}}}
		roster, err := PlanRoster(h, planDay, RosterRequest{
			Days: 3, People: []Participant{{Name: "A", Daily: 60}},
		})
		if err != nil {
			t.Fatalf("every=%v: %v", every, err)
		}
		if len(roster.Chores) != 1 || len(roster.Chores[0].Dates) != 1 || roster.Occurrences != 1 {
			t.Fatalf("every=%v: roster %+v", every, roster)
		}
		if roster.Chores[0].Proposed != "A" || roster.Proposed != 1 {
			t.Fatalf("every=%v: assignment %+v", every, roster)
		}
	}
}
