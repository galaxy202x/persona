package taskcaps

import "slices"

// PhoneToolPolicy declares how the Hub treats a phone tool family. The Hub applies the same rule to every policy;
// the feature itself owns its declaration here instead of the Hub naming the feature.
type PhoneToolPolicy struct {
	module               string
	switchCapability     string
	skipIPad             bool
	disabledReply        string
	iPadOnlyHintTemplate string
}

// Module is the manager module id whose module.<id> flag proves the switch is on.
func (p PhoneToolPolicy) Module() string { return p.module }

// SwitchCapability is the hello capability that proves the switch is on even when the module flag is absent.
func (p PhoneToolPolicy) SwitchCapability() string { return p.switchCapability }

// SkipIPad reports whether iPads never serve the family.
func (p PhoneToolPolicy) SkipIPad() bool { return p.skipIPad }

// DisabledReply is the answer returned when the module switch is off.
func (p PhoneToolPolicy) DisabledReply() string { return p.disabledReply }

// IPadOnlyHintTemplate is the prompts template rendered when only an iPad can serve the family.
func (p PhoneToolPolicy) IPadOnlyHintTemplate() string { return p.iPadOnlyHintTemplate }

type phoneToolFamily struct {
	prefixes []string
	names    []string
	policy   PhoneToolPolicy
}

// phoneToolFamilies is the server-side declaration of special phone-tool families. Tools are registered by the
// phones themselves, so this table is where the Hub's transport policy for a name family is declared; it is not a
// second tool catalog.
var phoneToolFamilies = []phoneToolFamily{{
	prefixes: []string{"phone_health_", "phone_workouts_", "phone_workout_"},
	names:    []string{"phone_medications"},
	policy: PhoneToolPolicy{
		module:               "health",
		switchCapability:     "phone_health",
		skipIPad:             true,
		disabledReply:        "Health plugin is disabled; enable Health in Settings › Integrations to use phone health tools.",
		iPadOnlyHintTemplate: "tools/phone_health_no_ios_device",
	},
}}

// PhoneToolPolicyFor returns the declaration for a tool name, if the Hub has one.
func PhoneToolPolicyFor(name string) (PhoneToolPolicy, bool) {
	return phoneToolPolicyFor(name, phoneToolFamilies)
}

func phoneToolPolicyFor(name string, families []phoneToolFamily) (PhoneToolPolicy, bool) {
	for _, family := range families {
		if slices.Contains(family.names, name) {
			return family.policy, true
		}
		for _, prefix := range family.prefixes {
			if len(name) >= len(prefix) && name[:len(prefix)] == prefix {
				return family.policy, true
			}
		}
	}
	return PhoneToolPolicy{}, false
}

// PhoneToolSkipsIPad reports whether the tool is never routed to an iPad.
func PhoneToolSkipsIPad(name string) bool {
	policy, ok := PhoneToolPolicyFor(name)
	return ok && policy.skipIPad
}
