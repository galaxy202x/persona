package taskcaps

import (
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestPhoneToolPolicyDeclaresHealthFamily(t *testing.T) {
	for _, name := range []string{"phone_health_summary", "phone_health_samples", "phone_health_write_sample", "phone_health_request_access", "phone_workouts_list", "phone_workouts_recent", "phone_workout_detail", "phone_medications"} {
		policy, ok := PhoneToolPolicyFor(name)
		if !ok {
			t.Fatalf("no declaration for %q", name)
		}
		if policy.Module() != "health" || policy.SwitchCapability() != "phone_health" || !policy.SkipIPad() ||
			policy.IPadOnlyHintTemplate() != "tools/phone_health_no_ios_device" {
			t.Fatalf("%s policy = %+v, want health gate, iPad skip and iPad hint", name, policy)
		}
	}
	for _, name := range []string{"phone_calendar_events", "phone_device_info", "phone_location_current"} {
		if _, ok := PhoneToolPolicyFor(name); ok {
			t.Errorf("generic tool %q must have no special policy", name)
		}
	}
}

// A fictional family declared with the same restrictions must be handled by the generic lookup without any Hub
// code change: prefix/exact matching, the module gate and iPad skipping all come from the declaration.
func TestPhoneToolPolicyGenericForDeclaredFamilies(t *testing.T) {
	families := []phoneToolFamily{{
		prefixes: []string{"phone_fictional_"},
		names:    []string{"phone_fictional_exact"},
		policy: PhoneToolPolicy{
			module:               "fictional",
			switchCapability:     "fictional_switch",
			skipIPad:             true,
			disabledReply:        "fictional disabled",
			iPadOnlyHintTemplate: "tools/fictional_no_ios",
		},
	}}
	for _, name := range []string{"phone_fictional_read", "phone_fictional_exact"} {
		policy, ok := phoneToolPolicyFor(name, families)
		if !ok || policy.Module() != "fictional" || !policy.SkipIPad() {
			t.Fatalf("declared fictional tool %q: %+v ok=%v", name, policy, ok)
		}
	}
	if _, ok := phoneToolPolicyFor("phone_calendar_events", families); ok {
		t.Fatal("unrelated tool matched the fictional family")
	}
	if !PhoneToolSkipsIPad("phone_health_summary") {
		t.Fatal("health tools must skip iPad through the declaration")
	}
	if PhoneToolSkipsIPad("phone_calendar_events") {
		t.Fatal("generic tools must not skip iPad")
	}
}

func TestModuleSwitchAllowed(t *testing.T) {
	cases := []struct {
		name         string
		connected    bool
		capabilities []string
		effective    []string
		moduleID     string
		capability   string
		want         bool
	}{
		{"unconnected before handshake", false, nil, nil, "health", "phone_health", false},
		{"disconnected with a stale report", false, []string{"phone_health"}, []string{"modules", "module.health"}, "health", "phone_health", false},
		{"switch on, unclaimed", true, []string{"config.own", "phone_health"}, []string{"modules", "module.voice"}, "health", "phone_health", true},
		{"switch on, claimed", true, []string{"phone_health", "health_tell"}, []string{"modules", "module.health"}, "health", "phone_health", true},
		{"switch off", true, []string{"config.own"}, []string{"modules", "module.voice"}, "health", "phone_health", false},
		{"older manager with module flag on", true, []string{"config.own"}, []string{"modules", "module.health"}, "health", "phone_health", true},
		{"older manager without modules marker", true, []string{"config.own"}, nil, "health", "phone_health", false},
		{"fictional capability gate", true, []string{"fictional_switch"}, nil, "fictional", "fictional_switch", true},
		{"fictional module flag gate", true, nil, []string{"modules", "module.fictional"}, "fictional", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ModuleSwitchAllowed(tc.connected, tc.capabilities, tc.effective, tc.moduleID, tc.capability)
			if got != tc.want {
				t.Errorf("ModuleSwitchAllowed = %v, want %v", got, tc.want)
			}
		})
	}
}

// The gate opens only on a connected manager's word: exactly the switch capability or module.<id> flag lets a
// declared family through. The oracle is independent of the production table.
func TestModuleSwitchAllowedRapid(t *testing.T) {
	names := []string{"config.own", "health_tell", "health_intake", "phone_health", "module.health", "module.healthy", "modules", "module.voice", "phone_health_v2"}
	rapid.Check(t, func(rt *rapid.T) {
		list := func(label string) []string {
			return rapid.SliceOfDistinct(rapid.SampledFrom(names), rapid.ID[string]).Draw(rt, label)
		}
		connected, capabilities, effective := rapid.Bool().Draw(rt, "connected"), list("capabilities"), list("effective")
		want := connected && (slices.Contains(capabilities, "phone_health") || slices.Contains(effective, "module.health"))
		if got := ModuleSwitchAllowed(connected, capabilities, effective, "health", "phone_health"); got != want {
			rt.Fatalf("connected=%t capabilities=%v effective=%v: allowed=%t, want %t", connected, capabilities, effective, got, want)
		}
	})
}
