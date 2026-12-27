package peer

import (
	"path/filepath"
	"runtime"
	"strings"
)

// ArgvHasPersonaHooks reports whether a Claude process command line loads
// Persona's managed hooks directory or settings file under baseDir.
// sameDir compares two directory paths for filesystem identity.
func ArgvHasPersonaHooks(args []string, baseDir string, sameDir func(a, b string) bool) bool {
	return argvHasPersonaHooksForOS(args, baseDir, sameDir, runtime.GOOS)
}

func argvHasPersonaHooksForOS(args []string, baseDir string, sameDir func(a, b string) bool, goos string) bool {
	if len(args) == 0 || baseDir == "" || sameDir == nil {
		return false
	}
	equalName := func(a, b string) bool {
		if goos == "windows" {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	hasPrefixName := func(s, prefix string) bool {
		if goos == "windows" {
			return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
		}
		return strings.HasPrefix(s, prefix)
	}
	claudeHooksDir := filepath.Join(baseDir, "claude-hooks")
	assistantHooksDir := filepath.Join(baseDir, "assistant-hooks")
	claudeSettingsPath := filepath.Join(baseDir, "claude-settings.json")
	assistantSettingsPath := filepath.Join(baseDir, "assistant-settings.json")
	launcherSettingsDir := filepath.Join(baseDir, "launcher-settings")
	matchPath := func(got, want string) bool {
		if got == "" || want == "" {
			return false
		}
		if sameDir(got, want) {
			return true
		}
		cg, cw := filepath.Clean(got), filepath.Clean(want)
		return sameDir(filepath.Dir(cg), filepath.Dir(cw)) && equalName(filepath.Base(cg), filepath.Base(cw))
	}
	matchHooksDir := func(p string) bool {
		return matchPath(p, claudeHooksDir) || matchPath(p, assistantHooksDir)
	}
	matchSettings := func(p string) bool {
		if p == "" {
			return false
		}
		if matchPath(p, claudeSettingsPath) || matchPath(p, assistantSettingsPath) {
			return true
		}
		cp := filepath.Clean(p)
		return sameDir(filepath.Dir(cp), launcherSettingsDir) && hasPrefixName(filepath.Base(cp), "readonly-")
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return false
		case a == "--plugin-dir" && i+1 < len(args):
			i++
			if matchHooksDir(args[i]) {
				return true
			}
		case strings.HasPrefix(a, "--plugin-dir="):
			if matchHooksDir(strings.TrimPrefix(a, "--plugin-dir=")) {
				return true
			}
		case a == "--settings" && i+1 < len(args):
			i++
			if matchSettings(args[i]) {
				return true
			}
		case strings.HasPrefix(a, "--settings="):
			if matchSettings(strings.TrimPrefix(a, "--settings=")) {
				return true
			}
		}
	}
	return false
}
