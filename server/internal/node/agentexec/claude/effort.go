package claude

import (
	"slices"
	"strings"
)

// EffortArgs inserts --effort at the start of the caller's arguments, before the
// "--" prompt separator. An explicit --effort already in the argv wins.
func EffortArgs(argv []string, callerStart int, effort string) []string {
	if effort == "" {
		return argv
	}
	for i, arg := range argv {
		if arg == "--" {
			callerStart = min(i, callerStart)
			break
		}
		if arg == "--effort" || strings.HasPrefix(arg, "--effort=") {
			return argv
		}
	}
	return slices.Insert(argv, callerStart, "--effort", effort)
}
