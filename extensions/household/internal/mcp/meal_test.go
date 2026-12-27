package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/imports"
	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/ops"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

type plannedHome struct {
	item, recipe, meal string
}

func seedMenu(t *testing.T, h *ExtHandler) plannedHome {
	t.Helper()
	var ids plannedHome
	err := h.st.Update(func(b *kernel.Base, now time.Time) error {
		makeRow := func(kind, title string, values map[string]any) (string, error) {
			e, err := ops.Save(b, kernel.EntityInput{Type: kind, Title: &title, Values: values}, now, h.loc)
			if err != nil {
				return "", err
			}
			return e.ID, nil
		}
		var err error
		ids.item, err = makeRow(model.TItem, "Stock label", map[string]any{"unit": "kg", "qty": .5, "note": "Private location"})
		if err != nil {
			return err
		}
		ids.recipe, err = makeRow(model.TRecipe, "Meal {date}", map[string]any{"needs": []string{ids.item}, "note": "Private instructions"})
		if err != nil {
			return err
		}
		ids.meal, err = makeRow(model.TMeal, "Breakfast", map[string]any{"recipe": []string{ids.recipe}, "date": string(model.DayOf(now, h.loc)), "slot": model.Slots[0]})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

type mealReadResult struct {
	Revision string `json:"revision"`
	Complete bool   `json:"complete"`
	CanShop  bool   `json:"can_shop"`
	CanCook  bool   `json:"can_cook"`
}

func readMenu(t *testing.T, h *ExtHandler, raw string) mealReadResult {
	t.Helper()
	result, err := callExt(t, h, "call", wire.MCPToolCallParams{Contribution: "household_meal_suggest", Args: wire.MCPToolArguments(raw)})
	if err != nil {
		t.Fatal(err)
	}
	body := result.(wire.MCPToolCallResult).Text
	var got mealReadResult
	if json.Unmarshal([]byte(body), &got) != nil || len(got.Revision) != 64 || strings.Contains(body, "Private ") {
		t.Fatal(body)
	}
	return got
}

func mealWrite(t *testing.T, h *ExtHandler, method, raw, id string) (string, error) {
	t.Helper()
	var result any
	var err error
	if method == "do" {
		result, err = callExt(t, h, method, wire.MCPToolDoParams{Contribution: mealUpdate, Args: wire.MCPToolArguments(raw), RequestID: wire.MCPToolRequestID(id)})
	} else {
		result, err = callExt(t, h, method, wire.MCPToolCallParams{Contribution: mealUpdate, Args: wire.MCPToolArguments(raw)})
	}
	if err != nil {
		return "", err
	}
	if method == "describe" {
		return result.(wire.MCPToolDescribeResult).Summary, nil
	}
	return result.(wire.MCPToolCallResult).Text, nil
}

func setAmountArgs(ids plannedHome, rev string, n float64) string {
	return fmt.Sprintf(`{"action":"set_amounts","recipe_id":%q,"revision":%q,"ingredients":[{"item_id":%q,"unit":"kg","amount":%v}]}`, ids.recipe, rev, ids.item, n)
}

func TestMealToolApprovesAndPersistsExactlyOneCookAcrossRestarts(t *testing.T) {
	h, dir, notifications := newTestHandler(t, false)
	ids := seedMenu(t, h)
	recipe := fmt.Sprintf(`{"recipe_id":%q}`, ids.recipe)
	read := readMenu(t, h, recipe)
	if read.Complete {
		t.Fatal("invented portion")
	}
	set := setAmountArgs(ids, read.Revision, .125)
	if _, err := mealWrite(t, h, "call", set, ""); err == nil {
		t.Fatal("write accepted by read method")
	}
	for _, tc := range []struct{ lang, word string }{{"en-US", "Replace"}, {"zh-Hans", "替换"}, {"ja-JP", "置き換える"}} {
		h.WithLocale(tc.lang)
		message, err := mealWrite(t, h, "describe", set, "")
		if err != nil || !strings.Contains(message, tc.word) || !strings.Contains(message, "0.125") || !strings.Contains(message, "Meal {date}") || strings.Contains(message, "Private") {
			t.Fatalf("%s %q %v", tc.lang, message, err)
		}
	}
	if readMenu(t, h, recipe) != read || notifications.Load() != 0 {
		t.Fatal("approval changed records")
	}
	if _, err := mealWrite(t, h, "do", set, "save-1"); err != nil {
		t.Fatal(err)
	}
	selected := fmt.Sprintf(`{"meal_id":%q}`, ids.meal)
	plan := readMenu(t, h, selected)
	if !plan.Complete || !plan.CanCook || plan.CanShop {
		t.Fatal(plan)
	}
	cook := fmt.Sprintf(`{"action":"cook","meal_id":%q,"revision":%q}`, ids.meal, plan.Revision)
	message, err := mealWrite(t, h, "describe", cook, "")
	if err != nil || !strings.Contains(message, "0.375") || !strings.Contains(message, "0.125") || !strings.Contains(message, "残り") {
		t.Fatal(message, err)
	}
	if readMenu(t, h, selected) != plan || notifications.Load() != 1 {
		t.Fatal("preview consumed food")
	}
	first, err := mealWrite(t, h, "do", cook, "cook-1")
	if err != nil || !strings.Contains(first, `"remaining":0.375`) || notifications.Load() != 2 {
		t.Fatal(first, err)
	}
	restart := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, func() { notifications.Add(1) }).WithLocale("en")
	again, err := mealWrite(t, restart, "do", cook, "cook-1")
	if err != nil || first != again || notifications.Load() != 2 {
		t.Fatal("receipt replay", again, err)
	}
	if _, err := mealWrite(t, restart, "do", cook, "cook-2"); extCode(err) != "conflict" {
		t.Fatal(err)
	}
	if _, err := mealWrite(t, restart, "do", set, "cook-1"); extCode(err) != "conflict" {
		t.Fatal(err)
	}
	if err := restart.st.View(func(b *kernel.Base) error {
		home := model.Load(space(b), shanghai)
		if len(home.Items) != 1 || home.Items[0].Qty != .375 || home.Meals[0].Status != model.MealDone || len(home.Amounts) != 1 {
			t.Fatal(home)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMealShoppingApprovalAndStalePlans(t *testing.T) {
	h, _, notifications := newTestHandler(t, false)
	h.WithLocale("en")
	ids := seedMenu(t, h)
	recipe := fmt.Sprintf(`{"recipe_id":%q}`, ids.recipe)
	set := func(n float64, request string) {
		args := setAmountArgs(ids, readMenu(t, h, recipe).Revision, n)
		if _, err := mealWrite(t, h, "do", args, request); err != nil {
			t.Fatal(err)
		}
	}
	set(2, "amount-1")
	makeShop := func() string {
		plan := readMenu(t, h, `{"days":7}`)
		if !plan.CanShop || plan.CanCook {
			t.Fatal(plan)
		}
		return fmt.Sprintf(`{"action":"shop","days":7,"revision":%q}`, plan.Revision)
	}
	stale := makeShop()
	preview, err := mealWrite(t, h, "describe", stale, "")
	if err != nil || !strings.Contains(preview, "1.5") || !strings.Contains(preview, "Stock label") {
		t.Fatal(preview, err)
	}
	set(1, "amount-2")
	if _, err := mealWrite(t, h, "do", stale, "shop-1"); extCode(err) != "conflict" || !strings.Contains(err.Error(), "changed") {
		t.Fatal(err)
	}
	if notifications.Load() != 2 {
		t.Fatal("stale call persisted")
	}
	approved := makeShop()
	for _, locale := range []string{"en", "ja", "zh-Hans"} {
		h.WithLocale(locale)
		msg, err := mealWrite(t, h, "describe", approved, "")
		if err != nil || !strings.Contains(msg, "0.5") || !strings.Contains(msg, model.MealText(locale, "shop_note")) {
			t.Fatal(msg, err)
		}
	}
	result, err := mealWrite(t, h, "do", approved, "shop-2")
	if err != nil || !strings.Contains(result, `"amount":0.5`) {
		t.Fatal(result, err)
	}
	if readMenu(t, h, `{"days":7}`).CanShop || readMenu(t, h, fmt.Sprintf(`{"meal_id":%q}`, ids.meal)).CanCook {
		t.Fatal("pending amounts changed stock")
	}
	if _, err := mealWrite(t, h, "do", approved, "shop-3"); extCode(err) != "conflict" || notifications.Load() != 3 {
		t.Fatal(err)
	}
}

func TestMealCommandsRejectAmbiguousArgumentsBeforeWrites(t *testing.T) {
	h, _, changes := newTestHandler(t, false)
	rev := strings.Repeat("b", 64)
	for _, raw := range []string{
		`{"days":0}`, `{"days":15}`, `{"days":1,"limit":3}`, `{"recipe_id":"r","meal_id":"m"}`,
		`{"days":7,"days":8}`, `{"days":1,"meal_id":null}`, `{"Meal_ID":"r"}`, `{"recipe_id":""}`,
		`{"days":1.5}`, `{"item_id":"e1"}`, `{"days":1,"meal_id":"e2"}`,
	} {
		if _, err := callExt(t, h, "call", wire.MCPToolCallParams{Contribution: "household_meal_suggest", Args: wire.MCPToolArguments(raw)}); extCode(err) != "invalid_params" {
			t.Fatal(raw, err)
		}
	}
	for i, raw := range []string{
		`{}`, `{"action":"shop","days":3}`, `{"revision":"X","action":"shop"}`,
		`{"revision":"X","action":"shop","action":"cook","days":2}`,
		`{"revision":"X","action":"cook","meal_id":"e2","days":1}`,
		`{"revision":"X","action":"shop","days":2,"ingredients":[]}`,
		`{"revision":"X","action":"set_amounts","recipe_id":"e3","ingredients":[{"item_id":"e1","unit":"kg","amount":2,"amou\u006et":1}]}`,
		`{"revision":"X","action":"set_amounts","recipe_id":"e3","ingredients":[null]}`,
		`{"revision":"X","action":"set_amounts","recipe_id":"e3","ingredients":[{"item_id":"e1","unit":"kg","amount":2,"price":1}]}`,
		`{"revision":"X","action":"cook","recipe_id":"e1","meal_id":"m"}`,
		`{"revision":"X","action":"not_a_meal","meal_id":"m"}`,
	} {
		args := strings.ReplaceAll(raw, "X", rev)
		for _, method := range []string{"describe", "do"} {
			if _, err := mealWrite(t, h, method, args, fmt.Sprintf("reject-%d", i)); extCode(err) != "invalid_params" {
				t.Fatal(args, method, err)
			}
		}
	}
	if changes.Load() != 0 {
		t.Fatal("unexpected write")
	}
}

func TestMealApprovalNeverTruncatesDeductions(t *testing.T) {
	p := rules.RecipeSheet{Name: "Title"}
	for range rules.MaxRecipeItems {
		p.Ingredients = append(p.Ingredients, rules.Ingredient{Name: strings.Repeat("item", 30), Unit: "kg", Amount: 100})
	}
	if text, err := mealSummary("en", p); err == nil || text != "" {
		t.Fatal("partial list shown for approval")
	}
}
