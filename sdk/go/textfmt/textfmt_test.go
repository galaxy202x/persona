package textfmt

import (
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func clipReference(s string, n int) string {
	if n <= 0 {
		if s == "" {
			return ""
		}
		return "…"
	}
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func cutReference(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func TestClipAndCut(t *testing.T) {
	cases := []struct {
		name string
		s    string
		n    int
		clip string
		cut  string
	}{
		{name: "empty positive n", s: "", n: 5, clip: "", cut: ""},
		{name: "empty zero n", s: "", n: 0, clip: "", cut: ""},
		{name: "empty negative n", s: "", n: -1, clip: "", cut: ""},
		{name: "empty large negative n", s: "", n: -100, clip: "", cut: ""},
		{name: "ascii zero n", s: "abc", n: 0, clip: "…", cut: ""},
		{name: "ascii negative n", s: "abc", n: -1, clip: "…", cut: ""},
		{name: "ascii large negative n", s: "abcdef", n: -42, clip: "…", cut: ""},
		{name: "multibyte negative n", s: "进度同步", n: -3, clip: "…", cut: ""},
		{name: "ascii shorter than n", s: "abcd", n: 5, clip: "abcd", cut: "abcd"},
		{name: "ascii exact n", s: "abcde", n: 5, clip: "abcde", cut: "abcde"},
		{name: "ascii longer than n", s: "abcdef", n: 5, clip: "abcde…", cut: "abcde"},
		{name: "cjk bytes over n runes under n", s: "周报", n: 5, clip: "周报", cut: "周报"},
		{name: "cjk exact n", s: "一二三四五", n: 5, clip: "一二三四五", cut: "一二三四五"},
		{name: "cjk longer than n", s: "一二三四五六", n: 5, clip: "一二三四五…", cut: "一二三四五"},
		{name: "emoji exact n", s: "😀😃😄", n: 3, clip: "😀😃😄", cut: "😀😃😄"},
		{name: "emoji longer than n", s: "😀😃😄😁", n: 3, clip: "😀😃😄…", cut: "😀😃😄"},
		{name: "combining mark counted as rune", s: "cafe\u0301s", n: 5, clip: "cafe\u0301…", cut: "cafe\u0301"},
		{name: "invalid utf8 uncut preserved", s: "a\xffb", n: 3, clip: "a\xffb", cut: "a\xffb"},
		{name: "invalid utf8 uncut shorter than n", s: "a\xff", n: 5, clip: "a\xff", cut: "a\xff"},
		{name: "invalid utf8 in cut prefix replaced", s: "a\xffbcd", n: 3, clip: "a\uFFFDb…", cut: "a\uFFFDb"},
		{name: "invalid utf8 after cut ignored", s: "abcde\xff\xfe", n: 5, clip: "abcde…", cut: "abcde"},
		{name: "truncated multibyte cut", s: "进\xe6\xad度", n: 2, clip: "进\uFFFD…", cut: "进\uFFFD"},
		{name: "lone continuation bytes", s: "\x80\x80\x80\x80", n: 2, clip: "\uFFFD\uFFFD…", cut: "\uFFFD\uFFFD"},
		{name: "invalid utf8 negative n", s: "\xff\xfe", n: -1, clip: "…", cut: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Clip(tc.s, tc.n); got != tc.clip {
				t.Fatalf("Clip(%q, %d) = %q, want %q", tc.s, tc.n, got, tc.clip)
			}
			if got := Cut(tc.s, tc.n); got != tc.cut {
				t.Fatalf("Cut(%q, %d) = %q, want %q", tc.s, tc.n, got, tc.cut)
			}
			if got := clipReference(tc.s, tc.n); got != tc.clip {
				t.Fatalf("reference mismatch for Clip(%q, %d): ref=%q want=%q", tc.s, tc.n, got, tc.clip)
			}
			if got := cutReference(tc.s, tc.n); got != tc.cut {
				t.Fatalf("reference mismatch for Cut(%q, %d): ref=%q want=%q", tc.s, tc.n, got, tc.cut)
			}
		})
	}
}

func TestClipAndCutMatchReferenceMatrix(t *testing.T) {
	inputs := []string{
		"",
		"a",
		"abcdef",
		"进度同步一下",
		"😀😀😀😀😀😀",
		"ok 周报!",
		"a\xff\xfe\xfd\xfc\xfbz",
		"abcde\xff\xfe",
		"进度同\xe6\xad",
		"a\nb\nc",
	}
	for _, s := range inputs {
		for _, n := range []int{-5, -1, 0, 1, 2, 3, 5, len(s), utf8.RuneCountInString(s), len(s) + 3} {
			if got, want := Clip(s, n), clipReference(s, n); got != want {
				t.Errorf("Clip(%q, %d) = %q, want %q", s, n, got, want)
			}
			if got, want := Cut(s, n), cutReference(s, n); got != want {
				t.Errorf("Cut(%q, %d) = %q, want %q", s, n, got, want)
			}
		}
	}
}

var benchSink string

func TestClipAllocations(t *testing.T) {
	short := strings.Repeat("hello world ", 4)
	long := strings.Repeat(short, 10)
	invalidShort := "ab\xffcd"

	for _, tc := range []struct {
		name  string
		fn    func()
		limit float64
	}{
		{"clip short uncut", func() { benchSink = Clip(short, 300) }, 0},
		{"clip invalid uncut", func() { benchSink = Clip(invalidShort, 300) }, 0},
		{"cut short uncut", func() { benchSink = Cut(short, 300) }, 0},
		{"cut valid long", func() { benchSink = Cut(long, 10) }, 0},
		{"cut negative n", func() { benchSink = Cut(long, -1) }, 0},
		{"clip valid long", func() { benchSink = Clip(long, 10) }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if allocs := testing.AllocsPerRun(100, tc.fn); allocs > tc.limit {
				t.Fatalf("%s allocated %v times, want <= %v", tc.name, allocs, tc.limit)
			}
		})
	}
}

func TestSafeID(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "single dot", in: ".", want: ""},
		{name: "double dot", in: "..", want: ""},
		{name: "only dots and underscores", in: "._._.", want: ""},
		{name: "only traversal slashes", in: "../../..", want: ""},
		{name: "path traversal normalized", in: "../a/b c", want: "a_b_c"},
		{name: "windows backslash traversal", in: `..\..\secret\file`, want: "secret_file"},
		{name: "leading and trailing dots and underscores", in: "..._hello.world_...", want: "hello.world"},
		{name: "allowed punctuation preserved", in: "user+tag@example-1.com", want: "user+tag@example-1.com"},
		{name: "unicode letters and digits kept", in: "项目-2026_测试", want: "项目-2026_测试"},
		{name: "invalid utf8 replaced", in: "abc\xff\xfedef", want: "abc_def"},
		{name: "exact 120 ascii bytes", in: strings.Repeat("a", 120), want: strings.Repeat("a", 120)},
		{name: "over 120 ascii bytes", in: strings.Repeat("a", 135), want: strings.Repeat("a", 120)},
		{
			name: "cut at trailing dot trimmed",
			in:   strings.Repeat("a", 119) + ".b",
			want: strings.Repeat("a", 119),
		},
		{
			name: "cut at trailing underscore from space trimmed",
			in:   strings.Repeat("a", 119) + " b",
			want: strings.Repeat("a", 119),
		},
		{
			name: "cut inside multibyte exposes trailing dot",
			in:   strings.Repeat("a", 118) + ".中",
			want: strings.Repeat("a", 118),
		},
		{
			name: "emoji replaced by underscore",
			in:   "chat😀room",
			want: "chat_room",
		},
		{
			name: "cut inside 4-byte letter exposes trailing underscore",
			in:   strings.Repeat("a", 117) + "_\U00020000",
			want: strings.Repeat("a", 117),
		},
		{
			name: "cut inside run of dots and underscores trimmed",
			in:   "x" + strings.Repeat("._", 70) + "y",
			want: "x",
		},
		{
			name: "multibyte cjk cut on utf8 boundary",
			in:   "lark-" + strings.Repeat("项目", 30),
			want: "lark-" + strings.Repeat("项目", 19), // 5 + 19*6 = 119 bytes
		},
		{
			name: "4-byte unicode letter cut on utf8 boundary",
			in:   strings.Repeat("a", 118) + "\U00020000b",
			want: strings.Repeat("a", 118),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SafeID(tc.in)
			if got != tc.want {
				t.Fatalf("SafeID(%q) = %q (%d bytes), want %q (%d bytes)", tc.in, got, len(got), tc.want, len(tc.want))
			}
			if !utf8.ValidString(got) {
				t.Fatalf("SafeID(%q) produced invalid UTF-8: %q", tc.in, got)
			}
			if len(got) > 120 {
				t.Fatalf("SafeID(%q) length = %d, want <= 120", tc.in, len(got))
			}
			if strings.HasPrefix(got, ".") || strings.HasPrefix(got, "_") || strings.HasSuffix(got, ".") || strings.HasSuffix(got, "_") {
				t.Fatalf("SafeID(%q) left boundary dot/underscore: %q", tc.in, got)
			}
			if strings.ContainsAny(got, `/\`) {
				t.Fatalf("SafeID(%q) retained path separator: %q", tc.in, got)
			}
			// Idempotence: applying SafeID twice must produce the same result.
			if again := SafeID(got); again != got {
				t.Fatalf("SafeID is not idempotent: SafeID(%q) = %q, SafeID(SafeID) = %q", tc.in, got, again)
			}
		})
	}
}

func TestSafeIDConcurrent(t *testing.T) {
	inputs := []string{
		"../a/b c",
		strings.Repeat("a", 118) + ".中",
		"user+tag@example.com",
		"lark-" + strings.Repeat("项目", 30),
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				for _, in := range inputs {
					got := SafeID(in)
					if !utf8.ValidString(got) || len(got) > 120 || SafeID(got) != got {
						t.Errorf("concurrent SafeID(%q) violated invariant: %q", in, got)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}
