package updateprogram

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

const appleTwelveDigitBuild int64 = 202612241200

func TestClientIncompatibilityInt64AndChannelFloors(t *testing.T) {
	policy := installupgrade.HubPolicy{}.WithClientFloors(0, proto.MinClientProtocol).
		WithBuildFloors(map[string]int64{
			"ios":          appleTwelveDigitBuild - 100,
			"android":      100002,
			"android/beta": 100001,
		})

	evaluate := func(info BuildInfo) string {
		t.Helper()
		code, err := ClientIncompatibility(policy, info)
		if err != nil && code == "" {
			t.Fatalf("error without code: %v", err)
		}
		return code
	}

	base := BuildInfo{ClientProtocol: proto.MinClientProtocol, MinHubProtocol: 1}

	// A >32-bit Apple build parses and compares on the 12-digit scale.
	iosNew := base
	iosNew.Platform, iosNew.Build = "ios", appleTwelveDigitBuild
	if code := evaluate(iosNew); code != "" {
		t.Fatalf("current Apple build rejected: %s", code)
	}
	iosOld := iosNew
	iosOld.Build = appleTwelveDigitBuild - 101
	if code := evaluate(iosOld); code != "app_too_old" {
		t.Fatalf("old Apple build code = %q, want app_too_old", code)
	}

	// Missing build is rejected when a native floor is positive.
	iosMissing := base
	iosMissing.Platform = "ios"
	if code := evaluate(iosMissing); code != "app_too_old" {
		t.Fatalf("missing Apple build code = %q, want app_too_old", code)
	}

	// Android beta and stable are independent units.
	androidBeta := base
	androidBeta.Platform, androidBeta.Channel, androidBeta.Build = "android", "beta", 100000
	if code := evaluate(androidBeta); code != "app_too_old" {
		t.Fatalf("beta below its floor code = %q, want app_too_old", code)
	}
	androidBeta.Build = 100001
	if code := evaluate(androidBeta); code != "" {
		t.Fatalf("beta at its floor rejected: %s", code)
	}
	androidStable := base
	androidStable.Platform, androidStable.Build = "android", 100000
	if code := evaluate(androidStable); code != "app_too_old" {
		t.Fatalf("stable at beta-era code must be judged on stable floor: %q", code)
	}
	androidStable.Build = 100002
	if code := evaluate(androidStable); code != "" {
		t.Fatalf("stable at its floor rejected: %s", code)
	}

	// CLI and Web stay protocol-only even with large positive native floors.
	for _, platform := range []string{"cli", "web"} {
		exempt := base
		exempt.Platform, exempt.Build = platform, appleTwelveDigitBuild
		if code := evaluate(exempt); code != "" {
			t.Fatalf("%s rejected by native floor: %s", platform, code)
		}
	}
}

// TestClientIncompatibilityGlobalFloor keeps the verdict and wording of a policy that declares only the global floor.
func TestClientIncompatibilityGlobalFloor(t *testing.T) {
	policy := installupgrade.HubPolicy{}.WithClientFloors(10, proto.MinClientProtocol)
	info := BuildInfo{Platform: "android", Build: 9, ClientProtocol: proto.MinClientProtocol, MinHubProtocol: 1}
	code, err := ClientIncompatibility(policy, info)
	if code != "app_too_old" || err == nil {
		t.Fatalf("got code=%q err=%v; want app_too_old with a message", code, err)
	}

	info.Build = 10
	if code, err := ClientIncompatibility(policy, info); code != "" || err != nil {
		t.Fatalf("matching floor: code=%q err=%v", code, err)
	}
}
