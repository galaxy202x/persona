package taskboundary

import (
	"cmp"
	"maps"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/readonlycmd"
	"github.com/nwverse/persona/server/internal/writeboundary"
	"mvdan.cc/sh/v3/syntax"
)

const maxShellWrapDepth = 8

type resolvedArg struct {
	val    string
	static bool
}

type varValue struct {
	val   string
	known bool
}

type shellCall struct {
	args []resolvedArg
}

// parseShellCalls parses a POSIX/bash script into all static/dynamic command invocations,
// tracking simple sequential constant assignments and failing closed on syntax errors.
func parseShellCalls(cmd string, depth int) ([]shellCall, bool) {
	if depth > maxShellWrapDepth {
		return nil, false
	}
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	file, err := parser.Parse(strings.NewReader(cmd), "")
	if err != nil {
		return nil, false
	}
	var calls []shellCall
	env := map[string]varValue{}
	ok := collectStmts(file.Stmts, env, &calls, depth, false)
	return calls, ok
}

func collectStmts(stmts []*syntax.Stmt, env map[string]varValue, calls *[]shellCall, depth int, conditional bool) bool {
	for _, stmt := range stmts {
		if stmt == nil {
			continue
		}
		if !collectStmt(stmt, env, calls, depth, conditional) {
			return false
		}
	}
	return true
}

func collectStmt(stmt *syntax.Stmt, env map[string]varValue, calls *[]shellCall, depth int, conditional bool) bool {
	if stmt == nil {
		return true
	}
	for _, redir := range stmt.Redirs {
		if redir != nil && redir.Word != nil {
			if !collectWordSubsts(redir.Word, env, calls, depth) {
				return false
			}
		}
	}
	return collectCommand(stmt.Cmd, env, calls, depth, conditional)
}

func collectCommand(cmd syntax.Command, env map[string]varValue, calls *[]shellCall, depth int, conditional bool) bool {
	if cmd == nil {
		return true
	}
	switch x := cmd.(type) {
	case *syntax.CallExpr:
		for _, assign := range x.Assigns {
			if assign == nil || assign.Name == nil {
				continue
			}
			if assign.Value != nil && !collectWordSubsts(assign.Value, env, calls, depth) {
				return false
			}
			if len(x.Args) == 0 {
				name := assign.Name.Value
				if conditional || assign.Append || assign.Array != nil {
					env[name] = varValue{known: false}
				} else if assign.Value == nil {
					env[name] = varValue{val: "", known: true}
				} else if v, ok := evalWord(assign.Value, env); ok {
					env[name] = varValue{val: v, known: true}
				} else {
					env[name] = varValue{known: false}
				}
			}
		}
		if len(x.Args) == 0 {
			return true
		}
		callEnv := maps.Clone(env)
		for _, assign := range x.Assigns {
			if assign == nil || assign.Name == nil {
				continue
			}
			if assign.Value != nil {
				if v, ok := evalWord(assign.Value, env); ok {
					callEnv[assign.Name.Value] = varValue{val: v, known: true}
				} else {
					callEnv[assign.Name.Value] = varValue{known: false}
				}
			}
		}
		args := make([]resolvedArg, 0, len(x.Args))
		for _, w := range x.Args {
			if !collectWordSubsts(w, callEnv, calls, depth) {
				return false
			}
			v, ok := evalWord(w, callEnv)
			args = append(args, resolvedArg{val: v, static: ok})
		}
		*calls = append(*calls, shellCall{args: args})
		return unwrapCall(args, calls, depth)

	case *syntax.BinaryCmd:
		branchCond := conditional || x.Op == syntax.OrStmt || x.Op == syntax.AndStmt
		if !collectStmt(x.X, env, calls, depth, conditional) {
			return false
		}
		return collectStmt(x.Y, env, calls, depth, branchCond)

	case *syntax.Subshell:
		return collectStmts(x.Stmts, maps.Clone(env), calls, depth, true)

	case *syntax.Block:
		return collectStmts(x.Stmts, env, calls, depth, conditional)

	case *syntax.IfClause:
		if !collectStmts(x.Cond, env, calls, depth, true) {
			return false
		}
		if !collectStmts(x.Then, env, calls, depth, true) {
			return false
		}
		if x.Else != nil {
			return collectCommand(x.Else, env, calls, depth, true)
		}
		return true

	case *syntax.WhileClause:
		if !collectStmts(x.Cond, env, calls, depth, true) {
			return false
		}
		return collectStmts(x.Do, env, calls, depth, true)

	case *syntax.ForClause:
		if wl, ok := x.Loop.(*syntax.WordIter); ok && wl.Name != nil {
			env[wl.Name.Value] = varValue{known: false}
			for _, item := range wl.Items {
				if !collectWordSubsts(item, env, calls, depth) {
					return false
				}
			}
		}
		return collectStmts(x.Do, env, calls, depth, true)

	case *syntax.CaseClause:
		if !collectWordSubsts(x.Word, env, calls, depth) {
			return false
		}
		for _, item := range x.Items {
			if !collectStmts(item.Stmts, env, calls, depth, true) {
				return false
			}
		}
		return true

	case *syntax.FuncDecl:
		return collectStmt(x.Body, maps.Clone(env), calls, depth, true)

	case *syntax.TimeClause:
		return collectStmt(x.Stmt, env, calls, depth, conditional)

	case *syntax.CoprocClause:
		return collectStmt(x.Stmt, env, calls, depth, true)

	case *syntax.DeclClause:
		for _, assign := range x.Args {
			if assign == nil || assign.Name == nil {
				continue
			}
			if assign.Value != nil && !collectWordSubsts(assign.Value, env, calls, depth) {
				return false
			}
			if !conditional && assign.Value != nil {
				if v, ok := evalWord(assign.Value, env); ok {
					env[assign.Name.Value] = varValue{val: v, known: true}
					continue
				}
			}
			env[assign.Name.Value] = varValue{known: false}
		}
		return true

	default:
		return true
	}
}

func collectWordSubsts(w *syntax.Word, env map[string]varValue, calls *[]shellCall, depth int) bool {
	if w == nil {
		return true
	}
	ok := true
	syntax.Walk(w, func(n syntax.Node) bool {
		if !ok {
			return false
		}
		switch sub := n.(type) {
		case *syntax.CmdSubst:
			if !collectStmts(sub.Stmts, maps.Clone(env), calls, depth+1, true) {
				ok = false
				return false
			}
			return false
		case *syntax.ProcSubst:
			if !collectStmts(sub.Stmts, maps.Clone(env), calls, depth+1, true) {
				ok = false
				return false
			}
			return false
		}
		return true
	})
	return ok
}

func evalWord(w *syntax.Word, env map[string]varValue) (string, bool) {
	if w == nil {
		return "", false
	}
	var sb strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			sb.WriteString(p.Value)
		case *syntax.SglQuoted:
			sb.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, dp := range p.Parts {
				v, ok := evalWordPart(dp, env)
				if !ok {
					return "", false
				}
				sb.WriteString(v)
			}
		default:
			v, ok := evalWordPart(part, env)
			if !ok {
				return "", false
			}
			sb.WriteString(v)
		}
	}
	return sb.String(), true
}

func evalWordPart(part syntax.WordPart, env map[string]varValue) (string, bool) {
	switch p := part.(type) {
	case *syntax.Lit:
		return p.Value, true
	case *syntax.SglQuoted:
		return p.Value, true
	case *syntax.ParamExp:
		if p.Param == nil || p.Short && p.Param.Value == "" || p.Slice != nil || p.Repl != nil || p.Exp != nil || p.Length || p.Width || p.Index != nil {
			return "", false
		}
		if v, ok := env[p.Param.Value]; ok && v.known {
			return v.val, true
		}
		return "", false
	default:
		return "", false
	}
}

func unwrapCall(args []resolvedArg, calls *[]shellCall, depth int) bool {
	if depth > maxShellWrapDepth {
		return false
	}
	if len(args) == 0 || !args[0].static {
		return true
	}
	base := execBaseName(args[0].val)
	switch base {
	case "eval":
		if len(args) < 2 {
			return true
		}
		parts := make([]string, 0, len(args)-1)
		for _, a := range args[1:] {
			if !a.static {
				return false
			}
			parts = append(parts, a.val)
		}
		sub, ok := parseShellCalls(strings.Join(parts, " "), depth+1)
		if !ok {
			return false
		}
		*calls = append(*calls, sub...)
		return true

	case "sh", "bash", "zsh", "dash", "ksh", "ash":
		sawC := false
		for i := 1; i < len(args); i++ {
			if !args[i].static {
				return false
			}
			flag := args[i].val
			if flag == "--" || flag == "-" {
				if !sawC {
					return true
				}
				if i+1 >= len(args) || !args[i+1].static {
					return false
				}
				sub, ok := parseShellCalls(args[i+1].val, depth+1)
				if !ok {
					return false
				}
				*calls = append(*calls, sub...)
				return true
			}
			if len(flag) > 1 && (flag[0] == '-' || flag[0] == '+') {
				valArgs, flagC, ok := classifyShellOption(flag)
				if !ok {
					return false
				}
				if flagC {
					sawC = true
				}
				for k := 0; k < valArgs; k++ {
					if i+1 >= len(args) {
						return !sawC
					}
					if !args[i+1].static {
						return false
					}
					i++
				}
				continue
			}
			if !sawC {
				return true
			}
			sub, ok := parseShellCalls(flag, depth+1)
			if !ok {
				return false
			}
			*calls = append(*calls, sub...)
			return true
		}
		return !sawC

	case "env":
		endOpts := false
		for i := 1; i < len(args); i++ {
			if !args[i].static {
				return false
			}
			v := args[i].val
			if !endOpts {
				if v == "--" {
					endOpts = true
					continue
				}
				if v == "-" {
					continue
				}
				if v == "-S" || v == "--split-string" {
					if i+1 >= len(args) || !args[i+1].static {
						return false
					}
					return unwrapEnvSplit(args[i+1].val, args[i+2:], calls, depth+1)
				}
				if rest, ok := strings.CutPrefix(v, "--split-string="); ok {
					return unwrapEnvSplit(rest, args[i+1:], calls, depth+1)
				}
				if strings.HasPrefix(v, "--") {
					switch {
					case v == "--ignore-environment", v == "--null", v == "--debug", v == "--list-signal-handling",
						v == "--help", v == "--version",
						strings.HasPrefix(v, "--unset="), strings.HasPrefix(v, "--chdir="),
						strings.HasPrefix(v, "--argv0="),
						v == "--block-signal", strings.HasPrefix(v, "--block-signal="),
						v == "--default-signal", strings.HasPrefix(v, "--default-signal="),
						v == "--ignore-signal", strings.HasPrefix(v, "--ignore-signal="):
						continue
					case v == "--unset", v == "--chdir", v == "--argv0":
						if i+1 >= len(args) || !args[i+1].static {
							return false
						}
						i++
						continue
					default:
						return false
					}
				}
				if strings.HasPrefix(v, "-") && len(v) > 1 {
					for j := 1; j < len(v); j++ {
						switch v[j] {
						case 'S':
							split := v[j+1:]
							var trailing []resolvedArg
							if split == "" {
								if i+1 >= len(args) || !args[i+1].static {
									return false
								}
								split = args[i+1].val
								trailing = args[i+2:]
							} else {
								trailing = args[i+1:]
							}
							return unwrapEnvSplit(split, trailing, calls, depth+1)
						case 'u', 'C', 'P', 'a':
							if j+1 == len(v) {
								if i+1 >= len(args) || !args[i+1].static {
									return false
								}
								i++
							}
							j = len(v)
						case 'i', '0', 'v':
							// Known no-argument short options.
						default:
							return false
						}
					}
					continue
				}
			}
			if strings.Contains(v, "=") && !strings.HasPrefix(v, "=") {
				continue
			}
			rest := args[i:]
			*calls = append(*calls, shellCall{args: rest})
			return unwrapCall(rest, calls, depth+1)
		}
		return true

	case "command", "builtin", "exec", "nohup", "sudo", "doas", "nice", "timeout", "stdbuf", "xargs":
		i := 1
		for i < len(args) {
			if !args[i].static {
				if base == "xargs" {
					return false
				}
				break
			}
			v := args[i].val
			if v == "--" {
				i++
				break
			}
			if !strings.HasPrefix(v, "-") {
				if base == "timeout" {
					// First non-flag arg to timeout is duration.
					i++
					break
				}
				break
			}
			if wrapperFlagTakesValue(base, v) {
				i += 2
				continue
			}
			i++
		}
		if i < len(args) {
			rest := args[i:]
			*calls = append(*calls, shellCall{args: rest})
			return unwrapCall(rest, calls, depth+1)
		}
		return true
	}
	return true
}

// classifyShellOption classifies a POSIX/bash/zsh shell option token (starting with
// '-' or '+', len > 1). Long options (both '--name' and legacy single-dash '-name')
// are checked before short-flag clustering so forms like '-posix' or '-rcfile' cannot
// be misread as '-o'/'-c' clusters. Unrecognized options fail closed (ok=false).
func classifyShellOption(flag string) (valArgs int, sawC bool, ok bool) {
	if flag[0] == '-' {
		switch flag {
		case "--rcfile", "-rcfile", "--init-file", "-init-file":
			return 1, false, true
		case "--debug", "-debug",
			"--debugger", "-debugger",
			"--dump-po-strings", "-dump-po-strings",
			"--dump-strings", "-dump-strings",
			"--help", "-help",
			"--login", "-login",
			"--noediting", "-noediting",
			"--noprofile", "-noprofile",
			"--norc", "-norc",
			"--posix", "-posix",
			"--pretty-print", "-pretty-print",
			"--protected", "-protected",
			"--restricted", "-restricted",
			"--rpm-requires", "-rpm-requires",
			"--verbose", "-verbose",
			"--version", "-version",
			"--wordexp", "-wordexp":
			return 0, false, true
		}
		if strings.HasPrefix(flag, "--rcfile=") || strings.HasPrefix(flag, "--init-file=") {
			return 0, false, true
		}
		if strings.HasPrefix(flag, "--") {
			return 0, false, false
		}
	}
	for _, r := range flag[1:] {
		switch r {
		case 'c':
			if flag[0] != '-' {
				return 0, false, false
			}
			sawC = true
		case 'o', 'O':
			valArgs++
		case 'a', 'b', 'e', 'f', 'h', 'i', 'k', 'l', 'm', 'n', 'p', 'r', 's', 't', 'u', 'v', 'x',
			'B', 'C', 'D', 'E', 'H', 'P', 'T', 'V':
			// Known no-argument POSIX/bash/zsh short option.
		default:
			return 0, false, false
		}
	}
	return valArgs, sawC, true
}

// unwrapEnvSplit evaluates `env -S/--split-string` by tokenizing split, prepending the
// resulting tokens before trailing argv, and re-running env unwrapping on the combined
// argument vector. Any dynamic trailing argument or ambiguous/expanding split syntax
// fails closed.
func unwrapEnvSplit(split string, trailing []resolvedArg, calls *[]shellCall, depth int) bool {
	if depth > maxShellWrapDepth {
		return false
	}
	for _, a := range trailing {
		if !a.static {
			return false
		}
	}
	splitArgs, ok := parseEnvSplitString(split)
	if !ok {
		return false
	}
	combined := make([]resolvedArg, 0, 1+len(splitArgs)+len(trailing))
	combined = append(combined, resolvedArg{val: "env", static: true})
	combined = append(combined, splitArgs...)
	combined = append(combined, trailing...)
	return unwrapCall(combined, calls, depth+1)
}

// parseEnvSplitString tokenizes an `env -S` string into static arguments. It fails
// closed on variable expansion ($), unclosed quotes, or escape forms whose semantics
// vary across GNU and BSD env implementations (such as \_, \c, or backslashes inside
// single quotes).
func parseEnvSplitString(s string) ([]resolvedArg, bool) {
	var out []resolvedArg
	var cur strings.Builder
	inToken := false
	flush := func() {
		if inToken {
			out = append(out, resolvedArg{val: cur.String(), static: true})
			cur.Reset()
			inToken = false
		}
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch c {
		case ' ', '\t', '\n', '\r', '\v', '\f':
			flush()
			i++
		case '#':
			if !inToken {
				return out, true
			}
			cur.WriteByte(c)
			i++
		case '$':
			return nil, false
		case '\'':
			inToken = true
			i++
			closed := false
			for i < len(s) {
				if s[i] == '\\' {
					// GNU and BSD env -S disagree on backslash escapes inside single quotes.
					return nil, false
				}
				if s[i] == '\'' {
					i++
					closed = true
					break
				}
				cur.WriteByte(s[i])
				i++
			}
			if !closed {
				return nil, false
			}
		case '"':
			inToken = true
			i++
			closed := false
			for i < len(s) {
				if s[i] == '$' {
					return nil, false
				}
				if s[i] == '\\' {
					if i+1 >= len(s) {
						return nil, false
					}
					next := s[i+1]
					if next != '"' && next != '\\' {
						return nil, false
					}
					cur.WriteByte(next)
					i += 2
					continue
				}
				if s[i] == '"' {
					i++
					closed = true
					break
				}
				cur.WriteByte(s[i])
				i++
			}
			if !closed {
				return nil, false
			}
		case '\\':
			if i+1 >= len(s) {
				return nil, false
			}
			next := s[i+1]
			switch next {
			case '\\', '"', '\'', ' ':
				inToken = true
				cur.WriteByte(next)
				i += 2
			default:
				// Fail closed on env -S directives like \_, \c, \$, \#, \t.
				return nil, false
			}
		default:
			inToken = true
			cur.WriteByte(c)
			i++
		}
	}
	flush()
	return out, true
}

func wrapperFlagTakesValue(base, flag string) bool {
	if strings.Contains(flag, "=") {
		return false
	}
	switch base {
	case "timeout":
		return flag == "-k" || flag == "-s" || flag == "--kill-after" || flag == "--signal"
	case "nice":
		return flag == "-n" || flag == "--adjustment"
	case "sudo":
		return flag == "-u" || flag == "-g" || flag == "-C" || flag == "-p" || flag == "-h"
	case "doas":
		return flag == "-u"
	case "stdbuf":
		return flag == "-i" || flag == "-o" || flag == "-e"
	case "xargs":
		return flag == "-I" || flag == "-L" || flag == "-n" || flag == "-P" || flag == "-s" || flag == "-d" || flag == "-E" || flag == "-a"
	case "exec":
		return flag == "-a"
	}
	return false
}

func execBaseName(cmd string) string {
	b := strings.ToLower(filepath.Base(strings.TrimSpace(cmd)))
	return strings.TrimSuffix(b, ".exe")
}

// gitConfigEnvSetsAlias reports whether a --config-env value names a git alias.
// Its single value has the form <name>=<envvar>.
func gitConfigEnvSetsAlias(value string) bool {
	name, _, found := strings.Cut(value, "=")
	return found && strings.HasPrefix(strings.ToLower(name), "alias.")
}

// checkShellGitPushMerge returns (subject, true) if cmd executes or might execute
// git push / git merge / PR merge (failing closed on unparseable or dynamic syntax).
func checkShellGitPushMerge(cmd string) (string, bool) {
	calls, ok := parseShellCalls(cmd, 0)
	if !ok {
		return "unverified shell syntax", true
	}
	for _, call := range calls {
		if len(call.args) == 0 {
			continue
		}
		if !call.args[0].static {
			return "dynamic command", true
		}
		base := execBaseName(call.args[0].val)
		switch base {
		case "git":
			if subj, blocked := checkGitCallPushMerge(call.args[1:]); blocked {
				return subj, true
			}
		case "gh", "ghx", "glab":
			if subj, blocked := checkForgeCallMerge(base, call.args[1:]); blocked {
				return subj, true
			}
		}
	}
	return "", false
}

func checkGitCallPushMerge(args []resolvedArg) (string, bool) {
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			return "git <dynamic>", true
		}
		v := args[i].val
		switch {
		case v == "-C" || v == "--git-dir" || v == "--work-tree" || v == "--namespace" ||
			v == "--super-prefix" || v == "--exec-path" || v == "--attr-source":
			i++
			continue
		case v == "--config-env":
			// --config-env takes one value of the form <name>=<envvar>.
			if i+1 >= len(args) || !args[i+1].static {
				return "git --config-env <dynamic>", true
			}
			if gitConfigEnvSetsAlias(args[i+1].val) {
				return "git -c alias", true
			}
			i++
			continue
		case strings.HasPrefix(v, "--config-env="):
			if gitConfigEnvSetsAlias(strings.TrimPrefix(v, "--config-env=")) {
				return "git -c alias", true
			}
			continue
		case v == "-c":
			if i+1 >= len(args) || !args[i+1].static {
				return "git -c <dynamic>", true
			}
			if strings.HasPrefix(strings.ToLower(args[i+1].val), "alias.") {
				return "git -c alias", true
			}
			i++
			continue
		case strings.HasPrefix(v, "-c"):
			if strings.HasPrefix(strings.ToLower(strings.TrimPrefix(v, "-c")), "alias.") {
				return "git -c alias", true
			}
			continue
		case strings.HasPrefix(v, "-"):
			continue
		default:
			sub := strings.ToLower(v)
			switch sub {
			case "push", "merge", "send-pack", "send-email":
				return "git " + sub, true
			default:
				return "", false
			}
		}
	}
	return "", false
}

func checkForgeCallMerge(base string, args []resolvedArg) (string, bool) {
	var pos []string
	apiIdx := -1
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			if len(pos) < 2 {
				return base + " <dynamic>", true
			}
			continue
		}
		v := args[i].val
		if v == "-R" || v == "--repo" {
			i++
			continue
		}
		if strings.HasPrefix(v, "-") {
			continue
		}
		low := strings.ToLower(v)
		pos = append(pos, low)
		if len(pos) == 1 && low == "api" {
			apiIdx = i
			break
		}
		if len(pos) == 2 {
			break
		}
	}
	if apiIdx >= 0 {
		endpoint, mutating, dynamic := parseForgeAPI(args[apiIdx+1:])
		if dynamic {
			return base + " api <dynamic>", true
		}
		if mutating && forgeAPIEndpointMayPushOrMerge(endpoint) {
			return base + " api " + cmp.Or(endpoint, "merge"), true
		}
		return "", false
	}
	if len(pos) >= 2 && (pos[0] == "pr" || pos[0] == "mr") && (pos[1] == "merge" || pos[1] == "update-branch") {
		return base + " " + pos[0] + " " + pos[1], true
	}
	return "", false
}

// parseForgeAPI inspects arguments after `gh/ghx/glab api` to determine the target endpoint,
// whether the HTTP call is mutating (explicit non-GET/HEAD method or body/field flags), and
// whether any argument is non-static.
func parseForgeAPI(args []resolvedArg) (endpoint string, mutating, dynamic bool) {
	explicitMethod := ""
	hasBody := false
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			return "", true, true
		}
		v := args[i].val
		switch {
		case v == "-X" || v == "--method":
			if i+1 >= len(args) || !args[i+1].static {
				return "", true, true
			}
			explicitMethod = strings.ToUpper(strings.TrimSpace(args[i+1].val))
			i++
		case strings.HasPrefix(v, "--method="):
			explicitMethod = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(v, "--method=")))
		case strings.HasPrefix(v, "-X") && len(v) > 2:
			explicitMethod = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(v, "-X"), "=")))
		case v == "-f" || v == "-F" || v == "--field" || v == "--raw-field" || v == "--input":
			hasBody = true
			if i+1 < len(args) {
				if !args[i+1].static {
					return "", true, true
				}
				i++
			}
		case strings.HasPrefix(v, "-f") && len(v) > 2 ||
			strings.HasPrefix(v, "-F") && len(v) > 2 ||
			strings.HasPrefix(v, "--field=") || strings.HasPrefix(v, "--raw-field=") || strings.HasPrefix(v, "--input="):
			hasBody = true
		case v == "-H" || v == "--header" || v == "-q" || v == "--jq" || v == "-t" || v == "--template" ||
			v == "--hostname" || v == "--cache" || v == "-p" || v == "--preview":
			if i+1 < len(args) {
				i++
			}
		case strings.HasPrefix(v, "-"):
			continue
		default:
			if endpoint == "" {
				endpoint = strings.ToLower(strings.TrimSpace(v))
			}
		}
	}
	if explicitMethod != "" {
		mutating = explicitMethod != "GET" && explicitMethod != "HEAD"
	} else {
		mutating = hasBody
	}
	return endpoint, mutating, false
}

func forgeAPIEndpointMayPushOrMerge(endpoint string) bool {
	ep := strings.ToLower(strings.TrimSpace(endpoint))
	if ep == "" || strings.Contains(ep, "%") {
		return true
	}
	ep = strings.TrimPrefix(ep, "/")
	if idx := strings.IndexAny(ep, "?#"); idx >= 0 {
		ep = ep[:idx]
	}
	ep = strings.TrimSuffix(ep, "/")
	if ep == "graphql" || strings.HasSuffix(ep, "/graphql") {
		return true
	}
	normEp := "/" + ep
	if strings.HasSuffix(normEp, "/update-branch") || strings.Contains(normEp, "/update-branch/") ||
		(strings.Contains(normEp, "/pulls/") && strings.HasSuffix(normEp, "/update")) {
		return true
	}
	for _, marker := range []string{
		"/merge", "/merges", "/git/refs", "/git/ref/", "/git/commits", "/git/trees", "/git/blobs",
		"/contents/", "/merge_requests/", "/branches/",
		"/repository/commits", "/repository/branches", "/repository/files", "/repository/tags",
	} {
		if strings.Contains(normEp, marker) {
			return true
		}
	}
	return false
}

// checkShellOutwardSend returns (subject, true) if cmd performs or may perform
// an outward message, email, push, PR/issue mutation, or mutating HTTP request.
func checkShellOutwardSend(cmd, cwd string, external readonlycmd.ExternalClassifier) (string, bool) {
	calls, ok := parseShellCalls(cmd, 0)
	if !ok {
		return "unverified shell syntax", true
	}
	for _, call := range calls {
		if len(call.args) == 0 {
			continue
		}
		if !call.args[0].static {
			return "dynamic command", true
		}
		base := execBaseName(call.args[0].val)
		if external != nil {
			staticArgs, allStatic := collectStaticArgs(call.args[1:])
			if allStatic {
				if handled, readOnly := external(base, staticArgs, cwd); handled {
					if !readOnly {
						return base, true
					}
					continue
				}
			}
		}
		switch base {
		case "sendmail", "mail", "mailx", "mutt", "neomutt", "msmtp", "s-nail", "ssmtp",
			"ssh", "scp", "sftp", "nc", "ncat", "netcat", "socat", "telnet":
			return base, true
		case "lark-cli", "ol":
			return base, true
		case "rsync":
			for _, a := range call.args[1:] {
				if !a.static || strings.HasPrefix(a.val, "rsync://") || strings.Contains(a.val, ":") {
					return "rsync", true
				}
			}
		case "git":
			if subj, blocked := checkGitCallOutward(call.args[1:]); blocked {
				return subj, true
			}
		case "gh", "ghx", "glab":
			if subj, blocked := checkForgeCallOutward(base, call.args[1:]); blocked {
				return subj, true
			}
		case "curl":
			if checkCurlOutward(call.args[1:]) {
				return "curl", true
			}
		case "wget":
			if checkWgetOutward(call.args[1:]) {
				return "wget", true
			}
		}
	}
	return "", false
}

func collectStaticArgs(args []resolvedArg) ([]string, bool) {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if !a.static {
			return nil, false
		}
		out = append(out, a.val)
	}
	return out, true
}

func checkGitCallOutward(args []resolvedArg) (string, bool) {
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			return "git <dynamic>", true
		}
		v := args[i].val
		switch {
		case v == "-C" || v == "--git-dir" || v == "--work-tree" || v == "--namespace" ||
			v == "--super-prefix" || v == "--exec-path" || v == "--attr-source":
			i++
			continue
		case v == "--config-env":
			// --config-env takes one value of the form <name>=<envvar>.
			if i+1 >= len(args) || !args[i+1].static {
				return "git --config-env <dynamic>", true
			}
			if gitConfigEnvSetsAlias(args[i+1].val) {
				return "git -c alias", true
			}
			i++
			continue
		case strings.HasPrefix(v, "--config-env="):
			if gitConfigEnvSetsAlias(strings.TrimPrefix(v, "--config-env=")) {
				return "git -c alias", true
			}
			continue
		case v == "-c":
			if i+1 >= len(args) || !args[i+1].static {
				return "git -c <dynamic>", true
			}
			if strings.HasPrefix(strings.ToLower(args[i+1].val), "alias.") {
				return "git -c alias", true
			}
			i++
			continue
		case strings.HasPrefix(v, "-c"):
			if strings.HasPrefix(strings.ToLower(strings.TrimPrefix(v, "-c")), "alias.") {
				return "git -c alias", true
			}
			continue
		case strings.HasPrefix(v, "-"):
			continue
		default:
			sub := strings.ToLower(v)
			if sub == "push" || sub == "send-email" || sub == "send-pack" {
				return "git " + sub, true
			}
			return "", false
		}
	}
	return "", false
}

func checkForgeCallOutward(base string, args []resolvedArg) (string, bool) {
	var pos []string
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			return base + " <dynamic>", true
		}
		v := args[i].val
		if v == "-R" || v == "--repo" {
			i++
			continue
		}
		if strings.HasPrefix(v, "-") {
			continue
		}
		pos = append(pos, strings.ToLower(v))
		if len(pos) == 2 {
			break
		}
	}
	if len(pos) == 0 {
		return "", false
	}
	if pos[0] == "api" {
		apiIdx := 0
		for i := 0; i < len(args); i++ {
			if args[i].static && strings.EqualFold(args[i].val, "api") {
				apiIdx = i
				break
			}
		}
		_, mutating, dynamic := parseForgeAPI(args[apiIdx+1:])
		if dynamic || mutating {
			return base + " api", true
		}
		return "", false
	}
	if len(pos) < 2 {
		return "", false
	}
	switch pos[0] {
	case "pr", "mr", "issue", "release", "gist", "repo":
		switch pos[1] {
		case "create", "comment", "review", "merge", "edit", "close", "reopen", "delete", "upload", "ready":
			return base + " " + pos[0] + " " + pos[1], true
		}
	}
	return "", false
}

func checkCurlOutward(args []resolvedArg) bool {
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			return true
		}
		v := args[i].val
		if v == "--" {
			break
		}
		switch {
		case v == "-X" || v == "--request":
			if i+1 >= len(args) || !args[i+1].static {
				return true
			}
			m := strings.ToUpper(strings.TrimSpace(args[i+1].val))
			if m != "GET" && m != "HEAD" {
				return true
			}
			i++
		case strings.HasPrefix(v, "--request="):
			m := strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(v, "--request=")))
			if m != "GET" && m != "HEAD" {
				return true
			}
		case v == "--data" || v == "--data-raw" || v == "--data-binary" || v == "--data-urlencode" || v == "--data-ascii" ||
			v == "--form" || v == "--form-string" || v == "--upload-file" ||
			v == "--json" || v == "--mail-from" || v == "--mail-rcpt" ||
			strings.HasPrefix(v, "--data") || strings.HasPrefix(v, "--form") || strings.HasPrefix(v, "--upload-file=") ||
			strings.HasPrefix(v, "--json="):
			return true
		case strings.HasPrefix(v, "-") && !strings.HasPrefix(v, "--") && len(v) > 1:
			// Scan POSIX/curl short-option clusters (e.g. -XPOST, -sXPUT, -sd payload).
			for j := 1; j < len(v); j++ {
				ch := v[j]
				switch ch {
				case 'X':
					var m string
					if j+1 < len(v) {
						m = v[j+1:]
					} else {
						if i+1 >= len(args) || !args[i+1].static {
							return true
						}
						m = args[i+1].val
						i++
					}
					m = strings.ToUpper(strings.TrimSpace(m))
					if m != "GET" && m != "HEAD" {
						return true
					}
					j = len(v)
				case 'd', 'F', 'T':
					return true
				case 'H', 'u', 'A', 'e', 'b', 'c', 'w', 'm', 'x', 'U', 'K', 'E', 'r', 'D', 'y', 'Y', 'z', 'C', 'Q', 'o':
					if j+1 == len(v) && i+1 < len(args) {
						i++
					}
					j = len(v)
				}
			}
		}
	}
	return false
}

func checkWgetOutward(args []resolvedArg) bool {
	for i := 0; i < len(args); i++ {
		if !args[i].static {
			return true
		}
		v := args[i].val
		switch {
		case v == "--post-data" || v == "--post-file" || v == "--body-data" || v == "--body-file" ||
			strings.HasPrefix(v, "--post-data=") || strings.HasPrefix(v, "--post-file=") ||
			strings.HasPrefix(v, "--body-data=") || strings.HasPrefix(v, "--body-file="):
			return true
		case v == "--method":
			if i+1 >= len(args) || !args[i+1].static {
				return true
			}
			m := strings.ToUpper(args[i+1].val)
			if m != "GET" && m != "HEAD" {
				return true
			}
			i++
		case strings.HasPrefix(v, "--method="):
			m := strings.ToUpper(strings.TrimPrefix(v, "--method="))
			if m != "GET" && m != "HEAD" {
				return true
			}
		}
	}
	return false
}

// checkShellWritableRoots verifies a non-readonly shell command strictly confines every write
// target (redirections and simple file-mutating builtins) to wb. Anything dynamic, wrapped,
// unparseable, or unknown fails closed.
func checkShellWritableRoots(cmd, cwd string, wb writeboundary.Boundary) (string, bool) {
	if !filepath.IsAbs(cwd) {
		return cwd, false
	}
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	file, err := parser.Parse(strings.NewReader(cmd), "")
	if err != nil {
		return "unparseable shell", false
	}
	curCwd := cwd
	for _, stmt := range file.Stmts {
		if subj, ok := verifyStmtWritableRoots(stmt, &curCwd, wb); !ok {
			return subj, false
		}
	}
	return "", true
}

func verifyStmtWritableRoots(stmt *syntax.Stmt, curCwd *string, wb writeboundary.Boundary) (string, bool) {
	if stmt == nil {
		return "", true
	}
	for _, redir := range stmt.Redirs {
		if redir == nil {
			continue
		}
		if isWriteRedir(redir.Op) {
			if redir.Word == nil {
				return "redirection", false
			}
			target, ok := staticLiteralWord(redir.Word)
			if !ok || strings.TrimSpace(target) == "" {
				return "dynamic redirection", false
			}
			if target == "/dev/null" {
				continue
			}
			if d := wb.CheckPaths(*curCwd, []string{target}); d.Action() != writeboundary.Allow {
				return target, false
			}
		}
	}
	switch x := stmt.Cmd.(type) {
	case nil:
		return "", true
	case *syntax.BinaryCmd:
		if subj, ok := verifyStmtWritableRoots(x.X, curCwd, wb); !ok {
			return subj, false
		}
		return verifyStmtWritableRoots(x.Y, curCwd, wb)
	case *syntax.CallExpr:
		// A prefix assignment's value can contain a command substitution that
		// writes before the traced command runs; inspect it before trusting args.
		if assignmentHasSubstitution(x.Assigns) {
			return "dynamic assignment", false
		}
		if len(x.Args) == 0 {
			return "", true
		}
		args := make([]string, 0, len(x.Args))
		for _, w := range x.Args {
			s, ok := staticLiteralWord(w)
			if !ok {
				return "dynamic argument", false
			}
			args = append(args, s)
		}
		return verifySimpleCommandWritableRoots(args, curCwd, wb)
	default:
		// Loops, subshells, conditionals, functions, etc. with non-readonly side effects fail closed.
		return "unsupported shell construct", false
	}
}

func isWriteRedir(op syntax.RedirOperator) bool {
	switch op {
	case syntax.RdrOut, syntax.AppOut, syntax.RdrInOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
		return true
	default:
		return false
	}
}

func staticLiteralWord(w *syntax.Word) (string, bool) {
	return evalWord(w, nil)
}

// assignmentHasSubstitution reports whether a prefix assignment runs a nested
// command or process substitution, whose side effects this proof cannot trace.
func assignmentHasSubstitution(assigns []*syntax.Assign) bool {
	for _, assign := range assigns {
		if assign == nil {
			continue
		}
		found := false
		syntax.Walk(assign, func(n syntax.Node) bool {
			switch n.(type) {
			case *syntax.CmdSubst, *syntax.ProcSubst:
				found = true
				return false
			}
			return true
		})
		if found {
			return true
		}
	}
	return false
}

func verifySimpleCommandWritableRoots(args []string, curCwd *string, wb writeboundary.Boundary) (string, bool) {
	base := execBaseName(args[0])
	switch base {
	case "cd":
		if len(args) != 2 || strings.HasPrefix(args[1], "-") {
			return "cd", false
		}
		next := args[1]
		if !filepath.IsAbs(next) {
			next = filepath.Join(*curCwd, next)
		}
		*curCwd = filepath.Clean(next)
		return "", true

	case "echo", "printf", "true", "false", "pwd", "cat", "head", "tail", "wc", "cut", "tr", "ls":
		// Pure stdout producers; any write redirection was already checked against wb.
		return "", true

	case "sort":
		targets, ok := sortOutputTargets(args[1:])
		if !ok {
			return "sort", false
		}
		for _, target := range targets {
			if d := wb.CheckPaths(*curCwd, []string{target}); d.Action() != writeboundary.Allow {
				return target, false
			}
		}
		return "", true

	case "uniq":
		target, ok := uniqOutputTarget(args[1:])
		if !ok {
			return "uniq", false
		}
		if target != "" {
			if d := wb.CheckPaths(*curCwd, []string{target}); d.Action() != writeboundary.Allow {
				return target, false
			}
		}
		return "", true

	case "touch", "mkdir", "rmdir", "rm", "tee":
		targets, ok := simpleWriteTargets(base, args[1:])
		if !ok || len(targets) == 0 {
			return base, false
		}
		for _, target := range targets {
			if d := wb.CheckPaths(*curCwd, []string{target}); d.Action() != writeboundary.Allow {
				return target, false
			}
		}
		return "", true

	case "cp":
		targets, ok := cpDestTargets(args[1:])
		if !ok || len(targets) == 0 {
			return "cp", false
		}
		for _, target := range targets {
			if d := wb.CheckPaths(*curCwd, []string{target}); d.Action() != writeboundary.Allow {
				return target, false
			}
		}
		return "", true

	case "mv":
		targets, ok := mvAllTargets(args[1:])
		if !ok || len(targets) < 2 {
			return "mv", false
		}
		for _, target := range targets {
			if d := wb.CheckPaths(*curCwd, []string{target}); d.Action() != writeboundary.Allow {
				return target, false
			}
		}
		return "", true

	default:
		return base, false
	}
}

func simpleWriteTargets(base string, args []string) ([]string, bool) {
	var targets []string
	flagsDone := false
	for _, a := range args {
		if !flagsDone && a == "--" {
			flagsDone = true
			continue
		}
		if !flagsDone && strings.HasPrefix(a, "-") {
			switch base {
			case "mkdir":
				if a != "-p" {
					return nil, false
				}
			case "rm":
				if a != "-f" && a != "-r" && a != "-rf" && a != "-fr" {
					return nil, false
				}
			case "tee":
				if a != "-a" {
					return nil, false
				}
			case "touch", "rmdir":
				return nil, false
			}
			continue
		}
		targets = append(targets, a)
	}
	return targets, true
}

func cpDestTargets(args []string) ([]string, bool) {
	var pos []string
	flagsDone := false
	for _, a := range args {
		if !flagsDone && a == "--" {
			flagsDone = true
			continue
		}
		if !flagsDone && strings.HasPrefix(a, "-") {
			if a != "-r" && a != "-R" && a != "-p" && a != "-f" {
				return nil, false
			}
			continue
		}
		pos = append(pos, a)
	}
	if len(pos) < 2 {
		return nil, false
	}
	return []string{pos[len(pos)-1]}, true
}

func mvAllTargets(args []string) ([]string, bool) {
	var pos []string
	flagsDone := false
	for _, a := range args {
		if !flagsDone && a == "--" {
			flagsDone = true
			continue
		}
		if !flagsDone && strings.HasPrefix(a, "-") {
			if a != "-f" && a != "-n" {
				return nil, false
			}
			continue
		}
		pos = append(pos, a)
	}
	return pos, true
}

const (
	longOptBool uint8 = iota
	longOptOptVal
	longOptValue
	longOptOutput
	longOptDeny
)

type longOptSpec struct {
	name string
	kind uint8
}

// gnuSortLongOpts mirrors GNU coreutils sort's long_options table so getopt_long unambiguous
// prefix abbreviations (e.g. --o, --ou, --out, --outp, --outpu -> --output) resolve accurately
// and unrecognized, ambiguous, or unsafe options (--compress-program, --temporary-directory) fail closed.
var gnuSortLongOpts = []longOptSpec{
	{"ignore-leading-blanks", longOptBool},
	{"dictionary-order", longOptBool},
	{"ignore-case", longOptBool},
	{"general-numeric-sort", longOptBool},
	{"ignore-nonprinting", longOptBool},
	{"month-sort", longOptBool},
	{"human-numeric-sort", longOptBool},
	{"numeric-sort", longOptBool},
	{"random-sort", longOptBool},
	{"random-source", longOptValue},
	{"reverse", longOptBool},
	{"sort", longOptValue},
	{"version-sort", longOptBool},
	{"batch-size", longOptValue},
	{"check", longOptOptVal},
	{"compress-program", longOptDeny},
	{"debug", longOptBool},
	{"files0-from", longOptValue},
	{"key", longOptValue},
	{"merge", longOptBool},
	{"output", longOptOutput},
	{"stable", longOptBool},
	{"buffer-size", longOptValue},
	{"field-separator", longOptValue},
	{"temporary-directory", longOptDeny},
	{"parallel", longOptValue},
	{"unique", longOptBool},
	{"zero-terminated", longOptBool},
	{"help", longOptBool},
	{"version", longOptBool},
}

var gnuUniqLongOpts = []longOptSpec{
	{"count", longOptBool},
	{"repeated", longOptBool},
	{"all-repeated", longOptOptVal},
	{"group", longOptOptVal},
	{"ignore-case", longOptBool},
	{"unique", longOptBool},
	{"zero-terminated", longOptBool},
	{"skip-fields", longOptValue},
	{"skip-chars", longOptValue},
	{"check-chars", longOptValue},
	{"help", longOptBool},
	{"version", longOptBool},
}

func resolveLongOpt(table []longOptSpec, name string) (longOptSpec, bool) {
	if name == "" {
		return longOptSpec{}, false
	}
	var matched longOptSpec
	count := 0
	for _, spec := range table {
		if spec.name == name {
			return spec, true
		}
		if strings.HasPrefix(spec.name, name) {
			matched = spec
			count++
		}
	}
	return matched, count == 1
}

// sortOutputTargets extracts output file operands specified via -o / --output (including GNU
// getopt_long unambiguous prefixes like --o / --out and clustered short options like -ruo).
// Unrecognized, ambiguous, or unsafe options (--compress-program, --temporary-directory, -T) fail closed.
func sortOutputTargets(args []string) ([]string, bool) {
	var targets []string
	flagsDone := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !flagsDone && a == "--" {
			flagsDone = true
			continue
		}
		if flagsDone {
			continue
		}
		switch {
		case strings.HasPrefix(a, "--"):
			optName, eqVal, hasEq := strings.Cut(strings.TrimPrefix(a, "--"), "=")
			spec, ok := resolveLongOpt(gnuSortLongOpts, optName)
			if !ok {
				return nil, false
			}
			switch spec.kind {
			case longOptDeny:
				return nil, false
			case longOptBool:
				if hasEq {
					return nil, false
				}
			case longOptOptVal:
				continue
			case longOptValue:
				if !hasEq {
					if i+1 >= len(args) {
						return nil, false
					}
					i++
				}
			case longOptOutput:
				var val string
				if hasEq {
					val = eqVal
				} else {
					if i+1 >= len(args) {
						return nil, false
					}
					val = args[i+1]
					i++
				}
				if strings.TrimSpace(val) == "" {
					return nil, false
				}
				targets = append(targets, val)
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			for j := 1; j < len(a); j++ {
				ch := a[j]
				switch ch {
				case 'o':
					var val string
					if j+1 < len(a) {
						val = a[j+1:]
					} else {
						if i+1 >= len(args) {
							return nil, false
						}
						val = args[i+1]
						i++
					}
					if strings.TrimSpace(val) == "" {
						return nil, false
					}
					targets = append(targets, val)
					j = len(a)
				case 'k', 't', 'S':
					if j+1 == len(a) {
						if i+1 >= len(args) {
							return nil, false
						}
						i++
					}
					j = len(a)
				case 'b', 'd', 'f', 'g', 'i', 'M', 'h', 'n', 'R', 'r', 'V', 'c', 'C', 'm', 's', 'u', 'z':
					continue
				default:
					// Reject -T (temporary directory outside writable_roots) and unknown short flags fail-closed.
					return nil, false
				}
			}
		}
	}
	return targets, true
}

// uniqOutputTarget extracts the optional second positional output operand of uniq ([INPUT [OUTPUT]]).
// Returns ("", true) when uniq writes only to stdout, (path, true) when writing to OUTPUT, or ok=false
// when options/operands cannot be proven safe.
func uniqOutputTarget(args []string) (string, bool) {
	var pos []string
	flagsDone := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !flagsDone && a == "--" {
			flagsDone = true
			continue
		}
		if !flagsDone && strings.HasPrefix(a, "-") && a != "-" {
			if strings.HasPrefix(a, "--") {
				optName, _, hasEq := strings.Cut(strings.TrimPrefix(a, "--"), "=")
				spec, ok := resolveLongOpt(gnuUniqLongOpts, optName)
				if !ok {
					return "", false
				}
				switch spec.kind {
				case longOptBool:
					if hasEq {
						return "", false
					}
				case longOptOptVal:
				case longOptValue:
					if !hasEq {
						if i+1 >= len(args) {
							return "", false
						}
						i++
					}
				}
				continue
			}
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'f', 's', 'w':
					if j+1 == len(a) {
						if i+1 >= len(args) {
							return "", false
						}
						i++
					}
					j = len(a)
				case 'c', 'd', 'D', 'i', 'u', 'z':
					continue
				default:
					return "", false
				}
			}
			continue
		}
		pos = append(pos, a)
	}
	if len(pos) <= 1 {
		return "", true
	}
	if len(pos) > 2 {
		return "", false
	}
	if pos[1] == "-" {
		return "", true
	}
	return pos[1], true
}
