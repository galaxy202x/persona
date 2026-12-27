package node

import (
	"os"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
)

// claudePolicyPaths are native policy layers whose presence changes what a bounded local integration can establish.
func claudePolicyPaths(profile string) []string {
	return claude.PolicyPaths(profile, claudeLinuxManagedSettings, claudeLinuxManagedSettingsDirs, claudeManagedSettings, claudeManagedSettingsDirs, os.Getenv("ProgramFiles"))
}

// claudeManagedSettingsFiles are the managed-settings.json files an administrator's Claude Code policy may be in
// (Linux and WSL, macOS, Windows: claudePolicyPaths' file-based ones), each with its managed-settings.d beside it.
// A variable for the tests.
var claudeManagedSettingsFiles = func() []string {
	return claude.ManagedSettingsFiles(claudeManagedSettings, os.Getenv("ProgramFiles"))
}

// claudeManagedEnvLayers lists the managed settings documents highest-first (drop-ins then the file); the ordering
// and directory scan core is in the sink, the file list stays the test-overridable seam above.
func claudeManagedEnvLayers() []string {
	return claude.ManagedEnvLayers(claudeManagedSettingsFiles())
}
