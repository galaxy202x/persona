package extmgr

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// handoffShown is id's market_handoff as the owner's two existing reads answer it: the extension's own page
// (personad extension show; "" when it is not listed) and the upgrades list (personad extension upgrades).
func handoffShown(t *testing.T, h *Manager, phone, id string) (page, list string) {
	t.Helper()
	mux := h.routes()
	if code, out := call(t, mux, "GET", "/api/v1/extensions/"+id+"/-/", phone, ""); code == 200 {
		page, _ = out["market_handoff"].(string)
	}
	code, out := call(t, mux, "GET", "/api/v1/extensions/-/upgrades", phone, "")
	if code != 200 {
		t.Fatalf("upgrades: %d %v", code, out)
	}
	handoffs, _ := out["market_handoffs"].(map[string]any)
	list, _ = handoffs[id].(string)
	return page, list
}

// Each installation state of a built-in has a definite answer on the reads the owner already has.
func TestMarketHandoffStates(t *testing.T) {
	t.Run("saved, on and granted: goes in by itself", func(t *testing.T) {
		h, phone, reg, _ := autoHandoffHub(t, true)
		publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
		if page, list := handoffShown(t, h, phone, standardID); page != upgradeAvailable || list != upgradeAvailable {
			t.Fatalf("before = %q, %q", page, list)
		}
		h.extensionUpgrades().upgrade(t.Context())
		if got := reg.SnapshotExact(standardID).Record.Source; got != extension.SourceInstalled {
			t.Fatalf("source = %q, want the market package", got)
		}
		if page, list := handoffShown(t, h, phone, standardID); page != "" || list != "" {
			t.Fatalf("a market extension still has a handoff: %q, %q", page, list)
		}
		waitLong(t, "the upgrade to settle", func() bool {
			s, err := h.extensionUpgrades().settingsForTest(t.Context())
			return err == nil && s.Last[standardID].Kind == "upgraded"
		})
	})
	t.Run("saved, on and granted, but the market has no such package", func(t *testing.T) {
		h, phone, _, _ := autoHandoffHub(t, true)
		if page, list := handoffShown(t, h, phone, standardID); page != handoffNotOffered || list != handoffNotOffered {
			t.Fatalf("handoff = %q, %q", page, list)
		}
	})
	t.Run("the market package asks for more", func(t *testing.T) {
		h, phone, reg, _ := autoHandoffHub(t, true)
		dir := fixtureMarketDir(t, "9.9.9")
		path := filepath.Join(dir, extension.ManifestFile)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		permissions, _ := m["permissions"].(map[string]any)
		if permissions == nil {
			permissions = map[string]any{}
		}
		permissions["network"] = []string{"more.example.com"}
		m["permissions"] = permissions
		if raw, err = json.Marshal(m); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		publishFixtureMarket(t, h, phone, dir)
		h.extensionUpgrades().upgrade(t.Context())
		if got := reg.SnapshotExact(standardID).Record.Source; got != extension.SourceBuiltin {
			t.Fatalf("source = %q: more permissions went in unasked", got)
		}
		if page, list := handoffShown(t, h, phone, standardID); page != upgradeNeedsConsent || list != upgradeNeedsConsent {
			t.Fatalf("handoff = %q, %q", page, list)
		}
	})
	t.Run("switched off", func(t *testing.T) {
		h, phone, reg, _ := autoHandoffHub(t, true)
		if err := reg.SetEnabled(t.Context(), standardID, false, "test"); err != nil {
			t.Fatal(err)
		}
		publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
		if page, list := handoffShown(t, h, phone, standardID); page != handoffDisabled || list != handoffDisabled {
			t.Fatalf("handoff = %q, %q", page, list)
		}
	})
	t.Run("on by default and never saved", func(t *testing.T) {
		h, phone, reg, store := autoHandoffHub(t, true, false)
		publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
		if p := reg.SnapshotExact(standardID); !p.Record.Enabled || !p.Record.MemoryOnlyBuiltin() {
			t.Fatalf("not a running, never saved built-in: %+v", p.Record)
		}
		h.extensionUpgrades().upgrade(t.Context())
		if page, list := handoffShown(t, h, phone, standardID); page != handoffNotSaved || list != handoffNotSaved {
			t.Fatalf("handoff = %q, %q", page, list)
		}
		store.mu.Lock()
		defer store.mu.Unlock()
		if row, saved := store.rows[standardID]; saved {
			t.Fatalf("a look installed it: %+v", row)
		}
	})
	t.Run("off by default and never saved", func(t *testing.T) {
		h, phone, store := unsavedBuiltinHub(t, false)
		publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
		if p := h.extensions.reg.SnapshotExact(standardID); p.Record.Enabled || !p.Record.MemoryOnlyBuiltin() {
			t.Fatalf("not a switched-off, never saved built-in: %+v", p.Record)
		}
		if page, list := handoffShown(t, h, phone, standardID); page != handoffDisabled || list != handoffDisabled {
			t.Fatalf("handoff = %q, %q", page, list)
		}
		if review := reviewShown(t, h, phone, ""); len(review.HandoffReview) != 0 {
			t.Fatalf("a switched-off built-in is offered: %+v", review.HandoffReview)
		}
		requireNoRow(t, store)
	})
	t.Run("module switched off", func(t *testing.T) {
		const id = "weekly-review"
		if _, ok := builtinext.LookupProgram(id); !ok {
			t.Skip("the weekly-review module is not in this build")
		}
		h := newTestManager(t)
		h.SyncModules(moduleswitch.Off(id))
		h.store = &marketTestStore{extensionStore: newExtensionStore()}
		startTestExtensions(t, h)
		if page, list := handoffShown(t, h, deviceToken("dev_phone", roleFull), id); page != "" || list != handoffModuleOff {
			t.Fatalf("handoff = %q, %q", page, list)
		}
	})
	t.Run("module switched off while running", func(t *testing.T) {
		h, phone, reg, _ := autoHandoffHub(t, true)
		reg.HoldModule(standardID, true)
		if _, list := handoffShown(t, h, phone, standardID); list != handoffModuleOff {
			t.Fatalf("handoff = %q", list)
		}
		reg.HoldModule(standardID, false)
		if page, list := handoffShown(t, h, phone, standardID); page != handoffNotOffered || list != handoffNotOffered {
			t.Fatalf("switched on again: %q, %q", page, list)
		}
	})
	t.Run("voice written in hub.json", func(t *testing.T) {
		h := voiceHub(t, newExtensionStore(), voiceEntry("talk"))
		phone := deviceToken("dev_phone", roleFull)
		if page, list := handoffShown(t, h, phone, "talk"); page != handoffHubJSON || list != handoffHubJSON {
			t.Fatalf("handoff = %q, %q", page, list)
		}
	})
	t.Run("voice from its form, and a built-in with no package", func(t *testing.T) {
		h := voiceHub(t, newExtensionStore())
		phone := deviceToken("dev_phone", roleFull)
		if page, list := handoffShown(t, h, phone, voiceExtensionID); page != handoffManual || list != handoffManual {
			t.Fatalf("voice = %q, %q", page, list)
		}
		if page, list := handoffShown(t, h, phone, "cua"); page != handoffBuiltinOnly || list != handoffBuiltinOnly {
			t.Fatalf("cua = %q, %q", page, list)
		}
	})
}

// A build that adds a permission to a built-in under the same version keeps the program running on what the owner
// approved, leaves its row alone and holds the handoff. It used to say nothing about it: second-opinion and
// weekly-review stayed built in after their manifests gained models.catalog.read (#37341). Approving the permission
// releases the handoff to a package with the same capabilities.
func TestMarketHandoffWaitsForAPermissionTheBuiltinGained(t *testing.T) {
	const gained = "models.catalog.read"
	for _, id := range []string{"second-opinion", "weekly-review"} {
		t.Run(id, func(t *testing.T) {
			ctx := t.Context()
			h, current, market, rec := realAutoHandoffHub(t, id, true)
			// The helper's owner switch started the program, which reads the registry this test replaces.
			if hp := h.extensions.get(id); hp != nil && hp.proc != nil {
				hp.proc.Stop()
			}
			store := h.store.(*marketTestStore)
			raw, err := os.ReadFile(filepath.Join("../../extensions", id, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			var older map[string]any
			if err := json.Unmarshal(raw, &older); err != nil {
				t.Fatal(err)
			}
			permissions := older["permissions"].(map[string]any)
			var hub []any
			for _, scope := range permissions["hub"].([]any) {
				if scope != gained {
					hub = append(hub, scope)
				}
			}
			if len(hub) == len(permissions["hub"].([]any)) {
				t.Fatalf("the manifest no longer asks for %s", gained)
			}
			permissions["hub"] = hub
			olderRaw, err := json.Marshal(older)
			if err != nil {
				t.Fatal(err)
			}
			start := func(manifest []byte) *extension.Registry {
				reg := extension.NewRegistry(h.extensions.root, store, nil, h.build.Number)
				desc := builtinext.StandardExtension{Module: id, Subcommand: id, Manifest: manifest, AutoHandoff: true}
				if err := h.addStandardBuiltin(reg, desc); err != nil {
					t.Fatal(err)
				}
				if err := reg.Load(ctx); err != nil {
					t.Fatal(err)
				}
				h.extensions.mu.Lock()
				h.extensions.reg = reg
				h.extensions.mu.Unlock()
				return reg
			}
			store.mu.Lock()
			delete(store.rows, id)
			store.mu.Unlock()
			reg := start(olderRaw)
			if err := reg.SetEnabled(ctx, id, true, "test"); err != nil {
				t.Fatal(err)
			}
			saved := reg.SnapshotExact(id).Record

			reg = start(raw)
			p := reg.SnapshotExact(id)
			if p.PendingBuiltin == nil || !p.Record.Enabled || p.Problem != "" || !p.Record.UpdatedAt.Equal(saved.UpdatedAt) ||
				p.Record.Version != current.Record.Version {
				t.Fatalf("not running on the older grant: pending=%v record=%+v problem=%q", p.PendingBuiltin != nil, p.Record, p.Problem)
			}
			d := h.extensions.detail(ctx, p)
			if d.Market != "" || d.AutoUpgrade != nil || d.Upgrade != nil || d.UpgradeNote != nil {
				t.Fatalf("not the reported symptom: %+v", d.ExtensionView)
			}
			if d.MarketHandoff != upgradeNeedsConsent || len(d.PendingPermissions) != 1 || d.PendingDigest == "" {
				t.Fatalf("handoff %q, pending %+v (%q)", d.MarketHandoff, d.PendingPermissions, d.PendingDigest)
			}

			if err := reg.ApproveBuiltinUpgrade(ctx, id, d.PendingDigest, "test"); err != nil {
				t.Fatal(err)
			}
			p = reg.SnapshotExact(id)
			if id == "weekly-review" {
				// Approving the built-in scope does not grant the market's new tools.
				if len(market.MCPTools()) == 0 || !extension.AutoUpgradeNeedsConsent(p, market) {
					t.Fatal("the published weekly review tools still need consent")
				}
				// Isolate the original scope change with an otherwise identical package.
				withoutTools := *market
				withoutTools.Contributes = maps.Clone(market.Contributes)
				delete(withoutTools.Contributes, mcpToolsPoint)
				market = &withoutTools
			}
			if !h.autoHandoffEligible(p) || !h.builtinAutoMarketUpgrade(rec, &extension.MarketEntry{Parsed: market}) ||
				extension.AutoUpgradeNeedsConsent(p, market) {
				t.Fatalf("once approved, the market package still waits: %+v", p.Record)
			}
		})
	}
}

// The command names every reason in words, once: a built-in with a newer version is in the list above already.
func TestPrintHandoffs(t *testing.T) {
	handoffs := map[string]string{"github": upgradeNeedsConsent}
	for _, reason := range []string{upgradeNeedsConsent, upgradeIncompatible, handoffDisabled, handoffNotSaved, handoffModuleOff,
		handoffHubJSON, handoffManual, handoffBuiltinOnly, handoffNotOffered, handoffBlocked} {
		handoffs["x-"+strings.ReplaceAll(reason, "_", "-")] = reason
	}
	for _, l := range i18n.Langs {
		var b bytes.Buffer
		printUpgrades(l, &b, upgradesView{Auto: true, MarketHandoffs: handoffs,
			Upgrades: []ExtensionUpgrade{{ID: "github", Market: "official", From: "1.0.0", To: "1.0.0", State: upgradeNeedsConsent}}})
		out := b.String()
		if strings.Count(out, "github") != 2 || !strings.Contains(out, "personad extension upgrade x-needs-permission --approve-builtin") { // its line and the command in it
			t.Fatalf("%s:\n%s", l, out)
		}
		seen := map[string]bool{}
		for id := range handoffs {
			if id == "github" {
				continue
			}
			_, rest, ok := strings.Cut(out, "  "+id+" ")
			text, _, _ := strings.Cut(rest, "\n")
			if text = strings.TrimSpace(text); !ok || text == "" || strings.Contains(text, "extmgr-cli.") || seen[text] {
				t.Errorf("%s: %s reads %q", l, id, text)
			}
			seen[text] = true
		}
	}
}
