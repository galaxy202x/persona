package screencard

import (
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// justAnswered runs the locked hold check as a test would call the owner: one
// critical section, like ScreenCardGate uses internally.
func justAnswered(b *Book, id string, now time.Time) (bool, time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.justAnsweredLocked(id, now)
}

func TestBookAnswerHoldLifecycle(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	created := now.Add(-time.Second)
	var b Book

	// An unknown card is not held.
	if hold, _ := justAnswered(&b, "scr_x", now); hold {
		t.Fatal("unknown answer held")
	}

	b.MarkAnswered("scr_x", "mac", "s1", nil, created)

	// The first repeat is held and marks the dialog for a later look.
	if hold, _ := justAnswered(&b, "scr_x", now); !hold {
		t.Fatal("first repeat not held")
	}
	if !b.answered["scr_x"].retry {
		t.Fatal("first repeat did not record the retry")
	}
	if hold, _ := justAnswered(&b, "scr_x", now); !hold {
		t.Fatal("the hold must last until the quiet window")
	}

	// A wrong occurrence does not release the hold.
	b.ForgetAnswer("scr_x", created.Add(time.Nanosecond))
	if _, ok := b.answered["scr_x"]; !ok {
		t.Fatal("a different occurrence released the hold")
	}
	b.ForgetAnswer("scr_x", created)
	if _, ok := b.answered["scr_x"]; ok {
		t.Fatal("matching occurrence was not released")
	}
}

func TestBookSettleAnswerQuietAndReadOnly(t *testing.T) {
	now := time.Unix(2_000_000, 0)
	created := now.Add(-time.Second)
	const quiet = 5 * time.Second

	t.Run("keys sent waits the quiet window and retries once seen again", func(t *testing.T) {
		var b Book
		b.MarkAnswered("scr_x", "mac", "s1", nil, created)
		// The dialog was observed again while the keys were on the way.
		if hold, _ := justAnswered(&b, "scr_x", now); !hold {
			t.Fatal("the in-flight answer must hold the card")
		}
		machine, session, retry := b.SettleAnswer("scr_x", created, false, now, quiet)
		if !retry || machine != "mac" || session != "s1" {
			t.Fatalf("settle = %q/%q retry %v, want mac/s1 and retry", machine, session, retry)
		}
		if got := b.answered["scr_x"].until; !got.Equal(now.Add(quiet)) {
			t.Fatalf("until = %v, want %v", got, now.Add(quiet))
		}
	})

	t.Run("wrong occurrence is ignored", func(t *testing.T) {
		var b Book
		b.MarkAnswered("scr_x", "mac", "s1", nil, created)
		if _, _, retry := b.SettleAnswer("scr_x", created.Add(time.Nanosecond), false, now, quiet); retry {
			t.Fatal("wrong occurrence scheduled a retry")
		}
		if _, ok := b.answered["scr_x"]; !ok {
			t.Fatal("wrong occurrence settled the hold")
		}
	})

	t.Run("read-only refusal hands the dialog back and drops the hold", func(t *testing.T) {
		var b Book
		presence := Watch(proto.Session{Agent: "codex", SessionID: "s1", PaneID: "p1"})
		b.MarkAnswered("scr_x", "mac", "s1", presence, created)
		if _, _, retry := b.SettleAnswer("scr_x", created, true, now, quiet); retry {
			t.Fatal("a read-only refusal must not schedule a key retry")
		}
		if _, ok := b.answered["scr_x"]; ok {
			t.Fatal("read-only refusal kept the answer hold")
		}
		gone, ok := b.handedBack["scr_x"]
		if !ok || !gone.On("mac") || gone.screen != presence {
			t.Fatalf("read-only refusal did not hand back the presence: %+v", gone)
		}
	})
}

func TestBookJustAnsweredExpires(t *testing.T) {
	now := time.Unix(3_000_000, 0)
	var b Book
	b.MarkAnswered("scr_x", "mac", "s1", nil, now)
	b.SettleAnswer("scr_x", now, false, now, 5*time.Second)

	if hold, _ := justAnswered(&b, "scr_x", now.Add(4*time.Second)); !hold {
		t.Fatal("hold ended before the quiet window")
	}
	if hold, _ := justAnswered(&b, "scr_x", now.Add(6*time.Second)); hold {
		t.Fatal("hold survived past the quiet window")
	}
	if _, ok := b.answered["scr_x"]; ok {
		t.Fatal("expired hold was not pruned")
	}
}

func TestBookMovedOnAnsweredKeepsTheNewCard(t *testing.T) {
	var b Book
	now := time.Unix(4_000_000, 0)
	b.MarkAnswered("old", "mac", "s1", nil, now)
	b.MarkAnswered("new", "mac", "s1", nil, now)
	b.MarkAnswered("other", "mac", "s2", nil, now)

	b.MovedOnAnswered("mac", "s1", "new")

	if _, ok := b.answered["old"]; ok {
		t.Fatal("the previous dialog's hold was kept after moving on")
	}
	if _, ok := b.answered["new"]; !ok {
		t.Fatal("the keep card's hold was dropped")
	}
	if _, ok := b.answered["other"]; !ok {
		t.Fatal("another session's hold was touched")
	}
}

func TestBookDetachedBackConsumesExactMark(t *testing.T) {
	now := time.Unix(5_000_000, 0)
	var b Book
	b.NoteDetached("scr_mac_s1", "mac", "s1", now, true, false)

	back, rang, told := b.Back("mac", "s1", "scr_mac_s1", true, now.Add(time.Second), time.Minute)
	if !back || !rang || told {
		t.Fatalf("exact return = back %v rang %v told %v", back, rang, told)
	}
	if len(b.detached) != 0 {
		t.Fatalf("the exact-id mark survived its return: %d left", len(b.detached))
	}

	// An unknown card does not come back.
	if back, _, _ := b.Back("mac", "s1", "scr_mac_s2", true, now, time.Minute); back {
		t.Fatal("unknown card reported back")
	}
}

func TestBookHandedBackPruning(t *testing.T) {
	now := time.Unix(6_000_000, 0)
	var b Book

	// An empty list says the dialog is gone: the mark is pruned at once.
	b.HandBack("scr_x", "mac", "s1", nil, now)
	b.PruneHandedBack("mac", map[string]proto.Session{}, now.Add(time.Second), time.Hour)
	if _, ok := b.handedBack["scr_x"]; ok {
		t.Fatal("an absent terminal's hand-back survived the sweep")
	}

	// A present, blocked terminal keeps the mark until its lifetime.
	b.HandBack("scr_y", "mac", "s1", nil, now)
	rows := map[string]proto.Session{"s1": {SessionID: "s1", Agent: "claude", Status: proto.StatusBlocked}}
	b.PruneHandedBack("mac", rows, now.Add(time.Second), time.Hour)
	if _, ok := b.handedBack["scr_y"]; !ok {
		t.Fatal("a present dialog's hand-back was pruned")
	}
	b.PruneHandedBack("mac", rows, now.Add(2*time.Hour), time.Hour)
	if _, ok := b.handedBack["scr_y"]; ok {
		t.Fatal("an expired hand-back was kept")
	}
}

func TestBookPruneAnsweredByGoneRow(t *testing.T) {
	now := time.Unix(7_000_000, 0)
	var b Book
	b.MarkAnswered("scr_x", "mac", "s1", nil, now)

	// No readable row for the session: a nil presence says the dialog is gone.
	b.PruneAnswered("mac", map[string]proto.Session{}, now)
	if _, ok := b.answered["scr_x"]; ok {
		t.Fatal("gone screen did not prune the answer hold")
	}

	// Another machine's hold is left alone even without its row.
	b.MarkAnswered("scr_y", "other", "s2", nil, now)
	b.PruneAnswered("mac", map[string]proto.Session{}, now)
	if _, ok := b.answered["scr_y"]; !ok {
		t.Fatal("another machine's answer hold was pruned")
	}
}

func TestBookPutAwayIDsExcludesDisconnectMarks(t *testing.T) {
	now := time.Unix(8_000_000, 0)
	var b Book
	b.NoteDetached("scr_open", "mac", "s1", now, false, false)
	ids := b.PutAwayIDs()
	if _, ok := ids["scr_open"]; ok {
		t.Fatal("a disconnect mark is not a put-away card")
	}
	if len(ids) != 0 {
		t.Fatalf("unexpected put-away ids: %v", ids)
	}
}

func TestBookGateReadOnlyRefusalNeverReadmits(t *testing.T) {
	now := time.Unix(10_000_000, 0)
	created := now.Add(-time.Second)
	text := "  Update available\n\n› 1. Update now\n  2. Skip\n"
	d := screen.ParseDialog(text)
	if d == nil {
		t.Fatal("ParseDialog returned no dialog")
	}
	sess := proto.Session{Agent: "codex", SessionID: "s1", PaneID: "w1:p1", Status: proto.StatusBlocked}
	id := cardID("mac", "s1", d)

	// The decision and the read-only refusal can arrive in either order around
	// a read; the merged gate must never admit the handed-back dialog.
	for _, order := range []string{"refusal-after-gate", "refusal-before-gate"} {
		t.Run(order, func(t *testing.T) {
			var b Book
			b.MarkAnswered(id, "mac", "s1", Watch(sess), created)
			gate := func() bool {
				admit, _ := b.ScreenCardGate("mac", sess, text, d, id, now)
				return admit
			}
			if order == "refusal-after-gate" {
				if admit, retry := b.ScreenCardGate("mac", sess, text, d, id, now); admit || retry != 0 {
					t.Fatalf("an answer in flight must hold the card: admit=%v retry=%v", admit, retry)
				}
				if _, _, retry := b.SettleAnswer(id, created, true, now, time.Second); retry {
					t.Fatal("a read-only refusal must not schedule a key retry")
				}
			} else {
				b.SettleAnswer(id, created, true, now, time.Second)
			}
			if gate() {
				t.Fatal("a dialog handed back to the computer was admitted as a new card")
			}
		})
	}
}

func TestBookGateConcurrentWithSettle(t *testing.T) {
	var b Book
	now := time.Unix(11_000_000, 0)
	text := "  Update available\n\n› 1. Update now\n  2. Skip\n"
	d := screen.ParseDialog(text)
	if d == nil {
		t.Fatal("ParseDialog returned no dialog")
	}
	sess := proto.Session{Agent: "codex", SessionID: "s1", PaneID: "w1:p1", Status: proto.StatusBlocked}
	id := cardID("mac", "s1", d)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for range 50 {
				b.MarkAnswered(id, "mac", "s1", Watch(sess), now)
				admit, _ := b.ScreenCardGate("mac", sess, text, d, id, now)
				_, _, _ = b.SettleAnswer(id, now, i%2 == 0, now, time.Second)
				b.ForgetAnswer(id, now)
				_ = admit
			}
		}(i)
	}
	wg.Wait()
}

func TestBookConcurrentAccess(t *testing.T) {
	var b Book
	now := time.Unix(9_000_000, 0)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := "scr_" + string(rune('a'+i%26))
			b.MarkAnswered(id, "mac", "s1", nil, now)
			_, _ = justAnswered(&b, id, now)
			b.ForgetAnswer(id, now)
			b.NoteDetached(id, "mac", "s1", now, false, false)
			_, _, _ = b.Back("mac", "s1", id, true, now, time.Minute)
			b.PruneAnswered("mac", map[string]proto.Session{}, now)
			b.PruneHandedBack("mac", map[string]proto.Session{}, now, time.Hour)
			_ = b.PutAwayIDs()
			b.Observe("mac", nil)
			_ = b.Current("mac", "s1")
		}(i)
	}
	wg.Wait()
}
