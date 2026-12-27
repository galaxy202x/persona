package rules

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

const (
	MaxRecipeItems   = 24
	MaxMealDays      = 14
	maxPlanMeals     = 56
	maxMealLines     = 240
	maxMeasuredUnits = 1_000_000
)

// Quantity stores thousandths of the stock unit. Keep allocation and
// purchase arithmetic integral so that 0.3 minus 0.1 minus 0.2 is zero.
type Quantity int64

func measured(n float64) (Quantity, bool) {
	if math.IsInf(n, 0) || math.IsNaN(n) || n < 0 || n > maxMeasuredUnits {
		return 0, false
	}
	scaled := n * 1000
	rounded := math.Round(scaled)
	if math.Abs(scaled-rounded) > 0.000001 {
		return 0, false
	}
	return Quantity(rounded), true
}

func (q Quantity) Units() float64               { return float64(q) / 1000 }
func (q Quantity) String() string               { return strconv.FormatFloat(q.Units(), 'f', -1, 64) }
func (q Quantity) MarshalJSON() ([]byte, error) { return []byte(q.String()), nil }

func validUnit(s string) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 32 && strings.TrimSpace(s) == s &&
		strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
}

// A revision is a freshness check for a preview. It grants no permission.
// Hash only the typed values needed for the operation, in stable order.
func planRevision(domain string, input any) (string, error) {
	data, err := json.Marshal(input)
	if err != nil {
		return "", model.Conflict(model.MealProblem("unavailable"))
	}
	sum := sha256.Sum256(append([]byte(domain+"\n"), data...))
	return hex.EncodeToString(sum[:]), nil
}

type MeasureIssue string

const (
	MissingUnit        MeasureIssue = "missing_unit"
	MissingAmount      MeasureIssue = "missing_amount"
	MissingItem        MeasureIssue = "missing_item"
	UnitChanged        MeasureIssue = "unit_changed"
	InvalidAmount      MeasureIssue = "invalid_amount"
	RepeatedAmount     MeasureIssue = "multiple_amounts"
	ChangedIngredients MeasureIssue = "ingredients_changed"
	EmptyRecipe        MeasureIssue = "no_ingredients"
	UnknownStock       MeasureIssue = "unknown_stock"
	InvalidStock       MeasureIssue = "invalid_stock"
	UnknownPurchase    MeasureIssue = "check_pending_amounts"
	MissingRecipe      MeasureIssue = "missing_recipe"
)

// Ingredient is one ingredient for a single preparation. A blank amount
// always has a reason. The caller cannot infer a portion from the stock.
type Ingredient struct {
	ItemID string       `json:"item_id"`
	Name   string       `json:"name,omitempty"`
	Unit   string       `json:"unit,omitempty"`
	Amount Quantity     `json:"amount,omitempty"`
	Issue  MeasureIssue `json:"issue,omitempty"`
}

type RecipeSheet struct {
	RecipeID    string       `json:"recipe_id"`
	Name        string       `json:"name"`
	Ingredients []Ingredient `json:"ingredients"`
	Issue       MeasureIssue `json:"issue,omitempty"`
	Complete    bool         `json:"complete"`
	Revision    string       `json:"revision,omitempty"`
}

type kitchen struct {
	items     map[string]model.Item
	recipes   map[string]model.Recipe
	amounts   map[string][]model.RecipeAmount
	purchases map[string][]model.Buy
}

func kitchenOf(h *model.Home) kitchen {
	k := kitchen{
		items: make(map[string]model.Item, len(h.Items)), recipes: make(map[string]model.Recipe, len(h.Recipes)),
		amounts: map[string][]model.RecipeAmount{}, purchases: map[string][]model.Buy{},
	}
	for _, item := range h.Items {
		k.items[item.ID] = item
	}
	for _, recipe := range h.Recipes {
		k.recipes[recipe.ID] = recipe
	}
	for _, a := range h.Amounts {
		k.amounts[a.RecipeID] = append(k.amounts[a.RecipeID], a)
	}
	for _, b := range h.Buys {
		if b.Status == model.BuyTodo && b.ItemID != "" {
			k.purchases[b.ItemID] = append(k.purchases[b.ItemID], b)
		}
	}
	return k
}

func Measurements(h *model.Home, recipeID string) (RecipeSheet, error) {
	return kitchenOf(h).sheet(recipeID)
}

func (k kitchen) sheet(id string) (RecipeSheet, error) {
	recipe, ok := k.recipes[id]
	if !ok || id == "" {
		return RecipeSheet{}, model.NotFound(model.MealProblem("missing_recipe"))
	}
	if len(recipe.Needs) > MaxRecipeItems {
		return RecipeSheet{}, model.Conflict(model.MealProblem("recipe_limit"))
	}
	sheet := RecipeSheet{RecipeID: id, Name: recipe.Title, Complete: true, Ingredients: []Ingredient{}}
	if len(recipe.Needs) == 0 {
		sheet.Issue = EmptyRecipe
		sheet.Complete = false
	}
	amounts := map[string][]model.RecipeAmount{}
	for _, m := range k.amounts[id] {
		if !slices.Contains(recipe.Needs, m.ItemID) {
			sheet.Issue = ChangedIngredients
			sheet.Complete = false
			continue
		}
		amounts[m.ItemID] = append(amounts[m.ItemID], m)
	}
	seen := map[string]bool{}
	for _, itemID := range recipe.Needs {
		if seen[itemID] || itemID == "" {
			return RecipeSheet{}, model.Conflict(model.MealProblem("recipe_items"))
		}
		seen[itemID] = true
		item, found := k.items[itemID]
		row := Ingredient{ItemID: itemID, Name: item.Title, Unit: item.Unit}
		entries := amounts[itemID]
		switch {
		case !found:
			row.Issue = MissingItem
		case !validUnit(item.Unit):
			row.Issue = MissingUnit
		case len(entries) == 0:
			row.Issue = MissingAmount
		case len(entries) != 1:
			row.Issue = RepeatedAmount
		case entries[0].Unit != item.Unit:
			row.Issue = UnitChanged
		default:
			amount, valid := measured(entries[0].Amount)
			if !valid || amount <= 0 {
				row.Issue = InvalidAmount
			} else {
				row.Amount = amount
			}
		}
		if row.Issue != "" {
			sheet.Complete = false
		}
		sheet.Ingredients = append(sheet.Ingredients, row)
	}
	// Include the stored rows even when their units or relationships are
	// broken. A concurrent correction must invalidate a proposed repair.
	version, err := planRevision("recipe-v1", struct {
		Sheet   RecipeSheet
		Records []model.RecipeAmount
	}{sheet, k.amounts[id]})
	if err != nil {
		return RecipeSheet{}, err
	}
	sheet.Revision = version
	return sheet, nil
}

// PortionInput holds the quantities the owner explicitly supplied. Require
// the exact set of recipe items so a partial update cannot erase a value.
type PortionInput struct {
	ItemID string  `json:"item_id"`
	Unit   string  `json:"unit"`
	Amount float64 `json:"amount"`
}

func (s RecipeSheet) Replace(revision string, inputs []PortionInput) ([]Ingredient, error) {
	if revision == "" || s.Revision != revision {
		return nil, model.Conflict(model.MealProblem("stale_recipe"))
	}
	if len(inputs) == 0 || len(inputs) != len(s.Ingredients) || len(inputs) > MaxRecipeItems {
		return nil, model.InvalidParams(model.MealProblem("missing_portion"))
	}
	entries := map[string]PortionInput{}
	for _, in := range inputs {
		if _, ok := entries[in.ItemID]; ok || in.ItemID == "" {
			return nil, model.InvalidParams(model.MealProblem("missing_portion"))
		}
		entries[in.ItemID] = in
	}
	rows := slices.Clone(s.Ingredients)
	for i, row := range rows {
		in, ok := entries[row.ItemID]
		amount, valid := measured(in.Amount)
		if !ok || !validUnit(row.Unit) || row.Unit != in.Unit || !valid || amount <= 0 {
			return nil, model.InvalidParams(model.MealProblem("invalid_portion"))
		}
		rows[i].Amount = amount
		rows[i].Issue = ""
	}
	return rows, nil
}
