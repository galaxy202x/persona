package ops

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// SetAmounts replaces one complete measured recipe. Validate before
// editing and reload the saved projection so callers can use its revision.
func SetAmounts(b *kernel.Base, recipeID, revision string, inputs []rules.PortionInput, now time.Time, loc *time.Location) (rules.RecipeSheet, error) {
	var out rules.RecipeSheet
	err := tx(b, now, loc, func(nb *kernel.Base, sp *kernel.Space, _ model.Day) error {
		home := model.Load(sp, loc)
		sheet, err := rules.Measurements(home, recipeID)
		if err != nil {
			return err
		}
		items, err := sheet.Replace(revision, inputs)
		if err != nil {
			return err
		}
		for _, m := range home.Amounts {
			if m.RecipeID == recipeID {
				if _, err := sp.Drop(m.ID); err != nil {
					return err
				}
			}
		}
		for _, row := range items {
			_, err := sp.PutEntity(nb, kernel.EntityInput{Type: model.TRecipeAmount, Title: strPtr(row.Name), Values: map[string]any{
				"recipe": []string{recipeID}, "item": []string{row.ItemID}, "amount": row.Amount.Units(), "unit": row.Unit,
			}}, now)
			if err != nil {
				return err
			}
		}
		out, err = rules.Measurements(model.Load(sp, loc), recipeID)
		if err != nil {
			return err
		}
		if !out.Complete {
			return model.Conflict(model.MealProblem("recipe_items"))
		}
		return nil
	})
	if err != nil {
		return rules.RecipeSheet{}, err
	}
	return out, nil
}

type GroceryAddition struct {
	BuyID       string         `json:"buy_id"`
	ItemID      string         `json:"item_id"`
	Name        string         `json:"name"`
	Unit        string         `json:"unit"`
	Amount      rules.Quantity `json:"amount"`
	FirstNeeded model.Day      `json:"first_needed"`
}

type ShoppingResult struct {
	From    model.Day         `json:"from"`
	Through model.Day         `json:"through"`
	Added   []GroceryAddition `json:"added"`
}

func checkedPlan(h *model.Home, today model.Day, window rules.MealWindow, revision string) (rules.MealPlan, error) {
	plan, err := rules.Forecast(h, today, window)
	if err != nil {
		return rules.MealPlan{}, err
	}
	if revision == "" || plan.Revision != revision {
		return rules.MealPlan{}, model.Conflict(model.MealProblem("stale_plan"))
	}
	return plan, nil
}

// ShopPlan appends only the uncovered amounts. It never edits a pending
// purchase or counts a proposed addition as received. The storage update
// recomputes the plan even when the caller already obtained an approval.
func ShopPlan(b *kernel.Base, days int, revision string, now time.Time, loc *time.Location) (ShoppingResult, error) {
	var out ShoppingResult
	err := tx(b, now, loc, func(nb *kernel.Base, sp *kernel.Space, today model.Day) error {
		home := model.Load(sp, loc)
		plan, err := checkedPlan(home, today, rules.MealWindow{Days: days}, revision)
		if err != nil {
			return err
		}
		if !plan.CanShop {
			return model.Conflict(model.MealProblem("no_additions"))
		}
		out.From, out.Through = plan.Today, plan.Through
		for _, g := range plan.Groceries {
			if g.Add == nil || *g.Add <= 0 {
				continue
			}
			item, ok := home.Item(g.ItemID)
			if !ok || item.Unit != g.Unit {
				return model.Conflict(model.MealProblem("recipe_items"))
			}
			values := map[string]any{
				"item": []string{g.ItemID}, "amount": g.Add.Units(), "unit": g.Unit, "reason": model.ReasonManual,
			}
			if item.Category != "" {
				values["category"] = item.Category
			}
			buy, err := sp.PutEntity(nb, kernel.EntityInput{Type: model.TBuy, Title: strPtr(g.Name), Values: values}, now)
			if err != nil {
				return err
			}
			out.Added = append(out.Added, GroceryAddition{BuyID: buy.ID, ItemID: g.ItemID, Name: g.Name, Unit: g.Unit, Amount: *g.Add, FirstNeeded: g.FirstNeeded})
		}
		return nil
	})
	if err != nil {
		return ShoppingResult{}, err
	}
	return out, nil
}

type UsedIngredient struct {
	ItemID    string         `json:"item_id"`
	Name      string         `json:"name"`
	Unit      string         `json:"unit"`
	Used      rules.Quantity `json:"used"`
	Remaining rules.Quantity `json:"remaining"`
}

type CookResult struct {
	MealID      string           `json:"meal_id"`
	Name        string           `json:"name"`
	RecipeName  string           `json:"recipe_name"`
	Date        model.Day        `json:"date"`
	Ingredients []UsedIngredient `json:"ingredients"`
}

// CookMeal is an explicit alternative to the existing status-only action.
// All ingredients must be available in today's stock. The meal closes in
// the same transaction as the counts, so a stale retry cannot deduct twice.
func CookMeal(b *kernel.Base, mealID, revision string, now time.Time, loc *time.Location) (CookResult, error) {
	var out CookResult
	err := tx(b, now, loc, func(nb *kernel.Base, sp *kernel.Space, today model.Day) error {
		plan, err := checkedPlan(model.Load(sp, loc), today, rules.MealWindow{MealID: mealID}, revision)
		if err != nil {
			return err
		}
		if !plan.CanCook {
			return model.Conflict(model.MealProblem("check_stock"))
		}
		meal := plan.Meals[0]
		out = CookResult{MealID: meal.ID, Name: meal.Name, RecipeName: meal.RecipeName, Date: today}
		for _, line := range meal.Ingredients {
			a := line.Allocation
			if a == nil || a.FromStock != line.Amount || a.Shortage != 0 || a.Remaining < 0 || line.Expired {
				return model.Conflict(model.MealProblem("check_stock"))
			}
			_, err := sp.PutEntity(nb, kernel.EntityInput{ID: line.ItemID, Values: map[string]any{
				"qty": a.Remaining.Units(), "counted": string(today),
			}}, now)
			if err != nil {
				return err
			}
			out.Ingredients = append(out.Ingredients, UsedIngredient{ItemID: line.ItemID, Name: line.Name, Unit: line.Unit, Used: a.FromStock, Remaining: a.Remaining})
		}
		_, err = sp.PutEntity(nb, kernel.EntityInput{ID: meal.ID, Status: strPtr(model.MealDone)}, now)
		return err
	})
	if err != nil {
		return CookResult{}, err
	}
	return out, nil
}
