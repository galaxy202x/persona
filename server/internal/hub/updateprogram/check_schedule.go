package updateprogram

import (
	"context"
	"time"
)

// ValidCheckInterval reports whether minutes is an accepted background-check cadence.
func ValidCheckInterval(minutes int) bool {
	return minutes >= MinCheckIntervalMinutes && minutes <= MaxCheckIntervalMinutes
}

// EffectiveCheckIntervalMinutes is the persisted cadence, or the default for an unset/invalid stored value.
func EffectiveCheckIntervalMinutes(minutes int) int {
	if !ValidCheckInterval(minutes) {
		return DefaultCheckIntervalMinutes
	}
	return minutes
}

// CheckInterval converts the persisted cadence to a duration.
func CheckInterval(minutes int) time.Duration {
	return time.Duration(EffectiveCheckIntervalMinutes(minutes)) * time.Minute
}

// NextCheckDelay applies a cadence change to the running timer. reset is false while the first startup check is still
// pending: with no lastCheck anchor, that one-minute wait is left alone. Otherwise the next check is due interval
// after lastCheck; a non-positive delay means immediately.
func NextCheckDelay(interval time.Duration, lastCheck time.Time, firstCheck bool, now time.Time) (delay time.Duration, reset bool) {
	if firstCheck && lastCheck.IsZero() {
		return 0, false
	}
	if interval < 0 {
		interval = 0
	}
	if lastCheck.IsZero() || now.Before(lastCheck) {
		return interval, true
	}
	if delay = interval - now.Sub(lastCheck); delay < 0 {
		delay = 0
	}
	return delay, true
}

// ResetTimer moves a timer to wait without racing a value that fired concurrently.
func ResetTimer(timer *time.Timer, wait time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(wait)
}

// CheckTimer owns the background loop's timer. Only the loop goroutine calls Wait.
type CheckTimer struct {
	timer *time.Timer
	fired bool
	first bool
}

// NewCheckTimer starts before the first check, whose delay is firstWait. Later waits use the configured interval.
func NewCheckTimer() *CheckTimer { return &CheckTimer{first: true} }

// Wait blocks until the next scheduled check or a settings wake. It returns false when ctx ends. state reads the
// current interval and lastCheck under the updater's lock. A nil wake channel disables rescheduling signals.
func (t *CheckTimer) Wait(ctx context.Context, wake <-chan struct{}, firstWait time.Duration, state func() (time.Duration, time.Time)) bool {
	if t.timer == nil {
		t.timer = time.NewTimer(firstWait)
	} else if t.fired {
		interval, _ := state()
		ResetTimer(t.timer, interval)
		t.fired = false
	}
	for {
		select {
		case <-ctx.Done():
			t.timer.Stop()
			return false
		case <-t.timer.C:
			t.fired = true
			t.first = false
			return true
		case <-wake:
			interval, lastCheck := state()
			if delay, reset := NextCheckDelay(interval, lastCheck, t.first, time.Now()); reset {
				ResetTimer(t.timer, delay)
			}
		}
	}
}
