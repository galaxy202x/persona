package proto

import (
	"fmt"
	"maps"
	"sort"
	"strings"
)

const (
	// MaxToolEnvEntries limits how many per-task tool version/path env overrides one task may carry.
	MaxToolEnvEntries = 32
	maxToolEnvKeyLen  = 64
	maxToolEnvValLen  = 4096
)

var blockedToolEnvPrefixes = []string{
	"LD_",
	"DYLD_",
	"PERSONA_",
	"OP_",
}

var blockedToolEnvExact = map[string]bool{
	"PATH":            true,
	"IFS":             true,
	"BASH_ENV":        true,
	"ENV":             true,
	"SHELL":           true,
	"ZDOTDIR":         true,
	"HOME":            true,
	"USER":            true,
	"LOGNAME":         true,
	"SUDO_ASKPASS":    true,
	"GIT_SSH_COMMAND": true,
	"GIT_ASKPASS":     true,
	"SSH_ASKPASS":     true,
	"NODE_OPTIONS":    true,
	"PYTHONSTARTUP":   true,
	"RUBYOPT":         true,
	"PERL5OPT":        true,
	"CLASSPATH":       true,
}

// ValidToolEnvName reports whether k is an allowed, non-privileged environment variable identifier for per-task tool overrides.
func ValidToolEnvName(k string) bool {
	if len(k) == 0 || len(k) > maxToolEnvKeyLen {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	upper := strings.ToUpper(k)
	if blockedToolEnvExact[upper] {
		return false
	}
	for _, prefix := range blockedToolEnvPrefixes {
		if strings.HasPrefix(upper, prefix) {
			return false
		}
	}
	return true
}

// SanitizeToolEnv validates and returns a normalized copy of raw per-task tool environment overrides (e.g. YCT_DEVELOPER_BIN).
func SanitizeToolEnv(raw map[string]string) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > MaxToolEnvEntries {
		return nil, fmt.Errorf("tool_env accepts at most %d entries", MaxToolEnvEntries)
	}
	out := make(map[string]string, len(raw))
	for rawKey, val := range raw {
		key := strings.TrimSpace(rawKey)
		if !ValidToolEnvName(key) {
			return nil, fmt.Errorf("tool_env key %q is invalid or restricted", rawKey)
		}
		if len(val) > maxToolEnvValLen || strings.ContainsAny(val, "\x00\r\n") {
			return nil, fmt.Errorf("tool_env value for %q contains unsupported control characters or exceeds %d bytes", key, maxToolEnvValLen)
		}
		out[key] = val
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// MergeToolEnv returns a fresh map with base entries overlaid by override entries.
func MergeToolEnv(base, override map[string]string) map[string]string {
	if len(base) == 0 && len(override) == 0 {
		return nil
	}
	out := make(map[string]string, len(base)+len(override))
	maps.Copy(out, base)
	maps.Copy(out, override)
	return out
}

// ToolEnvList formats env as deterministic sorted KEY=VALUE strings.
func ToolEnvList(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}
