package uiplacementshttp

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

const (
	phone w.UIPlacementScope = "android:compact"
	wide  w.UIPlacementScope = "android:regular"
)

// botsClient is a hub whose computers list a bot's chat while listed is true.
type botsClient struct {
	*composerClient
	listed bool
}

func botsFixture(t *testing.T, baseline ...w.UIPlacementBucket) *botsClient {
	t.Helper()
	client := &botsClient{composerClient: &composerClient{mux: http.NewServeMux(), store: &platformtest.MemStore{}, owner: w.UIPlacementOwnerRef{
		Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "example-hub", ManagerID: "carrier",
	}}}
	Routes(muxBinder(client.mux), "carrier", func() Store { return client.store },
		func(context.Context, w.UIPlacementInvalidation) {}, UpgradeBaseline, WithBots(func() bool { return client.listed }))
	if baseline != nil {
		client.store.SetRaw(settingKey(client.owner), encode(t, w.UIPlacementLayout{
			Owner: client.owner, Revision: "first", Baseline: baseline, Overrides: []w.UIPlacementBucket{},
		}))
	}
	return client
}

// shown is what an answer says of the section on a phone and in a wide window, "" where it leaves it out.
func shown(state w.UIPlacementState) [2]w.UIPlacementVisibility {
	var got [2]w.UIPlacementVisibility
	for i, scope := range []w.UIPlacementScope{phone, wide} {
		got[i] = composerEntry(composerBucket(state.Effective, scope, agentsDirectory), agentsBots).Visibility
	}
	return got
}

func botsTarget(scope w.UIPlacementScope) *w.UIPlacementTarget {
	return &w.UIPlacementTarget{Scope: scope, RegionID: agentsDirectory, ID: agentsBots}
}

// choose is the edit an app sends for Show or Hide: it accepts the entry first when the layout does not have it yet.
func choose(state w.UIPlacementState, scope w.UIPlacementScope, visibility w.UIPlacementVisibility) []w.UIPlacementOp {
	target := botsTarget(scope)
	return []w.UIPlacementOp{
		{Op: w.UIPlacementOpAdoptRecommendation, Revision: state.Layout.Revision, RecommendationDigest: state.Recommendation.Digest,
			Confirmed: []w.UIPlacementConfirmation{{Target: *target, Leaf: w.UIPlacementLeafBinding}}},
		{Op: w.UIPlacementOpSetVisibility, Target: target, Visibility: visibility},
	}
}

func TestBotsAreHiddenInTheCatalog(t *testing.T) {
	region, ok := uiplacementscatalog.PublicCatalog().Region(agentsDirectory)
	if !ok {
		t.Fatalf("no region %s", agentsDirectory)
	}
	for _, entry := range region.Entries() {
		if entry.ID() != agentsBots {
			continue
		}
		for _, scope := range []w.UIPlacementScope{phone, wide} {
			if at, ok := entry.Scope(scope); !ok || at.Released().Visibility() != hidden || at.Recommended().Visibility() != hidden {
				t.Errorf("%s: %+v, want it hidden in the catalog", scope, at)
			}
		}
		return
	}
	t.Fatalf("no entry %s", agentsBots)
}

// The default changes nothing for a hub without bots, and only this entry in only the Android scopes for one with bots,
// in every view of the public layout, before and after the recommendation was accepted. Reading stores nothing.
func TestBotsDefaultFollowsTheComputers(t *testing.T) {
	for name, baseline := range map[string][]w.UIPlacementBucket{"untouched": nil, "recommendation accepted": publicRecommendation().Baseline} {
		for _, path := range []string{legacyPath, presentationPath, composerSlotsPath, presentationPath + "&timeline=1"} {
			t.Run(name+" "+strings.TrimPrefix(path, legacyPath), func(t *testing.T) {
				client := botsFixture(t, baseline...)
				read := func() string {
					return uiPlacementRequest(client.mux, http.MethodGet, path, client.owner.HubScope, "full", nil).Body.String()
				}
				without := client.get(t, path)
				before := read()
				var stored json.RawMessage
				if ok, err := client.store.Setting(t.Context(), settingKey(client.owner), &stored); err != nil || !ok {
					t.Fatalf("no stored row: %v", err)
				}

				plain := http.NewServeMux()
				Routes(muxBinder(plain), "carrier", func() Store { return client.store }, func(context.Context, w.UIPlacementInvalidation) {}, UpgradeBaseline)
				if got := uiPlacementRequest(plain, http.MethodGet, path, client.owner.HubScope, "full", nil).Body.String(); got != before {
					t.Fatalf("without a bot the answer differs from a server without the default:\n%s\n%s", before, got)
				}

				client.listed = true
				with := client.get(t, path)
				if got := shown(with); got != [2]w.UIPlacementVisibility{pinned, pinned} {
					t.Fatalf("with a bot: %v, want it shown on a phone and in a wide window", got)
				}
				for _, scope := range []w.UIPlacementScope{phone, wide} {
					entry := composerEntry(composerBucket(with.Effective, scope, agentsDirectory), agentsBots)
					if entry.Binding == nil || !slices.Contains(entry.Binding.Hosts, "android") {
						t.Fatalf("%s: Android skips an entry that is not bound to it: %+v", scope, entry)
					}
				}
				if got, want := withoutBots(with), withoutBots(without); !reflect.DeepEqual(got, want) {
					t.Fatalf("something else changed:\n%s\n%s", encode(t, got), encode(t, want))
				}

				var after json.RawMessage
				if _, err := client.store.Setting(t.Context(), settingKey(client.owner), &after); err != nil || string(after) != string(stored) {
					t.Fatalf("reading changed the stored layout: %v\n%s\n%s", err, stored, after)
				}
				client.listed = false
				if got := read(); got != before {
					t.Fatalf("once the bots are gone the answer is not what it was:\n%s\n%s", before, got)
				}
			})
		}
	}
}

// withoutBots is state with the section, and a bucket that holds nothing else, taken out of the projections.
func withoutBots(state w.UIPlacementState) w.UIPlacementState {
	effective := []w.UIPlacementBucket{}
	for _, bucket := range state.Effective {
		if bucket.RegionID == agentsDirectory && (bucket.Scope == phone || bucket.Scope == wide) {
			bucket.Entries = slices.DeleteFunc(slices.Clone(bucket.Entries), func(e w.UIPlacementEntry) bool { return e.ID == agentsBots })
			if len(bucket.Entries) == 0 {
				continue
			}
		}
		effective = append(effective, bucket)
	}
	state.Effective = effective
	return state
}

// A choice wins at every scope it covers, and clearing it goes back to the default.
func TestBotsChoiceWinsOverTheDefault(t *testing.T) {
	for scope, covers := range map[w.UIPlacementScope][2]bool{
		"global": {true, true}, "compact": {true, false}, "regular": {false, true}, phone: {true, false}, wide: {false, true},
	} {
		for _, choice := range []w.UIPlacementVisibility{hidden, pinned} {
			t.Run(string(scope)+" "+string(choice), func(t *testing.T) {
				client := botsFixture(t)
				client.listed = true
				layout := client.patch(t, presentationPath, client.get(t, presentationPath).Layout.Revision, http.StatusOK,
					choose(client.get(t, presentationPath), scope, choice)...)
				want := [2]w.UIPlacementVisibility{pinned, pinned}
				for i := range want {
					if covers[i] {
						want[i] = choice
					}
				}
				if got := shown(client.get(t, presentationPath)); got != want {
					t.Fatalf("chose %s at %s: %v, want %v", choice, scope, got, want)
				}
				client.listed = false
				for i, got := range shown(client.get(t, presentationPath)) {
					if covers[i] && got != choice || !covers[i] && got == pinned {
						t.Fatalf("without bots, chose %s at %s: %v at size %d", choice, scope, got, i)
					}
				}
				client.listed = true
				client.patch(t, presentationPath, layout.Revision, http.StatusOK,
					w.UIPlacementOp{Op: w.UIPlacementOpClearOverride, Target: botsTarget(scope), Leaf: w.UIPlacementLeafVisibility})
				if got := shown(client.get(t, presentationPath)); got != [2]w.UIPlacementVisibility{pinned, pinned} {
					t.Fatalf("cleared at %s: %v, want the default again", scope, got)
				}
			})
		}
	}
}

func TestBotsDefaultLeavesPrivateLayoutsAlone(t *testing.T) {
	client := botsFixture(t)
	const path = "/api/v1/managers/carrier/navigation/placements"
	before := uiPlacementRequest(client.mux, http.MethodGet, path, client.owner.HubScope, "full", nil)
	client.listed = true
	after := uiPlacementRequest(client.mux, http.MethodGet, path, client.owner.HubScope, "full", nil)
	if before.Code != http.StatusOK || after.Body.String() != before.Body.String() {
		t.Fatalf("status %d; the private layout changed:\n%s\n%s", before.Code, before.Body, after.Body)
	}
}

// Whatever an answer holds, the default only ever turns the section from hidden to shown, only for an Android size the
// user chose nothing for, and a second pass changes nothing.
func TestBotsDefaultProperty(t *testing.T) {
	scopes := []w.UIPlacementScope{"global", "compact", "regular", phone, wide, "ios:compact", "web:regular"}
	regions := []w.UIPlacementRegionID{agentsDirectory, "core/agents.row-menu"}
	ids := []w.UIPlacementID{agentsBots, "core/agents.directory-search"}
	rapid.Check(t, func(rt *rapid.T) {
		buckets := func(label string, visibilities []w.UIPlacementVisibility) []w.UIPlacementBucket {
			var out []w.UIPlacementBucket
			for _, scope := range scopes {
				for _, region := range regions {
					if !rapid.Bool().Draw(rt, label+" bucket") {
						continue
					}
					bucket := w.UIPlacementBucket{Scope: scope, RegionID: region}
					for _, id := range ids {
						if rapid.Bool().Draw(rt, label+" entry") {
							bucket.Entries = append(bucket.Entries, hostedPlacement(id, rapid.SampledFrom(visibilities).Draw(rt, label+" visibility"), "android"))
						}
					}
					out = append(out, bucket)
				}
			}
			return out
		}
		choices := []w.UIPlacementVisibility{"", hidden, more, pinned}
		overrides, effective := buckets("override", choices), buckets("effective", choices[1:])
		var resolved []w.UIPlacementResolvedBucket
		for _, bucket := range effective {
			next := w.UIPlacementResolvedBucket{Scope: bucket.Scope, RegionID: bucket.RegionID}
			for _, entry := range bucket.Entries {
				next.Entries = append(next.Entries, w.UIPlacementResolvedEntry{ID: entry.ID, Visibility: entry.Visibility, Source: w.UIPlacementResolvedSourceReleased})
			}
			resolved = append(resolved, next)
		}
		state := func() w.UIPlacementState {
			var copied w.UIPlacementState
			if err := json.Unmarshal(encode(t, w.UIPlacementState{Layout: w.UIPlacementLayout{Overrides: overrides}, Effective: effective, Resolved: resolved}), &copied); err != nil {
				rt.Fatal(err)
			}
			return copied
		}
		got, was := state(), state()
		showBots(&got)
		for i, scope := range []w.UIPlacementScope{phone, wide} {
			form := []w.UIPlacementScope{"compact", "regular"}[i]
			chosen := botsChosen(overrides, "global", form, scope)
			before, after := shown(was)[i], shown(got)[i]
			if chosen && after != before {
				rt.Fatalf("%s: the user's choice was overruled: %q -> %q", scope, before, after)
			}
			if want := before; !chosen {
				if before == "" || before == hidden {
					want = pinned
				}
				if after != want {
					rt.Fatalf("%s: %q -> %q, want %q", scope, before, after, want)
				}
			}
			for j, bucket := range got.Resolved {
				if bucket.Scope != scope || bucket.RegionID != agentsDirectory {
					continue
				}
				for k, entry := range bucket.Entries {
					want := was.Resolved[j].Entries[k]
					if entry.ID == agentsBots && !chosen && want.Visibility == hidden {
						want.Visibility = pinned
					}
					if entry != want {
						rt.Fatalf("%s resolved: %+v, want %+v", scope, entry, want)
					}
				}
			}
		}
		if a, b := withoutBots(got), withoutBots(was); !reflect.DeepEqual(a.Effective, b.Effective) || !reflect.DeepEqual(a.Layout, b.Layout) {
			rt.Fatalf("something else changed:\n%s\n%s", encode(t, a), encode(t, b))
		}
		once := encode(t, got)
		if showBots(&got); string(encode(t, got)) != string(once) {
			rt.Fatalf("a second pass changed the answer:\n%s\n%s", once, encode(t, got))
		}
	})
}

// The settings tool reads what the apps show, can hide a section that is only shown by default, and lists no change of
// it when another entry of the region is edited.
func TestLayoutSettingReadsAndHidesBotsShownByDefault(t *testing.T) {
	ctx := t.Context()
	store := &platformtest.MemStore{}
	owner := w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "test-hub", ManagerID: "layouts"}
	listed := false
	s := NewSetting("layouts", func(context.Context) w.Hello { return w.Hello{UIPlacementsOwner: owner} }, func() Store { return store },
		func(context.Context, w.UIPlacementInvalidation) {}).WithBots(func() bool { return listed })
	const shownRow, hiddenRow = `["core/agents.directory-bots","pinned"]`, `["core/agents.directory-bots","hidden"]`
	effective := func() string {
		t.Helper()
		view, err := s.Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Surfaces map[string][]struct {
				Locations []w.UIPlacementScope `json:"locations"`
				Effective json.RawMessage      `json:"effective"`
			} `json:"surfaces"`
		}
		if err := json.Unmarshal([]byte(view), &out); err != nil {
			t.Fatal(err)
		}
		for _, surface := range out.Surfaces[string(agentsDirectory)] {
			if slices.Contains(surface.Locations, phone) {
				return string(surface.Effective)
			}
		}
		t.Fatalf("the phone's Agents list is missing")
		return ""
	}
	edit := func(action string, value json.RawMessage) *proposal {
		t.Helper()
		p, err := s.Prepare(ctx, action, value)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	apply := func(p *proposal) {
		t.Helper()
		if p == nil {
			t.Fatal("unexpected no-op")
		}
		if _, err := p.Apply(ctx); err != nil {
			t.Fatal(err)
		}
	}
	target := string(encode(t, botsTarget(phone)))
	hide := editValue(`{"op":"set_visibility","target":` + target + `,"visibility":"hidden"}`)

	if got := effective(); strings.Contains(got, shownRow) {
		t.Fatalf("shown without a bot: %s", got)
	}
	listed = true
	if got := effective(); !strings.Contains(got, shownRow) {
		t.Fatalf("not shown with a bot: %s", got)
	}
	other := edit("set", editValue(`{"op":"set_visibility","target":{"scope":"android:compact","region_id":"core/agents.directory-actions","id":"core/agents.directory-search"},"visibility":"pinned"}`))
	if other == nil || len(other.changes) != 1 || other.changes[0].target.ID != "core/agents.directory-search" {
		t.Fatalf("editing the search: %+v, want that one change", other)
	}
	p := edit("set", hide)
	if p == nil || len(p.changes) != 1 || p.changes[0].before.Visibility != pinned || p.changes[0].after.Visibility != hidden {
		t.Fatalf("hiding it: %+v, want one change from shown to hidden", p)
	}
	apply(p)
	if got := effective(); !strings.Contains(got, hiddenRow) {
		t.Fatalf("hidden by the user, still there: %s", got)
	}
	if edit("set", hide) != nil {
		t.Fatal("hiding it twice should be a no-op")
	}
	apply(edit("reset", json.RawMessage(target)))
	if got := effective(); !strings.Contains(got, shownRow) {
		t.Fatalf("after a reset the default is gone: %s", got)
	}
}

// Hiding the section and taking that back through the settings tool are changes at every scope that reaches an Android
// window, also where the edited scope itself reads hidden before and after (#42573).
func TestLayoutSettingHidesBotsAtEveryScope(t *testing.T) {
	for name, baseline := range map[string][]w.UIPlacementBucket{"untouched": nil, "recommendation accepted": publicRecommendation().Baseline} {
		for scope, covers := range map[w.UIPlacementScope][2]bool{
			"global": {true, true}, "compact": {true, false}, "regular": {false, true}, phone: {true, false}, wide: {false, true},
		} {
			t.Run(name+" "+string(scope), func(t *testing.T) {
				ctx := t.Context()
				client := botsFixture(t, baseline...)
				client.listed = true
				s := NewSetting("carrier", func(context.Context) w.Hello { return w.Hello{UIPlacementsOwner: client.owner} }, func() Store { return client.store },
					func(context.Context, w.UIPlacementInvalidation) {}).WithBots(func() bool { return client.listed })
				target := string(encode(t, botsTarget(scope)))
				edit := func(action, value string, want [2]w.UIPlacementVisibility) {
					t.Helper()
					was := shown(client.get(t, presentationPath))
					p, err := s.Prepare(ctx, action, json.RawMessage(value))
					if err != nil || p == nil {
						t.Fatalf("%s was dropped: %v", action, err)
					}
					named := map[w.UIPlacementScope]bool{}
					for _, change := range p.changes {
						if change.target.ID != agentsBots {
							t.Errorf("%s lists a change of %s", action, change.target.ID)
						}
						named[change.target.Scope] = true
					}
					for i, window := range []w.UIPlacementScope{phone, wide} {
						if named[window] != (was[i] != want[i]) {
							t.Errorf("%s names %v, but %s goes from %s to %s", action, named, window, was[i], want[i])
						}
					}
					if _, err := p.Apply(ctx); err != nil {
						t.Fatal(err)
					}
					if got := shown(client.get(t, presentationPath)); got != want {
						t.Fatalf("after %s: %v, want %v", action, got, want)
					}
					if again, err := s.Prepare(ctx, action, json.RawMessage(value)); err != nil || again != nil {
						t.Fatalf("%s twice should be a no-op: %+v, %v", action, again, err)
					}
				}
				both := [2]w.UIPlacementVisibility{pinned, pinned}
				hiddenThere := both
				for i := range hiddenThere {
					if covers[i] {
						hiddenThere[i] = hidden
					}
				}
				edit("set", string(editValue(`{"op":"set_visibility","target":`+target+`,"visibility":"hidden"}`)), hiddenThere)
				edit("reset", target, both)
			})
		}
	}
}

// An edit of another entry lists the same changes with a bot as without one, at a wide scope and in a window.
func TestLayoutSettingListsOtherEditsAsBefore(t *testing.T) {
	for _, scope := range []w.UIPlacementScope{"global", "compact", phone} {
		client := botsFixture(t, publicRecommendation().Baseline...)
		s := NewSetting("carrier", func(context.Context) w.Hello { return w.Hello{UIPlacementsOwner: client.owner} }, func() Store { return client.store },
			func(context.Context, w.UIPlacementInvalidation) {}).WithBots(func() bool { return client.listed })
		value := editValue(`{"op":"set_visibility","target":` + string(encode(t, w.UIPlacementTarget{Scope: scope, RegionID: agentsDirectory, ID: "core/agents.directory-sort"})) + `,"visibility":"hidden"}`)
		changes := func(listed bool) []layoutDiff {
			client.listed = listed
			p, err := s.Prepare(t.Context(), "set", value)
			if err != nil || p == nil {
				t.Fatalf("%s: %+v, %v", scope, p, err)
			}
			return p.changes
		}
		if without, with := changes(false), changes(true); !reflect.DeepEqual(with, without) || len(with) != 1 {
			t.Errorf("%s: with a bot %+v, without %+v", scope, with, without)
		}
	}
}
