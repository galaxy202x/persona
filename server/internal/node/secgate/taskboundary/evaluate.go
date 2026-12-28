package taskboundary

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// Decision is the deterministic outcome of evaluating structured task boundary constraints
// against a single tool call. Fields stay unexported to keep library records encapsulated.
type Decision struct {
	denied  bool
	code    string
	subject string
	reason  string
}

// Denied reports whether the tool call must be refused before execution.
func (d Decision) Denied() bool { return d.denied }

// Code returns the machine-readable refusal category (empty when allowed).
func (d Decision) Code() string { return d.code }

// Subject returns the offending tool, command, or path target.
func (d Decision) Subject() string { return d.subject }

// Reason returns the model-facing explanation for a refusal.
func (d Decision) Reason() string { return d.reason }

func deny(code, subject, detail string) Decision {
	subject = clipSubject(subject)
	return Decision{
		denied:  true,
		code:    code,
		subject: subject,
		reason:  fmt.Sprintf("Blocked by task boundary_constraints (%s): %s", code, detail),
	}
}

func clipSubject(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		return strings.ToValidUTF8(s[:200], "") + "..."
	}
	return s
}

// Evaluate checks toolName and toolInput against bc. Inactive constraints always allow.
// Active constraints are re-validated fail-closed and enforced in strict conjunction.
func Evaluate(
	bc *proto.BoundaryConstraints,
	home, sessionCwd, execCwd, toolName, mcpServer string,
	toolInput json.RawMessage,
	explicitPaths []string,
	external readonlycmd.ExternalClassifier,
	stateDirs ...string,
) Decision {
	if !bc.Active() {
		return Decision{}
	}
	norm, err := bc.Normalize()
	if err != nil {
		return deny("invalid_boundary", toolName, fmt.Sprintf("invalid boundary configuration (%v); refusing fail-closed", err))
	}
	if !norm.Active() {
		return Decision{}
	}

	effectiveCwd := cmp.Or(strings.TrimSpace(execCwd), strings.TrimSpace(sessionCwd))
	if matched, ok := matchDeniedTool(norm.DeniedTools, toolName, mcpServer); ok {
		return deny("denied_tool", matched, fmt.Sprintf("tool %q is listed in denied_tools", matched))
	}

	if norm.NoFileWrites {
		if d := checkNoFileWrites(toolName, mcpServer, toolInput, explicitPaths, effectiveCwd, external, stateDirs...); d.Denied() {
			return d
		}
	} else if len(norm.WritableRoots) > 0 {
		if d := checkWritableRoots(norm.WritableRoots, home, sessionCwd, effectiveCwd, toolName, mcpServer, toolInput, explicitPaths, external, stateDirs...); d.Denied() {
			return d
		}
	}

	if norm.NoGitPushMerge {
		if d := checkNoGitPushMerge(toolName, mcpServer, toolInput); d.Denied() {
			return d
		}
	}

	if norm.NoOutwardSend {
		if d := checkNoOutwardSend(toolName, mcpServer, toolInput, effectiveCwd, external); d.Denied() {
			return d
		}
	}

	return Decision{}
}

// CheckTransferPath enforces bc (no_file_writes and writable_roots) on a receiving-side
// file-transfer destination path after resolving existing ancestor symlinks via writeboundary.
func CheckTransferPath(bc *proto.BoundaryConstraints, home, sessionCwd, targetPath string) Decision {
	if !bc.Active() {
		return Decision{}
	}
	norm, err := bc.Normalize()
	if err != nil {
		return deny("invalid_boundary", targetPath, fmt.Sprintf("invalid boundary configuration (%v); refusing fail-closed", err))
	}
	if !norm.Active() {
		return Decision{}
	}
	if norm.NoFileWrites {
		return deny("no_file_writes", targetPath, "file transfer write is forbidden under no_file_writes")
	}
	if len(norm.WritableRoots) == 0 {
		return Decision{}
	}
	resolvedRoots, ok := resolveConfiguredRoots(norm.WritableRoots, home, sessionCwd)
	if !ok {
		return deny("writable_roots", targetPath, "configured writable_roots could not be resolved safely; refusing fail-closed")
	}
	wb := writeboundary.New(writeboundary.ModeEnforce, home, resolvedRoots)
	if d := wb.CheckPaths(sessionCwd, []string{targetPath}); d.Action() != writeboundary.Allow {
		return deny("writable_roots", cmp.Or(d.Target(), targetPath), fmt.Sprintf("file transfer target %q is outside allowed writable_roots", cmp.Or(d.Target(), targetPath)))
	}
	return Decision{}
}

func matchDeniedTool(denied []string, toolName, mcpServer string) (string, bool) {
	if len(denied) == 0 {
		return "", false
	}
	candidates := normalizedToolCandidates(toolName, mcpServer)
	for _, cand := range candidates {
		for _, rule := range denied {
			if cand == rule || strings.ReplaceAll(cand, "-", "_") == strings.ReplaceAll(rule, "-", "_") {
				return cand, true
			}
		}
	}
	return "", false
}

func normalizedToolCandidates(toolName, mcpServer string) []string {
	raw := strings.ToLower(strings.TrimSpace(toolName))
	if raw == "" {
		return nil
	}
	out := []string{raw}
	if id := strings.ToLower(strings.TrimSpace(compat.MCPToolIdentity(toolName))); id != "" && !slices.Contains(out, id) {
		out = append(out, id)
	}
	srv := strings.ToLower(strings.TrimSpace(mcpServer))
	if strings.HasPrefix(raw, "mcp__") {
		if rest := strings.TrimPrefix(raw, "mcp__"); rest != "" {
			if srv != "" {
				if after, ok := strings.CutPrefix(rest, srv+"__"); ok && after != "" && !slices.Contains(out, after) {
					out = append(out, after)
				}
			}
			if _, after, ok := strings.Cut(rest, "__"); ok && after != "" && !slices.Contains(out, after) {
				out = append(out, after)
			}
			if idx := strings.LastIndex(rest, "__"); idx > 0 {
				if tail := rest[idx+2:]; tail != "" && !slices.Contains(out, tail) {
					out = append(out, tail)
				}
			}
		}
	}
	if srv != "" {
		joined := "mcp__" + srv + "__" + raw
		if !slices.Contains(out, joined) {
			out = append(out, joined)
		}
	}
	return out
}

func isFileWriteTool(name string) bool {
	if writeboundary.ToolKind(name) == "file" {
		return true
	}
	switch strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_") {
	case "file_change", "patch", "delete_file", "remove_file", "move_file", "rename_file", "create_file", "append_file", "mkdir":
		return true
	default:
		return false
	}
}

func isShellTool(name string) bool {
	return writeboundary.ToolKind(name) == "shell"
}

func isPowerShellTool(name string) bool {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_") == "powershell"
}

func matchesFileWriteTool(toolName, mcpServer string) bool {
	return slices.ContainsFunc(normalizedToolCandidates(toolName, mcpServer), isFileWriteTool)
}

func matchesShellTool(toolName, mcpServer string) bool {
	return slices.ContainsFunc(normalizedToolCandidates(toolName, mcpServer), isShellTool)
}

func matchesPowerShellTool(toolName, mcpServer string) bool {
	return slices.ContainsFunc(normalizedToolCandidates(toolName, mcpServer), isPowerShellTool)
}

func isApplyPatchTool(toolName, mcpServer string) bool {
	return slices.ContainsFunc(normalizedToolCandidates(toolName, mcpServer), func(name string) bool {
		return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_") == "apply_patch"
	})
}

func extractShellCommand(raw json.RawMessage) (string, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return "", false
	}
	for _, key := range []string{"command", "cmd", "CommandLine", "command_line", "commandLine", "script"} {
		if val, ok := fields[key]; ok {
			var s string
			if json.Unmarshal(val, &s) == nil && strings.TrimSpace(s) != "" {
				return s, true
			}
			var argv []string
			if json.Unmarshal(val, &argv) == nil && len(argv) == 3 && (argv[1] == "-c" || argv[1] == "-lc") && strings.TrimSpace(argv[2]) != "" {
				switch path.Base(argv[0]) {
				case "sh", "bash", "zsh":
					return argv[2], true
				}
			}
		}
	}
	return "", false
}

func marshalBashCommand(cmd string) json.RawMessage {
	b, _ := json.Marshal(struct {
		Command string `json:"command"`
	}{Command: cmd})
	return b
}

func checkNoFileWrites(
	toolName, mcpServer string,
	toolInput json.RawMessage,
	explicitPaths []string,
	cwd string,
	external readonlycmd.ExternalClassifier,
	stateDirs ...string,
) Decision {
	if len(explicitPaths) > 0 || matchesFileWriteTool(toolName, mcpServer) {
		return deny("no_file_writes", toolName, fmt.Sprintf("file write tool %q is forbidden", toolName))
	}
	if !matchesShellTool(toolName, mcpServer) {
		return Decision{}
	}
	if matchesPowerShellTool(toolName, mcpServer) {
		return deny("no_file_writes", toolName, "PowerShell cannot be proven non-writing under no_file_writes")
	}
	cmd, ok := extractShellCommand(toolInput)
	if !ok {
		return deny("no_file_writes", toolName, "missing or unreadable shell command refused fail-closed")
	}
	verdict := readonlycmd.EvaluateForDispatch(marshalBashCommand(cmd), cwd, external, stateDirs...)
	if !verdict.Allowed {
		return deny("no_file_writes", cmp.Or(verdict.Subject, toolName), fmt.Sprintf("shell command cannot be proven non-writing (%s)", cmp.Or(verdict.Code, "write_denied")))
	}
	return Decision{}
}

func resolveConfiguredRoots(roots []string, home, sessionCwd string) ([]string, bool) {
	if len(roots) == 0 {
		return nil, false
	}
	canonical := make([]string, 0, len(roots))
	for _, root := range roots {
		var entry string
		switch {
		case filepath.IsAbs(root) || strings.HasPrefix(root, "~/"):
			entry = root
		default:
			if !filepath.IsAbs(sessionCwd) {
				return nil, false
			}
			if root == "." {
				entry = sessionCwd
			} else {
				entry = filepath.Join(sessionCwd, filepath.FromSlash(root))
			}
		}
		resolved := writeboundary.CanonicalRoots(home, []string{entry})
		if len(resolved) != 1 {
			// Fail closed if any individual configured root cannot be canonicalized to a valid directory.
			return nil, false
		}
		if !slices.Contains(canonical, resolved[0]) {
			canonical = append(canonical, resolved[0])
		}
	}
	return canonical, len(canonical) > 0
}

func checkWritableRoots(
	roots []string,
	home, sessionCwd, execCwd, toolName, mcpServer string,
	toolInput json.RawMessage,
	explicitPaths []string,
	external readonlycmd.ExternalClassifier,
	stateDirs ...string,
) Decision {
	resolvedRoots, ok := resolveConfiguredRoots(roots, home, sessionCwd)
	if !ok {
		return deny("writable_roots", toolName, "configured writable_roots could not be resolved safely; refusing fail-closed")
	}
	wb := writeboundary.New(writeboundary.ModeEnforce, home, resolvedRoots)

	if len(explicitPaths) > 0 {
		d := wb.CheckPaths(execCwd, explicitPaths)
		if d.Action() != writeboundary.Allow {
			return deny("writable_roots", cmp.Or(d.Target(), toolName), fmt.Sprintf("path %q is outside allowed writable_roots", cmp.Or(d.Target(), toolName)))
		}
		return Decision{}
	}

	if matchesFileWriteTool(toolName, mcpServer) {
		paths, ok := extractFileToolPaths(toolName, mcpServer, toolInput)
		if !ok || len(paths) == 0 {
			return deny("writable_roots", toolName, "could not verify write target paths; refusing fail-closed")
		}
		d := wb.CheckPaths(execCwd, paths)
		if d.Action() != writeboundary.Allow {
			return deny("writable_roots", cmp.Or(d.Target(), toolName), fmt.Sprintf("write target %q is outside allowed writable_roots", cmp.Or(d.Target(), toolName)))
		}
		return Decision{}
	}

	if !matchesShellTool(toolName, mcpServer) {
		return Decision{}
	}
	if matchesPowerShellTool(toolName, mcpServer) {
		return deny("writable_roots", toolName, "PowerShell writes cannot be verified against writable_roots")
	}
	cmd, ok := extractShellCommand(toolInput)
	if !ok {
		return deny("writable_roots", toolName, "missing or unreadable shell command refused fail-closed")
	}
	if verdict := readonlycmd.EvaluateForDispatch(marshalBashCommand(cmd), execCwd, external, stateDirs...); verdict.Allowed {
		return Decision{}
	}
	if subject, ok := checkShellWritableRoots(cmd, execCwd, wb); !ok {
		return deny("writable_roots", cmp.Or(subject, toolName), fmt.Sprintf("shell write target %q is outside or unproven for writable_roots", cmp.Or(subject, toolName)))
	}
	return Decision{}
}

func extractFileToolPaths(toolName, mcpServer string, raw json.RawMessage) ([]string, bool) {
	var input map[string]json.RawMessage
	if json.Unmarshal(raw, &input) != nil {
		return nil, false
	}
	if isApplyPatchTool(toolName, mcpServer) {
		for _, field := range []string{"patch", "input", "diff"} {
			if rawPatch, ok := input[field]; ok {
				var patchText string
				if json.Unmarshal(rawPatch, &patchText) == nil && strings.TrimSpace(patchText) != "" {
					paths := extractApplyPatchPaths(patchText)
					return paths, len(paths) > 0
				}
			}
		}
	}
	var paths []string
	if !collectToolPaths(input, &paths, 0) {
		return nil, false
	}
	return paths, len(paths) > 0
}

func extractApplyPatchPaths(patchText string) []string {
	var paths []string
	for _, line := range strings.Split(patchText, "\n") {
		line = strings.TrimRight(line, "\r")
		for _, prefix := range []string{"*** Add File: ", "*** Update File: ", "*** Delete File: ", "*** Move to: "} {
			if rest, ok := strings.CutPrefix(line, prefix); ok {
				p := strings.TrimSpace(rest)
				if p != "" {
					paths = append(paths, p)
				}
			}
		}
	}
	return paths
}

func collectToolPaths(input map[string]json.RawMessage, paths *[]string, depth int) bool {
	if depth > 8 {
		return false
	}
	for _, field := range []string{
		"file_path", "filePath", "FilePath", "path", "Path", "notebook_path", "notebookPath", "NotebookPath",
		"absolute_path", "absolutePath", "AbsolutePath", "target_file", "targetFile", "TargetFile",
		"destination", "dest", "to", "source", "from",
	} {
		if raw, ok := input[field]; ok {
			var p string
			if json.Unmarshal(raw, &p) != nil || strings.TrimSpace(p) == "" {
				return false
			}
			*paths = append(*paths, p)
		}
	}
	for _, field := range []string{"paths", "files", "edits", "changes"} {
		if raw, ok := input[field]; ok {
			var entries []json.RawMessage
			if json.Unmarshal(raw, &entries) != nil {
				return false
			}
			for _, entry := range entries {
				var p string
				if json.Unmarshal(entry, &p) == nil && strings.TrimSpace(p) != "" {
					*paths = append(*paths, p)
					continue
				}
				var obj map[string]json.RawMessage
				if json.Unmarshal(entry, &obj) != nil || !collectToolPaths(obj, paths, depth+1) {
					return false
				}
			}
		}
	}
	return true
}

func checkNoGitPushMerge(toolName, mcpServer string, toolInput json.RawMessage) Decision {
	for _, cand := range normalizedToolCandidates(toolName, mcpServer) {
		if isGitPushMergeToolName(cand) {
			return deny("no_git_push_merge", cand, fmt.Sprintf("tool %q performs git push or merge", cand))
		}
	}
	if !matchesShellTool(toolName, mcpServer) {
		return Decision{}
	}
	if matchesPowerShellTool(toolName, mcpServer) {
		return deny("no_git_push_merge", toolName, "PowerShell cannot be verified for no_git_push_merge")
	}
	cmd, ok := extractShellCommand(toolInput)
	if !ok {
		return deny("no_git_push_merge", toolName, "missing or unreadable shell command refused fail-closed")
	}
	if subject, blocked := checkShellGitPushMerge(cmd); blocked {
		return deny("no_git_push_merge", subject, fmt.Sprintf("shell command %q violates no_git_push_merge", subject))
	}
	return Decision{}
}

func isGitPushMergeToolName(name string) bool {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	switch norm {
	case "git_push", "git_merge", "github_pr_merge", "github_merge_pr", "github_merge_pull_request", "pr_merge":
		return true
	}
	return false
}

func checkNoOutwardSend(toolName, mcpServer string, toolInput json.RawMessage, cwd string, external readonlycmd.ExternalClassifier) Decision {
	for _, cand := range normalizedToolCandidates(toolName, mcpServer) {
		if isOutwardSendToolName(cand) {
			return deny("no_outward_send", cand, fmt.Sprintf("tool %q sends outward messages or external writes", cand))
		}
	}
	if !matchesShellTool(toolName, mcpServer) {
		return Decision{}
	}
	if matchesPowerShellTool(toolName, mcpServer) {
		return deny("no_outward_send", toolName, "PowerShell cannot be verified for no_outward_send")
	}
	cmd, ok := extractShellCommand(toolInput)
	if !ok {
		return deny("no_outward_send", toolName, "missing or unreadable shell command refused fail-closed")
	}
	if subject, blocked := checkShellOutwardSend(cmd, cwd, external); blocked {
		return deny("no_outward_send", subject, fmt.Sprintf("shell command %q violates no_outward_send", subject))
	}
	return Decision{}
}

func isOutwardSendToolName(name string) bool {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	switch norm {
	case "mail_send", "imessage_send", "channel_reply", "larkx_reply", "a2a_send",
		"phone_notify", "notify_user", "outbound_doc_prepare",
		"lark_send", "lark_send_message", "lark_reply", "lark_post",
		"github_pr_create", "github_pr_comment", "github_pr_review", "github_pr_merge",
		"github_issue_create", "github_issue_comment", "github_merge_pr":
		return true
	}
	return false
}
