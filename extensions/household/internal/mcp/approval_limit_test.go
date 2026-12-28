package mcp

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/ops"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
)

func TestDetailedApprovalsRespectTheAssistantBoundaryInUnicodeCharacters(t *testing.T) {
	// The host trims whitespace and then takes the first 500 runes.
	// A successful description must already fit without losing a row.
	if assistantSummaryLimit != 500 || maxDescribeRunes != 2000 {
		t.Fatal("wire and visible approval limits must stay distinct")
	}
	for lang, letter := range map[string]string{"en": "A", "zh-Hans": "米", "ja": "読"} {
		for _, length := range []int{499, 500, 501, 1500, 2000} {
			s := strings.Repeat(letter, length-1) + "🌍"
			got, err := visibleApproval(s, "checkout_long")
			if length <= 500 {
				if err != nil || got != s || len(got) <= 500 || !strings.HasSuffix(got, "🌍") {
					t.Fatal(lang, length, err)
				}
			} else if err == nil || got != "" {
				t.Fatal("a clipped summary reached confirmation", length)
			}
		}
		if text, err := visibleApproval(" \n ", "checkout_long"); err == nil || text != "" {
			t.Error("empty approval accepted")
		}
	}
}

func TestFinalShortageAndExpiredStockFitOrFailAsOneUnit(t *testing.T) {
	date := model.Day("2028-02-29")
	before, after := 2.0, .25
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		p := rules.Checkout{Date: date, Lines: []rules.CheckoutLine{
			{Title: "First", ID: "e1", Requested: 1000, Received: 1000},
			{Title: "Final", ID: "e2", ItemID: "e3", Requested: 1000, Received: 250, Closed: 750, Unit: "kg"},
		}, Stock: []rules.StockReceipt{{Title: "Final supply", ID: "e3", Tracked: true, Unit: "kg", Before: &before, After: &after, Expires: date.Add(-1), ReplacesExpired: true}}}
		size := utf8.RuneCountInString(checkoutText(locale, p))
		if size >= 500 {
			t.Fatal(locale, size)
		}
		p.Lines[0].Title += strings.Repeat("米", 500-size)
		text, err := checkoutSummary(locale, p)
		if err != nil || utf8.RuneCountInString(text) != 500 || !strings.Contains(text, model.MealText(locale, "checkout_decline", "{amount}", "0.75 kg")) ||
			!strings.HasSuffix(text, model.MealText(locale, "checkout_expired", "{date}", "2028-02-28")) {
			t.Fatal(locale, err, text)
		}
		p.Lines[0].Title += "米"
		if text, err := checkoutSummary(locale, p); err == nil || text != "" {
			t.Fatal("truncated expiry accepted", locale, err, text)
		}
	}
}

func TestEveryDetailedWriteFailsClosedBeforeAnEffectCanBeTruncated(t *testing.T) {
	date := model.Day("2028-02-29")
	recipe := rules.RecipeSheet{Name: "Soup"}
	additions := ops.ShoppingResult{From: date, Through: date.Add(2)}
	menu := ops.MenuResult{Skipped: 2, Unscheduled: 1, SearchLimited: true}
	cooked := ops.CookResult{Name: "Lunch", RecipeName: "Soup", Date: date}
	roster := ops.AssignedRoster{From: date, Through: date.Add(3)}
	stock := ops.StocktakeReceipt{Date: date}
	shopping := ops.CheckoutReceipt{Plan: rules.Checkout{Date: date}}
	for i := range 3 {
		name := strings.Repeat("米", 177) + fmt.Sprint(i)
		id := fmt.Sprintf("e%d", i)
		recipe.Ingredients = append(recipe.Ingredients, rules.Ingredient{Name: name, Amount: 250, Unit: "kg"})
		additions.Added = append(additions.Added, ops.GroceryAddition{Name: name, Amount: 250, Unit: "kg", FirstNeeded: date})
		cooked.Ingredients = append(cooked.Ingredients, ops.UsedIngredient{Name: name, Used: 250, Remaining: 500, Unit: "kg"})
		menu.Added = append(menu.Added, ops.ScheduledMeal{MenuSlot: rules.MenuSlot{Date: date.Add(i), Slot: "lunch"}, Recipe: name})
		roster.Updated = append(roster.Updated, ops.AssignedChore{Assignment: ops.Assignment{ChoreID: id, Person: "A"}, Chore: name, Minutes: 40, Occurrences: 2})
		stock.Recorded = append(stock.Recorded, rules.CountRow{Name: name, ID: id, Count: 250, Unit: "kg"})
		shopping.Plan.Lines = append(shopping.Plan.Lines, rules.CheckoutLine{Title: name, ID: id, Requested: 1000, Received: 250, Closed: 750, Unit: "kg"})
	}
	cases := []any{recipe, additions, cooked, menu, roster, stock, shopping}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		for _, result := range cases {
			if text, err := batchSummary(lang, result); err == nil || text != "" {
				t.Errorf("%s %T: incomplete approval accepted", lang, result)
			}
		}
	}
	if text, err := batchSummary("en", struct{}{}); text != "" || err != nil {
		t.Fatal("other tools must retain their own approval")
	}
}

func TestCheckoutSizingUsesRealPrefixStockInTheSelectedLanguage(t *testing.T) {
	h := &model.Home{Items: []model.Item{{ID: "stock", Title: "Stock", Unit: "kg", HasQty: true, Qty: 2, Counted: "2028-02-29"}}}
	var deliveries []rules.Delivery
	for i := range 8 {
		id := fmt.Sprintf("e%d", i+1)
		h.Buys = append(h.Buys, model.Buy{ID: id, ItemID: "stock", Title: strings.Repeat("中", 46) + id, Unit: "kg", Amount: 2, Status: model.BuyTodo})
		deliveries = append(deliveries, rules.Delivery{ID: id, Unit: "kg", Received: .125, Close: i == 7})
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		p, err := previewDelivery(h, "2028-02-29", deliveries, locale)
		if err != nil || p.Approval.Limit != 500 || p.Approval.Characters <= 500 || p.Approval.Fits || p.Approval.Prefix < 1 ||
			p.Approval.Prefix >= len(deliveries) || len(p.Lines) != len(deliveries) || len(p.Stock) != 1 || p.Stock[0].Received != 1000 {
			t.Fatal(locale, p, err)
		}
		if text, err := checkoutSummary(locale, p.Checkout); err == nil || text != "" {
			t.Fatal("prefix approved without a new read", locale, text)
		}
		for n := 1; n <= len(deliveries); n++ {
			trial, err := rules.PlanCheckout(h, "2028-02-29", deliveries[:n])
			if err != nil {
				t.Fatal(err)
			}
			text, err := checkoutSummary(locale, trial)
			if n == p.Approval.Prefix && (err != nil || utf8.RuneCountInString(text) > 500 || trial.Revision == p.Revision ||
				trial.Stock[0].Received != rules.Quantity(n*125)) {
				t.Fatal(locale, n, p.Approval, text, err)
			}
			if n > p.Approval.Prefix && err == nil {
				t.Fatal("a longer prefix fits", n, p.Approval)
			}
		}
	}
}

func TestCheckoutFitCanBeZeroAndNeverHidesTheFirstLine(t *testing.T) {
	// Escaping the quotes in an otherwise valid label can double
	// its rendered length. Check the actual output of the formatter.
	h := &model.Home{
		Items: []model.Item{{ID: "item", Title: strings.Repeat("\"", 180), HasQty: true, Qty: 4}},
		Buys:  []model.Buy{{ID: "line", Title: strings.Repeat("\"", 180), Amount: 4, ItemID: "item", Status: model.BuyTodo}},
	}
	p, err := previewDelivery(h, "2028-02-29", []rules.Delivery{{ID: "line", Received: 1}}, "en")
	if err != nil || p.Approval.Fits || p.Approval.Prefix != 0 || p.Approval.Characters <= 500 || len(p.Lines) != 1 {
		t.Fatal(p, err)
	}
}
