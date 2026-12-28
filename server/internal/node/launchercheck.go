package node

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// launcherCheckDir starts the name of the temp directory a check runs in; Claude Code names the projects directory it
// keeps for it after it, which is how the session list tells a check's leftovers from the user's sessions.
const launcherCheckDir = "persona-check-"

// launcherCheckTimeout bounds Settings › Models' "Test": no answer by then is a failure. A request through a shared
// gateway queues behind the account's other traffic; 150 seconds outlasts the queue of a health round burst
// (2026-11-13: 90 seconds did not). A caller-supplied deadline (tests, upstream request timeouts) tightens it.
const launcherCheckTimeout = 150 * time.Second

// launcherCheckDeadline is the shorter of the default bound and the parent context's remaining deadline.
func launcherCheckDeadline(ctx context.Context) time.Duration {
	if dl, ok := ctx.Deadline(); ok {
		if remaining := time.Until(dl); remaining > 0 && remaining < launcherCheckTimeout {
			return remaining
		}
	}
	return launcherCheckTimeout
}

// launcherCheck answers Settings › Models' "Test": runs the launcher once, headless, with a one-word prompt in an empty
// directory, and says whether an answer came back, how long it took and which model answered. It is a real request
// (a few tokens).
func (n *Node) launcherCheck(ctx context.Context, name string, models ...string) proto.LauncherCheck {
	model := ""
	if len(models) > 0 {
		model = models[0]
	}
	return n.launcherCheckWith(ctx, name, launcherCheckOpts{model: model})
}

// launcherCheckWith is launcherCheck with what launchers.check asked for: with assistantTurn, a claude launcher's
// check runs as the assistant runs a turn of conversation (launchercheck_assistant.go). A check that ended normally
// with the CLI's error line as its answer (agy with its quota used up, from the shell or from its runtime) fails with
// that line (#18444): "an answer came back" is not "the launcher works".
func (n *Node) launcherCheckWith(ctx context.Context, name string, o launcherCheckOpts) proto.LauncherCheck {
	res := n.launcherCheckRun(ctx, name, o)
	res.FailOnCLIError()
	// A local launcher's script may name a model of its own over the one asked for: only the answer tells.
	if res.OK && o.model != "" && res.Model != "" && n.localLauncher(name) && !ranModel(res.Model, o.model) {
		res.OK = false
		res.Error = i18n.T(i18n.From(ctx), "node-assistant-start.local_model_pinned",
			i18n.Args{"launcher": name, "model": o.model, "actual": res.Model})
	}
	return res
}

// ranModel reports whether reported, the model that answered, is the one asked for: the same id, a dated release of it,
// or for a tier alias one of that family. best, opusplan, default and inherit name no one model.
func ranModel(reported, asked string) bool {
	reported, asked = proto.TrimModelWindow(reported), proto.TrimModelWindow(asked)
	switch alias := strings.ToLower(asked); alias {
	case "best", "opusplan", "default", "inherit":
		return true
	case "opus", "sonnet", "haiku", "fable":
		// A gateway may answer an alias with another vendor's model, which names no family to compare.
		low := strings.ToLower(reported)
		return strings.Contains(low, alias) || !strings.Contains(low, "claude")
	}
	if i := strings.LastIndexByte(reported, '-'); i > 0 && len(reported)-i == 9 && strings.Trim(reported[i+1:], "0123456789") == "" {
		if proto.SameLauncherModel(reported[:i], asked) {
			return true
		}
	}
	return proto.SameLauncherModel(reported, asked)
}

// launcherCheckRun runs the check and reads what the CLI or its runtime said.
func (n *Node) launcherCheckRun(ctx context.Context, name string, o launcherCheckOpts) proto.LauncherCheck {
	if proto.IsExternalLauncher(name) {
		return proto.LauncherCheck{Agent: "claude", Error: externalRefusal(ctx, "adapter_probe_unsupported").Error()}
	}
	model := o.model
	if model != "" && !proto.ValidModelID(model) {
		return proto.LauncherCheck{Error: "invalid model"}
	}
	if name != "claude" && !validNodeLauncherName(name) && n.runtimeOf(name) == nil {
		return proto.LauncherCheck{Error: fmt.Sprintf("invalid launcher %q", name)}
	}
	if isDesktopLauncher(name) { // nothing of its own to run: the app's session runs on the app's settings
		return proto.LauncherCheck{Agent: "claude", Error: desktop.DesktopCheckMsg}
	}
	if isCodexAppLauncher(name) {
		return proto.LauncherCheck{Agent: "codex", Error: codexAppCheckMsg}
	}
	plan, planErr := n.resolveLauncherPlan(ctx, proto.Launcher{Name: name}, launcherPurpose(ctx))
	if planErr != nil {
		return proto.LauncherCheck{Error: planErr.Error()}
	}
	agent := string(plan.Adapter.Family)
	id, profile := strings.CutPrefix(name, agyProfilePrefix)
	if profile {
		if _, err := n.agyChannelFor(ctx, name); err != nil {
			return proto.LauncherCheck{Agent: agyAgent, Error: err.Error()}
		}
		if _, signedIn, err := readAgyProfileSignIn(n.home, id); err != nil || !signedIn {
			return proto.LauncherCheck{Agent: agyAgent, NotLoggedIn: true, Error: "not logged in"}
		}
	}
	if modelRunLauncherPurpose(ctx) && agent == agyAgent {
		return n.agyModelRunCheck(ctx, name, model, prompts.RenderLauncherCheck())
	}
	if argv, ok := n.codexArgv(name); ok && n.codexOnSharedDaemon(argv) {
		// codex exec runs in its own process and passes while a start, which joins the shared daemon, cannot.
		if err := codexdaemon.SocketGone(n.codexHome(), nil); err != nil {
			return proto.LauncherCheck{Agent: "codex", Error: err.Error()}
		}
	}
	// Zero-model-request login pre-check for native sign-in channels (claude, codex, agy): when local credentials are
	// absent, return NotLoggedIn immediately without spawning a CLI model request or runtime probe.
	if pre, done := n.nativeLoginPrecheck(ctx, name, o); done {
		return pre
	}
	if agent == agyAgent && n.launcherRemoteAgent(name) && !n.isAgyRemoteCLI(name, false) {
		return n.agyRemoteWrapperCheck(ctx, name)
	}
	dir, err := os.MkdirTemp("", launcherCheckDir)
	if err != nil {
		return proto.LauncherCheck{Error: err.Error()}
	}
	defer os.RemoveAll(dir)
	prompt := prompts.RenderLauncherCheck()
	if agent == "claude" {
		// What Claude Code keeps of the run, the shell's or a runtime's (Paseo's probe agent runs it in dir too).
		defer n.removeCheckProject(dir)
	}
	if agent == cursorAgent {
		// Fallback -p --trust runs write to ~/.cursor/chats/<md5(cwd)> and ~/.cursor/projects/<slug>.
		defer n.removeCursorCheckArtifacts(dir)
	}
	// A runtime's launcher, as a start in ctx's host runs it: where that host's engine runs only its own launchers, its
	// provider of the name, whatever launcher of the shell's or of Persona's has it too (#8140).
	h := n.runtimeOfIn(ctx, name)
	if h == nil && !profile && !n.usesAgyPane(ctx, name, "") {
		if m, ok := n.managedLauncher(name); ok && m.AgentType() == agyAgent {
			h = n.runtimes.launcherRuntime(agyAgent)
		}
	}
	if h != nil {
		if result, handled := n.runtimeLauncherCheck(ctx, h, name, dir, prompt, model, o.refreshQuota); handled {
			if profile {
				result.QuotaScope = agyProfileScope(id)
				return result
			}
			h.mu.Lock()
			runtime := h.hello.Runtime
			h.mu.Unlock()
			result.QuotaScope = n.runtimeQuotaScope(runtime, name)
			return result
		}
	}
	if profile {
		return n.agyModelRunCheck(ctx, name, model, prompt)
	}
	if agent == cursorAgent && n.cursorACPEnabled() {
		// Default Cursor health check: run `cursor-agent acp` initialize handshake and close immediately,
		// avoiding session creation and ~/.cursor/chats residue. Falls back to `-p --trust` + cleanup when
		// the installed cursor-agent lacks the `acp` subcommand.
		if result, handled := n.cursorACPHealthCheck(ctx, dir, model); handled {
			return result
		}
	}
	if agent == "claude" {
		// The runtime may own authentication independently. This onboarding guard applies to the shell probe only.
		if ready, known := n.claudeOnboardingReady(ctx); known && !ready {
			return proto.LauncherCheck{Agent: agent, Error: claude.OnboardingNotReadyMsg}
		}
	}
	// The flag that keeps the run off the disk goes between before and after: a transcript per check, a hundred a day on
	// each computer, filled the newest offline sessions the list keeps and pushed the user's own Agents out (#2959).
	argv := agentexec.CheckArgs(agentexec.Family(agent), prompt, localShellQuote)
	before, noSave, after := argv.Before, argv.NoSave, argv.After
	if agent == "claude" {
		model = n.claudeModelArg(name, model) // what a start of it passes (#10365)
	}
	if model != "" {
		after += " --model " + localShellQuote(model)
	}
	// A shell alias can override --model. Only the model reported by the CLI can settle its quota.
	if agent == agyAgent && model != "" {
		after += " --output-format stream-json"
	}
	turn := assistantCheck{}
	if o.assistantTurn && agent == "claude" {
		if turn, err = n.assistantCheckFor(ctx, name, o, dir); err != nil {
			return proto.LauncherCheck{Agent: agent, Error: err.Error()}
		}
		defer turn.cleanup()
		after += turn.args
	}
	if agent == "claude" {
		// No hooks: the check is no session of the user's, and Persona's own hooks can hold it past the timeout (#3412;
		// the model list does the same, launcher_models.go). claudeSettings merges this with what the launcher needs from
		// --settings: a managed launcher's env (else the user's global settings env, another gateway, would win), an
		// alias's own --settings (Claude Code reads only the last one). verbose:false keeps the output one result object
		// whatever the user's verbose setting is: with it on, claude prints an array of every event (#24079).
		ours := filepath.Join(dir, "check-settings.json")
		if err := os.WriteFile(ours, []byte(`{"disableAllHooks":true,"verbose":false}`), 0o600); err != nil {
			return proto.LauncherCheck{Error: err.Error()}
		}
		settings, err := turn.withSettings(n.claudeSettings(ctx, name, ours, dir, turn.profile()...), dir, n.home)
		if err != nil {
			return proto.LauncherCheck{Agent: agent, Error: err.Error()}
		}
		settings, err = n.sourceClaudeSettings(ctx, name, dir, settings, "", modelRunSource("launcher.check"))
		if err != nil {
			return proto.LauncherCheck{Agent: agent, Error: err.Error()}
		}
		after += scriptSettingsFlag(settings)
	}
	checkTimeout := launcherCheckDeadline(ctx)
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	script := n.launcherInDirScript
	if turn.on {
		script = turn.inDirScript(n)
	}
	run := func(flag string) (string, error) {
		line := script(name, dir, before+flag+after)
		if agent == "codex" && os.Getenv(modelhttp.SourceHostsEnv) != "" {
			line = codexstart.CodexShell(line, "")
		}
		cmd := loginShell(ctx, line)
		cmd.Env = turn.env
		if agent == "codex" || agent == agyAgent {
			cmd.Env = append(cmd.Environ(), modelSourceEnvironment(modelRunSource("launcher.check"), n.bin)...)
		} // nil (the node's own) but for an assistant turn
		killGroupOnCancel(cmd)
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	start := time.Now()
	flag := ""
	if noSave != "" {
		flag = " " + noSave
	}
	text, err := run(flag)
	if err != nil && ctx.Err() == nil && flag != "" && strings.Contains(text, noSave) {
		// A CLI too old for the flag, or a compatible one without it, refuses it before doing anything: run without.
		start = time.Now()
		text, err = run("")
	}
	res := proto.LauncherCheck{Agent: agent, Millis: int(time.Since(start).Milliseconds()), AssistantTurn: turn.on}
	if _, managed := n.managedLauncher(name); !managed && !turn.on {
		for _, l := range launcherQuotaScopes(n.cachedLaunchers()) {
			if l.Name == name {
				res.QuotaScope = l.QuotaScope
				break
			}
		}
	}
	if ctx.Err() != nil {
		// What it printed before the time ran out usually names the cause (an upstream 401 or 402, a proxy that
		// refuses, a host that does not resolve); with nothing printed, how the command ended (#5951).
		res.Error = fmt.Sprintf("%d 秒内没有回答", int(checkTimeout.Seconds()))
		if tail := checkOutput(text); tail != "" {
			res.Error += "；最后的输出：" + tail
		} else if err != nil {
			res.Error += "；" + clipText(redactCheck(err.Error()), 200)
		}
		return res
	}
	if agent == "claude" {
		if r, ok := modelpool.ParseClaudeResult(text); ok {
			isError := r.IsError()
			res.Model, res.Answer = r.Model(), clipText(textfmt.StripTerminalEscapes(r.Result()), 200)
			if n.localLauncher(name) { // any model of the run may be the one asked for
				res.Model = r.Answered(o.model, func(m string) bool { return ranModel(m, o.model) })
			}
			if turn.on && r.Subtype() == "error_max_turns" {
				// The model answered with a tool call, which the one turn allowed did not run: the request went through.
				isError, res.Answer = false, ""
			}
			if isError {
				res.Error = clipText(redactCheck(textfmt.LauncherErrorSummary(r.Result(), 400)), 400)
				// A result that is only its kind (error_during_execution…) says nothing of why; what claude printed
				// besides its result line often does.
				if r.Bare() {
					if tail := checkOutput(withoutResultLines(text)); tail != "" {
						res.Error += "；" + tail
					}
				}
			} else {
				res.OK = true
			}
			if r.Millis() > 0 {
				res.Millis = r.Millis()
			}
			return res
		}
	} else if agent == agyAgent && model != "" {
		out := modelpool.ParseAgyStreamOutput(text)
		res.Model = out.Model()
		if err == nil && out.HasResult() && out.Status() == "SUCCESS" && strings.TrimSpace(out.Response()) != "" {
			res.OK, res.Answer = true, clipText(textfmt.StripTerminalEscapes(out.Response()), 200)
			return res
		}
		if out.ErrMsg() != "" {
			text = out.ErrMsg()
		}
	} else if err == nil && text != "" {
		lines := strings.Split(textfmt.StripTerminalEscapes(text), "\n")
		res.OK, res.Answer = true, clipText(lines[len(lines)-1], 200)
		return res
	}
	res.Error = checkOutput(text)
	if res.Error == "" && err != nil {
		res.Error = clipText(redactCheck(err.Error()), 400)
	}
	return res
}

// agyRuntimeGOOS is the node-wide GOOS seam for Antigravity sign-in and pool
// paths that still live across agy_profiles_rpc.go and modelrun_agy_pool.go.
// It stays until those call sites read the leaf agy.RuntimeGOOS seam; the
// native login precheck composition now uses agy.EffectiveSignInStamp directly.
var agyRuntimeGOOS = runtime.GOOS

// nativeLoginPrecheck checks local sign-in state for native channels (claude, codex, agy) without sending any model
// request. It only short-circuits when local credentials are definitely absent; unknown/ambiguous states fail open to
// the normal check.
func (n *Node) nativeLoginPrecheck(ctx context.Context, name string, o launcherCheckOpts) (proto.LauncherCheck, bool) {
	if _, managed := n.managedLauncher(name); o.assistantTurn || managed {
		return proto.LauncherCheck{}, false
	}
	return agentexec.NativeLoginPrecheck(ctx, name, agentexec.NativeLoginOps{
		ClaudeStatus: func(ctx context.Context) (proto.ClaudeAuthStatus, error) {
			return n.claudeAuthStatus(ctx, "claude")
		},
		CodexLogin: func(ctx context.Context) (proto.OwnServiceState, bool, bool) {
			// `codex login status` knows only OpenAI sign-ins: a provider of the
			// config's own without requires_openai_auth supplies its own
			// credentials, so the status is not authoritative (#32720). A
			// config that cannot be read fails open too. Return before spawning
			// codex so the check never runs a command whose result it discards.
			config, err := codexSourceConfig([]string{"codex"}, []string{"HOME=" + n.home, "CODEX_HOME=" + n.codexHome()}, n.home, n.home)
			provider, _ := config["model_provider"].(string)
			providers, _ := config["model_providers"].(map[string]any)
			selected, _ := providers[provider].(map[string]any)
			authoritative := err == nil && (provider == "" || provider == "openai" || selected["requires_openai_auth"] == true)
			if !authoritative {
				return proto.OwnServiceState{Agent: "codex"}, false, false
			}
			st, missing := codex.LoginStatusDetail(ctx, proto.OwnServiceState{Agent: "codex"}, runtime.GOOS, runLoginShellScript)
			return st, missing, true
		},
		AgyAbsent: func() bool {
			return n.agyNativeNotLoggedIn(ctx)
		},
		CursorAbsent: n.cursorNativeNotLoggedIn,
	})
}

// cursorStatusTimeout bounds the zero-token `cursor-agent status` login pre-check.
var cursorStatusTimeout = 5 * time.Second

// cursorNativeNotLoggedIn runs `cursor-agent status` to check local sign-in state without spending tokens.
// Only explicit signed-out output returns true; missing binary, timeout, or ambiguous output fail open (false).
func (n *Node) cursorNativeNotLoggedIn(ctx context.Context) bool {
	if strings.TrimSpace(os.Getenv("CURSOR_API_KEY")) != "" {
		return false
	}
	bin, err := exec.LookPath(agentexec.CursorProgram)
	if err != nil {
		return false
	}
	statusCtx, cancel := context.WithTimeout(ctx, cursorStatusTimeout)
	defer cancel()
	cmd := exec.CommandContext(statusCtx, bin, "status")
	if n.home != "" {
		cmd.Env = append(os.Environ(), "HOME="+n.home)
	}
	out, err := oneShot(cmd).CombinedOutput()
	if statusCtx.Err() != nil {
		return false
	}
	text := strings.ToLower(textfmt.StripTerminalEscapes(string(out)))
	// Explicit signed-in signals take precedence.
	if strings.Contains(text, "logged in as") ||
		strings.Contains(text, "signed in as") ||
		strings.Contains(text, "authenticated as") {
		return false
	}
	// Only short-circuit when output clearly indicates signed-out state.
	if strings.Contains(text, "not logged in") ||
		strings.Contains(text, "not signed in") ||
		strings.Contains(text, "not authenticated") ||
		strings.Contains(text, "authentication required") ||
		strings.Contains(text, "cursor-agent login") ||
		strings.Contains(text, "agent login") ||
		strings.Contains(text, "please log in") {
		return true
	}
	_ = err
	return false
}

// cursorACPHealthCheck performs a zero-session `cursor-agent acp` initialize handshake and closes immediately.
// Returns handled=false when ACP is unavailable (e.g. older cursor-agent without `acp` subcommand) so the caller
// can fall back to `-p --trust` with artifact cleanup.
func (n *Node) cursorACPHealthCheck(ctx context.Context, dir, model string) (proto.LauncherCheck, bool) {
	checkCtx, cancel := context.WithTimeout(ctx, launcherCheckDeadline(ctx))
	defer cancel()
	start := time.Now()
	extraEnv := map[string]string{}
	if n.home != "" {
		extraEnv["HOME"] = n.home
	}
	proc, initRes, err := cursor.EStartCursorACPProc(checkCtx, dir, model, n.Version, extraEnv, nil, nil, nil)
	millis := int(time.Since(start).Milliseconds())
	if err != nil {
		if errors.Is(err, cursor.EErrCursorACPAuthRequired) {
			return proto.LauncherCheck{
				OK:          false,
				Agent:       cursorAgent,
				NotLoggedIn: true,
				Millis:      millis,
				Error:       "not logged in",
			}, true
		}
		if errors.Is(err, cursor.EErrCursorACPUnavailable) {
			return proto.LauncherCheck{}, false
		}
		return proto.LauncherCheck{
			OK:     false,
			Agent:  cursorAgent,
			Millis: millis,
			Error:  checkOutput(err.Error()),
		}, true
	}
	proc.Close()
	answer := strings.TrimSpace(strings.TrimSpace(initRes.AgentInfo.Name) + " " + strings.TrimSpace(initRes.AgentInfo.Version))
	if answer == "" {
		answer = "acp"
	}
	return proto.LauncherCheck{
		OK:     true,
		Agent:  cursorAgent,
		Millis: millis,
		Answer: clipText(answer, 200),
	}, true
}

// removeCursorCheckArtifacts removes ~/.cursor/chats/<md5(cwd)> and ~/.cursor/projects/<slug> leftovers
// produced by a fallback `cursor-agent -p --trust` health check in temp directory dir.
func (n *Node) removeCursorCheckArtifacts(dir string) {
	if dir == "" {
		return
	}
	cursorDir := strings.TrimSpace(os.Getenv("CURSOR_CONFIG_DIR"))
	if cursorDir == "" {
		if n.home == "" {
			return
		}
		cursorDir = filepath.Join(n.home, ".cursor")
	}
	dirs := []string{dir}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != "" && real != dir {
		dirs = append(dirs, real)
	}
	for _, d := range dirs {
		sum := md5.Sum([]byte(d))
		_ = os.RemoveAll(filepath.Join(cursorDir, "chats", hex.EncodeToString(sum[:])))
		slug := nonAlnum.ReplaceAllString(d, "-")
		_ = os.RemoveAll(filepath.Join(cursorDir, "projects", slug))
		if trimmed := strings.TrimLeft(slug, "-"); trimmed != "" && trimmed != slug {
			_ = os.RemoveAll(filepath.Join(cursorDir, "projects", trimmed))
		}
	}
}

// agyNativeNotLoggedIn reports whether Antigravity's native local credentials are confirmed absent.
// See agy.NativeNotLoggedIn for Linux/Windows (#19638) and macOS wrapper/shim (#45626) fail-open rules.
func (n *Node) agyNativeNotLoggedIn(ctx context.Context) bool {
	if _, managed := n.managedCatalog(agyAgent); managed {
		return false
	}
	n.ensureLaunchersLoaded(ctx)
	launcherCache.Lock()
	cachedBin := launcherCache.agyBin
	snapshotOK := !launcherCache.at.IsZero() && !launcherCache.failed &&
		agy.NativeLauncherSnapshotVerified(launcherCache.list, launcherCache.scripts, launcherCache.agyEnvs)
	launcherCache.Unlock()
	return agy.NativeNotLoggedIn(n.home, cachedBin, snapshotOK, agyRuntimeGOOS, agy.KeychainStampFn)
}

// agyModelRunCheck probes an Antigravity launcher through the isolated model.run path (HOME=isoHome, strict zero-tool
// settings) so background model_config.* tests expose wrapper or isolation failures instead of returning a false
// positive from an unisolated interactive probe.
func (n *Node) agyModelRunCheck(ctx context.Context, name, model, prompt string) proto.LauncherCheck {
	_, managed := n.managedLauncher(name)
	rt := n.runtimeOf(name)
	builtinAgyBacked := false
	quotaScope := ""
	if id, profile := strings.CutPrefix(name, agyProfilePrefix); profile {
		quotaScope = agyProfileScope(id)
	} else if rt != nil && !managed {
		if !n.isBuiltinAgyRuntime(rt) {
			return proto.LauncherCheck{
				Agent: agyAgent,
				Error: fmt.Sprintf("%s runs on runtime %s, which can't answer model.run requests", name, rt.label()),
			}
		}
		builtinAgyBacked = true
		rt.mu.Lock()
		runtimeName := rt.hello.Runtime
		rt.mu.Unlock()
		quotaScope = n.runtimeQuotaScope(runtimeName, name)
	} else if !managed {
		for _, l := range launcherQuotaScopes(n.cachedLaunchers()) {
			if l.Name == name {
				quotaScope = l.QuotaScope
				break
			}
		}
	}

	ctx, cancel := context.WithTimeout(ctx, launcherCheckDeadline(ctx))
	defer cancel()
	timedOut := &rpc.Error{
		Code:    proto.CodeModelRunTimeout,
		Message: fmt.Sprintf("no answer in %s", launcherCheckTimeout.Round(time.Second)),
	}
	start := time.Now()
	ans, err := n.RunAgyModel(ctx, proto.ModelRunParams{
		Launcher: name,
		Model:    model,
		Prompt:   prompt,
		Purpose:  "launcher.check",
	}, builtinAgyBacked, timedOut)
	res := proto.LauncherCheck{
		Agent:      agyAgent,
		QuotaScope: quotaScope,
		Millis:     int(time.Since(start).Milliseconds()),
	}
	if err != nil {
		if errors.Is(err, timedOut) || ctx.Err() != nil {
			res.Error = timedOut.Message
			return res
		}
		msg := strings.TrimPrefix(err.Error(), "model.run: ")
		res.Error = checkOutput(msg)
		if res.Error == "" {
			res.Error = clipText(redactCheck(msg), 400)
		}
		return res
	}
	answer := clipText(textfmt.StripTerminalEscapes(ans.Text), 200)
	if answer == "" {
		res.Error = "empty answer"
		return res
	}
	res.OK = true
	res.Model = ans.Model
	res.Answer = answer
	return res
}

// agyRemoteWrapperCheck checks a wrapper or alias that runs agy on remote agents by asking it for its models: agy
// 1.5.22 refuses `--remote-agent` with -p ("does not support --print yet"), and its model list needs the same
// sign-in. The built-in agy-remote-cli row is checked as plain agy (launcherCommandQ), like its model list.
func (n *Node) agyRemoteWrapperCheck(ctx context.Context, name string) proto.LauncherCheck {
	start := time.Now()
	res, err := n.launcherModels(ctx, name, agyAgent, true)
	check := proto.LauncherCheck{Agent: agyAgent, Millis: int(time.Since(start).Milliseconds())}
	switch {
	case err != nil:
		check.Error = checkOutput(err.Error())
	case len(res.Models) == 0:
		check.Error = "no models listed"
	default:
		check.OK = true
	}
	return check
}

// resolveLauncherPlan supplies the node's discovery evidence (managed rows,
// runtime advertisements, the cached probe) and resolves one launcher to its
// read-only adapter plan; agentexec owns purpose selection and the typed miss.
func (n *Node) resolveLauncherPlan(ctx context.Context, launcher proto.Launcher, purpose agentexec.LaunchPurpose) (agentexec.LaunchPlan, error) {
	if purpose == 0 {
		purpose = agentexec.HealthProbe
	}
	rules := agentexec.Rules{
		Lookup: func(_ agentexec.LaunchPurpose, l proto.Launcher) (agentexec.AdapterKey, bool) {
			return n.launcherFamilyLookup(l)
		},
		Probe: func(ctx context.Context, _ agentexec.LaunchPurpose, l proto.Launcher) (agentexec.AdapterKey, error) {
			return n.launcherFamilyProbe(ctx, l)
		},
	}
	return rules.Resolve(ctx, agentexec.LaunchRequest{Purpose: purpose, Launcher: launcher})
}

// familyForDeclaration canonicalizes an explicit family or alias through the
// live descriptor registry, with the built-in table as fallback for a Node
// assembled without the registry. Empty declarations keep the name heuristic.
func (n *Node) familyForDeclaration(declared, name string) (agentexec.Family, error) {
	if n.driverRegistry != nil {
		return n.driverRegistry.FamilyForDeclaration(declared, name)
	}
	return agentexec.FamilyForDeclaration(declared, name)
}

// launcherFamilyLookup is the deterministic precedence: an agy profile, a
// managed row's type, the built-in remote-agent row, the plain claude name,
// then a runtime advertisement. A miss sends the name to the cached probe.
func (n *Node) launcherFamilyLookup(l proto.Launcher) (agentexec.AdapterKey, bool) {
	name := l.Name
	evidence := agentexec.LookupEvidence{
		Name:    name,
		Profile: strings.HasPrefix(name, agyProfilePrefix),
	}
	if m, ok := n.managedLauncher(name); ok {
		evidence.ManagedAgent = m.AgentType()
	} else if n.launcherRemoteAgent(name) {
		evidence.RemoteAgent = true
	} else if res, ok := n.runtimeLauncherModels(name); ok {
		evidence.RuntimeAgent = res.Agent
	}
	family, found := agentexec.LookupFamily(evidence)
	if !found {
		return agentexec.AdapterKey{}, false
	}
	// Canonicalize declared aliases through the descriptors, but keep an
	// unfamiliar explicit family as-is: a managed provider or runtime may be a
	// custom family, and the entry that owns that launcher decides whether it
	// can start. The closed-set rejection for an explicit unknown identity
	// stays at that entry (model.run, work start), never as a Claude guess.
	if canonical, err := n.familyForDeclaration(string(family), name); err == nil {
		family = canonical
	}
	return agentexec.AsAdapterKey(family), true
}

// launcherFamilyProbe is the discovery half: the cached probe's agent, then the
// name rule's cursor special case and the Claude-compatible default. The
// probe is inferred evidence, so a family it reports is canonicalized through
// the descriptor table without rejecting an unfamiliar name.
func (n *Node) launcherFamilyProbe(ctx context.Context, l proto.Launcher) (agentexec.AdapterKey, error) {
	name := l.Name
	d, _ := n.launcherProbeCached(ctx, name) // discovery: an unanswered probe is no agent, as before
	family := agentexec.ProbeFamily(d.Agent, name)
	if canonical, err := n.familyForDeclaration(string(family), name); err == nil {
		family = canonical
	}
	return agentexec.AsAdapterKey(family), nil
}

// checkOutput is what a check printed, as its error says it: terminal escapes and the shell's startup noise gone, keys,
// URLs and IPs redacted (the escapes around an address are stripped first, so one a prompt wrapped still matches), and
// the result summarized to its error line.
func checkOutput(text string) string {
	return textfmt.LauncherErrorSummary(redactCheck(textfmt.StripTerminalEscapes(text)), 400)
}

var (
	checkURL = lazyre.New(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"'<>]+`)
	checkIP  = lazyre.New(`\b\d{1,3}(\.\d{1,3}){3}(:\d+)?\b`)
)

// redactCheck keeps keys, gateway URLs and addresses out of a check's error (it is shown and may be logged).
func redactCheck(s string) string {
	return checkIP.ReplaceAllString(checkURL.ReplaceAllString(redactSecrets(s), "<url>"), "<ip>")
}

// withoutResultLines is what claude printed besides its JSON result.
func withoutResultLines(text string) string {
	var keep []string
	for _, l := range strings.Split(text, "\n") {
		if !strings.Contains(l, `"is_error"`) {
			keep = append(keep, l)
		}
	}
	return strings.TrimSpace(strings.Join(keep, "\n"))
}

// clipText truncates a note to n runes. The shared implementation is in nodekit so the computer-use browser fill
// refusals format text identically.
func clipText(s string, n int) string { return nodekit.ClipText(s, n) }

// removeCheckProject removes the projects directory Claude Code keeps for the check's temp directory dir: it makes one
// (holding an empty memory directory) even under --no-session-persistence, and a claude without the flag writes the
// transcript there. The name is the encoded path of dir (as assistantProject encodes), so only that one goes; on macOS
// Claude Code encodes the resolved path while MkdirTemp returns the symlinked one (/var → /private/var), so both names go.
func (n *Node) removeCheckProject(dir string) {
	names := []string{nonAlnum.ReplaceAllString(dir, "-")}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		names = append(names, nonAlnum.ReplaceAllString(real, "-"))
	}
	for _, p := range n.projectDirs() {
		for _, name := range names {
			_ = os.RemoveAll(filepath.Join(p, name))
		}
	}
}

// isLauncherCheckDir: dir is the temp directory a launcher check runs in ("<temp parent>/persona-check-<digits>", or
// an older node's prefix), or "" (unknown).
func isLauncherCheckDir(dir string) bool {
	for _, prefix := range []string{launcherCheckDir, compat.LauncherCheckDir} {
		i := strings.LastIndex(dir, "/"+prefix)
		if i < 0 {
			continue
		}
		digits := dir[i+1+len(prefix):]
		if digits != "" && strings.Trim(digits, "0123456789") == "" {
			return true
		}
	}
	return false
}
