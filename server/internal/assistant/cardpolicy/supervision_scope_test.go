package cardpolicy

import "testing"

func TestSupervisionScopeKeepsTheOlderSwitch(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name, scope string
		toOwner     *bool
		want        string
	}{
		{"nothing set", "", nil, SupervisionMainOnly},
		{"the older switch is off", "", &off, SupervisionMainOnly},
		{"the older switch is on", "", &on, SupervisionOff},
		{"main_only wins over the older switch", SupervisionMainOnly, &on, SupervisionMainOnly},
		{"supervised wins over the older switch", SupervisionSupervised, &on, SupervisionSupervised},
		{"all wins over the older switch", SupervisionAll, &on, SupervisionAll},
		{"off wins over the older switch", SupervisionOff, &off, SupervisionOff},
		{"an unknown scope, the older switch on", "sometimes", &on, SupervisionOff},
		{"an unknown scope", "sometimes", nil, SupervisionMainOnly},
	} {
		if got := SupervisionScope(tc.scope, tc.toOwner); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
