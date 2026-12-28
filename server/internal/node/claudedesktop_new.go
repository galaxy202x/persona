package node

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// Claude Desktop new-session orchestration (docs/integrations/claude-integration.md
// "New sessions in the desktop app", #5480) is sunk behind desktop.DesktopNewPort
// in node/agentexec/claude/desktop/startflow.go. This file keeps the launcher/terminal
// routing, the test-overridable knobs and the thin node adapter. The four-step
// protocol (CLI seed -> mode stamp -> app import -> first message) is documented
// with the orchestrator there.

// claudeDesktopLauncher is the launcher a computer whose desktop app keeps Claude
// Code sessions offers (launchers.list).
const claudeDesktopLauncher = desktop.DesktopLauncherName

var (
	// desktopSeedWait bounds the CLI writing the session; desktopImportWait the app importing it; desktopFirstSendWait
	// the first message being delivered before the start is acknowledged. White-box tests shorten these.
	desktopSeedWait      = 30 * time.Second
	desktopImportWait    = 15 * time.Second
	desktopFirstSendWait = 2 * time.Minute

	// seedDesktopSession writes session id in dir with the CLI at claude, named title (a variable: tests write their own).
	seedDesktopSession = func(ctx context.Context, claude, dir, id, title string) error {
		ctx, cancel := context.WithTimeout(ctx, desktopSeedWait)
		defer cancel()
		program, prefix, err := desktopClaudeProgram(claude)
		if err != nil {
			return err
		}
		argv := desktop.SeedArgv(prefix, id, title)
		cmd := exec.CommandContext(ctx, program, argv...)
		cmd.Dir = dir
		cmd.Env = desktopSeedEnv(os.Environ())
		prepareDesktopChild(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %s", err, strings.TrimSpace(lastLines(string(out), 3)))
		}
		return nil
	}
)

// desktopSeedEnv is env without what makes a claude another's: a running Claude Code's variables and the assistant's
// (agentenv.go), and a config directory of its own, so the transcript is where the app looks (~/.claude).
func desktopSeedEnv(env []string) []string {
	return desktop.SeedEnv(env, assistantOnlyEnvNames())
}

// desktopKeepsSessions: the desktop app on this computer keeps Claude Code sessions (its index directory is there), so
// it can take one. desktop.DefaultDirs knows the native platform's data directories.
func (n *Node) desktopKeepsSessions() bool {
	return desktop.DesktopNewKeepsSessions(claudeDesktopOpens, desktop.DefaultDirs(n.home))
}

// withDesktopLauncher is list with the desktop app's launcher after it, on a computer whose app keeps sessions and
// where the CLI that writes them is found; added reports whether it was. A launcher of the login shell's with its
// name is left as it is: that one runs.
func (n *Node) withDesktopLauncher(list []proto.Launcher) (out []proto.Launcher, added bool) {
	if n.sessionScope != nil || !n.desktopKeepsSessions() || slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == claudeDesktopLauncher }) {
		return list, false
	}
	if _, err := desktop.DesktopModelsExecutable(n.home, desktopExecPort{}); err != nil {
		return list, false
	}
	return desktop.DesktopNewWithLauncher(list, true, true, false)
}

// isDesktopLauncher: name is the desktop app's launcher, not a login shell's of that name. The classification core
// lives in the desktop package; the node supplies its live shell-launcher set.
func isDesktopLauncher(name string) bool {
	return desktop.IsLauncher(name, shellLauncherNames())
}

// errDesktopLauncherInTerminal refuses the desktop app's launcher where a terminal would run it; errCodexAppLauncherInTerminal
// the Codex App's (codexapp_new.go).
var (
	errDesktopLauncherInTerminal  = errors.New("claude-desktop 只在 Claude 桌面版里新开会话，不能在终端里运行；换一个启动器。")
	errCodexAppLauncherInTerminal = errors.New("codex-app 只在 Codex App 里新开对话，不能在终端里运行；换一个启动器。")
)

// terminalLauncher is the launcher a start in a terminal runs (control.go start): an app's (the desktop app's, the Codex
// App's) runs nowhere but in its app. A resume naming one (New Agent's launcher, which the hub sends for a session
// nothing says the launcher of) runs plain claude or codex; a new start with one is refused (session.start sends it to
// its app before this; Run Agent Here and a work session would type it into a shell).
func terminalLauncher(launcher, resume string) (string, error) {
	if command, refuseNew, handled := desktop.TerminalLauncher(launcher, resume, shellLauncherNames()); handled {
		if refuseNew {
			return "", errDesktopLauncherInTerminal
		}
		return command, nil
	}
	switch {
	case isCodexAppLauncher(launcher) && resume == "":
		return "", errCodexAppLauncherInTerminal
	case isCodexAppLauncher(launcher):
		return "codex", nil
	}
	return launcher, nil
}

// startInDesktopApp starts a new session in the desktop app for a start with its launcher; handled false for any
// other start. A resume only retries setup of an existing desktop session, without creating a second transcript.
func (n *Node) startInDesktopApp(ctx context.Context, p runtimeStartParams) (s *proto.Session, err error, handled bool) {
	if !isDesktopLauncher(p.Launcher) {
		return nil, nil, false
	}
	req := desktop.NewDesktopNewRequest(p.Launcher, p.Resume, p.DesktopProjectID, p.Cwd, p.Prompt, p.Model, p.Effort, p.PermissionMode, p.PlanThen)
	flow := n.desktopNewFlow()
	if p.Resume != "" {
		s, err = flow.ResumeSession(ctx, req)
		return s, err, true
	}
	s, err = flow.NewSession(ctx, req)
	return s, err, true
}

func newDesktopRequest(p runtimeStartParams) desktop.DesktopNewRequest {
	return desktop.NewDesktopNewRequest(p.Launcher, p.Resume, p.DesktopProjectID, p.Cwd, p.Prompt, p.Model, p.Effort, p.PermissionMode, p.PlanThen)
}

func (n *Node) newDesktopSession(ctx context.Context, p runtimeStartParams) (*proto.Session, error) {
	return n.desktopNewFlow().NewSession(ctx, newDesktopRequest(p))
}

// ensureDesktopImport retries only the native import for this exact transcript. It never creates a transcript or turn.
func (n *Node) ensureDesktopImport(ctx context.Context, id string) error {
	return n.desktopNewFlow().EnsureImport(ctx, id)
}

// resumeDesktopSession recovers an interrupted native creation, including a blank session whose setup needs retrying.
func (n *Node) resumeDesktopSession(ctx context.Context, p runtimeStartParams) (*proto.Session, error) {
	return n.desktopNewFlow().ResumeSession(ctx, newDesktopRequest(p))
}

// desktopPlanReady requires a current plugin enabled in Desktop's config directory, or a live Desktop plugin
// advertising permission approval for the session being resumed (any Desktop session for a new start).
func (n *Node) desktopPlanReady(id string) bool {
	return n.desktopNewFlow().PlanReady(id)
}

// stampDesktopMode writes mode as the permissionMode of the user lines of the transcript at path that name none. The
// byte transform lives in node/agentexec/claude/desktop; the node supplies its atomic writer.
func stampDesktopMode(path, mode string) error {
	return desktop.StampMode(path, mode, writeFileAtomic)
}

// desktopStartDir is where a new session of the app runs (codexapp_new reuses it).
func (n *Node) desktopStartDir(dir string) (string, error) {
	return desktop.DesktopNewStartDir(dir, n.home, desktop.DesktopNewScratchDir(n.home, desktop.ReadIndex(n.home).About))
}

// desktopTitle names a new chat of the Codex App (codexapp_new.go).
func desktopTitle(prompt, dir string) string { return desktop.PromptTitle(prompt, dir) }

// --- DesktopNewPort adapter -------------------------------------------------

type desktopStartDeps struct{ desktopBaseDeps }

func (d *desktopStartDeps) Logf(format string, args ...any)          { log.Printf(format, args...) }
func (d *desktopStartDeps) ImportTimeout() time.Duration             { return desktopImportWait }
func (d *desktopStartDeps) FirstSendTimeout() time.Duration          { return desktopFirstSendWait }
func (d *desktopStartDeps) NewID() string                            { return newUUID() }
func (d *desktopStartDeps) TranscriptPath(id string) string          { return d.n.transcriptPath(id) }
func (d *desktopStartDeps) ExpandHome(p string) string               { return proto.ExpandHome(p, d.n.home) }
func (d *desktopStartDeps) RealPath(p string) string                 { return realPath(p) }
func (d *desktopStartDeps) ResolvePlanThen(mode, then string) string { return planThenOf(mode, then) }
func (d *desktopStartDeps) ValidID(id string) bool                   { return validID(id) }
func (d *desktopStartDeps) ValidModel(id string) bool                { return proto.ValidModelID(id) }
func (d *desktopStartDeps) ValidateModes(mode, effort string) error  { return validModes(mode, effort) }
func (d *desktopStartDeps) Capabilities(canSend bool) *proto.SessionCapabilities {
	return claudeDesktopCapabilities(canSend)
}
func (d *desktopStartDeps) Refusal(code, message string) error { return refusal(code, message, nil) }
func (d *desktopStartDeps) ReadonlyUnsupported() error         { return readonlyStartUnsupported() }
func (d *desktopStartDeps) PeerCommandRefusal() error {
	return refusal(peerCommand, peerCommandMsg, nil)
}
func (d *desktopStartDeps) SeedSession(ctx context.Context, claude, dir, id, title string) error {
	return seedDesktopSession(ctx, claude, dir, id, title)
}
func (d *desktopStartDeps) OpenLink(ctx context.Context, link string) error {
	return desktop.OpenLink(ctx, link)
}
func (d *desktopStartDeps) StampMode(path, mode string) error { return stampDesktopMode(path, mode) }
func (d *desktopStartDeps) NoteModel(id, model, from string)  { d.n.noteModel(id, model, from) }
func (d *desktopStartDeps) NoteModes(id, mode, effort string) { d.n.noteModes(id, mode, effort) }
func (d *desktopStartDeps) QueueSettings(id, model, effort string) {
	d.n.queueCCPluginSettings(id, model, effort)
}
func (d *desktopStartDeps) Send(ctx context.Context, id, text string) error {
	return d.n.send(ctx, id, text, nil, sendOpts{})
}
func (d *desktopStartDeps) NotifySessions()                 { d.n.notifySessions() }
func (d *desktopStartDeps) PluginReady() bool               { return d.n.desktopPluginReady() }
func (d *desktopStartDeps) PluginInstalled(dir string) bool { return ccPluginInstalledFor(d.n, dir) }
func (d *desktopStartDeps) PermissionsCapable(id string, pid int) bool {
	return d.n.ccPluginPermissionsCapable(id, pid)
}

func (d *desktopStartDeps) RecordDesktopStart(id string, st desktop.DesktopNewState) {
	d.n.state.recordDesktopStart(id, st)
}
func (d *desktopStartDeps) ConfirmDesktopImportPlan(id, askedThen string) {
	d.n.state.confirmDesktopPlan(id, askedThen)
}
func (d *desktopStartDeps) BeforeDispatch(ctx context.Context, id string) error {
	b := localws.LaunchFrom(ctx)
	if b == nil {
		return nil
	}
	return b.BeforeDispatch(id)
}
func (d *desktopStartDeps) RecordLaunchSession(ctx context.Context, id string) error {
	b := localws.LaunchFrom(ctx)
	if b == nil {
		return nil
	}
	return b.RecordLaunchSession(id)
}
func (d *desktopStartDeps) LiveClaudes() []desktop.DesktopLiveClaude {
	cs := d.n.liveClaudes()
	out := make([]desktop.DesktopLiveClaude, 0, len(cs))
	for _, c := range cs {
		out = append(out, desktop.NewDesktopLiveClaude(c.SessionID, c.Entrypoint, c.pid))
	}
	return out
}
