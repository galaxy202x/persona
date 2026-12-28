package travel

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/templates"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func (f *fixture) suitcase(t *testing.T, trip, title, kind string, packed bool) string {
	t.Helper()
	values := map[string]any{"packed": packed, "trip": trip, "note": "private tag"}
	if kind != "" {
		values["kind"] = kind
	}
	return f.add(t, "pack", title, values)
}

func packingCategory(t *testing.T, f *fixture, n int) string {
	t.Helper()
	p, ok := lookup(f.open(t).types["pack"], "kind")
	if !ok || n >= len(p.Options) {
		t.Fatal("category fixture")
	}
	return p.Options[n]
}

func TestPackingCountsTripsSeparatelyFromRowsAndKeepsVariants(t *testing.T) {
	f := makeTrip(t, "")
	kind := packingCategory(t, f, 0)
	otherKind := packingCategory(t, f, 1)
	first := f.add(t, "trip", "Earlier", map[string]any{"summary": "private trip summary"})
	second := f.add(t, "trip", "Another", nil)
	third := f.add(t, "trip", "Not selected", nil)
	f.suitcase(t, first, "Adapter", kind, true)
	f.suitcase(t, first, "Adapter", kind, false)
	f.suitcase(t, second, "Adapter", kind, true)
	f.suitcase(t, second, "adapter", kind, false)
	f.suitcase(t, first, "Adapter", otherKind, true)
	f.suitcase(t, first, "Bag", kind, false)
	f.suitcase(t, second, "Bag", kind, false)
	f.suitcase(t, first, "Phone  case", "", true)
	f.suitcase(t, third, "Hidden", "", true)
	f.suitcase(t, f.id, "Phone case", "", false)
	f.suitcase(t, f.id, "phone CASE", kind, true)
	f.suitcase(t, f.id, "Hat", otherKind, true)
	before := snapshot(t, f)
	scope := PackingQuery{Sources: []string{second, first}}
	report, err := f.open(t).Packing(scope)
	if err != nil || report.Current.Items != 3 || report.Current.Checked != 2 || report.Current.Unchecked != 1 ||
		report.Current.DuplicateNames != 1 || report.MissingNames != 2 || report.PresentNames != 1 || report.AmbiguousNames != 1 ||
		report.ReferenceItems != 8 || len(report.Candidates) != 5 || len(report.Revision) != 64 {
		t.Fatal(err, report)
	}
	if report.Candidates[0].Title != "Adapter" || report.Candidates[0].Trips != 2 || report.Candidates[0].PackedTrips != 2 ||
		report.Candidates[0].Records != 3 || report.Candidates[0].Variants != 3 {
		t.Fatal(report.Candidates)
	}
	for _, row := range report.Candidates {
		if row.Title == "Phone  case" {
			if row.Already != 2 || row.CanCopy {
				t.Fatal("missed existing item", row)
			}
		} else if !row.CanCopy {
			t.Fatal("unavailable missing item", row)
		}
	}
	raw, _ := json.Marshal(report)
	if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "Hidden") || strings.Contains(string(raw), "Not selected") {
		t.Fatal("unselected records or notes leaked")
	}
	if before != snapshot(t, f) || f.open(t).Enabled() || scope.Sources[0] != second {
		t.Fatal("read changed the trip, input or setup")
	}
	other, err := f.open(t).Packing(PackingQuery{Sources: []string{first, second}, MinTrips: 1})
	if err != nil || !reflect.DeepEqual(report, other) {
		t.Fatal("order or explicit default changed the report", other, err)
	}
	repeated, err := f.open(t).Packing(PackingQuery{Sources: []string{first, second}, PackedOnly: true, MinTrips: 2})
	if err != nil || len(repeated.Candidates) != 1 || repeated.Candidates[0].Title != "Adapter" || repeated.Candidates[0].Trips != 2 ||
		repeated.Candidates[0].Records != 2 || repeated.Candidates[0].PackedTrips != 2 || repeated.Revision == report.Revision {
		t.Fatal(repeated, err)
	}
}

func TestPackingPreviewAndReceiptOnlyChangeSelectedDestinationFacts(t *testing.T) {
	f := makeTrip(t, "")
	kind := packingCategory(t, f, 1)
	source := f.add(t, "trip", "Previous", nil)
	selected := f.suitcase(t, source, "Boots", kind, true)
	other := f.suitcase(t, source, "Coat", kind, true)
	pack := f.suitcase(t, f.id, "Scarf", "", false)
	unpack := f.suitcase(t, f.id, "Gloves", kind, true)
	same := f.suitcase(t, f.id, "Guide", kind, true)
	q := PackingQuery{Sources: []string{source}}
	diff, err := f.open(t).Packing(q)
	if err != nil {
		t.Fatal(err)
	}
	actions := PackingChanges{Copy: []string{selected}, Pack: []string{pack}, Unpack: []string{unpack}}
	before := snapshot(t, f)
	trip := f.open(t)
	proposal, err := trip.PreviewPacking(q, diff.Revision, actions)
	if err != nil || len(proposal.Preview) != 64 || len(proposal.Changes) != 3 || proposal.Before.Items != 3 ||
		proposal.After.Items != 4 || proposal.After.Checked != 2 || proposal.After.Unchecked != 2 || before != snapshot(t, f) {
		t.Fatal(proposal, err)
	}
	receipt, err := trip.ApplyPacking(f.b, fixed.Add(time.Hour), q, diff.Revision, actions, proposal.Preview)
	if err != nil || len(receipt.Changes) != 3 || !reflect.DeepEqual(receipt.After, proposal.After) {
		t.Fatal(receipt, err)
	}
	created := receipt.Changes[0].NewID
	if created == "" || created == selected {
		t.Fatal(receipt)
	}
	w := kernel.Open(f.sp)
	fresh := w.Entity(created)
	if fresh == nil || fresh.Type != "pack" || fresh.Title != "Boots" || fresh.Values["packed"] != false || fresh.Origin != "" ||
		fresh.Values["kind"] != kind || !reflect.DeepEqual(fresh.Values["trip"], []string{f.id}) || len(fresh.Values) != 3 {
		t.Fatal(fresh)
	}
	if w.Entity(other).Values["packed"] != true || w.Entity(selected).Values["packed"] != true || w.Entity(selected).Values["note"] != "private tag" ||
		w.Entity(pack).Values["packed"] != true || w.Entity(unpack).Values["packed"] != false || w.Entity(same).Values["packed"] != true ||
		w.Entity(pack).Values["note"] != "private tag" || w.Entity(unpack).Values["note"] != "private tag" {
		t.Fatal("unexpected record changed")
	}
	if f.open(t).Enabled() {
		t.Fatal("packing enabled an itinerary")
	}
	saved := snapshot(t, f)
	if _, err := trip.ApplyPacking(f.b, fixed.Add(time.Hour), q, diff.Revision, actions, proposal.Preview); !errors.Is(err, ErrStale) || saved != snapshot(t, f) {
		t.Fatal("replayed or reused stale handle", err)
	}
	current, err := f.open(t).Packing(q)
	if err != nil || current.MissingNames != 1 || current.PresentNames != 1 || current.Revision == diff.Revision {
		t.Fatal(current, err)
	}
}

func TestPackingRejectsDuplicateOrInventedChangesWithoutAnyWrite(t *testing.T) {
	f := makeTrip(t, "UTC")
	ref := f.add(t, "trip", "Previous", nil)
	one := f.suitcase(t, ref, "Cable", packingCategory(t, f, 0), true)
	other := f.suitcase(t, ref, "CABLE", packingCategory(t, f, 1), true)
	already := f.suitcase(t, ref, "Shoes", "", false)
	current := f.suitcase(t, f.id, "shoes", "", false)
	packed := f.suitcase(t, f.id, "Jacket", "", true)
	q := PackingQuery{Sources: []string{ref}}
	trip := f.open(t)
	list, err := trip.Packing(q)
	if err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, f)
	for _, bad := range []PackingChanges{
		{}, {Copy: []string{one, other}}, {Copy: []string{already}}, {Copy: []string{current}},
		{Copy: []string{one, one}}, {Copy: []string{"unknown"}}, {Copy: []string{one}, Pack: []string{one}},
		{Pack: []string{current, current}}, {Pack: []string{current}, Unpack: []string{current}},
		{Pack: []string{packed}}, {Unpack: []string{current}}, {Pack: []string{ref}},
		{Copy: make([]string, MaxPackingSelection+1)},
	} {
		if _, err := trip.PreviewPacking(q, list.Revision, bad); !errors.Is(err, ErrPackingChoice) {
			t.Error(bad, err)
		}
	}
	valid := PackingChanges{Copy: []string{one}, Pack: []string{current}}
	reviewed, err := trip.PreviewPacking(q, list.Revision, valid)
	if err != nil {
		t.Fatal(err)
	}
	for _, changed := range []PackingChanges{{Copy: []string{other}, Pack: []string{current}}, {Pack: []string{current}},
		{Copy: []string{one}}, {Copy: []string{one}, Unpack: []string{packed}}} {
		if _, err := trip.ApplyPacking(f.b, fixed, q, list.Revision, changed, reviewed.Preview); !errors.Is(err, ErrStale) {
			t.Error(changed, err)
		}
	}
	if before != snapshot(t, f) {
		t.Fatal("refusal changed records or sequence")
	}
}

func TestPackingScopeFollowsOnlySelectedLists(t *testing.T) {
	f := makeTrip(t, "")
	source := f.add(t, "trip", "Previous", nil)
	other := f.add(t, "trip", "Other", nil)
	first := f.suitcase(t, source, "Charger", "", true)
	hidden := f.suitcase(t, source, "Not checked", "", false)
	dest := f.suitcase(t, f.id, "Passport", "", false)
	unrelated := f.suitcase(t, other, "Umbrella", "", false)
	altSpace, err := templates.Apply(f.b, "travel", "Separate", false, fixed)
	if err != nil {
		t.Fatal(err)
	}
	title := "Elsewhere"
	alt, err := altSpace.PutEntity(f.b, kernel.EntityInput{Title: &title, Type: "trip"}, fixed)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []PackingQuery{
		{PackedOnly: true}, {MinTrips: 1}, {Sources: []string{source}, MinTrips: 2}, {Sources: []string{source, source}},
		{Sources: []string{first}}, {Sources: []string{f.id}}, {Sources: []string{alt.ID}},
		{Sources: []string{"missing"}}, {Sources: make([]string, MaxPackingSources+1)},
	} {
		if _, err := f.open(t).Packing(bad); !errors.Is(err, ErrPackingScope) {
			t.Error(bad, err)
		}
	}
	q := PackingQuery{Sources: []string{source}, PackedOnly: true}
	list, err := f.open(t).Packing(q)
	if err != nil || len(list.Candidates) != 1 || list.Candidates[0].ID != first || list.ReferenceItems != 2 {
		t.Fatal(list, err)
	}
	f.edit(t, unrelated, map[string]any{"packed": true})
	f.add(t, "plan", "Unrelated date", map[string]any{"trip": source, "date": "2026-03-08"})
	current, err := f.open(t).Packing(q)
	if err != nil || current.Revision != list.Revision {
		t.Fatal(err, current)
	}
	selected := PackingChanges{Copy: []string{first}, Pack: []string{dest}}
	approval, err := f.open(t).PreviewPacking(q, list.Revision, selected)
	if err != nil {
		t.Fatal(err)
	}
	old := f.open(t)
	f.edit(t, hidden, map[string]any{"packed": true})
	after := snapshot(t, f)
	if _, err := old.ApplyPacking(f.b, fixed, q, list.Revision, selected, approval.Preview); !errors.Is(err, ErrStale) || after != snapshot(t, f) {
		t.Fatal("missed source selection change", err)
	}
}

func TestDestinationOnlyReviewAndExplicitCheckedState(t *testing.T) {
	f := makeTrip(t, "")
	ids := []string{f.suitcase(t, f.id, "Cap", "", false), f.suitcase(t, f.id, "Scarf", "", false)}
	q := PackingQuery{}
	r, err := f.open(t).Packing(q)
	if err != nil || len(r.Items) != 2 || r.Current.Unchecked != 2 || len(r.References) > 0 || r.Variants != 0 {
		t.Fatal(r, err)
	}
	selection := PackingChanges{Pack: slices.Clone(ids)}
	proposal, err := f.open(t).PreviewPacking(q, r.Revision, selection)
	if err != nil || proposal.After.Checked != 2 {
		t.Fatal(proposal, err)
	}
	before := snapshot(t, f)
	slices.Reverse(selection.Pack)
	if _, err := f.open(t).ApplyPacking(f.b, fixed, q, r.Revision, selection, proposal.Preview); !errors.Is(err, ErrStale) || before != snapshot(t, f) {
		t.Fatal("approval order changed", err)
	}
	selection.Pack = ids
	if _, err := f.open(t).ApplyPacking(f.b, fixed, q, r.Revision, selection, proposal.Preview); err != nil {
		t.Fatal(err)
	}
	fresh, err := f.open(t).Packing(q)
	if err != nil || fresh.Current.Checked != 2 || fresh.Current.Unchecked != 0 {
		t.Fatal(fresh, err)
	}
	if _, err := f.open(t).PreviewPacking(q, fresh.Revision, selection); !errors.Is(err, ErrPackingChoice) {
		t.Fatal("no-op treated as a change", err)
	}
}

func TestPackingStagedWriteDoesNotPublishAPartialAddition(t *testing.T) {
	f := makeTrip(t, "")
	reference := f.add(t, "trip", "Earlier", nil)
	first := f.suitcase(t, reference, "A", "", false)
	second := f.suitcase(t, reference, "B", "", true)
	// The next generated ID is unused, while the second one will
	// collide with an unrelated record. Exercise the late error path.
	unrelated := f.add(t, "trip", "Elsewhere", nil)
	seq := f.b.Seq
	nextID := "e" + strconv.FormatUint(seq+1, 36)
	kernel.Open(f.sp).Entity(unrelated).ID = "e" + strconv.FormatUint(seq+2, 36)
	q := PackingQuery{Sources: []string{reference}}
	trip := f.open(t)
	list, err := trip.Packing(q)
	if err != nil {
		t.Fatal(err)
	}
	selection := PackingChanges{Copy: []string{first, second}}
	approved, err := trip.PreviewPacking(q, list.Revision, selection)
	if err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, f)
	result, err := trip.ApplyPacking(f.b, fixed, q, list.Revision, selection, approved.Preview)
	if err == nil || len(result.Changes) != 0 || f.b.Seq != seq || kernel.Open(f.sp).Entity(nextID) != nil || snapshot(t, f) != before {
		t.Fatal("partial commit", result, err)
	}
}
