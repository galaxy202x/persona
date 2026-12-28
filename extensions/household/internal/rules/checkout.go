package rules

import (
	"math"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

const MaxDeliveries = 8

// Delivery records the amount actually brought home. Close only applies
// when the owner explicitly declines the outstanding amount.
type Delivery struct {
	ID       string  `json:"buy_id"`
	Unit     string  `json:"unit,omitempty"`
	Received float64 `json:"received"`
	Close    bool    `json:"close_remainder,omitempty"`
}

type CheckoutLine struct {
	ID        string   `json:"buy_id"`
	Title     string   `json:"title"`
	ItemID    string   `json:"item_id,omitempty"`
	Unit      string   `json:"unit,omitempty"`
	Basis     string   `json:"requested_from"`
	Requested Quantity `json:"requested"`
	Received  Quantity `json:"received"`
	Remaining Quantity `json:"still_wanted"`
	Closed    Quantity `json:"no_longer_wanted"`
	Extra     Quantity `json:"extra"`
}

type StockReceipt struct {
	ID              string    `json:"item_id"`
	Title           string    `json:"title"`
	Unit            string    `json:"unit,omitempty"`
	Received        Quantity  `json:"received"`
	Tracked         bool      `json:"tracked"`
	Before          *float64  `json:"before,omitempty"`
	After           *float64  `json:"after,omitempty"`
	Expires         model.Day `json:"previous_expiry,omitempty"`
	ReplacesExpired bool      `json:"replaces_expired"`
}

type Checkout struct {
	Date        model.Day      `json:"received_on"`
	IDs         []string       `json:"ids"`
	Lines       []CheckoutLine `json:"lines"`
	Stock       []StockReceipt `json:"stock"`
	Kept        int            `json:"left_open"`
	ClosedShort int            `json:"closed_short"`
	Over        int            `json:"over_requested"`
	Unlinked    int            `json:"unlinked"`
	Revision    string         `json:"revision"`
}

func ValidateDeliveries(inputs []Delivery) error {
	invalid := model.InvalidParams(model.MealProblem("invalid_checkout"))
	if len(inputs) == 0 || len(inputs) > MaxDeliveries {
		return invalid
	}
	seen := map[string]bool{}
	for _, in := range inputs {
		quantity, ok := measured(in.Received)
		if !ok || quantity <= 0 || quantity.Units() != in.Received || !ValidStockID(in.ID) || seen[in.ID] || in.Unit != "" && !validUnit(in.Unit) {
			return invalid
		}
		seen[in.ID] = true
	}
	return nil
}

// Keep the original purchase convention for lines without an explicit
// amount. The preview exposes which fallback supplied the target.
func RequestedAmount(buy model.Buy, item model.Item) (float64, string) {
	if buy.Amount != 0 {
		return buy.Amount, "listed"
	}
	if item.Refill != 0 {
		return item.Refill, "refill"
	}
	return 1, "default_one"
}

func checkoutLine(buy model.Buy, item model.Item, input Delivery) (CheckoutLine, error) {
	var none CheckoutLine
	if buy.Unit != input.Unit || buy.ItemID != "" && item.Unit != input.Unit {
		return none, model.Conflict(model.MealProblem("checkout_unit"))
	}
	n, basis := RequestedAmount(buy, item)
	requested, ok := measured(n)
	if !ok || requested <= 0 {
		return none, model.Conflict(model.MealProblem("checkout_quantity"))
	}
	received, _ := measured(input.Received)
	line := CheckoutLine{ID: buy.ID, ItemID: buy.ItemID, Title: buy.Title, Unit: buy.Unit, Basis: basis, Requested: requested, Received: received}
	line.Extra = max(0, received-requested)
	line.Remaining = max(0, requested-received)
	if input.Close {
		if line.Remaining == 0 {
			return none, model.InvalidParams(model.MealProblem("checkout_close"))
		}
		line.Closed, line.Remaining = line.Remaining, 0
	}
	return line, nil
}

func receiptFor(item model.Item, added Quantity, today model.Day) (StockReceipt, error) {
	invalid := model.Conflict(model.MealProblem("checkout_quantity"))
	if added.Units() > maxMeasuredUnits {
		return StockReceipt{}, invalid
	}
	row := StockReceipt{ID: item.ID, Title: item.Title, Unit: item.Unit, Received: added, Tracked: item.HasQty,
		Expires: item.Expires, ReplacesExpired: item.Expires != "" && item.Expires < today}
	if !item.HasQty {
		return row, nil
	}
	for _, n := range []float64{item.Qty, item.Daily} {
		if n < 0 || math.IsInf(n, 0) || math.IsNaN(n) {
			return StockReceipt{}, invalid
		}
	}
	before := Estimate(item, today)
	after := added.Units()
	if !row.ReplacesExpired {
		after += before
	}
	if math.IsNaN(after) || math.IsInf(after, 0) {
		return StockReceipt{}, invalid
	}
	// Do not discard an owner's finer-grained estimate. Only snap a
	// result to thousandths when the difference is binary addition noise.
	if q, ok := measured(after); ok && math.Abs(after-q.Units()) <= math.Abs(math.Nextafter(after, math.Inf(1))-after)*2 {
		after = q.Units()
	}
	if after > maxMeasuredUnits {
		return StockReceipt{}, invalid
	}
	row.Before, row.After = &before, &after
	return row, nil
}

func PlanCheckout(h *model.Home, today model.Day, inputs []Delivery) (Checkout, error) {
	var none Checkout
	if err := ValidateDeliveries(inputs); err != nil {
		return none, err
	}
	// Sizing an approval may also inspect smaller batches. Keep the
	// index proportional to the selected lines, not the purchase history.
	wanted := make(map[string]bool, len(inputs))
	for _, line := range inputs {
		wanted[line.ID] = true
	}
	buys := make(map[string]model.Buy, len(inputs))
	for _, b := range h.Buys {
		if wanted[b.ID] {
			buys[b.ID] = b
		}
	}
	totals := map[string]Quantity{}
	var original []model.Buy
	var items []model.Item
	out := Checkout{Date: today, Stock: []StockReceipt{}}
	for _, in := range inputs {
		b, ok := buys[in.ID]
		if !ok || b.Status != model.BuyTodo {
			return none, model.Conflict(model.MealProblem("checkout_open"))
		}
		var item model.Item
		if b.ItemID != "" {
			item, ok = h.Item(b.ItemID)
			if !ok {
				return none, model.Conflict(model.MealProblem("checkout_open"))
			}
		}
		line, err := checkoutLine(b, item, in)
		if err != nil {
			return none, err
		}
		out.Lines = append(out.Lines, line)
		out.IDs = append(out.IDs, line.ID)
		b.Note = ""
		original = append(original, b)
		switch {
		case line.Remaining > 0:
			out.Kept++
		case line.Closed > 0:
			out.ClosedShort++
		case line.Extra > 0:
			out.Over++
		}
		if b.ItemID == "" {
			out.Unlinked++
			continue
		}
		if _, seen := totals[item.ID]; !seen {
			item.Note = ""
			items = append(items, item)
		}
		totals[item.ID] += line.Received
	}
	// Apply daily consumption and expiry once per linked item, including
	// when several shopping lines refer to the same supply.
	for _, item := range items {
		receipt, err := receiptFor(item, totals[item.ID], today)
		if err != nil {
			return none, err
		}
		out.Stock = append(out.Stock, receipt)
	}
	rev, err := planRevision("household-checkout-v1", []any{today, inputs, original, items, out})
	if err != nil {
		return none, err
	}
	out.Revision = rev
	return out, nil
}
