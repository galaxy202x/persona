package upgrade

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRunningHubPolicyIsTheCompiledOne(t *testing.T) {
	raw, err := PublishedHubPolicy()
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyPublishedHubPolicy(raw); err != nil {
		t.Fatal(err)
	}
	client := RunningHubPolicy().rules.Client
	if client.MinAppBuild != proto.MinAppBuild || client.MinClientProtocol != proto.MinClientProtocol || len(client.BuildFloors) != 0 {
		t.Fatalf("running client rules = %+v, want the floors in proto and no per-unit floor", client)
	}
}

// A signed URL from before signatures carried a platform is a client of no known unit.
func TestUnknownPlatformTakesNoPlatformFloor(t *testing.T) {
	units := HubPolicy{}.WithBuildFloors(map[string]int64{"ios": 100, "android": 100, "android/beta": 100})
	for _, channel := range []string{"", "beta"} {
		unknown := NewClientIdentity("", channel, 1, 2, 1)
		if got := units.CheckClientIdentity(1, unknown); got != ClientCompatible() {
			t.Errorf("channel %q: unknown platform = %v, want no platform floor", channel, got)
		}
		if got := units.WithClientFloors(10, 0).CheckClientIdentity(1, unknown); got != ClientTooOld() {
			t.Errorf("channel %q: unknown platform = %v, want the global floor", channel, got)
		}
	}
}

func TestAppIdentityReadsOldReports(t *testing.T) {
	policy := HubPolicy{}.WithBuildFloors(map[string]int64{"android": 10, "android/beta": 20})
	app := assistantwire.ClientApp{Platform: "android", Build: "15", ClientProtocol: 2, MinHubProtocol: 1}
	if got := policy.CheckClientIdentity(1, AppIdentity(app)); got != ClientCompatible() {
		t.Fatalf("a report without a channel = %v, want the platform's default unit", got)
	}
	app.Channel = "beta"
	if got := policy.CheckClientIdentity(1, AppIdentity(app)); got != ClientTooOld() {
		t.Fatalf("beta report = %v, want its own floor", got)
	}
}

// A device with several connections is one device, and a newly affected connection stands for it.
func TestClientAssessorCountsADeviceOnce(t *testing.T) {
	candidate, running := HubPolicy{}.WithClientFloors(0, 3), HubPolicy{}.WithClientFloors(0, 2)
	assessor := NewClientAssessor(candidate, 1, map[string]string{"phone": "Phone", "idle": "Idle"}).WithBaseline(running, 1)
	report := func(protocol int) assistantwire.ClientApp {
		return assistantwire.ClientApp{Platform: "ios", ClientProtocol: protocol, MinHubProtocol: 1}
	}
	for _, protocol := range []int{1, 2, 2} {
		if v, ok := assessor.Assess("phone", report(protocol), true); !ok || !v.Affected() || v.PreviouslyIncompatible() != (protocol == 1) {
			t.Fatalf("protocol %d: %+v, %v", protocol, v, ok)
		}
	}
	if _, ok := assessor.Assess("removed", report(1), true); ok {
		t.Fatal("a credential that is no longer registered was assessed")
	}
	c := assessor.Coverage()
	if len(assessor.Affected()) != 1 || c.KnownAffected() != 1 || c.NewlyAffected() != 1 || c.AlreadyIncompatible() != 0 ||
		c.ManageableObserved() != 1 || c.ManageableRejected() != 1 || c.UnobservedManageable() != 1 || !c.LastEntryLockout() {
		t.Fatalf("coverage = %+v, affected = %+v", c, assessor.Affected())
	}
}
