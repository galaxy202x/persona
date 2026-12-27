package agy

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// defaultIdleMaxConcurrent bounds how many automatic idle compactions can run
	// concurrently across a node so a cold start or periodic sweep does not spawn
	// an unbounded storm of Antigravity ACP workers at once.
	defaultIdleMaxConcurrent = 2

	agyIdleAgentName = "agy"
)

// IdleHost is the narrow view of one connected Antigravity runtime the idle
// compactor reads. Implementations must be comparable (such as a pointer or a
// single-pointer wrapper struct) so host identity matches across updates.
type IdleHost interface {
	Agent() string
	ID() string
	Row(id string) (proto.Session, bool)
	HelloLauncher() string
	CloseGenOf(id string) uint64
	// Closed reports whether the connection's peer is done.
	Closed() bool
	// Ready reports whether the peer channel exists.
	Ready() bool
	// LocalCompaction reports whether this runtime can run local idle compaction.
	LocalCompaction() bool
}

// IdleCompaction is the running compaction handle observed or waited on by the
// idle sweep and pre-input paths.
type IdleCompaction interface {
	Silent() bool
	Done() <-chan struct{}
	Checkpoint() <-chan struct{}
	Result() error
	Generation() string
}

// IdleQuotaPermit identifies an admitted account-level quota reservation until
// it settles.
type IdleQuotaPermit interface {
	IsProbe() bool
}

// IdleQuotaGate coordinates account-wide quota backoff and recovery probes
// shared across idle sweeps, pre-input compaction, and manager compactions.
type IdleQuotaGate interface {
	Flush()
	Ready(scope string, row proto.Session, now time.Time) (ready, retry bool)
	Reserve(scope string, now time.Time) (IdleQuotaPermit, bool)
	Finish(permit IdleQuotaPermit, id string, now time.Time, success, quota bool)
}

// IdlePersistedMarkers holds durable per-session idle-compaction watermarks
// loaded from session state.
type IdlePersistedMarkers struct {
	hasUncompactable   bool
	uncompactableRowAt time.Time
	hasCompacted       bool
	compactedRowAt     time.Time
}

// WithUncompactable records a persisted uncompactable watermark on m.
func (m IdlePersistedMarkers) WithUncompactable(rowUpdatedAt time.Time) IdlePersistedMarkers {
	m.hasUncompactable = true
	m.uncompactableRowAt = rowUpdatedAt
	return m
}

// WithCompacted records a persisted compacted watermark on m.
func (m IdlePersistedMarkers) WithCompacted(rowUpdatedAt time.Time) IdlePersistedMarkers {
	m.hasCompacted = true
	m.compactedRowAt = rowUpdatedAt
	return m
}

// IdleMarkerUpdate describes durable marker mutations to apply outside
// IdleCompactor.mu.
type IdleMarkerUpdate struct {
	clearUncompactable bool
	clearCompacted     bool
	setUncompactable   bool
	uncompactableRowAt time.Time
	setCompacted       bool
	compactedRowAt     time.Time
}

// ClearUncompactable reports whether the persisted uncompactable marker should be cleared.
func (u IdleMarkerUpdate) ClearUncompactable() bool { return u.clearUncompactable }

// ClearCompacted reports whether the persisted compacted watermark should be cleared.
func (u IdleMarkerUpdate) ClearCompacted() bool { return u.clearCompacted }

// UncompactableRowAt returns the row timestamp to persist as uncompactable, if set.
func (u IdleMarkerUpdate) UncompactableRowAt() (time.Time, bool) {
	return u.uncompactableRowAt, u.setUncompactable
}

// CompactedRowAt returns the row timestamp to persist as compacted, if set.
func (u IdleMarkerUpdate) CompactedRowAt() (time.Time, bool) {
	return u.compactedRowAt, u.setCompacted
}

// IdleRuntimeSnapshot pairs a connected host with one of its listed sessions.
type IdleRuntimeSnapshot struct {
	host    IdleHost
	session proto.Session
}

// NewIdleRuntimeSnapshot builds one runtime session snapshot for PruneStates or Sweep.
func NewIdleRuntimeSnapshot(host IdleHost, session proto.Session) IdleRuntimeSnapshot {
	return IdleRuntimeSnapshot{host: host, session: session}
}

// IdleThresholds holds the effective thresholds for one Antigravity session.
type IdleThresholds struct {
	thresholds       assistantwire.AgyIdleThresholds
	assistant        bool
	skipIdleBackstop bool
	warmTokens       int
}

// IdleMatch describes an eligible automatic or explicit compaction trigger.
type IdleMatch struct {
	explicit  bool
	scope     string
	idleFor   time.Duration
	threshold int
	warm      bool
}

// IdleFor returns how long the session has been observed safe-idle.
func (m IdleMatch) IdleFor() time.Duration { return m.idleFor }

// Threshold returns the matched token threshold, or 0 when compaction may not start.
func (m IdleMatch) Threshold() int { return m.threshold }

// Warm reports whether this match was triggered by the soft warm window.
func (m IdleMatch) Warm() bool { return m.warm }

// IdleAttempt identifies one in-flight compaction attempt for stale-owner
// rollback and attemptToken fencing.
type IdleAttempt struct {
	quota             IdleQuotaPermit
	token             uint64
	previousAttempted bool
	previousAt        time.Time
	previousWarm      bool
}

// Token returns the monotonic attempt token assigned by IdleCompactor.
func (a IdleAttempt) Token() uint64 { return a.token }

// IdleSessionSnapshot is a read-only value copy of one session's tracked idle
// compaction state.
type IdleSessionSnapshot struct {
	host               IdleHost
	gen                uint64
	attemptToken       uint64
	warmAttempt        bool
	explicit           bool
	safeIdleSince      time.Time
	warmIdleSince      time.Time
	lastRowTime        time.Time
	lastTokens         int
	attempted          bool
	compactedRowAt     time.Time
	lastAttempt        time.Time
	failures           int
	uncompactable      bool
	uncompactableRowAt time.Time
}

// Host returns the last owning host recorded for the session.
func (s IdleSessionSnapshot) Host() IdleHost { return s.host }

// AttemptToken returns the active attempt token, or 0 when idle.
func (s IdleSessionSnapshot) AttemptToken() uint64 { return s.attemptToken }

// WarmAttempt reports whether the recorded attempt was a warm compaction.
func (s IdleSessionSnapshot) WarmAttempt() bool { return s.warmAttempt }

// SafeIdleSince returns when the session was first observed safe-idle.
func (s IdleSessionSnapshot) SafeIdleSince() time.Time { return s.safeIdleSince }

// LastRowTime returns the last observed session UpdatedAt timestamp.
func (s IdleSessionSnapshot) LastRowTime() time.Time { return s.lastRowTime }

// Attempted reports whether compaction is currently latched for the session.
func (s IdleSessionSnapshot) Attempted() bool { return s.attempted }

// CompactedRowAt returns the row timestamp watermark of the last successful compaction.
func (s IdleSessionSnapshot) CompactedRowAt() time.Time { return s.compactedRowAt }

// LastAttempt returns when the last compaction attempt started or failed.
func (s IdleSessionSnapshot) LastAttempt() time.Time { return s.lastAttempt }

// Failures returns the consecutive transient failure count.
func (s IdleSessionSnapshot) Failures() int { return s.failures }

// Uncompactable reports whether the session is latched as permanently unreadable.
func (s IdleSessionSnapshot) Uncompactable() bool { return s.uncompactable }

// IdleCompactHost supplies the narrow external host capabilities IdleCompactor
// needs from the node: policy & model limits, shared account quota gate,
// runtime ownership & compaction execution, session eligibility & durable
// marker persistence, write-lock serialization, and logging.
type IdleCompactHost interface {
	Policy() assistantwire.AgyIdleCompaction
	HardLimit(row proto.Session) int
	QuotaScope(h IdleHost, row proto.Session) string
	Quota() IdleQuotaGate

	IsAssistant(id string) bool
	IsManaged(id string) bool
	ReloadPreparing() bool
	HasActiveInteraction(id string) bool
	SessionGuarded(id, cwd string, checkGuestCwd bool) bool
	RevokedGuestError(id string) error
	IsGuestSession(id, cwd string) bool
	PersistedMarkers(id string) IdlePersistedMarkers
	UpdatePersistedMarkers(id string, update IdleMarkerUpdate)

	OwnerOf(id string) (owner IdleHost, tracked bool)
	HasUnlistedRuntime(h IdleHost) bool
	RuntimeSnapshots() (snaps []IdleRuntimeSnapshot, available bool)
	ActiveCompaction(id string) IdleCompaction
	OwnsLiveAtGen(h IdleHost, id string, gen uint64) bool
	StartCompaction(ctx context.Context, h IdleHost, id string, assistant, silent, onlyRunning bool) (IdleCompaction, error)

	TakeWrite(id string) func()
	TryTakeWrite(id string) (func(), bool)
	TakeIdleWrite(id string) (func(), bool)
	CompactFailed(ctx context.Context, detail string) error
	Logf(format string, args ...any)
}

type idleSession struct {
	host               IdleHost
	gen                uint64
	attemptToken       uint64
	warmAttempt        bool
	explicit           bool
	safeIdleSince      time.Time
	warmIdleSince      time.Time
	lastRowTime        time.Time
	lastTokens         int
	attempted          bool
	compactedRowAt     time.Time
	lastAttempt        time.Time
	failures           int // failed attempts in a row, for RetryDelay
	uncompactable      bool
	uncompactableRowAt time.Time
}

func (s *idleSession) snapshot() IdleSessionSnapshot {
	return IdleSessionSnapshot{
		host:               s.host,
		gen:                s.gen,
		attemptToken:       s.attemptToken,
		warmAttempt:        s.warmAttempt,
		explicit:           s.explicit,
		safeIdleSince:      s.safeIdleSince,
		warmIdleSince:      s.warmIdleSince,
		lastRowTime:        s.lastRowTime,
		lastTokens:         s.lastTokens,
		attempted:          s.attempted,
		compactedRowAt:     s.compactedRowAt,
		lastAttempt:        s.lastAttempt,
		failures:           s.failures,
		uncompactable:      s.uncompactable,
		uncompactableRowAt: s.uncompactableRowAt,
	}
}

type idlePruneCandidate struct {
	id    string
	host  IdleHost
	state *idleSession
	gen   uint64
}

type idleAdopt struct {
	id      string
	newHost IdleHost
	state   *idleSession
	gen     uint64
}

// IdleCompactor owns the per-session idle-compaction state table, concurrency
// slot cap and in-flight counter, monotonic attempt tokens, clock override,
// and synchronizing mutex for Antigravity automatic and pre-input compaction.
// Its zero value is ready for use.
type IdleCompactor struct {
	mu            sync.Mutex
	nowFn         func() time.Time
	maxConcurrent int // <= 0 uses defaultIdleMaxConcurrent
	inFlight      int
	attemptSeq    uint64
	sessions      map[string]*idleSession
}

// IdleQuotaScope builds the quota scope for a runtime-backed launcher.
func IdleQuotaScope(rowLauncher, helloLauncher, hostID, agent string, scopeOf func(runtime, launcher string) string) string {
	launcher := cmp.Or(rowLauncher, helloLauncher, agent)
	return proto.AgyAccountScope(launcher, scopeOf(hostID, launcher))
}

// SetClock overrides the clock used for idle-compaction timestamps and
// cooldowns. A nil function restores time.Now.
func (c *IdleCompactor) SetClock(now func() time.Time) {
	c.mu.Lock()
	c.nowFn = now
	c.mu.Unlock()
}

// Now returns the current time from the configured clock or time.Now.
func (c *IdleCompactor) Now() time.Time {
	c.mu.Lock()
	clock := c.nowFn
	c.mu.Unlock()
	if clock != nil {
		return clock()
	}
	return time.Now()
}

// SetMaxConcurrent overrides the maximum number of concurrent automatic idle
// compactions for this compactor. Non-positive values restore
// defaultIdleMaxConcurrent.
func (c *IdleCompactor) SetMaxConcurrent(limit int) {
	c.mu.Lock()
	c.maxConcurrent = limit
	c.mu.Unlock()
}

// MaxConcurrent returns the effective concurrency cap for automatic idle
// compactions.
func (c *IdleCompactor) MaxConcurrent() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.maxConcurrentLocked()
}

func (c *IdleCompactor) maxConcurrentLocked() int {
	if c.maxConcurrent > 0 {
		return c.maxConcurrent
	}
	return defaultIdleMaxConcurrent
}

// InFlight returns the number of concurrency slots currently held.
func (c *IdleCompactor) InFlight() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inFlight
}

// TryAcquireSlot reserves one automatic compaction concurrency slot if under
// the compactor's configured cap.
func (c *IdleCompactor) TryAcquireSlot() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inFlight >= c.maxConcurrentLocked() {
		return false
	}
	c.inFlight++
	return true
}

// ReleaseSlot releases one previously acquired compaction concurrency slot.
func (c *IdleCompactor) ReleaseSlot() {
	c.mu.Lock()
	if c.inFlight > 0 {
		c.inFlight--
	}
	c.mu.Unlock()
}

// Snapshot returns a read-only copy of the tracked idle-compaction state for
// id, if present.
func (c *IdleCompactor) Snapshot(id string) (IdleSessionSnapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.sessions[id]
	if st == nil {
		return IdleSessionSnapshot{}, false
	}
	return st.snapshot(), true
}

func ownsSession(host IdleCompactHost, id string, h IdleHost) bool {
	owner, tracked := host.OwnerOf(id)
	return !tracked || owner == h
}

func hasOwner(host IdleCompactHost, id string) bool {
	owner, tracked := host.OwnerOf(id)
	return tracked && owner != nil
}

func hostClosed(h IdleHost) bool {
	return h != nil && h.Closed()
}

func quotaFlush(host IdleCompactHost) {
	if q := host.Quota(); q != nil {
		q.Flush()
	}
}

func quotaReady(host IdleCompactHost, scope string, row proto.Session, now time.Time) (ready, retry bool) {
	if q := host.Quota(); q != nil {
		return q.Ready(scope, row, now)
	}
	return true, false
}

func quotaReserve(host IdleCompactHost, scope string, now time.Time) (IdleQuotaPermit, bool) {
	if q := host.Quota(); q != nil {
		return q.Reserve(scope, now)
	}
	return nil, true
}

func quotaFinish(host IdleCompactHost, permit IdleQuotaPermit, id string, now time.Time, success, quota bool) {
	if q := host.Quota(); q != nil {
		q.Finish(permit, id, now, success, quota)
	}
}

// Limits computes the thresholds one session is held to.
func (c *IdleCompactor) Limits(host IdleCompactHost, p assistantwire.AgyIdleCompaction, id string, assistant bool) IdleThresholds {
	mainOrLead := slices.Contains(p.MainCompactSessions, id)
	assistant = assistant || mainOrLead || host.IsAssistant(id)
	limits := IdleThresholds{
		thresholds:       p.For(assistant),
		assistant:        assistant,
		skipIdleBackstop: p.AssistantMainLeadsOnly && assistant && !mainOrLead,
	}
	// Every Assistant conversation compacts between turns at the window (#24940); task Agents keep their thresholds.
	if assistant && p.MainCompactWindow > 0 {
		limits.warmTokens = p.MainCompactWindow
	}
	return limits
}

// SessionSafe reports whether the session is quiescent and owned by h enough
// for an automatic idle compaction. checkGuestCwd additionally rules out a
// guest session resolved by its working directory.
func (c *IdleCompactor) SessionSafe(host IdleCompactHost, h IdleHost, row proto.Session, checkGuestCwd bool) bool {
	if h == nil || !h.Ready() || h.Closed() || h.Agent() != agyIdleAgentName {
		return false
	}
	if !RowSafeIdle(row) {
		return false
	}
	if host.ReloadPreparing() {
		return false
	}
	id := row.SessionID
	if !ownsSession(host, id, h) {
		return false
	}
	if !host.IsManaged(id) {
		return false
	}
	if host.ActiveCompaction(id) != nil {
		return false
	}
	if host.HasActiveInteraction(id) {
		return false
	}
	return !host.SessionGuarded(id, row.Cwd, checkGuestCwd)
}

// UpdateState records one observation of row. settled reports that it began a
// safe-idle period on a session already observed: the end of a turn (or of
// whatever kept the session busy) that this node saw happen.
func (c *IdleCompactor) updateState(host IdleCompactHost, h IdleHost, row proto.Session, safe bool, limits IdleThresholds, now time.Time) (idleSince time.Time, settled bool) {
	markers := host.PersistedMarkers(row.SessionID)
	var clearPersisted, clearCompacted bool

	c.mu.Lock()
	if c.sessions == nil {
		c.sessions = map[string]*idleSession{}
	}
	st := c.sessions[row.SessionID]
	known := st != nil
	if st == nil {
		st = &idleSession{}
		c.sessions[row.SessionID] = st
	}
	if h != nil {
		st.host = h
	}
	idleSince, settled, clearPersisted, clearCompacted = applyObservationLocked(st, known, markers, row, safe, limits, now)
	c.mu.Unlock()

	if (clearPersisted || clearCompacted) && row.SessionID != "" {
		host.UpdatePersistedMarkers(row.SessionID, IdleMarkerUpdate{
			clearUncompactable: clearPersisted,
			clearCompacted:     clearCompacted,
		})
	}
	return idleSince, settled
}

func applyObservationLocked(st *idleSession, known bool, markers IdlePersistedMarkers, row proto.Session, safe bool, limits IdleThresholds, now time.Time) (idleSince time.Time, settled, clearPersisted, clearCompacted bool) {
	if markers.hasUncompactable && !st.uncompactable {
		st.uncompactable = true
		st.uncompactableRowAt = markers.uncompactableRowAt
	}
	if markers.hasCompacted && !st.attempted && st.lastAttempt.IsZero() {
		st.attempted = true
		st.compactedRowAt = markers.compactedRowAt
	}
	tokenThreshold := limits.thresholds.ContextTokens
	if limits.warmTokens > 0 {
		if st.warmAttempt {
			tokenThreshold = limits.warmTokens
		} else if (markers.hasUncompactable || markers.hasCompacted) && st.lastAttempt.IsZero() {
			// A session restored after a restart could have been compacted under either trigger.
			tokenThreshold = min(tokenThreshold, limits.warmTokens)
		}
	}
	if st.explicit && (st.attemptToken != 0 || preInputDue(int(row.ContextTokens), int(row.ContextWindow))) {
		// A small model can be full below the automatic idle threshold.
		tokenThreshold = 0
	}
	if int(row.ContextTokens) < tokenThreshold {
		st.attempted = false
		st.compactedRowAt = time.Time{}
		st.lastAttempt = time.Time{}
		st.attemptToken = 0
		st.warmAttempt = false
		st.failures = 0
		if st.uncompactable || markers.hasUncompactable {
			st.uncompactable = false
			st.uncompactableRowAt = time.Time{}
			clearPersisted = true
		}
		if markers.hasCompacted {
			clearCompacted = true
		}
	} else if st.uncompactable && !row.UpdatedAt.IsZero() && row.UpdatedAt.After(st.uncompactableRowAt) {
		st.uncompactable = false
		st.uncompactableRowAt = time.Time{}
		st.attempted = false
		st.compactedRowAt = time.Time{}
		st.lastAttempt = time.Time{}
		st.failures = 0
		st.warmAttempt = false
		clearPersisted = true
		if markers.hasCompacted {
			clearCompacted = true
		}
	} else if st.attempted && !st.compactedRowAt.IsZero() && st.attemptToken == 0 &&
		(row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked || (!row.UpdatedAt.IsZero() && row.UpdatedAt.After(st.compactedRowAt.Add(5*time.Second)))) {
		// Real activity (a new working/blocked turn or a timestamp past post-compact settlement) clears the compaction watermark.
		st.attempted = false
		st.compactedRowAt = time.Time{}
		st.lastAttempt = time.Time{}
		st.failures = 0
		st.warmAttempt = false
		clearCompacted = true
	} else if !st.attempted && st.failures > 0 && row.UpdatedAt.After(st.lastRowTime) && row.UpdatedAt.After(st.lastAttempt) {
		st.lastAttempt = time.Time{}
		st.failures = 0
		st.warmAttempt = false
	}
	if !safe {
		st.safeIdleSince = time.Time{}
		st.warmIdleSince = time.Time{}
		st.lastRowTime = row.UpdatedAt
		st.lastTokens = int(row.ContextTokens)
		st.gen++
		return time.Time{}, false, clearPersisted, clearCompacted
	}
	// Note when we actually observe safe idle begin. The row timestamp alone may predate a guard clearing (for
	// example a pending interaction), and newer activity begins it again.
	if st.warmIdleSince.IsZero() || st.warmIdleSince.After(now) || row.UpdatedAt.After(st.lastRowTime) {
		st.warmIdleSince = now
		settled = known
	}
	if st.safeIdleSince.IsZero() {
		if !row.UpdatedAt.IsZero() && !row.UpdatedAt.After(now) {
			st.safeIdleSince = row.UpdatedAt
		} else {
			st.safeIdleSince = now
		}
	} else if st.safeIdleSince.After(now) {
		// On a wall-clock rollback, reset safeIdleSince to now rather than an older row.UpdatedAt so
		// rollback cannot immediately trip IdleMinutes and trigger a false compaction.
		st.safeIdleSince = now
	} else if !row.UpdatedAt.IsZero() && row.UpdatedAt.After(st.lastRowTime) && row.UpdatedAt.After(st.safeIdleSince) {
		if row.UpdatedAt.After(now) {
			st.safeIdleSince = now
		} else {
			st.safeIdleSince = row.UpdatedAt
		}
	}
	st.lastRowTime = row.UpdatedAt
	st.lastTokens = int(row.ContextTokens)
	st.gen++
	idleSince = st.safeIdleSince
	return idleSince, settled, clearPersisted, clearCompacted
}

// MarkAttempt records an attempt token and trigger on the session's state. It
// returns the attempt handle carrying the previous fields needed for stale-owner
// rollback.
func (c *IdleCompactor) MarkAttempt(h IdleHost, id string, now time.Time, warm bool) IdleAttempt {
	return c.markAttempt(h, id, now, warm, false)
}

func (c *IdleCompactor) markAttempt(h IdleHost, id string, now time.Time, warm, explicit bool) IdleAttempt {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessions == nil {
		c.sessions = map[string]*idleSession{}
	}
	st := c.sessions[id]
	if st == nil {
		st = &idleSession{}
		c.sessions[id] = st
	}
	c.attemptSeq++
	token := c.attemptSeq
	attempt := IdleAttempt{
		token:             token,
		previousAttempted: st.attempted,
		previousAt:        st.lastAttempt,
		previousWarm:      st.warmAttempt,
	}
	st.attemptToken = token
	st.warmAttempt = warm
	st.explicit = explicit
	st.attempted = true
	st.lastAttempt = now
	st.gen++
	if h != nil {
		st.host = h
	}
	return attempt
}

func (c *IdleCompactor) beginAttempt(host IdleCompactHost, h IdleHost, id string, now time.Time, match IdleMatch) (IdleAttempt, bool) {
	permit, ok := quotaReserve(host, match.scope, now)
	if !ok {
		return IdleAttempt{}, false
	}
	// A reservation can cross a manager round trip. Recheck the owner before
	// marking the session or dispatching work to a superseded companion.
	if hostClosed(h) || !ownsSession(host, id, h) {
		quotaFinish(host, permit, id, c.Now(), false, false)
		return IdleAttempt{}, false
	}
	attempt := c.markAttempt(h, id, now, match.warm, match.explicit)
	attempt.quota = permit
	return attempt, true
}

// RecordSuccess applies a successful compaction result, rolling back on a stale
// owner or advancing and persisting the compacted row watermark for the active
// owner.
func (c *IdleCompactor) recordSuccess(host IdleCompactHost, h IdleHost, id string, attempt IdleAttempt, rowUpdatedAt time.Time) {
	staleOwner := hostClosed(h) || !ownsSession(host, id, h)
	quotaFinish(host, attempt.quota, id, c.Now(), !staleOwner, false)
	watermark := rowUpdatedAt
	if !staleOwner && h != nil {
		if cur, ok := h.Row(id); ok && cur.UpdatedAt.After(watermark) {
			watermark = cur.UpdatedAt
		}
	}
	persist := false
	c.mu.Lock()
	if st := c.sessions[id]; st != nil && attempt.token != 0 && st.attemptToken == attempt.token {
		st.attemptToken = 0
		if staleOwner {
			st.attempted = attempt.previousAttempted
			st.lastAttempt = attempt.previousAt
			st.warmAttempt = attempt.previousWarm
		} else {
			if st.lastRowTime.After(watermark) {
				watermark = st.lastRowTime
			}
			st.compactedRowAt = watermark
			persist = true
		}
		st.gen++
	}
	c.mu.Unlock()
	if persist && id != "" {
		host.UpdatePersistedMarkers(id, IdleMarkerUpdate{
			setCompacted:   true,
			compactedRowAt: watermark,
		})
	}
}

// RecordFailure applies a failed compaction result. A stale owner rolls back
// cleanly; permanent unreadable failures latch and persist uncompactable;
// quota/probe failures defer to the account cooldown; transient failures
// advance exponential session backoff.
func (c *IdleCompactor) recordFailure(host IdleCompactHost, h IdleHost, id string, now time.Time, attempt IdleAttempt, permanent, quota bool, rowUpdatedAt time.Time) {
	staleOwner := hostClosed(h) || !ownsSession(host, id, h)
	quotaFinish(host, attempt.quota, id, now, false, quota && !staleOwner)
	probe := attempt.quota != nil && attempt.quota.IsProbe()
	persist := false
	c.mu.Lock()
	if st := c.sessions[id]; st != nil && attempt.token != 0 && st.attemptToken == attempt.token {
		st.attemptToken = 0
		if staleOwner {
			st.attempted = attempt.previousAttempted
			st.lastAttempt = attempt.previousAt
			st.warmAttempt = attempt.previousWarm
		} else if permanent && (st.lastRowTime.IsZero() || !st.lastRowTime.After(rowUpdatedAt)) {
			st.attempted = false
			st.lastAttempt = now
			st.failures = 0
			st.uncompactable = true
			st.uncompactableRowAt = rowUpdatedAt
			persist = true
		} else if quota || probe {
			// The account cooldown owns this retry. The ordinary session delay
			// could otherwise grow past the two-hour quota ceiling.
			st.attempted = false
			st.lastAttempt = time.Time{}
			st.failures = 0
		} else {
			st.attempted = false
			st.lastAttempt = now
			st.failures++
		}
		st.gen++
	}
	c.mu.Unlock()
	if persist && id != "" {
		host.UpdatePersistedMarkers(id, IdleMarkerUpdate{
			setUncompactable:   true,
			uncompactableRowAt: rowUpdatedAt,
		})
	}
}

// A rejected send and a later settlement must drive the same retry policy.
func (c *IdleCompactor) completeAttempt(host IdleCompactHost, h IdleHost, id string, rowUpdatedAt time.Time, attempt IdleAttempt, err error, trigger string) {
	if err == nil {
		c.recordSuccess(host, h, id, attempt, rowUpdatedAt)
		return
	}
	permanent := UnreadableError(err)
	c.recordFailure(host, h, id, c.Now(), attempt, permanent, QuotaFailure(err), rowUpdatedAt)
	if permanent {
		host.Logf("agy %s: %s auto-compact skipped until activity (unreadable session): %v", id, trigger, err)
	} else {
		host.Logf("agy %s: %s auto-compact failed: %v", id, trigger, err)
	}
}

// Ready returns a zero threshold when no automatic compaction may start.
func (c *IdleCompactor) Ready(host IdleCompactHost, h IdleHost, row proto.Session, policy IdleThresholds, now time.Time, proactive bool) IdleMatch {
	tokens := int(row.ContextTokens)
	age := now.Sub(row.UpdatedAt)
	// A proactive check runs at a turn's end or on the reaper's sweep; one before an input only near the hard limit.
	warm := policy.assistant && WarmDue(policy.warmTokens, tokens, host.HardLimit(row), row.UpdatedAt, now, proactive)
	if !policy.thresholds.Enabled || (!warm && tokens < policy.thresholds.ContextTokens) {
		return IdleMatch{}
	}
	// Main/leads-only: proactive long-idle backstop skips one-off Assistant chats; warm and pre-input stay.
	if policy.skipIdleBackstop && proactive && !warm {
		return IdleMatch{}
	}
	maxAge := maxIdleAge(policy.thresholds.IdleMinutes)
	// Skip dormant sessions (or rows with unknown last activity) before running disk I/O in
	// SessionSafe on every periodic sweep. Pre-input compaction (proactive == false)
	// still runs when the session is explicitly woken by a new message.
	if proactive && !warm && (row.UpdatedAt.IsZero() || age > maxAge) {
		return IdleMatch{}
	}
	if h == nil || !h.Ready() || h.Closed() || h.Agent() != agyIdleAgentName {
		return IdleMatch{}
	}
	if !ownsSession(host, row.SessionID, h) {
		return IdleMatch{}
	}
	scope := host.QuotaScope(h, row)
	ready, retry := quotaReady(host, scope, row, now)
	if !ready {
		return IdleMatch{}
	}
	safe := c.SessionSafe(host, h, row, true)
	if h.Closed() || !ownsSession(host, row.SessionID, h) {
		return IdleMatch{}
	}
	idleSince, _ := c.updateState(host, h, row, safe, policy, now)
	if !safe || idleSince.IsZero() {
		return IdleMatch{}
	}
	match := IdleMatch{idleFor: now.Sub(idleSince)}
	minIdle := time.Duration(policy.thresholds.IdleMinutes) * time.Minute
	idleEligible := tokens >= policy.thresholds.ContextTokens && (match.idleFor >= minIdle || retry)
	if idleEligible && proactive && (row.UpdatedAt.IsZero() || age < 0 || age > maxAge || match.idleFor > maxAge) {
		idleEligible = false
	}
	switch {
	case idleEligible:
		match.threshold = policy.thresholds.ContextTokens
	case warm:
		match.threshold, match.warm = policy.warmTokens, true
	default:
		return match
	}
	c.mu.Lock()
	st := c.sessions[row.SessionID]
	latched := st != nil && st.attempted
	uncompactable := st != nil && st.uncompactable
	cooling := st != nil && !st.lastAttempt.IsZero() && now.Sub(st.lastAttempt) < RetryDelay(st.failures)
	c.mu.Unlock()
	if latched || uncompactable || cooling {
		return IdleMatch{idleFor: match.idleFor}
	}
	match.scope = scope
	return match
}

// ObserveSessions records every listed row's state, starts turn-end warm
// compactions, and prunes stale entries previously owned by h.
func (c *IdleCompactor) ObserveSessions(host IdleCompactHost, h IdleHost, list []proto.Session) {
	if h == nil || h.Closed() || h.Agent() != agyIdleAgentName {
		return
	}
	now := c.Now()
	policy := host.Policy()
	seen := make(map[string]bool, len(list))
	var ended []string
	for _, row := range list {
		if row.SessionID == "" {
			continue
		}
		// Multiple AGY companions can be connected on one node (e.g. CLI + Desktop); only the current
		// owner of a session updates its idle compaction state so a non-owner cannot reset latch/cooldown.
		if !ownsSession(host, row.SessionID, h) {
			continue
		}
		seen[row.SessionID] = true
		thresholds := c.Limits(host, policy, row.SessionID, false)
		safe := c.SessionSafe(host, h, row, false)
		// Re-check ownership after SessionSafe (which performs agyOpenIn disk I/O) so an older
		// companion returning late cannot overwrite a newer owner's st.host or reset its latch/cooldown.
		if h.Closed() {
			return
		}
		if !ownsSession(host, row.SessionID, h) {
			delete(seen, row.SessionID)
			continue
		}
		// A turn that ended at or above the soft window compacts now, not before the next input (#35565).
		if _, settled := c.updateState(host, h, row, safe, thresholds, now); settled && thresholds.thresholds.Enabled && thresholds.assistant &&
			WarmDue(thresholds.warmTokens, int(row.ContextTokens), 0, row.UpdatedAt, now, true) {
			ended = append(ended, row.SessionID)
		}
	}
	c.compactAtTurnEnd(context.Background(), host, h, ended)
	c.pruneForHost(host, h, seen)
}

// Sweep proactively compacts Persona-managed Antigravity sessions whose context
// and safe-idle duration have both crossed their thresholds.
func (c *IdleCompactor) Sweep(ctx context.Context, host IdleCompactHost, now time.Time) {
	if host.ReloadPreparing() {
		return
	}
	snaps, available := host.RuntimeSnapshots()
	if !available {
		return
	}
	quotaFlush(host)
	c.PruneStates(host, snaps)
	policy := host.Policy()
	if !policy.Enabled {
		return
	}
	for _, snap := range snaps {
		limits := c.Limits(host, policy, snap.session.SessionID, false)
		if match := c.Ready(host, snap.host, snap.session, limits, now, true); match.threshold == 0 {
			continue
		}
		if !c.TryAcquireSlot() {
			break
		}
		go c.RunCompaction(ctx, host, snap.host, snap.session.SessionID, host.TryTakeWrite)
	}
}

// RunCompaction runs with a pre-acquired idle slot, which it hands off to the
// background settlement goroutine once compaction starts, under the session's
// write lock as take provides it: the sweep's TryTakeWrite, or the turn end's
// TakeIdleWrite.
func (c *IdleCompactor) RunCompaction(ctx context.Context, host IdleCompactHost, h IdleHost, id string, take func(string) (func(), bool)) {
	handOffSlot := false
	defer func() {
		if !handOffSlot {
			c.ReleaseSlot()
		}
	}()
	unlock, ok := take(id)
	if !ok {
		return
	}
	defer unlock()
	if ctx.Err() != nil {
		return
	}
	if h == nil || h.Closed() || !ownsSession(host, id, h) {
		return
	}
	row, ok := h.Row(id)
	if !ok {
		return
	}
	now := c.Now()
	limits := c.Limits(host, host.Policy(), id, false)
	match := c.Ready(host, h, row, limits, now, true)
	if match.threshold == 0 {
		return
	}
	attempt, ok := c.beginAttempt(host, h, id, now, match)
	if !ok {
		return
	}
	rowUpdatedAt := row.UpdatedAt
	compaction, err := host.StartCompaction(ctx, h, id, limits.assistant, true, false)
	if err != nil {
		c.completeAttempt(host, h, id, rowUpdatedAt, attempt, err, "idle")
		return
	}
	host.Logf("agy %s: idle %s with %d tokens (>= %d), auto-compacting warm=%t warm_window_expired=%t",
		id, match.idleFor.Round(time.Second), row.ContextTokens, match.threshold, match.warm,
		!match.warm && now.Sub(row.UpdatedAt) > WarmCompactMaxAge)
	handOffSlot = true
	go func() {
		defer c.ReleaseSlot()
		<-compaction.Done()
		c.completeAttempt(host, h, id, rowUpdatedAt, attempt, compaction.Result(), "idle")
	}()
}

// compactAtTurnEnd starts the silent compaction of the Assistant conversations
// whose turn just ended at or above their soft window.
func (c *IdleCompactor) compactAtTurnEnd(ctx context.Context, host IdleCompactHost, h IdleHost, ids []string) {
	for _, id := range ids {
		if !c.TryAcquireSlot() {
			return // the reaper's sweep tries again while the turn is recent
		}
		go c.RunCompaction(ctx, host, h, id, host.TakeIdleWrite)
	}
}

// AwaitSilentCompaction waits for the checkpoint or end of an automatic silent
// compaction in flight, for example one the idle sweep started right before
// this input. A warm compaction started at a turn's end does not hold input
// unless the context is close to the hard limit.
func (c *IdleCompactor) awaitSilentCompaction(ctx context.Context, host IdleCompactHost, h IdleHost, id string) error {
	active := host.ActiveCompaction(id)
	if active == nil || !active.Silent() {
		return nil
	}
	c.mu.Lock()
	st := c.sessions[id]
	warm := st != nil && st.attemptToken != 0 && st.warmAttempt
	c.mu.Unlock()
	if h != nil {
		if row, _ := h.Row(id); warm && !preInputDue(int(row.ContextTokens), host.HardLimit(row)) {
			return nil
		}
	}
	select {
	case <-active.Checkpoint():
	case <-active.Done():
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// CompactBeforeInput ensures a safe-idle Antigravity session over its idle
// thresholds—or an Assistant conversation at its warm compaction window and
// close to its model's hard limit—is compacted before delivering new input.
// Failures are logged and never block delivering the caller's message.
func (c *IdleCompactor) CompactBeforeInput(ctx context.Context, host IdleCompactHost, h IdleHost, id, text string, images []proto.Image, isAssistant, lockHeld bool) error {
	if h == nil || h.Agent() != agyIdleAgentName || id == "" || (strings.TrimSpace(text) == "" && len(images) == 0) || skipPreInputCommand(text, len(images)) {
		return nil
	}
	if err := c.awaitSilentCompaction(ctx, host, h, id); err != nil {
		return err
	}
	if !lockHeld {
		unlock := host.TakeWrite(id)
		defer unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := c.awaitSilentCompaction(ctx, host, h, id); err != nil {
			return err
		}
	}
	if err := host.RevokedGuestError(id); err != nil {
		return err
	}
	if host.IsGuestSession(id, "") {
		return nil
	}
	row, ok := h.Row(id)
	if !ok {
		return nil
	}
	limits := c.Limits(host, host.Policy(), id, isAssistant)
	_, err := c.compactInput(ctx, host, h, row, limits, nil)
	if err != nil {
		if host.RevokedGuestError(id) != nil {
			return err
		}
	}
	return ctx.Err()
}

// EligibleExplicitCompact reports whether row on h may run an explicit
// require_idle_compact pre-input compaction.
func (c *IdleCompactor) EligibleExplicitCompact(host IdleCompactHost, h IdleHost, row proto.Session) bool {
	id := row.SessionID
	return h != nil && row.Capabilities != nil && row.Capabilities.IdleCompactIfFull && row.Capabilities.Send &&
		h.LocalCompaction() && row.PaneID == "" &&
		!row.Assistant && !host.IsAssistant(id) && !row.Compaction.Running() && c.SessionSafe(host, h, row, true)
}

// CompactIdleTask runs inside the delivery receipt and input lock. It owns
// only the maintenance prompt. The original send still owns the user's input.
func (c *IdleCompactor) CompactIdleTask(ctx context.Context, host IdleCompactHost, h IdleHost, id string, gen, closeGen uint64) (string, error) {
	if h == nil {
		return "", host.CompactFailed(ctx, "a running, idle local task is required")
	}
	row, ok := h.Row(id)
	live := func() bool {
		return ctx.Err() == nil && h.CloseGenOf(id) == closeGen && ownsSession(host, id, h) && host.OwnsLiveAtGen(h, id, gen)
	}
	if !ok || !live() || !c.EligibleExplicitCompact(host, h, row) {
		return "", host.CompactFailed(ctx, "a running, idle local task is required")
	}
	if !preInputDue(int(row.ContextTokens), host.HardLimit(row)) {
		return "", nil
	}

	// Explicit input replaces the automatic time and size thresholds only.
	var limits IdleThresholds
	limits.thresholds.Enabled, limits.thresholds.ContextTokens = true, int(row.ContextTokens)
	return c.compactInput(ctx, host, h, row, limits, live)
}

// compactInput is the pre-input compaction admission and wait. The automatic
// path admits input at a checkpoint. Explicit sends verify ownership again
// after quota admission and wait for the matching final result.
func (c *IdleCompactor) compactInput(ctx context.Context, host IdleCompactHost, h IdleHost, row proto.Session, limits IdleThresholds, live func() bool) (string, error) {
	id, now := row.SessionID, c.Now()
	match := c.Ready(host, h, row, limits, now, false)
	match.explicit = live != nil
	if match.threshold == 0 || !c.TryAcquireSlot() {
		if match.explicit {
			return "", host.CompactFailed(ctx, "the account or session is cooling down, already compacted or busy")
		}
		return "", nil
	}
	attempt, ok := c.beginAttempt(host, h, id, now, match)
	if !ok {
		c.ReleaseSlot()
		if match.explicit {
			return "", host.CompactFailed(ctx, "compaction quota is unavailable")
		}
		return "", nil
	}
	finish := func(err error) error {
		defer c.ReleaseSlot()
		c.completeAttempt(host, h, id, row.UpdatedAt, attempt, err, "pre-input")
		return err
	}
	if match.explicit {
		current, ok := h.Row(id)
		if !ok || !live() || !c.EligibleExplicitCompact(host, h, current) || current.Rev != row.Rev {
			return "", finish(host.CompactFailed(ctx, "the session changed during admission"))
		}
	}
	compaction, err := host.StartCompaction(ctx, h, id, limits.assistant, true, match.explicit)
	if err != nil {
		_ = finish(err)
	} else {
		checkpoint := compaction.Checkpoint()
		if match.explicit {
			checkpoint = nil
		}
		host.Logf("agy %s: pre-input compaction with %d tokens (explicit=%t, warm=%t)", id, row.ContextTokens, match.explicit, match.warm)
		err = waitInput(ctx, compaction.Done(), checkpoint, func() error { return finish(compaction.Result()) })
	}
	if !match.explicit {
		return "", err
	}
	if err != nil {
		return "", host.CompactFailed(ctx, err.Error())
	}
	if !live() || host.HasActiveInteraction(id) {
		return "", host.CompactFailed(ctx, "the session changed during compaction")
	}
	return compaction.Generation(), nil
}

// waitInput keeps the slot until the prompt is finished, even after the caller
// has left. Only ordinary idle maintenance admits input at a checkpoint.
func waitInput(ctx context.Context, done, checkpoint <-chan struct{}, finish func() error) error {
	select {
	case <-done:
		return finish()
	case <-checkpoint:
	case <-ctx.Done():
	}
	go func() {
		<-done
		_ = finish()
	}()
	return ctx.Err()
}

func (c *IdleCompactor) deleteCandidates(drop []idlePruneCandidate) {
	if len(drop) == 0 {
		return
	}
	c.mu.Lock()
	for _, cand := range drop {
		cur, ok := c.sessions[cand.id]
		if !ok || cur != cand.state {
			continue
		}
		if cur != nil && cur.gen != cand.gen {
			continue
		}
		delete(c.sessions, cand.id)
	}
	c.mu.Unlock()
}

// pruneForHost drops state for sessions a listed scan no longer owns on h,
// after confirming off-lock that no other companion owns them and no
// reconnecting companion for the same runtime id is still awaiting its initial
// list.
func (c *IdleCompactor) pruneForHost(host IdleCompactHost, h IdleHost, seen map[string]bool) {
	var stale []idlePruneCandidate
	c.mu.Lock()
	for id, st := range c.sessions {
		if seen[id] {
			continue
		}
		if st == nil {
			stale = append(stale, idlePruneCandidate{id: id})
		} else if st.host == nil || st.host == h {
			stale = append(stale, idlePruneCandidate{id: id, host: st.host, state: st, gen: st.gen})
		}
	}
	c.mu.Unlock()
	if len(stale) == 0 {
		return
	}
	var drop []idlePruneCandidate
	for _, cand := range stale {
		if hasOwner(host, cand.id) {
			continue
		}
		if cand.host != nil && host.HasUnlistedRuntime(cand.host) {
			continue
		}
		drop = append(drop, cand)
	}
	c.deleteCandidates(drop)
}

// PruneStates adopts a newer companion's host for live sessions and drops state
// absent from every snapshot once off-lock ownership and host liveness checks
// confirm the entry is stale. Pointer identity and generation fencing prevent
// stale unlock/relock commits from clobbering concurrent mutations or ABA
// replacements.
func (c *IdleCompactor) PruneStates(host IdleCompactHost, snaps []IdleRuntimeSnapshot) {
	live := make(map[string]bool, len(snaps))
	for _, snap := range snaps {
		live[snap.session.SessionID] = true
	}
	var adopt []idleAdopt
	var check []idlePruneCandidate
	c.mu.Lock()
	for _, snap := range snaps {
		if snap.host == nil {
			continue
		}
		if st := c.sessions[snap.session.SessionID]; st != nil && st.host != snap.host {
			adopt = append(adopt, idleAdopt{
				id: snap.session.SessionID, newHost: snap.host, state: st, gen: st.gen,
			})
		}
	}
	for id, st := range c.sessions {
		if live[id] {
			continue
		}
		if st == nil {
			check = append(check, idlePruneCandidate{id: id})
		} else {
			check = append(check, idlePruneCandidate{id: id, host: st.host, state: st, gen: st.gen})
		}
	}
	c.mu.Unlock()

	if len(adopt) > 0 {
		var verified []idleAdopt
		for _, a := range adopt {
			if !a.newHost.Closed() && ownsSession(host, a.id, a.newHost) {
				verified = append(verified, a)
			}
		}
		if len(verified) > 0 {
			c.mu.Lock()
			for _, a := range verified {
				if cur, ok := c.sessions[a.id]; ok && cur == a.state && cur.gen == a.gen {
					cur.host = a.newHost
					cur.gen++
				}
			}
			c.mu.Unlock()
		}
	}
	if len(check) == 0 {
		return
	}
	var drop []idlePruneCandidate
	for _, cand := range check {
		if hasOwner(host, cand.id) {
			continue
		}
		if cand.host != nil {
			if !cand.host.Closed() {
				if _, ok := cand.host.Row(cand.id); ok {
					continue
				}
			}
			if host.HasUnlistedRuntime(cand.host) {
				continue
			}
		}
		drop = append(drop, cand)
	}
	c.deleteCandidates(drop)
}
