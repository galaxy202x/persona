package node

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// What a ~/.zshrc launcher really sets, for its page in Settings › Models: reading the function's text misses everything a
// helper (`_claude_proxy URL TOKEN MODEL WINDOW`) or a local variable does, so the node runs the launcher in a
// subshell with the agents stubbed out (nodekit.LauncherProbeScript).

const probeMarker = nodekit.LauncherProbeMarker
const probeEnv = nodekit.LauncherProbeEnv
const probeShellEnv = nodekit.LauncherProbeShellEnv

// errProbeUnseen means a completed probe saw no agent: the launcher is undefined or never reached a stub.
// It provides no evidence of the launcher's agent or profile; starts must not infer either from its name.
// The sentinel lives in usagequota so the quota answer rule can classify it without importing the node root.
var errProbeUnseen = usagequota.ErrProbeUnseen

// probeScript runs launcher `name` with the agents stubbed; a file for it is reported, not run (pathlaunchers.go).
func probeScript(name string, args ...string) string {
	if runtime.GOOS == "windows" {
		return hostproc.PowerShellProbeScript(name, args)
	}
	command := name
	for _, arg := range args {
		command += " " + shellQuote(arg)
	}
	return nodekit.LauncherProbeScript(name, command)
}

// Probe is what a launcher would run: the agent, its arguments, the environment it sets. File: the launcher is a file
// on PATH, which the probe did not run (the stubs cannot reach into it): it is read instead (pathlaunchers.go).
type Probe struct {
	Agent      string
	Args       []string
	Env        map[string]string
	File       string
	fileFP     string
	program    string
	helperPath string
	// Shell is the shell's environment before the launcher ran (what ~/.zshrc exports for everything); nil when it
	// was not seen (a wrapper script read from its text).
	Shell map[string]string
	// Unset are the variables of Shell the agent did not get (`env -u NAME`, `unset NAME` in the launcher), sorted.
	Unset []string
	// envUnknown is set by the static wrapper probe when it cannot reconstruct the effective environment.
	envUnknown bool
	// called is what a launcher's function passed the file of its own name (File): Args, Env and Unset; nil when the
	// shell itself found the file for the name.
	called *Probe
	// keyHelper is the apiKeyHelper of the --settings a claude launcher passes (a command that prints the key, which
	// Claude Code runs itself, #29714): what a quota read runs when the environment has no key. Never shown.
	keyHelper string
}

func parseProbe(out string) (Probe, bool) {
	agent, file, args, env, shell, unset, called := nodekit.ParseLauncherProbe(out)
	p := Probe{Agent: agent, File: file, Args: args, Env: env, Shell: shell, Unset: unset}
	if called { // a function forwarded to the file: kept apart from what reading the file says
		p.called = &Probe{Args: args, Env: env, Unset: unset}
		p.Args, p.Env, p.Unset = nil, map[string]string{}, nil
	}
	return p, agent != ""
}

// readProbeFile reads the file a probe reported instead of running, with args in place of the script's own; when the
// launcher's function forwarded to it, with what the function passed, the script's values over what the script leaves of
// the function's environment.
func readProbeFile(p Probe, home string, args []string) (Probe, error) {
	if p.called != nil {
		args = p.called.Args
	}
	sp, err := scriptProbeIn(p.File, home, args)
	if err != nil || p.called == nil {
		return sp, err
	}
	over, unset, unsure := nodekit.LauncherProbeOver(p.called.Env, sp.Env, p.Shell, p.called.Unset, scriptHead, p.File, sp.helperPath)
	sp.Env, sp.Unset, sp.Shell, sp.envUnknown = over, unset, p.Shell, sp.envUnknown || unsure
	return sp, nil
}

// shellEnvProbe reads what a managed launcher inherits before personad launch applies its own settings.
func shellEnvProbe(ctx context.Context) (Probe, error) {
	ctx, cancel := context.WithTimeout(ctx, launcherProbeTimeout)
	defer cancel()
	script := probeEnv + "\n" + probeShellEnv
	if runtime.GOOS == "windows" {
		script = hostproc.PowerShellProbeEnvironment
	}
	out, err := oneShot(loginShell(ctx, script)).Output()
	if err != nil {
		return Probe{}, errors.Join(ctx.Err(), err)
	}
	p, _ := parseProbe(string(out))
	if p.Shell == nil {
		return Probe{}, errProbeUnseen
	}
	return p, nil
}

var launcherProbeTimeout = 15 * time.Second

var probeCache = struct {
	sync.Mutex
	epoch uint64
	gen   map[string]uint64
	at    map[string]time.Time
	got   map[string]proto.LauncherDetail
	file  map[string]string
	fp    map[string]string
}{gen: map[string]uint64{}, at: map[string]time.Time{}, got: map[string]proto.LauncherDetail{}, file: map[string]string{}, fp: map[string]string{}}

func evictProbeCacheLocked(name string) {
	delete(probeCache.at, name)
	delete(probeCache.got, name)
	delete(probeCache.file, name)
	delete(probeCache.fp, name)
	if probeCache.gen == nil {
		probeCache.gen = map[string]uint64{}
	}
	probeCache.gen[name]++
}

// launcherProbeCached probes at most every 10 minutes per launcher: running one may run what it runs first (a script that
// fetches a token), so opening its page again should not repeat that. Past that it reads the kept probe (keptProbe). The
// error is the caller's or the probe's failure as it came (Error words it), so a start can tell one that ran out of time.
func (n *Node) launcherProbeCached(ctx context.Context, name string) (proto.LauncherDetail, error) {
	if err := ctx.Err(); err != nil {
		return proto.LauncherDetail{Error: err.Error()}, err
	}
	if proto.IsExternalLauncher(name) {
		return proto.LauncherDetail{Agent: "claude", Error: externalRefusal(ctx, "adapter_probe_unsupported").Error()}, nil
	}
	return nodekit.RunCachedProbe(
		probeCache.Lock,
		probeCache.Unlock,
		func() (uint64, uint64, bool, time.Duration, proto.LauncherDetail, string, string) {
			at, hasAt := probeCache.at[name]
			return probeCache.epoch, probeCache.gen[name], hasAt, time.Since(at), probeCache.got[name], probeCache.file[name], probeCache.fp[name]
		},
		func() string { return n.cachedScriptLauncher(name) },
		func(path string) string { return scriptProbeFingerprint(path, n.home) },
		func() (proto.LauncherDetail, string, string, error) {
			p, err := n.keptProbe(ctx, name)
			if err != nil {
				d := proto.LauncherDetail{Error: err.Error()}
				if errors.Is(err, errProbeUnseen) {
					d.Agent = n.agentKindOf(name, "") // discovery only; starts must check Error
				}
				return d, "", "", err
			}
			return LauncherDetail(p), p.File, p.fileFP, nil
		},
		func(d proto.LauncherDetail, probeFile, boundFP string) {
			probeCache.at[name], probeCache.got[name] = time.Now(), d
			if probeFile != "" {
				probeCache.file[name], probeCache.fp[name] = probeFile, boundFP
			} else {
				delete(probeCache.file, name)
				delete(probeCache.fp, name)
			}
			if probeCache.gen == nil {
				probeCache.gen = map[string]uint64{}
			}
			probeCache.gen[name]++
		},
		func() { evictProbeCacheLocked(name) },
		10*time.Minute,
	)
}

// launcherProbe runs the probe on this machine (a login shell, so ~/.zshrc defines the launcher).
func (n *Node) launcherProbe(ctx context.Context, name string, args ...string) (Probe, error) {
	if proto.IsExternalLauncher(name) {
		return Probe{}, externalRefusal(ctx, "adapter_probe_unsupported")
	}
	if !shellcmd.NameRe.MatchString(name) {
		return Probe{}, fmt.Errorf("invalid launcher %q", name)
	}
	if n.isAgyRemoteCLI(name, true) { // reads the list first on a cold node: a probe's answer is kept for minutes
		name = agyAgent // the built-in remote row is agy itself, no command a probe could find (agyPaneLauncherQ)
	}
	listed := n.managedKnown() // before the probe: a list that arrives during it does not explain what the probe missed
	if path := n.scriptLauncher(ctx, name); path != "" {
		// A wrapper script on PATH is read, not run: the stubs below would not reach into it (pathlaunchers.go).
		p, err := scriptProbeIn(path, n.home, args)
		if err != nil {
			return Probe{}, err
		}
		return withSettingsEnv(p, n.home), nil
	}
	ctx, cancel := context.WithTimeout(ctx, launcherProbeTimeout)
	defer cancel()
	out, err := oneShot(loginShell(ctx, probeScript(name, args...))).Output()
	if err != nil {
		return Probe{}, errors.Join(ctx.Err(), err)
	}
	p, ok := parseProbe(string(out))
	if p.File != "" { // a file on PATH the list does not have as a wrapper script (yet): read, never run
		sp, err := readProbeFile(p, n.home, args)
		if err != nil {
			return p, err
		}
		return withSettingsEnv(sp, n.home), nil
	}
	if !ok && !listed {
		return Probe{}, nodekit.NotReady(errProbeUnseen) // it may be a launcher added in Persona, not one of the shell's
	}
	if !ok {
		return Probe{}, errProbeUnseen
	}
	return withSettingsEnv(p, n.home), nil
}

// withSettingsEnv puts the env of the --settings a claude launcher passes on top of what the probe saw. Claude Code
// reads that file itself once it runs, so a gateway and key set there (`alias work="claude --settings
// ~/.claude/settings.work.json"`) are not in the environment the stub printed, and the launcher looked like one with
// no gateway: no quota, no gateway on its page. Settings env wins over the process env, as in Claude Code. It also
// notes the file's apiKeyHelper (keyHelper), the key's source when the environment has none. A file that cannot be
// read leaves the probe as it was. home: where ~ and a relative path are from.
func withSettingsEnv(p Probe, home string) Probe {
	if p.Agent != "claude" {
		return p
	}
	arg := settingsArg(p.Args)
	if arg == "" {
		return p
	}
	s, err := readLauncherSettings(arg, home, home)
	if err != nil {
		return p
	}
	if helper, _ := s["apiKeyHelper"].(string); strings.TrimSpace(helper) != "" {
		p.keyHelper = strings.TrimSpace(helper)
	}
	env, _ := s["env"].(map[string]any)
	if len(env) == 0 {
		return p
	}
	merged := make(map[string]string, len(p.Env)+len(env))
	maps.Copy(merged, p.Env)
	for k, v := range env {
		switch v := v.(type) {
		case string:
			merged[k] = v
		case float64:
			merged[k] = strconv.FormatFloat(v, 'f', -1, 64)
		case bool:
			merged[k] = strconv.FormatBool(v)
		}
	}
	p.Env = merged
	return p
}

// settingsArg is the last --settings in args, "" for none: Claude Code keeps only the last one.
func settingsArg(args []string) string {
	arg, _ := settingsArgIndex(args)
	return arg
}

func settingsArgIndex(args []string) (string, int) { return nodekit.SettingsArgIndex(args) }

// --- what the probe means ---

// secretEnv: variables whose values are never shown.
var secretEnv = lazyre.New(`(?i)(KEY|TOKEN|SECRET|PASSWORD|AUTH|COOKIE|CREDENTIAL)`)

// shownArgs are a probe's arguments for the page: an inline --settings (JSON whose env can hold the key) as {…}, and
// anything else that is a key by its form masked (maskSecrets).
func shownArgs(args []string) []string {
	if args == nil {
		return nil
	}
	out := make([]string, len(args))
	for i, a := range args {
		switch {
		case i > 0 && args[i-1] == "--settings" && strings.HasPrefix(strings.TrimSpace(a), "{"):
			out[i] = "{…}"
		case strings.HasPrefix(a, "--settings=") && strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(a, "--settings=")), "{"):
			out[i] = "--settings={…}"
		default:
			out[i] = maskSecrets(a)
		}
	}
	return out
}

// launcherEnvKeys: the variables that configure the agent (the rest of a shell's environment is noise).
var launcherEnvKeys = lazyre.New(`^(ANTHROPIC_|CLAUDE_|CLAUDE_CODE_|API_TIMEOUT_MS$|DISABLE_|MAX_THINKING_TOKENS$|MAX_MCP_OUTPUT_TOKENS$|BASH_|MCP_|OPENAI_|CODEX_|HTTPS?_PROXY$|https?_proxy$|NO_PROXY$|no_proxy$)`)

// LauncherDetail turns a probe into the page's fields: agent, gateway, how it authenticates, every model tier, the
// context window, effort, flags, and the other settings — secrets masked.
func LauncherDetail(p Probe) proto.LauncherDetail {
	d := proto.LauncherDetail{Agent: p.Agent, Args: shownArgs(p.Args)}
	get := func(k string) string { return p.Env[k] }
	d.BaseURL = firstNonEmpty(get("ANTHROPIC_BASE_URL"), get("OPENAI_BASE_URL"))
	switch {
	case get("ANTHROPIC_AUTH_TOKEN") != "":
		d.Auth = "ANTHROPIC_AUTH_TOKEN"
	case get("ANTHROPIC_API_KEY") != "":
		d.Auth = "ANTHROPIC_API_KEY"
	case get("OPENAI_API_KEY") != "":
		d.Auth = "OPENAI_API_KEY"
	case get("CLAUDE_CODE_OAUTH_TOKEN") != "":
		d.Auth = "CLAUDE_CODE_OAUTH_TOKEN"
	case p.keyHelper != "":
		d.Auth = "apiKeyHelper"
	}
	for _, m := range []struct{ label, key string }{
		{"主模型", "ANTHROPIC_MODEL"}, {"Fable", "ANTHROPIC_DEFAULT_FABLE_MODEL"}, {"Opus", "ANTHROPIC_DEFAULT_OPUS_MODEL"},
		{"Sonnet", "ANTHROPIC_DEFAULT_SONNET_MODEL"}, {"Haiku", "ANTHROPIC_DEFAULT_HAIKU_MODEL"},
		{"小模型", "ANTHROPIC_SMALL_FAST_MODEL"}, {"子 Agent", "CLAUDE_CODE_SUBAGENT_MODEL"},
	} {
		if v := get(m.key); v != "" {
			d.Models = append(d.Models, proto.LauncherModel{Role: m.label, Env: m.key, Model: v})
		}
	}
	if d.Agent != "claude" {
		if i := indexOf(p.Args, "-m", "--model"); i >= 0 && i+1 < len(p.Args) {
			d.Models = append(d.Models, proto.LauncherModel{Role: "主模型", Env: "-m", Model: p.Args[i+1]})
		}
	}
	if w := firstNonEmpty(get("CLAUDE_CODE_MAX_CONTEXT_TOKENS"), get("CLAUDE_CODE_AUTO_COMPACT_WINDOW")); w != "" {
		d.ContextWindow, _ = strconv.Atoi(w)
	}
	if a := get("CLAUDE_CODE_AUTO_COMPACT_WINDOW"); a != "" && a != get("CLAUDE_CODE_MAX_CONTEXT_TOKENS") {
		d.CompactWindow, _ = strconv.Atoi(a)
	}
	d.Effort = get("CLAUDE_CODE_EFFORT_LEVEL")
	if t := get("API_TIMEOUT_MS"); t != "" {
		d.TimeoutMS, _ = strconv.Atoi(t)
	}
	shown := map[string]bool{"ANTHROPIC_BASE_URL": true, "OPENAI_BASE_URL": true, "CLAUDE_CODE_MAX_CONTEXT_TOKENS": true,
		"CLAUDE_CODE_AUTO_COMPACT_WINDOW": true, "CLAUDE_CODE_EFFORT_LEVEL": true, "API_TIMEOUT_MS": true, d.Auth: true}
	for _, m := range d.Models {
		shown[m.Env] = true
	}
	var keys []string
	for k := range p.Env {
		if launcherEnvKeys.MatchString(k) && !shown[k] && p.Env[k] != "" { // set empty: cleared, nothing to show
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := p.Env[k]
		if secretEnv.MatchString(k) && v != "" {
			v = "•••"
		}
		if k == "ANTHROPIC_CUSTOM_HEADERS" {
			v = maskHeaderValues(v)
		}
		v = maskSecrets(v) // a key in a header (ANTHROPIC_CUSTOM_HEADERS), a proxy's password
		d.Env = append(d.Env, proto.LauncherEnv{Key: k, Value: v})
	}
	return d
}

// maskHeaderValues keeps configured header names useful for diagnostics while treating every value as secret, not only
// values whose names happen to contain key, token or auth.
func maskHeaderValues(raw string) string {
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		name, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok || strings.TrimSpace(name) == "" || strings.TrimSpace(value) == "" {
			continue
		}
		lines[i] = strings.TrimSpace(name) + ": •••"
	}
	return strings.Join(lines, "\n")
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func indexOf(list []string, want ...string) int {
	for i, s := range list {
		for _, w := range want {
			if s == w {
				return i
			}
		}
	}
	return -1
}

// killGroupOnCancel is osproc.KillGroupOnCancel; on Windows the child gets no console window either.
func killGroupOnCancel(cmd *exec.Cmd) {
	osproc.KillGroupOnCancel(cmd)
	prepareDesktopChild(cmd)
}

// oneShot runs a read-only command and leaves nothing it started running (osproc.OneShot, #42682). A launcher that runs
// a model stays on killGroupOnCancel: it may have started a proxy other sessions share.
func oneShot(cmd *exec.Cmd) osproc.OneShot {
	run := osproc.NewOneShot(cmd)
	prepareDesktopChild(cmd)
	return run
}
