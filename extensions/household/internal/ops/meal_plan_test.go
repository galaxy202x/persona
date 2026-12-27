package ops

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

type cookingFixture struct {
	b                         *kernel.Base
	grain, milk, recipe, meal string
}

func cookingHome(t *testing.T) cookingFixture {
	t.Helper()
	b := newBase()
	grain := create(t, b, model.TItem, "Grain", map[string]any{"qty": .3, "unit": "kg", "note": "private shelf"})
	milk := create(t, b, model.TItem, "Milk", map[string]any{"qty": .5, "unit": "L"})
	recipe := create(t, b, model.TRecipe, "Bowl", map[string]any{"needs": []string{grain.ID, milk.ID}})
	meal := create(t, b, model.TMeal, "Breakfast", map[string]any{"recipe": []string{recipe.ID}, "date": string(today), "slot": model.Slots[0]})
	return cookingFixture{b, grain.ID, milk.ID, recipe.ID, meal.ID}
}

func (f cookingFixture) amounts(t *testing.T, grain, milk float64) rules.RecipeSheet {
	t.Helper()
	sheet, err := rules.Measurements(homeOf(t, f.b), f.recipe)
	if err != nil {
		t.Fatal(err)
	}
	out, err := SetAmounts(f.b, f.recipe, sheet.Revision, []rules.PortionInput{
		{ItemID: f.grain, Unit: "kg", Amount: grain}, {ItemID: f.milk, Unit: "L", Amount: milk},
	}, now, shanghai)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Complete || out.Revision == sheet.Revision {
		t.Fatal(out)
	}
	return out
}

func (f cookingFixture) plan(t *testing.T, meal string) rules.MealPlan {
	t.Helper()
	w := rules.MealWindow{MealID: meal}
	if meal == "" {
		w.Days = 5
	}
	plan, err := rules.Forecast(homeOf(t, f.b), today, w)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestRecipeAmountsSurviveReopenAndRequireACompleteFreshReplacement(t *testing.T) {
	f := cookingHome(t)
	before, err := rules.Measurements(homeOf(t, f.b), f.recipe)
	if err != nil || before.Complete {
		t.Fatal(before, err)
	}
	measured := f.amounts(t, .2, .4)
	original := snapshot(t, f.b)
	if _, err := SetAmounts(f.b, f.recipe, before.Revision, nil, now, shanghai); !errors.Is(err, model.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := SetAmounts(f.b, f.recipe, measured.Revision, []rules.PortionInput{{ItemID: f.grain, Unit: "kg", Amount: .1}}, now, shanghai); !errors.Is(err, model.ErrInvalidParams) {
		t.Fatal(err)
	}
	saved := homeOf(t, f.b).Amounts
	if len(saved) != 2 {
		t.Fatal(saved)
	}
	for _, input := range []kernel.EntityInput{
		{ID: saved[0].ID, Values: map[string]any{"amount": 1.0}},
		{Type: model.TRecipeAmount, Title: strPtr("Unreviewed")},
	} {
		if _, err := Save(f.b, input, now, shanghai); !errors.Is(err, model.ErrInvalidParams) {
			t.Fatal(err)
		}
	}
	if err := Remove(f.b, saved[0].ID, now); !errors.Is(err, model.ErrInvalidParams) {
		t.Fatal(err)
	}
	if snapshot(t, f.b) != original {
		t.Fatal("rejected changes altered the base")
	}
	var reopened kernel.Base
	if err := json.Unmarshal([]byte(original), &reopened); err != nil {
		t.Fatal(err)
	}
	// The storage decoder normalizes relation arrays through Base.Check.
	if err := reopened.Check(); err != nil {
		t.Fatal(err)
	}
	if _, err := model.Ensure(&reopened, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err := rules.Measurements(homeOf(t, &reopened), f.recipe); err != nil || got.Revision != measured.Revision {
		t.Fatal(got, err)
	}
	f.amounts(t, .1, .25)
	rows := homeOf(t, f.b).Amounts
	if len(rows) != 2 || rows[0].Amount != .1 || rows[1].Amount != .25 {
		t.Fatal(rows)
	}
	if err := Remove(f.b, f.recipe, now); err != nil {
		t.Fatal(err)
	}
	if len(homeOf(t, f.b).Amounts) != 0 || len(homeOf(t, f.b).Items) != 2 {
		t.Fatal("measurement cleanup crossed its recipe")
	}
}

func TestPlannerAddsOnlyOutstandingAmountsAndCookingDeductsOnce(t *testing.T) {
	f := cookingHome(t)
	f.amounts(t, .5, .8)
	create(t, f.b, model.TBuy, "Pending", map[string]any{"amount": .1, "unit": "kg", "item": []string{f.grain}})
	initial := f.plan(t, "")
	if !initial.CanShop || f.plan(t, f.meal).CanCook {
		t.Fatal(initial)
	}
	if _, err := CookMeal(f.b, f.meal, f.plan(t, f.meal).Revision, now, shanghai); !errors.Is(err, model.ErrConflict) {
		t.Fatal(err)
	}
	list, err := ShopPlan(f.b, 5, initial.Revision, now, shanghai)
	if err != nil || len(list.Added) != 2 || list.Added[0].Amount != 100 || list.Added[1].Amount != 300 {
		t.Fatal(list, err)
	}
	h := homeOf(t, f.b)
	if len(h.Buys) != 3 || h.Buys[0].Title != "Pending" || h.Buys[0].Amount != .1 {
		t.Fatal(h.Buys)
	}
	for _, b := range h.Buys {
		if b.Note != "" || b.Status != model.BuyTodo {
			t.Fatal(b)
		}
	}
	if f.plan(t, "").CanShop || f.plan(t, f.meal).CanCook {
		t.Fatal("pending purchases do not supply food")
	}
	saved := snapshot(t, f.b)
	if _, err := ShopPlan(f.b, 5, initial.Revision, now, shanghai); !errors.Is(err, model.ErrConflict) || snapshot(t, f.b) != saved {
		t.Fatal("stale list duplicated a purchase", err)
	}
	for _, b := range h.Buys {
		if _, err := Purchase(f.b, b.ID, true, now, shanghai); err != nil {
			t.Fatal(err)
		}
	}
	selected := f.plan(t, f.meal)
	if !selected.CanCook {
		t.Fatal(selected)
	}
	receipt, err := CookMeal(f.b, f.meal, selected.Revision, now, shanghai)
	if err != nil || receipt.MealID != f.meal || len(receipt.Ingredients) != 2 {
		t.Fatal(receipt, err)
	}
	h = homeOf(t, f.b)
	if h.Meals[0].Status != model.MealDone {
		t.Fatal(h.Meals)
	}
	for _, item := range h.Items {
		if item.Qty != 0 || item.Counted != today {
			t.Fatal(item)
		}
	}
	after := snapshot(t, f.b)
	if _, err := CookMeal(f.b, f.meal, selected.Revision, now, shanghai); !errors.Is(err, model.ErrConflict) || snapshot(t, f.b) != after {
		t.Fatal("meal replay changed stock", err)
	}
}

func TestCookingRejectsStaleAndIncompletePreviewsAtomically(t *testing.T) {
	for _, mutate := range []func(cookingFixture){
		func(f cookingFixture) { f.amounts(t, .1, .1) },
		func(f cookingFixture) {
			mustSave(t, f.b, kernel.EntityInput{ID: f.milk, Values: map[string]any{"unit": "mL"}})
		},
		func(f cookingFixture) {
			mustSave(t, f.b, kernel.EntityInput{ID: f.milk, Values: map[string]any{"expires": string(today.Add(-1))}})
		},
		func(f cookingFixture) {
			mustSave(t, f.b, kernel.EntityInput{ID: f.milk, Values: map[string]any{"qty": .1}})
		},
		func(f cookingFixture) {
			if _, err := MealClose(f.b, f.meal, false, now, shanghai); err != nil {
				t.Fatal(err)
			}
		},
	} {
		f := cookingHome(t)
		f.amounts(t, .2, .5)
		selected := f.plan(t, f.meal)
		if !selected.CanCook {
			t.Fatal(selected)
		}
		mutate(f)
		afterChange := snapshot(t, f.b)
		if _, err := CookMeal(f.b, f.meal, selected.Revision, now, shanghai); !errors.Is(err, model.ErrConflict) {
			t.Fatal(err)
		}
		if afterChange != snapshot(t, f.b) {
			t.Fatal("failed cook changed another ingredient")
		}
	}
	f := cookingHome(t)
	f.amounts(t, .1, .4)
	selected := f.plan(t, f.meal)
	if _, err := CookMeal(f.b, f.meal, selected.Revision, now.AddDate(0, 0, 1), shanghai); !errors.Is(err, model.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := MealClose(f.b, f.meal, true, now, shanghai); err != nil {
		t.Fatal(err)
	}
	h := homeOf(t, f.b)
	if h.Items[0].Qty != .3 || h.Items[1].Qty != .5 {
		t.Fatal("status-only close consumed ingredients")
	}
}

// An integer model independent of the forecast tracks one pantry, six
// scheduled meals and the shopping list. Compare after every event,
// including denied, replayed and stale requests in the same history.
func TestShoppingAndCookingStateModel(t *testing.T) {
	witnessed := map[string]bool{}
	for seed := uint64(1); seed <= 8; seed++ {
		rng := rand.New(rand.NewPCG(42513, seed))
		f := cookingHome(t)
		f.amounts(t, .1, .1)
		planned := []string{f.meal}
		for i := 1; i < 6; i++ {
			meal := create(t, f.b, model.TMeal, fmt.Sprintf("Meal %d", i), map[string]any{"date": string(today), "recipe": []string{f.recipe}, "slot": model.Slots[i%len(model.Slots)]})
			planned = append(planned, meal.ID)
		}
		stock := map[string]int{f.grain: 3, f.milk: 5}
		pending := map[string]int{f.grain: 0, f.milk: 0}
		var priorShop, priorCook, priorMeal string
		for step := 0; step < 36; step++ {
			before := snapshot(t, f.b)
			var denied bool
			switch rng.IntN(7) {
			case 0, 1:
				plan := f.plan(t, "")
				need := 0
				for _, id := range []string{f.grain, f.milk} {
					need += max(0, len(planned)-stock[id]-pending[id])
				}
				got, err := ShopPlan(f.b, 5, plan.Revision, now, shanghai)
				if (err == nil) != (need > 0) {
					t.Fatal(seed, step, need, err)
				}
				if err != nil {
					denied = true
					witnessed["empty"] = true
					break
				}
				priorShop = plan.Revision
				witnessed["shop"] = true
				for _, add := range got.Added {
					n := max(0, len(planned)-stock[add.ItemID]-pending[add.ItemID])
					if n <= 0 || rules.Quantity(100*n) != add.Amount {
						t.Fatal(seed, step, add)
					}
					pending[add.ItemID] += n
				}
			case 2:
				for _, buy := range homeOf(t, f.b).Buys {
					if buy.Status != model.BuyTodo {
						continue
					}
					if _, err := Purchase(f.b, buy.ID, true, now, shanghai); err != nil {
						t.Fatal(err)
					}
					if pending[buy.ItemID] == 0 {
						t.Fatal("duplicate shopping row")
					}
					stock[buy.ItemID] += pending[buy.ItemID]
					pending[buy.ItemID] = 0
					witnessed["purchase"] = true
					break
				}
			case 3, 4:
				if len(planned) == 0 {
					continue
				}
				meal := planned[0]
				plan := f.plan(t, meal)
				ready := stock[f.grain] > 0 && stock[f.milk] > 0
				_, err := CookMeal(f.b, meal, plan.Revision, now, shanghai)
				if (err == nil) != ready {
					t.Fatal(seed, step, ready, err)
				}
				if err != nil {
					denied = true
					witnessed["short"] = true
					break
				}
				priorMeal, priorCook = meal, plan.Revision
				planned = planned[1:]
				stock[f.grain]--
				stock[f.milk]--
				witnessed["cook"] = true
			case 5:
				if priorShop == "" {
					continue
				}
				if _, err := ShopPlan(f.b, 5, priorShop, now, shanghai); err == nil {
					t.Fatal("duplicate purchase")
				}
				denied = true
				witnessed["shop retry"] = true
			case 6:
				if priorCook == "" {
					continue
				}
				if _, err := CookMeal(f.b, priorMeal, priorCook, now, shanghai); err == nil {
					t.Fatal("duplicate consumption")
				}
				denied = true
				witnessed["cook retry"] = true
			}
			if denied && before != snapshot(t, f.b) {
				t.Fatal(seed, step, "a rejected action mutated storage")
			}
			h := homeOf(t, f.b)
			for _, it := range h.Items {
				// Existing purchase receipts add floating-point stock quantities.
				// Compare to the independent integer model below one billionth
				// of the smallest supported measurement.
				if math.Abs(it.Qty-float64(stock[it.ID])/10) > 1e-12 {
					t.Fatal(seed, step, it, stock)
				}
				quantity := 0.0
				for _, b := range h.Buys {
					if b.ItemID == it.ID && b.Status == model.BuyTodo {
						quantity += b.Amount
					}
				}
				if math.Abs(quantity-float64(pending[it.ID])/10) > 1e-12 {
					t.Fatal(seed, step, it.ID, quantity, pending)
				}
			}
			for _, m := range h.Meals {
				if (m.Status == model.MealPlan) != slices.Contains(planned, m.ID) {
					t.Fatal(seed, step, m)
				}
			}
		}
	}
	for _, op := range []string{"shop", "purchase", "cook", "short", "empty", "shop retry", "cook retry"} {
		if !witnessed[op] {
			t.Fatal("unexercised", op)
		}
	}
}
