//go:build !persona_without_phone_extra && !persona_core_only

package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
)

// In a full build the iphone program has its owner and the owner's provider, as ego and cua do.
func TestPhoneExtraProgramSeamPresentInFullBuild(t *testing.T) {
	if mod, ok := builtinext.BuiltinProgramModule("iphone"); !ok || mod != "phone-extra" {
		t.Fatalf("BuiltinProgramModule(iphone) = %q, %v; want phone-extra, true", mod, ok)
	}
	if !builtinext.BuiltinProgramModulePresent("phone-extra") {
		t.Fatal("phone-extra provider must be marked present in a full build")
	}
}
