package claude

import (
	"path/filepath"

	"github.com/nwverse/persona/server/internal/localpath"
)

// PluginWorktreeStartCwd returns the resolved cwd when it is a directory below
// the node's disposable plugin root (the root itself is excluded), and ""
// otherwise. Symlinks on both sides are resolved, so a link out of the root
// keeps the normal startup behavior.
func PluginWorktreeStartCwd(cwd, pluginsDir string) string {
	if cwd == "" || pluginsDir == "" {
		return ""
	}
	cwd = localpath.ResolveExisting(cwd, filepath.EvalSymlinks)
	rel, err := filepath.Rel(localpath.ResolveExisting(pluginsDir, filepath.EvalSymlinks), cwd)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return ""
	}
	return cwd
}
