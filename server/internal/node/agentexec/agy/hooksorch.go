package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
)

// Persona's report-only hooks and scoped Agent MCP server orchestration for
// Antigravity in any terminal engine (#22019, #35774). The node root keeps the
// hook file, Node state and locking; this file holds the pure decisions and
// the plugin/doctor/CLI workflows behind narrow ports.

// HooksOrchDeps is the alias of the node-local port the hook orchestration
// needs. Mutable Node state stays behind the closures.
type HooksOrchDeps = hooksOrchDeps

type hooksOrchDeps struct {
	AgyAgent string
	TabToken string
	OffFile  string

	// Command construction.
	ShellQuote func(string) string
	DataDir    func(home string) string
	HomeFlag   string
	AgyFlag    string

	// Node ownership/state.
	Starting         func(pane string) bool
	PaneCaller       func(pane string) string
	StateOwnsLaunch  func(id string) bool
	Agent            func(id string) (host.Agent, bool)
	Lock             func()
	Unlock           func()
	AgentTerms       func(pane string) string
	TabMarkID        func(pane string) string
	HostAgents       func() iter.Seq2[string, []host.Agent]
	PersonaTabLocked func(p host.Agent) string
	LayoutPanes      func() iter.Seq[host.Agent]
	PaneLive         func(ctx context.Context, pane string) (*host.Agent, bool)
	LiveProbe        func(ctx context.Context, liveCheck func(context.Context) bool) bool
	Probe            func(ctx context.Context, pane string) bool

	// Cleared-conversation chain (n.mu held on entry; Lock/Unlock are the same mutex).
	IsCleared         func(pane, conversation string) bool
	ClearedParents    func(pane string) map[string]bool
	SubagentOfCleared func(conversation string, unchecked map[string]bool) bool

	// Hooks file/plugin reconciliation.
	SessionScope   bool
	SweepEnabled   bool
	DataRoot       func() string
	Wanted         func(bin, dir, home string) (json.RawMessage, error)
	MCPWanted      func(bin, dir, home string) (json.RawMessage, error)
	PluginFile     func(path, name string) string
	Reconcile      func(path string, want, wantMCP json.RawMessage) (hooksChanged, mcpChanged bool, hooksErr, mcpErr error)
	PluginState    func(path string, want, wantMCP json.RawMessage) (string, error)
	UninstallHooks func(path string) (bool, error)
	Sweep          func(enabled bool, agyDataRoot string)
	Logf           func(format string, args ...any)

	// Doctor.
	Shorten func(s string, n int) string

	// Standalone `node agy-hooks` command.
	UserHome         func() (string, error)
	SelfProgram      func(home, dir string) (string, string, error)
	ProgramForDir    func(ctx context.Context, nodeSock, home, dir, selfBin string) string
	SocketPath       func() string
	HooksFileForHome func(home string) string
}

// HooksOrchCommand builds the command of one hook entry: this binary in
// report-only mode, with the node's directory named when it is not the default.
func HooksOrchCommand(bin, dir, home, event string, d HooksOrchDeps) string {
	cmd := d.ShellQuote(bin) + " hook "
	if dir != "" && dir != d.DataDir(home) {
		cmd += d.HomeFlag + " " + d.ShellQuote(dir) + " "
	}
	return cmd + d.AgyFlag + " " + event
}

// HooksOrchFile returns agy's global hooks file under <config>/hooks.json
// beside the data directory.
func HooksOrchFile(dataRoot string) string {
	return filepath.Join(filepath.Dir(dataRoot), "config", "hooks.json")
}

// HooksOrchInstalled reports whether agy is on this computer: its data or
// config directory is present, or the program is found on PATH.
func HooksOrchInstalled(dataRoot, configDir string) bool {
	for _, dir := range []string{dataRoot, configDir} {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return true
		}
	}
	_, err := exec.LookPath("agy")
	return err == nil
}

// HooksOrchOptedOut reports whether the opt-out marker file exists in dir.
func HooksOrchOptedOut(dir, offFile string) bool {
	_, err := os.Stat(filepath.Join(dir, offFile))
	return err == nil
}

// HooksOrchEnsure puts Persona's entries into agy's hooks file when agy is
// here and the person has not removed them.
func HooksOrchEnsure(d HooksOrchDeps, bin, dir, home string) {
	dataRoot := d.DataRoot()
	if !HooksOrchInstalled(dataRoot, filepath.Dir(HooksOrchFile(dataRoot))) {
		return
	}
	HooksOrchEnsureForLaunch(d, bin, dir, home)
	d.Sweep(d.SweepEnabled, dataRoot)
}

// HooksOrchEnsureForLaunch reconciles the plugin before Persona starts or
// resumes an agy Agent unless the node is session-scoped, misconfigured, or
// explicitly opted out (#13950, #35774).
func HooksOrchEnsureForLaunch(d HooksOrchDeps, bin, dir, home string) {
	if d.SessionScope || dir == "" || bin == "" || HooksOrchOptedOut(dir, d.OffFile) {
		return
	}
	want, err := d.Wanted(bin, dir, home)
	if err != nil {
		return
	}
	wantMCP, _ := d.MCPWanted(bin, dir, home)
	path := HooksOrchFile(d.DataRoot())
	hc, mc, he, me := d.Reconcile(path, want, wantMCP)
	if he != nil {
		d.Logf("agy hooks (%s): %v", path, he)
	} else if hc {
		d.Logf("agy hooks installed in %s", path)
	}
	if me != nil {
		d.Logf("agy agent mcp (%s): %v", d.PluginFile(path, "mcp_config.json"), me)
	} else if mc {
		d.Logf("agy agent mcp installed in %s", d.PluginFile(path, "mcp_config.json"))
	}
}

// HooksOrchOwnedPane reports whether pane belongs to a Persona-owned agy tab.
func HooksOrchOwnedPane(d HooksOrchDeps, ctx context.Context, pane string) bool {
	if d.Starting(pane) {
		return true
	}
	if sid := d.PaneCaller(pane); sid != "" && d.StateOwnsLaunch(sid) {
		if a, ok := d.Agent(sid); !ok || a.Agent == d.AgyAgent {
			return true
		}
	}
	d.Lock()
	if d.AgentTerms(pane) != "" || d.TabMarkID(pane) != "" {
		d.Unlock()
		return true
	}
	for _, list := range d.HostAgents() {
		for _, p := range list {
			if p.PaneID != pane {
				continue
			}
			if p.Agent != "" && p.Agent != d.AgyAgent {
				d.Unlock()
				return false
			}
			if !p.RestoreFailed && d.PersonaTabLocked(p) != "" {
				d.Unlock()
				return true
			}
		}
	}
	for p := range d.LayoutPanes() {
		if p.PaneID != pane {
			continue
		}
		if p.Agent != "" && p.Agent != d.AgyAgent {
			d.Unlock()
			return false
		}
		if !p.RestoreFailed && d.PersonaTabLocked(p) != "" {
			d.Unlock()
			return true
		}
	}
	d.Unlock()
	return HooksOrchProbePane(d, ctx, pane)
}

// HooksOrchProbePane probes the live host for an owned agy pane after the
// cached engine/layout lists did not match.
func HooksOrchProbePane(d HooksOrchDeps, ctx context.Context, pane string) bool {
	return d.LiveProbe(ctx, func(pctx context.Context) bool {
		a, ok := d.PaneLive(pctx, pane)
		if !ok {
			return false
		}
		return !a.RestoreFailed && a.Tokens[d.TabToken] != "" && (a.Agent == "" || a.Agent == d.AgyAgent)
	})
}

// HooksOrchClearLocked walks unchecked cleared parents with n.mu dropped only
// around the subagent probe; on return the caller's lock is held again.
func HooksOrchClearLocked(d HooksOrchDeps, pane, conversation, extraParent string, checked *map[string]bool) bool {
	for {
		if d.IsCleared(pane, conversation) || (extraParent != "" && d.IsCleared(pane, extraParent)) {
			return true
		}
		var unchecked map[string]bool
		for parent := range d.ClearedParents(pane) {
			if !(*checked)[parent] {
				if unchecked == nil {
					unchecked = map[string]bool{}
				}
				unchecked[parent] = true
			}
		}
		if len(unchecked) == 0 {
			return false
		}
		d.Unlock()
		sub := d.SubagentOfCleared(conversation, unchecked)
		if sub {
			d.Lock()
			return true
		}
		if *checked == nil {
			*checked = map[string]bool{}
		}
		for parent := range unchecked {
			(*checked)[parent] = true
		}
		d.Lock()
	}
}

// HooksOrchReport is the alias shape of one pane's last agy hook report.
type HooksOrchReport = hooksOrchReport

type hooksOrchReport struct {
	Conversation    string
	Path            string
	Event           string
	At              time.Time
	PromptDigest    string
	InvocationSteps int
	Settled         bool
	ToolReports     int
	LoopbackAddr    string
	PID             int
}

// HooksOrchReportInput is the normalized report fields the node parses and
// validates before calling the transition.
type HooksOrchReportInput = hooksOrchReportInput

type hooksOrchReportInput struct {
	Conversation    string
	TranscriptPath  string
	Event           string
	PromptDigest    string
	LoopbackAddr    string
	PID             int
	InvocationSteps int
	Settled         bool
}

// HooksOrchApplyReport runs the subagent decision and builds the next report.
// It returns the action and, for non-drop actions, the report to store.
// changed reports whether the stored report's activity fields differ.
func HooksOrchApplyReport(prev HooksOrchReport, in HooksOrchReportInput, prevAtProbe string, probe panebind.HookProbe, now time.Time) (act panebind.HookAction, parent string, next HooksOrchReport, changed bool) {
	act, parent = panebind.DecideSubagentHook(probe, in.Conversation, prev.Conversation, prevAtProbe)
	switch act {
	case panebind.HookDrop:
		return act, "", HooksOrchReport{}, false
	case panebind.HookSeedParent:
		next = HooksOrchReport{
			Conversation: parent, Event: "PostToolUse", At: now,
			LoopbackAddr: prev.LoopbackAddr, PID: prev.PID,
		}
		if in.LoopbackAddr != "" {
			next.LoopbackAddr = in.LoopbackAddr
		}
		if in.PID > 0 {
			next.PID = in.PID
		}
		return act, parent, next, false
	}
	next = HooksOrchReport{
		Conversation: in.Conversation, Path: in.TranscriptPath, Event: in.Event, At: now,
		PromptDigest: in.PromptDigest,
	}
	if next.Conversation == prev.Conversation {
		next.LoopbackAddr, next.PID = prev.LoopbackAddr, prev.PID
	}
	if in.LoopbackAddr != "" {
		next.LoopbackAddr = in.LoopbackAddr
	}
	if in.PID > 0 {
		next.PID = in.PID
	}
	if next.Event == "PostToolUse" && next.Conversation == prev.Conversation {
		next.Path, next.Event, next.PromptDigest = prev.Path, prev.Event, prev.PromptDigest
		next.InvocationSteps, next.Settled = prev.InvocationSteps, prev.Settled
		next.ToolReports = prev.ToolReports + 1
	} else if next.Event == "PreInvocation" {
		next.InvocationSteps = in.InvocationSteps
	} else if next.Conversation == prev.Conversation && next.PromptDigest != "" && next.PromptDigest == prev.PromptDigest {
		// Stop carries no step count. Keep the current invocation's position so a later repetition of the same
		// prompt cannot inherit this completion.
		next.InvocationSteps, next.Settled = prev.InvocationSteps, in.Settled
		next.ToolReports = prev.ToolReports
	}
	changed = prev.Conversation != next.Conversation || prev.Event != next.Event ||
		prev.PromptDigest != next.PromptDigest || prev.InvocationSteps != next.InvocationSteps ||
		prev.Settled != next.Settled || prev.ToolReports != next.ToolReports
	return act, "", next, changed
}

// HooksOrchRowOfPane returns the agent row whose PaneID matches pane.
func HooksOrchRowOfPane(m map[string]host.Agent, pane string) (host.Agent, bool) {
	for _, a := range m {
		if a.PaneID == pane {
			return a, true
		}
	}
	return host.Agent{}, false
}

// HooksOrchDoctorOptions is the narrow subset of doctor options the hooks check reads.
type HooksOrchDoctorOptions = hooksOrchDoctorOptions

type hooksOrchDoctorOptions struct {
	Lang         i18n.Lang
	Bin          string
	Dir          string
	AgyHooksFile string
	InsideNode   bool
}

// HooksOrchDoctorCheck is the hooks doctor line the node converts to DoctorCheck.
type HooksOrchDoctorCheck = hooksOrchDoctorCheck

type hooksOrchDoctorCheck struct {
	Name   string
	Items  []string
	Status string
	Detail string
	Hint   string
}

const hooksOrchCheckName = "agy-hooks"

// HooksOrchCheck reports installed, missing or stale Persona entries in agy's
// hooks file. Missing is a warning, not a failure.
func HooksOrchCheck(d HooksOrchDeps, opts HooksOrchDoctorOptions) HooksOrchDoctorCheck {
	c := HooksOrchDoctorCheck{Name: hooksOrchCheckName, Items: []string{}}
	home, _ := os.UserHomeDir()
	want, err := d.Wanted(opts.Bin, opts.Dir, home)
	if err != nil {
		c.Status, c.Detail = "warn", err.Error()
		return c
	}
	wantMCP, _ := d.MCPWanted(opts.Bin, opts.Dir, home)
	st, err := d.PluginState(opts.AgyHooksFile, want, wantMCP)
	if err != nil {
		c.Status, c.Detail = "warn", i18n.T(opts.Lang, "node-doctor.agy_hooks_unreadable", i18n.Args{"error": d.Shorten(err.Error(), 60)})
		return c
	}
	switch st {
	case "installed":
		c.Status, c.Detail = "ok", i18n.T(opts.Lang, "node-doctor.agy_hooks_installed")
	case "stale":
		c.Status = "warn"
		c.Detail = i18n.T(opts.Lang, "node-doctor.agy_hooks_stale")
		c.Hint = i18n.T(opts.Lang, "node-doctor.agy_hooks_hint")
	default:
		if HooksOrchOptedOut(opts.Dir, d.OffFile) {
			c.Status, c.Detail = "ok", i18n.T(opts.Lang, "node-doctor.agy_hooks_off")
			return c
		}
		c.Status = "warn"
		c.Detail = i18n.T(opts.Lang, "node-doctor.agy_hooks_missing")
		c.Hint = i18n.T(opts.Lang, "node-doctor.agy_hooks_hint")
	}
	return c
}

// HooksOrchFix writes the entries again when missing or stale, unless the
// person removed them or the check runs inside the node RPC (read-only).
func HooksOrchFix(d HooksOrchDeps, opts HooksOrchDoctorOptions) bool {
	if opts.AgyHooksFile == "" || opts.InsideNode {
		return false
	}
	if HooksOrchOptedOut(opts.Dir, d.OffFile) {
		return false
	}
	home, _ := os.UserHomeDir()
	want, err := d.Wanted(opts.Bin, opts.Dir, home)
	if err != nil {
		return false
	}
	wantMCP, _ := d.MCPWanted(opts.Bin, opts.Dir, home)
	hc, mc, _, _ := d.Reconcile(opts.AgyHooksFile, want, wantMCP)
	return hc || mc
}

// HooksOrchCommandCLI runs `personad node agy-hooks [status|install|uninstall]`.
func HooksOrchCommandCLI(d HooksOrchDeps, args []string, out io.Writer) error {
	home, err := d.UserHome()
	if err != nil {
		return err
	}
	dir := d.DataDir(home)
	_, bin, err := d.SelfProgram(home, dir)
	if err != nil {
		return err
	}
	bin = d.ProgramForDir(context.Background(), d.SocketPath(), home, dir, bin)
	path := d.HooksFileForHome(home)
	say := func(format string, a ...any) { fmt.Fprintf(out, format+"\n", a...) }
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	if len(args) > 1 {
		return fmt.Errorf("usage: personad node agy-hooks [status|install|uninstall]")
	}
	switch sub {
	case "status":
		want, err := d.Wanted(bin, dir, home)
		if err != nil {
			return err
		}
		wantMCP, _ := d.MCPWanted(bin, dir, home)
		st, err := d.PluginState(path, want, wantMCP)
		if err != nil {
			return err
		}
		say("agy-hooks: %s (%s)", st, path)
	case "install":
		_ = os.Remove(filepath.Join(dir, d.OffFile))
		want, err := d.Wanted(bin, dir, home)
		if err != nil {
			return err
		}
		wantMCP, _ := d.MCPWanted(bin, dir, home)
		if _, _, he, me := d.Reconcile(path, want, wantMCP); he != nil {
			return he
		} else if me != nil {
			return me
		}
		say("agy-hooks: installed in %s", path)
	case "uninstall":
		if err := os.WriteFile(filepath.Join(dir, d.OffFile), nil, 0o600); err != nil {
			return err
		}
		changed, err := d.UninstallHooks(path)
		if err != nil {
			return err
		}
		say("agy-hooks: %s (%s)", map[bool]string{true: "removed", false: "not installed"}[changed], path)
	default:
		return fmt.Errorf("usage: personad node agy-hooks [status|install|uninstall]")
	}
	return nil
}
