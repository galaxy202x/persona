//go:build persona_core_only

package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// TestRetiredBuiltinsAreAbsentInCoreOnly proves the "build without the
// built-ins" shape the backfill targets: the frozen list still ships as data,
// while no compiled standard extension provides those ids, so the registry
// classifies the restored row as an orphan rather than a live built-in.
func TestRetiredBuiltinsAreAbsentInCoreOnly(t *testing.T) {
	active := map[string]bool{}
	for _, desc := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		active[desc.Subcommand] = true
	}
	for _, id := range extension.RetiredBuiltinIDs() {
		if _, ok := builtinext.LookupProgram(id); ok {
			t.Fatalf("%s is compiled in a core-only build", id)
		}
		if active[id] {
			t.Fatalf("%s is registered as an active standard extension in core-only", id)
		}
	}
}
