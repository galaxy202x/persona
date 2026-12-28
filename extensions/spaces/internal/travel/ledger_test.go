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
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/settle"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func setupGroup() LedgerEdit {
	places := 2
	return LedgerEdit{Setup: &LedgerSetup{Names: []string{"A", "B", "C"}, Places: &places, Locale: "en"}}
}
func assignment(id string, payer int, method settle.Method) ExpenseEdit {
	return ExpenseEdit{PlanID: id, Rule: settle.Rule{Payer: payer, Method: method}}
}
func viewExpenses(t *testing.T, f *fixture) Ledger {
	t.Helper()
	out, err := f.open(t).Expenses()
	if err != nil || out.Revision == "" {
		t.Fatal(out, err)
	}
	return out
}
func previewCosts(t *testing.T, f *fixture, change LedgerEdit) LedgerPreview {
	t.Helper()
	before := snapshot(t, f)
	p, err := f.open(t).PreviewCosts(change, fixed)
	if err != nil || p.Token == "" || before != snapshot(t, f) {
		t.Fatal("invalid preview", p, err)
	}
	return p
}
func applyCosts(t *testing.T, f *fixture, change LedgerEdit) LedgerReceipt {
	t.Helper()
	p := previewCosts(t, f, change)
	r, err := f.open(t).ApplyCosts(change, p.Token, fixed.Add(time.Hour))
	if err != nil {
		t.Fatal(change, err)
	}
	if !reflect.DeepEqual(p.After, r.CostSummary) || !reflect.DeepEqual(r.CostSummary, viewExpenses(t, f).CostSummary) {
		t.Fatal("approval and receipt differ", p.After, r)
	}
	saved := snapshot(t, f)
	if _, err := f.open(t).ApplyCosts(change, p.Token, fixed.Add(time.Hour)); !errors.Is(err, ErrStale) || saved != snapshot(t, f) {
		t.Fatal("replay changed ledger", err)
	}
	return r
}

func TestCostsInstallOnlyOnConfirmationForOneTrip(t *testing.T) {
	f := makeTrip(t, "UTC")
	other := f.add(t, "trip", "Other", map[string]any{})
	first := f.add(t, "plan", "Rail", map[string]any{"cost": 10.0, "note": "private receipt"})
	before := viewExpenses(t, f)
	if before.Configured || before.Visible || before.Ready || before.Pending != 1 || before.Account != nil {
		t.Fatal(before)
	}
	setup := setupGroup()
	preview := previewCosts(t, f, setup)
	if !preview.InstallsFields || !preview.After.Configured || preview.After.Visible || preview.After.Ready {
		t.Fatal(preview)
	}
	altered := setupGroup()
	altered.Setup.Visible = true
	if _, err := f.open(t).ApplyCosts(altered, preview.Token, fixed); !errors.Is(err, ErrStale) {
		t.Fatal("intent changed", err)
	}
	applyCosts(t, f, setup)
	trip := f.open(t)
	if trip.CostsVisible() {
		t.Fatal("visibility was not requested")
	}
	for _, field := range costFields {
		if !LedgerField(f.sp, trip.types[field.kind], field.key) {
			t.Fatal("field not installed", field)
		}
	}
	another, err := Open(f.sp, other)
	if err != nil {
		t.Fatal(err)
	}
	if another.CostsVisible() || text(another.record, ledgerField) != "" {
		t.Fatal("second trip opted in")
	}
	if _, err := trip.PreviewCosts(setup, fixed); !errors.Is(err, ErrLedgerSetup) {
		t.Fatal(err)
	}
	equal := LedgerEdit{Assignments: []ExpenseEdit{assignment(first, 1, settle.Equal)}}
	changed := applyCosts(t, f, equal)
	if changed.Account == nil || changed.Account.Total != "10.00" || changed.Account.Outstanding != "6.66" || !changed.CanRecord {
		t.Fatal(changed)
	}
	line := entryFor(viewExpenses(t, f), first)
	if line.Status != Shared || line.Portions[0].Amount != "3.34" {
		t.Fatal(line)
	}
	if strings.Contains(mustEncodeLedger(t, viewExpenses(t, f)), "private receipt") {
		t.Fatal("note in result")
	}
	visible := true
	toggled := applyCosts(t, f, LedgerEdit{Visible: &visible})
	if !toggled.Visible || !f.open(t).CostsVisible() || !reflect.DeepEqual(changed.Account, toggled.Account) {
		t.Fatal(toggled)
	}
	visible = false
	applyCosts(t, f, LedgerEdit{Visible: &visible})
	if f.open(t).CostsVisible() {
		t.Fatal("visibility did not turn off")
	}
	if text(f.open(t).plans[0], "note") != "private receipt" || f.open(t).Report().Spending.Recorded != "10" {
		t.Fatal("original expense changed")
	}
}

func mustEncodeLedger(t *testing.T, value any) string {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCostReviewBlocksMissingStaleAndMalformedAllocations(t *testing.T) {
	f := makeTrip(t, "UTC")
	a := f.add(t, "plan", "Transfer", map[string]any{"cost": 15.0})
	b := f.add(t, "plan", "Snack", map[string]any{})
	c := f.add(t, "plan", "Odd precision", map[string]any{"cost": 1.234})
	applyCosts(t, f, setupGroup())
	report := viewExpenses(t, f)
	if report.Active != 3 || report.Pending != 3 || entryFor(report, b).Status != PriceMissing || entryFor(report, c).Status != PriceInvalid {
		t.Fatal(report)
	}
	batch := LedgerEdit{Assignments: []ExpenseEdit{assignment(a, 1, settle.Equal), assignment(b, 0, "personal"), assignment(c, 0, "personal")}}
	p := previewCosts(t, f, batch)
	f.edit(t, a, map[string]any{"cost": 30.0})
	if _, err := f.open(t).ApplyCosts(batch, p.Token, fixed); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	applied := applyCosts(t, f, batch)
	if applied.Personal != 2 || applied.Shared != 1 || applied.Missing != 1 || !applied.Ready || applied.Account.Total != "30.00" {
		t.Fatal(applied)
	}
	pay := LedgerEdit{Repayment: &settle.Payment{From: 2, To: 1, Amount: "4"}}
	guard := previewCosts(t, f, pay)
	f.edit(t, a, map[string]any{"cost": 36.0})
	if _, err := f.open(t).ApplyCosts(pay, guard.Token, fixed); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	report = viewExpenses(t, f)
	stale := entryFor(report, a)
	if report.Account != nil || report.Ready || stale.Status != PriceChanged || stale.Previous != "30" || stale.Price != "36" {
		t.Fatal(report)
	}
	if _, err := f.open(t).PreviewCosts(pay, fixed); !errors.Is(err, ErrLedgerReview) {
		t.Fatal(err)
	}
	applyCosts(t, f, LedgerEdit{Assignments: []ExpenseEdit{assignment(a, 1, settle.Equal)}})
	if r := applyCosts(t, f, pay); r.Account.Outstanding != "20.00" || r.Payments[0].Number != 1 {
		t.Fatal(r)
	}
	f.edit(t, a, map[string]any{assignmentField: "invalid stored allocation"})
	if bad := viewExpenses(t, f); entryFor(bad, a).Status != AssignmentInvalid || bad.Account != nil {
		t.Fatal(bad)
	}
	fixedUp := applyCosts(t, f, LedgerEdit{Assignments: []ExpenseEdit{assignment(a, 0, "clear")}})
	if fixedUp.Ready || len(fixedUp.Payments) != 1 {
		t.Fatal(fixedUp)
	}
	if result := applyCosts(t, f, LedgerEdit{Void: 1}); !result.Payments[0].Voided {
		t.Fatal(result)
	}
}

func TestCalendarCancellationPreservesSharesAndActualRepayments(t *testing.T) {
	f := makeTrip(t, "UTC")
	file := invitation(meeting("rail", "Train", 1, trainTimes))
	id := importFile(t, f, file).Changed[0].PlanID
	f.edit(t, id, map[string]any{"cost": 90.0})
	applyCosts(t, f, setupGroup())
	applyCosts(t, f, LedgerEdit{Assignments: []ExpenseEdit{assignment(id, 1, settle.Equal)}})
	applyCosts(t, f, LedgerEdit{Repayment: &settle.Payment{From: 2, To: 1, Amount: "12"}})
	cancel := invitation("BEGIN:VEVENT\nUID:rail\nSEQUENCE:2\nSTATUS:CANCELLED\nEND:VEVENT")
	importFile(t, f, cancel)
	report := viewExpenses(t, f)
	if report.Active != 0 || report.Canceled != 1 || entryFor(report, id).Status != CanceledCost || !report.Ready || report.Account.Total != "0.00" ||
		!slices.Equal(report.Account.Suggestions, []settle.Payment{{From: 1, To: 2, Amount: "12.00"}}) {
		t.Fatal(report)
	}
	archived, err := f.open(t).CanceledBookings()
	if err != nil || len(archived) != 1 {
		t.Fatal(archived, err)
	}
	if _, err := f.open(t).RestoreBooking(fixed, id, archived[0].RestoreToken); err != nil {
		t.Fatal(err)
	}
	got := viewExpenses(t, f)
	if got.Canceled != 0 || got.Active != 1 || got.Account.Outstanding != "48.00" || entryFor(got, id).Status != Shared {
		t.Fatal(got)
	}
}

func TestExpensePreviewsAreAtomicAndScoped(t *testing.T) {
	f := makeTrip(t, "UTC")
	a := f.add(t, "plan", "One", map[string]any{"cost": 44.0})
	b := f.add(t, "plan", "Two", map[string]any{"cost": 7.0})
	other := f.add(t, "trip", "Other", map[string]any{})
	outside := f.add(t, "plan", "Elsewhere", map[string]any{"trip": other, "cost": 13.0})
	applyCosts(t, f, setupGroup())
	valid := assignment(a, 2, settle.Equal)
	badBatch := func(other ExpenseEdit) LedgerEdit { return LedgerEdit{Assignments: []ExpenseEdit{valid, other}} }
	for _, bad := range []LedgerEdit{{}, {Void: -1}, {Assignments: []ExpenseEdit{}}, badBatch(valid), badBatch(assignment(outside, 1, settle.Equal)),
		badBatch(assignment(b, 9, settle.Weighted)), badBatch(assignment(b, 1, "personal")), {Assignments: []ExpenseEdit{valid}, Void: 1}} {
		before := snapshot(t, f)
		trip := f.open(t)
		if _, err := trip.PreviewCosts(bad, fixed); err == nil {
			t.Fatal("preview accepted", bad)
		}
		// Snapshot hashes are comparison guards. Even an input bearing a
		// correctly calculated guard must undergo full write-time validation.
		rev := viewExpenses(t, f).Revision
		if _, err := trip.ApplyCosts(bad, ledgerToken(rev, bad), fixed); err == nil || snapshot(t, f) != before {
			t.Fatal("partial write", bad, err)
		}
	}
	change := badBatch(assignment(b, 3, settle.Equal))
	p := previewCosts(t, f, change)
	f.edit(t, outside, map[string]any{"cost": 200.0})
	if _, err := f.open(t).ApplyCosts(change, p.Token, fixed); err != nil {
		t.Fatal(err)
	}
	trip := f.open(t)
	if err := ManualValues(f.sp, trip.types["trip"], trip.record, map[string]any{ledgerField: "bad"}); !errors.Is(err, ErrLedgerFields) {
		t.Fatal(err)
	}
	values := map[string]any{"trip": []string{other}}
	if err := ManualValues(f.sp, trip.types["plan"], trip.plans[0], values); err != nil {
		t.Fatal(err)
	}
	if v, exists := values[assignmentField]; !exists || v != nil {
		t.Fatal("movement retained the split")
	}
	f.edit(t, a, values)
	if got := viewExpenses(t, f); got.Shared != 1 || got.Account.Total != "7.00" {
		t.Fatal(got)
	}
	derived, err := f.sp.Derive(f.b, b, "plan", "Independent", fixed)
	if err != nil {
		t.Fatal(err)
	}
	derived, err = DetachCopy(f.sp, f.open(t).types["plan"], derived, fixed)
	if err != nil || text(derived, assignmentField) != "" {
		t.Fatal(err)
	}
}

func TestLedgerChecksCustomSchemasAndCorruptHistory(t *testing.T) {
	f := makeTrip(t, "UTC")
	typ := *f.open(t).types["plan"]
	typ.Props = append(slices.Clone(typ.Props), kernel.Prop{Key: assignmentField, Kind: kernel.KindText, Name: "Custom field"})
	if err := f.sp.PutType(typ, fixed); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, f)
	if _, err := f.open(t).PreviewCosts(setupGroup(), fixed); !errors.Is(err, ErrLedgerFields) || snapshot(t, f) != before {
		t.Fatal(err)
	}
	if LedgerField(f.sp, &typ, assignmentField) {
		t.Fatal("unrelated field hidden")
	}
	f = makeTrip(t, "UTC")
	applyCosts(t, f, setupGroup())
	f.edit(t, f.id, map[string]any{paymentsField: "invalid"})
	if _, err := f.open(t).Expenses(); !errors.Is(err, ErrLedgerData) {
		t.Fatal(err)
	}
	if _, err := makeTrip(t, "").open(t).Expenses(); !errors.Is(err, ErrDisabled) {
		t.Fatal(err)
	}
}

func TestReusingTheFieldsAfterRemovingTheLastGroup(t *testing.T) {
	f := makeTrip(t, "UTC")
	applyCosts(t, f, setupGroup())
	if _, err := f.sp.Drop(f.id); err != nil {
		t.Fatal(err)
	}
	f.id = f.add(t, "trip", "Weekend", map[string]any{})
	if err := f.open(t).Configure(fixed, Setup{Enabled: true, Locale: "en"}); err != nil {
		t.Fatal(err)
	}
	p := previewCosts(t, f, setupGroup())
	if p.InstallsFields {
		t.Fatal("duplicated shared fields")
	}
	applyCosts(t, f, setupGroup())
}

// A small independent ledger records each submitted and reversed payment
// and reconstructs the signed balances after every operation. Old previews
// must fail after each successful update, even after storage round trips.
func TestRepaymentHistoryStateModel(t *testing.T) {
	coverage := map[string]int{}
	for seed := uint64(0); seed < 12; seed++ {
		seedCoverage := map[string]int{}
		rng := rand.New(rand.NewPCG(42547, seed))
		f := makeTrip(t, "UTC")
		plan := f.add(t, "plan", "Stay", map[string]any{"cost": 300.0})
		applyCosts(t, f, setupGroup())
		applyCosts(t, f, LedgerEdit{Assignments: []ExpenseEdit{assignment(plan, 1, settle.Equal)}})
		type receipt struct {
			from, n int
			removed bool
		}
		var book []receipt
		posted := [2]int{}
		for step := range 48 {
			before := viewExpenses(t, f)
			index := rng.IntN(2)
			var change LedgerEdit
			var toVoid int
			if len(book) > 0 && (rng.IntN(3) == 0 || len(book) == settle.MaxPayments) {
				toVoid = rng.IntN(len(book)) + 1
				change = LedgerEdit{Void: toVoid}
			} else {
				change = LedgerEdit{Repayment: &settle.Payment{From: index + 2, To: 1, Amount: fmt.Sprint(1 + rng.IntN(9))}}
			}
			p, err := f.open(t).PreviewCosts(change, fixed)
			if toVoid != 0 && book[toVoid-1].removed {
				if !errors.Is(err, settle.ErrPayment) {
					t.Fatal(seed, step, err)
				}
				coverage["retired"]++
				seedCoverage["retired"]++
				continue
			}
			if toVoid != 0 {
				rec := &book[toVoid-1]
				rec.removed = true
				posted[rec.from] -= rec.n
				coverage["voided"]++
				seedCoverage["voided"]++
			} else {
				var amount int
				fmt.Sscan(change.Repayment.Amount, &amount)
				if posted[index]+amount > 100 {
					if !errors.Is(err, settle.ErrPayment) {
						t.Fatal(seed, step, err)
					}
					continue
				}
				book = append(book, receipt{index, amount, false})
				posted[index] += amount
				coverage["recorded"]++
				seedCoverage["recorded"]++
			}
			if err != nil {
				t.Fatal(seed, step, err)
			}
			applied := applyCosts(t, f, change)
			if applied.Revision == before.Revision || len(applied.Payments) != len(book) {
				t.Fatal(seed, step, applied)
			}
			if _, err := f.open(t).ApplyCosts(change, p.Token, fixed); !errors.Is(err, ErrStale) {
				t.Fatal(err)
			}
			coverage["stale"]++
			seedCoverage["stale"]++
			if step%5 == 0 {
				var reloaded kernel.Base
				if err := json.Unmarshal([]byte(mustEncodeLedger(t, f.b)), &reloaded); err != nil {
					t.Fatal(err)
				}
				if err := reloaded.Check(); err != nil {
					t.Fatal(err)
				}
				f.b = &reloaded
				f.sp = reloaded.Spaces[0]
			}
			result := viewExpenses(t, f)
			for i, v := range []int{200 - posted[0] - posted[1], posted[0] - 100, posted[1] - 100} {
				if result.Account.Balances[i].Net != fmt.Sprintf("%d.00", v) {
					t.Fatal(seed, step, posted, result.Account)
				}
			}
			for i, r := range book {
				if result.Payments[i].Number != i+1 || result.Payments[i].Voided != r.removed {
					t.Fatal(seed, step, i)
				}
			}
		}
		for _, event := range []string{"recorded", "stale"} {
			if seedCoverage[event] == 0 {
				t.Fatalf("seed %d did not exercise %s", seed, event)
			}
		}
	}
	for _, event := range []string{"recorded", "voided", "retired", "stale"} {
		if coverage[event] == 0 {
			t.Fatalf("insufficient coverage: %v", coverage)
		}
	}
	t.Logf("coverage %v", coverage)
}

func TestHiddenFieldAndPublicSpace(t *testing.T) {
	if PublicSpace(nil) != nil {
		t.Fatal("PublicSpace(nil) != nil")
	}

	// Travel space without ledger or calendar fields returns the original space unchanged.
	plain := makeTrip(t, "UTC")
	if got := PublicSpace(plain.sp); got != plain.sp {
		t.Fatal("expected passthrough for space without hidden fields")
	}

	// Space with both calendar import and shared costs redacts only hidden fields without mutating the original.
	f := makeTrip(t, "UTC")
	planID := importFile(t, f, invitation(meeting("pub-1", "Train", 1, trainTimes))).Changed[0].PlanID
	f.edit(t, planID, map[string]any{"cost": 30.0})
	applyCosts(t, f, setupGroup())
	applyCosts(t, f, LedgerEdit{Assignments: []ExpenseEdit{assignment(planID, 1, settle.Equal)}})
	applyCosts(t, f, LedgerEdit{Repayment: &settle.Payment{From: 2, To: 1, Amount: "5.00"}})

	trip := f.open(t)
	for _, tc := range []struct {
		typ  string
		key  string
		want bool
	}{
		{"trip", ledgerField, true},
		{"trip", paymentsField, true},
		{"trip", "dest", false},
		{"plan", assignmentField, true},
		{"plan", calendarLink, true},
		{"plan", calendarSource, false},
		{"plan", canceledFor, false},
	} {
		if got := HiddenField(f.sp, trip.types[tc.typ], tc.key); got != tc.want {
			t.Fatalf("HiddenField(%s, %s) = %v, want %v", tc.typ, tc.key, got, tc.want)
		}
	}

	origBefore := snapshot(t, f)
	pub := PublicSpace(f.sp)
	if pub == f.sp {
		t.Fatal("expected redacted copy when hidden fields exist")
	}
	if snapshot(t, f) != origBefore {
		t.Fatal("PublicSpace mutated original space")
	}

	var foundTrip, foundPlan bool
	for _, e := range pub.Entities {
		switch e.ID {
		case f.id:
			foundTrip = true
			if e.Values[ledgerField] != nil || e.Values[paymentsField] != nil {
				t.Fatalf("redacted trip still holds ledger values: %+v", e.Values)
			}
		case planID:
			foundPlan = true
			if e.Values[assignmentField] != nil || e.Values[calendarLink] != nil {
				t.Fatalf("redacted plan still holds hidden values: %+v", e.Values)
			}
			if e.Values[calendarSource] != "Tickets" {
				t.Fatalf("owner-visible calendar source lost: %+v", e.Values)
			}
		}
	}
	if !foundTrip || !foundPlan {
		t.Fatalf("missing entities in public space: trip=%v plan=%v", foundTrip, foundPlan)
	}
}

func TestHiddenFieldAndPublicSpaceFailClosedAfterSchemaEdits(t *testing.T) {
	dropProp := func(t *testing.T, sp *kernel.Space, typeKey, propKey string) *kernel.Type {
		t.Helper()
		var orig *kernel.Type
		for _, ty := range sp.Types {
			if ty != nil && ty.Key == typeKey {
				orig = ty
				break
			}
		}
		if orig == nil {
			t.Fatalf("missing type %s", typeKey)
		}
		nt := *orig
		nt.Card = kernel.Card{}
		nt.Views = nil
		nt.Props = slices.DeleteFunc(slices.Clone(orig.Props), func(p kernel.Prop) bool {
			return p.Key == propKey
		})
		if err := sp.PutType(nt, fixed); err != nil {
			t.Fatalf("PutType(%s drop %s): %v", typeKey, propKey, err)
		}
		for _, ty := range sp.Types {
			if ty != nil && ty.Key == typeKey {
				return ty
			}
		}
		t.Fatalf("type %s vanished", typeKey)
		return nil
	}
	typeBy := func(sp *kernel.Space, key string) *kernel.Type {
		for _, ty := range sp.Types {
			if ty != nil && ty.Key == key {
				return ty
			}
		}
		return nil
	}

	setupFull := func(t *testing.T) (*fixture, string) {
		t.Helper()
		f := makeTrip(t, "UTC")
		planID := importFile(t, f, invitation(meeting("fc-1", "Train", 1, trainTimes))).Changed[0].PlanID
		f.edit(t, planID, map[string]any{"cost": 30.0})
		applyCosts(t, f, setupGroup())
		applyCosts(t, f, LedgerEdit{Assignments: []ExpenseEdit{assignment(planID, 1, settle.Equal)}})
		applyCosts(t, f, LedgerEdit{Repayment: &settle.Payment{From: 2, To: 1, Amount: "5.00"}})
		return f, planID
	}

	t.Run("delete_sibling_cost_field", func(t *testing.T) {
		f, planID := setupFull(t)
		tripTyp := dropProp(t, f.sp, "trip", paymentsField)
		planTyp := typeBy(f.sp, "plan")
		if LedgerField(f.sp, tripTyp, ledgerField) {
			t.Fatal("precondition: expected strict LedgerField to return false after dropping trip_repayments")
		}
		if !HiddenField(f.sp, tripTyp, ledgerField) || !HiddenField(f.sp, planTyp, assignmentField) {
			t.Fatal("expected HiddenField to stay true after dropping sibling cost field")
		}
		if err := CheckPublicField(f.sp, tripTyp, ledgerField); !errors.Is(err, ErrLedgerFields) {
			t.Fatalf("CheckPublicField(trip_split_group) = %v, want ErrLedgerFields", err)
		}
		if err := CheckPublicField(f.sp, planTyp, assignmentField); !errors.Is(err, ErrLedgerFields) {
			t.Fatalf("CheckPublicField(trip_cost_share) = %v, want ErrLedgerFields", err)
		}
		origBefore := snapshot(t, f)
		pub := PublicSpace(f.sp)
		if snapshot(t, f) != origBefore {
			t.Fatal("PublicSpace mutated original space")
		}
		for _, e := range pub.Entities {
			if e.ID == f.id && e.Values[ledgerField] != nil {
				t.Fatalf("surviving trip_split_group leaked in PublicSpace: %+v", e.Values)
			}
			if e.ID == planID && e.Values[assignmentField] != nil {
				t.Fatalf("surviving trip_cost_share leaked in PublicSpace: %+v", e.Values)
			}
		}
		// Deriving a trip after schema edit must not copy surviving serialized ledger payloads.
		derived, err := f.sp.Derive(f.b, f.id, "trip", "Copy", fixed)
		if err != nil {
			t.Fatal(err)
		}
		derived, err = DetachCopy(f.sp, tripTyp, derived, fixed)
		if err != nil {
			t.Fatal(err)
		}
		if derived.Values[ledgerField] != nil {
			t.Fatalf("DetachCopy leaked surviving ledger payload on edited schema: %+v", derived.Values)
		}
	})

	t.Run("delete_base_travel_and_calendar_fields", func(t *testing.T) {
		f, planID := setupFull(t)
		tripTyp := dropProp(t, f.sp, "trip", "budget")
		planTyp := dropProp(t, f.sp, "plan", calendarSource)
		if LedgerField(f.sp, tripTyp, ledgerField) || CalendarField(planTyp, calendarLink) {
			t.Fatal("precondition: expected strict LedgerField and CalendarField to return false after dropping base/sibling fields")
		}
		for _, tc := range []struct {
			typ *kernel.Type
			key string
		}{
			{tripTyp, ledgerField},
			{tripTyp, paymentsField},
			{planTyp, assignmentField},
			{planTyp, calendarLink},
		} {
			if !HiddenField(f.sp, tc.typ, tc.key) {
				t.Fatalf("HiddenField(%s, %s) = false, want true", tc.typ.Key, tc.key)
			}
			if err := CheckPublicField(f.sp, tc.typ, tc.key); err == nil {
				t.Fatalf("CheckPublicField(%s, %s) = nil, want error", tc.typ.Key, tc.key)
			}
		}
		pub := PublicSpace(f.sp)
		for _, e := range pub.Entities {
			if e.ID == f.id && (e.Values[ledgerField] != nil || e.Values[paymentsField] != nil) {
				t.Fatalf("trip ledger values leaked in PublicSpace: %+v", e.Values)
			}
			if e.ID == planID && (e.Values[assignmentField] != nil || e.Values[calendarLink] != nil) {
				t.Fatalf("plan hidden values leaked in PublicSpace: %+v", e.Values)
			}
		}
	})

	t.Run("residual_values_and_custom_non_travel_space", func(t *testing.T) {
		// Residual serialized payloads in entity Values must be redacted even without a declared property.
		sp := &kernel.Space{
			ID: "s1",
			Types: []*kernel.Type{{
				Key:   "note",
				Name:  "Note",
				Props: []kernel.Prop{{Key: "body", Name: "Body", Kind: kernel.KindText}},
			}},
			Entities: []*kernel.Entity{{
				ID:    "e1",
				Type:  "note",
				Title: "Memo",
				Values: map[string]any{
					"body":       "normal text",
					ledgerField:  ledgerMarker + `{"trip":"t1","group":{"names":["Secret Alice"]}}`,
					calendarLink: marker + `{"key":"abc"}`,
				},
			}},
		}
		pub := PublicSpace(sp)
		if pub == sp {
			t.Fatal("expected PublicSpace to redact residual serialized payloads")
		}
		if got := pub.Entities[0].Values; got["body"] != "normal text" || got[ledgerField] != nil || got[calendarLink] != nil {
			t.Fatalf("unexpected redacted values: %+v", got)
		}
		if sp.Entities[0].Values[ledgerField] == nil || sp.Entities[0].Values[calendarLink] == nil {
			t.Fatal("PublicSpace mutated original entity values")
		}

		// Ordinary non-travel custom space with identically named plain text fields is untouched.
		custom := &kernel.Space{
			ID: "s2",
			Types: []*kernel.Type{
				{
					Key:  "trip",
					Name: "Custom Trip",
					Props: []kernel.Prop{
						{Key: ledgerField, Name: "Group", Kind: kernel.KindText},
						{Key: paymentsField, Name: "Payments", Kind: kernel.KindText},
					},
				},
				{
					Key:  "plan",
					Name: "Custom Plan",
					Props: []kernel.Prop{
						{Key: assignmentField, Name: "Share", Kind: kernel.KindText},
						{Key: calendarLink, Name: "Link", Kind: kernel.KindText},
					},
				},
			},
			Entities: []*kernel.Entity{
				{ID: "e1", Type: "trip", Title: "Roadtrip", Values: map[string]any{ledgerField: "Family", paymentsField: "Settled"}},
				{ID: "e2", Type: "plan", Title: "Hotel", Values: map[string]any{assignmentField: "Half", calendarLink: "https://hotel.example/123"}},
			},
		}
		for _, tc := range []struct {
			typ *kernel.Type
			key string
		}{
			{custom.Types[0], ledgerField},
			{custom.Types[0], paymentsField},
			{custom.Types[1], assignmentField},
			{custom.Types[1], calendarLink},
		} {
			if HiddenField(custom, tc.typ, tc.key) {
				t.Fatalf("custom space field (%s, %s) falsely hidden", tc.typ.Key, tc.key)
			}
			if err := CheckPublicField(custom, tc.typ, tc.key); err != nil {
				t.Fatalf("custom space field (%s, %s) refused: %v", tc.typ.Key, tc.key, err)
			}
		}
		if PublicSpace(custom) != custom {
			t.Fatal("expected PublicSpace passthrough for ordinary custom space")
		}
	})
}
