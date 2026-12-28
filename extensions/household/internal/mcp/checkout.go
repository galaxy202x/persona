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

func deliverySchema() map[string]any {
	return object(map[string]any{
		"buy_id":          str("Exact open shopping record ID."),
		"unit":            str("Exact unit on the shopping line and linked item. Omit only if both are unitless."),
		"received":        map[string]any{"type": "number", "exclusiveMinimum": 0, "maximum": 1000000, "description": "Actual amount received, in decimal notation with up to three decimal places."},
		"close_remainder": map[string]any{"type": "boolean", "description": "Only when explicitly requested, close an underfilled line instead of keeping the missing amount open. Default false."},
	}, "buy_id", "received")
}

func checkoutSchema(write bool) map[string]any {
	props := map[string]any{
		"lines": map[string]any{"type": "array", "minItems": 1, "maxItems": rules.MaxDeliveries, "items": deliverySchema(),
			"description": "One line per distinct shopping record, in review order."},
	}
	if !write {
		schema := object(props, "lines")
		schema["description"] = "Pass checkout alone to review actual received amounts, remaining purchases and stock updates."
		return schema
	}
	props["revision"] = str("Exact revision from the reviewed checkout.")
	schema := object(props, "lines", "revision")
	schema["description"] = "Use the reviewed lines with matching ids in order. Omit bought. Never include a purchase that has not arrived."
	return schema
}

func hasCheckout(raw json.RawMessage) bool { return hasSaveMode(raw, "checkout") }

type checkoutInput struct {
	Lines    []rules.Delivery `json:"lines"`
	Revision string           `json:"revision"`
}

func parseCheckout(raw json.RawMessage, write bool) (checkoutInput, []string, error) {
	var none checkoutInput
	invalid := model.InvalidParams(model.MealProblem("invalid_checkout"))
	props := map[string]any{"checkout": checkoutSchema(write)}
	required := []string{"checkout"}
	if write {
		props["ids"] = map[string]any{"type": "array"}
		required = append(required, "ids")
	}
	var envelope struct {
		Checkout json.RawMessage `json:"checkout"`
		IDs      []string        `json:"ids"`
	}
	if len(raw) > 16<<10 || !utf8.Valid(raw) || !mealFields(raw, object(props, required...)) ||
		json.Unmarshal(raw, &envelope) != nil || !mealFields(envelope.Checkout, checkoutSchema(write)) {
		return none, nil, invalid
	}
	var list struct {
		Lines []json.RawMessage `json:"lines"`
	}
	if json.Unmarshal(envelope.Checkout, &list) != nil || len(list.Lines) == 0 || len(list.Lines) > rules.MaxDeliveries {
		return none, nil, invalid
	}
	for _, line := range list.Lines {
		var amount struct {
			Received json.RawMessage `json:"received"`
		}
		if !mealFields(line, deliverySchema()) || json.Unmarshal(line, &amount) != nil || !countDecimal.Match(amount.Received) {
			return none, nil, invalid
		}
	}
	var in checkoutInput
	if json.Unmarshal(envelope.Checkout, &in) != nil {
		return none, nil, invalid
	}
	if err := rules.ValidateDeliveries(in.Lines); err != nil {
		return none, nil, err
	}
	if write {
		if len(envelope.IDs) != len(in.Lines) {
			return none, nil, invalid
		}
		for i, line := range in.Lines {
			if envelope.IDs[i] != line.ID {
				return none, nil, invalid
			}
		}
	}
	return in, envelope.IDs, nil
}

func runCheckoutPreview(e env, raw json.RawMessage) (any, error) {
	in, _, err := parseCheckout(raw, false)
	if err != nil {
		return nil, err
	}
	return previewDelivery(model.Load(space(e.b), e.loc), e.today(), in.Lines, e.locale)
}

func runCheckout(e env, raw json.RawMessage) (any, error) {
	in, ids, err := parseCheckout(raw, true)
	if err != nil {
		return nil, err
	}
	return ops.Receive(e.b, in.Lines, ids, in.Revision, e.now, e.loc)
}

func checkoutSummary(locale string, p rules.Checkout) (string, error) {
	return visibleApproval(checkoutText(locale, p), "checkout_long")
}

func checkoutText(locale string, p rules.Checkout) string {
	tr := func(key string, values ...string) string { return model.MealText(locale, key, values...) }
	lines := []string{tr("checkout_approve", "{date}", string(p.Date), "{count}", strconv.Itoa(len(p.Lines)))}
	amount := func(number, unit string) string {
		if unit == "" {
			return number
		}
		return number + " " + unit
	}
	for _, line := range p.Lines {
		show := func(q rules.Quantity) string { return amount(q.String(), line.Unit) }
		row := fmt.Sprintf("• %q (%s) · %s", line.Title, line.ID, tr("checkout_line", "{requested}", show(line.Requested), "{actual}", show(line.Received)))
		switch line.Basis {
		case "refill":
			row += " " + tr("checkout_refill")
		case "default_one":
			row += " " + tr("checkout_one")
		}
		switch {
		case line.Remaining > 0:
			row += " " + tr("checkout_keep", "{amount}", show(line.Remaining))
		case line.Closed > 0:
			row += " " + tr("checkout_decline", "{amount}", show(line.Closed))
		case line.Extra > 0:
			row += " " + tr("checkout_extra", "{amount}", show(line.Extra))
		}
		if line.ItemID == "" {
			row += " " + tr("checkout_unlinked")
		}
		lines = append(lines, row)
	}
	for _, item := range p.Stock {
		row := fmt.Sprintf("• %q (%s) · ", item.Title, item.ID)
		if item.Tracked {
			row += tr("checkout_stock", "{before}", amount(formatNum(*item.Before), item.Unit),
				"{after}", amount(formatNum(*item.After), item.Unit))
		} else {
			row += tr("checkout_untracked")
		}
		if item.ReplacesExpired {
			row += " " + tr("checkout_expired", "{date}", string(item.Expires))
		}
		lines = append(lines, row)
	}
	return strings.Join(lines, "\n")
}
