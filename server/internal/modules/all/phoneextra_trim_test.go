//go:build persona_without_phone_extra || persona_core_only

package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
)

// A hub built without phone-extra still knows the iphone program belongs to it, and finds no provider: the extension
// manager withdraws phone control instead of taking it for a program of the core's.
func TestPhoneExtraProgramOwnershipKeptButProviderTrimmed(t *testing.T) {
	if mod, ok := builtinext.BuiltinProgramModule("iphone"); !ok || mod != "phone-extra" {
		t.Fatalf("BuiltinProgramModule(iphone) = %q, %v; want phone-extra, true even in a trimmed build", mod, ok)
	}
	if builtinext.BuiltinProgramModulePresent("phone-extra") {
		t.Fatal("phone-extra provider must not be marked present when its tagged composition file is compiled out")
	}
}
