package claude

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestC1PluginAskTimingTransitions(t *testing.T) {
	now := time.Unix(1000, 0)
	t.Run("begin", func(t *testing.T) {
		if !PluginAskBeginAllowed(false, "", "rev", now.Add(-time.Hour), now) {
			t.Fatal("idle pane should begin")
		}
		if PluginAskBeginAllowed(true, "rev", "rev", now, now) {
			t.Fatal("busy pane must not begin")
		}
		if PluginAskBeginAllowed(false, "rev", "rev", now.Add(-time.Second), now) {
			t.Fatal("same rev inside Again must not begin")
		}
		if !PluginAskBeginAllowed(false, "rev", "rev", now.Add(-PluginAskAgain-time.Second), now) {
			t.Fatal("same rev after Again must begin")
		}
		if !PluginAskBeginAllowed(false, "old", "new", now, now) {
			t.Fatal("a new rev must begin regardless of age")
		}
		if !PluginAskBeginAllowed(false, "rev", "rev", now.Add(time.Minute), now) {
			t.Fatal("backward clock jump must not suppress same rev begin")
		}
	})
	t.Run("end changed", func(t *testing.T) {
		if !PluginAskEndChanged("r", "w", "r2", "w2") {
			t.Fatal("both changed should report changed")
		}
		if PluginAskEndChanged("r", "w", "r", "w") {
			t.Fatal("identical should not report changed")
		}
	})
	t.Run("due", func(t *testing.T) {
		every := 5 * time.Second
		if PluginAskDueAllowed(true, now, now, every) {
			t.Fatal("looking pane must not be due")
		}
		if PluginAskDueAllowed(false, now.Add(-time.Second), now, every) {
			t.Fatal("too recent must not be due")
		}
		if !PluginAskDueAllowed(false, now.Add(-every), now, every) {
			t.Fatal("at exactly every must be due")
		}
		if !PluginAskDueAllowed(false, now.Add(time.Minute), now, every) {
			t.Fatal("backward clock jump must allow due check")
		}
	})
	t.Run("evict", func(t *testing.T) {
		if PluginAskPaneEvictable(true, false, now.Add(-time.Hour), now) {
			t.Fatal("busy pane must not evict")
		}
		if PluginAskPaneEvictable(false, true, now.Add(-time.Hour), now) {
			t.Fatal("looking pane must not evict")
		}
		if PluginAskPaneEvictable(false, false, now.Add(-PluginAskForget), now) {
			t.Fatal("at exactly Forget is not older than Forget")
		}
		if !PluginAskPaneEvictable(false, false, now.Add(-PluginAskForget-time.Second), now) {
			t.Fatal("stale idle pane should evict")
		}
		if !PluginAskPaneEvictable(false, false, now.Add(time.Minute), now) {
			t.Fatal("backward clock jump must allow idle pane eviction")
		}
		if PluginAskPaneEvictable(true, false, now.Add(time.Minute), now) {
			t.Fatal("busy pane must not evict on backward clock jump")
		}
		if PluginAskPaneEvictable(false, true, now.Add(time.Minute), now) {
			t.Fatal("looking pane must not evict on backward clock jump")
		}
	})
}

func TestRapidPluginAskPaneEvictableClock(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	rapid.Check(t, func(rt *rapid.T) {
		busy := rapid.Bool().Draw(rt, "busy")
		looking := rapid.Bool().Draw(rt, "looking")
		// Draw elapsed around backward (<0), within [0, PluginAskForget], and past (> PluginAskForget).
		elapsedSec := rapid.Int64Range(-3600, int64(PluginAskForget/time.Second)+3600).Draw(rt, "elapsedSec")
		elapsed := time.Duration(elapsedSec) * time.Second
		touched := now.Add(-elapsed)
		got := PluginAskPaneEvictable(busy, looking, touched, now)
		want := !busy && !looking && (elapsed < 0 || elapsed > PluginAskForget)
		if got != want {
			rt.Fatalf("PluginAskPaneEvictable(busy=%v, looking=%v, elapsed=%v) = %v, want %v", busy, looking, elapsed, got, want)
		}
	})
}
