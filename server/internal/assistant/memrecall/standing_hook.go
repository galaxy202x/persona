package memrecall

import (
	"context"
	"sync"
)

type standingHookKey struct{}

type standingHook struct {
	mu          sync.Mutex
	section     string
	scope       string
	confirmed   bool
	recorded    bool
	cacheSeen   bool
	cacheHealth bool
}

// WithStandingTracker attaches a per-read standing-section tracker to ctx so
// BatchCache.Cached and standing memory assembly can report the rendered standing
// section, its canonical visibility scope key, and whether an empty result was
// confirmed by a healthy read.
func WithStandingTracker(ctx context.Context) context.Context {
	return context.WithValue(ctx, standingHookKey{}, &standingHook{})
}

func standingHookOf(ctx context.Context) *standingHook {
	if ctx == nil {
		return nil
	}
	h, _ := ctx.Value(standingHookKey{}).(*standingHook)
	return h
}

func recordCacheHealth(ctx context.Context, healthy bool) {
	if h := standingHookOf(ctx); h != nil {
		h.mu.Lock()
		h.cacheSeen = true
		h.cacheHealth = healthy
		h.mu.Unlock()
	}
}

// ReportStanding records an explicit standing section outcome (such as caller-denied empty)
// on ctx and returns section unchanged.
func ReportStanding(ctx context.Context, section string, confirmedEmpty bool) string {
	return ReportStandingScoped(ctx, section, "", confirmedEmpty)
}

// ReportStandingScoped records an explicit standing section outcome together with its
// visibility scope key on ctx and returns section unchanged.
func ReportStandingScoped(ctx context.Context, section, scope string, confirmedEmpty bool) string {
	if h := standingHookOf(ctx); h != nil {
		h.mu.Lock()
		h.section = section
		h.scope = scope
		h.confirmed = section == "" && confirmedEmpty
		h.recorded = true
		h.mu.Unlock()
	}
	return section
}

// ReportStandingFromCache records section and visibility scope key on ctx and returns section
// unchanged. When section is empty, confirmedEmpty is true only if noExtension is true, or
// BatchCache reported a healthy (!failed) read, or no BatchCache was involved.
func ReportStandingFromCache(ctx context.Context, section, scope string, noExtension bool) string {
	if h := standingHookOf(ctx); h != nil {
		h.mu.Lock()
		confirmed := false
		if section == "" {
			confirmed = noExtension || !h.cacheSeen || h.cacheHealth
		}
		h.section = section
		h.scope = scope
		h.confirmed = confirmed
		h.recorded = true
		h.mu.Unlock()
	}
	return section
}

// ReadStandingOutcome returns the standing section, visibility scope key, and confirmedEmpty
// state recorded on ctx.
func ReadStandingOutcome(ctx context.Context) (section, scope string, confirmedEmpty, recorded bool) {
	if h := standingHookOf(ctx); h != nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.section, h.scope, h.confirmed, h.recorded
	}
	return "", "", false, false
}

// ResolveStanding runs render with a fresh standing tracker on ctx and returns the
// live-filtered standing section, its visibility scope key, and whether an empty result
// was confirmed healthy/denied.
func ResolveStanding(ctx context.Context, render func(context.Context) string) (section, scope string, confirmedEmpty bool) {
	tracked := WithStandingTracker(ctx)
	section = render(tracked)
	sec, sc, confirmed, recorded := ReadStandingOutcome(tracked)
	if recorded {
		return sec, sc, confirmed
	}
	return section, "", section == ""
}
