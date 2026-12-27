package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// The list has each module its build tags keep, and the kernel loads exactly that list. Run with -tags
// persona_core_only or persona_without_<id> as well (scripts/ci/server.sh).
func TestBuiltinFollowsTheBuildTags(t *testing.T) {
	var ids []string
	for _, m := range Builtin() {
		ids = append(ids, m.Info().ID)
	}
	if !slices.Equal(ids, wantModules) {
		t.Fatalf("built-in modules %v, want %v for this build's tags", ids, wantModules)
	}
	if got := kernel.Builtin(); len(got) != len(ids) {
		t.Fatalf("the kernel was provided %d modules, the list has %d", len(got), len(ids))
	}
	k := kernel.New(Builtin(), nil, t.Logf)
	for _, id := range wantModules {
		if !k.Loaded(id) {
			t.Errorf("%s is compiled in but does not load: %s", id, k.Skipped(id))
		}
	}
}

// Every built-in module announces its own flag, module.<id>: a publishing hub's hello carries the "modules" marker, so
// a client that gates a module turns it off when the flag is missing (docs/architecture/core-and-modules.md, "Hub
// flags"). A module without the flag would vanish from every client of a current hub.
func TestEveryBuiltinModuleAnnouncesItsFlag(t *testing.T) {
	for _, m := range Builtin() {
		info := m.Info()
		if want := "module." + info.ID; info.Feature != want {
			t.Errorf("module %s has feature %q in module.json, want %q", info.ID, info.Feature, want)
		}
	}
}

// The hub relays only the patterns in assistantwire's lists, not what a manifest declares: a hub_routes entry missing from
// them is served by the assistant and answers 404 to every client.
func TestHubRelaysEveryManifestRoute(t *testing.T) {
	relayed := slices.Concat(assistantwire.Routes, assistantwire.InboxRoutes)
	for _, m := range Builtin() {
		info := m.Info()
		for _, route := range info.HubRoutes {
			if !slices.Contains(relayed, route) {
				t.Errorf("module %s declares %q in module.json, but the hub does not relay it: add it to assistantwire.Routes", info.ID, route)
			}
		}
	}
}

// A client-only module (modapi.ClientModules) has no server half; once one exists, its manifest announces the flag and
// its load state decides, so the id leaves the list in that PR.
func TestNoBuiltinModuleIsListedAsClientOnly(t *testing.T) {
	for _, m := range Builtin() {
		if id := m.Info().ID; slices.Contains(modapi.ClientModules(), id) {
			t.Errorf("module %s is built in: remove it from modapi.ClientModules", id)
		}
	}
}

// Every built-in module whose manifest declares "default": "off" is in modapi.OptInModules, and vice versa for
// compiled-in modules: the manifest and the host's opt-in list (used on core-only builds too) never drift.
func TestManifestDefaultMatchesOptInModules(t *testing.T) {
	optIn := modapi.OptInModules()
	for _, m := range Builtin() {
		info := m.Info()
		if !info.Default.Valid() {
			t.Errorf("module %s has invalid default %q in module.json", info.ID, info.Default)
		}
		if info.DefaultOff() != slices.Contains(optIn, info.ID) {
			t.Errorf("module %s has default %q in module.json, opt-in list membership is %v", info.ID, info.Default, slices.Contains(optIn, info.ID))
		}
	}
}

// Every built-in module whose default-on -> opt-in transition preserves prior enabled state on upgrade must
// appear in modapi.OptInModules in canonical sorted, unique order, and declare "default": "off" when built in.
func TestOptInUpgradePreserveModulesSubsetOfOptIn(t *testing.T) {
	optIn := modapi.OptInModules()
	preserve := modapi.OptInUpgradePreserveModules()
	sorted := slices.Compact(slices.Sorted(slices.Values(preserve)))
	if !slices.Equal(preserve, sorted) {
		t.Fatalf("OptInUpgradePreserveModules = %v, want sorted unique %v", preserve, sorted)
	}
	for _, id := range preserve {
		if !slices.Contains(optIn, id) {
			t.Errorf("OptInUpgradePreserveModules contains %q, which is not in OptInModules %v", id, optIn)
		}
	}
	for _, m := range Builtin() {
		info := m.Info()
		if slices.Contains(preserve, info.ID) && !info.DefaultOff() {
			t.Errorf("module %s is in OptInUpgradePreserveModules but manifest default is %q, want %q", info.ID, info.Default, modapi.DefaultOff)
		}
	}
}
