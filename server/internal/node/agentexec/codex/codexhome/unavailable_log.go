package codexhome

import (
	"fmt"
	"sync"
	"time"
)

// UnavailableLogGate rate-limits unavailable-home diagnostic lines per Codex
// home and counts suppressed emissions in between.
type UnavailableLogGate struct {
	mu         sync.Mutex
	last       time.Time
	suppressed int
}

// Allow reports whether a diagnostic line may be emitted at now (spaced by at
// least window) and returns how many earlier lines were suppressed since the
// last emission. A nil gate always allows; a zero prior timestamp or backward
// clock step allows immediately instead of suppressing until the clock catches
// up.
func (g *UnavailableLogGate) Allow(now time.Time, window time.Duration) (ok bool, suppressed int) {
	if g == nil {
		return true, 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.last.IsZero() {
		if elapsed := now.Sub(g.last); elapsed >= 0 && elapsed < window {
			g.suppressed++
			return false, 0
		}
	}
	suppressed = g.suppressed
	g.last, g.suppressed = now, 0
	return true, suppressed
}

// UnavailableLogInfo carries the timing and count facts for the one diagnostic
// line the node emits when a bounded home index cannot verify a home. The node
// owns the cache locks and the snapshot/refresh lookups; this renders the exact
// stable line so the format and its millisecond math live in the node-free core.
type UnavailableLogInfo struct {
	home       string
	reason     string
	holder     string
	held       time.Duration
	rows       int
	suppressed int

	now            time.Time
	scanStarted    time.Time
	probeStarted   time.Time
	refreshStarted time.Time
}

// NewUnavailableLogInfo groups the facts for one unavailable-home line.
func NewUnavailableLogInfo(home, reason, holder string, held time.Duration, rows, suppressed int, now, scanStarted, probeStarted, refreshStarted time.Time) UnavailableLogInfo {
	return UnavailableLogInfo{
		home: home, reason: reason, holder: holder, held: held,
		rows: rows, suppressed: suppressed, now: now,
		scanStarted: scanStarted, probeStarted: probeStarted, refreshStarted: refreshStarted,
	}
}

// UnavailableLogLine renders the stable
// "codex home unavailable home=... reason=... ..." diagnostic. Zero run starts
// render a zero millisecond span.
func UnavailableLogLine(in UnavailableLogInfo) string {
	holder := in.holder
	if holder == "" {
		holder = "-"
	}
	return fmt.Sprintf(
		"codex home unavailable home=%q reason=%s snapshot_rows=%d scan_ms=%d probe_ms=%d refresh_ms=%d suppressed=%d holder=%s held_ms=%d",
		in.home, in.reason, in.rows,
		elapsedMS(in.now, in.scanStarted), elapsedMS(in.now, in.probeStarted), elapsedMS(in.now, in.refreshStarted),
		in.suppressed, holder, max(int64(0), in.held.Milliseconds()),
	)
}

func elapsedMS(now, started time.Time) int64 {
	if started.IsZero() {
		return 0
	}
	return max(int64(0), now.Sub(started).Milliseconds())
}
