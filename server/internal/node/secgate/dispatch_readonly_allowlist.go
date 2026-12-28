package secgate

import (
	"path"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
	"github.com/nwverse/persona/server/internal/shellread"
)

// DefaultDispatchReadOnlyRules returns built-in verified read-only CLI rules for dispatch hooks.
func DefaultDispatchReadOnlyRules() []proto.ReadOnlyCLIRule {
	return []proto.ReadOnlyCLIRule{
		{Prefix: []string{"yct-developer", "review"}},
		{Prefix: []string{"post"}, RequiredFlags: []string{"--skip-exec", "--no-state"}},
	}
}

// MatchDispatchReadonlyPolicy checks a parsed invocation against operator prefixes, structured CLI rules,
// and built-in read-only defaults.
func MatchDispatchReadonlyPolicy(policy proto.CommandGatePolicy, cmd string, args []string) (matched, allowed bool) {
	rules := make([]proto.ReadOnlyCLIRule, 0, len(policy.ReadOnlyCLIPrefixes)+len(policy.ReadOnlyCLIRules)+2)
	for _, prefix := range policy.ReadOnlyCLIPrefixes {
		rules = append(rules, proto.ReadOnlyCLIRule{Prefix: prefix})
	}
	rules = append(rules, policy.ReadOnlyCLIRules...)
	rules = append(rules, DefaultDispatchReadOnlyRules()...)
	return MatchDispatchReadonlyRules(rules, cmd, args)
}

// MatchDispatchReadonlyPrefix checks a parsed invocation against validated
// prefixes (and built-in defaults). A matching denial prevents fallback to another read classifier.
func MatchDispatchReadonlyPrefix(prefixes [][]string, cmd string, args []string) (matched, allowed bool) {
	rules := make([]proto.ReadOnlyCLIRule, 0, len(prefixes)+2)
	for _, prefix := range prefixes {
		rules = append(rules, proto.ReadOnlyCLIRule{Prefix: prefix})
	}
	rules = append(rules, DefaultDispatchReadOnlyRules()...)
	return MatchDispatchReadonlyRules(rules, cmd, args)
}

// MatchDispatchReadonlyRules evaluates structured read-only CLI rules, unwrapping benign `env KEY=VAL` prefixes,
// normalizing clean absolute binary paths to verified basenames, blocking write flags, and enforcing required flags.
func MatchDispatchReadonlyRules(rules []proto.ReadOnlyCLIRule, cmd string, args []string) (matched, allowed bool) {
	effCmd, effArgs, unsafeEnv := unwrapReadonlyEnvPrefix(cmd, args)
	normCmd, ok := normalizeDispatchExecName(effCmd)
	if !ok {
		return false, false
	}
	for _, rule := range rules {
		prefix := rule.Prefix
		if len(prefix) == 0 || normCmd != prefix[0] || len(effArgs) < len(prefix)-1 || !slices.Equal(effArgs[:len(prefix)-1], prefix[1:]) {
			continue
		}
		if unsafeEnv {
			return true, false
		}
		for i, arg := range effArgs {
			// The shell parser permits some globs for built-in readers that
			// check each expanded path. A custom CLI has no such proof.
			if strings.ContainsRune(arg, '*') || readonlycmd.HasProtectedPathArgument(arg) || dispatchReadonlyWriteFlag(arg, effArgs[i+1:]) {
				return true, false
			}
		}
		if !hasRequiredReadonlyFlags(effArgs[len(prefix)-1:], rule.RequiredFlags) {
			return true, false
		}
		return true, true
	}
	return false, false
}

// normalizeDispatchExecName returns a bare command name directly or normalizes a clean absolute path
// (such as a verified PATH binary /abs/path/to/yct-developer) to its bare basename, rejecting relative paths.
func normalizeDispatchExecName(cmd string) (string, bool) {
	if shellread.BareName(cmd) {
		return cmd, true
	}
	if !strings.HasPrefix(cmd, "/") || strings.ContainsRune(cmd, '\\') || strings.Contains(cmd, "..") {
		return "", false
	}
	cleaned := path.Clean(cmd)
	if cleaned != cmd {
		return "", false
	}
	base := path.Base(cleaned)
	if !shellread.BareName(base) {
		return "", false
	}
	return base, true
}

// unwrapReadonlyEnvPrefix strips leading benign `env KEY=VAL` tokens before cmd/args.
// Unsafe flags (-i/-S/-u), privileged env overrides (LD_*/PATH/PERSONA_*), or protected paths flag unsafeEnv.
func unwrapReadonlyEnvPrefix(cmd string, args []string) (effCmd string, effArgs []string, unsafeEnv bool) {
	base, ok := normalizeDispatchExecName(cmd)
	if !ok || base != "env" {
		return cmd, args, false
	}
	i := 0
	for i < len(args) {
		arg := args[i]
		if strings.HasPrefix(arg, "-") {
			unsafeEnv = true
			i++
			continue
		}
		if k, v, hasEq := strings.Cut(arg, "="); hasEq {
			if !proto.ValidToolEnvName(k) || strings.ContainsRune(v, '*') || strings.ContainsAny(v, "\x00\r\n") || readonlycmd.HasProtectedPathArgument(v) {
				unsafeEnv = true
			}
			i++
			continue
		}
		return args[i], args[i+1:], unsafeEnv
	}
	return "", nil, true
}

func hasRequiredReadonlyFlags(rest, required []string) bool {
	if len(required) == 0 {
		return true
	}
	var flagsBeforeDoubleDash []string
	for _, arg := range rest {
		if arg == "--" {
			break
		}
		flagsBeforeDoubleDash = append(flagsBeforeDoubleDash, arg)
	}
	for _, req := range required {
		neg := negatedLongFlag(req)
		found := false
		for _, arg := range flagsBeforeDoubleDash {
			switch {
			case arg == req || arg == req+"=true" || arg == req+"=1":
				found = true
			case strings.HasPrefix(arg, req+"="):
				// Reject any non-truthy override such as --skip-exec=false, =0, or empty value.
				return false
			case neg != "" && (arg == neg || strings.HasPrefix(arg, neg+"=")):
				// Reject negated or counter-flag forms such as --no-skip-exec or --state for --no-state.
				return false
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func negatedLongFlag(req string) string {
	if rest, ok := strings.CutPrefix(req, "--no-"); ok && rest != "" {
		return "--" + rest
	}
	if rest, ok := strings.CutPrefix(req, "--"); ok && rest != "" {
		return "--no-" + rest
	}
	return ""
}

func dispatchReadonlyWriteFlag(arg string, rest []string) bool {
	flag, value, inline := strings.Cut(arg, "=")
	if strings.HasPrefix(flag, "-") && !strings.HasPrefix(flag, "--") {
		short, format, output := strings.Cut(flag[1:], "o")
		if strings.ContainsAny(short, "iO") {
			return true
		}
		if !output {
			return false
		}
		if format != "" {
			return inline || !dispatchReadonlyOutputFormat(format)
		}
		flag = "--output"
	}
	if flag == "--output" {
		if !inline && len(rest) > 0 {
			value = rest[0]
		}
		return !dispatchReadonlyOutputFormat(value)
	}
	if strings.HasPrefix(flag, "--out") || strings.HasSuffix(flag, "-out") {
		return true
	}
	for _, blocked := range []string{
		"--in-place", "--inplace", "--write", "--out", "--out-file", "--outfile",
		"--output-file", "--output-path", "--output-dir", "--save", "--overwrite", "--append",
		"--findings-out", "--topology-out", "--topology-review-out", "--pair-out", "--report-out",
	} {
		// Some CLIs accept unambiguous long-option abbreviations.
		if len(flag) > 2 && strings.HasPrefix(blocked, flag) {
			return true
		}
	}
	return false
}

func dispatchReadonlyOutputFormat(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "json", "yaml", "table", "wide", "text":
		return true
	default:
		return false
	}
}
