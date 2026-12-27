package pushburst

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestBooksClampFutureEntriesOnBackwardClockStep(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	back := base.Add(-2 * time.Hour)

	t.Run("CooldownBook", func(t *testing.T) {
		var b CooldownBook
		key := KeylessKey("assistant", "m1", "s1", "title", "body")
		res, ok := b.Reserve(base, key)
		if !ok {
			t.Fatal("initial CooldownBook.Reserve refused")
		}
		b.Settle(res, true)
		// Immediately after rollback, cooldown still suppresses duplicate spam,
		// and clamps the future timestamp so recovery happens after KeylessCooldown (not 2h+10m).
		if _, ok := b.Reserve(back, key); ok {
			t.Fatal("CooldownBook.Reserve bypassed cooldown immediately on rollback")
		}
		if _, ok := b.Reserve(back.Add(KeylessCooldown), key); !ok {
			t.Fatal("CooldownBook.Reserve stayed frozen past KeylessCooldown after backward clock step")
		}
	})

	t.Run("TodoPushBook", func(t *testing.T) {
		var b TodoPushBook
		res, ok := b.Reserve(base, "todo:t1:need_approval")
		if !ok {
			t.Fatal("initial TodoPushBook.Reserve refused")
		}
		b.Settle(res, true)
		if _, ok := b.Reserve(back, "todo:t1:need_approval"); ok {
			t.Fatal("TodoPushBook.Reserve bypassed window immediately on rollback")
		}
		if _, ok := b.Reserve(back.Add(DefaultTodoPushWindow), "todo:t1:need_approval"); !ok {
			t.Fatal("TodoPushBook.Reserve stayed frozen past DefaultTodoPushWindow after backward clock step")
		}
	})

	t.Run("Limiter", func(t *testing.T) {
		l := NewLimiter(10*time.Minute, 1, 1, 1, 16)
		res, ok := l.Reserve(base, "mgr", "subj", "card-1", true, true)
		if !ok {
			t.Fatal("initial Limiter.Reserve refused")
		}
		l.Settle(res, true)
		if _, ok := l.Reserve(back, "mgr", "subj", "card-1", true, true); ok {
			t.Fatal("Limiter.Reserve bypassed burst cap immediately on rollback")
		}
		if _, ok := l.Reserve(back.Add(10*time.Minute), "mgr", "subj", "card-1", true, true); !ok {
			t.Fatal("Limiter.Reserve stayed frozen past window after backward clock step")
		}
	})

	t.Run("ReserveScreen_backward_clock_and_nil_limiter", func(t *testing.T) {
		ix := proto.Interaction{
			ID:        "scr_123",
			Kind:      proto.IxScreen,
			MachineID: "m1",
			SessionID: "s1",
		}
		// Nil Limiter must not panic.
		var nilLim *Limiter
		if _, ok := nilLim.ReserveScreen(base, "mgr", ix, "P1"); !ok {
			t.Fatal("nil Limiter.ReserveScreen returned false, want true")
		}

		var l Limiter
		res, ok := l.ReserveScreen(base, "mgr", ix, "P1")
		if !ok {
			t.Fatal("initial ReserveScreen refused")
		}
		res.Settle(true)
		if _, ok := l.ReserveScreen(back, "mgr", ix, "P1"); ok {
			t.Fatal("ReserveScreen bypassed cooldown immediately on rollback")
		}
		if _, ok := l.ReserveScreen(back.Add(DefaultWindow), "mgr", ix, "P1"); !ok {
			t.Fatal("ReserveScreen stayed frozen past DefaultWindow after backward clock step")
		}
	})
}

func TestClipTextBoundsAndNonPositiveLimit(t *testing.T) {
	if got := ClipText("abcdef", 0); got != "" {
		t.Fatalf("ClipText(0) = %q, want empty", got)
	}
	if got := ClipText("abcdef", -5); got != "" {
		t.Fatalf("ClipText(-5) = %q, want empty", got)
	}
	for _, limit := range []int{1, 2, 3, 4, 10, ErrorSummaryMax} {
		in := strings.Repeat("a", 200) + "中文测试🚀"
		got := ClipText(in, limit)
		if len(got) > limit {
			t.Fatalf("ClipText(limit=%d) len=%d > limit: %q", limit, len(got), got)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("ClipText(limit=%d) produced invalid UTF-8: %q", limit, got)
		}
	}
}

func TestClipTextRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.String().Draw(t, "s")
		limit := rapid.IntRange(-10, 128).Draw(t, "limit")
		got := ClipText(s, limit)
		if limit <= 0 {
			if got != "" {
				t.Fatalf("ClipText(%q, %d) = %q, want empty", s, limit, got)
			}
			return
		}
		if len(got) > limit {
			t.Fatalf("ClipText(%q, %d) len=%d > limit: %q", s, limit, len(got), got)
		}
		trimmed := strings.TrimSpace(s)
		if utf8.ValidString(trimmed) && !utf8.ValidString(got) {
			t.Fatalf("ClipText(%q, %d) produced invalid UTF-8: %q", s, limit, got)
		}
		if len(trimmed) <= limit {
			if got != trimmed {
				t.Fatalf("ClipText(%q, %d) = %q, want %q", s, limit, got, trimmed)
			}
		} else if limit > len("…") && !strings.HasSuffix(got, "…") {
			t.Fatalf("ClipText(%q, %d) truncated without ellipsis: %q", s, limit, got)
		}
	})
}

func TestBooksBackwardClockRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		steps := rapid.IntRange(1, 8).Draw(t, "steps")
		backSec := rapid.Int64Range(1, 86400).Draw(t, "backSec")

		var cd CooldownBook
		cdKey := KeylessKey("assistant", "m1", "s1", "title", "body")
		var td TodoPushBook
		tdKey := "todo:t1:need_approval"
		lim := NewLimiter(DefaultWindow, 1, 1, 1, 16)
		ix := proto.Interaction{ID: "scr_1", Kind: proto.IxScreen, MachineID: "m1", SessionID: "s1"}

		now := base
		for i := 0; i < steps; i++ {
			if res, ok := cd.Reserve(now, cdKey); !ok {
				t.Fatalf("step %d: CooldownBook.Reserve refused at %v", i, now)
			} else {
				cd.Settle(res, true)
			}
			if res, ok := td.Reserve(now, tdKey); !ok {
				t.Fatalf("step %d: TodoPushBook.Reserve refused at %v", i, now)
			} else {
				td.Settle(res, true)
			}
			if res, ok := lim.Reserve(now, "mgr", "subj", "card", true, true); !ok {
				t.Fatalf("step %d: Limiter.Reserve refused at %v", i, now)
			} else {
				lim.Settle(res, true)
			}
			if res, ok := lim.ReserveScreen(now, "mgr", ix, "P1"); !ok {
				t.Fatalf("step %d: ReserveScreen refused at %v", i, now)
			} else {
				res.Settle(true)
			}

			// Step clock backward by backSec: immediate duplicate must still be suppressed.
			rolled := now.Add(-time.Duration(backSec) * time.Second)
			if _, ok := cd.Reserve(rolled, cdKey); ok {
				t.Fatalf("step %d: CooldownBook bypassed immediately on rollback", i)
			}
			if _, ok := td.Reserve(rolled, tdKey); ok {
				t.Fatalf("step %d: TodoPushBook bypassed immediately on rollback", i)
			}
			if _, ok := lim.Reserve(rolled, "mgr", "subj", "card", true, true); ok {
				t.Fatalf("step %d: Limiter bypassed immediately on rollback", i)
			}
			if _, ok := lim.ReserveScreen(rolled, "mgr", ix, "P1"); ok {
				t.Fatalf("step %d: ReserveScreen bypassed immediately on rollback", i)
			}

			// Advance by the maximum window from rolled: all books must recover (not remain frozen for backSec+window).
			maxWin := max(KeylessCooldown, max(DefaultTodoPushWindow, DefaultWindow))
			now = rolled.Add(maxWin)
		}
	})
}
