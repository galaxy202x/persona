package voicelint

import (
	"slices"
	"strings"
	"testing"
)

func TestBareHTTPBoundaries(t *testing.T) {
	for _, tc := range []struct {
		prefix, link, tail string
		masked             bool
	}{
		{"See ", "HtTp://x/a", " now", false},
		{"", "hTtPs://x/caf\u00e9", "\u2014more", false},
		{"", "https://x/a", "\xffmore", false},
		{"", "http://x", "\u00a0text", false},
		{"", "http://x/a", "/rest", true},
		{"(", "https://x/a(b(c))", ")end", false},
		{"", "http://x/a(b", " text", false},
		{"", "https://x/123456", ".,;:!? next", false},
		{"", "", "http:// ", false},
		{"", "", "https://?!", false},
		{"word", "", "http://x", false},
		{"", "http://x", "\u754cafter", false},
	} {
		s := tc.prefix + tc.link + tc.tail
		t.Run(s, func(t *testing.T) {
			want := make([]bool, len(s))
			if tc.masked {
				want[len(tc.prefix)+len(tc.link)] = true
			}
			entity, markdown := slices.Clone(want), slices.Clone(want)
			markRange(want, len(tc.prefix), len(tc.prefix)+len(tc.link))
			ids, _ := maskURLsAndExtractIDs(s, entity, nil)
			scanPrimaryInlineProtected(s, markdown, nil)
			if !slices.Equal(entity, want) || !slices.Equal(markdown, want) {
				t.Fatalf("entity %v, markdown %v, want %v", entity, markdown, want)
			}
			if strings.Contains(s, "123456") && !ids["123456"] {
				t.Fatal("missing path ID")
			}
		})
	}
}

func BenchmarkDenseBareHTTP(b *testing.B) {
	s := strings.Repeat("http://x, HtTpS://a/b(c)! ", 256)
	for name, scan := range map[string]func([]bool){
		"entities": func(mask []bool) { maskURLsAndExtractIDs(s, mask, nil) },
		"markdown": func(mask []bool) { scanPrimaryInlineProtected(s, mask, nil) },
	} {
		b.Run(name, func(b *testing.B) {
			mask := make([]bool, len(s))
			b.ReportAllocs()
			for b.Loop() {
				clear(mask)
				scan(mask)
			}
		})
	}
}

func TestDenseBareHTTP(t *testing.T) {
	const pair = "http://x, HtTpS://a/b(c)! "
	s := strings.Repeat(pair, 256)
	entity, markdown := make([]bool, len(s)), make([]bool, len(s))
	maskURLsAndExtractIDs(s, entity, nil)
	scanPrimaryInlineProtected(s, markdown, nil)
	for i := range s {
		offset := i % len(pair)
		want := offset < len("http://x") || offset >= len("http://x, ") && offset < len(pair)-2
		if entity[i] != want || markdown[i] != want {
			t.Fatalf("byte %d: entity %t, markdown %t, want %t", i, entity[i], markdown[i], want)
		}
	}
}
