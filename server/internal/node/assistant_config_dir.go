package node

import (
	"context"
	"io"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// "default" records Claude's unset-directory behavior (~/.claude/projects but
// ~/.claude.json). An absolute ~/.claude is not equivalent: its global config
// is ~/.claude/.claude.json. "legacy" is an input only, resolved once and saved.
func (n *Node) assistantProfileSelection(ctx context.Context, id, launcher, asked string, resume bool) (string, error) {
	return nodeassistant.AssistantProfileSelection(w12ProfileDeps{n: n}, ctx, id, launcher, asked, resume)
}

// assistantAuthProfile resolves the Claude profile claude.auth_status checks for an assistant launcher without
// creating directories, copying transcripts, or mutating state (#14424).
func (n *Node) assistantAuthProfile(ctx context.Context, launcher, conversation, asked string) (string, bool, error) {
	return nodeassistant.AssistantAuthProfile(w12ProfileDeps{n: n}, ctx, launcher, conversation, asked)
}

// claudeItself says whether conversation id, resumed on launcher, runs Claude Code's executable itself.
func (n *Node) claudeItself(id, launcher string) bool {
	return nodeassistant.ClaudeItself(w12ProfileDeps{n: n}, id, launcher)
}

// startedOnAgentSDK says whether the first entrypoint on the transcript at path is the Agent SDK's.
func startedOnAgentSDK(path string) bool {
	return nodeassistant.StartedOnAgentSDK(path, readFirstEntrypoint, firstEntrypointReach)
}

// holdsNewestCopy reports whether copy exists and is no older than newest: the same file reached through a symlink, or
// an equally recent copy. Comparing times rather than paths also holds when newest came from a stale remembered path.
func holdsNewestCopy(copy, newest string) bool {
	return nodeassistant.HoldsNewestCopy(copy, newest)
}

func sameAssistantProfile(a, b string) bool {
	return nodeassistant.SameAssistantProfile(a, b, sameScopePath)
}

func (n *Node) assistantLauncherProfile(ctx context.Context, launcher string) (string, error) {
	return nodeassistant.AssistantLauncherProfile(w12ProfileDeps{n: n}, ctx, launcher)
}

// Capture the pre-change rules, only for a pre-existing unrecorded session (or
// an explicit new-session "legacy" request). Never guess the new private path.
func (n *Node) legacyAssistantProfile(ctx context.Context, launcher string) (string, error) {
	return nodeassistant.LegacyAssistantProfile(w12ProfileDeps{n: n}, ctx, launcher)
}

func markedLine(out, marker string) (string, bool) { return nodekit.MarkedLine(out, marker) }

func (n *Node) assistantConfigDir(launcher, selected string) string {
	if n.sessionScope != nil {
		return n.sessionScope.claude
	}
	if selected == "" {
		root := n.dir
		if root == "" {
			root = identity.DataDir(n.home)
		}
		selected = filepath.Join(root, "profiles", launcher)
	}
	if selected == "default" {
		return ""
	}
	return proto.ExpandHome(selected, n.home)
}

func (n *Node) assistantConfigPath(selected string) string {
	if selected == "default" {
		return filepath.Join(n.home, ".claude")
	}
	return proto.ExpandHome(selected, n.home)
}

func (n *Node) claudeProcessEnv(base []string, dir string) []string {
	if n.sessionScope != nil {
		dir = n.sessionScope.claude
	}
	if dir == "" {
		// "default" is Claude's unset directory. Claude takes an empty CLAUDE_CONFIG_DIR as a directory of its own (a
		// resume then finds no conversation), so the variable is removed, not set empty.
		out := make([]string, 0, len(base))
		for _, entry := range base {
			if !strings.HasPrefix(entry, "CLAUDE_CONFIG_DIR=") {
				out = append(out, entry)
			}
		}
		return out
	}
	return identity.Environment(base, "CLAUDE_CONFIG_DIR="+dir)
}

// launcherCommandIn overrides the shell's profile for an assistant start or a terminal resuming a pinned profile.
func (n *Node) launcherCommandIn(name, dir string, q func(string) string) string {
	if runtime.GOOS == "windows" {
		command := "& " + powerShellQuote(name)
		if _, managed := n.managedLauncher(name); managed {
			command = "& " + powerShellQuote(n.bin) + " launch " + powerShellQuote(name)
		}
		return commandInProfile(command, dir, powerShellQuote)
	}
	if proto.IsExternalLauncher(name) {
		return "false" // external starts bypass shell command construction entirely
	}
	cmd := name
	if _, managed := n.managedLauncher(name); managed {
		cmd = q(n.bin) + " launch " + name
	}
	return commandInProfile(cmd, dir, q)
}

// commandInProfile is shell command cmd run in Claude profile dir ("" for "default").
func commandInProfile(cmd, dir string, q func(string) string) string {
	return nodeassistant.CommandInProfile(cmd, dir, q, localEnvironment, localUnset)
}

// ---- W12-2 adapters merged from assistant_w12_2_config_dir_forward.go ----

// Wave 12-2 root adapter for the config-dir resolution extraction. The
// resolution core lives in internal/node/assistant behind ProfileDeps; these
// methods bridge it to Node state, the process map and the root helpers.

// w12ProfileProc wraps a root assistantProc for the narrow ProfileProcess port.
type w12ProfileProc struct {
	p *assistantProc
}

func (w w12ProfileProc) Lock()             { w.p.mu.Lock() }
func (w w12ProfileProc) Unlock()           { w.p.mu.Unlock() }
func (w w12ProfileProc) Agent() string     { return w.p.agent }
func (w w12ProfileProc) Alive() bool       { return w.p.alive() }
func (w w12ProfileProc) Launcher() string  { return w.p.launcher }
func (w w12ProfileProc) ConfigDir() string { return w.p.model.ConfigDir }
func (w w12ProfileProc) WorkingLocked() bool {
	return w.p.workingLocked()
}
func (w w12ProfileProc) ReleaseCompaction() bool { return w.p.releaseCompaction }

// w12ProfileDeps adapts Node state to nodeassistant.ProfileDeps.
type w12ProfileDeps struct {
	n *Node
}

func (d w12ProfileDeps) Home() string { return d.n.home }

func (d w12ProfileDeps) Dir() string { return d.n.dir }

func (d w12ProfileDeps) SessionScopeClaude() (string, bool) {
	if d.n.sessionScope == nil {
		return "", false
	}
	return d.n.sessionScope.claude, true
}

func (d w12ProfileDeps) ManagedLauncher(name string) (proto.ManagedLauncher, bool) {
	return d.n.managedLauncher(name)
}

func (d w12ProfileDeps) GatewayManaged(name string) bool {
	return d.n.gatewayManaged(name)
}

func (d w12ProfileDeps) ReadyLocalLauncher(ctx context.Context, name string) error {
	return d.n.readyLocalLauncher(ctx, name)
}

func (d w12ProfileDeps) ReadySessionLauncher(ctx context.Context, id string) error {
	st, _ := d.n.state.get(id)
	return d.n.readyLocalLauncher(ctx, st.Launcher)
}

func (d w12ProfileDeps) ProviderEnv(l proto.ManagedLauncher, model, effort string, mainConversation bool) map[string]string {
	return providerEnv(l, model, effort, mainConversation)
}

func (d w12ProfileDeps) LauncherProfileEnv(ctx context.Context, launcher string) (map[string]string, error) {
	return d.n.launcherProfileEnv(ctx, launcher)
}

func (d w12ProfileDeps) KeptProbeShell(ctx context.Context, launcher string) (map[string]string, error) {
	p, err := d.n.keptProbe(ctx, launcher)
	return p.Shell, err
}

func (d w12ProfileDeps) ClaudeStartDir() (string, bool) {
	dir := d.n.claudeStartDir.Load()
	if dir == nil {
		return "", false
	}
	return *dir, true
}

func (d w12ProfileDeps) StateConfigDir(id string) string {
	if d.n.state == nil {
		return ""
	}
	st, _ := d.n.state.get(id)
	return st.ConfigDir
}

func (d w12ProfileDeps) NodeLock()   { d.n.mu.Lock() }
func (d w12ProfileDeps) NodeUnlock() { d.n.mu.Unlock() }

func (d w12ProfileDeps) SessionProcess(id string) nodeassistant.ProfileProcess {
	p := d.n.processes.Session(id)
	if p == nil {
		return nil
	}
	return w12ProfileProc{p: p}
}

func (d w12ProfileDeps) HasRunningSubagent(id string) bool {
	return d.n.hasRunningSubagent(id)
}

func (d w12ProfileDeps) TranscriptPath(id string) string { return d.n.transcriptPath(id) }

func (d w12ProfileDeps) AssistantConfigPath(selected string) string {
	return d.n.assistantConfigPath(selected)
}

func (d w12ProfileDeps) AssistantProfilesRoot() string { return d.n.assistantProfilesRoot() }

func (d w12ProfileDeps) PrivateProfile(profile string) bool {
	return d.n.privateProfile(profile)
}

func (d w12ProfileDeps) ManagedCatalog(owner string) (proto.ManagedLauncher, bool) {
	return d.n.managedCatalog(owner)
}

func (d w12ProfileDeps) SignedInResume(ctx context.Context, id, launcher, selected string) string {
	return d.n.signedInResume(ctx, id, launcher, selected)
}

func (d w12ProfileDeps) IsOtherShellLauncherProfile(ctx context.Context, id, launcher, selected string, probeFunctions func() bool) bool {
	return d.n.isOtherShellLauncherProfile(ctx, id, launcher, selected, probeFunctions)
}

func (d w12ProfileDeps) IsClaudeTranscript(path, id string) bool {
	return isClaudeTranscript(path, id)
}

func (d w12ProfileDeps) SameScopePath(a, b string) bool { return sameScopePath(a, b) }

func (d w12ProfileDeps) FileExists(p string) bool { return fileExists(p) }

func (d w12ProfileDeps) RefusalProfileSwitch(ctx context.Context) error {
	return refusal("assistant_launcher_profile_switch",
		i18n.T(i18n.From(ctx), "rpc-errors.assistant_launcher_profile_switch"), nil)
}

func (d w12ProfileDeps) ReadFirstEntrypoint() nodeassistant.EntrypointReader {
	return func(r io.Reader, reach int64) string { return readFirstEntrypoint(r, reach) }
}

func (d w12ProfileDeps) FirstEntrypointReach() int64 { return firstEntrypointReach }
