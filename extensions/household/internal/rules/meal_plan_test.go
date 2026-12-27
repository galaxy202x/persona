package rules

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

const planDay model.Day = "2028-02-28"

func pantry() *model.Home {
	return &model.Home{
		Items: []model.Item{{ID: "grain", Title: "Grain", Unit: "kg", HasQty: true, Qty: 1, Counted: planDay},
			{ID: "milk", Title: "Milk", Unit: "L", HasQty: true, Qty: 2, Counted: planDay, Expires: planDay.Add(1)}},
		Recipes: []model.Recipe{{ID: "bowl", Title: "Bowl", Needs: []string{"grain", "milk"}}},
		Amounts: []model.RecipeAmount{
			{ID: "mg", RecipeID: "bowl", ItemID: "grain", Unit: "kg", Amount: 0.4},
			{ID: "mm", RecipeID: "bowl", ItemID: "milk", Unit: "L", Amount: 0.5},
		},
		Meals: []model.Meal{{ID: "m1", Title: "First", RecipeID: "bowl", Slot: model.Slots[0], Status: model.MealPlan, Date: planDay}},
	}
}

func mustPlan(t *testing.T, h *model.Home, window MealWindow) MealPlan {
	t.Helper()
	p, err := Forecast(h, planDay, window)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Revision) != 64 {
		t.Fatal("missing revision")
	}
	return p
}

func TestMeasuredRecipesRequireAllUnitsAndExactItemLinks(t *testing.T) {
	h := pantry()
	sheet, err := Measurements(h, "bowl")
	if err != nil || !sheet.Complete || sheet.Ingredients[0].Amount != 400 {
		t.Fatal(sheet, err)
	}
	inputs := []PortionInput{{"milk", "L", 0.1}, {"grain", "kg", 0.015}}
	got, err := sheet.Replace(sheet.Revision, inputs)
	if err != nil || got[0].Amount != 15 || got[1].Amount != 100 || sheet.Ingredients[0].Amount != 400 {
		t.Fatal(got, err)
	}
	for _, bad := range [][]PortionInput{nil, inputs[:1], {inputs[0], inputs[0]}, {inputs[0], {"missing", "kg", 1}}, {inputs[0], {"grain", "g", 30}}} {
		if _, err := sheet.Replace(sheet.Revision, bad); !errors.Is(err, model.ErrInvalidParams) {
			t.Fatal("accepted invalid replacement", bad)
		}
	}
	if _, err := sheet.Replace("previous", inputs); !errors.Is(err, model.ErrConflict) {
		t.Fatal(err)
	}
	for _, n := range []float64{-1, 0, .0001, 1.1119, math.NaN(), math.Inf(1), 1_000_001} {
		inputs[0].Amount = n
		if _, err := sheet.Replace(sheet.Revision, inputs); err == nil {
			t.Fatalf("accepted %v", n)
		}
	}
	if _, err := Measurements(h, "gone"); !errors.Is(err, model.ErrNotFound) {
		t.Fatal(err)
	}
	h.Amounts[0].Unit = "g"
	changed, _ := Measurements(h, "bowl")
	if changed.Revision == sheet.Revision || changed.Ingredients[0].Issue != UnitChanged || changed.Complete {
		t.Fatal(changed)
	}
	h.Amounts = nil
	old, _ := Measurements(h, "bowl")
	if old.Complete || old.Ingredients[1].Issue != MissingAmount {
		t.Fatal(old)
	}
}

func TestForecastUsesWholeDaysAndNeverCountsAPurchaseAsStock(t *testing.T) {
	h := pantry()
	h.Items[0].Daily = 0.1
	h.Buys = []model.Buy{
		{ItemID: "grain", Unit: "kg", Amount: .1, Status: model.BuyTodo},
		{ItemID: "grain", Unit: "kg", Amount: .125, Status: model.BuyTodo},
		{ItemID: "grain", Unit: "kg", Amount: 20, Status: model.BuyDone},
		{ItemID: "milk", Unit: "L", Amount: 5, Status: model.BuySkip},
	}
	for i := 1; i <= 3; i++ {
		meal := h.Meals[0]
		meal.ID = fmt.Sprintf("m%d", i+1)
		meal.Date = planDay.Add(i)
		h.Meals = append(h.Meals, meal)
	}
	h.Meals = append(h.Meals, model.Meal{ID: "undated", Status: model.MealPlan}, model.Meal{ID: "done", Date: planDay, Status: model.MealDone})
	slices.Reverse(h.Meals)
	p := mustPlan(t, h, MealWindow{Days: 3})
	if p.Through != "2028-03-01" || len(p.Meals) != 3 || p.Meals[0].ID != "m1" || p.Meals[2].ID != "m3" || p.Unscheduled != 1 || !p.Complete || !p.CanShop || p.CanCook {
		t.Fatal(p)
	}
	grain, milk := p.Groceries[0], p.Groceries[1]
	if grain.Required != 1200 || grain.FromStock != 800 || grain.Shortage != 400 || *grain.Pending != 225 || *grain.Add != 175 || grain.FirstNeeded != p.Through {
		t.Fatal(grain)
	}
	if milk.Required != 1500 || milk.FromStock != 1000 || *milk.Add != 500 || milk.FirstNeeded != p.Through {
		t.Fatal(milk)
	}
	if p.Meals[1].Ingredients[1].Expired || !p.Meals[2].Ingredients[1].Expired || p.Meals[2].Covered {
		t.Fatal(p.Meals)
	}
	if p.Meals[2].Ingredients[0].Allocation.Available != 0 {
		t.Fatal("pending purchase appeared in stock")
	}
	raw, err := json.Marshal(p)
	if err != nil || !strings.Contains(string(raw), `"add":0.175`) {
		t.Fatal(err, string(raw))
	}
	again := mustPlan(t, h, MealWindow{Days: 3})
	if !reflect.DeepEqual(p, again) {
		t.Fatal("unstable preview")
	}
	h.Items[0].Note = "unrelated"
	if again.Revision != mustPlan(t, h, MealWindow{Days: 3}).Revision {
		t.Fatal("unrelated note invalidated the plan")
	}
	h.Buys[0].Amount++
	if again.Revision == mustPlan(t, h, MealWindow{Days: 3}).Revision {
		t.Fatal("pending quantity did not invalidate plan")
	}
}

func TestForecastRejectsUnmeasuredOrStaleIngredients(t *testing.T) {
	for _, tc := range []struct {
		issue MeasureIssue
		edit  func(*model.Home)
	}{
		{UnknownStock, func(h *model.Home) { h.Items[0].HasQty = false }},
		{InvalidStock, func(h *model.Home) { h.Items[0].Qty = -1 }},
		{InvalidStock, func(h *model.Home) { h.Items[0].Counted = planDay.Add(1) }},
		{InvalidStock, func(h *model.Home) { h.Items[0].Daily = .0001 }},
		{UnitChanged, func(h *model.Home) { h.Items[0].Unit = "g" }},
		{MissingUnit, func(h *model.Home) { h.Items[0].Unit = "" }},
		{MissingItem, func(h *model.Home) { h.Items = h.Items[1:] }},
		{MissingAmount, func(h *model.Home) { h.Amounts = h.Amounts[1:] }},
		{RepeatedAmount, func(h *model.Home) { h.Amounts = append(h.Amounts, h.Amounts[0]) }},
		{InvalidAmount, func(h *model.Home) { h.Amounts[0].Amount = .0002 }},
	} {
		h := pantry()
		tc.edit(h)
		p := mustPlan(t, h, MealWindow{MealID: "m1"})
		row := p.Meals[0].Ingredients[0]
		if row.Issue != tc.issue || row.Allocation != nil || p.Complete || p.CanShop || p.CanCook {
			t.Fatal(tc.issue, p)
		}
	}
	h := pantry()
	h.Recipes[0].Needs = []string{"grain"}
	p := mustPlan(t, h, MealWindow{MealID: "m1"})
	if p.CanCook || p.Meals[0].Issue != ChangedIngredients {
		t.Fatal(p)
	}
	h.Recipes = nil
	p = mustPlan(t, h, MealWindow{Days: 1})
	if p.Meals[0].Issue != MissingRecipe || p.CanShop || p.Complete {
		t.Fatal(p)
	}
}

func TestForecastKeepsCookingAndShoppingIndependent(t *testing.T) {
	h := pantry()
	h.Buys = []model.Buy{{ItemID: "grain", Unit: "lb", Amount: 1, Status: model.BuyTodo}}
	p := mustPlan(t, h, MealWindow{MealID: "m1"})
	if !p.CanCook || p.CanShop || p.Complete || p.Groceries[0].Issue != UnknownPurchase || p.Groceries[0].Pending != nil {
		t.Fatal(p)
	}
	h.Items[0].Qty = .3
	if mustPlan(t, h, MealWindow{MealID: "m1"}).CanCook || mustPlan(t, h, MealWindow{Days: 1}).CanShop {
		t.Fatal("ambiguous or short stock enabled a write")
	}
	h.Buys[0].Unit = "kg"
	p = mustPlan(t, h, MealWindow{Days: 1})
	if p.CanShop || p.CanCook || !p.Complete || p.Meals[0].Covered || *p.Groceries[0].Add != 0 {
		t.Fatal(p)
	}
	for _, w := range []MealWindow{{}, {Days: -1}, {Days: 15}, {Days: 1, MealID: "m1"}, {MealID: "missing"}} {
		if _, err := Forecast(h, planDay, w); err == nil {
			t.Fatal(w)
		}
	}
	h.Meals[0].Date = planDay.Add(1)
	if _, err := Forecast(h, planDay, MealWindow{MealID: "m1"}); !errors.Is(err, model.ErrConflict) {
		t.Fatal(err)
	}
}

func TestForecastOrderAndFixedPointConservation(t *testing.T) {
	random := rand.New(rand.NewPCG(42513, 2028))
	var expired, empty, covered, short, alreadyPending bool
	for round := 0; round < 240; round++ {
		stock, need, pending := random.IntN(11), random.IntN(5)+1, random.IntN(6)
		last := random.IntN(6)
		h := pantry()
		h.Items = h.Items[:1]
		h.Recipes[0].Needs = []string{"grain"}
		h.Amounts = h.Amounts[:1]
		h.Amounts[0].Amount = float64(need) / 10
		h.Items[0].Qty = float64(stock) / 10
		h.Items[0].Expires = planDay.Add(last)
		if pending != 0 {
			h.Buys = []model.Buy{{ItemID: "grain", Status: model.BuyTodo, Unit: "kg", Amount: float64(pending) / 10}}
		}
		h.Meals = nil
		count := 1 + random.IntN(12)
		// The population is already in expected calendar and meal order.
		var order []string
		var used, missing int
		for i := range count {
			day := i / 2
			id := fmt.Sprintf("meal-%02d", count-i)
			h.Meals = append(h.Meals, model.Meal{ID: id, RecipeID: "bowl", Date: planDay.Add(day), Slot: model.Slots[i%2], Status: model.MealPlan})
			order = append(order, id)
			take := 0
			if day <= last {
				take = min(stock-used, need)
			} else {
				expired = true
			}
			used += take
			missing += need - take
		}
		random.Shuffle(count, func(i, j int) { h.Meals[i], h.Meals[j] = h.Meals[j], h.Meals[i] })
		p := mustPlan(t, h, MealWindow{Days: 6})
		for i, m := range p.Meals {
			line := m.Ingredients[0].Allocation
			if m.ID != order[i] || line.FromStock+line.Shortage != Quantity(100*need) || line.Remaining != line.Available-line.FromStock || line.Remaining < 0 {
				t.Fatal(round, m)
			}
		}
		g := p.Groceries[0]
		if len(p.Meals) != count || int(g.FromStock) != used*100 || int(g.Shortage) != missing*100 || int(*g.Add) != max(0, missing-pending)*100 ||
			p.CanShop != (missing > pending) || g.Required != g.Shortage+g.FromStock {
			t.Fatal(round, p)
		}
		empty = empty || stock == 0
		covered = covered || missing == 0
		short = short || missing > pending
		alreadyPending = alreadyPending || missing > 0 && missing <= pending
	}
	if !expired || !empty || !covered || !short || !alreadyPending {
		t.Fatal("incomplete generated coverage")
	}
}
