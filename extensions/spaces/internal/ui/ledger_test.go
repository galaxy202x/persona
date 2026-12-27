package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/settle"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona/sdk/go/wire"
)

func changeGroup(t *testing.T, a *App, s state, change func(travel.Ledger) travel.LedgerEdit) {
	t.Helper()
	err := a.st.Update(func(b *kernel.Base, now time.Time) error {
		trip, err := travel.Open(b.Spaces[0], s.E)
		if err != nil {
			return err
		}
		ledger, err := trip.Expenses()
		if err != nil {
			return err
		}
		edit := change(ledger)
		preview, err := trip.PreviewCosts(edit, now)
		if err != nil {
			return err
		}
		_, err = trip.ApplyCosts(edit, preview.Token, now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func ledgerFixture(t *testing.T, a *App, s state, visible bool, names []string) {
	t.Helper()
	changeGroup(t, a, s, func(travel.Ledger) travel.LedgerEdit {
		places := 2
		return travel.LedgerEdit{Setup: &travel.LedgerSetup{Names: names, Places: &places, Locale: "en", Visible: visible}}
	})
}

func expenseRows(ledger travel.Ledger) travel.LedgerEdit {
	var rows []travel.ExpenseEdit
	for i, e := range ledger.Entries {
		rule := settle.Rule{Method: settle.Equal, Payer: i%len(ledger.Group.Names) + 1}
		if e.Price == "" {
			rule = settle.Rule{Method: "personal"}
		}
		rows = append(rows, travel.ExpenseEdit{PlanID: e.PlanID, Rule: rule})
	}
	return travel.LedgerEdit{Assignments: rows}
}

func TestGroupCostsStayHiddenUntilExplicitlyShown(t *testing.T) {
	a, plain := travelStore(t, 0)
	s := enableTravel(t, a, plain)
	s.J.Tab = "costs"
	before := tripView(t, a, s, 18, "en")
	ledgerFixture(t, a, s, false, []string{"Traveler One", "Traveler Two"})
	changeGroup(t, a, s, expenseRows)
	hidden := tripView(t, a, s, 18, "en")
	if viewText(before) != viewText(hidden) || strings.Contains(viewText(hidden), "Traveler One") {
		t.Fatal("silent change to Costs")
	}
	entry := tripView(t, a, plain, 18, "en")
	raw, err := json.Marshal(entry)
	if err != nil || strings.Contains(string(raw), "spaces-cost-v1/") || strings.Contains(string(raw), "Traveler Two") {
		t.Fatal("internal field on the entry", err)
	}
	show := true
	toggle := func(travel.Ledger) travel.LedgerEdit { return travel.LedgerEdit{Visible: &show} }
	changeGroup(t, a, s, toggle)
	for _, lang := range []string{"en", "ja", "zh-Hans"} {
		for _, version := range []int{1, 18} {
			view := tripView(t, a, s, version, lang)
			if !view.NoCache || !strings.Contains(viewText(view), "Traveler One") || !strings.Contains(viewText(view), travel.Label(lang, "ledger.people")) {
				t.Fatalf("%s version %d missing private balances", lang, version)
			}
			for _, section := range view.Sections {
				if section.Title == travel.Label(lang, "ledger.transfers") {
					for _, row := range section.Items {
						if row.Action != nil {
							t.Fatal("suggestion offered a payment action")
						}
					}
				}
			}
		}
	}
	show = false
	changeGroup(t, a, s, toggle)
	if viewText(tripView(t, a, s, 18, "en")) != viewText(before) {
		t.Fatal("hiding the summary changed the existing layout")
	}
}

func TestCostReviewAndSettlementRenderForEveryLocale(t *testing.T) {
	a, s := travelStore(t, 0)
	s = enableTravel(t, a, s)
	s.J.Tab = "costs"
	dump := func(label string, view *wire.View) {
		if target := os.Getenv("SPACES_COST_REVIEW_DIR"); target != "" {
			raw, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(target, label+".json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	dump("before", tripView(t, a, s, 18, "en"))
	ledgerFixture(t, a, s, true, []string{"Traveler A", "Traveler B", "Traveler C"})
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		view := tripView(t, a, s, 18, lang)
		if !view.NoCache || strings.Contains(viewText(view), "Traveler A") || strings.Contains(viewText(view), travel.Label(lang, "ledger.transfers")) {
			t.Fatal("unfinished allocation showed a balance")
		}
		dump(lang+"-review", view)
	}
	changeGroup(t, a, s, expenseRows)
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		view := tripView(t, a, s, 18, lang)
		if !view.NoCache || !strings.Contains(viewText(view), travel.Label(lang, "ledger.transfers")) {
			t.Fatalf("%s: %s", lang, viewText(view))
		}
		dump(lang+"-split", view)
	}
	for range 2 {
		changeGroup(t, a, s, func(ledger travel.Ledger) travel.LedgerEdit {
			return travel.LedgerEdit{Repayment: &ledger.Account.Suggestions[0]}
		})
	}
	v := tripView(t, a, s, 18, "en")
	if strings.Contains(viewText(v), travel.Label("en", "ledger.transfers")) || !strings.Contains(viewText(v), travel.Label("en", "ledger.square")) {
		t.Fatal(viewText(v))
	}
	dump("settled", v)
}
