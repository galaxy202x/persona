package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const (
	// EnvDataDir is the environment variable overriding the project hub data directory (second only to --data).
	EnvDataDir = "PERSONA_PROJECT_HUB_DATA"
	extID      = "project-hub"
)

// Locator returns the hint file path recording the running extension's data directory; overridable in tests to avoid touching the real config directory.
var Locator = func() string {
	dir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return ""
	}
	return filepath.Join(dir, "persona-project-hub", "data-dir")
}

// DefaultHostDataDir returns the default Persona extension data directory on the host (preferring PERSONA_HOME, then ~/.persona).
// Overridable in tests to avoid touching real host directories.
var DefaultHostDataDir = func() (string, error) {
	if ph := strings.TrimSpace(os.Getenv("PERSONA_HOME")); ph != "" {
		return filepath.Join(ph, "extensions", "data", extID), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New("找不到用户主目录，请通过 --data 或 PERSONA_PROJECT_HUB_DATA 指定数据目录")
	}
	return filepath.Join(home, ".persona", "extensions", "data", extID), nil
}

// Remember records the data directory when the Hub launches the extension so `project-hub mcp` works zero-config outside sandboxes.
// In a Linux bwrap sandbox, HOME maps to dataDir so Locator falls inside dir; skip writing to avoid polluting the data directory.
func Remember(dir string) {
	dir = strings.TrimSpace(dir)
	loc := Locator()
	if dir == "" || loc == "" {
		return
	}
	cleanDir := filepath.Clean(dir)
	cleanLoc := filepath.Clean(loc)
	if rel, err := filepath.Rel(cleanDir, cleanLoc); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return
	}
	if err := os.MkdirAll(filepath.Dir(cleanLoc), 0o700); err != nil {
		return
	}
	_ = os.WriteFile(cleanLoc, []byte(cleanDir+"\n"), 0o600)
}

// DataDir resolves the data directory used by `project-hub mcp`:
// 1. CLI --data flag;
// 2. PERSONA_PROJECT_HUB_DATA environment variable;
// 3. The locator hint file written by the running extension (only if the recorded directory exists);
// 4. Auto-detected default host Persona extension data directory ($PERSONA_HOME/extensions/data/project-hub or ~/.persona/extensions/data/project-hub).
func DataDir(flagDir string) (string, error) {
	if d := strings.TrimSpace(flagDir); d != "" {
		return filepath.Clean(d), nil
	}
	if env := strings.TrimSpace(os.Getenv(EnvDataDir)); env != "" {
		return filepath.Clean(env), nil
	}
	if loc := Locator(); loc != "" {
		if raw, err := os.ReadFile(loc); err == nil {
			if dir := strings.TrimSpace(string(raw)); dir != "" {
				if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
					return filepath.Clean(dir), nil
				}
			}
		}
	}
	def, err := DefaultHostDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Clean(def), nil
}
