package nodekit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/nwverse/persona/server/internal/wireids"
)

// CodexThreadConfig sets the shell and compaction defaults shared by start and resume.
func CodexThreadConfig(compactLimit int, compactPrompt string) map[string]any {
	config := map[string]any{
		"shell_environment_policy.inherit":                 "all",
		"shell_environment_policy.ignore_default_excludes": true,
	}
	if compactLimit > 0 {
		config["model_auto_compact_token_limit"] = compactLimit
	}
	if compactPrompt != "" {
		config["compact_prompt"] = compactPrompt
	}
	return config
}

// AssistantMCPEnv pins Persona's socket root for MCP clients that sanitize the
// parent environment. The process key still resolves to this node's conversation.
func AssistantMCPEnv(id, home string) map[string]string {
	env := map[string]string{"PERSONA_ASSISTANT": "1", "PERSONA_SESSION_ID": id}
	if home != "" {
		env["PERSONA_HOME"] = home
	}
	return env
}

// CodexRoutineScope identifies the read-only tool set. Thread config is fixed for the lifetime of the app-server. Changes of
// scope use the same idle-only restart path as other tool-set changes.
func CodexRoutineScope(readOnly, strict bool, role, routine string) string {
	// A manual follow-up can keep the routine's attribution. Only the
	// scheduler's task_execution flag requests its execution privileges.
	if strict && readOnly && role == "routine" {
		return routine
	}
	return ""
}

// CodexRouterSandbox returns the non-write, approval-gated Codex sandbox settings enforced for
// router sessions (no writes, no network egress, and no auto-approved shell execution).
func CodexRouterSandbox() (approval, sandbox string, policy map[string]any) {
	return "untrusted", "read-only", map[string]any{"type": "readOnly", "networkAccess": false}
}

// ApplyCodexRouterTurn sets the non-write, approval-gated approvalPolicy and sandboxPolicy on a
// Codex turn/start RPC map for a router session.
func ApplyCodexRouterTurn(params map[string]any) {
	approval, _, sandboxPolicy := CodexRouterSandbox()
	params["approvalPolicy"], params["sandboxPolicy"] = approval, sandboxPolicy
}

// ApplyRuntimeRouterParams attaches router session_profile and an empty builtin_tools allowlist
// onto runtime start/turn RPC maps when router is active.
func ApplyRuntimeRouterParams(params map[string]any, router bool) {
	if !router || params == nil {
		return
	}
	params[assistantwire.SessionProfileParam] = string(assistantwire.SessionProfileRouter)
	params[assistantwire.BuiltinToolsParam] = []string{}
}

type startOpIDKey struct{}

// WithStartOpID attaches a manager-supplied start op_id to an assistant.send context so runtime
// starts persist the correlation before returning or sending the first turn.
func WithStartOpID(ctx context.Context, opID string) context.Context {
	if strings.TrimSpace(opID) == "" {
		return ctx
	}
	return context.WithValue(ctx, startOpIDKey{}, strings.TrimSpace(opID))
}

// StartOpIDFrom reads the start op_id carried on ctx, or "".
func StartOpIDFrom(ctx context.Context) string {
	opID, _ := ctx.Value(startOpIDKey{}).(string)
	return opID
}

// RecordRouterStartMeta populates node-local router session_profile, start_op_id, and
// router_preassigned_id on a newly started runtime session before persisting state.
func RecordRouterStartMeta(router bool, profile, startOpID, preassigned *string, requestedPreassigned, finalID, opID string) {
	if !router {
		return
	}
	*profile = string(assistantwire.SessionProfileRouter)
	if requestedPreassigned != "" && requestedPreassigned != finalID {
		*preassigned = requestedPreassigned
	}
	if opID != "" && *startOpID == "" {
		*startOpID = opID
	}
}

// RouterMCPAttestation carries node-local session profile identity and start correlation metadata
// applied onto outbound mcp.tools and mcp.call requests.
type RouterMCPAttestation struct {
	profile     assistantwire.SessionProfile
	startOpID   proto.StartOpID
	preassigned wireids.SessionID
}

// NewRouterMCPAttestation builds a RouterMCPAttestation from node-owned router state.
func NewRouterMCPAttestation(router bool, startOpID, preassigned string) RouterMCPAttestation {
	if !router {
		return RouterMCPAttestation{}
	}
	return NewSessionProfileAttestation(string(assistantwire.SessionProfileRouter), true, startOpID, preassigned)
}

// NewSessionProfileAttestation builds a RouterMCPAttestation from node-owned session state,
// preserving any unrecognized non-empty stored profile so the manager fails closed.
func NewSessionProfileAttestation(storedProfile string, router bool, startOpID, preassigned string) RouterMCPAttestation {
	profile := assistantwire.SessionProfile(storedProfile)
	if profile == assistantwire.SessionProfileDefault && router {
		profile = assistantwire.SessionProfileRouter
	}
	if profile == assistantwire.SessionProfileDefault {
		return RouterMCPAttestation{}
	}
	return RouterMCPAttestation{
		profile:     profile,
		startOpID:   proto.StartOpID(strings.TrimSpace(startOpID)),
		preassigned: wireids.SessionID(strings.TrimSpace(preassigned)),
	}
}

// ApplyQuery overwrites session profile attestation fields on q from node-owned state.
func (a RouterMCPAttestation) ApplyQuery(q *assistantwire.MCPToolsQuery) {
	if q == nil {
		return
	}
	if a.profile == assistantwire.SessionProfileDefault {
		q.SessionProfile, q.RouterStartOpID, q.RouterPreassignedSession = "", "", ""
		return
	}
	q.SessionProfile = a.profile
	q.RouterStartOpID = a.startOpID
	q.RouterPreassignedSession = a.preassigned
}

// ApplyCallParams overwrites session profile attestation fields on an outbound mcp.call RPC map
// from authoritative node-local state so callers cannot forge or strip profile isolation.
func (a RouterMCPAttestation) ApplyCallParams(params map[string]any, active bool) {
	if params == nil {
		return
	}
	delete(params, assistantwire.SessionProfileParam)
	delete(params, assistantwire.RouterStartOpIDParam)
	delete(params, assistantwire.RouterPreassignedSessionParam)
	if !active || a.profile == assistantwire.SessionProfileDefault {
		return
	}
	params[assistantwire.SessionProfileParam] = string(a.profile)
	if a.startOpID != "" {
		params[assistantwire.RouterStartOpIDParam] = a.startOpID
	}
	if a.preassigned != "" {
		params[assistantwire.RouterPreassignedSessionParam] = a.preassigned
	}
}

// DecodeRuntimeStartReply decodes a runtime session.start JSON reply into its Session and
// explicit router_isolated attestation flag.
func DecodeRuntimeStartReply(raw json.RawMessage) (proto.Session, bool, error) {
	var res struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return proto.Session{}, false, err
	}
	return res.Session, ResponseRouterIsolated(raw), nil
}

// ApplyRuntimePostSendState updates node-local policy, prompt, role, and router profile fields
// after a runtime turn succeeds.
func ApplyRuntimePostSendState(
	supportsPolicy, router, roleKnown bool,
	policy, style, customPrompt string,
	role assistantwire.SupervisionRole,
	curPolicy, curStyle, curPrompt *string,
	curRole *assistantwire.SupervisionRole,
	curProfile *string,
) {
	if supportsPolicy {
		*curPolicy, *curStyle, *curPrompt = policy, style, customPrompt
		if roleKnown {
			*curRole = role
		}
	}
	if router {
		*curProfile = string(assistantwire.SessionProfileRouter)
	}
}

// ResponseRouterIsolated reports whether a runtime session.start or session.send JSON reply
// explicitly confirms router_isolated: true (either at the top level or on session.router_isolated).
func ResponseRouterIsolated(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var resp struct {
		RouterIsolated bool `json:"router_isolated"`
		Session        struct {
			RouterIsolated bool `json:"router_isolated"`
		} `json:"session"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return false
	}
	return resp.RouterIsolated || resp.Session.RouterIsolated
}

// CheckRouterStartResponse validates a runtime session.start reply for a router session,
// failing closed if permission_mode escalated or router_isolated was not confirmed.
func CheckRouterStartResponse(router, routerIsolated bool, permMode string) error {
	if !router {
		return nil
	}
	if permMode != "" && permMode != proto.ModeDefault {
		return &rpc.Error{
			Code:    assistantwire.CodeRouterPermissionUnsupported,
			Message: "router session escalated permission mode",
		}
	}
	if !routerIsolated {
		return &rpc.Error{
			Code:    assistantwire.CodeRouterRuntimeUnsupported,
			Message: "runtime did not confirm router isolation on session.start",
		}
	}
	return nil
}

// CheckRouterSendResponse validates a runtime session.send reply for a router session,
// failing closed if permission_mode escalated or router_isolated was not confirmed.
func CheckRouterSendResponse(permissionMode string, isolated bool) error {
	if permissionMode != "" && permissionMode != proto.ModeDefault {
		return &rpc.Error{
			Code:    assistantwire.CodeRouterPermissionUnsupported,
			Message: "router runtime session escalated permission mode",
		}
	}
	if !isolated {
		return &rpc.Error{
			Code:    assistantwire.CodeRouterRuntimeUnsupported,
			Message: "router runtime session did not confirm router isolation",
		}
	}
	return nil
}

// CodexRouterApproval decides Codex app-server approval requests for a router session.
// Persona MCP tool calls are accepted so Persona's manager-side tool_visibility allowlist
// remains the single authority; built-in commands, file edits, extra permissions, and
// non-Persona MCP servers are declined fail-closed without prompting the user.
func CodexRouterApproval(method, serverName, approvalKind string) (res any, denyMsg string, handled bool) {
	switch method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		return map[string]any{"decision": "decline"}, RouterToolDeniedMessage, true
	case "item/permissions/requestApproval":
		return map[string]any{"permissions": map[string]any{}, "scope": "turn"}, "", true
	case "mcpServer/elicitation/request":
		if approvalKind != "mcp_tool_call" {
			return map[string]any{"action": "decline", "content": nil, "_meta": nil}, "", true
		}
		if compat.IsMCPServer(serverName) {
			return map[string]any{"action": "accept", "content": map[string]any{}, "_meta": nil}, "", true
		}
		return map[string]any{"action": "decline", "content": nil, "_meta": nil}, RouterToolDeniedMessage, true
	default:
		return nil, "", false
	}
}

// RuntimeCommandOnly reports whether text is a single-line slash command with no attached images.
func RuntimeCommandOnly(text string, images int) bool {
	return images == 0 && !strings.ContainsAny(strings.TrimSpace(text), "\r\n") && RuntimeCommandWord(text) != ""
}

// RuntimeCommandWord returns the lower-cased leading slash command word of text, or "".
func RuntimeCommandWord(text string) string {
	word, _, _ := strings.Cut(strings.TrimSpace(text), " ")
	if len(word) < 2 || word[0] != '/' || !isASCIILetter(rune(word[1])) {
		return ""
	}
	for _, r := range word[2:] {
		if !isASCIILetter(r) && (r < '0' || r > '9') && r != '_' && r != '-' && r != ':' {
			return ""
		}
	}
	return strings.ToLower(word)
}

func isASCIILetter(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' }

// UnwrapShell shortens single-segment sh/bash/zsh -c/-lc command wrappers for display.
func UnwrapShell(cmd string) string {
	segs, ok := shellcmd.Split(cmd)
	if !ok || len(segs) != 1 {
		return cmd
	}
	w := segs[0].Words
	if len(w) == 3 && (w[1] == "-c" || w[1] == "-lc") {
		switch filepath.Base(w[0]) {
		case "sh", "bash", "zsh":
			return w[2]
		}
	}
	return cmd
}

// CodexInteractionID derives a deterministic interaction ID for one Codex approval request.
func CodexInteractionID(session, method, item, approval, server string) string {
	sum := sha256.Sum256([]byte(session + "\x00" + method + "\x00" + item + "\x00" + approval + "\x00" + server))
	return "ix_" + hex.EncodeToString(sum[:])[:16]
}

func CodexAssistantServers(canonicalOnly bool) []string {
	names := []string{"persona"}
	if !canonicalOnly {
		names = append(names, compat.MCPServer)
	}
	return names
}

func CodexAssistantConfig(config map[string]any, servers []string, binary string, env map[string]string, timeout int, routine string) map[string]any {
	for _, server := range servers {
		prefix := "mcp_servers." + server + "."
		config[prefix+"command"] = binary
		config[prefix+"args"] = []string{"mcp"}
		// Codex can reject unannotated calls under read-only + never
		// before the node sees an approval request. Grant only named
		// direct operations on the scoped, built-in server.
		serverEnv := env
		if routine != "" && compat.IsMCPServer(server) {
			serverEnv = make(map[string]string, len(env)+1)
			maps.Copy(serverEnv, env)
			serverEnv[assistantwire.CodexReadonlyRoutineEnv] = "1"
			for _, name := range assistantwire.CodexReadonlyRoutineTools() {
				config[prefix+"tools."+name+".approval_mode"] = "approve"
			}
		}
		config[prefix+"env"] = serverEnv
		config[prefix+"tool_timeout_sec"] = timeout
		config[prefix+"startup_timeout_sec"] = 60
	}
	return config
}

// DefaultMainToolOutput bounds model-visible results in the long-lived main thread.
// Ask the running server so launcher, profile and workspace overrides all win.
// An unsupported or delayed config read leaves the runtime's policy alone.
func DefaultMainToolOutput(ctx context.Context, cwd string, config map[string]any, call func(context.Context, string, any, any) error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var reply struct {
		Config *struct {
			Limit *int `json:"tool_output_token_limit"`
		}
	}
	if err := call(ctx, "config/read", map[string]any{"cwd": cwd}, &reply); err != nil || reply.Config == nil || reply.Config.Limit != nil {
		return
	}
	config["tool_output_token_limit"] = 4096
}

// PrepareScheduledCodex makes the empty start recoverable before the scheduler gets its ID.
// A full read persists paginated history without taking ownership of the thread's title.
func PrepareScheduledCodex(ctx context.Context, raw, model string, call func(context.Context, string, any, any) error, missing func(error) bool, resumable func() bool) error {
	if resumable() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err := call(ctx, "thread/read", map[string]any{"threadId": raw, "includeTurns": true}, nil)
	// Some versions save the rollout but cannot list turns until a settings event.
	// As in terminal startup, reapply only the active model on that specific failure.
	if err != nil && (!missing(err) || !strings.Contains(err.Error(), "list_turns") || model == "") {
		return err
	}
	if !resumable() {
		return errors.New("Codex did not persist the scheduled thread for resume")
	}
	if err != nil {
		return call(ctx, "thread/settings/update", map[string]any{"threadId": raw, "model": model}, nil)
	}
	return nil
}

// RetryCodexResume retries only a writer conflict before dispatch. Never retry turn/start.
func RetryCodexResume(ctx context.Context, err error, conflict func(error) error, resume func(context.Context) error) error {
	busy := conflict(err)
	if busy == nil {
		return err
	}
	retry, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for _, delay := range [...]time.Duration{100 * time.Millisecond, 200 * time.Millisecond} {
		select {
		case <-retry.Done():
			return busy
		case <-time.After(delay):
		}
		err = resume(retry)
		if busy = conflict(err); busy == nil {
			return err
		}
	}
	return busy
}

// CodexBackgroundTasks reads an explicit inventory. An absent list cannot attest that the thread is idle.
func CodexBackgroundTasks(ctx context.Context, thread string, call func(context.Context, string, any, any) error) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if thread == "" {
		return nil, errors.New("no Codex thread for background inventory")
	}
	var res struct {
		Data *[]*struct {
			Command string `json:"command"`
		} `json:"data"`
	}
	if err := call(ctx, "thread/backgroundTerminals/list", map[string]any{"threadId": thread}, &res); err != nil {
		return nil, err
	}
	if res.Data == nil {
		return nil, errors.New("Codex background inventory is missing")
	}
	tasks := make([]string, 0, len(*res.Data))
	for _, t := range *res.Data {
		if t == nil {
			return nil, errors.New("Codex background terminal entry is null")
		}
		tasks = append(tasks, "后台命令："+UnwrapShell(t.Command))
	}
	return tasks, nil
}
