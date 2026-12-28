package rules

import (
	"encoding/json"
	"errors"
	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"math"
	"reflect"
	"strings"
	"testing"
)

func supplyFixture() (*model.Home, SupplyRequest) {
	h := pantry()
	h.Items[0].Qty = 2
	h.Items[0].Counted = planDay.Add(-1)
	h.Items[0].Daily = .3
	h.Meals = append(h.Meals, model.Meal{ID: "m2", RecipeID: "bowl", Slot: model.Slots[1], Status: model.MealPlan, Date: planDay.Add(3)})
	h.Buys = []model.Buy{
		{ID: "pending", Status: model.BuyTodo, ItemID: "grain", Amount: .25, Unit: "kg", Note: "private purchase"},
	}
	q := SupplyRequest{Days: 5, ShopOn: planDay.Add(2), Items: []SupplyItem{
		{ID: "grain", Unit: "kg", Pack: .4, Reserve: .5}, {ID: "milk", Unit: "L", Pack: 1},
	}}
	return h, q
}

func mustSupply(t *testing.T, h *model.Home, req SupplyRequest) SupplyPlan {
	t.Helper()
	p, err := PlanSupply(h, planDay, req)
	if err != nil || len(p.Revision) != 64 || len(p.Items) != len(req.Items) {
		t.Fatal(p, err)
	}
	return p
}

func TestSupplyWithdrawsDailyOnlyOnceAndRoundsOnlyOutstandingDemand(t *testing.T) {
	h, q := supplyFixture()
	before, _ := json.Marshal(h)
	plan := mustSupply(t, h, q)
	grain, milk := plan.Items[0], plan.Items[1]
	if plan.Through != "2028-03-03" || plan.ShopOn != "2028-03-01" || plan.Meals != 2 || plan.Addable != 2 ||
		plan.BeforeTrip != 0 || !plan.Complete || !grain.CanAdd || !milk.CanAdd {
		t.Fatal(plan)
	}
	if grain.Opening != 1700 || grain.DailyUse != 1200 || grain.MealUse != 800 || grain.FromStock != 1700 ||
		grain.AfterShort != 300 || grain.FirstGap != planDay.Add(4) || grain.Reserve != 500 ||
		grain.Pending != 250 || grain.Proposal == nil || grain.Proposal.Ungrouped != 550 || grain.Proposal.Packs != 2 ||
		grain.Proposal.Add != 800 || grain.Proposal.Surplus != 250 || grain.Proposal.Closing != 750 {
		t.Fatal(grain)
	}
	if len(grain.Dates) != 5 || grain.Dates[0].Daily != 0 || grain.Dates[0].Meals != 400 ||
		grain.Dates[1].Daily != 300 || grain.Dates[3].Meals != 400 || grain.Dates[4].Short != 300 {
		t.Fatal(grain.Dates)
	}
	if milk.Expired != 1500 || milk.Dates[1].Expired != 0 || milk.Dates[2].Expired != 1500 ||
		milk.Proposal.Add != 1000 || milk.Proposal.Closing != 500 || milk.FirstGap != planDay.Add(3) {
		t.Fatal(milk)
	}
	after, _ := json.Marshal(h)
	data, _ := json.Marshal(plan)
	if string(after) != string(before) || strings.Contains(string(data), "private purchase") {
		t.Fatal("mutated the household or disclosed a note")
	}
}

func TestFutureShoppingCannotReplenishAnEarlierMeal(t *testing.T) {
	h, q := supplyFixture()
	h.Items[0].Qty = .1
	h.Items[0].Counted = planDay
	h.Items[0].Daily = .1
	q.Items[0].Pack = 0
	q.Items[0].Reserve = 0
	p := mustSupply(t, h, q)
	grain := p.Items[0]
	// Today needs .4 and has .1. Tomorrow needs .1. The last three
	// days need .3 routine and .4 planned, with .25 already pending.
	if p.BeforeTrip != 1 || grain.FirstGap != planDay || grain.BeforeShort != 400 ||
		grain.AfterShort != 700 || grain.Proposal.Add != 450 || grain.Proposal.Closing != 0 ||
		grain.Proposal.Packs != 0 || grain.Dates[1].Remaining != 0 {
		t.Fatal(grain)
	}
	q.ShopOn = planDay
	now := mustSupply(t, h, q)
	if now.BeforeTrip != 0 || now.Items[0].AfterShort != 1100 || now.Items[0].Proposal.Add != 850 ||
		now.Revision == p.Revision {
		t.Fatal(now)
	}
}

func TestSupplyPendingCoversOnlyFutureDemandAndReserve(t *testing.T) {
	h, q := supplyFixture()
	h.Buys[0].Amount = .8
	row := mustSupply(t, h, q).Items[0]
	if row.CanAdd || row.Proposal.Add != 0 || row.Proposal.Closing != 500 || row.AfterShort != 300 {
		t.Fatal(row)
	}
	h.Buys[0].Amount = 1.2
	row = mustSupply(t, h, q).Items[0]
	if row.Proposal.Add != 0 || row.Proposal.Closing != 900 || row.Proposal.Surplus != 0 {
		t.Fatal(row)
	}
	// A single day starts at today's estimated amount, without another
	// routine charge. Only reserve above what is left is needed.
	q.Days, q.ShopOn = 1, planDay
	h.Buys = nil
	q.Items[0].Reserve = 1.401
	row = mustSupply(t, h, q).Items[0]
	if row.DailyUse != 0 || row.Remaining != 1300 || row.Proposal.ReserveGap != 101 ||
		row.Proposal.Add != 400 || row.Proposal.Surplus != 299 || row.Proposal.Closing != 1700 {
		t.Fatal(row)
	}
}

func TestSupplyExpiryUsesOriginalStockThroughItsLastDate(t *testing.T) {
	h, q := supplyFixture()
	q.ShopOn = planDay
	h.Items[1].Expires = planDay
	p := mustSupply(t, h, q)
	r := p.Items[1]
	if r.Dates[0].Expired != 0 || r.Dates[1].Expired != 1500 || r.FromStock != 500 || r.Proposal.Add != 1000 ||
		r.Proposal.Closing != 500 {
		t.Fatal(r)
	}
	h.Items[1].Expires = planDay.Add(-1)
	r = mustSupply(t, h, q).Items[1]
	if r.Dates[0].Expired != 2000 || r.AfterShort != 1000 || r.Proposal.Add != 1000 || r.Proposal.Closing != 0 {
		t.Fatal(r)
	}
}

func TestSupplyReportsMissingAmountsAndUncertainMeals(t *testing.T) {
	h, q := supplyFixture()
	h.Amounts = h.Amounts[1:]
	p := mustSupply(t, h, q)
	if p.Complete || p.Items[0].Issue != MissingAmount || p.Items[0].SupplyProjection != nil ||
		p.Items[1].Issue != "" || !p.Items[1].CanAdd || p.Addable != 1 {
		t.Fatal(p)
	}
	if _, err := p.Selected(p.Revision, []string{"milk"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Selected(p.Revision, []string{"grain", "milk"}); !errors.Is(err, model.ErrConflict) {
		t.Fatal(err)
	}
	h.Meals = append(h.Meals, model.Meal{ID: "other", RecipeID: "missing", Date: planDay, Status: model.MealPlan})
	p = mustSupply(t, h, q)
	if p.UnknownMeals != 1 || p.Complete || p.Addable != 0 || p.Items[1].Issue != "unknown_meal_demand" {
		t.Fatal(p)
	}
	h.Meals[2].Date = ""
	p = mustSupply(t, h, q)
	if p.Unscheduled != 1 || p.UnknownMeals != 0 || p.Addable != 0 {
		t.Fatal(p)
	}
	h.Meals[2].Date = planDay.Add(q.Days)
	p = mustSupply(t, h, q)
	if p.UnknownMeals != 0 || p.Addable != 1 {
		t.Fatal(p)
	}
}

func TestSupplyHandlesUnmeasuredStockAndMismatchedUnits(t *testing.T) {
	for _, tc := range []struct {
		change func(*model.Home)
		want   MeasureIssue
	}{
		{func(h *model.Home) { h.Items[0].HasQty = false }, UnknownStock},
		{func(h *model.Home) { h.Items[0].Unit = "g" }, UnitChanged},
		{func(h *model.Home) { h.Items[0].Counted = planDay.Add(1) }, InvalidStock},
		{func(h *model.Home) { h.Items[0].Daily = .00001 }, InvalidStock},
		{func(h *model.Home) { h.Items[0].Expires = "not-a-date" }, InvalidStock},
		{func(h *model.Home) { h.Buys[0].Amount = 0 }, UnknownPurchase},
		{func(h *model.Home) { h.Buys[0].Unit = "g" }, UnknownPurchase},
		{func(h *model.Home) { h.Buys[0].Amount = math.NaN() }, UnknownPurchase},
	} {
		h, q := supplyFixture()
		tc.change(h)
		p := mustSupply(t, h, q)
		if p.Complete || p.Items[0].Issue != tc.want || p.Items[0].Proposal != nil || p.Items[0].CanAdd {
			t.Fatal(tc.want, p)
		}
	}
	h, q := supplyFixture()
	h.Items[0].Daily = 1000000
	if row := mustSupply(t, h, q).Items[0]; row.Issue != InvalidAmount || row.Proposal != nil {
		t.Fatal(row)
	}
}

func TestSupplyRevisionTracksPendingIdentityAndIgnoresUnrelatedNotes(t *testing.T) {
	h, q := supplyFixture()
	h.Buys = append(h.Buys, model.Buy{ID: "extra", Status: model.BuyTodo, ItemID: "grain", Amount: .125, Unit: "kg"})
	p := mustSupply(t, h, q)
	h.Items[0].Note = "private change"
	h.Buys[0], h.Buys[1] = h.Buys[1], h.Buys[0]
	if updated := mustSupply(t, h, q); !reflect.DeepEqual(updated, p) {
		t.Fatal("incidental order or note invalidated a plan")
	}
	h.Buys[0].ID = "replacement"
	if updated := mustSupply(t, h, q); updated.Revision == p.Revision {
		t.Fatal("ignored replacement line")
	}
	for _, ids := range [][]string{nil, {"grain", "grain"}, {"other"}, {"grain", "missing"}} {
		if q.ValidateSelection(ids) == nil {
			t.Fatal(ids)
		}
	}
	if _, err := p.Selected("stale", []string{"grain"}); !errors.Is(err, model.ErrConflict) {
		t.Fatal(err)
	}
}

func TestSupplyFixedPointConservationAcrossSmallScenarios(t *testing.T) {
	for day := 0; day < 4; day++ {
		for expiry := -1; expiry < 5; expiry++ {
			for _, pack := range []float64{0, .001, .1, .375} {
				h, q := supplyFixture()
				h.Items[0].Expires = planDay.Add(expiry)
				q.Items[0].Pack = pack
				q.ShopOn = planDay.Add(day)
				row := mustSupply(t, h, q).Items[0]
				buy := row.Proposal
				if row.DailyUse+row.MealUse != row.FromStock+row.BeforeShort+row.AfterShort ||
					row.Opening != row.FromStock+row.Expired+row.Remaining ||
					buy.Closing != row.Remaining+row.Pending+buy.Add-row.AfterShort || buy.Closing < row.Reserve ||
					buy.Surplus != buy.Add-buy.Ungrouped || row.Pack > 0 && (buy.Add%row.Pack != 0 || buy.Surplus >= row.Pack) {
					t.Fatal(day, expiry, pack, row, buy)
				}
			}
		}
	}
}
