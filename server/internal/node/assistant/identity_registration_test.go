package assistant

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestFirstRegistrationBaseline(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		baselineRole         assistantwire.SupervisionRole
		baselineInstructions string
		want                 bool
	}{
		{"empty", assistantwire.SupervisionRoleNone, "", true},
		{"main role set", assistantwire.SupervisionRoleMain, "", false},
		{"leader role set", assistantwire.SupervisionRoleLeader, "", false},
		{"instructions set", assistantwire.SupervisionRoleNone, "policy", false},
		{"both set", assistantwire.SupervisionRoleMain, "policy", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := FirstRegistrationBaseline(tc.baselineRole, tc.baselineInstructions); got != tc.want {
				t.Fatalf("FirstRegistrationBaseline(%q, %q) = %v, want %v",
					tc.baselineRole, tc.baselineInstructions, got, tc.want)
			}
		})
	}
}

func TestDeferredPolicyNotice(t *testing.T) {
	if got := DeferredPolicyNotice(true, assistantwire.SupervisionRoleMain, assistantwire.SupervisionRoleMain); !strings.Contains(got, "revised for the same role") || !strings.Contains(got, "main") {
		t.Fatalf("revision notice = %q", got)
	}
	if got := DeferredPolicyNotice(false, assistantwire.SupervisionRoleSide, assistantwire.SupervisionRoleLeader); !strings.Contains(got, `role changed ("side" to `) || !strings.Contains(got, "leader") {
		t.Fatalf("registration notice = %q", got)
	}
}
