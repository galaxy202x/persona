package updateprogram

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPruneClientApps(t *testing.T) {
	now := time.Now()
	m := map[string]assistantwire.ClientApp{"old": {Platform: "ios", SeenAt: now.Add(-ClientAppsMaxAge - time.Hour)}}
	for i := range ClientAppsMax + 3 {
		m[string(rune('a'+i))] = assistantwire.ClientApp{Platform: "ios", SeenAt: now.Add(-time.Duration(i) * time.Minute)}
	}
	PruneClientApps(m, now)
	if len(m) != ClientAppsMax {
		t.Fatalf("kept %d", len(m))
	}
	if _, ok := m["old"]; ok {
		t.Fatal("a device not seen for half a year must go")
	}
	if _, ok := m["a"]; !ok {
		t.Fatal("the newest must stay")
	}
}

func TestClientAppUnit(t *testing.T) {
	for raw, want := range map[string]string{"": "", "stable": "", "Release": "", "Beta": "beta", "not a channel": ""} {
		if got := ClientAppChannel(raw); got != want {
			t.Errorf("channel %q = %q, want %q", raw, got, want)
		}
	}
	for raw, want := range map[string]string{"iOS-app": "ios", "android": "android", "": ""} {
		if got := ClientAppPlatform(raw); got != want {
			t.Errorf("platform %q = %q, want %q", raw, got, want)
		}
	}
}
