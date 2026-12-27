package claude

import (
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// psProcEnv is what the process scan keeps from a running Claude Code's
// environment and command line: its config directory, the API endpoint and
// model a launcher exports, fast-mode/vertex flags, and the command-line
// attributes that attribute a launcher (--mcp-config, --settings, --session-id).
// Every field is exported so the node alias and its white-box tables read them;
// the type itself stays unexported and ProcEnv is its alias, so this package
// grows no app-exported-record count.
type psProcEnv struct {
	ConfigDir       string // CLAUDE_CONFIG_DIR
	BaseURL         string // ANTHROPIC_BASE_URL
	Model           string // ANTHROPIC_MODEL
	FastUnavailable bool   // disabled by the environment or by a provider without fast mode
	Vertex          bool
	// From its command line, not its environment: Cmd says it was kept, MCPConfig
	// is then each --mcp-config value it was started with, NUL-separated ("" for none).
	Cmd       bool
	MCPConfig string
	// Settings is the last file-path --settings argument on the command line, as
	// written ("" for none or inline JSON). The node resolves a relative value
	// against the live process cwd before attribution.
	Settings string
	// SessionID is the session UUID named by --session-id / --resume on the
	// command line (empty for -p one-shots). Used only as a fallback when
	// sessions/<pid>.json is not available.
	SessionID string
}

// ProcEnv is the node process scan's environment/command-line record shape.
type ProcEnv = psProcEnv

// psEnvFlag reports whether an environment variable value represents a truthy flag.
func psEnvFlag(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func psStartsEnvAssign(s string) bool {
	if len(s) < 2 {
		return false
	}
	c0 := s[0]
	if !((c0 >= 'A' && c0 <= 'Z') || (c0 >= 'a' && c0 <= 'z') || c0 == '_') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '=' {
			return true
		}
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return false
}

func psEnvValue(s, key string) string {
	prefix := key + "="
	for off := 0; off < len(s); {
		rel := strings.Index(s[off:], prefix)
		if rel < 0 {
			return ""
		}
		idx := off + rel
		if idx > 0 {
			prev := s[idx-1]
			if prev != ' ' && prev != '\n' && prev != '\r' && prev != '\t' {
				off = idx + len(prefix)
				continue
			}
		}
		valStart := idx + len(prefix)
		end := valStart
		for end < len(s) {
			if s[end] == '\n' || s[end] == '\r' {
				break
			}
			if (s[end] == ' ' || s[end] == '\t') && psStartsEnvAssign(s[end+1:]) {
				break
			}
			end++
		}
		val := strings.TrimRight(s[valStart:end], " \t")
		if strings.TrimSpace(val) != "" {
			return val
		}
		off = end
	}
	return ""
}

// ParseProcEnv picks the variables ProcEnv keeps out of a NUL-separated (/proc/<pid>/environ)
// or space/tab-separated (`ps -E`) environment listing.
func ParseProcEnv(env string) ProcEnv {
	var pe ProcEnv
	if strings.ContainsRune(env, 0) {
		var disableFast, bedrock, foundry, vertex string
		for entry := range strings.SplitSeq(env, "\x00") {
			k, v, ok := strings.Cut(entry, "=")
			if !ok || strings.TrimSpace(v) == "" {
				continue
			}
			switch k {
			case "CLAUDE_CONFIG_DIR":
				if pe.ConfigDir == "" {
					pe.ConfigDir = v
				}
			case "ANTHROPIC_BASE_URL":
				if pe.BaseURL == "" {
					pe.BaseURL = v
				}
			case "ANTHROPIC_MODEL":
				if pe.Model == "" {
					pe.Model = v
				}
			case "CLAUDE_CODE_DISABLE_FAST_MODE":
				if disableFast == "" {
					disableFast = v
				}
			case "CLAUDE_CODE_USE_BEDROCK":
				if bedrock == "" {
					bedrock = v
				}
			case "CLAUDE_CODE_USE_FOUNDRY":
				if foundry == "" {
					foundry = v
				}
			case "CLAUDE_CODE_USE_VERTEX":
				if vertex == "" {
					vertex = v
				}
			}
		}
		pe.FastUnavailable = psEnvFlag(disableFast) || psEnvFlag(bedrock) || psEnvFlag(foundry)
		pe.Vertex = psEnvFlag(vertex)
		return pe
	}
	pe.ConfigDir = psEnvValue(env, "CLAUDE_CONFIG_DIR")
	pe.BaseURL = psEnvValue(env, "ANTHROPIC_BASE_URL")
	pe.Model = psEnvValue(env, "ANTHROPIC_MODEL")
	pe.FastUnavailable = psEnvFlag(psEnvValue(env, "CLAUDE_CODE_DISABLE_FAST_MODE")) ||
		psEnvFlag(psEnvValue(env, "CLAUDE_CODE_USE_BEDROCK")) ||
		psEnvFlag(psEnvValue(env, "CLAUDE_CODE_USE_FOUNDRY"))
	pe.Vertex = psEnvFlag(psEnvValue(env, "CLAUDE_CODE_USE_VERTEX"))
	return pe
}

// ParsePSEnv reads `ps -E -o pid=,command=` output: the command line is followed by the environment.
func ParsePSEnv(s string) map[int]ProcEnv {
	out, _ := ParsePSEnvChecked(s)
	return out
}

// ParsePSEnvChecked is ParsePSEnv and whether every non-empty line was a process
// line. A line ps printed but this parser could not identify may have been a
// claude, so the caller must keep roots rather than omit them.
func ParsePSEnvChecked(s string) (map[int]ProcEnv, bool) {
	out := map[int]ProcEnv{}
	complete := true
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			complete = false
			continue
		}
		pid, err := strconv.Atoi(f[0])
		if err != nil {
			complete = false
			continue
		}
		if !IsClaudeCmd(f[1:]) {
			continue
		}
		pe := ParseProcEnv(line)
		pe.Cmd, pe.MCPConfig = true, psMCPConfigs(line)
		if settings := psSettingsFlag(line); settings != "" {
			pe.Settings = settings
		}
		out[pid] = pe
	}
	return out, complete
}

// IsClaudeCmd reports whether the command line runs Claude Code: its native
// binary, or its script under node / bun.
func IsClaudeCmd(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	switch psProgramBaseName(argv[0]) {
	case "claude":
		return true
	case "node", "bun":
		return len(argv) > 1 && strings.Contains(argv[1], "claude")
	}
	return false
}

// psMCPConfigs are the --mcp-config values of a `ps -E` line, NUL-separated:
// each value runs up to the next option or environment assignment, so a path
// with spaces stays whole while trailing environment variables are excluded.
func psMCPConfigs(line string) string {
	if before, _, ok := strings.Cut(line, " -- "); ok {
		line = before
	}
	var out []string
	for rest := line; ; {
		iSp := strings.Index(rest, " --mcp-config ")
		iEq := strings.Index(rest, " --mcp-config=")
		var idx, step int
		switch {
		case iSp >= 0 && (iEq < 0 || iSp < iEq):
			idx, step = iSp, len(" --mcp-config ")
		case iEq >= 0:
			idx, step = iEq, len(" --mcp-config=")
		default:
			return strings.Join(out, "\x00")
		}
		rest = rest[idx+step:]
		end := len(rest)
		if j := strings.Index(rest, " -"); j >= 0 && j < end {
			end = j
		}
		if loc := psEnvAssignRe.FindStringIndex(rest); loc != nil && loc[0] < end {
			end = loc[0]
		}
		if v := strings.TrimSpace(rest[:end]); v != "" {
			out = append(out, v)
		}
		rest = rest[end:]
	}
}

// psEnvAssignRe matches the next environment assignment in a ps line, so a
// --settings value stops before the environment begins.
var psEnvAssignRe = lazyre.New(`\s[A-Za-z_][A-Za-z0-9_]*=`)

// psSettingsFlag extracts the last file-path --settings value from a
// `ps -E -o pid=,command=` line. Inline JSON objects are ignored.
func psSettingsFlag(line string) string {
	if before, _, ok := strings.Cut(line, " -- "); ok {
		line = before
	}
	var out string
	for rest := line; ; {
		iSp := strings.Index(rest, " --settings ")
		iEq := strings.Index(rest, " --settings=")
		var idx, step int
		switch {
		case iSp >= 0 && (iEq < 0 || iSp < iEq):
			idx, step = iSp, len(" --settings ")
		case iEq >= 0:
			idx, step = iEq, len(" --settings=")
		default:
			out = strings.TrimSpace(out)
			if out == "" || strings.HasPrefix(out, "{") {
				return ""
			}
			return out
		}
		rest = rest[idx+step:]
		end := len(rest)
		if j := strings.Index(rest, " -"); j >= 0 && j < end {
			end = j
		}
		if loc := psEnvAssignRe.FindStringIndex(rest); loc != nil && loc[0] < end {
			end = loc[0]
		}
		if v := strings.TrimSpace(rest[:end]); v != "" {
			out = v
		}
		rest = rest[end:]
	}
}
