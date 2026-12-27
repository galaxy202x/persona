package mcp

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/ops"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
)

const mealUpdate = "household_meal_update"

func measuredIngredientInput() map[string]any {
	return object(map[string]any{
		"item_id": str("Exact ingredient ID from the recipe."),
		"unit":    str("Exact stock unit for this item."),
		"amount":  map[string]any{"type": "number", "minimum": 0.001, "maximum": 1000000, "description": "Amount for one preparation, up to three decimal places."},
	}, "item_id", "unit", "amount")
}
func dayInput() map[string]any {
	return map[string]any{"type": "integer", "minimum": 1, "maximum": rules.MaxMealDays, "description": "Forecast 1 to 14 calendar days including today."}
}

func mealUpdateInput() map[string]any {
	return object(map[string]any{
		"action":      map[string]any{"type": "string", "enum": []string{"set_amounts", "shop", "cook"}, "description": "Choose one action from the matching household_meal_suggest preview."},
		"revision":    str("Copy the revision from the matching preview."),
		"recipe_id":   str("Saved recipe ID for set_amounts only."),
		"ingredients": map[string]any{"type": "array", "minItems": 1, "maxItems": rules.MaxRecipeItems, "items": measuredIngredientInput(), "description": "For set_amounts only. One amount per ingredient. Replaces all amounts for one preparation."},
		"days":        dayInput(),
		"meal_id":     str("Planned meal ID for cook only."),
	}, "action", "revision")
}

type mealArguments struct {
	Action      string               `json:"action"`
	Limit       *int                 `json:"limit"`
	RecipeID    string               `json:"recipe_id"`
	MealID      string               `json:"meal_id"`
	Days        int                  `json:"days"`
	Revision    string               `json:"revision"`
	Ingredients []rules.PortionInput `json:"ingredients"`
}

// Validate literal field names and reject duplicate keys before decoding
// into Go structs. A misspelling must never broaden a single-meal read
// into a shopping plan or silently replace the owner's stated amount.
func mealFields(raw json.RawMessage, schema map[string]any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return false
	}
	props := schema["properties"].(map[string]any)
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		k, ok := key.(string)
		if err != nil || !ok || props[k] == nil || seen[k] {
			return false
		}
		seen[k] = true
		var v json.RawMessage
		if d.Decode(&v) != nil || bytes.Equal(v, []byte("null")) {
			return false
		}
		switch k {
		case "ingredients":
			var entries []json.RawMessage
			if json.Unmarshal(v, &entries) != nil || len(entries) == 0 || len(entries) > rules.MaxRecipeItems {
				return false
			}
			for _, item := range entries {
				if !mealFields(item, measuredIngredientInput()) {
					return false
				}
			}
		case "meal_id", "recipe_id", "item_id", "unit":
			var id string
			if json.Unmarshal(v, &id) != nil || strings.TrimSpace(id) == "" || strings.TrimSpace(id) != id || len(id) > 128 {
				return false
			}
		case "revision":
			var s string
			if json.Unmarshal(v, &s) != nil || len(s) != 64 {
				return false
			}
			if _, err := hex.DecodeString(s); err != nil {
				return false
			}
		case "days":
			var days int
			if json.Unmarshal(v, &days) != nil || days < 1 || days > rules.MaxMealDays {
				return false
			}
		case "amount":
			var amount float64
			if json.Unmarshal(v, &amount) != nil || amount <= 0 {
				return false
			}
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return false
	}
	if _, err := d.Token(); err != io.EOF {
		return false
	}
	required, _ := schema["required"].([]string)
	for _, key := range required {
		if !seen[key] {
			return false
		}
	}
	return !(seen["days"] && seen["meal_id"])
}

func parseMeal(raw json.RawMessage, schema map[string]any) (mealArguments, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var a mealArguments
	if len(raw) > 24<<10 || !utf8.Valid(raw) || !mealFields(raw, schema) || json.Unmarshal(raw, &a) != nil {
		return mealArguments{}, model.InvalidParams(model.MealProblem("bad_input"))
	}
	return a, nil
}

// Preserve the original suggestion call for {} and limit. A planner
// request selects exactly one of a recipe, a dated range or today's meal.
func runSuggest(e env, raw json.RawMessage) (any, error) {
	if strings.TrimSpace(string(raw)) == "null" {
		raw = nil
	}
	a, err := parseMeal(raw, suggestInput())
	if err != nil {
		return nil, err
	}
	selected := 0
	if a.Limit != nil {
		selected++
	}
	if a.RecipeID != "" {
		selected++
	}
	if a.Days != 0 {
		selected++
	}
	if a.MealID != "" {
		selected++
	}
	if selected > 1 {
		return nil, model.InvalidParams(model.MealProblem("bad_input"))
	}
	switch {
	case a.RecipeID != "":
		return rules.Measurements(model.Load(space(e.b), e.loc), a.RecipeID)
	case a.Days != 0 || a.MealID != "":
		return rules.Forecast(model.Load(space(e.b), e.loc), e.today(), rules.MealWindow{MealID: a.MealID, Days: a.Days})
	default:
		return suggestIdeas(e, raw)
	}
}

func parseMealUpdate(raw json.RawMessage) (mealArguments, error) {
	a, err := parseMeal(raw, mealUpdateInput())
	if err != nil {
		return mealArguments{}, err
	}
	switch a.Action {
	case "set_amounts":
		if a.RecipeID != "" && len(a.Ingredients) > 0 && a.Days == 0 && a.MealID == "" {
			return a, nil
		}
	case "shop":
		if a.Days > 0 && a.RecipeID == "" && a.MealID == "" && a.Ingredients == nil {
			return a, nil
		}
	case "cook":
		if a.MealID != "" && a.RecipeID == "" && a.Days == 0 && a.Ingredients == nil {
			return a, nil
		}
	}
	return mealArguments{}, model.InvalidParams(model.MealProblem("bad_input"))
}

func runMealUpdate(e env, raw json.RawMessage) (any, error) {
	a, err := parseMealUpdate(raw)
	if err != nil {
		return nil, err
	}
	switch a.Action {
	case "set_amounts":
		return ops.SetAmounts(e.b, a.RecipeID, a.Revision, a.Ingredients, e.now, e.loc)
	case "shop":
		return ops.ShopPlan(e.b, a.Days, a.Revision, e.now, e.loc)
	case "cook":
		return ops.CookMeal(e.b, a.MealID, a.Revision, e.now, e.loc)
	}
	return nil, model.InvalidParams(model.MealProblem("bad_input"))
}
