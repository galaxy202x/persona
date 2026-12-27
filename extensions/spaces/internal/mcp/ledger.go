package mcp

import (
	"bytes"
	"encoding/json"
	"io"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/settle"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func expensesInput() map[string]any {
	return object(map[string]any{
		"trip_id": tripID(), "offset": offset(),
		"revision": str("Revision from trip_expenses. Required when continuing the list."),
	}, "trip_id")
}

func statementInput() map[string]any {
	return object(map[string]any{
		"trip_id":  tripID(),
		"member":   map[string]any{"type": "integer", "minimum": 1, "maximum": settle.MaxMembers, "description": "Traveler number from this trip's group."},
		"offset":   offset(),
		"revision": str("Statement revision for the same traveler. Required when continuing."),
	}, "trip_id", "member")
}

func splitInput(apply bool) map[string]any {
	member := func(desc string) map[string]any {
		return map[string]any{"type": "integer", "minimum": 1, "maximum": settle.MaxMembers, "description": desc}
	}
	list := func(item map[string]any, low, high int, desc string) map[string]any {
		return map[string]any{"type": "array", "minItems": low, "maxItems": high, "items": item, "description": desc}
	}
	visible := map[string]any{"type": "boolean", "description": "Display the group balances in this trip's Costs section. Off by default."}
	setup := object(map[string]any{
		"names":            list(str("Distinct short name, up to 24 characters."), 2, settle.MaxMembers, "Stable member order. The first name is member 1."),
		"places":           map[string]any{"type": "integer", "minimum": 0, "maximum": 3, "description": "Decimal places for this trip's unit. Never convert currencies."},
		"locale":           map[string]any{"type": "string", "enum": []string{"en", "zh-Hans", "ja"}, "description": "Initial field names."},
		"visible_in_costs": visible,
	}, "names", "places")
	setup["description"] = "One-time setup for this trip. Confirm the roster, precision and visibility with the owner."
	share := object(map[string]any{
		"member": member("Traveler position."),
		"weight": map[string]any{"type": "integer", "minimum": 1, "maximum": settle.MaxWeight, "description": "Only for weighted splits."},
		"amount": str("Only for fixed splits. Unsigned decimal text, even for a refund."),
	}, "member")
	assignment := object(map[string]any{
		"plan_id": str("An active plan from trip_expenses."),
		"method":  map[string]any{"type": "string", "enum": []string{"equal", "weighted", "fixed", "personal", "clear"}, "description": "Use personal to exclude a cost and clear to return it for review."},
		"payer":   member("Who paid or received the refund. Omit for personal and clear."),
		"shares":  list(share, 1, settle.MaxMembers, "One entry per participant. Omit to split equally among the whole group. Fixed shares must sum to the absolute price."),
	}, "plan_id", "method")
	repayment := object(map[string]any{
		"from":   member("Person who sent the repayment."),
		"to":     member("Person who received the repayment."),
		"amount": str("Positive decimal amount already paid."),
	}, "from", "to", "amount")
	repayment["description"] = "Record a payment that already happened. Never send money."
	rename := object(map[string]any{
		"member": member("Existing traveler number. Earlier shares and receipts keep that number."),
		"name":   str("Corrected short name for this same traveler."),
	}, "member", "name")
	rename["description"] = "Correct one name without changing anyone's position."
	travelers := object(map[string]any{
		"rename": rename,
		"append": list(str("New short name."), 1, settle.MaxMembers-2, "Append to the end of the roster. Earlier splits keep their original participants."),
	})
	travelers["description"] = "Choose either rename or append. Never use a name change to replace one person with another."
	change := object(map[string]any{
		"setup":            setup,
		"travelers":        travelers,
		"assignments":      list(assignment, 1, travel.MaxAssignments, "Update selected plans only. A negative price is a refund."),
		"repayment":        repayment,
		"void_payment":     map[string]any{"type": "integer", "minimum": 1, "maximum": settle.MaxPayments, "description": "Correct a saved receipt by its permanent number."},
		"visible_in_costs": visible,
	})
	change["description"] = "Exactly one of setup, travelers, assignments, repayment, void_payment or visible_in_costs."
	fields := map[string]any{"trip_id": tripID(), "change": change}
	if apply {
		fields["preview"] = str("Preview token for this exact change returned by trip_split_preview.")
		return object(fields, "trip_id", "change", "preview")
	}
	return object(fields, "trip_id", "change")
}

// The model receives these schemas too. Enforce them at the boundary
// before decoding: duplicate or case-folded fields can otherwise replace
// a reviewed payer, amount or visibility flag.
func checkCostFields(d *json.Decoder, schema map[string]any) bool {
	token, err := d.Token()
	if err != nil || token == nil {
		return false
	}
	switch schema["type"] {
	case "object":
		if token != json.Delim('{') {
			return false
		}
		props := schema["properties"].(map[string]any)
		seen := map[string]bool{}
		for d.More() {
			name, err := d.Token()
			key, ok := name.(string)
			sub, found := props[key].(map[string]any)
			if err != nil || !ok || !found || seen[key] || !checkCostFields(d, sub) {
				return false
			}
			seen[key] = true
		}
		required, _ := schema["required"].([]string)
		for _, key := range required {
			if !seen[key] {
				return false
			}
		}
		last, err := d.Token()
		return err == nil && last == json.Delim('}')
	case "array":
		if token != json.Delim('[') {
			return false
		}
		n := 0
		for d.More() {
			n++
			if n > schema["maxItems"].(int) || !checkCostFields(d, schema["items"].(map[string]any)) {
				return false
			}
		}
		last, err := d.Token()
		return err == nil && last == json.Delim(']') && n >= schema["minItems"].(int)
	case "integer":
		number, ok := token.(json.Number)
		if !ok {
			return false
		}
		n, err := number.Int64()
		if err != nil {
			return false
		}
		if min, ok := schema["minimum"].(int); ok && n < int64(min) {
			return false
		}
		if max, ok := schema["maximum"].(int); ok && n > int64(max) {
			return false
		}
		return true
	case "string":
		s, ok := token.(string)
		return ok && s != ""
	case "boolean":
		_, ok := token.(bool)
		return ok
	}
	return false
}

func readCostArgs(raw json.RawMessage, schema map[string]any, dest any) error {
	if len(raw) == 0 || len(raw) > 48<<10 || !utf8.Valid(raw) {
		return travel.ErrLedgerChange
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if !checkCostFields(d, schema) {
		return travel.ErrLedgerChange
	}
	if _, err := d.Token(); err != io.EOF {
		return travel.ErrLedgerChange
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		return travel.ErrLedgerChange
	}
	return nil
}

func runExpenses(b *kernel.Base, _ time.Time, raw json.RawMessage) (any, error) {
	var a tripPage
	if err := readCostArgs(raw, expensesInput(), &a); err != nil {
		return nil, err
	}
	trip, err := tripFor(b, a.ID)
	if err != nil {
		return nil, err
	}
	ledger, err := trip.Expenses()
	if err != nil {
		return nil, err
	}
	first, end, next, err := a.bounds(len(ledger.Entries), ledger.Revision)
	if err != nil {
		return nil, err
	}
	ledger.Entries = ledger.Entries[first:end]
	if ledger.Entries == nil {
		ledger.Entries = []travel.Expense{}
	}
	return struct {
		travel.Ledger
		Next int `json:"next_offset,omitempty"`
	}{ledger, next}, nil
}

func runStatement(b *kernel.Base, _ time.Time, raw json.RawMessage) (any, error) {
	var q struct {
		tripPage
		Member int `json:"member"`
	}
	if err := readCostArgs(raw, statementInput(), &q); err != nil {
		return nil, err
	}
	trip, err := tripFor(b, q.ID)
	if err != nil {
		return nil, err
	}
	result, err := trip.Statement(q.Member)
	if err != nil {
		return nil, err
	}
	first, end, next, err := q.bounds(result.Count, result.Revision)
	if err != nil {
		return nil, err
	}
	result.Rows = result.Rows[first:end]
	return struct {
		travel.MemberStatement
		Next int `json:"next_offset,omitempty"`
	}{result, next}, nil
}

type splitArgs struct {
	ID      string            `json:"trip_id"`
	Change  travel.LedgerEdit `json:"change"`
	Preview string            `json:"preview,omitempty"`
}

func runSplitPreview(b *kernel.Base, now time.Time, raw json.RawMessage) (any, error) {
	var a splitArgs
	if err := readCostArgs(raw, splitInput(false), &a); err != nil {
		return nil, err
	}
	trip, err := tripFor(b, a.ID)
	if err != nil {
		return nil, err
	}
	return trip.PreviewCosts(a.Change, now)
}

func runSplitApply(b *kernel.Base, now time.Time, raw json.RawMessage) (any, error) {
	var a splitArgs
	if err := readCostArgs(raw, splitInput(true), &a); err != nil {
		return nil, err
	}
	trip, err := tripFor(b, a.ID)
	if err != nil {
		return nil, err
	}
	return trip.ApplyCosts(a.Change, a.Preview, now)
}
