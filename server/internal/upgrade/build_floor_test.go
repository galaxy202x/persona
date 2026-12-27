package upgrade_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/upgrade"
)

// Apple's CFBundleVersion is a 12-digit UTC timestamp such as 202612241200,
// which exceeds int32 but fits int64. It must compare on its own scale.
const appleBuild int64 = 202612241200

func TestBuildUnitKeyNormalization(t *testing.T) {
	for _, tc := range []struct {
		platform, channel, want string
	}{
		{"Android", "Beta", "android/beta"},
		{" ios ", "", "ios"},
		{"ios-app", "", "ios"},
		{"macos-app", "beta", "macos/beta"},
		{"watchos-app", "", "watchos"},
		{"visionos-app", "", "visionos"},
		{"ios", "stable", "ios"},
		{"android", "release", "android"},
		{"harmony", "beta", "harmony/beta"},
		{"", "beta", "/beta"},
	} {
		if got := upgrade.BuildUnitKey(tc.platform, tc.channel); got != tc.want {
			t.Errorf("BuildUnitKey(%q,%q) = %q, want %q", tc.platform, tc.channel, got, tc.want)
		}
	}
}

func TestIsNativeBuildPlatform(t *testing.T) {
	for _, platform := range []string{"ios", "android", "harmony", "macos", "watchos", "", "ios-app"} {
		if !upgrade.IsNativeBuildPlatform(platform) {
			t.Errorf("IsNativeBuildPlatform(%q) = false, want true", platform)
		}
	}
	for _, platform := range []string{"web", "Web", " cli ", "CLI"} {
		if upgrade.IsNativeBuildPlatform(platform) {
			t.Errorf("IsNativeBuildPlatform(%q) = true, want false", platform)
		}
	}
}

// TestCheckClientIdentityPerUnitFloors proves independent int64 floors remove
// the cross-scale collision and keep CLI/Web on protocol-only admission.
func TestCheckClientIdentityPerUnitFloors(t *testing.T) {
	// Floors are stated on each platform's own numbering scale.
	policy := upgrade.HubPolicy{}.WithClientFloors(0, proto.MinClientProtocol).
		WithBuildFloors(map[string]int64{
			"ios":          appleBuild - 100, // 12-digit Apple scale
			"android":      100000,           // 6-digit versionCode
			"android/beta": 100001,           // beta sits one step under stable
			"harmony":      20261224,         // 8-digit Harmony scale
		})

	compat := upgrade.ClientCompatible()
	old := upgrade.ClientTooOld()
	hubOld := upgrade.HubTooOld()

	identity := func(platform, channel string, build int64, minHubProtocol int) upgrade.ClientIdentity {
		return upgrade.NewClientIdentity(platform, channel, build, proto.MinClientProtocol, minHubProtocol)
	}

	for _, tc := range []struct {
		name string
		id   upgrade.ClientIdentity
		want upgrade.ClientCompatibility
	}{
		{"apple above int32 floor", identity("ios", "", appleBuild, 1), compat},
		{"apple below its own floor", identity("ios", "", appleBuild-101, 1), old},
		{"apple exactly at floor", identity("ios", "", appleBuild-100, 1), compat},
		{"apple missing build", identity("ios", "", 0, 1), old},
		{"android on 6-digit scale", identity("android", "", 100000, 1), compat},
		{"android smaller number is not compared to apple scale", identity("android", "", 99999, 1), old},
		{"android beta below beta floor", identity("android", "beta", 100000, 1), old},
		{"android beta at beta floor", identity("android", "beta", 100001, 1), compat},
		{"android beta key case-insensitive", identity("Android", "Beta", 100001, 1), compat},
		{"harmony on its scale", identity("harmony", "", 20261224, 1), compat},
		{"harmony old", identity("harmony", "", 20261223, 1), old},
		// CLI/Web carry no native build and must not be killed by positive floors.
		{"cli exempt from apple-scale floor", identity("cli", "", 0, 1), compat},
		{"web exempt from android floor", identity("web", "", 0, 1), compat},
		{"web with stray huge build still exempt", identity("web", "", appleBuild, 1), compat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := policy.CheckClientIdentity(proto.Protocol, tc.id); got != tc.want {
				t.Fatalf("CheckClientIdentity = %v, want %v", got, tc.want)
			}
		})
	}

	// The hub-protocol floor still takes precedence as HubTooOld.
	oldHubIdentity := identity("ios", "", appleBuild, proto.Protocol+1)
	if got := policy.CheckClientIdentity(proto.Protocol, oldHubIdentity); got != hubOld {
		t.Fatalf("hub floor = %v, want %v", got, hubOld)
	}
}

// TestCheckClientIdentityProtocolPresence covers the missing-declaration cases
// for a policy that only declares per-unit floors (no global build floor).
func TestCheckClientIdentityProtocolPresence(t *testing.T) {
	policy := upgrade.HubPolicy{}.WithBuildFloors(map[string]int64{"ios": 100})
	for _, id := range []upgrade.ClientIdentity{
		upgrade.NewClientIdentity("ios", "", 200, 0, 1),
		upgrade.NewClientIdentity("ios", "", 200, 2, 0),
	} {
		if got := policy.CheckClientIdentity(proto.Protocol, id); got != upgrade.ClientTooOld() {
			t.Fatalf("missing protocol declaration = %v, want app_too_old", got)
		}
	}
	// A protocol-only client (web) still needs both protocol declarations.
	web := upgrade.NewClientIdentity("web", "", 0, 0, 1)
	if got := policy.CheckClientIdentity(proto.Protocol, web); got != upgrade.ClientTooOld() {
		t.Fatalf("web missing protocol = %v, want app_too_old", got)
	}
}

// TestLegacyGlobalFloorProjectionUnchanged ensures the old single integer path
// and the identity path reach the same verdict when no per-unit table exists.
func TestLegacyGlobalFloorProjectionUnchanged(t *testing.T) {
	policy := upgrade.HubPolicy{}.WithClientFloors(10, proto.MinClientProtocol)
	for _, tc := range []struct {
		platform string
		build    int64
		want     upgrade.ClientCompatibility
	}{
		{"ios", 10, upgrade.ClientCompatible()},
		{"android", 9, upgrade.ClientTooOld()},
		{"ios", 0, upgrade.ClientTooOld()},
		{"cli", 0, upgrade.ClientCompatible()},
		{"web", 0, upgrade.ClientCompatible()},
	} {
		legacy := policy.CheckClientIdentity(proto.Protocol, upgrade.NewClientIdentity(tc.platform, "", int64(int(tc.build)), proto.MinClientProtocol, 1))
		identity := policy.CheckClientIdentity(proto.Protocol,
			upgrade.NewClientIdentity(tc.platform, "", tc.build, proto.MinClientProtocol, 1))
		if legacy != tc.want || identity != tc.want || legacy != identity {
			t.Fatalf("%s build=%d legacy=%v identity=%v want %v", tc.platform, tc.build, legacy, identity, tc.want)
		}
	}
}

// TestCheckClientInventoryIdentityThreadsPlatform proves the inventory
// convenience check resolves per-unit floors from the platform it is given,
// including the Apple "-app" surface suffix, instead of an empty identity.
func TestCheckClientInventoryIdentityThreadsPlatform(t *testing.T) {
	policy := upgrade.HubPolicy{}.WithBuildFloors(map[string]int64{"ios": 202612241200})
	for _, tc := range []struct {
		platform string
		build    int
		want     upgrade.ClientCompatibility
	}{
		{"ios", 202612241199, upgrade.ClientTooOld()},
		{"ios-app", 202612241199, upgrade.ClientTooOld()},
		{"ios-app", 202612241200, upgrade.ClientCompatible()},
		{"android", 1, upgrade.ClientCompatible()}, // no android floor; protocol is satisfied
	} {
		got := policy.CheckClientIdentity(proto.Protocol, upgrade.NewClientIdentity(tc.platform, "", int64(tc.build), proto.MinClientProtocol, 1))
		if got != tc.want {
			t.Errorf("CheckClient(%q, %d) = %v, want %v", tc.platform, tc.build, got, tc.want)
		}
	}
}

// TestBuildFloorsDeclaredInPolicyJSON verifies format-1 declarations can carry
// the per-unit table while the legacy fields remain optional and validated.
func TestBuildFloorsDeclaredInPolicyJSON(t *testing.T) {
	raw := []byte(`{"format":1,"client":{"min_client_protocol":2,` +
		`"build_floors":{"ios":202612241200,"android/beta":100001}}}`)
	policy, err := upgrade.ParseHubPolicy(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !policy.ReadsClients() {
		t.Fatal("policy with build_floors must read clients")
	}
	got := policy.CheckClientIdentity(proto.Protocol,
		upgrade.NewClientIdentity("ios", "", 202612241199, 2, 1))
	if got != upgrade.ClientTooOld() {
		t.Fatalf("declared ios floor verdict = %v, want too old", got)
	}

	for _, bad := range []string{
		`{"format":1,"client":{"build_floors":{"IOS":1}}}`,      // uppercase key
		`{"format":1,"client":{"build_floors":{"android/":1}}}`, // empty channel
		`{"format":1,"client":{"build_floors":{"android/beta/x":1}}}`,
		`{"format":1,"client":{"build_floors":{"ios/stable":1}}}`, // default-channel alias
		`{"format":1,"client":{"build_floors":{"ios/release":1}}}`,
		`{"format":1,"client":{"build_floors":{"ios":-1}}}`, // negative floor
	} {
		if _, err := upgrade.ParseHubPolicy([]byte(bad)); err == nil {
			t.Fatalf("expected invalid declaration to fail: %s", bad)
		}
	}
}
