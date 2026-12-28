package mcp

import (
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/ops"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
)

// The wire allows 2,000 characters. The Assistant write card only uses
// the first 500 runes after trimming. A detailed approval is indivisible.
const assistantSummaryLimit = 500

func visibleApproval(summary, tooLong string) (string, error) {
	summary = strings.TrimSpace(summary)
	if summary == "" || !utf8.ValidString(summary) || utf8.RuneCountInString(summary) > assistantSummaryLimit {
		return "", model.Conflict(model.MealProblem(tooLong))
	}
	return summary, nil
}

// These receipts enumerate effects that the owner must be able to see
// in full. Both the description and the Assistant's storage transaction
// use this exact renderer. Other operations retain their own descriptions.
func batchSummary(locale string, value any) (string, error) {
	switch result := value.(type) {
	case ops.CheckoutReceipt:
		return checkoutSummary(locale, result.Plan)
	case ops.SupplyReceipt:
		return supplySummary(locale, result)
	case ops.StocktakeReceipt:
		return stocktakeSummary(locale, result)
	case ops.AssignedRoster:
		return rosterSummary(locale, result)
	case rules.RecipeSheet, ops.ShoppingResult, ops.MenuResult, ops.CookResult:
		return mealSummary(locale, result)
	default:
		return "", nil
	}
}

type checkoutFit struct {
	Limit      int  `json:"limit"`
	Characters int  `json:"characters"`
	Fits       bool `json:"fits"`
	Prefix     int  `json:"fitting_prefix_lines"`
}

type checkoutPreview struct {
	rules.Checkout
	Approval checkoutFit `json:"approval"`
}

func previewDelivery(home *model.Home, today model.Day, lines []rules.Delivery, locale string) (checkoutPreview, error) {
	plan, err := rules.PlanCheckout(home, today, lines)
	if err != nil {
		return checkoutPreview{}, err
	}
	text := checkoutText(locale, plan)
	fit := checkoutFit{Limit: assistantSummaryLimit, Characters: utf8.RuneCountInString(strings.TrimSpace(text))}
	if _, err := visibleApproval(text, "checkout_long"); err == nil {
		fit.Fits = true
		fit.Prefix = len(lines)
	} else {
		// A smaller batch can change a combined stock amount or remove
		// its row. Measure the real projection of each candidate prefix.
		// Never return a write token for a smaller, unreviewed selection.
		for n := len(lines) - 1; n > 0; n-- {
			smaller, err := rules.PlanCheckout(home, today, lines[:n])
			if err != nil {
				return checkoutPreview{}, err
			}
			if _, err := checkoutSummary(locale, smaller); err == nil {
				fit.Prefix = n
				break
			}
		}
	}
	return checkoutPreview{Checkout: plan, Approval: fit}, nil
}
