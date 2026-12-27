package claude

import "time"

// The plugin-ask per-pane book stays in the node (white-box tests lock its
// fields and mutex). These are the pure transition decisions its methods make,
// so the timing rules have one tested home in the execution domain.

// PluginAskBeginAllowed is the pure begin transition: false while an answer is
// busy, or while the same revision was taken up within PluginAskAgain.
func PluginAskBeginAllowed(busy bool, currentRev, rev string, at, now time.Time) bool {
	if busy {
		return false
	}
	elapsed := now.Sub(at)
	return !(currentRev == rev && elapsed >= 0 && elapsed < PluginAskAgain)
}

// PluginAskEndChanged reports whether recording rev/why differs from the
// revision and reason the pane held before the answer ended.
func PluginAskEndChanged(currentRev, currentWhy, rev, why string) bool {
	return currentRev != rev || currentWhy != why
}

// PluginAskDueAllowed is the pure due transition: a lone screen read may start
// only when no read is looking and the previous one is at least `every` old.
func PluginAskDueAllowed(looking bool, looked, now time.Time, every time.Duration) bool {
	elapsed := now.Sub(looked)
	return !looking && (elapsed < 0 || elapsed >= every)
}

// PluginAskPaneEvictable reports whether an idle pane (not busy answering and
// not looking for a question) whose last touch is older than PluginAskForget
// (or in the future after a backward wall-clock step) may be evicted. The
// caller excludes the pane being touched this pass.
func PluginAskPaneEvictable(busy, looking bool, touched, now time.Time) bool {
	if busy || looking {
		return false
	}
	elapsed := now.Sub(touched)
	return elapsed < 0 || elapsed > PluginAskForget
}
