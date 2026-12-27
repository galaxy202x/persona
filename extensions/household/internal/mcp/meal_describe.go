package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/ops"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona/sdk/go/ext"
)

// WithLocale is called before publishing the handler. The host's empty
// locale selects Simplified Chinese, as in the original household tools.
func (h *ExtHandler) WithLocale(locale string) *ExtHandler {
	h.locale = locale
	return h
}

func (h *ExtHandler) toolError(err error) *ext.Error {
	result := classifyError(err)
	var problem model.MealProblem
	if errors.As(err, &problem) {
		result.Message = model.MealText(h.locale, string(problem))
	}
	return result
}

// Describe executes the same operation against a checked copy. Checking
// restores typed relation arrays after the JSON round trip. The action
// recomputes the preview under the store's lock at confirmation time.
func (h *ExtHandler) describeMealWrite(b *kernel.Base, tool Tool, raw json.RawMessage, now time.Time) (string, error) {
	copy, err := cloneBase(b)
	if err != nil {
		return "", err
	}
	if err := copy.Check(); err != nil {
		return "", err
	}
	value, err := tool.Run(env{b: copy, loc: h.loc, now: now}, raw)
	if err != nil {
		return "", err
	}
	return mealSummary(h.locale, value)
}

func mealSummary(locale string, value any) (string, error) {
	tr := func(key string, pairs ...string) string { return model.MealText(locale, key, pairs...) }
	amount := func(q rules.Quantity, unit string) string { return q.String() + " " + unit }
	var lines []string
	switch result := value.(type) {
	case rules.RecipeSheet:
		lines = append(lines, tr("approve_amounts", "{recipe}", strconv.Quote(result.Name)))
		for _, row := range result.Ingredients {
			lines = append(lines, fmt.Sprintf("• %q · %s", row.Name, amount(row.Amount, row.Unit)))
		}
	case ops.ShoppingResult:
		lines = append(lines, tr("approve_shop", "{from}", string(result.From), "{through}", string(result.Through)))
		for _, row := range result.Added {
			lines = append(lines, fmt.Sprintf("• %q · %s · %s", row.Name, amount(row.Amount, row.Unit), tr("deadline", "{date}", string(row.FirstNeeded))))
		}
		lines = append(lines, tr("shop_note"))
	case ops.CookResult:
		lines = append(lines, tr("approve_cook", "{meal}", strconv.Quote(result.Name), "{recipe}", strconv.Quote(result.RecipeName), "{date}", string(result.Date)))
		for _, row := range result.Ingredients {
			left := tr("remaining", "{value}", amount(row.Remaining, row.Unit))
			lines = append(lines, fmt.Sprintf("• %q · −%s · %s", row.Name, amount(row.Used, row.Unit), left))
		}
	default:
		return "", model.MealProblem("unavailable")
	}
	text := strings.Join(lines, "\n")
	if utf8.RuneCountInString(text) > maxDescribeRunes {
		return "", model.Conflict(model.MealProblem("approval_long"))
	}
	return text, nil
}
