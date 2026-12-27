package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/turnresume"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const assistantShellReady = "__PERSONA_ASSISTANT_SHELL_READY__"

// An assistant process that exits within assistantEarlyExit of starting failed to start: its last assistantStderrTail
// stderr lines go to the log.
const (
	assistantEarlyExit  = 30 * time.Second
	assistantStderrTail = 5
	assistantGroupSweep = time.Second
)

// assistantStartWait: how long a send that started a fresh process waits for its first output before answering. A
// launcher that cannot start (its node socket gone, a shell error) exits within a second or two; the message written
// to it is lost, so the send fails with what it printed instead of leaving the message at "Delivering" for good.
var assistantStartWait = 8 * time.Second

// A launcher whose command is missing for a moment is started again a few times before the send fails (#2581):
// Claude Code's auto-updater reinstalls it with npm, which moves the old install away and writes the new one about
// 2.5 s later, and a machine with old long-running claude processes reinstalls every minute or two. A start in that
// window got "command not found: claude" and the user saw "send to claude: write |1: file already closed".
var (
	assistantStartRetries    = 3
	assistantStartRetryDelay = 2 * time.Second
)

// awaitStart waits up to d for a freshly spawned process to start; one that exits first failed to start, and the
// error says what it printed. Still starting after d counts as started (a slow SessionStart hook).
func (p *assistantProc) awaitStart(d time.Duration) error {
	return nodeassistant.AwaitStart(w123StartProc{p}, d)
}

// startFailure is the error for a fresh process that exited before it started: how long it lived and its last stderr
// lines. It waits a little for the process to exit and its stderr to be read to the end: a write to it fails as soon
// as it is gone, before the output saying why has been read.
func (p *assistantProc) startFailure() error {
	return nodeassistant.StartFailure(w123StartProc{p})
}

// refusedSessionID recognizes Claude's startup refusal for this ID. The runner can report exit while the node is
// still processing its last stdout line, so wait for the reader before deciding the CLI never started.
func (p *assistantProc) refusedSessionID() bool {
	return nodeassistant.RefusedSessionID(w123StartProc{p})
}

// assistantHasResumeTranscript also checks the selected Claude profile when discovery misses it.
func (n *Node) assistantHasResumeTranscript(id, configDir string, checkClaudeProfile bool) bool {
	if n.transcriptPath(id) != "" {
		return true
	}
	if !checkClaudeProfile || !n.claudeResumeFallback(id, configDir, true) {
		return false
	}
	n.logf("assistant %s: resuming Claude using a transcript found directly in its profile", short(id))
	return true
}

// claudeResumeFallback checks the start's profile against discovery policy. A scoped node also needs positive
// transcript evidence for its own working directory, including when Claude reports a collision.
func (n *Node) claudeResumeFallback(id, configDir string, requireTranscript bool) bool {
	if configDir == "" || !validID(id) {
		return false
	}
	dir := n.assistantConfigPath(configDir)
	if n.sessionScope != nil {
		return sessionScopeWithin(n.sessionScope.claude, filepath.Join(dir, "projects")) &&
			nodekit.ClaudeProfileHasTranscript(dir, id, n.scopedTranscriptAllows)
	}
	var blocked []string
	if d := n.cdirs; d != nil {
		d.mu.Lock()
		blocked = slices.Clone(d.blocked)
		d.mu.Unlock()
	}
	def := n.expandClaudeDir(n.defaultClaudeDir())
	// An unavailable real path leaves the spelling for the exclusion checks.
	real, _ := filepath.EvalSymlinks(dir)
	defReal, _ := filepath.EvalSymlinks(def)
	localProfile := filepath.Dir(dir) == filepath.Join(n.dir, "profiles")
	return !n.claudeProfileExcluded(dir, real, def, defReal, blocked, n.lazyOwnPersona(), localProfile) &&
		(!requireTranscript || nodekit.ClaudeProfileHasTranscript(dir, id, nil))
}

// missingCommand: the process exited because its shell found no such command (exit status 127, "command not found"),
// as while Claude Code is being reinstalled.
func (p *assistantProc) missingCommand() bool {
	return nodeassistant.MissingCommand(w123StartProc{p})
}

// startRefusal is err, the failed start of p, coded when what is missing is plain from what it printed
// (docs/assistant/onboarding.md 4.6): Claude Code itself (claude_missing: the shell has no claude, or `personad launch` found
// none), or the launcher (launcher_missing: a ~/.zshrc function or alias that is gone). The hub says it in plain words
// and keeps err's text as the detail (apierr.Call); nothing was delivered.
func (p *assistantProc) startRefusal(err error) error {
	return nodeassistant.StartRefusal(w123StartProc{p}, err)
}

// assistantStartupRefusal is for startup failures before assistantSend calls the input writer.
func assistantStartupRefusal(err error) error {
	var coded *rpc.Error
	if errors.As(err, &coded) && coded.Code != "" {
		return err
	}
	var data map[string]any
	if errors.Is(err, errAssistantOriginUnknown) {
		data = map[string]any{"reason": assistantwire.ReasonOriginUnavailable}
	}
	return host.Mark(refusal(assistantwire.CodeAssistantStartFailed, err.Error(), data), err)
}

// spawnAssistant starts the conversation's process for its launcher's agent: claude -p (spawnClaude) or codex
// app-server (spawnCodex). A new Codex conversation (id "") gets its id from Codex.
func (n *Node) spawnAssistant(id, cwd, launcher string, resume, spare bool, options ...modelExecution) (*assistantProc, error) {
	return n.spawnAssistantWith(id, cwd, launcher, resume, spare, spawnRound{}, options...)
}

// spawnAssistantWith is spawnAssistant for a round of the background supervisor too (round, assistant_round.go): a Claude
// process resumed at its anchor with the round's tools. Only Claude takes a round (superviseRound).
func (n *Node) spawnAssistantWith(id, cwd, launcher string, resume, spare bool, round spawnRound, options ...modelExecution) (*assistantProc, error) {
	done, err := n.reload.enter()
	if err != nil {
		return nil, err
	}
	defer done()
	agent := n.agentOf(launcher)
	if isGuest, isRoom, guestKind, guestTools, _ := n.guestSessionInfo(id, cwd); isGuest {
		if checkGuestToolsForKind(guestKind, guestTools) != nil {
			if isRoom {
				return nil, errRoomRecord
			}
			return nil, errGuestAgent
		}
		if err := n.checkGuestCwd(isRoom, cwd); err != nil {
			return nil, err
		}
		if agent != "claude" {
			// A guest (a meeting's room too) runs on Claude Code only, whatever starts its process: on a launcher
			// that runs another agent by now it would get that agent's tools and the owner's setup. assistant.send
			// refuses it before this; a compaction (assistant_compact.go) resumes a process that is not running
			// through here alone.
			return nil, errGuestAgent
		}
	} else if (executionOption(options).Visitor || n.isVisitorSession(id)) && agent != "claude" {
		n.logVisitorWithoutIsolation(id, cmp.Or(agent, launcher))
	}
	if agent == traexAgent {
		// The main-repo TRAE app-server launch is retired; active TRAE runs on the runtime/remote-driver extension.
		// Refuse instead of falling through to the Claude spawner, which would start the wrong agent on this id.
		return nil, unsupportedAgentTypeError(traexAgent)
	}
	if rt, ok := runnerRuntimes[agent].(codexRunner); ok {
		// Codex runs its app-server through its runtime adapter, hosted in a runner with runner hosting on
		// (sessionhost_codex.go).
		return rt.spawn(n, id, cwd, launcher, resume, spare, "", options...)
	}
	if id == "" {
		id = newUUID()
	}
	return n.spawnClaudeWith(id, cwd, launcher, resume, spare, round, options...)
}

// claudeAssistantMCPAndTools are a conversation's --mcp-config and tool permission flags.
func (n *Node) claudeAssistantMCPAndTools(id, cwd string, legacyMCP bool) []string {
	return n.claudeAssistantMCPAndToolsFor(id, cwd, legacyMCP, "")
}

// claudeAssistantMCPAndToolsFor is claudeAssistantMCPAndTools for a process with tool set toolSet ("" the assistant's
// own): a supervision round (roundToolSet) mounts only Persona's server, which asks the manager for the round's tools,
// with no extension or other MCP server (--strict-mcp-config) and only the built-ins roundBuiltinTools.
func (n *Node) claudeAssistantMCPAndToolsFor(id, cwd string, legacyMCP bool, toolSet string) []string {
	flags, _ := n.claudeAssistantMCPFlags(id, cwd, legacyMCP, toolSet, n.assistantOrigin(id) == originInbox, n.preparedMCPMounts(cwd), false)
	return flags
}

// visitorMCPAndTools returns the isolated MCP and tool flags for a visitor-tree conversation: Persona's MCP server
// alone with --strict-mcp-config, no built-in tools (--tools ""), and only Persona MCP tools allowed.
func (n *Node) visitorMCPAndTools(id string, legacyMCP bool) []string {
	return nodekit.VisitorMCPFlags(n.bin, nodekit.AssistantMCPEnv(id, n.dir), n.assistantTools(legacyMCP), legacyMCP)
}

// claudeAssistantMCPFlags: direct is a conversation under the direct prompt profile (direct_prompt.go): Claude Code's
// whole built-in tool set in place of the assistant's list. A guest, a supervision round and an Inbox conversation keep
// theirs; the MCP servers, permission and deny rules are the same.
func (n *Node) claudeAssistantMCPFlags(id, cwd string, legacyMCP bool, toolSet string, inbox bool, mounts assistantwire.AssistantMCPMounts, direct bool) ([]string, bool) {
	if isGuest, _, kind, guestTools, _ := n.guestSessionInfo(id, cwd); isGuest { // assistant_guest.go: nothing else of the below
		st, _ := n.state.get(id)
		return n.guestMCPAndTools(id, kind, guestTools, meetingWebReadAllowed(kind, st.GuestWebRead), legacyMCP), false
	}
	if n.isVisitorSession(id) {
		return n.visitorMCPAndTools(id, legacyMCP), false
	}
	inbox = toolSet == "" && inbox
	builtins := assistantBuiltinTools
	var extensions []proto.AssistantMCPServer
	var inboxRead, inboxDeny []string
	if toolSet == "" {
		if inbox {
			builtins = assistantInboxBuiltinTools
			inboxRead, inboxDeny = n.inboxReadRules(), n.inboxSecretDenyRules() // inbox_policy.go
		} else if direct {
			builtins = directBuiltinTools
		}
		extensions = n.assistantLark(context.Background()).MCPServers // assistant_mcp.go
	} else {
		builtins = roundBuiltinTools
	}
	return nodeassistant.BuildClaudeMCPFlags(n.bin, n.dir, id, cwd, legacyMCP, toolSet, inbox, mounts,
		builtins, n.assistantTools(legacyMCP), extensions, inboxRead, inboxDeny, n.healthDenyRules(cwd)) // healthdeny.go
}

func claudeShellBuiltins(goos, tools string) string { return nodekit.ClaudeShellBuiltins(goos, tools) }

// assistantCLICommand is the command that runs the conversation's claude on the CLI: an interactive shell so ~/.zshrc
// defines the launcher function, "$@" passing our flags through; itself: Claude Code's executable past a `claude` alias
// or function instead (claudeItself). In the agent sandbox when it is on (agentsandbox.go). A managed launcher's shell
// is not wrapped: it runs `personad launch`, which fetches the launcher's settings outside the sandbox and wraps only
// the agent it execs (launchExec).
func (n *Node) assistantCLICommand(shell, launcher, cwd string, itself bool, args, env []string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		env = osproc.PowerShellEnvironment(shell, env)
		env = append(withoutEnv(env, []string{claude.PowerShellToolEnv}), claude.PowerShellToolEnv+"=1")
	}
	command := n.launcherCommandIn(launcher, envValue(env, "CLAUDE_CONFIG_DIR"), scriptPath)
	if itself {
		command = commandInProfile(localClaudeCommand(), envValue(env, "CLAUDE_CONFIG_DIR"), scriptPath)
	}
	// Restore command gates after shell startup resets PATH. SessionStart does
	// the same for Bash tool calls after Claude restores its shell snapshot.
	prefix := ""
	if bin := envValue(env, "PERSONA_ASSISTANT_BIN"); bin != "" && envValue(env, "PERSONA_ASSISTANT") == "1" {
		prefix = "export PATH=" + scriptPath(bin) + `:"$PATH"; `
		if runtime.GOOS == "windows" {
			prefix = "$env:PATH = " + powerShellQuote(bin+string(os.PathListSeparator)) + " + $env:PATH; "
		}
	}
	// Clear the shell default after login scripts as well as in the runner
	// environment. A forced effort otherwise overrides every session control.
	env = withoutEnv(env, []string{assistantEffortEnv})
	if runtime.GOOS == "windows" {
		prefix += "$env:CLAUDE_CODE_EFFORT_LEVEL = $null; "
	} else {
		prefix += "unset CLAUDE_CODE_EFFORT_LEVEL; "
	}
	argv := append([]string{shell, shellFlag(shell), prefix + `echo ` + assistantShellReady + `; ` + command + ` "$@"`, "persona"}, args...)
	if runtime.GOOS == "windows" {
		argv = shellCLICommand(context.Background(), shell, prefix+"[Console]::Out.WriteLine("+powerShellQuote(assistantShellReady)+"); "+command, args).Args
	}
	if _, managed := n.managedLauncher(launcher); !managed {
		base := env
		argv, env, _ = wrapAgent("assistant", n.home, n.dir, cwd, settingsArgs(args),
			func() *sandbox.StatusReason { return claudeInnerReason(args, base, cwd, n.home, n.claudeConfigDirs()) }, argv, env, n.logger.Printf)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = cwd, env
	return cmd
}

func (n *Node) spawnClaude(id, cwd, launcher string, resume, spare bool, options ...modelExecution) (*assistantProc, error) {
	return n.spawnClaudeWith(id, cwd, launcher, resume, spare, spawnRound{}, options...)
}

func (n *Node) spawnClaudeWith(id, cwd, launcher string, resume, spare bool, round spawnRound, options ...modelExecution) (*assistantProc, error) {
	return n.spawnClaudeWithOS(runtime.GOOS, id, cwd, launcher, resume, spare, round, options...)
}

func (n *Node) spawnClaudeWithOS(goos, id, cwd, launcher string, resume, spare bool, round spawnRound, options ...modelExecution) (*assistantProc, error) {
	if goos == "windows" {
		home, _ := os.UserHomeDir()
		cwd = claudeHomeStartDirectory(goos, "claude", cwd, home, n.assistantDirOf(".persona/assistant"))
	}
	if round.anchor != "" {
		isGuest, _, _, _, _ := n.guestSessionInfo(id, cwd)
		if !resume || spare || isGuest {
			return nil, errors.New("a supervision round resumes a Claude conversation")
		}
	}
	execution := executionOption(options)
	startCtx := nodekit.StartContext(execution.StartupContext)
	if err := startCtx.Err(); err != nil {
		if proto.IsExternalLauncher(launcher) {
			return nil, externalAdapterError(startCtx, err)
		}
		return nil, err
	}
	if err := execution.check("claude"); err != nil {
		return nil, err
	}
	resolvedModel, err := n.resolveClaudeModelArg(startCtx, launcher, execution.Model)
	if err != nil {
		return nil, err
	}
	if err := n.checkExternalAssistant(startCtx, id, launcher, execution, spare); err != nil {
		return nil, err
	}
	isGuest, isRoom, guestKind, guestTools, _ := n.guestSessionInfo(id, cwd)
	visitor := !isGuest && (execution.Visitor || n.isVisitorSession(id))
	router := !isGuest && !visitor && (execution.IsRouter() || n.isRouterSession(id))
	if visitor && (spare || round.anchor != "") {
		return nil, nodekit.ErrVisitorWarm
	}
	if router && (spare || round.anchor != "") {
		return nil, refusal(assistantwire.CodeRouterRuntimeUnsupported, "router session cannot use a warm spare or supervision round", nil)
	}
	if visitor && proto.IsExternalLauncher(launcher) {
		n.logVisitorWithoutIsolation(id, launcher)
	}
	if isGuest {
		if checkGuestToolsForKind(guestKind, guestTools) != nil {
			if isRoom {
				return nil, errRoomRecord // a meeting's room never runs with the assistant's tools
			}
			return nil, errGuestAgent
		}
		if err := n.checkGuestCwd(isRoom, cwd); err != nil {
			return nil, err
		}
	}
	if err := n.prepareAssistantCwd(cwd, execution.Strict); err != nil {
		return nil, err
	}
	catalog := n.launchCatalog(startCtx, id, cwd, round.toolSet, isGuest, !isGuest && !visitor && !execution.TurnResumeToolsDisabled)
	guest := isGuest // a guest, a meeting's room too (assistant_guest.go)
	isolated := guest || visitor
	var writePolicy proto.AssistantWriteBoundary
	if !isolated {
		writePolicy = n.launchWritePolicy(startCtx, id, execution)
	}
	execution.ConfigDir, err = n.assistantProfileSelection(context.Background(), id, launcher, execution.ConfigDir, resume)
	if err != nil {
		return nil, err
	}
	configDir := n.assistantConfigDir(launcher, execution.ConfigDir)
	configPath := n.assistantConfigPath(execution.ConfigDir)
	if isolated {
		// Guests and visitors never load owner source settings; only create their private profile.
		if err := os.MkdirAll(configPath, 0o700); err != nil {
			return nil, err
		}
	} else if err := n.prepareAssistantProfile(configPath); err != nil {
		return nil, err
	}
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--include-partial-messages"}
	args, err = nodeassistant.AppendSystemPromptArgs(args, goos, n.localSystemLayer(cwd, execution), isolated, n.taskInstructionFile)
	if err != nil {
		return nil, err
	}
	// Persona's hooks: a plugin, or in --settings for a claude that loads none (hooksplugin.go).
	settings, hooks := n.claudeStartSettings(startCtx, launcher, "assistant", cwd, configPath)
	if !isolated {
		var sourceErr error
		settings, sourceErr = n.sourceClaudeSettings(startCtx, launcher, cwd, settings, configPath, sourceSession(assistantModelSource(execution), id))
		if sourceErr != nil {
			return nil, sourceErr
		}
	}
	compaction := n.assistantCompactionPolicy(launcher, cwd, settings, execution)
	// The direct prompt profile (direct_prompt.go); never a guest's, visitor's or supervision round's process.
	procOrigin := execution.Origin
	if procOrigin == "" && !execution.OriginKnown && id != "" {
		procOrigin = n.assistantOrigin(id)
	}
	compaction.direct = nodekit.DirectRole(execution.IsMain, execution.SupervisionRole, execution.DirectLeader, procOrigin == originInbox) && !isolated && !router && round.toolSet == "" && n.preparedPrompt(cwd).direct
	if hooks == "" && n.launcherOwnSettings(startCtx, launcher) != "" {
		compaction.ownSettings = ""
	}
	toolSearch := n.assistantToolSearch(launcher, execution.Model, compaction)
	if visitor {
		toolSearch = toolSearchStart{env: "false", forceOff: true}
	}
	compaction.toolSearchOff = toolSearch.forceOff
	if toolSearch.forceOff && !visitor {
		n.logger.Printf("assistant %s: starts with every tool loaded: %s refused tool search for model %q", short(id), launcher, execution.Model)
	}
	// The node resolves the original upstream before substituting the local endpoint.
	// A launcher/policy overriding our final settings simply never reaches it.
	startedCacheProxy := false
	var runner *runnerProcess
	var cacheProxy assistantCacheProxy
	var cacheNoProxyUpper, cacheNoProxyLower string
	runner, cacheProxy, cacheNoProxyUpper, cacheNoProxyLower, err = n.prepareClaudeRunner(startCtx, id, launcher, cwd, settings, configPath, compaction, execution, spare || isolated || round.anchor != "")
	if err != nil {
		return nil, err
	}
	defer func() {
		runner.abort()
	}()
	if cacheProxy != nil {
		compaction.cacheProxyBase = cacheProxy.BaseURL()
		compaction.cacheProxyNoProxyUpper = cacheNoProxyUpper
		compaction.cacheProxyNoProxyLower = cacheNoProxyLower
	}
	defer func() {
		if cacheProxy != nil && !startedCacheProxy {
			cacheProxy.Close()
		}
	}()
	var settingsErr error
	settings, settingsErr = n.assistantCompactionSettings(id, cwd, settings, compaction)
	if settingsErr != nil {
		return nil, settingsErr
	}
	if n.guestKindOf(id) == guestMeeting && !guest {
		return nil, errRoomRecord // a meeting's room never runs with the assistant's tools
	}
	if guest { // none of the owner's Claude Code setup (assistant_guest.go)
		if settings, settingsErr = n.guestSettingsFile(id, cwd, configPath, settings, hooks == ""); settingsErr != nil {
			return nil, settingsErr
		}
		settings, settingsErr = n.sourceClaudeSettingsFor(startCtx, launcher, cwd, settings, configPath, sourceSession(assistantModelSource(execution), id), true)
		if settingsErr != nil {
			return nil, settingsErr
		}
		args = append(args, guestSettingArgs()...)
	} else if visitor { // none of the owner's Claude Code setup, CLAUDE.md, rules, or auto-memory
		if settings, settingsErr = n.visitorSettingsFile(id, cwd, configPath, settings, hooks == ""); settingsErr != nil {
			return nil, settingsErr
		}
		settings, settingsErr = n.sourceClaudeSettingsFor(startCtx, launcher, cwd, settings, configPath, sourceSession(assistantModelSource(execution), id), true)
		if settingsErr != nil {
			return nil, settingsErr
		}
		args = append(args, nodekit.VisitorSettingArgs()...)
	}
	if !writePolicy.IsZero() {
		settings, settingsErr = n.claudeWriteBoundarySettings(cwd, settings)
		if settingsErr != nil {
			return nil, settingsErr
		}
	}
	var fixedEffort string
	if !isolated && !proto.IsExternalLauncher(launcher) {
		fixedEffort = n.fixedAssistantEffort(cwd, configPath, settings, compaction)
		_, wanted := n.tuiStartModes(id, "", execution)
		if err := checkFixedAssistantEffort(fixedEffort, wanted); err != nil {
			return nil, err
		}
	}
	if settings != "" {
		args = append(args, "--settings", settings)
	}
	if hooks != "" {
		args = append(args, "--plugin-dir", hooks)
	}
	// Snapshot the connection capability once for the MCP config and its permission lists. Historical tool_use
	// blocks under the old namespace remain valid on a resume with only Persona offered (verified on Claude Code 2.1.322);
	// an old hub that still addresses the legacy namespace keeps the alias.
	legacyMCP := !n.hubSupportsPersonaContracts()
	// The no-ask rules' key from the same state the rules below come from (assistantTools), before anything later in
	// the start syncs the skills: a copy that sync repairs then changes the key, and the next message starts again with
	// the rule (instructionsStale). A guest gets none of those rules.
	noAskSkills, noAsk := "", ""
	if !isolated {
		noAskSkills = n.assistantSkillsDir()
		noAsk = assistantskills.NoAskKey(noAskSkills)
	}
	// procOrigin is resolved above (it also feeds compaction.direct).
	var mounts assistantwire.AssistantMCPMounts
	privateMCP := false
	if execution.TurnResumeToolsDisabled {
		args = append(args, turnresume.ClaudeToolArgs()...)
	} else if visitor {
		args = append(args, n.visitorMCPAndTools(id, legacyMCP)...)
	} else if router {
		args = append(args, nodekit.RouterMCPFlags(n.bin, nodekit.AssistantMCPEnv(id, n.dir), n.assistantTools(legacyMCP), legacyMCP)...)
	} else {
		mounts = n.preparedMCPMounts(cwd)
		var mcpFlags []string
		mcpFlags, privateMCP = n.claudeAssistantMCPFlags(id, cwd, legacyMCP, round.toolSet, procOrigin == originInbox, mounts, compaction.direct)
		args = append(args, mcpFlags...)
	}
	model := resolvedModel
	if execution.Model == "" && resume && execution.Fingerprint != "" && !guest {
		// The model configuration names none: the launcher's default, not the model the session ran on last
		// (assistant_resume_model.go). A guest keeps what it started on.
		model = n.claudeModelArg(launcher, n.resumeModel(launcher, cwd, settings, configPath))
	}
	// bypassPermissions only takes as a flag at start; the other modes are set with a control request (syncAssistantModes).
	var startMode, wantMode string
	if !spare && !isolated && !router {
		if wantMode, _ = n.modesOf(id); wantMode == proto.ModeBypass {
			startMode = wantMode
		}
	}
	args = append(args, nodeassistant.ClaudeStartArgs(model, startMode, resume, id, round.anchor)...)
	// Tool search by where the requests go (toolSearchFor, #10365): personad mcp marks the Persona tools used all the
	// time alwaysLoad, the rest and other MCP servers' tools wait behind ToolSearch (#5838, #7317). On Anthropic's own
	// API, ENABLE_TOOL_SEARCH=true lifts Claude Code's hold-off for a conversation that ran without ToolSearch (one from
	// before #5839), which would otherwise load every tool until it is compacted. Behind a gateway true would also lift
	// Claude Code's own rule that keeps tool search off there, so a gateway gets false (every tool up front), and a
	// start that cannot tell where its requests go gets nothing: Claude Code decides, as before #7371. A value the
	// node inherited never reaches claude.
	startEnv := []string{"PERSONA_ASSISTANT=1"}
	if procOrigin == originInbox || visitor || (oneMemory(cwd) && n.assistantLark(context.Background()).AutoMemoryOff) {
		startEnv = append(startEnv, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	}
	if toolSearch.env != "" {
		startEnv = append(startEnv, toolSearchEnv+"="+toolSearch.env)
	}
	env := identity.Environment(withoutEnv(os.Environ(), []string{toolSearchEnv, categoriesEnv, categoriesFileEnv}), append(startEnv, compaction.env()...)...)
	env = n.claudeProcessEnv(env, configDir)
	if cacheProxy != nil {
		env = identity.Environment(env,
			"ANTHROPIC_BASE_URL="+cacheProxy.BaseURL(),
			"NO_PROXY="+compaction.cacheProxyNoProxyUpper,
			"no_proxy="+compaction.cacheProxyNoProxyLower,
		)
	}
	var gateEnv []string
	releaseGates := func() {}
	if !isolated {
		gateEnv, releaseGates = n.assistantLarkEnv(cwd, id) // its addresses at the gate proxy go with the process
	}
	categories, categoriesFile := categoriesFromEnv(gateEnv), ""
	if !isolated && !proto.IsExternalLauncher(launcher) {
		categoriesFile = nodeassistant.NewCategoriesFile(n.dir, categories.value, categories.known)
		gateEnv = append(gateEnv, categoriesFileEnv+"="+categoriesFile) // "" when it could not be made: a change needs a new process
	}
	cleanupMCP := func() {}
	cleanupAdapter := func() {}
	started := false
	defer func() {
		if !started {
			cleanupMCP()
			cleanupAdapter()
			releaseGates()
			nodeassistant.RemoveCategoriesFile(categoriesFile)
		}
	}()
	if runner != nil {
		gateEnv = runnerGateEnv(gateEnv, runner.endpoints().GateBase, n.gateProxyAddr())
	}
	env = identity.Environment(env, gateEnv...)
	if guest {
		env = withOpGuardEnv(env, n.dir)
	}
	shell, err := interactiveShell()
	if err != nil {
		return nil, err
	}
	if privateMCP {
		args, cleanupMCP, err = nodeassistant.PrivateAssistantMCPFlags(args)
	} else {
		args, cleanupMCP, err = nodeassistant.CLIMCPFlags(args)
	}
	if err != nil {
		return nil, fmt.Errorf("prepare assistant MCP config: %w", err)
	}
	itself := resume && n.claudeItself(id, launcher)
	if itself {
		n.logger.Printf("assistant %s: started on the Agent SDK: resumes with claude itself in its recorded profile, not the claude launcher", short(id))
	}
	var cmd *exec.Cmd
	// Interactive Claude Code in place of claude -p when the setting asks for it (assistant_tui.go): the bridge gets
	// both commands, and runs the print-mode one when the interactive one does not start. Not for an external
	// launcher, whose adapter is the command.
	var tui bool
	// Only a conversation started with the boundary says so in its hooks (nodeclient.Request.WriteBoundary): never one
	// that inherited the variable from the node's own environment.
	env = withoutEnv(env, []string{"PERSONA_MAIN_WRITE_BOUNDARY"})
	if !writePolicy.IsZero() {
		env = append(env, "PERSONA_MAIN_WRITE_BOUNDARY=1")
	}
	var tuiNote, tuiMode, tuiEffort, inputJournal string
	var tuiLine []byte
	if proto.IsExternalLauncher(launcher) {
		cmd, cleanupAdapter, err = n.externalCLICommand(startCtx, id, launcher, cwd, execution, args, env)
		if err != nil {
			cleanupAdapter = func() {}
			return nil, err
		}
	} else {
		cmd = n.assistantCLICommand(shell, launcher, cwd, itself, args, env)
		if tui, tuiNote = tuiWanted(execution, guest, spare, round, wantMode); tui {
			tuiMode, tuiEffort = n.tuiStartModes(id, wantMode, execution)
			full := withStartModes(args, tuiMode, tuiEffort)
			interactive := n.assistantCLICommand(shell, launcher, cwd, itself, tuiArgs(full), env)
			inputJournal = n.tuiInputPath(id)
			printCmd := n.assistantCLICommand(shell, launcher, cwd, itself, full, env)
			cmd, tuiLine = n.assistantTUICommand(tuiSpec{Session: id, Cwd: cwd, Resume: resume, AcceptBypass: tuiMode == proto.ModeBypass,
				ConfigDirs: slices.Compact(append([]string{envValue(env, "CLAUDE_CONFIG_DIR")}, n.claudeConfigDirs()...)), SubmitConfirm: execution.TUISubmitConfirm,
				InputJournal: inputJournal}, interactive, printCmd)
		}
	}
	cmd, err = n.confineClaudeStart(writePolicy, cwd, cmd)
	if err != nil {
		return nil, err
	}
	cmd.SysProcAttr = osproc.GroupAttr() // so stop() can kill the whole group
	msysCmdLine(cmd)
	var stdin io.WriteCloser
	var stdout, stderr io.ReadCloser
	if runner != nil {
		ctx, cancel := context.WithTimeout(startCtx, 30*time.Second)
		if proto.IsExternalLauncher(launcher) {
			// Its own runtime (external:<adapter id>), handed over with its adapter's target (sessionhost_external.go).
			err = n.startExternalHosted(ctx, runner, id, launcher, cmd)
		} else {
			err = runner.start(ctx, noderunner.CommandSpec(cmd))
		}
		cancel()
		if err != nil {
			if proto.IsExternalLauncher(launcher) {
				return nil, externalAdapterError(startCtx, err)
			}
			// As a direct start said it, with why the runner could not start the child (noderunner Launch).
			return nil, fmt.Errorf("start %s: %w", launcher, err)
		}
		stdin, stdout, stderr = runner, runner.stdout, runner.stderr
		cmd.Process, _ = os.FindProcess(runner.childPID)
	}
	started = true
	if tuiLine != nil {
		// The bridge reads its spec before anything else; one that cannot take it is a start that failed (awaitStart).
		_, _ = stdin.Write(tuiLine)
	}
	processExecution := execution
	processExecution.StartupContext = nil // a live or resident process must never keep the completed RPC's context
	processExecution.Visitor = visitor
	if router {
		processExecution.SessionProfile = assistantwire.SessionProfileRouter
	}
	procKey := n.processKey(launcher, processExecution)
	if visitor || router {
		procKey = "" // visitor and router sessions never enter shared process reuse keys
	}
	// Effort is deliberately unconfirmed here: --effort cannot express auto and
	// launcher environment/policy can override a flag. syncAssistantModes must
	// receive its ACK before the user's first input, just as for live changes.
	p := &assistantProc{fixedEffort: fixedEffort, runner: runner, cacheProxy: cacheProxy, id: id, agent: "claude", launcher: launcher, cwd: cwd, cmd: cmd, stdin: stdin, exited: make(chan struct{}), exitDone: make(chan struct{}), ready: make(chan struct{}),
		stderrDone: make(chan struct{}), stdoutDone: nodekit.NewDoneOnce(), born: time.Now(), lastActive: time.Now(), mode: startMode, canBypass: startMode == proto.ModeBypass, model: processExecution, fingerprint: n.executionFingerprint(launcher, processExecution), procKey: procKey,
		catalogDigest: catalog, noAskSkills: noAskSkills, noAsk: noAsk, personaMCPOnly: !legacyMCP, categories: categories, categoriesFile: categoriesFile, guest: guest, visitor: visitor, direct: compaction.direct, origin: procOrigin, compactIdleAt: compaction.idle(), declaredWindow: compaction.declared(),
		writeLaunchPolicy: writePolicy,
		mcpRevision:       mounts.Revision,
		round:             round.anchor != "" && !round.rewind, requireInit: round.anchor != "", toolSet: round.toolSet, toolSearch: toolSearch, endpoint: compaction.endpoint, tui: tui, inputJournal: inputJournal, tuiNote: tuiNote,
		pidStart: assistantPIDStart(cmd)}
	startedCacheProxy = true
	if cacheProxy != nil && !visitor && !router {
		n.cacheWarmPool().put(id, cacheProxy, launcher, processExecution, n.executionFingerprint(launcher, modelExecution{}))
	}
	if tui {
		p.mode, p.effort = tuiMode, tuiEffort // its start flags: nothing to set by control request (syncAssistantModes)
	}
	if !guest && !legacyMCP && !execution.TurnResumeToolsDisabled && !tui && !proto.IsExternalLauncher(launcher) {
		p.mcpStartup.Arm(n.logf)
	}
	local, isLocal := n.managedLauncher(launcher)
	isLocal = isLocal && local.Local && !tui
	if isLocal && !resume {
		p.localFirstTurn = n.localFirstTurnOf(startCtx, launcher, configDir)
	}
	n.bindOwner(p)
	liveAssistants.Store(p, struct{}{})
	if !spare {
		n.publishSession(p)
		if !isolated { // so a node started afresh still knows a protected main one (write_boundary_starts.go)
			n.recordWriteBoundaryStart(id, execution.IsMain, execution.Origin == originInbox, writePolicy)
		}
	}
	stderrLogger := n.logger
	if runner != nil {
		stderrLogger = log.New(io.Discard, "", 0)
	}
	go nodeassistant.WatchStderr(w123StartProc{p}, stderrLogger, stderr)
	go n.readAssistant(p, stdout)
	go n.watchClaudeExit(p, cmd, cacheProxy, cleanupMCP, cleanupAdapter, releaseGates)
	if proto.IsExternalLauncher(launcher) {
		if err := nodeassistant.ConfirmExternalInitialize(startCtx, w123StartProc{p}, 5*time.Second,
			externalAdapterGroupSweep+externalAdapterPipeGrace,
			func(err error) error { return externalAdapterError(startCtx, err) }, n.logger); err != nil {
			return nil, err
		}
	}
	if isLocal {
		if err := n.awaitLocalLauncher(startCtx, p, resume); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// ansiRe: terminal color and style sequences (an interactive zsh's prompt plugins print them on stderr).
var ansiRe = lazyre.New(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// watchClaudeExit waits for a Claude process (direct or runner-hosted, started here or adopted from an earlier node
// process) to end and takes it out of the node's tables, then releases what its start held.
func (n *Node) watchClaudeExit(p *assistantProc, cmd *exec.Cmd, cacheProxy assistantCacheProxy, cleanupMCP, cleanupAdapter, releaseGates func()) {
	if p.exitDone != nil {
		defer close(p.exitDone)
	}
	id, launcher, runner := p.id, p.launcher, p.runner
	var waitErr error
	if runner != nil {
		waitErr = runner.wait()
	} else {
		waitErr = cmd.Wait()
	}
	// Out of the tables before anything slower: the pid is free for the system to reuse from here on.
	// A retry that recycles its tripped proxy is already taking over this turn.
	owner, wasSpare, recovery := n.detachReaped(p, id, "", func() bool { return !p.stopped.Load() || !p.cacheWarmTripped() })
	if cacheProxy != nil {
		cacheProxy.CloseListener()
	}
	if proto.IsExternalLauncher(launcher) {
		if !osproc.SweepGroup(cmd.Process.Pid, externalAdapterGroupSweep) {
			n.logger.Printf("assistant %s: external process group cleanup budget exhausted", short(id))
		}
	} else if runner == nil && p.stopped.Load() {
		osproc.SweepGroup(cmd.Process.Pid, assistantGroupSweep)
	}
	cleanupMCP()
	cleanupAdapter()
	releaseGates()
	nodeassistant.RemoveCategoriesFile(p.categoriesFile)
	liveAssistants.Delete(p)
	close(p.exited)
	n.retireAuthority(true, p, false) // kept by a handover while its group was being swept
	if wasSpare {
		return
	}
	if recovery != nil {
		owner.finishAssistantRecoveryOnExit(p, recovery, waitErr)
		return
	}
	o := p.ownerOr(owner)
	o.recordAssistantExitError(id, p, waitErr)
	o.emitDelta(id, "")
	o.notifySessions()
	p.mu.Lock()
	pending := p.tui || p.round // a supervision round runs without the bridge that replays what waits
	p.mu.Unlock()
	if pending {
		go o.recoverTUIInputs(o.firstPromptParent, id)
	}
}

const assistantEffortEnv = "CLAUDE_CODE_EFFORT_LEVEL"

// The shell default is removed from our child. Do not change managed, project,
// profile or launcher settings; refuse a choice that cannot take effect there.
func (n *Node) fixedAssistantEffort(cwd, configPath, settings string, c assistantCompaction) string {
	var probe Probe
	if c.probe != nil {
		probe = *c.probe
	}
	layers, _ := claudeEnvLayers(probe, settings, configPath, cwd, n.home)
	for _, layer := range layers {
		if v, ok := layer[assistantEffortEnv]; ok {
			return v
		}
	}
	return ""
}

func checkFixedAssistantEffort(fixed, want string) error {
	return nodeassistant.CheckFixedAssistantEffort(fixed, want)
}

// A local launcher (proto.ManagedLauncher.Local) is registered as Claude Code, but what it runs is the computer's own
// program or script, which only a start can tell about. So a conversation on one is checked twice: the program answers
// the initialize request before the first message goes in, and a new conversation's first turn leaves its record in
// the configuration directory the node chose.

// localAnswerWait is how long a local launcher's program has to answer initialize: its script runs first (sourced
// files, version managers), so longer than an external adapter's.
var localAnswerWait = 30 * time.Second

// localRecordWait is how long after a first turn's result the transcript may still be on its way to disk.
const localRecordWait = 2 * time.Second

// localFirstTurn is what a new conversation on a local launcher owes after its first turn: its record under dir.
type localFirstTurn struct {
	dir  string
	note string // the turn error when it is not there
}

// localFirstTurnOf is the check for a new conversation of launcher whose process was given configDir ("" for Claude
// Code's default): the directory this conversation was started in, whatever the launcher is registered with.
func (n *Node) localFirstTurnOf(ctx context.Context, launcher, configDir string) *localFirstTurn {
	dir := cmp.Or(configDir, filepath.Join(n.home, ".claude"))
	return &localFirstTurn{dir: dir, note: i18n.T(i18n.From(ctx), "node-assistant-start.local_config_dir",
		i18n.Args{"launcher": launcher, "dir": dir})}
}

// awaitLocalLauncher checks a local launcher's program answers initialize
// before the first message; see node/assistant.AwaitLocalLauncher.
func (n *Node) awaitLocalLauncher(ctx context.Context, p *assistantProc, resume bool) error {
	return nodeassistant.AwaitLocalLauncher(ctx, w123StartProc{p}, localAnswerWait, assistantStopWait, resume, n.logger)
}

// assistantStopWait bounds the wait for a stopped process to be reaped: stop gives a shell this long before SIGKILL.
const assistantStopWait = 7 * time.Second

// stderrLines are the last lines the process printed on stderr.
func (p *assistantProc) stderrLines() []string {
	return nodeassistant.StderrLines(w123StartProc{p})
}

// checkFirstTurn is the turn error of a local launcher's new conversation whose first turn, which ended well, left no
// record in the chosen directory: its script sends Claude Code elsewhere, so Persona could neither show nor resume it.
func (p *assistantProc) checkFirstTurn() (string, bool) {
	return nodeassistant.CheckFirstTurn(w123StartProc{p})
}

// w123StartProc adapts the root assistantProc to the node/assistant StartProc
// port. Every field read the original startup code guarded by p.mu is copied
// under that lock inside the adapter; no shared slice/pointer escapes unlocked.
type w123StartProc struct{ p *assistantProc }

func (d w123StartProc) Ready() <-chan struct{}  { return d.p.ready }
func (d w123StartProc) Exited() <-chan struct{} { return d.p.exited }
func (d w123StartProc) StderrDone() <-chan struct{} {
	return d.p.stderrDone
}

func (d w123StartProc) CloseStderrDone() {
	if d.p.stderrDone != nil {
		close(d.p.stderrDone)
	}
}

func (d w123StartProc) StderrTail() []string {
	d.p.mu.Lock()
	defer d.p.mu.Unlock()
	return slices.Clone(d.p.stderrTail)
}

func (d w123StartProc) SetStderrTail(tail []string) {
	d.p.mu.Lock()
	d.p.stderrTail = slices.Clone(tail)
	d.p.mu.Unlock()
}

func (d w123StartProc) Launcher() string { return d.p.launcher }
func (d w123StartProc) ID() string       { return d.p.id }
func (d w123StartProc) ShortID() string  { return short(d.p.id) }
func (d w123StartProc) Born() time.Time  { return d.p.born }
func (d w123StartProc) Alive() bool      { return d.p.alive() }
func (d w123StartProc) HasStarted() bool { return d.p.hasStarted() }

func (d w123StartProc) SessionIDInUse() bool {
	d.p.mu.Lock()
	defer d.p.mu.Unlock()
	return nodekit.ClaudeSessionIDInUse(d.p.id, d.p.stderrTail)
}

func (d w123StartProc) StdoutDone() <-chan struct{} {
	if d.p.stdoutDone == nil {
		return nil
	}
	return d.p.stdoutDone.Done()
}

func (d w123StartProc) RunnerExitStatus() (int, bool) {
	if d.p.runner == nil {
		return 0, false
	}
	return d.p.runner.exitStatus(), true
}

func (d w123StartProc) CmdExitCode() (int, bool) {
	if d.p.cmd == nil || d.p.cmd.ProcessState == nil {
		return 0, false
	}
	return d.p.cmd.ProcessState.ExitCode(), true
}

// RecordUnreadError stores the first stdout-read failure under the process
// lock for the StopUnreadAssistant port.
func (d w123StartProc) RecordUnreadError(err error) {
	d.p.mu.Lock()
	defer d.p.mu.Unlock()
	if d.p.unreadErr == nil {
		d.p.unreadErr = err
	}
}

// Stop is the runner-aware lifecycle cleanup: assistantProc.stop marks the
// process stopped, signals its runner (term then kill escalation), or stops a
// direct child group. A runner-hosted local launcher needs it so the runner
// reaps the orphaned interactive child and frees its slot.
func (d w123StartProc) Stop() {
	d.p.stop()
}

func (d w123StartProc) StopProcessGroup() {
	if d.p.cmd != nil && d.p.cmd.Process != nil {
		_ = osproc.StopGroup(d.p.cmd.Process.Pid, true)
	}
}

func (d w123StartProc) ControlInitialize(ctx context.Context) error {
	return d.p.control(ctx, map[string]any{"subtype": "initialize"})
}

func (d w123StartProc) RedactSecrets(s string) string { return redactSecrets(s) }
func (d w123StartProc) ExternalStderrCode(line string) string {
	return externalStderrCode(line)
}
func (d w123StartProc) ExternalRefusal(ctx context.Context, code string) error {
	return externalRefusal(ctx, code)
}

func (d w123StartProc) StopReason() string {
	d.p.mu.Lock()
	defer d.p.mu.Unlock()
	return d.p.stopReason
}

func (d w123StartProc) EarlyExit() time.Duration { return assistantEarlyExit }
func (d w123StartProc) TailLimit() int           { return assistantStderrTail }

func (d w123StartProc) StripANSI(s string) string {
	return ansiRe.ReplaceAllString(s, "")
}

func (d w123StartProc) TakeFirstTurn() (string, string, bool) {
	d.p.mu.Lock()
	check := d.p.localFirstTurn
	d.p.localFirstTurn = nil
	d.p.mu.Unlock()
	if check == nil {
		return "", "", false
	}
	return check.dir, check.note, true
}

func (d w123StartProc) RecordWait() time.Duration { return localRecordWait }
