package panebind

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// GeminiProvider is the Antigravity model-provider name that selects the
// gemini API-key auth mode.
const GeminiProvider = "gemini"

// ChannelSpec carries per-session / per-probe channel routing and credentials
// to the Antigravity companion over the local runtime socket. Credentials stay
// in memory and are never placed in process env, arguments, files or logs.
type ChannelSpec = agentexec.ChannelSpec

// ParseNativeAuthMode validates and canonicalizes a confirmed native Antigravity auth mode ("oauth" or "gemini-api-key").
func ParseNativeAuthMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case proto.AgyAuthModeOAuth:
		return proto.AgyAuthModeOAuth, true
	case proto.AgyAuthModeGeminiAPIKey:
		return proto.AgyAuthModeGeminiAPIKey, true
	default:
		return "", false
	}
}

// NewNativeMigrateChannelSpec builds an explicit native Antigravity channel spec carrying migrate intent (#36259).
// It leaves Env, Rev, and Scope empty so the companion routes strictly to its current native default pool.
func NewNativeMigrateChannelSpec(authMode string) (*ChannelSpec, bool) {
	canonical, ok := ParseNativeAuthMode(authMode)
	if !ok {
		return nil, false
	}
	return &ChannelSpec{ID: "native", AuthMode: canonical, Migrate: true}, true
}

// NewChannelSpec builds a channel spec from launcher id, revision and env.
// When no key/base-url/provider selects an auth mode and the env is empty the
// native OAuth pool is used and nil is returned. The env map is mutated to set
// the default provider exactly as the node builder did.
func NewChannelSpec(id, rev string, envMap map[string]string) *ChannelSpec {
	hasKey := strings.TrimSpace(envMap["GEMINI_API_KEY"]) != ""
	hasBaseURL := strings.TrimSpace(envMap["GOOGLE_GEMINI_BASE_URL"]) != ""
	provider := strings.TrimSpace(envMap["PERSONA_AGY_MODEL_PROVIDER"])
	if (hasKey || hasBaseURL) && provider == "" {
		envMap["PERSONA_AGY_MODEL_PROVIDER"] = GeminiProvider
		provider = GeminiProvider
	}
	authMode := "oauth"
	if strings.EqualFold(provider, GeminiProvider) || hasKey {
		authMode = "gemini-api-key"
	}
	if authMode == "oauth" && len(envMap) == 0 {
		return nil
	}
	rev = strings.TrimSpace(rev)
	if rev == "" {
		rev = ChannelEnvHash(envMap)
	}
	return &ChannelSpec{ID: agentexec.ChannelID(id), AuthMode: authMode, Rev: rev, Env: envMap}
}

// ChannelEnvHash is the stable 12-hex digest of an env map's sorted keys and
// values.
func ChannelEnvHash(env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		_, _ = h.Write([]byte(k))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(env[k]))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// ProxyChange follows a proxy signature across probes. A signature equal to
// the initial one clears the pending change; a new signature must repeat on a
// second probe before it counts (so a transient installer state restarts
// nothing).
type ProxyChange = proxyChange

type proxyChange struct {
	Seen    string
	Pending bool
}

// See records a probe signature against the initial signature and reports a
// confirmed change.
func (c *ProxyChange) See(initial, now string) bool {
	if now == initial {
		*c = ProxyChange{}
		return false
	}
	if !c.Pending || c.Seen != now {
		c.Seen, c.Pending = now, true
		return false
	}
	return true
}

// CompanionWorking applies the restart policy to a companion's session inventory.
func CompanionWorking(sessions []proto.Session) bool {
	for _, session := range sessions {
		if session.Status == proto.StatusWorking || FiniteBackground(session) {
			return true
		}
	}
	return false
}

// FiniteBackground: s lists background work the companion identified and that ends by itself, which a companion
// restart would stop ("All your subagents and background tasks have been stopped due to server restart"): a Background
// task agyIdentifiedFiniteTask accepts, or a running entry in Subagents or Workflows. Only identified work counts, so a
// misread row can never hold an upgrade forever: integrations/antigravity/lib/background.js extractBackground calls a
// task shell both for a matched run_command (with its command line) and for any start notice it could not match to its
// tool call (none, or two calls claiming the step), and a description cannot tell an unmatched command from an
// unmatched schedule in either direction (its own fixtures include a one-shot timer described "Check status" and a
// cron schedule described "Timer: 60s"). Schedules (kind monitor: agy's `schedule`, cron or one-shot, which the row does
// not tell apart) are left out too, so a one-shot timer, like an unmatched task, is still stopped by a restart, as
// before #17200; closing that needs the companion to carry what it knows (its computed oneShot, whether a task was
// matched), the companion-side follow-up.
// The rows are the companion's runtime.sessions: Background lists only tasks running in a session its `agy acp` has
// loaded (a terminal's tasks come separately, in agyPaneBackground, and a restart does not stop them), and the
// hub-derived BackgroundWorking / BackgroundWaiting are not read, as they count a monitor too. Unlike
// agy.RowSafeIdle, which keeps idle compaction off every session with any background entry, this only decides
// whether a restart must wait. The list is not a full inventory: the companion lists only its recent sessions
// (rt.recent: up to 80 from the last 14 days, besides those with live work, assistants and ones the phone drove lately)
// and at most 50 running tasks per session, which this node caps at 50 too, so a command in an unlisted idle session or
// behind 50 schedules is missed. Closing that needs a drain signal the companion computes before those limits (#17200,
// the companion-side follow-up).

// FiniteBackground reports whether a runtime session lists background work
// the companion identified and that ends by itself, which a companion restart
// would stop. Only identified work counts so a misread row can never hold an
// upgrade forever; schedules are left out.
func FiniteBackground(s proto.Session) bool {
	for _, task := range s.Background {
		if IdentifiedFiniteTask(task) {
			return true
		}
	}
	for _, sub := range s.Subagents {
		if sub.Running {
			return true
		}
	}
	for _, wf := range s.Workflows {
		if wf.Running {
			return true
		}
	}
	return false
}

// IdentifiedFiniteTask reports whether task is finite background work matched
// to its tool call: a run_command shell with its command line, a workflow or
// an invoke_subagent.
func IdentifiedFiniteTask(task proto.BackgroundTask) bool {
	switch task.Kind {
	case proto.BackgroundTaskKindWorkflow, proto.BackgroundTaskKindAgent:
		return true
	case proto.BackgroundTaskKindShell:
		return task.Command != ""
	}
	return false
}
