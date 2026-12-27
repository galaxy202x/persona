package termhost

import (
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestAboveScreen(t *testing.T) {
	for _, c := range []struct {
		name            string
		out, shown, all []string
	}{
		{"blank lines", []string{"a", "b", "", "c", "$ ls"}, []string{"b", "c", "$"}, []string{"a", "b", "c", "$"}},
		{"repeats", []string{"x", "y", "x", "y", "z"}, []string{"x", "y", "z"}, []string{"x", "y", "x", "y", "z"}},
		{"latest", []string{"p", "q", "p", "q"}, []string{"p", "q"}, []string{"p", "q", "p", "q"}},
		{"no place", []string{"a", "b"}, []string{"c", "d"}, []string{"a", "b", "c", "d"}},
		{"empty screen", []string{"a", "b"}, nil, []string{"a", "b"}},
	} {
		if got := AboveScreen(c.out, c.shown); !slices.Equal(got, c.all) {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

func TestFindBlock(t *testing.T) {
	all := []string{"a", "b", "c", "a", "b", "d"}
	if got := FindBlock(all, []string{"a", "b"}); got != 3 {
		t.Fatalf("last match: %d", got)
	}
	if got := FindBlock(all, []string{"c", "a "}); got != 2 {
		t.Fatalf("trailing spaces: %d", got)
	}
	if got := FindBlock(all, []string{"x"}); got != -1 {
		t.Fatalf("missing: %d", got)
	}
}

func TestNearestBlockPicksTheOneWhereWeAre(t *testing.T) {
	// the same screen pushed three times; the phone has the last 4 lines -> its block starts near 6
	all := []string{"x", "a", "b", "y", "a", "b", "z", "a", "b", "w"}
	if got := NearestBlock(all, []string{"a", "b"}, len(all)-4); got != 7 {
		t.Fatalf("nearest to 6: %d", got)
	}
	if got := NearestBlock(all, []string{"a", "b"}, 2); got != 1 {
		t.Fatalf("nearest to 2: %d", got)
	}
}

func TestPageBefore(t *testing.T) {
	all := []string{"l0", "l1", "l2", "a", "b"}
	text, hasMore, atLimit, dropped := PageBefore(all, []string{"a", "b"}, 2, 2, true)
	if text != "l1\nl2" || !hasMore || atLimit || dropped {
		t.Fatalf("middle page: text=%q hasMore=%v atLimit=%v dropped=%v", text, hasMore, atLimit, dropped)
	}
	text, hasMore, atLimit, dropped = PageBefore(all, []string{"a", "b"}, 10, 2, true)
	if text != "l0\nl1\nl2" || hasMore || !atLimit || !dropped {
		t.Fatalf("top dropped page: text=%q hasMore=%v atLimit=%v dropped=%v", text, hasMore, atLimit, dropped)
	}
	text, hasMore, atLimit, dropped = PageBefore(all, []string{"a", "b"}, 10, 2, false)
	if text != "l0\nl1\nl2" || hasMore || atLimit || dropped {
		t.Fatalf("top complete page: text=%q hasMore=%v atLimit=%v dropped=%v", text, hasMore, atLimit, dropped)
	}
	text, hasMore, atLimit, dropped = PageBefore(all, []string{"missing"}, 10, 2, true)
	if text != "" || hasMore || !atLimit || !dropped {
		t.Fatalf("missing anchor: text=%q hasMore=%v atLimit=%v dropped=%v", text, hasMore, atLimit, dropped)
	}
	// Negative lines must not panic on all[start:at].
	text, hasMore, atLimit, dropped = PageBefore(all, []string{"a", "b"}, -5, 2, true)
	if text != "" || !hasMore || atLimit || dropped {
		t.Fatalf("negative lines: text=%q hasMore=%v atLimit=%v dropped=%v", text, hasMore, atLimit, dropped)
	}
}

func TestRapidPageBeforeAndVersionAtLeastInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		all := rapid.SliceOfN(rapid.StringMatching(`[a-c]{1,3}`), 0, 16).Draw(rt, "all")
		anchor := rapid.SliceOfN(rapid.StringMatching(`[a-c]{1,3}`), 0, 4).Draw(rt, "anchor")
		lines := rapid.IntRange(-20, 25).Draw(rt, "lines")
		loaded := rapid.IntRange(-5, 20).Draw(rt, "loaded")
		dropped := rapid.Bool().Draw(rt, "dropped")

		text, hasMore, atLimit, outDropped := PageBefore(all, anchor, lines, loaded, dropped)
		if lines <= 0 && text != "" {
			rt.Fatalf("non-positive lines=%d returned non-empty text %q", lines, text)
		}
		if atLimit != outDropped {
			rt.Fatalf("atLimit=%v != outDropped=%v", atLimit, outDropped)
		}
		if !dropped && atLimit {
			rt.Fatalf("atLimit=true when dropped=false")
		}
		_ = hasMore
	})
}
