package taskcaps

import "testing"

// A fictional feature declaration must pass through the same ModuleState gate as Health: the Hub's wiring calls
// Allowed without naming the feature, so a new family takes effect from its declaration alone.
func TestModuleStateAllowedGenericDeclaration(t *testing.T) {
	fictional := PhoneToolPolicy{module: "fictional", switchCapability: "fictional_switch"}
	for _, tc := range []struct {
		name  string
		state ModuleState
		want  bool
	}{
		{"offline", NewModuleState(false, nil, nil), false},
		{"capability on", NewModuleState(true, []string{"fictional_switch"}, nil), true},
		{"module flag on", NewModuleState(true, nil, []string{"module.fictional"}), true},
		{"off", NewModuleState(true, nil, nil), false},
		{"no gate declared", NewModuleState(false, nil, nil), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := fictional
			if tc.name == "no gate declared" {
				policy = PhoneToolPolicy{skipIPad: true}
			}
			if got := tc.state.Allowed(policy); got != tc.want {
				t.Fatalf("Allowed = %v, want %v", got, tc.want)
			}
		})
	}
}
