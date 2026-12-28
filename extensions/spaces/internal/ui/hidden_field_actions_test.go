package ui

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// Direct action values must not put hidden bookkeeping fields back into a
// card or view configuration even though the kernel accepts declared fields.
func TestCardAndViewSaveClearHiddenFieldSelections(t *testing.T) {
	st, spID, _, _ := setupMinimalTravelWithSecrets(t)
	app := newApp(st)

	res := act(t, app, state{S: spID, D: "trip", F: "card"}, "cardsave", map[string]string{
		"c_lead": "=trip_split_group",
	})
	if res.Toast != "已保存" {
		t.Fatalf("cardsave toast = %q", res.Toast)
	}
	trip := mustType(t, st, spID, "trip")
	if trip.Card.Lead != "" {
		t.Fatalf("hidden lead saved: %q", trip.Card.Lead)
	}

	res = act(t, app, state{S: spID, D: "trip", F: "view:" + newSlot}, "viewsave:"+newSlot, map[string]string{
		"v_name":  "Hidden",
		"v_kind":  "list",
		"v_group": "=trip_split_group",
		"v_sort":  "=trip_split_group",
	})
	if res.Toast != "已保存" {
		t.Fatalf("viewsave toast = %q", res.Toast)
	}
	views := mustType(t, st, spID, "trip").Views
	if len(views) == 0 {
		t.Fatal("view not saved")
	}
	last := views[len(views)-1]
	if last.Group != "" || slices.ContainsFunc(last.Sort, func(o kernel.Order) bool { return o.By == "trip_split_group" }) {
		t.Fatalf("hidden view field saved: %+v", last)
	}

	// A visible field still saves normally.
	res = act(t, app, state{S: spID, D: "trip", F: "card"}, "cardsave", map[string]string{
		"c_lead": "=start",
	})
	if res.Toast != "已保存" || mustType(t, st, spID, "trip").Card.Lead != "start" {
		t.Fatalf("visible lead save failed: %q %+v", res.Toast, mustType(t, st, spID, "trip").Card)
	}
}
