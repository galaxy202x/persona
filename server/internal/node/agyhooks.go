package node

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// Persona's report-only hooks and scoped Agent MCP server serve Agents using Antigravity in any terminal engine (#22019, #35774).
// The versioned native plugin owns its files; other global hook groups and MCP configs are left alone.
const (
	agyHooksGroup     = runtimeextras.AgyHooksGroup
	agyPluginManifest = runtimeextras.AgyPluginManifest
)

func agyPluginFile(path, name string) string { return runtimeextras.AgyPluginFile(path, name) }

// agyHookTimeout is agy's limit for a Persona entry (seconds); the hook gives up sooner (nodeclient.RunAgyHook).
const agyHookTimeout = 5

// agyHooksOffFile, in the node's directory, says the person removed the entries and the node must not put them back.
const agyHooksOffFile = "agy-hooks.off"

// agyHooksFile is agy's global hooks file: <agy config>/hooks.json beside the data directory
// (~/.gemini/antigravity-cli and ~/.gemini/config by default; the companion's plugins sit there too).
func (n *Node) agyHooksFile() string {
	return agy.HooksOrchFile(n.agyDataRoot())
}

// agyInstalled says agy is on this computer: its data directory or config directory is there, or the program is found.
func (n *Node) agyInstalled() bool {
	return agy.HooksOrchInstalled(n.agyDataRoot(), filepath.Dir(n.agyHooksFile()))
}

// agyHookCommand is the command of one entry: this binary in report-only mode, with the node's directory named when
// it is not the default (agy runs the hook with the terminal's environment, which has no PERSONA_HOME).
func agyHookCommand(bin, dir, home, event string) string {
	return agyHookCommandFor(runtime.GOOS, bin, dir, home, event)
}

// agyHookCommandFor builds agyHookCommand for goos. agy runs a hook command through the platform shell: POSIX sh
// elsewhere and cmd.exe on Windows, where agy passes it as `cmd /s /c "<command>"`.
func agyHookCommandFor(goos, bin, dir, home, event string) string {
	quote := shellQuote
	if goos == "windows" {
		// cmd.exe has no single-quote syntax; double quotes keep a path with spaces in one word, and a Windows
		// path cannot contain `"`, so nothing needs escaping. The command adds no outer quotes of its own: agy
		// already wraps the whole command in the quotes of its `cmd /s /c "<command>"`, and cmd strips that outer
		// pair. When --persona-home adds a second quoted path, an extra pair here would instead make cmd strip the
		// first and last quote of the command itself and break it.
		quote = func(s string) string { return `"` + s + `"` }
	}
	return agy.HooksOrchCommand(bin, dir, home, event, agy.HooksOrchDeps{
		ShellQuote: quote,
		DataDir:    identity.DataDir,
		HomeFlag:   nodeclient.HomeFlag,
		AgyFlag:    nodeclient.AgyFlag,
	})
}

func stableAgyHookBin(bin, home string) string {
	return stableAgyHookBinIn(bin, "", home)
}

func stableAgyHookBinIn(bin, dir, home string) string {
	return runtimeextras.StableAgyHookBin(bin, dir, home, execName(nodeproto.ProgramPersonaNode), !splitProgramsDisabled() && isDaemonProgram(bin), isExecutableFileInfo)
}

func agyHooksWanted(bin, dir, home string) (json.RawMessage, error) {
	bin = stableAgyHookBinIn(bin, dir, home)
	return runtimeextras.AgyHooksWanted(func(ev string) string { return agyHookCommand(bin, dir, home, ev) }, agyHookTimeout)
}

func installAgyHooks(path string, want json.RawMessage) (bool, error) {
	return runtimeextras.InstallAgyHooks(path, want)
}

func uninstallAgyHooks(path string) (bool, error) {
	return runtimeextras.UninstallAgyHooks(path)
}

func agyHooksState(path string, want json.RawMessage) (string, error) {
	return runtimeextras.AgyHooksState(path, want)
}

func (n *Node) agyHooksOptedOut() bool {
	return agy.HooksOrchOptedOut(n.dir, agyHooksOffFile)
}

// ensureAgyHooks puts Persona's entries into agy's hooks file when agy is here and the person has not removed them.
func (n *Node) ensureAgyHooks() {
	agy.HooksOrchEnsure(n.hooksOrchDeps(), n.bin, n.dir, n.home)
}

func agyAgentMCPWanted(bin, dir, home string) (json.RawMessage, error) {
	return runtimeextras.AgyAgentMCPWanted(stableAgyHookBinIn(bin, dir, home), dir, identity.DataDir(home))
}

// hooksOrchDeps binds Node state and root helpers the hook orchestration reads.
// The ownership and cleared-parent readers are called while n.mu is held;
// the mutex itself is exposed through Lock/Unlock so the library can drop it
// only around the subagent probe, exactly as the historical body did.
func (n *Node) hooksOrchDeps() agy.HooksOrchDeps {
	d := agy.HooksOrchDeps{
		AgyAgent:   agyAgent,
		TabToken:   personaTabToken,
		OffFile:    agyHooksOffFile,
		ShellQuote: shellQuote,
		DataDir:    identity.DataDir,
		HomeFlag:   nodeclient.HomeFlag,
		AgyFlag:    nodeclient.AgyFlag,

		Wanted:         agyHooksWanted,
		MCPWanted:      agyAgentMCPWanted,
		PluginFile:     agyPluginFile,
		Reconcile:      runtimeextras.ReconcileAgyPlugin,
		PluginState:    runtimeextras.AgyPluginState,
		UninstallHooks: uninstallAgyHooks,
		Shorten:        shorten,

		UserHome:      os.UserHomeDir,
		SelfProgram:   selfProgram,
		ProgramForDir: nodeProgramForDir,
		SocketPath:    nodeclient.SocketPath,
		HooksFileForHome: func(home string) string {
			return agy.HooksOrchFile(agyDataRootIn(home))
		},
	}
	if n == nil {
		return d
	}
	d.SessionScope = n.sessionScope != nil
	d.SweepEnabled = n.sessionScope == nil && n.home != ""
	d.DataRoot = n.agyDataRoot
	d.Starting = func(pane string) bool { return n.agyStarting.Has(pane) }
	d.PaneCaller = n.paneCaller
	d.StateOwnsLaunch = func(id string) bool { return n.state != nil && n.state.ownsLaunch(id) }
	d.Agent = n.agent
	d.Lock = n.mu.Lock
	d.Unlock = n.mu.Unlock
	d.AgentTerms = func(pane string) string { return n.agentTerms[pane] }
	d.TabMarkID = func(pane string) string { return n.herdrTabMarks[pane].id }
	d.HostAgents = n.hostBook.AllAgents
	d.PersonaTabLocked = n.personaTabLocked
	d.LayoutPanes = n.hostBook.AllLayoutPanes
	d.PaneLive = func(ctx context.Context, pane string) (*host.Agent, bool) {
		if n.hosts == nil {
			return nil, false
		}
		h, ref, err := n.paneHost(pane)
		if err != nil || h == nil {
			return nil, false
		}
		var a *host.Agent
		if hh, ok := h.(*herdrHost); ok {
			a, err = hh.Pane(ctx, ref)
		} else {
			a, err = h.Agent(ctx, ref)
		}
		if err != nil || a == nil {
			return nil, false
		}
		return a, true
	}
	d.LiveProbe = func(ctx context.Context, liveCheck func(context.Context) bool) bool {
		return runtimeextras.ProbeOwnedAgyPane(ctx, 0, liveCheck)
	}

	d.IsCleared = n.agyIsClearedLocked
	d.ClearedParents = func(pane string) map[string]bool { return n.agyCleared[pane] }
	d.SubagentOfCleared = func(conversation string, unchecked map[string]bool) bool {
		return n.agyBindEnv(n.agyRootKnownFor).IsSubagentOfCleared(conversation, unchecked)
	}
	d.Sweep = func(enabled bool, agyDataRoot string) {
		runtimeextras.SweepStaleAgyMCPAliasDirsFor(enabled, agyDataRoot, n.logf)
	}
	d.Logf = n.logf
	return d
}

func (n *Node) isPersonaOwnedAgyPane(ctx context.Context, pane string) bool {
	if n == nil || pane == "" {
		return false
	}
	return agy.HooksOrchOwnedPane(n.hooksOrchDeps(), ctx, pane)
}

func (n *Node) probePersonaOwnedAgyPane(ctx context.Context, pane string) bool {
	return agy.HooksOrchProbePane(n.hooksOrchDeps(), ctx, pane)
}

func (n *Node) authorizeAgyAgentMCP(ctx context.Context, c net.Conn, peerLine []int, req sockRequest, isDesktop bool) bool {
	if n == nil {
		return false
	}
	inRuntime := n.runtimes != nil && func() bool { h, i := n.runtimes.localIn(peerLine); return h != nil && i > 0 }()
	isAsst := c != nil && func() bool { _, ok := n.assistantCaller(c); return ok }()
	return runtimeextras.AuthorizeAgyAgentMCP(
		runtimeextras.NewAgyAgentAuth(req.Pane, isDesktop, req.Assistant, req.Guest, inRuntime, isAsst).
			WithLineage(peerLine, paneEnvOfPID, n.enginePaneRefs).
			WithOwnedPane(func(p string) bool { return n.isPersonaOwnedAgyPane(ctx, p) }),
	)
}

// ensureAgyHooksForLaunch ensures Persona's entries are in agy's plugin before Persona starts or resumes an agy Agent (#13950, #35774).
func (n *Node) ensureAgyHooksForLaunch() {
	agy.HooksOrchEnsureForLaunch(n.hooksOrchDeps(), n.bin, n.dir, n.home)
}

// AgyHooksCommand is `personad node agy-hooks [status|install|uninstall]`: the entries in agy's hooks file. uninstall
// removes them and keeps the node from putting them back (agyHooksOffFile); install undoes that.
func AgyHooksCommand(args []string, out interface{ Write([]byte) (int, error) }) error {
	return agy.HooksOrchCommandCLI((*Node)(nil).hooksOrchDeps(), args, out)
}

// agyHookReport is what a pane's last agy hook said.
type agyHookReport struct {
	conversation    string
	path            string
	event           string
	at              time.Time
	promptDigest    string
	invocationSteps int
	settled         bool
	// toolReports counts this conversation's PostToolUse reports: each is a step that just landed, and the list is
	// rebuilt so the row's activity follows it without any polling of the node's own (#26900).
	toolReports  int
	loopbackAddr string
	pid          int
}

func hooksReportToOrch(r agyHookReport) agy.HooksOrchReport {
	return agy.HooksOrchReport{
		Conversation:    r.conversation,
		Path:            r.path,
		Event:           r.event,
		At:              r.at,
		PromptDigest:    r.promptDigest,
		InvocationSteps: r.invocationSteps,
		Settled:         r.settled,
		ToolReports:     r.toolReports,
		LoopbackAddr:    r.loopbackAddr,
		PID:             r.pid,
	}
}

func hooksReportFromOrch(r agy.HooksOrchReport) agyHookReport {
	return agyHookReport{
		conversation:    r.Conversation,
		path:            r.Path,
		event:           r.Event,
		at:              r.At,
		promptDigest:    r.PromptDigest,
		invocationSteps: r.InvocationSteps,
		settled:         r.Settled,
		toolReports:     r.ToolReports,
		loopbackAddr:    r.LoopbackAddr,
		pid:             r.PID,
	}
}

// agyReportBytes bounds one report's input; the fields are a few hundred bytes.
const agyReportBytes = 8 << 10

func pathUnder(dir, path string) bool { return runtimeextras.PathUnder(dir, path) }

// agyHookClearedLocked checks whether conversation (or extraParent) is excluded by session.clear on pane,
// temporarily dropping n.mu only to probe unchecked cleared parents' subagent chains. Returns with n.mu held.
func (n *Node) agyHookClearedLocked(pane, conversation, extraParent string, checked *map[string]bool) bool {
	return agy.HooksOrchClearLocked(n.hooksOrchDeps(), pane, conversation, extraParent, checked)
}

// agyHookKind handles an agy.hook request: it records which conversation the pane is in. A report without a pane or a
// conversation id, or whose transcript is outside agy's data directory, is dropped.
func (n *Node) agyHookKind(req sockRequest) map[string]any {
	var rep nodeclient.AgyReport
	if len(req.Input) > agyReportBytes || json.Unmarshal(req.Input, &rep) != nil || req.Pane == "" {
		return map[string]any{"ok": false}
	}
	identity, ok := nodeclient.ParseAgyReport(rep.Event, agyReportInput(rep))
	if !ok || !n.agyValidTranscriptPath(req.Pane, identity.TranscriptPath) {
		return map[string]any{"ok": false}
	}
	var checked map[string]bool
	n.mu.Lock()
	if n.agyHookClearedLocked(req.Pane, identity.Conversation, "", &checked) {
		n.mu.Unlock()
		return map[string]any{"ok": true}
	}
	prevAtProbe := n.agyReports[req.Pane].conversation
	boundAtProbe := n.agyBound[req.Pane].conversation
	n.mu.Unlock()

	probe := n.agyBindEnv(n.agyRootKnownFor).InspectHookSubagent(identity.Conversation, boundAtProbe, prevAtProbe)

	n.mu.Lock()
	if n.agyHookClearedLocked(req.Pane, identity.Conversation, probe.Parent(), &checked) {
		n.mu.Unlock()
		return map[string]any{"ok": true}
	}
	if n.agyReports == nil {
		n.agyReports = map[string]agyHookReport{}
	}
	prev := n.agyReports[req.Pane]
	act, _, nextOrch, changed := agy.HooksOrchApplyReport(
		hooksReportToOrch(prev),
		agy.HooksOrchReportInput{
			Conversation:    identity.Conversation,
			TranscriptPath:  identity.TranscriptPath,
			Event:           identity.Event,
			PromptDigest:    rep.PromptDigest,
			LoopbackAddr:    nodeclient.AgyLoopbackAddr(rep.LoopbackAddr),
			PID:             rep.PID,
			InvocationSteps: rep.InvocationSteps,
			Settled:         rep.Settled,
		},
		prevAtProbe,
		probe,
		time.Now(),
	)
	switch act {
	case panebind.HookDrop:
		n.mu.Unlock()
		return map[string]any{"ok": true}
	case panebind.HookSeedParent:
		next := hooksReportFromOrch(nextOrch)
		n.agyReports[req.Pane] = next
		n.mu.Unlock()
		if sig, ok := n.watcherSignal(host.ParsePane(req.Pane).Kind); ok {
			sig.Poke(false)
		}
		return map[string]any{"ok": true}
	}
	next := hooksReportFromOrch(nextOrch)
	n.agyReports[req.Pane] = next
	n.mu.Unlock()
	if changed {
		if sig, ok := n.watcherSignal(host.ParsePane(req.Pane).Kind); ok {
			sig.Poke(false)
		}
	}
	return map[string]any{"ok": true}
}

// agyReportInput is a report in the shape of agy's own hook input, so the node parses it with the hook's parser.
func agyReportInput(rep nodeclient.AgyReport) []byte {
	b, _ := json.Marshal(map[string]string{"conversationId": rep.Conversation, "transcriptPath": rep.TranscriptPath})
	return b
}

// agyReportGrace is how long a report may wait for its pane to show up in an engine's list (the hook can be quicker
// than the next snapshot) before it is dropped as the report of a pane that is gone.
const agyReportGrace = 15 * time.Second

// agyRowOfPane is the row of pane in m, if there is one.
func agyRowOfPane(m map[string]host.Agent, pane string) (host.Agent, bool) {
	return agy.HooksOrchRowOfPane(m, pane)
}

const agyHooksCheck = "agy-hooks"

// checkAgyHooks is the doctor's line for Persona's entries in agy's hooks file: installed, missing, or stale (they
// run a program that is not this one). Missing is a warning, not a failure: agy panes then show chat history only
// through herdr's own integration. A node that was told to leave them out (agyHooksOffFile) is fine.
func checkAgyHooks(opts DoctorOptions) DoctorCheck {
	c := agy.HooksOrchCheck((*Node)(nil).hooksOrchDeps(), agy.HooksOrchDoctorOptions{
		Lang:         opts.Lang,
		Bin:          opts.Bin,
		Dir:          opts.Dir,
		AgyHooksFile: opts.AgyHooksFile,
		InsideNode:   opts.InsideNode,
	})
	return DoctorCheck{Name: c.Name, Items: c.Items, Status: c.Status, Detail: c.Detail, Hint: c.Hint}
}

// fixAgyHooks is --fix for the check above: writes the entries again when they are missing or stale, unless the person
// removed them or the check is running inside the node RPC (read-only). True when the file changed.
func fixAgyHooks(opts DoctorOptions) bool {
	return agy.HooksOrchFix((*Node)(nil).hooksOrchDeps(), agy.HooksOrchDoctorOptions{
		Lang:         opts.Lang,
		Bin:          opts.Bin,
		Dir:          opts.Dir,
		AgyHooksFile: opts.AgyHooksFile,
		InsideNode:   opts.InsideNode,
	})
}
