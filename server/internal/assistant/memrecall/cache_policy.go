package memrecall

import (
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols"
)

// cacheCommitGuardEnabled opts into rejecting reads whose generation or
// invalidation token changed before commit. Both gates are required; unset or
// non-"1" values preserve the original BatchCache behavior.
func cacheCommitGuardEnabled() bool {
	return memorycontrols.ParseLegacyEnv(os.Getenv).CacheGuard()
}

const (
	// CacheFresh is the fallback periodic refresh window for a healthy memory-extension
	// batch when no live memory.changed event arrives. Normal updates are event-driven.
	CacheFresh = 15 * time.Minute
	// CacheRetryBase is the initial retry interval after a failed memory-extension read.
	CacheRetryBase = 10 * time.Second
	// CacheRetryMax caps the exponential retry backoff (10s -> 20s -> 30s).
	CacheRetryMax = 30 * time.Second
	// CacheStaleMax is the longest a previous good batch is served stale while refresh
	// reads continue to fail on the same generation.
	CacheStaleMax = 15 * time.Minute
)

// Cache refresh trigger reasons attached to BatchCache reads for observability.
const (
	CacheRefreshCold              = "cold"
	CacheRefreshEvent             = "event"
	CacheRefreshGenerationChanged = "generation_changed"
	CacheRefreshFallbackTTL       = "fallback_ttl"
	CacheRefreshDayRollover       = "day_rollover"
	CacheRefreshRetry             = "retry"
)

// RetryBackoff returns the bounded exponential retry interval for consecutive failures:
// 1st failure -> 10s, 2nd -> 20s, 3rd and beyond -> 30s.
func RetryBackoff(failures int) time.Duration {
	switch {
	case failures <= 1:
		return CacheRetryBase
	case failures == 2:
		return 2 * CacheRetryBase
	default:
		return CacheRetryMax
	}
}

// CacheRefreshWindow returns the refresh interval for the current cache state:
// CacheFresh when healthy, or RetryBackoff(failures) after a failed read.
func CacheRefreshWindow(failed bool, failures int) time.Duration {
	if !failed {
		return CacheFresh
	}
	return RetryBackoff(failures)
}

// CacheShouldKeepStale reports whether a complete outage can reuse the previous non-empty batch,
// including across configuration generation changes until a new generation answers successfully
// or CacheStaleMax expires.
func CacheShouldKeepStale(sameGen, hasPrevBatch bool, staleSince, now time.Time) bool {
	_ = sameGen
	return hasPrevBatch && !staleSince.IsZero() && now.Sub(staleSince) <= CacheStaleMax
}

// CacheStaleExpired reports whether a retained batch during ongoing failures has exceeded
// CacheStaleMax since staleSince and must be cleared to avoid unbounded staleness.
func CacheStaleExpired(failed bool, staleSince, now time.Time) bool {
	return failed && !staleSince.IsZero() && now.Sub(staleSince) > CacheStaleMax
}

// CacheDayRolledOver reports whether now falls on a later calendar day than at in
// now's location, ensuring date-sensitive memory views refresh once across midnight.
func CacheDayRolledOver(at, now time.Time) bool {
	if at.IsZero() || now.IsZero() || !now.After(at) {
		return false
	}
	ay, am, ad := at.In(now.Location()).Date()
	ny, nm, nd := now.Date()
	return ay != ny || am != nm || ad != nd
}

// CacheRefreshReason returns why a BatchCache needs a refresh at now, or "" when the
// cached batch is still fresh and may be reused directly.
func CacheRefreshReason(at time.Time, sameGen, invFresh, failed bool, failures int, now time.Time) string {
	switch {
	case at.IsZero():
		return CacheRefreshCold
	case !sameGen:
		return CacheRefreshGenerationChanged
	case !invFresh:
		return CacheRefreshEvent
	case failed:
		if now.Sub(at) >= CacheRefreshWindow(true, failures) {
			return CacheRefreshRetry
		}
		return ""
	case CacheDayRolledOver(at, now):
		return CacheRefreshDayRollover
	case now.Sub(at) >= CacheRefreshWindow(false, failures):
		return CacheRefreshFallbackTTL
	default:
		return ""
	}
}
