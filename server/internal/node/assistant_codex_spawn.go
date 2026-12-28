package node

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) codexAssistantArgs(key string, boundary bool) []string {
	args := []string{"--disable", "memories", "--enable", "mcp_tool_list_changed"}
	if boundary {
		args = append(args, n.codexBoundaryArgs(key)...)
	}
	return args
}

// codexAppServerScript starts an unmanaged Codex for Assistant or model discovery.
// An absolute executable bypasses the shell function that forwards the subcommand and configuration.
func (n *Node) codexAppServerScript(name string) string {
	if argv, ok := n.codexArgv(name); ok && len(argv) == 1 && filepath.IsAbs(argv[0]) {
		return codexstart.AssistantPathPrelude + scriptPath(argv[0]) + ` app-server "$@"`
	}
	return codexShell(n.launcherForScript(name))
}

// codexShell runs the launcher with `codex` turned into `codex <its flags> app-server <ours>`: the launcher's
// function sets what it sets (env, -c model_provider, -m …) exactly as when it starts the TUI.
// Use alias-safe definitions and calls: zsh expands aliases while parsing the script.
func codexShell(launcher string) string { return codexstart.CodexShell(launcher, "app-server") }

func (n *Node) spawnCodex(id, cwd, launcher string, resume, spare bool, options ...modelExecution) (*assistantProc, error) {
	return n.spawnCodexWithMode(id, cwd, launcher, resume, spare, "", options...)
}

// codexAssistantCommand is the command that runs the Codex assistant's app-server with launcher in shell.
func (n *Node) codexAssistantCommand(shell, launcher string, args []string, resume bool) *exec.Cmd {
	return nodeassistant.CodexAssistantCommand(w123bCodexCommandDeps{n}, shell, launcher, args, resume)
}
func (n *Node) spawnCodexWithMode(id, cwd, launcher string, resume, spare bool, mode string, options ...modelExecution) (*assistantProc, error) {
	return n.spawnAssistantAppServer("codex", id, cwd, launcher, resume, spare, mode, options...)
}

func (n *Node) spawnAssistantAppServer(agent, id, cwd, launcher string, resume, spare bool, mode string, options ...modelExecution) (*assistantProc, error) {
	if agent == traexAgent {
		// The in-tree TRAE app-server launch is retired; active TRAE is owned by the runtime/remote-driver extension.
		// The closed family and its read-only history remain, but the main repository no longer starts the CLI.
		return nil, unsupportedAgentTypeError(traexAgent)
	}
	execution := executionOption(options)
	if err := execution.check(agent); err != nil {
		return nil, err
	}
	var source codexSource
	if agent == "codex" && (resume || id != "") {
		if !resume {
			return nil, errCodexAssistantThreadUnresolved
		}
		st, _ := n.state.get(id)
		var err error
		if cwd, err = n.codexAssistantResumeDir(id, st); err != nil {
			return nil, err
		}
		var ok bool
		source, ok = n.codexAssistantResumeSource(id, nil)
		if !ok {
			return nil, errCodexAssistantThreadUnresolved
		}
	}
	if err := n.prepareAssistantCwd(cwd, execution.Strict); err != nil {
		return nil, err
	}
	var catalog string
	if id != "" {
		catalog = n.launchCatalog(context.Background(), id, cwd, "", false, false)
	}
	procOrigin := execution.Origin
	if procOrigin == "" && !execution.OriginKnown && id != "" {
		procOrigin = n.assistantOrigin(id)
	}
	visitor := execution.Visitor || n.isVisitorSession(id)
	var visitorID string
	if visitor && !resume && execution.StartupContext != nil {
		visitorID = newIDFrom(execution.StartupContext)
	}
	if visitor && !resume && visitorID == "" {
		return nil, nodekit.ErrVisitorMismatch
	}
	var root, memDir string
	if procOrigin == originInbox || visitor {
		root = n.realDir(cwd)
	} else {
		root, memDir = n.codexDirs(cwd)
	}
	key := "proc-" + randHex(8)
	shell, err := interactiveShell()
	if err != nil {
		return nil, err
	}
	startup := codexThreadOptions{mode: mode}
	var writePolicy proto.AssistantWriteBoundary
	personaMCPOnly := n.hubSupportsPersonaContracts()
	var cmd *exec.Cmd
	startup.compactLimit = n.assistantCompactionPolicy(launcher, cwd, "", execution).codexLimit()
	startup.compactPrompt = n.assistantCompactInstructions(id)
	if procOrigin != originInbox && !visitor {
		writePolicy = n.launchWritePolicy(context.Background(), id, execution)
	}
	args := n.codexAssistantArgs(key, !writePolicy.IsZero())
	if visitor {
		args = agentexec.VisitorCodexArgs(n.bin, n.dir, firstNonEmpty(visitorID, id, key), true)
	}
	cmd = n.codexAssistantCommand(shell, launcher, args, resume)
	if source.home != "" {
		cmd.Env = identity.Environment(cmd.Env, "CODEX_HOME="+source.home)
	}
	cmd.Dir = root
	gateEnv, releaseGates, nameGates := n.assistantLarkEnvNamed(cwd, id) // its addresses at the gate proxy go with the process
	categories := categoriesFromEnv(gateEnv)
	started := false
	defer func() {
		if !started {
			releaseGates()
		}
	}()
	// The app-server runs in a runner named by its process key (sessionhost_codex.go): it outlives this node
	// process, and a hot update hands it to the next one instead of stopping it.
	var runner *runnerProcess
	var proc atomic.Pointer[assistantProc]
	if runner, err = n.prepareCodexRunner(key, id, agent); err != nil {
		return nil, err
	}
	defer runner.abort()
	runner.retire = codexRunnerRetire(n.dir, &proc)
	gateEnv = runnerGateEnv(gateEnv, runner.endpoints().GateBase, n.gateProxyAddr())
	cmd.Env = identity.Environment(cmd.Env, gateEnv...)
	cmd.Env = identity.Environment(cmd.Env, modelSourceEnvironment(sourceSession(assistantModelSource(execution), id), n.bin)...)
	if agent == "codex" {
		cmd, err = n.confineCodexStart(writePolicy, cwd, cmd)
		if err != nil {
			return nil, err
		}
	}
	cmd.SysProcAttr = osproc.SessionGroupAttr()
	msysCmdLine(cmd)
	var stdin io.WriteCloser
	var stdout, stderr io.ReadCloser
	wait := runner.wait
	launchCtx, launchCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err = runner.start(launchCtx, noderunner.CommandSpec(cmd)); err != nil {
		launchCancel()
		return nil, fmt.Errorf("start %s: %w", launcher, err)
	}
	launchCancel()
	stdin, stdout, stderr = runner, runner.stdout, runner.stderr
	cmd.Process, _ = os.FindProcess(runner.childPID)
	started = true
	processExecution := execution
	processExecution.StartupContext = nil // a live or resident process must never keep the completed RPC's context
	if processExecution.IsRouter() || n.isRouterSession(id) {
		processExecution.SessionProfile = assistantwire.SessionProfileRouter
	}
	p := &assistantProc{runner: runner, id: id, agent: agent, launcher: launcher, cwd: cwd, cmd: cmd, stdin: stdin, exited: make(chan struct{}), cleaned: make(chan struct{}), exitDone: make(chan struct{}),
		codexRoutine: processExecution.codexRoutineScope(firstNonEmpty(mode, n.codexPermissionMode(id))),
		stderrDone:   make(chan struct{}),
		born:         time.Now(), lastActive: time.Now(), model: processExecution, fingerprint: n.executionFingerprint(launcher, processExecution), procKey: n.processKey(launcher, processExecution),
		catalogDigest: catalog, personaMCPOnly: personaMCPOnly, categories: categories, origin: procOrigin, visitor: visitor,
		pidStart: assistantPIDStart(cmd), writeLaunchPolicy: writePolicy}
	proc.Store(p)
	c := &codexConn{n: n, p: p, key: key, visitorID: visitorID, memDir: memDir, pending: map[int64]chan codexReply{}, asks: map[string]context.CancelFunc{}, files: map[string][]string{},
		nameGates: nameGates, resumeSource: source}
	p.cx = c
	trackCodexProtocol(c)
	n.mu.Lock()
	n.processes.Register("", key, p)
	n.mu.Unlock()
	go n.watchCodexStderr(p, agent, key, stderr)
	n.bindOwner(p)
	liveAssistants.Store(p, struct{}{})
	go c.read(stdout)
	go n.watchCodexExit(p, c, key, wait, releaseGates)

	ctx, cancel := context.WithTimeout(context.Background(), codexStartTimeout)
	defer cancel()
	if err := c.start(ctx, id, root, resume, startup); err != nil {
		p.stop()
		return nil, fmt.Errorf("%s（%s app-server）没有启动起来: %w", launcher, agent, err)
	}
	// A new thread receives its session ID in c.start.
	if id == "" {
		digest := n.launchCatalog(ctx, firstNonEmpty(visitorID, p.id), cwd, "", false, false)
		p.mu.Lock()
		p.catalogDigest = digest
		p.mu.Unlock()
	}
	if !spare && n.publishSession(p) && agent == "codex" { // with its thread id, a new thread's too (write_boundary_starts.go)
		n.recordWriteBoundaryStart(p.id, execution.IsMain, procOrigin == originInbox, writePolicy)
	}
	return p, nil
}

// watchCodexStderr keeps the last lines an app-server printed on stderr (what a failed start said) and logs its errors,
// until its stderr ends.
func (n *Node) watchCodexStderr(p *assistantProc, agent, key string, stderr io.Reader) {
	nodeassistant.WatchCodexStderr(w123StartProc{p}, n.logger, agent, key, stderr)
}

// watchCodexExit waits for an app-server conversation's process (its own child, or the app-server in a runner,
// started here or taken over from an earlier node process) to end, takes it out of the node's tables and releases
// what its start held. A runner handed over to the next node process never ends here: its wait never returns.
func (n *Node) watchCodexExit(p *assistantProc, c *codexConn, key string, wait func() error, releaseGates func()) {
	defer close(p.exitDone)
	waitErr := wait()
	// Out of the tables before anything slower: the pid is free for the system to reuse from here on.
	// A replaced process's late exit is not confused with the current one (detachReaped checks the table).
	id, _ := nodeassistant.ExitSnapshot(p)
	owner, wasSpare, recovery := n.detachReaped(p, id, key, nil)
	if p.runner == nil && p.stopped.Load() {
		osproc.SweepGroup(p.cmd.Process.Pid, assistantGroupSweep)
	}
	releaseGates()
	c.mu.Lock()
	c.closed = true
	for _, cancel := range c.asks {
		cancel()
	}
	c.mu.Unlock()
	forgetCodexLedger(c)
	nodeassistant.ReportExit(p.exited, p.cleaned, p.runner.cleanupDone(), func() { liveAssistants.Delete(p) })
	n.retireAuthority(true, p, false) // kept by a handover while its group was being swept
	if wasSpare || id == "" {
		return
	}
	if recovery != nil {
		owner.finishAssistantRecoveryOnExit(p, recovery, waitErr)
		return
	}
	o := p.ownerOr(owner)
	o.recordAssistantExitError(id, p, waitErr)
	o.emitLive(p, "")
	o.notifySessions()
}

// codexDirs is the workspace and the memory directory (made if missing) as Codex gets them, symlinks resolved: both
// are writable roots, and its macOS sandbox refuses one with a symlink in it (~/.persona → .persona, a ~/.claude kept in
// dotfiles), turning every command down before it runs. Only Codex sees the real paths; the session keeps its cwd.
func (n *Node) codexDirs(cwd string) (root, memDir string) {
	memDir = n.memoryForUse(cwd)
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		n.logger.Printf("assistant codex: memory dir: %v", err)
	}
	return n.realDir(cwd), n.realDir(memDir)
}

func (n *Node) realDir(dir string) string {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		n.logger.Printf("assistant codex: resolve %s: %v", dir, err)
		return dir
	}
	return real
}

// codexSparePort is one send's access to the node primitives codexspare needs
// to reconcile a fresh Codex cold start after a recycled adopted spare.
type codexSparePort struct{ n *Node }

func (p codexSparePort) AbandonFreshStart(id string) {
	p.n.state.delete(id)
	p.n.mu.Lock()
	delete(p.n.paths, id)
	delete(p.n.pathsAt, id)
	delete(p.n.modes, id)
	p.n.mu.Unlock()
}

func (p codexSparePort) Lock(id string) func() { return p.n.assistantExec().Life().Take(id) }

// w123bCodexCommandDeps adapts the node's launcher registry and shell/PowerShell
// helpers to the extracted Codex command builder.
type w123bCodexCommandDeps struct{ n *Node }

func (d w123bCodexCommandDeps) BaseEnv() []string {
	return withoutEnv(os.Environ(), []string{categoriesEnv, categoriesFileEnv})
}
func (d w123bCodexCommandDeps) ClearEnv(env, clear []string) []string { return withoutEnv(env, clear) }
func (d w123bCodexCommandDeps) NodeDir() string                       { return d.n.dir }
func (d w123bCodexCommandDeps) LauncherForScript(name string) string {
	return d.n.launcherForScript(name)
}
func (d w123bCodexCommandDeps) ManagedLauncher(name string) (proto.ManagedLauncher, bool) {
	return d.n.managedLauncher(name)
}
func (d w123bCodexCommandDeps) CodexCatalog(l proto.ManagedLauncher) string {
	catalog, _ := d.n.codexCatalogFor(l)
	return catalog
}
func (d w123bCodexCommandDeps) ManagedEnv(l proto.ManagedLauncher) []string { return managedEnv(l) }
func (d w123bCodexCommandDeps) LaunchArgv(agent string, args, respArgs []string, respEffort, respModel string, respEnv []string, catalog string) []string {
	return launchArgv(agent, args, respArgs, respEffort, respModel, respEnv, catalog)
}
func (d w123bCodexCommandDeps) LauncherDefaultEffort(l proto.ManagedLauncher) string {
	return launcherDefaultEffort(l)
}
func (d w123bCodexCommandDeps) EnvClearFor(l proto.ManagedLauncher) []string { return envClearFor(l) }
func (d w123bCodexCommandDeps) OtherSpelling(key string) []string            { return otherSpelling(key) }
func (d w123bCodexCommandDeps) ShellEnvCarriers(assignments []string) (args, env []string) {
	return codexShellEnvCarriers(assignments)
}
func (d w123bCodexCommandDeps) ShellFlag(shell string) string { return shellFlag(shell) }
func (d w123bCodexCommandDeps) WithOpGuardEnv(env []string, dir string) []string {
	return withOpGuardEnv(env, dir)
}
func (d w123bCodexCommandDeps) PowerShellCodexCommand(command string, args []string, routeCodex bool) string {
	return powerShellCodexCommand(command, args, routeCodex)
}
func (d w123bCodexCommandDeps) PowerShellProcessScript(command string) string {
	return powerShellProcessScript(command)
}
func (d w123bCodexCommandDeps) PowerShellManagedEnvironment(managed []string) string {
	return powerShellManagedEnvironment(managed)
}
func (d w123bCodexCommandDeps) AppServerScript(launcher string) string {
	return d.n.codexAppServerScript(launcher)
}
