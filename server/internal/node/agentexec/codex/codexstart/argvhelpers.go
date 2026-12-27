package codexstart

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/screen"
)

// ConfigFlags are the flags that make a 0.163 Codex run its thread in its own
// process instead of on the shared daemon (codex-rs tui daemon_startup.rs).
var ConfigFlags = []string{"-c", "--config", "-p", "--profile", "--enable", "--disable", "--oss", "--strict-config", "--no-daemon"}

// OnRemote reports whether argv selects or authenticates a remote app-server.
func OnRemote(argv []string) bool {
	for _, w := range argv {
		if w == "--" {
			break
		}
		if w == "--remote" || strings.HasPrefix(w, "--remote=") ||
			w == "--remote-auth-token-env" || strings.HasPrefix(w, "--remote-auth-token-env=") {
			return true
		}
	}
	return false
}

// OwnProcess names the launcher flag that keeps a Codex off the shared
// app-server, "" for none (and for a launcher on an app-server of its own,
// --remote, whatever else it says).
func OwnProcess(argv []string) string {
	if OnRemote(argv) {
		return ""
	}
	for _, w := range argv {
		if w == "--" {
			break
		}
		flag, _, _ := strings.Cut(w, "=")
		for _, f := range ConfigFlags {
			if flag == f || (len(f) == 2 && f[0] == '-' && f[1] != '-' && strings.HasPrefix(flag, f)) {
				return f
			}
		}
	}
	return ""
}

// InsertBeforeDashDash puts extra in the option region of args, leaving the
// separator and prompt suffix in place.
func InsertBeforeDashDash(args, extra []string) []string {
	end := slices.Index(args, "--")
	if end < 0 {
		end = len(args)
	}
	out := make([]string, 0, len(args)+len(extra))
	out = append(out, args[:end]...)
	out = append(out, extra...)
	return append(out, args[end:]...)
}

// SplitOptionPrefix splits caller args into option-region tokens and positional
// suffix tokens. When args contains "--", everything before "--" is the option
// region and everything after "--" is the suffix (dropping the duplicate "--").
// Otherwise only leading flag tokens (and their consumed values per valueFlags)
// belong to the option region.
func SplitOptionPrefix(args []string, valueFlags map[string]bool) (options, rest []string, hasSep bool) {
	if sep := slices.Index(args, "--"); sep >= 0 {
		return args[:sep], args[sep+1:], true
	}
	i := 0
	for i < len(args) {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		i++
		if !strings.Contains(a, "=") && valueFlags[a] && i < len(args) {
			i++
		}
	}
	return args[:i], args[i:], false
}

// MergeManagedArgs merges caller args into a managed Codex launcher's
// launchArgs. When launchArgs contains "--", caller options (such as
// -c mcp_servers.persona_reports.*) are inserted before "--" while positional
// prompt arguments stay after "--".
func MergeManagedArgs(launchArgs, args []string, valueFlags map[string]bool) []string {
	sep := slices.Index(launchArgs, "--")
	if sep < 0 {
		return append(launchArgs, args...)
	}
	opts, rest, _ := SplitOptionPrefix(args, valueFlags)
	out := make([]string, 0, len(launchArgs)+len(opts)+len(rest))
	out = append(out, launchArgs[:sep]...)
	out = append(out, opts...)
	out = append(out, launchArgs[sep:]...)
	return append(out, rest...)
}

// ProviderArgs formats the -c overrides pointing a managed Codex launcher at a
// gateway provider table.
func ProviderArgs(base string, hasKey bool, catalog string, bindings map[string]string) []string {
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	provider := "{name=" + q("Persona launcher") + ",base_url=" + q(base) + `,wire_api="responses"`
	if hasKey {
		provider += `,env_key="OPENAI_API_KEY"`
		if catalog != "" {
			provider += ",model_catalog_url=" + q(catalog)
		}
	}
	if len(bindings) > 0 {
		names := make([]string, 0, len(bindings))
		for name := range bindings {
			names = append(names, name)
		}
		sort.Strings(names)
		entries := make([]string, 0, len(names))
		for _, name := range names {
			entries = append(entries, q(name)+"="+q(bindings[name]))
		}
		provider += `,env_http_headers={` + strings.Join(entries, ",") + `}`
	}
	return []string{"-c", `model_provider="persona-launcher"`, "-c", "model_providers.persona-launcher=" + provider + "}"}
}

func isManagedModelFlag(agent, arg string) bool {
	if arg == "-m" || arg == "--model" || strings.HasPrefix(arg, "--model=") || strings.HasPrefix(arg, "-m=") {
		return true
	}
	return agent == "codex" && len(arg) > 2 && strings.HasPrefix(arg, "-m")
}

// BuildManagedLaunchArgv assembles the argument vector for a managed launcher.
// For Codex, provider overrides, default model flags, and caller options are
// all placed before any "--" carried by respArgs.
func BuildManagedLaunchArgv(
	agent string,
	args, respArgs []string,
	respEffort, respModel string,
	withoutModelArgs func([]string) []string,
	claudeEffort func(argv []string, callerStart int, effort string) []string,
	codexProvider func(mergedArgs []string) []string,
	codexValueFlags map[string]bool,
	agySettings func() string,
) []string {
	if agent == "agy" && slices.Equal(args, []string{"models"}) {
		respArgs = withoutModelArgs(respArgs)
		respModel = ""
	}
	hasModelArg := false
	hasSettingsArg := false
	cleanRespArgs := slices.Clone(respArgs)
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if isManagedModelFlag(agent, arg) {
			hasModelArg = true
			cleanRespArgs = withoutModelArgs(cleanRespArgs)
		}
		if arg == "--settings" || strings.HasPrefix(arg, "--settings=") {
			hasSettingsArg = true
		}
	}
	for _, arg := range cleanRespArgs {
		if arg == "--" {
			break
		}
		if isManagedModelFlag(agent, arg) {
			hasModelArg = true
		}
		if arg == "--settings" || strings.HasPrefix(arg, "--settings=") {
			hasSettingsArg = true
		}
	}
	launchArgs := append([]string{agent}, cleanRespArgs...)
	switch agent {
	case "claude":
		return claudeEffort(append(launchArgs, args...), len(launchArgs), respEffort)
	case "codex":
		launchArgs = InsertBeforeDashDash(launchArgs, codexProvider(MergeManagedArgs(slices.Clone(cleanRespArgs), args, codexValueFlags)))
		if respModel != "" && !hasModelArg {
			launchArgs = InsertBeforeDashDash(launchArgs, []string{"-m", respModel})
		}
		return MergeManagedArgs(launchArgs, args, codexValueFlags)
	case "agy":
		if respModel != "" && !hasModelArg {
			launchArgs = append(launchArgs, "--model", respModel)
		}
		if settings := agySettings(); settings != "" && !hasSettingsArg {
			launchArgs = append(launchArgs, "--settings", settings)
		}
	}
	return append(launchArgs, args...)
}

// BypassArgs returns argv with the flag that runs Codex without approvals or
// sandbox. valueFlags names the options that consume the following argument.
// It is idempotent: an existing bypass/yolo flag is kept.
func BypassArgs(argv []string, valueFlags map[string]bool) []string {
	end := slices.Index(argv, "--")
	if end < 0 {
		end = len(argv)
	}
	for i := 0; i < end; i++ {
		if argv[i] == "--dangerously-bypass-approvals-and-sandbox" || argv[i] == "--yolo" {
			return argv
		}
		if valueFlags[argv[i]] {
			i++
		}
	}
	return slices.Insert(slices.Clone(argv), end, "--dangerously-bypass-approvals-and-sandbox")
}

// HasModelOrProfile reports whether argv specifies a model, profile, or
// local-provider flag before "--".
func HasModelOrProfile(argv []string, valueFlags map[string]bool) bool {
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			return false
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		flag, val, attached := a, "", false
		if strings.HasPrefix(a, "--") {
			flag, val, attached = strings.Cut(a, "=")
		} else if len(a) > 2 {
			flag, val, attached = a[:2], strings.TrimPrefix(a[2:], "="), true
		}
		if !attached && valueFlags[flag] && i+1 < len(argv) {
			i++
			val = argv[i]
		}
		key, _, _ := strings.Cut(val, "=")
		switch {
		case flag == "-m", flag == "--model", flag == "-p", flag == "--profile", flag == "--oss":
			return true
		case (flag == "-c" || flag == "--config") && strings.TrimSpace(key) == "model":
			return true
		}
	}
	return false
}

// WithoutDefaultModel strips the explicit "--model default" placeholder forms.
func WithoutDefaultModel(argv []string) []string {
	out := make([]string, 0, len(argv))
	for i := 0; i < len(argv); i++ {
		if argv[i] == "--" {
			out = append(out, argv[i:]...)
			break
		}
		if argv[i] == "--model=default" || argv[i] == "-m=default" || argv[i] == "-mdefault" {
			continue
		}
		if (argv[i] == "--model" || argv[i] == "-m") && i+1 < len(argv) && argv[i+1] == "default" {
			i++
			continue
		}
		out = append(out, argv[i])
	}
	return out
}

// ExecutionArgs builds a launcher's argv running execution e: its model in
// place of any the words name, and its effort/service-tier, which as the
// purpose's explicit choice takes precedence over the launcher's defaults.
// withoutModelArgs removes any prior model flag.
func ExecutionArgs(argv []string, model, effort, serviceTier string, withoutModelArgs func([]string) []string) []string {
	var extra []string
	argv = WithoutDefaultModel(argv)
	if model == "default" {
		model = ""
	}
	if model != "" {
		argv = withoutModelArgs(argv)
		extra = append(extra, "--model", model)
	}
	if effort != "" {
		extra = append(extra, "-c", "model_reasoning_effort="+effort)
	}
	if serviceTier != "" {
		extra = append(extra, "-c", "service_tier="+serviceTier)
	}
	return InsertBeforeDashDash(argv, extra)
}

// TrustKeys returns the terminal keys that move a trust dialog's cursor from
// its current option to the trust/yes option and confirm it, or nil when the
// screen is not a recognizable trust prompt.
func TrustKeys(text string) []string {
	d := screen.ParseDialog(text)
	if d == nil || d.Cursor == "" || !strings.Contains(strings.ToLower(d.Question), "trust") {
		return nil
	}
	cur, trust := -1, -1
	for i, o := range d.Options {
		if o.Key == d.Cursor {
			cur = i
		}
		if l := strings.ToLower(o.Label); trust < 0 && (strings.HasPrefix(l, "trust") || strings.HasPrefix(l, "yes")) {
			trust = i
		}
	}
	if cur < 0 || trust < 0 {
		return nil
	}
	var keys []string
	for i := cur; i < trust; i++ {
		keys = append(keys, "down")
	}
	for i := cur; i > trust; i-- {
		keys = append(keys, "up")
	}
	return append(keys, "enter")
}

// SignInScreen reports whether text is Codex's sign-in screen rather than the
// composer or a conversation quoting sign-in wording.
func SignInScreen(text string) bool {
	d := screen.ParseDialog(text)
	if d == nil || d.Cursor == "" || len(d.Options) < 2 || screen.ReadCodex(text).View == screen.CodexComposer {
		return false
	}
	for _, o := range d.Options {
		if strings.HasPrefix(strings.ToLower(o.Label), "sign in with ") {
			return true
		}
	}
	return false
}
