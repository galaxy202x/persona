package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/moduleswitch/switchtest"
)

var wantStandards []string

// Every provider seam a module of this build fills follows the run-time module switch (docs/architecture/
// core-and-modules.md, "The switch"): present with the module on, absent with it switched off, exactly as in a build
// without it. A new seam that ignores the switch fails here. Run with each persona_without_<id> tag as well.
func TestEverySeamFollowsTheSwitch(t *testing.T) {
	// kernel.Provide hands the kernel the built module list; collabport.Provide
	// registers the always-compiled first-party collab engine behind its neutral
	// port (its behaviour is gated by collab.enabled, not a module switch).
	// builtinext.RegisterBuiltinProgramModule records which module owns a built-in
	// node program (builtin_program_modules.go). Ownership is a fact, not a seam:
	// it must be registered in every build, trimmed ones included, so extmgr finds
	// the owner and gates the program on its presence and switch (#35274).
	// extension.SetRetiredBuiltinManifests is the frozen data list for the
	// skipped-release row backfill (#45504). It is also a fact present in every
	// build, including persona_core_only (the restored row is the orphan a trimmed
	// build owns), and fills no runtime port, so it is not a switch seam.
	switchtest.Check(t, ".", slices.Concat(wantModules, wantStandards),
		[]string{
			"kernel.Provide", "collabport.Provide", "builtinext.RegisterBuiltinProgramModule",
			"extension.SetRetiredBuiltinManifests",
		}, nil)
}
