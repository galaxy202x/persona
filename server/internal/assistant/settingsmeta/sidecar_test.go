package settingsmeta

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestManagerCatalogCoverage(t *testing.T) {
	// Use the compiled registry so Go resolves constant aliases across packages.
	want := settings.CatalogKeys()
	if len(want) == 0 {
		t.Fatal("manager catalog is empty")
	}
	view, ok := New(true).View()
	if !ok {
		t.Fatal("sidecar is not available after opt-in")
	}
	keyPattern := regexp.MustCompile(`^[a-z][a-z0-9_.]*$`)
	defaultPattern := regexp.MustCompile(`^(none|bool:(true|false)|int:[0-9]+|(choice|empty|policy):[a-z0-9_-]+)$`)
	var got []string
	for _, entry := range view.Entries {
		got = append(got, string(entry.Key))
		if !keyPattern.MatchString(string(entry.Key)) || !defaultPattern.MatchString(string(entry.Default)) || strings.TrimSpace(entry.Impact) == "" {
			t.Errorf("invalid key, default or impact for %q: %+v", entry.Key, entry)
		}
		if entry.Scope != account && entry.Scope != device && entry.Scope != followAccount {
			t.Errorf("unknown scope for %q: %q", entry.Key, entry.Scope)
		}
		if entry.Exposure != basic && entry.Exposure != advanced && entry.Exposure != experimental {
			t.Errorf("unknown exposure for %q: %q", entry.Key, entry.Exposure)
		}
		if entry.Risk != low && entry.Risk != medium && entry.Risk != high {
			t.Errorf("unknown risk for %q: %q", entry.Key, entry.Risk)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("sidecar keys (%d): %v\nmanager catalog keys (%d): %v", len(got), got, len(want), want)
	}
	t.Logf("sidecar covers all %d registered keys", len(want))
}

func TestPermissionTierMetadata(t *testing.T) {
	entry := settings.ManagerEntry(settings.PermissionTierKey, nil)
	view, _ := New(true).View()
	want := assistantwire.SettingMetadata{
		Key: "assistant.permission_tier", Scope: account, Exposure: advanced, Risk: high,
		Default: "choice:" + dispatchcap.TierDefault, Impact: entry.About,
	}
	if !slices.Contains(view.Entries, want) {
		t.Errorf("missing expected metadata: %+v", want)
	}
}

func TestDaemonAlertTargetsMetadata(t *testing.T) {
	const key = "assistant.daemon_alert_targets"
	view, _ := New(true).View()
	want := assistantwire.SettingMetadata{
		Key: key, Scope: account, Exposure: advanced, Risk: high, Default: "empty:list",
		Impact: settings.ManagerEntry(key, nil).About,
	}
	if !slices.Contains(view.Entries, want) {
		t.Errorf("missing expected metadata: %+v", want)
	}
}

func TestViewIsDetached(t *testing.T) {
	sidecar := New(true)
	first, _ := sidecar.View()
	entry := first.Entries[0]
	first.Entries[0] = assistantwire.SettingMetadata{}
	second, _ := sidecar.View()
	if second.Entries[0] != entry || second.CatalogHash != first.CatalogHash {
		t.Fatal("changing the caller's response changed the sidecar")
	}
}
