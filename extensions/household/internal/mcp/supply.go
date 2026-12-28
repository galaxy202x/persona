package mcp

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/ops"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
)

func supplyItemSchema() map[string]any {
	return object(map[string]any{
		"item_id": str("Exact saved stock item ID."),
		"unit":    str("Exact saved unit. Omit only for a unitless item."),
		"pack_size": map[string]any{"type": "number", "exclusiveMinimum": 0, "maximum": 1000000,
			"description": "Round new purchases up to this pack size in the saved unit. Omit for exact amounts."},
		"reserve": map[string]any{"type": "number", "minimum": 0, "maximum": 1000000,
			"description": "Desired remaining quantity after the last day. Default zero."},
	}, "item_id")
}

func supplySchema(write bool) map[string]any {
	fields := map[string]any{
		"days":    map[string]any{"type": "integer", "minimum": 1, "maximum": rules.MaxMealDays, "description": "1 to 14 local dates including today."},
		"shop_on": str("Planned shopping date in YYYY-MM-DD within those dates."),
		"items": map[string]any{"type": "array", "minItems": 1, "maxItems": rules.MaxSupplyItems,
			"items": supplyItemSchema(), "description": "Distinct items. Give decimal amounts with at most three fractional digits."},
	}
	if !write {
		schema := object(fields, "days", "shop_on", "items")
		schema["description"] = "Pass supply alone to plan a shopping trip. Open purchases cannot cover earlier gaps."
		return schema
	}
	fields["revision"] = str("Exact revision from the supply preview.")
	fields["selected_ids"] = map[string]any{"type": "array", "minItems": 1, "maxItems": rules.MaxSupplyItems, "uniqueItems": true,
		"items": str("An item ID with can_add from the same preview.")}
	schema := object(fields, "days", "shop_on", "items", "revision", "selected_ids")
	schema["description"] = "Pass supply alone with the reviewed dates, items and selected IDs. Only new pending records are added."
	return schema
}

type supplyInput struct {
	rules.SupplyRequest
	Revision string   `json:"revision"`
	Selected []string `json:"selected_ids"`
}

func hasSupply(raw json.RawMessage) bool { return hasSaveMode(raw, "supply") }

func parseSupply(raw json.RawMessage, write bool) (supplyInput, error) {
	invalid := model.InvalidParams(model.MealProblem("invalid_supply"))
	var none supplyInput
	var outer struct {
		Supply json.RawMessage `json:"supply"`
	}
	schema := supplySchema(write)
	if len(raw) > 16<<10 || !utf8.Valid(raw) || !mealFields(raw, object(map[string]any{"supply": schema}, "supply")) ||
		json.Unmarshal(raw, &outer) != nil || !mealFields(outer.Supply, schema) {
		return none, invalid
	}
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if json.Unmarshal(outer.Supply, &list) != nil || len(list.Items) == 0 || len(list.Items) > rules.MaxSupplyItems {
		return none, invalid
	}
	for _, rawItem := range list.Items {
		var item struct {
			Pack    json.RawMessage `json:"pack_size"`
			Reserve json.RawMessage `json:"reserve"`
		}
		if !mealFields(rawItem, supplyItemSchema()) || json.Unmarshal(rawItem, &item) != nil ||
			item.Pack != nil && !countDecimal.Match(item.Pack) || item.Reserve != nil && !countDecimal.Match(item.Reserve) {
			return none, invalid
		}
		if item.Pack != nil {
			var size float64
			if json.Unmarshal(item.Pack, &size) != nil || size <= 0 {
				return none, invalid
			}
		}
	}
	var in supplyInput
	if json.Unmarshal(outer.Supply, &in) != nil {
		return none, invalid
	}
	if err := in.Validate(); err != nil {
		return none, err
	}
	if write {
		if err := in.ValidateSelection(in.Selected); err != nil {
			return none, err
		}
	}
	return in, nil
}

func runSupplyPreview(e env, raw json.RawMessage) (any, error) {
	in, err := parseSupply(raw, false)
	if err != nil {
		return nil, err
	}
	return rules.PlanSupply(model.Load(space(e.b), e.loc), e.today(), in.SupplyRequest)
}

func runSupplyAddition(e env, raw json.RawMessage) (any, error) {
	in, err := parseSupply(raw, true)
	if err != nil {
		return nil, err
	}
	return ops.AddSupply(e.b, in.SupplyRequest, in.Revision, in.Selected, e.now, e.loc)
}

func supplySummary(locale string, receipt ops.SupplyReceipt) (string, error) {
	header := model.MealText(locale, "supply_approve", "{count}", strconv.Itoa(len(receipt.Added)),
		"{date}", string(receipt.ShopOn), "{end}", string(receipt.Through))
	lines := []string{header}
	for _, addition := range receipt.Added {
		unit := ""
		if addition.Unit != "" {
			unit = " " + addition.Unit
		}
		line := fmt.Sprintf("• %q (%s) +%s%s", addition.Name, addition.ItemID, addition.Amount.String(), unit)
		if addition.Packs > 0 {
			line += fmt.Sprintf(" (%d × %s%s)", addition.Packs, addition.Pack.String(), unit)
		}
		if addition.Pending > 0 {
			line += " · " + model.MealText(locale, "supply_pending", "{amount}", addition.Pending.String()+unit)
		}
		if addition.BeforeShort > 0 {
			line += " · " + model.MealText(locale, "supply_early", "{amount}", addition.BeforeShort.String()+unit)
		}
		lines = append(lines, line)
	}
	lines = append(lines, model.MealText(locale, "supply_effect"))
	return visibleApproval(strings.Join(lines, "\n"), "supply_long")
}
