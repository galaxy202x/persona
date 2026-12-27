package placement

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// ProbeTimeout bounds one pending-placement entry's read-only visibility,
	// recommendation and assignment probes. Each entry gets its own budget so a
	// slow entry cannot consume a shared batch deadline and starve the rest.
	ProbeTimeout = 30 * time.Second
	// WriteTimeout bounds a single diagnostic state write after the entry's
	// probes end. It is short on purpose: persistence must still land when the
	// probe deadline already fired.
	WriteTimeout = 10 * time.Second
	// FailWriteTimeout bounds the terminal queue-timeout failure chain, which
	// records the failed todo, plan, placement audit and receipt in sequence.
	FailWriteTimeout = 30 * time.Second
)

// ProbeContext returns an independent bounded context for one entry's probes.
// It is rooted at the sweep's long-lived context, not at a shared batch deadline,
// so an earlier entry's timeout never cancels a later entry.
func ProbeContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, ProbeTimeout)
}

// WriteContext detaches a state write from the probe context's deadline and
// cancellation and applies its own bounded timeout. A probe that ran out of
// time therefore cannot make the queue diagnostic or terminal failure write
// fail with DeadlineExceeded.
func WriteContext(parent context.Context) (context.Context, context.CancelFunc) {
	return writeContext(parent, WriteTimeout)
}

// FailWriteContext detaches the terminal failure chain from the probe context
// and gives it the longer FailWriteTimeout budget.
func FailWriteContext(parent context.Context) (context.Context, context.CancelFunc) {
	return writeContext(parent, FailWriteTimeout)
}

func writeContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), timeout)
}

// WithWriteContext runs write under a detached, bounded context and cancels it
// when write returns. It keeps each persistence call independent of the probe
// context that produced the state being recorded.
func WithWriteContext(parent context.Context, write func(context.Context)) {
	ctx, cancel := WriteContext(parent)
	defer cancel()
	write(ctx)
}

// WithFailWriteContext runs the terminal failure chain under the longer,
// detached failure write context.
func WithFailWriteContext(parent context.Context, write func(context.Context)) {
	ctx, cancel := FailWriteContext(parent)
	defer cancel()
	write(ctx)
}

// ClampWake folds a candidate next-wake delay into current: negative delays
// become zero and the earlier of the two wins. It keeps the batch sweep's wake
// bookkeeping in the placement component.
func ClampWake(current, candidate time.Duration) time.Duration {
	if current < 0 {
		current = 0
	}
	if candidate < 0 {
		candidate = 0
	}
	if candidate < current {
		return candidate
	}
	return current
}

type assignBudgetKey struct{}

type assignBudgetState struct {
	parent context.Context
	budget time.Duration
}

// AssignBudgetContext bounds one placement assignment's RPC probes while retaining the
// parent request context for the final CAS commit.
func AssignBudgetContext(ctx context.Context, budget time.Duration) (context.Context, context.CancelFunc, time.Duration) {
	if state, ok := ctx.Value(assignBudgetKey{}).(assignBudgetState); ok {
		return ctx, func() {}, state.budget
	}
	bounded, cancel := context.WithTimeout(ctx, budget)
	state := assignBudgetState{parent: ctx, budget: budget}
	return context.WithValue(bounded, assignBudgetKey{}, state), cancel, budget
}

// AssignRequestContext recovers the unbounded request context captured by AssignBudgetContext.
func AssignRequestContext(ctx context.Context) context.Context {
	if state, ok := ctx.Value(assignBudgetKey{}).(assignBudgetState); ok {
		return state.parent
	}
	return ctx
}

// ClampDeferTime normalizes a scheduler defer timestamp into [now+minWait, now+maxWait],
// defaulting to now+defaultWait when nextAt is zero.
func ClampDeferTime(now, nextAt time.Time, minWait, maxWait, defaultWait time.Duration) time.Time {
	if nextAt.IsZero() {
		return now.Add(defaultWait)
	}
	nextAt = nextAt.UTC()
	if minAt := now.Add(minWait); nextAt.Before(minAt) {
		return minAt
	}
	if maxAt := now.Add(maxWait); nextAt.After(maxAt) {
		return maxAt
	}
	return nextAt
}

// CloneConstraints returns a defensive copy of in so placement responses never alias live plan slices.
func CloneConstraints(in *assistantwire.PlacementConstraints) *assistantwire.PlacementConstraints {
	if in == nil {
		return nil
	}
	cp := *in
	cp.Capabilities = slices.Clone(cp.Capabilities)
	cp.CandidateMachines = slices.Clone(cp.CandidateMachines)
	cp.RequiredCLIs = slices.Clone(cp.RequiredCLIs)
	return &cp
}

// ResolvePendingBatchMetadata extracts normalized (version, batchID, batchSize, batchIdx, fallbackAt, lastReason)
// from an optional placement wait record.
func ResolvePendingBatchMetadata(planID string, nextAt time.Time, version int, batchID string, batchSize, batchIdx int, fallbackAt time.Time, lastReason string, hasWait bool) (int, string, int, int, time.Time, string) {
	if !hasWait {
		return 1, planID, 1, 0, nextAt, ""
	}
	if version <= 0 {
		version = 1
	}
	if batchID == "" {
		batchID = planID
	}
	if batchSize <= 0 {
		batchSize = 1
	}
	if fallbackAt.IsZero() {
		fallbackAt = nextAt
	}
	return version, batchID, batchSize, batchIdx, fallbackAt, lastReason
}
