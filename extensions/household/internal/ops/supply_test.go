package ops

import (
	"errors"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func preparedTrip(t *testing.T) (cookingFixture, rules.SupplyRequest, rules.SupplyPlan) {
	t.Helper()
	f := cookingHome(t)
	f.amounts(t, .55, .8)
	create(t, f.b, model.TBuy, "Earlier", map[string]any{
		"item": []string{f.grain}, "amount": .1, "unit": "kg", "note": "private note",
	})
	req := rules.SupplyRequest{Days: 3, ShopOn: today, Items: []rules.SupplyItem{
		{ID: f.grain, Unit: "kg", Pack: .2, Reserve: .1}, {ID: f.milk, Unit: "L", Pack: 1},
	}}
	p, err := rules.PlanSupply(homeOf(t, f.b), today, req)
	if err != nil || p.Addable != 2 {
		t.Fatal(err, p)
	}
	return f, req, p
}

func TestSupplyPersistsOnlySelectedAdditionsAndPreservesStock(t *testing.T) {
	f, q, p := preparedTrip(t)
	before := homeOf(t, f.b)
	result, err := AddSupply(f.b, q, p.Revision, []string{f.grain}, now, shanghai)
	if err != nil || len(result.Added) != 1 || result.Added[0].ItemID != f.grain ||
		result.Added[0].Amount != 400 || result.Added[0].Pending != 100 || result.Added[0].Packs != 2 {
		t.Fatal(result, err)
	}
	after := homeOf(t, f.b)
	if len(after.Buys) != 2 || !reflect.DeepEqual(before.Buys[0], after.Buys[0]) ||
		!reflect.DeepEqual(before.Items, after.Items) || !reflect.DeepEqual(before.Meals, after.Meals) ||
		!reflect.DeepEqual(before.Amounts, after.Amounts) || !reflect.DeepEqual(before.Recipes, after.Recipes) {
		t.Fatal("changed unrelated records")
	}
	line := after.Buys[1]
	if line.ID != result.Added[0].BuyID || line.Title != "Grain" || line.Unit != "kg" || line.Amount != .4 || line.Status != model.BuyTodo ||
		line.ItemID != f.grain || line.Reason != model.ReasonManual || line.Note != "" {
		t.Fatal(line)
	}
	if _, err := AddSupply(f.b, q, p.Revision, []string{f.grain}, now, shanghai); !errors.Is(err, model.ErrConflict) {
		t.Fatal("accepted stale plan", err)
	}
	next, err := rules.PlanSupply(after, today, q)
	if err != nil || next.Items[0].CanAdd || next.Items[0].Pending != 500 || next.Addable != 1 || !next.Items[1].CanAdd {
		t.Fatal(next, err)
	}
}

func TestSupplyChangeChecksTheOriginalPlanAcrossAllSelectedItems(t *testing.T) {
	for _, kind := range []string{"stock", "demand", "pending", "day", "rounding", "order", "reserve", "date", "unknown", "duplicate"} {
		f, q, p := preparedTrip(t)
		ids := []string{f.grain, f.milk}
		clock := now
		switch kind {
		case "stock":
			if _, err := Save(f.b, kernel.EntityInput{ID: f.grain, Values: map[string]any{"qty": .1}}, now, shanghai); err != nil {
				t.Fatal(err)
			}
		case "demand":
			f.amounts(t, .55, .7)
		case "pending":
			create(t, f.b, model.TBuy, "Milk order", map[string]any{"item": []string{f.milk}, "amount": .5, "unit": "L"})
		case "day":
			clock = now.AddDate(0, 0, 1)
		case "rounding":
			q.Items[0].Pack = .21
		case "order":
			q.Items[0], q.Items[1] = q.Items[1], q.Items[0]
		case "reserve":
			q.Items[0].Reserve = .11
		case "date":
			q.ShopOn = today.Add(1)
		case "unknown":
			ids[1] = "missing"
		case "duplicate":
			ids[1] = f.grain
		}
		before := snapshot(t, f.b)
		if result, err := AddSupply(f.b, q, p.Revision, ids, clock, shanghai); err == nil || len(result.Added) != 0 || snapshot(t, f.b) != before {
			t.Fatal("partial or stale supply addition", kind, err, result)
		}
	}
}

func TestSupplyAllowsExplicitUnitlessItemAndOnlyAddsOneLine(t *testing.T) {
	b := newBase()
	spare := create(t, b, model.TItem, "Spare", map[string]any{"qty": 0.0})
	q := rules.SupplyRequest{Days: 1, ShopOn: today, Items: []rules.SupplyItem{{ID: spare.ID, Pack: 3, Reserve: 5}}}
	plan, err := rules.PlanSupply(homeOf(t, b), today, q)
	if err != nil || plan.Addable != 1 {
		t.Fatal(err, plan)
	}
	result, err := AddSupply(b, q, plan.Revision, []string{spare.ID}, now, shanghai)
	if err != nil || len(result.Added) != 1 || result.Added[0].Amount != 6000 || result.Added[0].Packs != 2 {
		t.Fatal(result, err)
	}
	home := homeOf(t, b)
	if home.Items[0].Qty != 0 || len(home.Buys) != 1 || home.Buys[0].Unit != "" || home.Buys[0].Amount != 6 {
		t.Fatal(home)
	}
}
