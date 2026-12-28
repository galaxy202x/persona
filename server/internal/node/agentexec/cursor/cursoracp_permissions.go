package cursor

import (
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/agentjson"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
)

type cursorCLIConfigPermissions struct {
	ApprovalMode        string
	AutoAcceptWebSearch bool
	Allow               []string
	Deny                []string
}

func loadCursorCLIConfigPermissions(home, cwd string) cursorCLIConfigPermissions {
	var out cursorCLIConfigPermissions
	var paths []string
	if home != "" {
		paths = append(paths, filepath.Join(cursorRoot(home), "cli-config.json"))
	}
	if cwd != "" {
		paths = append(paths, filepath.Join(cwd, ".cursor", "cli.json"))
	}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) == 0 {
			continue
		}
		var cfg struct {
			ApprovalMode        string `json:"approvalMode"`
			AutoAcceptWebSearch bool   `json:"autoAcceptWebSearch"`
			Permissions         struct {
				Allow []string `json:"allow"`
				Deny  []string `json:"deny"`
			} `json:"permissions"`
		}
		if json.Unmarshal(raw, &cfg) != nil {
			continue
		}
		if strings.TrimSpace(cfg.ApprovalMode) != "" {
			out.ApprovalMode = strings.TrimSpace(cfg.ApprovalMode)
		}
		if cfg.AutoAcceptWebSearch {
			out.AutoAcceptWebSearch = true
		}
		out.Allow = append(out.Allow, cfg.Permissions.Allow...)
		out.Deny = append(out.Deny, cfg.Permissions.Deny...)
	}
	return out
}

func cursorACPAutoApprove(mode, toolName string, toolInput json.RawMessage, cwd, home string) bool {
	return cursorACPAutoApproveWithPolicy(mode, toolName, toolInput, cwd, home, false)
}

// cursorACPAutoApproveWithPolicy evaluates Cursor ACP auto-approval rules. When
// readonlyReportBound is true (verified by Node as a live, bound read-only Persona
// session invoking a structured Persona MCP tool), pure internal completion/handoff
// report signals (report_to_supervisor, a2a_report) are also auto-approved in plan mode
// unless explicitly denied by cli-config.json.
func cursorACPAutoApproveWithPolicy(mode, toolName string, toolInput json.RawMessage, cwd, home string, readonlyReportBound bool) bool {
	mode = normalizeCursorACPMode(mode)
	// 1. bypassPermissions (Allow all): approve every request with allow-once.
	if mode == proto.ModeBypass {
		return true
	}

	// 2. Read-only evaluation of user's ~/.cursor/cli-config.json (and workspace .cursor/cli.json).
	cfg := loadCursorCLIConfigPermissions(home, cwd)
	if cursorCLIRulesMatch(cfg.Deny, toolName, toolInput, cwd, home, false) {
		// Explicit deny rules always win over allow rules and built-in read-only defaults.
		return false
	}
	if mode != proto.ModePlan {
		if cursorCLIRulesMatch(cfg.Allow, toolName, toolInput, cwd, home, true) {
			return true
		}
		if cfg.AutoAcceptWebSearch && strings.EqualFold(toolName, "WebSearch") {
			return true
		}
	}

	// 3. acceptEdits mode auto-approves file edits/writes (never Delete).
	if mode == "acceptEdits" {
		switch strings.ToLower(strings.TrimSpace(toolName)) {
		case "edit", "write", "multiedit", "notebookedit":
			return true
		}
	}

	// 4. Safe read-only operations in default / plan / acceptEdits modes:
	//    - Read inside session cwd (non-credential, non-space, non-escaping)
	//    - Search / Grep / Glob inside session cwd (or without an escaping path)
	//    - Strictly read-only local Bash commands verified by the 4-layer AST allowlist
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "read":
		return cursorACPReadInWorkspaceSafe(toolInput, cwd, home)
	case "search", "grep", "glob":
		return cursorACPSearchInWorkspaceSafe(toolInput, cwd, home)
	case "bash":
		cmd := cursorACPExtractBashCommand(toolInput)
		if cmd == "" {
			return false
		}
		return cursorACPReadOnlyBash(unwrapShell(cmd), cwd, home)
	}

	// 5. Narrow internal completion/handoff signal exemption for verified bound read-only
	//    Persona sessions in plan mode (never writable modes, never unbound sessions,
	//    never non-report Persona MCP tools, never external MCP servers).
	if mode == proto.ModePlan && readonlyReportBound && cursorACPIsReadonlyInternalReportTool(toolName) {
		return true
	}
	return false
}

// cursorACPIsReadonlyInternalReportTool reports whether toolName is one of Persona's
// pure internal completion/handoff reporting MCP tools (report_to_supervisor, a2a_report).
// Folded meta-tools (persona_tool_call), state-mutating todo tools, orchestration tools,
// outbound messaging, external MCP servers, and bare tool names all return false.
// Note: assistantwire.ReadonlyReportToolNames is intentionally wider (8 tools) because
// Codex's sandbox-external MCP helper uses it for catalog advertisement; Cursor ACP
// auto-approval stays deliberately narrowed to these two report signals only.
func cursorACPIsReadonlyInternalReportTool(toolName string) bool {
	inner, ok := compat.PersonaMCPTool(strings.TrimSpace(toolName))
	if !ok {
		return false
	}
	return inner == "report_to_supervisor" || inner == "a2a_report"
}

// cursorACPReadOnlyBash proves that a Bash command is strictly local and read-only.
// It reuses inboxLocalReadOnlyBash directly and also permits two benign shell idioms
// that Cursor models routinely chain with read-only checks: `cd <path-within-cwd>`
// and literal-only `echo`/`printf` (no expansions, no printf -v variable writes, and
// no file-writing redirects). Working-directory changes are tracked structurally over
// the AST so commands are validated against every directory they can actually run in.
func cursorACPReadOnlyBash(cmd, cwd, home string) bool {
	if localBashReadOnly(home, cmd, cwd, cwd) {
		return true
	}
	if len(cmd) == 0 || len(cmd) > inboxReadOnlyMaxBytes || truncatedCommandNoteRe.MatchString(cmd) {
		return false
	}
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(cmd), "")
	if err != nil || len(tree.Stmts) == 0 {
		return false
	}
	astSafe := true
	callCount := 0
	syntax.Walk(tree, func(node syntax.Node) bool {
		if !astSafe || node == nil {
			return false
		}
		switch x := node.(type) {
		case *syntax.File, *syntax.Word, *syntax.Lit:
		case *syntax.SglQuoted:
			if x.Dollar {
				astSafe = false
				return false
			}
		case *syntax.DblQuoted:
			if x.Dollar {
				astSafe = false
				return false
			}
		case *syntax.Stmt:
			if x.Background || x.Coprocess || x.Negated || x.Cmd == nil {
				astSafe = false
				return false
			}
			for _, r := range x.Redirs {
				if !inboxReadOnlyRedirAllowed(r) {
					astSafe = false
					return false
				}
			}
		case *syntax.BinaryCmd:
			if x.Op != syntax.Pipe && x.Op != syntax.PipeAll && x.Op != syntax.AndStmt && x.Op != syntax.OrStmt {
				astSafe = false
				return false
			}
		case *syntax.CallExpr:
			if len(x.Assigns) != 0 || len(x.Args) == 0 {
				astSafe = false
				return false
			}
			callCount++
		case *syntax.Redirect:
		default:
			astSafe = false
			return false
		}
		return astSafe
	})
	if !astSafe || callCount == 0 || callCount > inboxReadOnlyMaxCmds {
		return false
	}

	possibleCwds := []string{cwd}
	for _, stmt := range tree.Stmts {
		okCwds, errCwds, ok := cursorACPCheckReadOnlyCmd(stmt.Cmd, possibleCwds, cwd, home, false, false)
		if !ok {
			return false
		}
		possibleCwds, ok = mergeCursorCwds(okCwds, errCwds)
		if !ok {
			return false
		}
	}
	return true
}

const cursorACPMaxTrackedCwds = 8

func mergeCursorCwds(a, b []string) ([]string, bool) {
	out := make([]string, 0, len(a)+len(b))
	add := func(dir string) bool {
		for _, existing := range out {
			if existing == dir {
				return true
			}
		}
		if len(out) >= cursorACPMaxTrackedCwds {
			return false
		}
		out = append(out, dir)
		return true
	}
	for _, d := range a {
		if !add(d) {
			return nil, false
		}
	}
	for _, d := range b {
		if !add(d) {
			return nil, false
		}
	}
	return out, true
}

// cursorACPCheckReadOnlyCmd evaluates cmd against all possible runtime working
// directories in inCwds and returns the sets of possible directories when cmd
// succeeds (okCwds) or fails (errCwds). Pipelines run in subshells so `cd` is
// rejected inside them; `&&`/`||` and sequential statements propagate both
// success and failure directory sets so fallback/subsequent commands are checked
// against every directory they can actually execute in.
func cursorACPCheckReadOnlyCmd(cmd syntax.Command, inCwds []string, cwd, home string, inPipe, piped bool) (okCwds, errCwds []string, ok bool) {
	switch x := cmd.(type) {
	case *syntax.BinaryCmd:
		if x.X == nil || x.Y == nil || x.X.Cmd == nil || x.Y.Cmd == nil {
			return nil, nil, false
		}
		switch x.Op {
		case syntax.Pipe, syntax.PipeAll:
			if _, _, ok := cursorACPCheckReadOnlyCmd(x.X.Cmd, inCwds, cwd, home, true, false); !ok {
				return nil, nil, false
			}
			if _, _, ok := cursorACPCheckReadOnlyCmd(x.Y.Cmd, inCwds, cwd, home, true, true); !ok {
				return nil, nil, false
			}
			return inCwds, inCwds, true
		case syntax.AndStmt:
			xOk, xErr, ok := cursorACPCheckReadOnlyCmd(x.X.Cmd, inCwds, cwd, home, inPipe, false)
			if !ok {
				return nil, nil, false
			}
			yOk, yErr, ok := cursorACPCheckReadOnlyCmd(x.Y.Cmd, xOk, cwd, home, inPipe, false)
			if !ok {
				return nil, nil, false
			}
			errOut, ok := mergeCursorCwds(xErr, yErr)
			if !ok {
				return nil, nil, false
			}
			return yOk, errOut, true
		case syntax.OrStmt:
			xOk, xErr, ok := cursorACPCheckReadOnlyCmd(x.X.Cmd, inCwds, cwd, home, inPipe, false)
			if !ok {
				return nil, nil, false
			}
			yOk, yErr, ok := cursorACPCheckReadOnlyCmd(x.Y.Cmd, xErr, cwd, home, inPipe, false)
			if !ok {
				return nil, nil, false
			}
			okOut, ok := mergeCursorCwds(xOk, yOk)
			if !ok {
				return nil, nil, false
			}
			return okOut, yErr, true
		default:
			return nil, nil, false
		}
	case *syntax.CallExpr:
		words, ok := literalOnlyWords(x.Args)
		if !ok || len(words) == 0 {
			return nil, nil, false
		}
		wrappedTimeout := false
		if words[0] == "timeout" {
			if len(words) < 3 || !timeoutArg.MatchString(words[1]) {
				return nil, nil, false
			}
			wrappedTimeout = true
			words = words[2:]
		}
		switch words[0] {
		case "cd":
			// Reject timeout-wrapped cd, cd in a pipeline subshell, special/flag operands
			// (`-` -> $OLDPWD, `--`/`-L`/`-P`/`-e` -> $HOME), and non-directory targets.
			if wrappedTimeout || inPipe || len(words) != 2 || strings.TrimSpace(cwd) == "" || words[1] == "" || strings.HasPrefix(words[1], "-") {
				return nil, nil, false
			}
			var targets []string
			for _, dir := range inCwds {
				target, ok := resolveCursorWorkspacePath(words[1], dir, home)
				if !ok || !pathWithinCanonicalDir(target, cwd) || identity.InSpace(target) {
					return nil, nil, false
				}
				if !pathAllowed(home, target, cwd, false) {
					return nil, nil, false
				}
				fi, err := os.Stat(target)
				if err != nil || !fi.IsDir() {
					return nil, nil, false
				}
				var mergedOK bool
				targets, mergedOK = mergeCursorCwds(targets, []string{target})
				if !mergedOK {
					return nil, nil, false
				}
			}
			return targets, inCwds, true
		case "echo":
			// All arguments are already proven literal-only with no expansions or write redirects.
			return inCwds, inCwds, true
		case "printf":
			// Reject printf options (notably Bash builtin `printf -v VAR ...`, which assigns
			// shell variables such as PATH, HOME, or CDPATH without an AST Assign node).
			if len(words) >= 2 && strings.HasPrefix(words[1], "-") && words[1] != "--" {
				return nil, nil, false
			}
			return inCwds, inCwds, true
		default:
			for _, dir := range inCwds {
				if !localCommandAllowed(home, words[0], words[1:], dir, piped) {
					return nil, nil, false
				}
			}
			return inCwds, inCwds, true
		}
	default:
		return nil, nil, false
	}
}

func cursorACPExtractBashCommand(toolInput json.RawMessage) string {
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(toolInput, &in) != nil {
		return ""
	}
	return strings.TrimSpace(in.Command)
}

func cursorACPReadInWorkspaceSafe(toolInput json.RawMessage, cwd, home string) bool {
	if strings.TrimSpace(cwd) == "" {
		return false
	}
	rawPath := cursorACPInputPath(toolInput)
	if rawPath == "" {
		return false
	}
	absPath, ok := resolveCursorWorkspacePath(rawPath, cwd, home)
	if !ok || !pathWithinCanonicalDir(absPath, cwd) || identity.InSpace(absPath) {
		return false
	}
	return pathAllowed(home, absPath, cwd, false)
}

func cursorACPSearchInWorkspaceSafe(toolInput json.RawMessage, cwd, home string) bool {
	if strings.TrimSpace(cwd) == "" {
		return false
	}
	rawPath := cursorACPInputPath(toolInput)
	if rawPath == "" {
		return pathAllowed(home, cwd, cwd, true)
	}
	absPath, ok := resolveCursorWorkspacePath(rawPath, cwd, home)
	if !ok || !pathWithinCanonicalDir(absPath, cwd) || identity.InSpace(absPath) {
		return false
	}
	return pathAllowed(home, absPath, cwd, true)
}

func joinRawPath(base, rel string) string {
	if strings.HasSuffix(base, string(filepath.Separator)) || (runtime.GOOS == "windows" && strings.HasSuffix(base, "/")) {
		return base + rel
	}
	return base + string(filepath.Separator) + rel
}

func expandHomeRaw(p, home string) string {
	if home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return joinRawPath(home, rest)
	}
	if (runtime.GOOS == "windows" || proto.WindowsPath(home)) && strings.HasPrefix(p, `~\`) {
		return joinRawPath(home, p[2:])
	}
	return p
}

func joinCursorACPRawPath(rawPath, cwd, home string) string {
	p := strings.TrimSpace(rawPath)
	if p == "" || truncatedCommandNoteRe.MatchString(p) || shellcmd.HostMisreads(p) { // Windows: /c/Users is not under cwd
		return ""
	}
	p = expandHomeRaw(p, home)
	if !filepath.IsAbs(p) {
		if strings.TrimSpace(cwd) == "" {
			return ""
		}
		if runtime.GOOS == "windows" && localpath.IsWinDriveRooted(p) {
			vol := filepath.VolumeName(cwd)
			if vol == "" {
				return ""
			}
			return vol + p
		}
		return joinRawPath(cwd, p)
	}
	return p
}

func resolveCursorACPPath(rawPath, cwd, home string) string {
	p := joinCursorACPRawPath(rawPath, cwd, home)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func resolveCursorWorkspacePath(rawPath, cwd, home string) (string, bool) {
	raw := joinCursorACPRawPath(rawPath, cwd, home)
	if raw == "" {
		return "", false
	}
	return resolveCursorContainmentPath(raw)
}

func pathWithinCanonicalDir(resolvedTarget, dir string) bool {
	if resolvedTarget == "" || dir == "" {
		return false
	}
	realDir, ok := resolveCursorContainmentPath(dir)
	if !ok {
		return false
	}
	return localpath.Within(resolvedTarget, realDir)
}

func pathStrictlyWithinDir(target, dir string) bool {
	if target == "" || dir == "" {
		return false
	}
	realTarget, ok := resolveCursorContainmentPath(target)
	if !ok {
		return false
	}
	return pathWithinCanonicalDir(realTarget, dir)
}

func hasRemainingPathComponent(pending []string) bool {
	for _, seg := range pending {
		if seg != "" {
			return true
		}
	}
	return false
}

// resolveCursorContainmentPath walks raw component-by-component, following symlinks and Windows
// directory junctions before applying ".." segments so lexical cleanup never disagrees with the OS
// target. Once a component does not exist on disk, any subsequent ".." fails closed rather than
// collapsing across an unresolved path. Link loops, non-directory traversal, unreadable components,
// and NUL bytes also fail closed.
func resolveCursorContainmentPath(raw string) (string, bool) {
	if raw == "" || strings.ContainsRune(raw, 0) {
		return "", false
	}
	p := raw
	if runtime.GOOS == "windows" {
		norm, ok := localpath.NormalizeWinLinkTarget(p)
		if !ok {
			return "", false
		}
		p = norm
	}
	if !filepath.IsAbs(p) {
		wd, err := os.Getwd()
		if err != nil {
			return "", false
		}
		if runtime.GOOS == "windows" && localpath.IsWinDriveRooted(p) {
			vol := filepath.VolumeName(wd)
			if vol == "" {
				return "", false
			}
			p = vol + p
		} else {
			p = wd + string(filepath.Separator) + p
		}
	}
	vol := filepath.VolumeName(p)
	done := vol + string(filepath.Separator)
	pending := localpath.SplitPath(p[len(vol):])
	links := 0
	unresolved := false
	for len(pending) > 0 {
		c := pending[0]
		pending = pending[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			if unresolved {
				return "", false
			}
			done = filepath.Dir(done)
			continue
		}
		if unresolved {
			done = filepath.Join(done, c)
			continue
		}
		next := filepath.Join(done, c)
		if runtime.GOOS == "windows" && strings.Contains(c, "~") {
			next = localpath.LongPath(next)
		}
		st, err := os.Lstat(next)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				unresolved = true
				done = next
				continue
			}
			return "", false
		}
		target, isLink, err := localpath.ReadPathLink(next, st, len(pending) == 0)
		if err != nil {
			return "", false
		}
		if isLink {
			if links++; links > localpath.MaxLinks {
				return "", false
			}
			if filepath.IsAbs(target) {
				if runtime.GOOS == "windows" {
					normTarget, ok := localpath.NormalizeWinLinkTarget(target)
					if !ok {
						return "", false
					}
					target = normTarget
				}
				v := filepath.VolumeName(target)
				done, target = v+string(filepath.Separator), target[len(v):]
			} else if runtime.GOOS == "windows" && localpath.IsWinDriveRooted(target) {
				done = filepath.VolumeName(done) + string(filepath.Separator)
			}
			pending = append(localpath.SplitPath(target), pending...)
			continue
		}
		if !st.IsDir() && hasRemainingPathComponent(pending) {
			return "", false
		}
		done = next
	}
	return filepath.Clean(localpath.StripWinExtendedPath(done)), true
}

func cursorCLIRulesMatch(rules []string, toolName string, toolInput json.RawMessage, cwd, home string, requireAllSegments bool) bool {
	if len(rules) == 0 {
		return false
	}
	lowerTool := strings.ToLower(strings.TrimSpace(toolName))
	if lowerTool == "bash" {
		cmd := cursorACPExtractBashCommand(toolInput)
		if cmd == "" {
			return false
		}
		return cursorCLIShellRulesMatch(rules, unwrapShell(cmd), requireAllSegments)
	}

	for _, rawRule := range rules {
		kind, arg, ok := parseCursorCLIRule(rawRule)
		if !ok {
			continue
		}
		switch kind {
		case "read":
			if lowerTool != "read" && lowerTool != "search" && lowerTool != "grep" && lowerTool != "glob" {
				continue
			}
			p := resolveCursorACPPath(cursorACPInputPath(toolInput), cwd, home)
			if p != "" && cursorCLIPathPatternMatch(arg, p, cwd, home) {
				return true
			}
		case "write", "edit":
			if lowerTool != "edit" && lowerTool != "write" && lowerTool != "multiedit" && lowerTool != "notebookedit" && lowerTool != "delete" {
				continue
			}
			p := resolveCursorACPPath(cursorACPInputPath(toolInput), cwd, home)
			if p != "" && cursorCLIPathPatternMatch(arg, p, cwd, home) {
				return true
			}
		case "webfetch":
			if lowerTool != "webfetch" {
				continue
			}
			if arg == "*" || cursorCLIWebPatternMatch(arg, toolInput) {
				return true
			}
		case "websearch":
			if lowerTool != "websearch" {
				continue
			}
			if arg == "*" || cursorCLIWebPatternMatch(arg, toolInput) {
				return true
			}
		case "mcp":
			if !strings.HasPrefix(lowerTool, "mcp__") && lowerTool != "mcp" {
				continue
			}
			if arg == "*" || strings.EqualFold(arg, toolName) || strings.EqualFold(arg, strings.TrimPrefix(toolName, "mcp__")) {
				return true
			}
		}
	}
	return false
}

func cursorCLIShellRulesMatch(rules []string, cmd string, requireAllSegments bool) bool {
	var patterns []string
	for _, rawRule := range rules {
		kind, arg, ok := parseCursorCLIRule(rawRule)
		if ok && kind == "shell" && arg != "" {
			patterns = append(patterns, arg)
		}
	}
	if len(patterns) == 0 {
		return false
	}
	segs, ok := shellcmd.Split(cmd)
	if !ok || len(segs) == 0 {
		if !requireAllSegments {
			// For deny rules, fall back to direct text match even on complex syntax.
			for _, pat := range patterns {
				if cursorCLIShellPatternMatch(pat, strings.TrimSpace(cmd)) {
					return true
				}
			}
		}
		return false
	}
	for _, seg := range segs {
		if requireAllSegments {
			if len(seg.Words) == 0 || seg.Subst || seg.ArgSubst || len(seg.Nested) > 0 || strings.TrimSpace(seg.Redirect) != "" {
				return false
			}
			if shellcmd.CommandIndex(seg.Words, map[string]string{}) != 0 {
				return false
			}
		}
		segText := strings.TrimSpace(strings.Join(seg.Words, " "))
		matched := false
		for _, pat := range patterns {
			if cursorCLIShellPatternMatch(pat, segText) {
				matched = true
				break
			}
		}
		if requireAllSegments && !matched {
			return false
		}
		if !requireAllSegments && matched {
			return true
		}
	}
	return requireAllSegments
}

func parseCursorCLIRule(raw string) (kind, arg string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}
	open := strings.IndexByte(s, '(')
	if open <= 0 || !strings.HasSuffix(s, ")") {
		return "", "", false
	}
	kind = strings.ToLower(strings.TrimSpace(s[:open]))
	arg = strings.TrimSpace(s[open+1 : len(s)-1])
	if kind == "" || arg == "" {
		return "", "", false
	}
	return kind, arg, true
}

func cursorCLIShellPatternMatch(pattern, segText string) bool {
	pat := strings.TrimSpace(pattern)
	seg := strings.TrimSpace(segText)
	if pat == "" || seg == "" {
		return false
	}
	if pat == "*" {
		return true
	}
	// Normalize Claude/Cursor wildcard forms like "git:*" or "git *".
	if prefix, ok := strings.CutSuffix(pat, ":*"); ok {
		prefix = strings.TrimSpace(prefix)
		return seg == prefix || strings.HasPrefix(seg, prefix+" ")
	}
	if prefix, ok := strings.CutSuffix(pat, " *"); ok {
		prefix = strings.TrimSpace(prefix)
		return seg == prefix || strings.HasPrefix(seg, prefix+" ")
	}
	if strings.ContainsAny(pat, "*?") {
		matched, err := path.Match(pat, seg)
		return err == nil && matched
	}
	// Exact command or command-prefix token match: "ls" matches "ls" and "ls -la", NOT "lsof".
	return seg == pat || strings.HasPrefix(seg, pat+" ")
}

func cursorCLIPathPatternMatch(pattern, absPath, cwd, home string) bool {
	pat := strings.TrimSpace(pattern)
	if pat == "" || absPath == "" {
		return false
	}
	if pat == "*" || pat == "**" {
		return true
	}
	pat = proto.ExpandHome(pat, home)
	if !filepath.IsAbs(pat) && cwd != "" {
		pat = filepath.Join(cwd, pat)
	}
	slashPath := filepath.ToSlash(filepath.Clean(absPath))
	slashPat := filepath.ToSlash(pat)
	if strings.HasSuffix(slashPat, "/**") {
		base := strings.TrimSuffix(slashPat, "/**")
		return slashPath == base || strings.HasPrefix(slashPath, base+"/")
	}
	if strings.HasSuffix(slashPat, "/*") {
		base := strings.TrimSuffix(slashPat, "/*")
		return path.Dir(slashPath) == base
	}
	if strings.ContainsAny(slashPat, "*?") {
		matched, err := path.Match(slashPat, slashPath)
		return err == nil && matched
	}
	return slashPath == filepath.ToSlash(filepath.Clean(pat))
}

func cursorCLIWebPatternMatch(pattern string, toolInput json.RawMessage) bool {
	var m agentjson.Object
	if json.Unmarshal(toolInput, &m) != nil {
		return false
	}
	targetKey, target := "", ""
	for _, k := range []string{"url", "domain", "query"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			targetKey, target = k, strings.TrimSpace(v)
			break
		}
	}
	if target == "" {
		return false
	}
	pat := strings.TrimSpace(pattern)
	if pat == "" {
		return false
	}
	if rest, ok := strings.CutPrefix(strings.ToLower(pat), "domain:"); ok {
		if targetKey == "query" {
			return false
		}
		targetURL, ok := parseCursorCLIWebTarget(targetKey, target)
		if !ok {
			return false
		}
		return cursorCLIDomainMatch(strings.TrimSpace(rest), targetURL.Hostname())
	}
	if targetKey == "query" {
		if strings.ContainsAny(pat, "*?") {
			matched, err := path.Match(strings.ToLower(pat), strings.ToLower(target))
			return err == nil && matched
		}
		return strings.EqualFold(pat, target) || strings.Contains(strings.ToLower(target), strings.ToLower(pat))
	}
	targetURL, ok := parseCursorCLIWebTarget(targetKey, target)
	if !ok {
		return false
	}
	return cursorCLIURLPatternMatch(pat, targetURL)
}

func parseCursorCLIWebTarget(key, raw string) (*url.URL, bool) {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return nil, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return nil, false
		}
	}
	// Reject backslashes in the authority component to prevent parser-differential host spoofing.
	authPart := raw
	if idx := strings.Index(raw, "://"); idx >= 0 {
		authPart = raw[idx+3:]
	}
	if sep := strings.IndexAny(authPart, "/?#"); sep >= 0 {
		authPart = authPart[:sep]
	}
	if strings.ContainsRune(authPart, '\\') {
		return nil, false
	}

	if key == "domain" && !strings.Contains(raw, "://") {
		u, err := url.Parse("https://" + raw)
		if err != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
			return nil, false
		}
		if u.Port() != "" && !validCursorCLIPort(u.Port()) {
			return nil, false
		}
		u.Scheme = ""
		return u, true
	}

	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return nil, false
		}
		if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
			return nil, false
		}
		if u.Port() != "" && !validCursorCLIPort(u.Port()) {
			return nil, false
		}
		return u, true
	}

	if strings.HasPrefix(raw, "/") {
		return nil, false
	}
	if u0, err := url.Parse(raw); err == nil && u0.Scheme != "" {
		// Reject non-HTTP opaque schemes such as javascript:, data:, file:, mailto:.
		// Only allow host:port[/...] where the opaque prefix is a numeric port.
		portPart := u0.Opaque
		if sep := strings.IndexAny(portPart, "/?#"); sep >= 0 {
			portPart = portPart[:sep]
		}
		if !validCursorCLIPort(portPart) {
			return nil, false
		}
	}
	u, err := url.Parse("https://" + raw)
	if err != nil || u.Hostname() == "" {
		return nil, false
	}
	if u.Port() != "" && !validCursorCLIPort(u.Port()) {
		return nil, false
	}
	u.Scheme = ""
	return u, true
}

func validCursorCLIPort(port string) bool {
	if port == "" {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func cursorCLIEffectivePort(scheme, port string) string {
	if port != "" {
		if n, err := strconv.Atoi(port); err == nil && n >= 1 && n <= 65535 {
			return strconv.Itoa(n)
		}
		return ""
	}
	switch strings.ToLower(scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

func cursorCLIDomainMatch(patternDomain, targetHost string) bool {
	pat := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(patternDomain), "."))
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(targetHost), "."))
	if strings.HasPrefix(pat, "[") && strings.HasSuffix(pat, "]") {
		pat = pat[1 : len(pat)-1]
	}
	if pat == "" || host == "" || strings.HasPrefix(host, ".") || strings.Contains(host, "..") || strings.ContainsAny(pat, "/?#@ \t\r\n") {
		return false
	}
	if strings.ContainsRune(pat, ':') && net.ParseIP(pat) == nil {
		return false
	}
	if strings.HasPrefix(pat, "*.") {
		base := strings.TrimPrefix(pat, "*.")
		if base == "" || strings.ContainsAny(base, "*?") {
			return false
		}
		return strings.HasSuffix(host, "."+base)
	}
	if strings.ContainsAny(pat, "*?") {
		pLabels := strings.Split(pat, ".")
		hLabels := strings.Split(host, ".")
		if len(pLabels) != len(hLabels) {
			return false
		}
		for i := range pLabels {
			if pLabels[i] == "" {
				return false
			}
			matched, err := path.Match(pLabels[i], hLabels[i])
			if err != nil || !matched {
				return false
			}
		}
		return true
	}
	if host == pat {
		return true
	}
	return net.ParseIP(pat) == nil && strings.HasSuffix(host, "."+pat)
}

func cursorCLICleanURLPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return path.Clean(p)
}

func cursorCLIURLPatternMatch(pat string, targetURL *url.URL) bool {
	if !strings.Contains(pat, "://") && !strings.ContainsAny(pat, "/?#") {
		if host, port, err := net.SplitHostPort(pat); err == nil && host != "" && port != "" {
			if !validCursorCLIPort(port) {
				return false
			}
			gotPort := cursorCLIEffectivePort(targetURL.Scheme, targetURL.Port())
			return cursorCLIDomainMatch(host, targetURL.Hostname()) && gotPort == cursorCLIEffectivePort("", port)
		}
		return cursorCLIDomainMatch(pat, targetURL.Hostname())
	}

	hasScheme := strings.Contains(pat, "://")
	parsePat := pat
	if !hasScheme {
		parsePat = "https://" + pat
	}
	pu, err := url.Parse(parsePat)
	if err != nil || pu.Hostname() == "" {
		return false
	}
	if hasScheme {
		if !strings.EqualFold(pu.Scheme, "http") && !strings.EqualFold(pu.Scheme, "https") {
			return false
		}
		if !strings.EqualFold(pu.Scheme, targetURL.Scheme) {
			return false
		}
	}
	if strings.ContainsAny(pu.Hostname(), "*?") {
		if !cursorCLIDomainMatch(pu.Hostname(), targetURL.Hostname()) {
			return false
		}
	} else {
		pHost := strings.TrimSuffix(pu.Hostname(), ".")
		tHost := strings.TrimSuffix(targetURL.Hostname(), ".")
		if !strings.EqualFold(pHost, tHost) {
			return false
		}
	}
	gotPort := cursorCLIEffectivePort(targetURL.Scheme, targetURL.Port())
	if pu.Port() != "" {
		wantPort := cursorCLIEffectivePort("", pu.Port())
		if wantPort == "" || gotPort != wantPort {
			return false
		}
	} else if hasScheme {
		wantPort := cursorCLIEffectivePort(pu.Scheme, "")
		if gotPort != wantPort {
			return false
		}
	}

	tPath := cursorCLICleanURLPath(targetURL.Path)
	if (pu.Path != "" && pu.Path != "/") || pu.RawQuery != "" {
		switch {
		case (strings.HasSuffix(pu.Path, "/**") || strings.HasSuffix(pu.Path, "/*")) && !strings.ContainsAny(strings.TrimSuffix(strings.TrimSuffix(pu.Path, "/**"), "/*"), "*?"):
			prefix := strings.TrimSuffix(strings.TrimSuffix(pu.Path, "/**"), "/*")
			base := cursorCLICleanURLPath(prefix)
			if base != "/" && tPath != base && !strings.HasPrefix(tPath, base+"/") {
				return false
			}
		case strings.ContainsAny(pu.Path, "*?"):
			pPath := cursorCLICleanURLPath(pu.Path)
			matched, err := path.Match(pPath, tPath)
			if err != nil || !matched {
				return false
			}
		default:
			pPath := cursorCLICleanURLPath(pu.Path)
			if pPath != "/" && tPath != pPath && !strings.HasPrefix(tPath, pPath+"/") {
				return false
			}
		}
	}
	if pu.RawQuery != "" && targetURL.RawQuery != pu.RawQuery {
		return false
	}
	return true
}

func cursorACPFileRuleScope(toolInput json.RawMessage, cwd, home string) string {
	rawPath := cursorACPInputPath(toolInput)
	if rawPath == "" {
		return ""
	}
	absPath := resolveCursorACPPath(rawPath, cwd, home)
	if absPath == "" {
		return ""
	}
	normalized, err := json.Marshal(map[string]string{"file_path": absPath})
	if err != nil {
		return ""
	}
	return runtimeFileRuleScope(normalized, home)
}
