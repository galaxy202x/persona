//go:build !persona_without_phone_extra && !persona_core_only

package all

import (
	"github.com/nwverse/persona/server/internal/builtinext"
	phoneextra "github.com/nwverse/persona/server/internal/modules/phone-extra"
)

// The iPhone control module: its program runs on the computers (internal/modules/all/node); the manager's list holds
// its manifest, so a hub announces module.phone-extra. A build without the module compiles this file and its presence
// registration out, while builtin_program_modules.go still records who owns the iphone program.
func init() {
	modules = append(modules, phoneextra.Module{})
	builtinext.RegisterBuiltinProgramModulePresent("phone-extra")
}
