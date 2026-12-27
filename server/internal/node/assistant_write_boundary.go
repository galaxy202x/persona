package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

const assistantWriteBoundaryReason = nodeassistant.W122BoundaryReason

func (n *Node) writeBoundaryMain(id string) (sessionState, bool) {
	if n.state == nil || id == "" {
		return sessionState{}, false
	}
	st, _ := n.state.get(n.canonicalAssistantSession(id))
	return st, st.IsMain && st.Origin != originInbox && st.Guest == nil && !st.SegmentRetired && !n.isRemoteRuntimeSession(id)
}

func (n *Node) writeBoundaryRoots(cfg proto.AssistantWriteBoundary, cwd string) []string {
	return nodeassistant.W122BoundaryRoots(n.assistantDirOf(".persona/assistant"), cfg, cwd, n.memoryDir(cwd))
}

func withWriteBoundaryVouched(ctx context.Context) context.Context {
	return nodeassistant.W122BoundaryWithVouched(ctx)
}

func (n *Node) codexBoundaryApplies(ctx context.Context, launched proto.AssistantWriteBoundary) bool {
	cfg, known := n.assistantLarkKnown(ctx)
	return !cfg.WriteBoundary.IsZero() || (!known && !launched.IsZero())
}

func (n *Node) writeBoundaryTarget(ctx context.Context, session string) (cwd string, vouched, ok bool) {
	return nodeassistant.W122BoundaryTarget(w122BoundaryDeps{n}, ctx, session)
}

func (n *Node) writeBoundaryConfinementKey(ctx context.Context, session, convCwd string) string {
	return nodeassistant.W122BoundaryConfinementKey(w122BoundaryDeps{n}, ctx, session, convCwd)
}

func (n *Node) fileBoundaryDecision(ctx context.Context, session, cwd, tool string, raw json.RawMessage, explicitPaths []string) writeboundary.Decision {
	convCwd, vouched, ok := n.writeBoundaryTarget(ctx, session)
	if !ok {
		return writeboundary.Decision{}
	}
	return n.policySnapshot(ctx).CheckWithOSConfinement(nodeassistant.W122BoundaryProtectedHook(ctx), vouched, n.writeBoundaryConfinementKey(ctx, session, convCwd), n.home, func(b proto.AssistantWriteBoundary) []string {
		return n.writeBoundaryRoots(b, convCwd)
	}, unknownPolicyReason(ctx), func(b writeboundary.Boundary) writeboundary.Decision {
		if explicitPaths != nil {
			return b.CheckPaths(cwd, explicitPaths)
		}
		return b.CheckTool(tool, cwd, raw)
	})
}

// hookWriteBoundary is zero when the write boundary has no say. A card that could not be asked is a refusal with the error.
func (n *Node) hookWriteBoundary(ctx context.Context, in hookInput, ix proto.Interaction, raw json.RawMessage) (hooks.Decision, error) {
	d := n.fileBoundaryDecision(ctx, string(in.SessionID), in.Cwd, in.ToolName, raw, nil)
	if res, handled, err := n.resolveWriteBoundary(ctx, ix, d); handled || err != nil {
		if res.Allow != nil && *res.Allow && in.PermissionMode != proto.ModePlan {
			return hooks.Allow(""), nil
		}
		return hooks.Deny(res.Message), err
	}
	if d.Action() == writeboundary.Allow && in.PermissionMode != proto.ModePlan {
		return hooks.Allow(""), nil
	}
	return hooks.Decision{}, nil
}

func (n *Node) resolveWriteBoundary(ctx context.Context, ix proto.Interaction, decision writeboundary.Decision) (proto.Resolution, bool, error) {
	return nodeassistant.W122BoundaryResolve(w122BoundaryDeps{n}, ctx, ix, decision)
}

type runtimeMainConversationKey struct{}
type runtimeWriteProfile = writeboundary.RuntimeProfile

func (h *runtimeConn) supportsWriteProfiles() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.AssistantWriteProfiles && !h.hello.Caps.RemoteAgent && h.daemon == ""
}

func (n *Node) runtimeWriteBoundary(ctx context.Context, h *runtimeConn, cwd string, main bool) (runtimeWriteProfile, error) {
	return nodeassistant.W122BoundaryRuntimeProfile(w122BoundaryDeps{n}, ctx, h, cwd, main)
}
func (n *Node) applyRuntimeWriteProfile(ctx context.Context, h *runtimeConn, id, cwd string, st sessionState, params map[string]any) error {
	p, err := n.runtimeWriteBoundary(ctx, h, n.runtimeAssistantCwd(id, cwd, st), true)
	if err != nil {
		return err
	}
	writeboundary.ApplyRuntimeProfile(params, p, h.supportsWriteProfiles())
	if !p.Sandboxed() {
		h.writeSandboxed.Delete(id)
	}
	return nil
}

func (n *Node) syncRuntimeWriteSandboxed(h *runtimeConn, pids map[string]int, reported map[string]bool, profiles map[string]string) {
	if h == nil || h.agent() != agyAgent || !h.assistantEnvironment() {
		return
	}
	h.mu.Lock()
	ok := h.ready && h.hello.Caps.AssistantWriteBoundary
	h.mu.Unlock()
	if !ok {
		return
	}
	allow := false
	if n != nil {
		cfg, _, known := n.policy.Snapshot().Boundary()
		allow = known && !cfg.IsZero() && cfg.OSSandbox
	}
	writeboundary.SyncConfinementMap(&h.writeSandboxed, allow, pids, reported, profiles, runtimeSessionID)
}

func (n *Node) agyWriteSandbox(cfg proto.AssistantWriteBoundary, cwd string) ([]string, error) {
	return nodeassistant.W122AgyWriteSandbox(w122BoundaryDeps{n}, cfg, cwd)
}

func (n *Node) runtimeWriteProfilesConnected() bool {
	if n.runtimes == nil {
		return false
	}
	n.runtimes.mu.Lock()
	defer n.runtimes.mu.Unlock()
	for _, h := range n.runtimes.conns {
		if h.supportsWriteProfiles() && h.agent() == agyAgent && h.assistantEnvironment() {
			return true
		}
	}
	return false
}

func (n *Node) refreshRuntimeWriteProfiles(cfg proto.AssistantWriteBoundary, generation int64) {
	if n.state == nil || !n.runtimeWriteProfilesConnected() {
		return
	}
	n.state.mu.Lock()
	main := make(map[string]sessionState)
	for id, st := range n.state.Sessions {
		if st.IsMain && st.RuntimeAssistant && st.Origin != originInbox && st.Guest == nil && !st.SegmentRetired {
			main[id] = st
		}
	}
	n.state.mu.Unlock()
	for id, st := range main {
		h := n.runtimes.ownerOf(id)
		if h == nil || !h.supportsWriteProfiles() || h.agent() != agyAgent || !h.assistantEnvironment() {
			continue
		}
		cwd := n.runtimeAssistantCwd(id, "", st)
		sandbox, sandboxErr := n.agyWriteSandbox(cfg, cwd)
		policy := writeboundary.NewRuntimeProfile(!cfg.IsZero(), true, generation, sandbox).
			WithConfinementKey(writeboundary.ConfinementKey(n.home, !cfg.IsZero(), cfg.OSSandbox && len(sandbox) > 0, n.writeBoundaryRoots(cfg, cwd)))
		params := map[string]any{"session_id": id, "assistant": true}
		writeboundary.ApplyRuntimeProfile(params, policy, h.supportsWriteProfiles())
		if sandboxErr != nil {
			params["assistant_write_blocked"] = true
			n.logf("main conversation %s: could not refresh Antigravity write sandbox: %v", short(id), sandboxErr)
		}
		if sandboxErr != nil || !policy.Sandboxed() {
			h.writeSandboxed.Delete(id)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := h.peer.Call(ctx, "session.modes", params, nil); err != nil {
			n.logf("main conversation %s: Antigravity write policy refresh: %v", short(id), err)
		}
		cancel()
	}
}

func (n *Node) writeSandboxPrefix(cfg proto.AssistantWriteBoundary, cwd string, engineRoots []string) ([]string, error) {
	return nodeassistant.W122BoundarySandboxPrefix(w122BoundaryDeps{n}, cfg, cwd, engineRoots)
}

func (n *Node) agyReadonlySandbox(ch *agyChannelSpec) ([]string, error) {
	if n == nil {
		return nil, errors.New("read-only sandbox requires node context")
	}
	var env map[string]string
	if ch != nil {
		env = ch.Env
	}
	return nodeassistant.W122AgyReadonlySandbox(w122BoundaryDeps{n}, env)
}

func (n *Node) assistantWriteLaunchPolicy(ctx context.Context, execution modelExecution) proto.AssistantWriteBoundary {
	policy, _ := n.assistantWriteLaunchPolicyKnown(ctx, execution)
	return policy
}
func (n *Node) assistantWriteLaunchPolicyKnown(ctx context.Context, execution modelExecution) (proto.AssistantWriteBoundary, bool) {
	policy, known, _ := n.assistantWriteLaunchPolicyCurrent(ctx, execution)
	return policy, known
}
func (n *Node) assistantWriteLaunchPolicyCurrent(ctx context.Context, execution modelExecution) (policy proto.AssistantWriteBoundary, known, current bool) {
	return nodeassistant.W122BoundaryLaunchPolicyCurrent(w122BoundaryDeps{n}, ctx, execution.IsMain, execution.Origin == originInbox)
}
func keepLaunch(store interface {
	Keep(string, proto.AssistantWriteBoundary)
}, p *assistantProc) {
	if p != nil {
		nodeassistant.W122BoundaryKeepLaunch(store, p.id, p.agent, p.writeLaunchPolicy)
	}
}
func (n *Node) launchWritePolicy(ctx context.Context, id string, execution modelExecution) proto.AssistantWriteBoundary {
	if !execution.IsMain || execution.Origin == originInbox {
		return proto.AssistantWriteBoundary{}
	}
	n.policySnapshot(ctx)
	return n.policy.Launch(id)
}
func (n *Node) hasWriteLaunchKept(id string) bool { return n.policy.HasLaunch(id) }
func (n *Node) currentWritePolicy(ctx context.Context) (proto.AssistantWriteBoundary, int64, bool) {
	return n.policySnapshot(ctx).Boundary()
}
func (n *Node) forgetWriteLaunchKept(id string) {
	n.policy.Forget(id)
	n.noteWriteBoundaryStart(id, proto.AssistantWriteBoundary{})
}
func unknownPolicyReason(ctx context.Context) string {
	return nodeassistant.W122BoundaryUnknownPolicyReason(ctx)
}

const claudeWriteMatcher = "^(Edit|Write|MultiEdit|NotebookEdit|edit_file|write_file|PowerShell)$"

func (n *Node) claudeWriteBoundarySettings(cwd, base string) (string, error) {
	settings := map[string]any{}
	if base != "" {
		var err error
		if settings, err = readLauncherSettings(base, cwd, n.home); err != nil {
			return "", fmt.Errorf("read main conversation settings for the write boundary: %w", err)
		}
	}
	if settings["disableAllHooks"] == true || settings["allowManagedHooksOnly"] == true {
		return "", errors.New("main conversation settings prevent the write boundary hook from running")
	}
	command := rootAssign(n.dir, shellQuote) + shellQuote(n.bin) + " hook"
	entry := map[string]any{"matcher": claudeWriteMatcher, "hooks": []any{claudeNodeHook(runtime.GOOS, n.bin, n.dir, command, 86400)}}
	out, err := marshalJSON(mergeClaudeSettings(settings, map[string]any{"hooks": map[string]any{"PreToolUse": []any{entry}}}))
	if err != nil {
		return "", err
	}
	return writeModelSettings(n.dir, "assistant-write-boundary", out)
}
func (n *Node) confineClaudeStart(cfg proto.AssistantWriteBoundary, cwd string, cmd *exec.Cmd) (*exec.Cmd, error) {
	if !cfg.OSSandbox {
		return cmd, nil
	}
	prefix, err := n.writeSandboxPrefix(cfg, cwd, writeboundary.ClaudeSandboxRoots(firstNonEmpty(envValue(cmd.Env, "CLAUDE_CONFIG_DIR"), n.defaultClaudeDir()), memoryKey(cwd)))
	if err != nil {
		return nil, err
	}
	return writeboundary.WrapSandboxCmd(prefix, cmd), nil
}
func (n *Node) confineCodexStart(config proto.AssistantWriteBoundary, cwd string, cmd *exec.Cmd) (*exec.Cmd, error) {
	if !config.OSSandbox {
		return cmd, nil
	}
	home := firstNonEmpty(envValue(cmd.Env, "CODEX_HOME"), n.codexHome())
	if home != "" {
		cmd.Env = append(withoutEnv(cmd.Env, []string{"CODEX_SQLITE_HOME"}), "CODEX_SQLITE_HOME="+filepath.Join(home, "sqlite"))
	}
	prefix, err := n.writeSandboxPrefix(config, cwd, writeboundary.CodexSandboxRoots(home))
	if err != nil {
		return nil, err
	}
	return writeboundary.WrapSandboxCmd(prefix, cmd), nil
}

func codexBoundaryPolicy(roots []string) map[string]any {
	return writeboundary.CodexBoundaryPolicy(roots)
}

func (n *Node) codexBoundaryRoots(ctx context.Context, isMain bool, cwd string, launched proto.AssistantWriteBoundary) ([]string, error) {
	return nodeassistant.W122BoundaryCodexRoots(w122BoundaryDeps{n}, ctx, isMain, cwd, launched)
}

// w122BoundaryDeps adapts the node's policy store and approval orchestration
// to the assistant subpackage boundary ports.
type w122BoundaryDeps struct{ n *Node }

func (d w122BoundaryDeps) W122BoundaryLaunchPolicy(ctx context.Context) (proto.AssistantWriteBoundary, bool, bool) {
	return d.n.policySnapshot(ctx).LaunchPolicy()
}
func (d w122BoundaryDeps) W122BoundarySnapshot(ctx context.Context) nodeassistant.W122BoundarySnapshot {
	s := d.n.policySnapshot(ctx)
	cfg, generation, known := s.Boundary()
	return nodeassistant.NewW122BoundarySnapshot(cfg, known, s.Invalid(), generation, known)
}
func (d w122BoundaryDeps) W122BoundaryRoots(cfg proto.AssistantWriteBoundary, cwd string) []string {
	return d.n.writeBoundaryRoots(cfg, cwd)
}
func (d w122BoundaryDeps) W122BoundaryHome() string { return d.n.home }
func (d w122BoundaryDeps) W122BoundaryRefusal(code, message string) error {
	return refusal(code, message, nil)
}
func (d w122BoundaryDeps) W122BoundaryLogf(format string, args ...any)  { d.n.logf(format, args...) }
func (d w122BoundaryDeps) W122BoundaryShortID(id string) string         { return short(id) }
func (d w122BoundaryDeps) W122BoundaryModes(id string) (string, string) { return d.n.modesOf(id) }
func (d w122BoundaryDeps) W122BoundaryAsk(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	return d.n.ask(ctx, ix)
}
func (d w122BoundaryDeps) W122BoundaryMain(id string) (string, bool) {
	st, main := d.n.writeBoundaryMain(id)
	return st.Cwd, main
}
func (d w122BoundaryDeps) W122BoundaryApprovalProc(ctx context.Context) any {
	c, _ := ctx.Value(codexApprovalOwner{}).(*codexConn)
	if c != nil && c.p != nil {
		return c.p
	}
	return nil
}
func (d w122BoundaryDeps) W122BoundaryProcess(session string) any {
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	p := d.n.processes.Session(session)
	if p == nil {
		return nil
	}
	return p
}
func (d w122BoundaryDeps) W122BoundaryProcInfo(process any) (proto.AssistantWriteBoundary, string) {
	p, ok := process.(*assistantProc)
	if !ok || p == nil {
		return proto.AssistantWriteBoundary{}, ""
	}
	return p.writeLaunchPolicy, p.cwd
}
func (d w122BoundaryDeps) W122BoundaryRuntimeConfinement(session string) string {
	h := d.n.runtimes.ownerOf(session)
	if h == nil {
		return ""
	}
	return writeboundary.LoadConfinement(&h.writeSandboxed, session)
}
func (d w122BoundaryDeps) W122BoundaryInvalid() bool          { return d.n.assistantLarkInvalid() }
func (d w122BoundaryDeps) W122BoundaryBin() string            { return d.n.bin }
func (d w122BoundaryDeps) W122BoundaryDir() string            { return d.n.dir }
func (d w122BoundaryDeps) W122BoundaryKnownAgyDirs() []string { return d.n.knownAgyDirs() }
func (d w122BoundaryDeps) W122BoundaryRuntimeCaps(runtime any) (supported, agy, assistantEnv bool) {
	h, ok := runtime.(*runtimeConn)
	if !ok || h == nil {
		return false, false, false
	}
	h.mu.Lock()
	supported = h.hello.Caps.AssistantWriteBoundary
	h.mu.Unlock()
	return supported, h.agent() == agyAgent, h.assistantEnvironment()
}
