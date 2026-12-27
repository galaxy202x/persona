package light

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestDiskItemsPageMoreAfterExactSeqBoundary(t *testing.T) {
	t.Parallel()

	// 499 single-item lines plus one final line (Seq=500) carrying 4 items -> 503 total items.
	// Expanding k past the equal-Seq boundary consumes every remaining item, so more_after must be false.
	items := make([]proto.Item, 0, 503)
	for seq := 1; seq <= 499; seq++ {
		items = append(items, proto.Item{ID: "id", Seq: seq, Text: "x"})
	}
	for k := 0; k < 4; k++ {
		items = append(items, proto.Item{ID: "tail", Seq: 500, Text: "tail"})
	}

	// Trailing item-less lines (lines=505 > last item Seq=500) must be covered by to_seq on a complete page.
	raw, _ := json.Marshal(map[string]any{"after_seq": 0})
	page := DiskItemsPage(items, 505, "h", raw)
	gotItems := page["items"].([]proto.Item)
	if len(gotItems) != 503 {
		t.Fatalf("len(items) = %d, want 503", len(gotItems))
	}
	if page["more_after"] != false {
		t.Fatalf("more_after = %v, want false when equal-Seq expansion reaches the end", page["more_after"])
	}
	if page["to_seq"] != 505 {
		t.Fatalf("complete forward page to_seq = %v, want 505 to cover trailing item-less lines", page["to_seq"])
	}

	// Latest tail page (before_seq == 0) must also cover trailing item-less lines in to_seq.
	tailRaw, _ := json.Marshal(map[string]any{})
	tailPage := DiskItemsPage(items, 505, "h", tailRaw)
	if tailPage["to_seq"] != 505 {
		t.Fatalf("latest tail page to_seq = %v, want 505 to cover trailing item-less lines", tailPage["to_seq"])
	}

	// Adding one more item on a higher Seq must report more_after=true and to_seq=500 (not 505).
	items = append(items, proto.Item{ID: "next", Seq: 501, Text: "next"})
	page2 := DiskItemsPage(items, 505, "h", raw)
	if page2["more_after"] != true {
		t.Fatalf("more_after = %v, want true when items remain after equal-Seq boundary", page2["more_after"])
	}
	if len(page2["items"].([]proto.Item)) != 503 {
		t.Fatalf("len(items) = %d, want 503 before Seq 501", len(page2["items"].([]proto.Item)))
	}
	if page2["to_seq"] != 500 {
		t.Fatalf("cut forward page to_seq = %v, want 500", page2["to_seq"])
	}
}

func TestNumericSecondsRejectsInt64Overflow(t *testing.T) {
	t.Parallel()

	fallback := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, raw := range []string{
		`"18446744073709551617"`, // wraps to 1 under unchecked int64 multiply-add
		`"99999999999999999999"`,
		`"9223372036854775808"`, // MaxInt64 + 1
	} {
		got := timestamp(json.RawMessage(raw), fallback)
		if !got.Equal(fallback) {
			t.Fatalf("timestamp(%s) = %v, want fallback %v", raw, got, fallback)
		}
	}
	// Valid epoch seconds and epoch milliseconds strings still parse.
	if got := timestamp(json.RawMessage(`"1700000000"`), fallback); !got.Equal(time.Unix(1700000000, 0).UTC()) {
		t.Fatalf("timestamp seconds = %v", got)
	}
	if got := timestamp(json.RawMessage(`"1700000000123"`), fallback); !got.Equal(time.UnixMilli(1700000000123).UTC()) {
		t.Fatalf("timestamp millis = %v", got)
	}
}

func TestDiskStoreAndFullIndexBackwardClockAndGlobDir(t *testing.T) {
	t.Parallel()

	// Directory containing glob metacharacters ('[', ']') must still discover sessions.
	base := filepath.Join(t.TempDir(), "agent[work]", "sessions")
	sub := filepath.Join(base, "-proj-a")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	firstFile := filepath.Join(sub, "2026-06-01_11111111-1111-7111-8111-111111111111.jsonl")
	if err := os.WriteFile(firstFile, []byte(`{"type":"session","id":"11111111-1111-7111-8111-111111111111","cwd":"/repo","title":"first"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	disk := NewDiskStore()
	disk.Now = func() time.Time { return now }
	full := NewFullIndex()
	full.Now = func() time.Time { return now }

	if got := disk.Sessions(base); len(got) != 1 || got[0].Title != "first" {
		t.Fatalf("DiskStore.Sessions(glob dir) = %+v, want 1 session", got)
	}
	if got := full.Sessions(base); len(got) != 1 || got[0].Title != "first" {
		t.Fatalf("FullIndex.Sessions(glob dir) = %+v, want 1 session", got)
	}

	// Add a second session and step the wall clock backward; both caches must refresh instead of stalling.
	secondFile := filepath.Join(sub, "2026-06-01_22222222-2222-7222-8222-222222222222.jsonl")
	if err := os.WriteFile(secondFile, []byte(`{"type":"session","id":"22222222-2222-7222-8222-222222222222","cwd":"/repo","title":"second"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(-5 * time.Minute)

	if got := disk.Sessions(base); len(got) != 2 {
		t.Fatalf("DiskStore.Sessions after backward clock step = %d sessions, want 2", len(got))
	}
	if got := full.Sessions(base); len(got) != 2 {
		t.Fatalf("FullIndex.Sessions after backward clock step = %d sessions, want 2", len(got))
	}
}

func TestRapidDiskItemsPageForwardInvariants(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(495, 520).Draw(rt, "n")
		trailing := rapid.IntRange(0, 5).Draw(rt, "trailing")
		items := make([]proto.Item, 0, n)
		seq := 1
		for i := 0; i < n; i++ {
			if i > 0 && rapid.Bool().Draw(rt, "advance") {
				seq++
			}
			items = append(items, proto.Item{ID: "i", Seq: seq})
		}
		lines := seq + trailing
		raw, _ := json.Marshal(map[string]any{"after_seq": 0})
		page := DiskItemsPage(items, lines, "h", raw)
		got := page["items"].([]proto.Item)
		moreAfter := page["more_after"].(bool)
		if moreAfter != (len(got) < len(items)) {
			rt.Fatalf("more_after=%v disagrees with len(got)=%d < len(items)=%d", moreAfter, len(got), len(items))
		}
		if len(got) > 0 && len(got) < len(items) && got[len(got)-1].Seq == items[len(got)].Seq {
			rt.Fatalf("page split equal Seq=%d across boundary", got[len(got)-1].Seq)
		}
		wantToSeq := lines
		if moreAfter && len(got) > 0 {
			wantToSeq = got[len(got)-1].Seq
		}
		if page["to_seq"] != wantToSeq {
			rt.Fatalf("to_seq=%v, want %d (more_after=%v lines=%d)", page["to_seq"], wantToSeq, moreAfter, lines)
		}
	})
}

func TestRapidNumericSecondsAndTimestampInvariants(t *testing.T) {
	t.Parallel()

	fallback := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 3).Draw(rt, "kind")
		var s string
		switch kind {
		case 0: // arbitrary digit string spanning valid, boundary, and >int64 overflow lengths
			s = rapid.StringMatching(`[0-9]{1,28}`).Draw(rt, "digits")
		case 1: // explicit boundary strings near MaxInt64
			s = rapid.SampledFrom([]string{
				"0",
				"1",
				strconv.FormatInt(math.MaxInt64-1, 10),
				strconv.FormatInt(math.MaxInt64, 10),
				"9223372036854775808",
				"18446744073709551617",
			}).Draw(rt, "boundary")
		case 2: // padded digit strings
			s = " " + rapid.StringMatching(`[0-9]{1,22}`).Draw(rt, "padded") + "\t"
		case 3: // non-digit or signed strings
			s = rapid.SampledFrom([]string{"", " ", "-1", "+1700000000", "12.34", "1700000000x", "abc"}).Draw(rt, "invalid")
		}

		gotN, gotOK := numericSeconds(s)
		trimmed := strings.TrimSpace(s)
		allDigits := len(trimmed) > 0
		for i := 0; i < len(trimmed); i++ {
			if trimmed[i] < '0' || trimmed[i] > '9' {
				allDigits = false
				break
			}
		}
		wantN, parseErr := strconv.ParseInt(trimmed, 10, 64)
		wantOK := allDigits && parseErr == nil && wantN >= 0
		if gotOK != wantOK || (wantOK && gotN != wantN) {
			rt.Fatalf("numericSeconds(%q) = (%d, %v), want (%d, %v)", s, gotN, gotOK, wantN, wantOK)
		}

		// When numericSeconds rejects an overflowing digit string, timestamp must fall back to fallback.UTC().
		if allDigits && !wantOK {
			raw, _ := json.Marshal(s)
			if ts := timestamp(raw, fallback); !ts.Equal(fallback) {
				rt.Fatalf("timestamp(%s) = %v, want fallback %v", string(raw), ts, fallback)
			}
		}
	})
}
