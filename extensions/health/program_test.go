package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

func TestManifestContributionsAndReadOnlyPackaging(t *testing.T) {
	var source map[string]any
	if err := json.Unmarshal(authorManifest, &source); err != nil {
		t.Fatal(err)
	}
	if source["id"] != "health" || source["publisher"] != "nwverse" || source["manifest_version"] != float64(1) {
		t.Fatalf("identity fields: %+v", source)
	}
	permissions, _ := source["permissions"].(map[string]any)
	storage, _ := permissions["storage"].(map[string]any)
	records, _ := storage["records"].([]any)
	wantRecords := []string{
		"entries", "operations", "state",
		"archive_samples", "archive_observations", "archive_progress", "archive_batches",
		"archive_settings", "archive_refs", "archive_parts", "archive_sweeps",
		"strength_exercises", "strength_sets", "strength_workouts",
		"strength_plans", "strength_drafts", "strength_receipts",
		"devices_tells", "devices_clients", "devices_workouts", "devices_workout_parts",
	}
	hub, _ := permissions["hub"].([]any)
	if len(permissions) != 2 || len(hub) != 2 || hub[0] != "device.relay:health-read" || hub[1] != "notify" {
		t.Fatalf("package permissions = %+v, want storage plus device.relay:health-read and notify", permissions)
	}
	if len(records) != len(wantRecords) {
		t.Fatalf("record grants = %+v, want %v", records, wantRecords)
	}
	for i, want := range wantRecords {
		if records[i] != want {
			t.Fatalf("record grant %d = %v, want %s (%+v)", i, records[i], want, records)
		}
	}
	contributes, _ := source["contributes"].(map[string]any)
	if len(contributes) != 2 {
		t.Fatalf("contributions = %+v, want ui.home and scoped shortcuts; device tools are host-managed", contributes)
	}
	ui, _ := contributes["ui"].([]any)
	if len(ui) != 1 {
		t.Fatalf("ui contributions = %+v", ui)
	}
	page, _ := ui[0].(map[string]any)
	if page["id"] != homeUI || page["placement"] != "nav_page" {
		t.Fatalf("home contribution = %+v", page)
	}
	shortcuts, _ := contributes["shortcuts"].([]any)
	if len(shortcuts) != 7 {
		t.Fatalf("shortcut contributions = %+v", shortcuts)
	}
	for _, point := range []string{"schedules", "tools", "device_relay", "app_endpoints"} {
		if _, exists := contributes[point]; exists {
			t.Fatalf("package root declares executable contribution %q", point)
		}
	}
	var packaged map[string]json.RawMessage
	if err := json.Unmarshal(manifest, &packaged); err != nil {
		t.Fatal(err)
	}
	if _, exists := packaged["icon"]; exists {
		t.Fatal("packaged runtime manifest must omit the source icon field")
	}
	var program extProgramInfo
	if err := json.Unmarshal(manifest, &program); err != nil {
		t.Fatal(err)
	}
	if program.ID != "health" || program.Version != "0.1.3" {
		t.Fatalf("program identity %+v", program)
	}
}

type extProgramInfo struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

func TestPackageTranslationsCoverEveryMessageAndManifestTitle(t *testing.T) {
	base := messages["en"]
	if len(base) == 0 {
		t.Fatal("no English messages")
	}
	for _, lang := range []string{"en", "ja", "zh-Hans"} {
		raw, err := os.ReadFile(filepath.Join("l10n", lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var translation struct {
			Name        string            `json:"name"`
			Description string            `json:"description"`
			UI          map[string]string `json:"ui"`
		}
		if err := json.Unmarshal(raw, &translation); err != nil {
			t.Fatal(err)
		}
		if translation.Name == "" || translation.Description == "" || translation.UI[homeUI] == "" {
			t.Fatalf("%s manifest translation is incomplete: %+v", lang, translation)
		}
		if len(messages[lang]) != len(base) {
			t.Fatalf("%s has %d message keys, English has %d", lang, len(messages[lang]), len(base))
		}
		for key := range base {
			if messages[lang][key] == "" {
				t.Fatalf("%s misses message %q", lang, key)
			}
		}
	}
}

func TestProtocolConformanceAndInstallRender(t *testing.T) {
	// Check performs the initialize handshake and renders every declared UI
	// contribution against the public wire contract.
	exttest.Check(t, manifest, exttest.Serve(t, Program()))

	host := exttest.StartWith(t, manifest, exttest.Serve(t, Program()), func(params *wire.InitializeParams) {
		params.Hub.Locale = "en"
	})
	var view wire.View
	err := host.Call("ui.render", wire.UIParams{
		Contribution: homeUI,
		Placement:    "nav_page",
		UIVersion:    6,
		Locale:       "en",
	}, &view)
	if err != nil {
		t.Fatalf("ui.render over protocol: %v", err)
	}
	if view.Title != "Health" || len(view.Sections) != 3 || !view.NoCache {
		t.Fatalf("home view over protocol: %+v", view)
	}
}

func TestInitializeWiresEveryAuthorizedRecordFeature(t *testing.T) {
	svc := newService(Options{Clock: fixedNowClock{}})
	exttest.StartWith(t, manifest, exttest.Serve(t, svc.program()), func(params *wire.InitializeParams) {
		params.Hub.OwnerRef = "owner-test"
		params.Hub.InstallationRef = "installation-test"
		params.Hub.Capabilities = []string{wire.HubCapabilityStorageRecords}
	})
	for _, area := range []healthapi.AreaID{healthapi.AreaIntake, healthapi.AreaStrength, healthapi.AreaArchive, healthapi.AreaDevices} {
		feature, ok := svc.registry.Feature(area)
		if !ok || feature.Page == nil || feature.Status == nil {
			t.Fatalf("area %s was not wired with a real feature: %+v", area, feature)
		}
	}
	for _, capability := range []healthapi.Capability{
		healthapi.CapabilityIntakeWrite, healthapi.CapabilityStrengthWrite,
		healthapi.CapabilityArchiveWrite, healthapi.CapabilityDeviceWrite,
	} {
		if !svc.access.Allows(capability) {
			t.Fatalf("authorized records did not allow %s", capability)
		}
	}
}

func TestInitializeWithoutRecordBindingStaysUnavailable(t *testing.T) {
	svc := newService(Options{Clock: fixedNowClock{}})
	exttest.StartWith(t, manifest, exttest.Serve(t, svc.program()), func(params *wire.InitializeParams) {
		params.Hub.OwnerRef = ""
		params.Hub.InstallationRef = ""
		params.Hub.Capabilities = []string{wire.HubCapabilityStorageRecords}
	})
	for _, area := range []healthapi.AreaID{healthapi.AreaIntake, healthapi.AreaStrength, healthapi.AreaArchive, healthapi.AreaDevices} {
		if _, ok := svc.registry.Feature(area); ok {
			t.Fatalf("area %s registered without a trusted installation binding", area)
		}
	}
	for _, capability := range []healthapi.Capability{
		healthapi.CapabilityIntakeWrite, healthapi.CapabilityStrengthWrite,
		healthapi.CapabilityArchiveWrite, healthapi.CapabilityDeviceWrite,
	} {
		if svc.access.Allows(capability) {
			t.Fatalf("missing binding unexpectedly allowed %s", capability)
		}
	}
}

type fixedNowClock struct{}

func (fixedNowClock) Now() time.Time { return fixedNow }

func TestDisableAndUninstallStopWithoutPackageState(t *testing.T) {
	dataDir := t.TempDir()
	run := exttest.Serve(t, Program())
	exttest.StartWith(t, manifest, run, func(params *wire.InitializeParams) {
		params.Hub.Locale = "en"
		if params.Extension != nil {
			params.Extension.DataDir = dataDir
		}
		if params.Plugin != nil {
			params.Plugin.DataDir = dataDir
		}
	})

	// The hub closes stdin when it disables or stops an extension. Uninstall
	// then removes the package; this test never enables record capabilities or
	// performs a write, so neither transition may leave local files behind.
	if err := run.ToProgram.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	select {
	case err := <-run.Exited:
		if err != nil {
			t.Fatalf("program exit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("program did not stop after the hub closed stdin")
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("package left state after disable/uninstall: %v", entries)
	}
}

func TestAttributedIconAndLicenseArePackaged(t *testing.T) {
	icon, err := os.ReadFile(filepath.Join("assets", "icon.png"))
	if err != nil {
		t.Fatal(err)
	}
	if len(icon) < 1024 || string(icon[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("icon is not a nonempty PNG: %d bytes", len(icon))
	}
	license, err := os.ReadFile(filepath.Join("assets", "LICENSE"))
	if err != nil {
		t.Fatal(err)
	}
	if len(license) == 0 {
		t.Fatal("empty icon license")
	}
}
