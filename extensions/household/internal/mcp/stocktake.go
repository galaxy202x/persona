package mcp

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/ops"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
)

type stocktakeInput struct {
	Counts   []rules.StockCount `json:"counts"`
	Revision string             `json:"revision"`
	Selected []string           `json:"selected_ids"`
}

func physicalCountSchema() map[string]any {
	return object(map[string]any{
		"item_id": str("Exact item ID from household_list."),
		"unit":    str("Exact saved stock unit. Omit only for a unitless item."),
		"quantity": map[string]any{"type": "number", "minimum": 0, "maximum": 1000000,
			"description": "Physical quantity now, including zero. Use decimal notation with up to three decimal places."},
	}, "item_id", "quantity")
}

func stocktakeSchema(write bool) map[string]any {
	fields := map[string]any{
		"counts": map[string]any{"type": "array", "minItems": 1, "maxItems": rules.MaxStockCounts,
			"items": physicalCountSchema(), "description": "One physical count per item, in the same order as the preview."},
	}
	if !write {
		schema := object(fields, "counts")
		schema["description"] = "Compare actual counts with today's estimates. Pass stocktake alone. No records change."
		return schema
	}
	fields["revision"] = str("Exact revision from the stocktake preview.")
	fields["selected_ids"] = map[string]any{"type": "array", "minItems": 1, "maxItems": rules.MaxStockCorrections,
		"uniqueItems": true, "items": str("A recordable item ID chosen by the owner."),
		"description": "Save only these physical counts. Pending purchases stay unchanged."}
	schema := object(fields, "counts", "revision", "selected_ids")
	schema["description"] = "Record selected absolute counts for today after approval. Pass stocktake alone."
	return schema
}

var countDecimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,6})(\.[0-9]{1,3})?$`)

// Validate the numeric spelling before float conversion or receipt hashing.
// An omitted amount, an underflowing exponent and an explicit zero must
// never become the same approved operation.
func parseStocktake(raw json.RawMessage, write bool) (stocktakeInput, error) {
	invalid := model.InvalidParams(model.MealProblem("invalid_stocktake"))
	var outer struct {
		Stocktake json.RawMessage `json:"stocktake"`
	}
	if len(raw) > 24<<10 || !utf8.Valid(raw) ||
		!mealFields(raw, object(map[string]any{"stocktake": stocktakeSchema(write)}, "stocktake")) ||
		json.Unmarshal(raw, &outer) != nil || !mealFields(outer.Stocktake, stocktakeSchema(write)) {
		return stocktakeInput{}, invalid
	}
	var list struct {
		Counts []json.RawMessage `json:"counts"`
	}
	if json.Unmarshal(outer.Stocktake, &list) != nil || len(list.Counts) < 1 || len(list.Counts) > rules.MaxStockCounts {
		return stocktakeInput{}, invalid
	}
	for _, entry := range list.Counts {
		var row struct {
			Quantity json.RawMessage `json:"quantity"`
		}
		if !mealFields(entry, physicalCountSchema()) || json.Unmarshal(entry, &row) != nil || !countDecimal.Match(row.Quantity) {
			return stocktakeInput{}, invalid
		}
	}
	var in stocktakeInput
	if json.Unmarshal(outer.Stocktake, &in) != nil {
		return stocktakeInput{}, invalid
	}
	if err := rules.ValidateStockCounts(in.Counts); err != nil {
		return stocktakeInput{}, err
	}
	if write {
		bad := model.InvalidParams(model.MealProblem("invalid_count_selection"))
		if len(in.Selected) < 1 || len(in.Selected) > rules.MaxStockCorrections {
			return stocktakeInput{}, bad
		}
		available := map[string]bool{}
		for _, entry := range in.Counts {
			available[entry.ID] = true
		}
		for _, id := range in.Selected {
			if !available[id] {
				return stocktakeInput{}, bad
			}
			delete(available, id)
		}
	}
	return in, nil
}

func runStocktake(e env, raw json.RawMessage) (any, error) {
	in, err := parseStocktake(raw, false)
	if err != nil {
		return nil, err
	}
	return rules.PlanStocktake(model.Load(space(e.b), e.loc), e.today(), in.Counts)
}

func runRecordCounts(e env, raw json.RawMessage) (any, error) {
	in, err := parseStocktake(raw, true)
	if err != nil {
		return nil, err
	}
	return ops.RecordCounts(e.b, in.Counts, in.Revision, in.Selected, e.now, e.loc)
}

func stocktakeSummary(locale string, receipt ops.StocktakeReceipt) (string, error) {
	lines := []string{model.MealText(locale, "stocktake_approve", "{date}", string(receipt.Date), "{count}", strconv.Itoa(len(receipt.Recorded)))}
	for _, row := range receipt.Recorded {
		unit := ""
		if row.Unit != "" {
			unit = " " + row.Unit
		}
		previous := model.MealText(locale, "stocktake_untracked")
		if row.Estimate != nil {
			previous = formatNum(*row.Estimate) + unit
		}
		lines = append(lines, fmt.Sprintf("• %q (%s) · %s → %s%s", row.Name, row.ID, previous, row.Count.String(), unit))
	}
	lines = append(lines, model.MealText(locale, "stocktake_effect"))
	return visibleApproval(strings.Join(lines, "\n"), "stocktake_long")
}
