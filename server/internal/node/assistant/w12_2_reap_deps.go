package assistant

import (
	"context"
	"time"
)

// SessionState is the portable projection of the root sessionState fields the
// reap/compact flow reads. Raw carries the full root value for operations
// (evidence capture) that must receive it unchanged; it is an unexported any so
// no root type is named here.
type SessionState struct {
	found          bool
	segmentRetired bool
	isMain         bool
	isLeader       bool
	taskID         string
	profileKnown   bool
	discussion     bool
	raw            any
}

// NewSessionState builds a session-state projection.
func NewSessionState(found, segmentRetired, isMain, isLeader bool, taskID string, profileKnown, discussion bool, raw any) SessionState {
	return SessionState{
		found:          found,
		segmentRetired: segmentRetired,
		isMain:         isMain,
		isLeader:       isLeader,
		taskID:         taskID,
		profileKnown:   profileKnown,
		discussion:     discussion,
		raw:            raw,
	}
}

func (s SessionState) Found() bool          { return s.found }
func (s SessionState) SegmentRetired() bool { return s.segmentRetired }
func (s SessionState) IsMain() bool         { return s.isMain }
func (s SessionState) IsLeader() bool       { return s.isLeader }
func (s SessionState) TaskID() string       { return s.taskID }
func (s SessionState) ProfileKnown() bool   { return s.profileKnown }
func (s SessionState) Discussion() bool     { return s.discussion }

// Raw returns the original root sessionState value (nil when absent).
func (s SessionState) Raw() any { return s.raw }

// ReapDeps lists the node operations the idle sweep, compact-before-release
// and reap loop use. It embeds CacheWarmDeps because compacting and the loop
// recycle/f forget cache-warm proxies.
type ReapDeps interface {
	CacheWarmDeps

	// Process directory (n.mu held for the active/spare accessors).
	ActiveIDs() []string
	ActiveProcesses() map[string]Proc
	ProcessCount() int
	TakeSpareLocked() Proc
	TakeStaleSpare(now time.Time) Proc

	KeeperPresent() bool
	HandOverAssistants()
	CloseCacheWarmPool()
	StopAtConnectionEnd(ids []string, spare Proc)

	Dir() string
	SweepCompactions()
	SweepAgyIdleCompactions(ctx context.Context, now time.Time)
	AgyNow() time.Time

	Releases(ids []string) map[string]ReleaseWindow
	RunningSubagentSet(ids []string) map[string]bool
	ReloadPreparing() bool
	RecoveryLookup(id string) bool
	HookFlightActive(id string) bool
	CompactTimeout() time.Duration

	LifeTryTake(id string) (func(), bool)

	StateGet(id string) SessionState
	AgyMainLeadsOnly() bool
	CaptureCompactEvidence(ctx context.Context, id string, st SessionState) bool
	MarkCompactionStarted(id string, startedAt time.Time)
	AssistantCompactCommand(id string) string
	BeginAutomaticCompact(id string)
	NotifySessions()
	CompactionEnded(id, failure string)
	StopAssistant(id string)

	CancelAssistantRecovery(id string)
	ClearTasks(id string)
	TakeAssistantLocked(id string) Proc
	RetireAuthority(ok bool, p Proc, keepRecovery bool)
	LoggerPrintf(format string, args ...any)

	IdleCompactDefault() int
	InputKeep() time.Duration
	IdleTimeout() time.Duration
	TaskMaxIdle() time.Duration
}
