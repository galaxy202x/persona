package assistant

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// Wave 12-2 cache-warm resource resolution and pool port. The node root keeps
// the assistantCachePool/entry types and their mutexes; this package only
// reads and mutates them through narrow adapters.

// WarmRoute identifies a cache-warm circuit by launcher and upstream base URL.
type WarmRoute struct {
	launcher string
	upstream string
}

// NewWarmRoute builds a cache-warm route projection.
func NewWarmRoute(launcher, upstream string) WarmRoute {
	return WarmRoute{launcher: launcher, upstream: upstream}
}

func (r WarmRoute) Launcher() string { return r.launcher }
func (r WarmRoute) Upstream() string { return r.upstream }

// EffectiveCacheWarmExecution folds the policy, tone card and system prompt
// the runtime actually runs into the request execution the warm circuit binds.
// A same-role revision deferred while the runtime works keeps the stored
// values, so the unchanged prefix reuses its proxy instead of switching ports
// and restarting the worker. The resolved-layer attestation flags are left as
// the request attested them; the identity predicate gates comparison on them.
func EffectiveCacheWarmExecution(e modelswitch.Execution, supervisionInstructions, styleInstructions, systemPrompt string) modelswitch.Execution {
	e.SupervisionInstructions = supervisionInstructions
	e.StyleInstructions = styleInstructions
	e.SystemPrompt = systemPrompt
	return e
}

// WarmProxy is the cache-warm reverse proxy surface the keepalive core uses.
type WarmProxy interface {
	BaseURL() string
	Input()
	Confirm(string)
	Forget()
	Close()
	CloseListener()
	Discarded() bool
	Tripped() bool
	Tick(context.Context, time.Time, *assistantwire.CacheKeepalive, bool)
}

// WarmEntry is one pool entry projected across the boundary.
type WarmEntry interface {
	Launcher() string
	Stamp() string
	Execution() modelswitch.Execution
	Proxy() WarmProxy
	Checking() bool
	SetChecking(bool)
}

// WarmStore is the assistantCachePool surface the sweep and agy setup use.
// Lock/Unlock mirror the pool mutex; methods documented as locked assume the
// caller holds it.
type WarmStore interface {
	Lock()
	Unlock()
	Now() time.Time
	PruneBreakers(now time.Time)
	Entries() map[string]WarmEntry
	// Entry returns the entry registered for id (or nil); the adapter takes the pool lock.
	Entry(id string) WarmEntry
	// FinishCheck clears the checking flag and removes the entry only if it is
	// still the same live proxy, closing that proxy outside the lock.
	FinishCheck(id string, e WarmEntry)
	SetEnabled(enabled bool)
	Bypassed(route WarmRoute, stamp string) bool
	// RetireEntry removes e for id only if it is still registered and closes it
	// outside the lock.
	RetireEntry(id string, e WarmEntry)
}

// WarmRuntime is the runtimeConn surface cache-warm resources use.
type WarmRuntime interface {
	Agent() string
	LocalCompaction() bool
	AssistantEnvironment() bool
}

// AgyChannel is the agy channel settings the environment injects.
type AgyChannel interface {
	AuthMode() string
	Env() map[string]string
	SetEnv(map[string]string)
	SetRev(string)
}

// Proc is the assistantProc surface the cache-warm sweep, recycling and the
// idle reaper use. The node root implements it with uniquely prefixed accessors
// so the concrete root type and its lock remain unchanged.
type Proc interface {
	W122ID() string
	W122Agent() string
	W122Alive() bool
	W122Lock()
	W122Unlock()
	W122WorkingLocked() bool
	W122Busy() bool
	W122TurnError() string
	W122TurnErrorKind() string

	// Fields read by the reap decisions; all are called while p.mu is held.
	W122LastActive() time.Time
	W122Compacting() (running, interactive bool)
	W122Manual() bool
	W122ControlsLen() int
	W122Written() []WrittenInput
	W122Lifecycle() bool
	W122TasksLen() int
	W122ReleaseAfter() time.Duration
	W122CompactIdleAt() int
	W122ReleaseCompactAt() int
	W122Round() bool
	W122Compacted() bool
	W122ContextTokens() int
	W122CXBusy() bool
	W122HasCodex() bool

	// Mutations under p.mu.
	W122SetRelease(ReleaseWindow)
	W122MarkManualTimeout()
	W122ReleaseCompaction() bool
	W122SetReleaseCompaction(bool)
	W122MarkCompacted()
	W122BeginCompaction(startedAt time.Time)
	W122InvalidateUpdateTasks()

	// Lock-free or own-lock operations.
	W122Attributable() bool
	W122CacheWarmTripped() bool
	W122Write([]byte) error
	W122Stop()
}

// WrittenInput is the portable projection of one queued/lifecycle input.
type WrittenInput struct {
	at     time.Time
	queued bool
}

// NewWrittenInput builds a written-input projection.
func NewWrittenInput(at time.Time, queued bool) WrittenInput {
	return WrittenInput{at: at, queued: queued}
}

func (w WrittenInput) At() time.Time { return w.at }
func (w WrittenInput) Queued() bool  { return w.queued }

// ReleaseWindow is the portable projection of the root assistantRelease.
type ReleaseWindow struct {
	after     time.Duration
	compactAt int
}

// NewReleaseWindow builds a release-window projection.
func NewReleaseWindow(after time.Duration, compactAt int) ReleaseWindow {
	return ReleaseWindow{after: after, compactAt: compactAt}
}

func (r ReleaseWindow) After() time.Duration { return r.after }
func (r ReleaseWindow) CompactAt() int       { return r.compactAt }

// CacheWarmDeps lists the node operations the cache-warm resources and sweep
// use. It embeds the proxy-environment port so the Claude branch can resolve
// the effective proxy environment in the same core.
type CacheWarmDeps interface {
	ProxyEnvDeps

	Store() WarmStore
	Stamp(launcher string) string
	ManagedCatalog(launcher string) (proto.ManagedLauncher, bool)
	AssistantAgent(ctx context.Context, launcher string) (string, error)
	AssistantRuntime(launcher string) WarmRuntime
	AgyChannelForRuntime(ctx context.Context, rt WarmRuntime, launcher string) (AgyChannel, error)
	ChannelEnvHash(env map[string]string) string
	AddNoProxy(ours string, lookup func(string) string) (upper, lower string)

	Lock()
	Unlock()
	ProcessSession(id string) Proc
	HasRunningSubagent(id string) bool
	RememberExitError(id, turnErr, turnKind string, p Proc)
	StopAndWaitOne(p Proc) int

	AssistantModelDecision(ctx context.Context, id string) (launcher string, exec modelswitch.Execution, known bool)
	IsVisitorSession(id string) bool
	IsRouterSession(id string) bool
	ExecutionFingerprint(launcher string, e modelswitch.Execution) string
	LocalSessionProc(id string) Proc
	RuntimeSessionID(id string) bool
	RuntimeStatus(id string) (string, bool)
	RuntimeActiveCompaction(id string) bool

	ForgetCacheWarm(id string)
	StartCacheWarmWith(id, launcher, cwd, settings, configPath string, c Compaction, e modelswitch.Execution, excluded bool) (WarmProxy, string, string)
	// BindEntry registers a newly bound runtime session using the full root
	// execution value captured by the root adapter.
	BindEntry(session string, proxy WarmProxy, launcher, stamp string)

	Logf(format string, args ...any)
}

// CacheWarmResources gives local and hosted starts identical scope, breaker
// checks and precedence.
func CacheWarmResources(d CacheWarmDeps, id, launcher, cwd, settings, configPath string, c Compaction, e modelswitch.Execution, excluded bool) (runnerproto.Resources, WarmRoute, string, bool) {
	if h := d.AssistantRuntime(launcher); h != nil && h.Agent() == "agy" {
		return AgyCacheWarmResources(d, h, launcher, c, e, excluded)
	}
	if e.CacheKeepalive == nil || !e.CacheKeepalive.Valid() {
		return runnerproto.Resources{}, WarmRoute{}, "", false
	}
	b := d.Store()
	b.SetEnabled(e.CacheKeepalive.Enabled)
	if !e.CacheKeepalive.Enabled || excluded || e.Strict || proto.IsExternalLauncher(launcher) || !c.EndpointKnown() {
		return runnerproto.Resources{}, WarmRoute{}, "", false
	}
	// A disconnected managed runtime can fall back to an unknown shell probe in
	// assistantAgent. Its catalog identity still rules it out for Claude replay.
	// A local launcher's program keeps its own cache: Persona puts nothing between it and its gateway.
	if managed, ok := d.ManagedCatalog(launcher); ok && (managed.AgentType() != "claude" || managed.Local) {
		return runnerproto.Resources{}, WarmRoute{}, "", false
	}
	route := NewWarmRoute(launcher, cmp.Or(c.Endpoint(), "https://"+proto.AnthropicAPIHost))
	stamp := d.Stamp(launcher)
	if b.Bypassed(route, stamp) {
		d.Logf("cache_proxy launcher=%s circuit=bypassed (starting without cache warming)", launcher)
		return runnerproto.Resources{}, WarmRoute{}, "", false
	}
	agent, err := d.AssistantAgent(context.Background(), launcher)
	if err != nil || agent != "claude" {
		return runnerproto.Resources{}, WarmRoute{}, "", false
	}
	proxyEnv := ClaudeEffectiveProxyEnv(d, launcher, cwd, settings, configPath, c)
	return runnerproto.Resources{CachePolicy: e.CacheKeepalive, CacheUpstream: route.upstream, ProxyEnv: proxyEnv}, route, stamp, true
}
