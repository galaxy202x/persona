package traex

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

// agent is the TRAE CLI runtime/agent identity.
const agent = "traex"

// foregroundSource / multiWriterSource label where a traex session observation
// came from (foreground argv vs the shared multi-writer).
const (
	foregroundSource  = "traex:foreground"
	multiWriterSource = "traex:multi-writer"
)

// resumeSource is the node's synthetic source for a custom:persona resume.
const resumeSource = "custom:persona"

// appServerName reports whether a process/image name looks like a TRAE app-server.
func appServerName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return strings.Contains(lower, "app-server") ||
		strings.Contains(lower, "app_server") ||
		strings.Contains(lower, "appserver")
}

// AppServerArgs reports whether argv runs a TRAE app-server subcommand.
func AppServerArgs(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	if appServerName(filepath.Base(argv[0])) {
		return true
	}
	args := UnwrapRunner(argv)
	if len(args) == 0 {
		return false
	}
	if appServerName(filepath.Base(args[0])) {
		return true
	}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return false
		}
		if strings.HasPrefix(arg, "-") {
			if !strings.Contains(arg, "=") && flagTakesValue(arg) && i+1 < len(args) {
				i++
			}
			continue
		}
		lower := strings.ToLower(arg)
		return lower == "app-server" || lower == "app_server" || lower == "appserver"
	}
	return false
}

// UnwrapRunner strips leading `env` or script-runtime wrappers so subcommand
// parsing sees the CLI itself. Inline eval/module/check/stdin invocations
// return nil so trailing script arguments are never mistaken for a CLI command.
func UnwrapRunner(argv []string) []string {
	args := argv
	for len(args) > 0 {
		base := strings.TrimSuffix(strings.ToLower(filepath.Base(args[0])), ".exe")
		switch {
		case base == "env":
			args = unwrapEnv(args)
		case base == "node" || base == "nodejs":
			args = unwrapJSRuntime(args, false)
		case base == "bun":
			args = unwrapJSRuntime(args, true)
		case base == "deno":
			args = unwrapDeno(args)
		case isPythonRuntime(base):
			args = unwrapPython(args)
		default:
			return args
		}
	}
	return args
}

func unwrapEnv(args []string) []string {
	i := 1
	afterOpts := false
	for i < len(args) {
		a := args[i]
		if !afterOpts {
			if a == "--" {
				afterOpts = true
				i++
				continue
			}
			if a == "-" {
				// POSIX `env -` clears the environment (equivalent to `-i`).
				i++
				continue
			}
			if strings.HasPrefix(a, "--") {
				if a == "--unset" || a == "--chdir" || a == "--split-string" || a == "--argv0" {
					if i+1 >= len(args) {
						return nil
					}
					i += 2
					continue
				}
				i++
				continue
			}
			if strings.HasPrefix(a, "-") {
				if envShortFlagNeedsValue(a) {
					if i+1 >= len(args) {
						return nil
					}
					i += 2
					continue
				}
				i++
				continue
			}
		}
		if isEnvAssignment(a) {
			i++
			continue
		}
		break
	}
	if i >= len(args) {
		return nil
	}
	return args[i:]
}

func envShortFlagNeedsValue(flag string) bool {
	for j := 1; j < len(flag); j++ {
		switch flag[j] {
		case 'u', 'C', 'S', 'a':
			return j == len(flag)-1
		}
	}
	return false
}

func isEnvAssignment(arg string) bool {
	eq := strings.IndexByte(arg, '=')
	return eq > 0 && !strings.ContainsAny(arg[:eq], `/\`)
}

func unwrapJSRuntime(args []string, isBun bool) []string {
	for i := 1; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 >= len(args) {
				return nil
			}
			return args[i+1:]
		}
		if a == "-" {
			return nil
		}
		if strings.HasPrefix(a, "-") {
			if isJSInlineFlag(a, isBun) {
				return nil
			}
			if !strings.Contains(a, "=") && jsFlagTakesValue(a, isBun) {
				if i+1 >= len(args) {
					return nil
				}
				i++
			}
			continue
		}
		return args[i:]
	}
	return nil
}

func isJSInlineFlag(flag string, isBun bool) bool {
	if flag == "--eval" || flag == "--print" || strings.HasPrefix(flag, "--eval=") || strings.HasPrefix(flag, "--print=") {
		return true
	}
	if !isBun && flag == "--check" {
		return true
	}
	if len(flag) < 2 || flag[0] != '-' || flag[1] == '-' || strings.Contains(flag, "=") {
		return false
	}
	for j := 1; j < len(flag); j++ {
		switch flag[j] {
		case 'r', 'C':
			return false
		case 'c':
			if isBun {
				return false
			}
			return true
		case 'e', 'p':
			return true
		}
	}
	return false
}

func jsFlagTakesValue(flag string, isBun bool) bool {
	if isBun && (flag == "-c" || flag == "--config") {
		return true
	}
	switch flag {
	case "-r", "--require", "--import", "--loader", "--experimental-loader", "--preload",
		"-C", "--conditions", "--env-file", "--env-file-if-exists",
		"--title", "--max-old-space-size":
		return true
	}
	return false
}

func unwrapDeno(args []string) []string {
	sawRun := false
	for i := 1; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 >= len(args) {
				return nil
			}
			return args[i+1:]
		}
		if a == "-" {
			return nil
		}
		if strings.HasPrefix(a, "-") {
			if !strings.Contains(a, "=") && denoFlagTakesValue(a) {
				if i+1 >= len(args) {
					return nil
				}
				i++
			}
			continue
		}
		if !sawRun {
			switch a {
			case "eval", "repl", "check", "test":
				return nil
			case "run":
				sawRun = true
				continue
			}
		}
		return args[i:]
	}
	return nil
}

func denoFlagTakesValue(flag string) bool {
	switch flag {
	case "-c", "--config", "--import-map", "--env-file", "--preload",
		"--lock", "--cert", "--ext", "--location", "--seed", "--v8-flags":
		return true
	}
	return false
}

func isPythonRuntime(base string) bool {
	if base == "python" || base == "python3" {
		return true
	}
	rest, ok := strings.CutPrefix(base, "python3.")
	if !ok || rest == "" {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			return false
		}
	}
	return true
}

func unwrapPython(args []string) []string {
	for i := 1; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 >= len(args) {
				return nil
			}
			return args[i+1:]
		}
		if a == "-" {
			return nil
		}
		if strings.HasPrefix(a, "--") {
			if a == "--check-hash-based-pycs" {
				if i+1 >= len(args) {
					return nil
				}
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			inline, needsVal := pythonShortFlag(a)
			if inline {
				return nil
			}
			if needsVal {
				if i+1 >= len(args) {
					return nil
				}
				i++
			}
			continue
		}
		return args[i:]
	}
	return nil
}

func pythonShortFlag(flag string) (inline, needsVal bool) {
	for j := 1; j < len(flag); j++ {
		switch flag[j] {
		case 'c', 'm':
			return true, false
		case 'W', 'X':
			return false, j == len(flag)-1
		}
	}
	return false, false
}

// IsProgram reports whether name is a TRAE CLI program (any shipped alias/ext).
func IsProgram(name string) bool {
	base := strings.ToLower(filepath.Base(name))
	base = strings.TrimSuffix(base, ".exe")
	for _, ext := range []string{".js", ".mjs", ".cjs", ".sh", ".cmd", ".bat"} {
		base = strings.TrimSuffix(base, ext)
	}
	switch base {
	case "traex", "traecli", "trae-cli", "trae_cli":
		return true
	}
	return false
}

// flagTakesValue reports whether a TRAE CLI flag consumes the next argument.
func flagTakesValue(flag string) bool {
	switch flag {
	case "-c", "--config", "-C", "--cd", "--cwd", "-m", "--model", "-p", "--profile",
		"-s", "--sandbox", "--sandbox-mode", "-a", "--ask-for-approval", "--approval-policy",
		"-i", "--image", "--add-dir", "--color", "-o", "--output-last-message", "--output-schema",
		"--local-provider", "--enable", "--disable", "--remote", "--remote-auth-token-env",
		"--listen", "--reasoning-effort":
		return true
	}
	return false
}

// resumeFlag parses one resume flag at *i, advancing *i when it takes a value.
func resumeFlag(args []string, i *int, inResume bool) (string, bool) {
	arg := args[*i]
	prefixes := []string{"--resume=", "--resume-session-id="}
	flags := []string{"--resume", "--resume-session-id"}
	if inResume {
		prefixes = append(prefixes, "--session-id=", "--thread-id=", "--conversation-id=")
		flags = append(flags, "--session-id", "--thread-id", "--conversation-id")
	}
	for _, p := range prefixes {
		if strings.HasPrefix(arg, p) {
			val := strings.TrimPrefix(arg, p)
			if nodeclient.ValidSessionID(val) {
				return val, true
			}
			return "", true
		}
	}
	for _, f := range flags {
		if arg == f {
			if *i+1 < len(args) {
				*i++
				if nodeclient.ValidSessionID(args[*i]) {
					return args[*i], true
				}
			}
			return "", true
		}
	}
	return "", false
}

// ResumedIDFromArgs extracts an explicitly resumed conversation ID from a TRAE
// CLI command line. Non-resume commands and UUIDs inside prompts are ignored.
// isManaged identifies a managed launcher by argv0; isShell identifies shell
// programs (used to relax the program check when allowAnyProgram is false).
func ResumedIDFromArgs(argv []string, allowAnyProgram bool, isManaged, isShell func(string) bool) string {
	args := UnwrapRunner(argv)
	if len(args) == 0 {
		return ""
	}
	prog := args[0]
	if !IsProgram(prog) && (isManaged == nil || !isManaged(prog)) {
		// Reject unless any non-shell program is allowed; a shell is always the
		// wrapper, never the CLI itself.
		if !allowAnyProgram || (isShell != nil && isShell(prog)) {
			return ""
		}
	}
	inResume := false
	afterDoubleDash := false
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if !afterDoubleDash && arg == "--" {
			afterDoubleDash = true
			continue
		}
		if !afterDoubleDash {
			if id, handled := resumeFlag(args, &i, inResume); handled {
				return id
			}
			if !inResume {
				if arg == "resume" {
					inResume = true
					continue
				}
				if strings.HasPrefix(arg, "-") {
					if !strings.Contains(arg, "=") && flagTakesValue(arg) && i+1 < len(args) {
						i++
					}
					continue
				}
				return ""
			}
			if strings.HasPrefix(arg, "-") {
				if !strings.Contains(arg, "=") && flagTakesValue(arg) && i+1 < len(args) {
					i++
				}
				continue
			}
		}
		if inResume && nodeclient.ValidSessionID(arg) {
			return arg
		}
		return ""
	}
	return ""
}
