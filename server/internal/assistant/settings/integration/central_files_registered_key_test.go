package integration_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
)

// TestCentralSettingsFilesDoNotNameRegisteredKey guards the core admission of #45225: a module-registered setting is
// described and bound entirely from its AddSetting registration. The four central files the issue names must not hard
// code the drill key (or any module-registered key): adding one must not require editing them. The key lives only in
// the test module and the generic registration machinery.
func TestCentralSettingsFilesDoNotNameRegisteredKey(t *testing.T) {
	// This test file is server/internal/assistant/settings/integration.
	root := filepath.Join("..", "..")
	files := []string{
		filepath.Join(root, "profile.go"),
		filepath.Join(root, "settings_tool.go"),
		filepath.Join(root, "settings", "catalog.go"),
		filepath.Join(root, "settingsmeta", "sidecar.go"),
	}
	for _, rel := range files {
		data, err := os.ReadFile(rel)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if strings.Contains(string(data), drillRegisteredSettingKey) {
			t.Errorf("%s names the module-registered key %q; it must come from the registration, not a central table", rel, drillRegisteredSettingKey)
		}
	}
	// The static manager catalog stays the central table for built-in keys only; the registered key is dynamic.
	for _, key := range settings.CatalogKeys() {
		if key == drillRegisteredSettingKey {
			t.Fatalf("the registered key %q entered the static manager catalog; it must be derived from the kernel registration", key)
		}
	}
}
