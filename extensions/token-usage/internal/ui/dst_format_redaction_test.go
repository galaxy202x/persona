package ui

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestDetailCSVMatchesSummaryAcrossMidnightDST(t *testing.T) {
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatal(err)
	}
	// 2024-03-10 skips 00:00..00:59 in America/Havana.
	// At 2024-03-16 00:30, a 7-day window is 2024-03-10..2024-03-16; 2024-03-09 is the 8th day (excluded).
	now := time.Date(2024, time.March, 16, 0, 30, 0, 0, havana)
	st := store.Open("")
	day8 := time.Date(2024, time.March, 9, 12, 0, 0, 0, havana).Unix()
	day7 := time.Date(2024, time.March, 10, 12, 0, 0, 0, havana).Unix()
	if _, err := st.Merge("m-a", []store.Bucket{
		{Minute: day8, Model: "old-model", Input: 500, Requests: 1},
		{Minute: day7, Model: "in-window", Input: 200, Requests: 1},
	}, havana); err != nil {
		t.Fatal(err)
	}

	a := New(st, budget.Open(""), hub.New("http://hub.example", "tok", nil), func() time.Time { return now }, func() *time.Location { return havana })
	v := render(t, a, `{"tab":"detail","days":7,"csv":true}`)
	code, ok := csvOf(v)
	if !ok {
		t.Fatal("missing CSV component")
	}
	if code.Path != "token-usage-2024-03-10-2024-03-16.csv" {
		t.Fatalf("CSV path = %q, want token-usage-2024-03-10-2024-03-16.csv", code.Path)
	}
	if strings.Contains(code.Text, "2024-03-09") || strings.Contains(code.Text, "old-model") {
		t.Fatalf("CSV included 8th day across midnight DST boundary:\n%s", code.Text)
	}
	if !strings.Contains(code.Text, "2024-03-10") || !strings.Contains(code.Text, "in-window") {
		t.Fatalf("CSV missing 7th day in window:\n%s", code.Text)
	}
}

func TestCSVRowsIgnoresMalformedDates(t *testing.T) {
	st := &store.State{Format: 2, Days: []store.Day{
		{Date: "2026-11-12", Machine: "m-a", Buckets: []store.Bucket{{Model: "alpha", Input: 100, Requests: 1}}},
		{Date: "2026-11-12-junk", Machine: "m-a", Buckets: []store.Bucket{{Model: "bad", Input: 999, Requests: 1}}},
	}}
	rows := csvRows(st, pageState{Days: 7}, fixedNow(), loc, enTexts)
	if len(rows) != 1 || rows[0][0] != "2026-11-12" || rows[0][2] != "alpha" {
		t.Fatalf("malformed date leaked into CSV rows: %+v", rows)
	}
}

func TestFormatTokensMinInt64AndExactRatioTone(t *testing.T) {
	if got := formatTokens(math.MinInt64); got != "-9223372T" {
		t.Fatalf("formatTokens(MinInt64) = %q, want -9223372T", got)
	}
	// 1 token below limit (>2^53): must not show danger (limit reached).
	if _, tone := formatRatio(1<<53, (1<<53)+1); tone != "caution" {
		t.Fatalf("formatRatio(1<<53, 1<<53+1) tone = %q, want caution", tone)
	}
	// Strictly below 80% (>2^53): must stay positive, not caution.
	if _, tone := formatRatio(7205759403792794, 9007199254740993); tone != "positive" {
		t.Fatalf("formatRatio(below 80%%) tone = %q, want positive", tone)
	}
}

func TestUIRedactsHostPathsAndLocalizesBudgetAndUsageErrors(t *testing.T) {
	dir := t.TempDir()
	secret := "corrupt_secret_field_marker"
	if err := os.WriteFile(filepath.Join(dir, "budgets.json"), []byte(`{"format":1,"`+secret+`":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "usage.json"), []byte(`{"format":2,"`+secret+`":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Corrupt budgets.json rendered in both zh-Hans and en locales.
	aBadBudget := New(filledStore(), budget.Open(dir), hub.New("http://hub.example", "tok", nil), fixedNow, func() *time.Location { return loc })
	for _, locale := range []string{"zh-Hans", "en"} {
		v := renderLocale(t, aBadBudget, locale, `{"tab":"budget"}`)
		text := flatten(v)
		if strings.Contains(text, dir) || strings.Contains(text, secret) {
			t.Errorf("locale=%s budget tab leaked host path or raw file content:\n%s", locale, text)
		}
		if locale == "en" && containsHan(text) {
			t.Errorf("en budget tab error contained Chinese characters:\n%s", text)
		}

		resSet, err := aBadBudget.Act(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: locale, Action: "budget-set", Values: map[string]string{"span": budget.Daily, "limit": "1000"},
		}})
		if err != nil {
			t.Fatalf("locale=%s budget-set err: %v", locale, err)
		}
		if strings.Contains(resSet.Toast, dir) || strings.Contains(resSet.Toast, secret) {
			t.Errorf("locale=%s budget-set toast leaked path/content: %q", locale, resSet.Toast)
		}
		if locale == "en" && containsHan(resSet.Toast) {
			t.Errorf("en budget-set toast contained Chinese: %q", resSet.Toast)
		}

		resDel, err := aBadBudget.Act(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: locale, Action: "budget-delete", Values: map[string]string{"span": budget.Daily},
		}})
		if err != nil {
			t.Fatalf("locale=%s budget-delete err: %v", locale, err)
		}
		if strings.Contains(resDel.Toast, dir) || strings.Contains(resDel.Toast, secret) {
			t.Errorf("locale=%s budget-delete toast leaked path/content: %q", locale, resDel.Toast)
		}
		if locale == "en" && containsHan(resDel.Toast) {
			t.Errorf("en budget-delete toast contained Chinese: %q", resDel.Toast)
		}

		// Input validation toast for non-integer limit must still be preserved in both locales.
		resBadInt, err := aBadBudget.Act(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: locale, Action: "budget-set", Values: map[string]string{"span": budget.Daily, "limit": "abc"},
		}})
		if err != nil {
			t.Fatalf("locale=%s budget-set bad int err: %v", locale, err)
		}
		wantInt := zhTexts.errLimitInt
		if locale == "en" {
			wantInt = enTexts.errLimitInt
		}
		if resBadInt.Toast != wantInt {
			t.Errorf("locale=%s bad int toast = %q, want %q", locale, resBadInt.Toast, wantInt)
		}
	}

	// Corrupt usage.json on Page and Card must not leak host path or raw contents in returned error.
	aBadUsage := New(store.Open(dir), budget.Open(""), hub.New("http://hub.example", "tok", nil), fixedNow, func() *time.Location { return loc })
	if _, err := aBadUsage.Page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}}); err == nil {
		t.Fatal("expected Page error on corrupt usage.json")
	} else if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), secret) || containsHan(err.Error()) {
		t.Errorf("Page(en) error leaked path/content or Chinese: %q", err.Error())
	}
	if _, err := aBadUsage.Card(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}}); err == nil {
		t.Fatal("expected Card error on corrupt usage.json")
	} else if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), secret) || containsHan(err.Error()) {
		t.Errorf("Card(en) error leaked path/content or Chinese: %q", err.Error())
	}
}
