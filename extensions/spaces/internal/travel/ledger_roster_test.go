package travel

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/settle"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func appendMembers(names ...string) LedgerEdit {
	return LedgerEdit{Travelers: &TravelerEdit{Append: names}}
}

func renameMember(member int, name string) LedgerEdit {
	return LedgerEdit{Travelers: &TravelerEdit{Rename: &TravelerRename{Member: member, Name: name}}}
}

func TestRosterChangesPreserveEarlierAllocationsAndReceipts(t *testing.T) {
	f := makeTrip(t, "UTC")
	a := f.add(t, "plan", "Rail", map[string]any{"cost": 10.0})
	b := f.add(t, "plan", "Refund", map[string]any{"cost": -4.0})
	c := f.add(t, "plan", "Walk", map[string]any{"cost": 6.0})
	applyCosts(t, f, setupGroup())
	fixedSplit := assignment(b, 2, settle.Fixed)
	fixedSplit.Shares = []settle.Share{{Member: 2, Amount: "3.50"}, {Member: 3, Amount: "0.50"}}
	weighted := assignment(c, 1, settle.Weighted)
	weighted.Shares = []settle.Share{{Member: 1, Weight: 3}, {Member: 3, Weight: 1}}
	applyCosts(t, f, LedgerEdit{Assignments: []ExpenseEdit{assignment(a, 1, settle.Equal), fixedSplit, weighted}})
	pay := LedgerEdit{Repayment: &settle.Payment{From: 2, To: 1, Amount: "1"}}
	applyCosts(t, f, pay)
	before := viewExpenses(t, f)
	preview := previewCosts(t, f, appendMembers("D", "E"))
	if preview.Roster == nil || preview.Roster.Current != 3 || preview.Roster.Proposed != 5 || preview.Roster.EarlierShared != 3 || preview.Roster.Receipts != 1 {
		t.Fatal(preview.Roster)
	}
	if _, err := f.open(t).ApplyCosts(appendMembers("D"), preview.Token, fixed); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	added := applyCosts(t, f, appendMembers("D", "E"))
	if !reflect.DeepEqual(added.Roster, preview.Roster) {
		t.Fatal(added)
	}
	after := viewExpenses(t, f)
	if !slices.Equal(before.Account.Balances, after.Account.Balances[:3]) || !slices.Equal(before.Payments, after.Payments) || after.Visible != before.Visible {
		t.Fatal(after)
	}
	for _, id := range []string{a, b, c} {
		from, to := entryFor(before, id), entryFor(after, id)
		if !slices.Equal(from.Portions, to.Portions[:3]) || to.Portions[3].Amount != "0.00" || to.Portions[4].Amount != "0.00" {
			t.Fatal(from, to)
		}
	}
	if len(entryFor(after, a).Rule.Shares) != 3 {
		t.Fatal("old equal split was not pinned")
	}
	for _, n := range []int{4, 5} {
		out, err := f.open(t).Statement(n)
		if err != nil || out.Count != 0 || out.Net != "0.00" {
			t.Fatal(out, err)
		}
	}
	correction := applyCosts(t, f, renameMember(1, "Original payer"))
	if correction.Account.Balances[0].Name != "Original payer" || correction.Account.Balances[0].Net != before.Account.Balances[0].Net ||
		!slices.Equal(before.Payments, correction.Payments) {
		t.Fatal(correction)
	}
	extra := f.add(t, "plan", "New activity", map[string]any{"cost": 15.0})
	applyCosts(t, f, LedgerEdit{Assignments: []ExpenseEdit{assignment(extra, 4, settle.Equal)}})
	late, err := f.open(t).Statement(4)
	if err != nil || late.Count != 1 || late.Rows[0].Share != "3.00" || late.Paid != "15.00" || late.Net != "12.00" {
		t.Fatal(late, err)
	}
}

func TestTravelersKeepPriceChecksAndPreserveOtherTrips(t *testing.T) {
	f := makeTrip(t, "UTC")
	own := f.add(t, "plan", "Fare", map[string]any{"cost": 12.0})
	applyCosts(t, f, setupGroup())
	applyCosts(t, f, LedgerEdit{Assignments: []ExpenseEdit{assignment(own, 1, settle.Equal)}})
	otherID := f.add(t, "trip", "Separate", map[string]any{})
	other := &fixture{b: f.b, sp: f.sp, id: otherID}
	if err := other.open(t).Configure(fixed, Setup{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	id := other.add(t, "plan", "Other price", map[string]any{"cost": 8.0})
	applyCosts(t, other, setupGroup())
	applyCosts(t, other, LedgerEdit{Assignments: []ExpenseEdit{assignment(id, 2, settle.Equal)}})
	untouched := viewExpenses(t, other)
	prior := previewCosts(t, f, appendMembers("D"))
	f.edit(t, own, map[string]any{"cost": 18.0})
	if _, err := f.open(t).ApplyCosts(appendMembers("D"), prior.Token, fixed); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	applyCosts(t, f, appendMembers("D"))
	if got := entryFor(viewExpenses(t, f), own); got.Status != PriceChanged || got.Previous != "12" || got.Price != "18" {
		t.Fatal(got)
	}
	if !reflect.DeepEqual(untouched, viewExpenses(t, other)) {
		t.Fatal("other trip was rewritten")
	}
}

func TestLateJoinerDoesNotShareRestoredBookings(t *testing.T) {
	f := makeTrip(t, "UTC")
	id := importFile(t, f, invitation(meeting("old", "Original booking", 1, trainTimes))).Changed[0].PlanID
	f.edit(t, id, map[string]any{"cost": 30.0})
	applyCosts(t, f, setupGroup())
	applyCosts(t, f, LedgerEdit{Assignments: []ExpenseEdit{assignment(id, 2, settle.Equal)}})
	importFile(t, f, invitation("BEGIN:VEVENT\nUID:old\nSEQUENCE:2\nSTATUS:CANCELLED\nEND:VEVENT"))
	if result := applyCosts(t, f, appendMembers("D")); result.Roster.Canceled != 1 {
		t.Fatal(result)
	}
	applyCosts(t, f, renameMember(2, "Renamed"))
	canceled, err := f.open(t).CanceledBookings()
	if err != nil || len(canceled) != 1 {
		t.Fatal(canceled, err)
	}
	if _, err := f.open(t).RestoreBooking(fixed, id, canceled[0].RestoreToken); err != nil {
		t.Fatal(err)
	}
	got := viewExpenses(t, f)
	if got.Account.Balances[3].Share != "0.00" || got.Account.Balances[1].Net != "20.00" || got.Group.Names[1] != "Renamed" {
		t.Fatal(got)
	}
}

func TestTravelerEditsRejectInvalidAndPartialRewrites(t *testing.T) {
	f := makeTrip(t, "UTC")
	one := f.add(t, "plan", "One", map[string]any{"cost": 10})
	two := f.add(t, "plan", "Two", map[string]any{"cost": 12})
	if _, err := f.open(t).PreviewCosts(appendMembers("D"), fixed); !errors.Is(err, ErrLedgerSetup) {
		t.Fatal(err)
	}
	applyCosts(t, f, setupGroup())
	applyCosts(t, f, LedgerEdit{Assignments: []ExpenseEdit{assignment(one, 1, settle.Equal), assignment(two, 2, settle.Equal)}})
	mixed := appendMembers("D")
	mixed.Void = 1
	both := appendMembers("D")
	both.Travelers.Rename = &TravelerRename{Member: 1, Name: "Renamed"}
	for _, edit := range []LedgerEdit{mixed, both, appendMembers(), appendMembers("A"), appendMembers("d", "D"), appendMembers(" name"), appendMembers("B\nline"), renameMember(4, "No"), renameMember(1, "A"), renameMember(1, "b"), renameMember(0, "Unknown")} {
		before := snapshot(t, f)
		if _, err := f.open(t).PreviewCosts(edit, fixed); err == nil || before != snapshot(t, f) {
			t.Fatal(edit, err)
		}
	}
	f.edit(t, two, map[string]any{assignmentField: "broken"})
	before := snapshot(t, f)
	change := appendMembers("D")
	if _, err := f.open(t).PreviewCosts(change, fixed); !errors.Is(err, ErrLedgerData) {
		t.Fatal(err)
	}
	token := ledgerToken(viewExpenses(t, f).Revision, change)
	if _, err := f.open(t).ApplyCosts(change, token, fixed); !errors.Is(err, ErrLedgerData) || before != snapshot(t, f) {
		t.Fatal("partial rebind", err)
	}
}

func TestRenamedCostFieldsRemainUsableAfterLastGroupDeletion(t *testing.T) {
	for _, withPlan := range []bool{false, true} {
		f := makeTrip(t, "UTC")
		applyCosts(t, f, setupGroup())
		if withPlan {
			id := f.add(t, "plan", "Original", map[string]any{"cost": 30.0})
			applyCosts(t, f, LedgerEdit{Assignments: []ExpenseEdit{assignment(id, 1, settle.Equal)}})
		}
		for _, field := range costFields {
			typ := *f.open(t).types[field.kind]
			typ.Props = slices.Clone(typ.Props)
			for i, prop := range typ.Props {
				if prop.Key == field.key {
					typ.Props[i].Name = "Custom " + field.key
				}
			}
			if err := f.sp.PutType(typ, fixed); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.sp.Drop(f.id); err != nil {
			t.Fatal(err)
		}
		f.id = f.add(t, "trip", "Next", map[string]any{})
		if err := f.open(t).Configure(fixed, Setup{Enabled: true}); err != nil {
			t.Fatal(err)
		}
		if previewCosts(t, f, setupGroup()).InstallsFields {
			t.Fatal("replaced owner's schema")
		}
		applyCosts(t, f, setupGroup())
		for _, field := range costFields {
			prop, ok := lookup(f.open(t).types[field.kind], field.key)
			if !ok || prop.Name != "Custom "+field.key {
				t.Fatal(prop)
			}
		}
	}
}

func TestEmptyCustomColumnsDoNotHideUnrelatedText(t *testing.T) {
	f := makeTrip(t, "UTC")
	for _, field := range costFields {
		typ := *f.open(t).types[field.kind]
		typ.Props = append(slices.Clone(typ.Props), kernel.Prop{Key: field.key, Kind: kernel.KindText, Name: "Local " + field.key})
		if err := f.sp.PutType(typ, fixed); err != nil {
			t.Fatal(err)
		}
	}
	if LedgerField(f.sp, f.open(t).types["plan"], assignmentField) {
		t.Fatal("empty custom field hidden")
	}
	f.add(t, "plan", "Local notes", map[string]any{assignmentField: "unrelated"})
	before := snapshot(t, f)
	if _, err := f.open(t).PreviewCosts(setupGroup(), fixed); !errors.Is(err, ErrLedgerFields) || before != snapshot(t, f) {
		t.Fatal(err)
	}
}

func TestRosterHistoryPreservesEachTravelersExactPosition(t *testing.T) {
	seen := map[string]bool{}
	for seed := uint64(1); seed <= 12; seed++ {
		seedSeen := map[string]bool{}
		gen := rand.New(rand.NewPCG(42638, seed))
		f := makeTrip(t, "UTC")
		applyCosts(t, f, setupGroup())
		// Store the original signed integer shares for each confirmed plan
		// independently of any subsequent changes to the group.
		expected := map[string][]string{}
		for step := range 21 {
			prior := viewExpenses(t, f)
			count := len(prior.Group.Names)
			if step%3 == 0 {
				price := float64(gen.IntN(501)-250) / 100
				id := f.add(t, "plan", fmt.Sprintf("Trip %d", step), map[string]any{"cost": price})
				payer := 1 + gen.IntN(count)
				applyCosts(t, f, LedgerEdit{Assignments: []ExpenseEdit{assignment(id, payer, settle.Equal)}})
				for _, part := range entryFor(viewExpenses(t, f), id).Portions {
					expected[id] = append(expected[id], part.Amount)
				}
				seen["charge"] = true
				seedSeen["charge"] = true
			} else if step%3 == 1 {
				applyCosts(t, f, appendMembers(fmt.Sprintf("Traveler %d", step)))
				seen["join"] = true
				seedSeen["join"] = true
			} else {
				n := 1 + gen.IntN(count)
				applyCosts(t, f, renameMember(n, fmt.Sprintf("Corrected %d", step)))
				seen["rename"] = true
				seedSeen["rename"] = true
			}
			var restored kernel.Base
			if err := json.Unmarshal([]byte(mustEncodeLedger(t, f.b)), &restored); err != nil {
				t.Fatal(err)
			}
			if err := restored.Check(); err != nil {
				t.Fatal(err)
			}
			f.b = &restored
			f.sp = restored.Spaces[0]
			ledger := viewExpenses(t, f)
			for id, original := range expected {
				line := entryFor(ledger, id)
				if line.Status != Shared || len(line.Portions) != len(ledger.Group.Names) {
					t.Fatal(seed, step, id, line)
				}
				for i, share := range line.Portions {
					expectedAmount := "0.00"
					if i < len(original) {
						expectedAmount = original[i]
					}
					if share.Amount != expectedAmount {
						t.Fatal(seed, step, id, share)
					}
				}
			}
			for i, balance := range ledger.Account.Balances {
				member, err := f.open(t).Statement(i + 1)
				if err != nil || member.Net != balance.Net || member.Share != balance.Share || member.Paid != balance.Paid {
					t.Fatal(seed, step, balance, err)
				}
				for _, row := range member.Rows {
					if !strings.HasPrefix(row.Title, "Trip ") || len(expected[row.PlanID]) <= i {
						t.Fatal("unrelated plan on statement", row)
					}
				}
			}
		}
		for _, event := range []string{"charge", "join", "rename"} {
			if !seedSeen[event] {
				t.Fatalf("seed %d did not exercise %s", seed, event)
			}
		}
	}
	for _, event := range []string{"join", "charge", "rename"} {
		if !seen[event] {
			t.Fatal(event)
		}
	}
}
