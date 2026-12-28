package textfmt

import (
	"math/rand"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

var propTextPieces = []string{
	"a", "Z", "0", " ", "\t", "\n", "\r", "\x00", "\x1f", "\x7f",
	"\u8fdb\u5ea6", "\u00e9", "\U0001F600", "e\u0301", "\U0001F468\u200d\U0001F469\u200d\U0001F467",
	"\u202e", "\u2066", "\u2069", "\u200f", "\u200e", "\u200b", "\ufeff",
	"\u00a0", "\u3000", "\uff21", "\u216b", "\u00b2",
	"\x80", "\xff", "\xc0\xaf", "\xed\xa0\x80", "\xf0\x9f\x98", "\xe6\xad",
	"..", "__", "._", "/", "\\", "@", "+", "-", ":", "!",
}

func propTextString(r *rand.Rand, minPieces, maxPieces int) string {
	n := minPieces + r.Intn(maxPieces-minPieces+1)
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString(propTextPieces[r.Intn(len(propTextPieces))])
	}
	return b.String()
}

func isCutCase(s string, n int) bool {
	if n <= 0 {
		return s != ""
	}
	return utf8.RuneCountInString(s) > n
}

// clipCutMatches checks both the reference output and the structural relation
// between Clip and Cut. It is used as an anti-vacuity witness too.
func clipCutMatches(s string, n int, clip, cut string) bool {
	if clip != clipReference(s, n) || cut != cutReference(s, n) {
		return false
	}
	if !isCutCase(s, n) {
		return clip == s && cut == s
	}
	return cut == cutReference(s, n) && clip == cut+"\u2026"
}

// TestClipCutRandomizedPropertiesAcrossSeeds checks Clip and Cut against the
// rune-slice reference and structural invariants for 16 deterministic seeds of
// mixed ASCII, multibyte UTF-8, control characters, BiDi controls, combining
// marks, ZWJ sequences and invalid UTF-8 bytes.
func TestClipCutRandomizedPropertiesAcrossSeeds(t *testing.T) {
	const seeds = 16
	const perSeed = 300

	cutCases := 0
	uncutCases := 0
	nonPositive := 0
	invalidInputs := 0
	multibyteInputs := 0
	controlInputs := 0
	bidiInputs := 0
	longInputs := 0
	distinct := map[string]bool{}

	for seed := int64(1); seed <= seeds; seed++ {
		r := rand.New(rand.NewSource(seed))
		for i := 0; i < perSeed; i++ {
			s := propTextString(r, 0, 12)
			if i%40 == 0 {
				s = strings.Repeat(propTextString(r, 1, 3), 120)
				longInputs++
			}
			// Cover negative, zero, in-range and beyond-length limits.
			n := r.Intn(len(s)+15) - 7
			clip := Clip(s, n)
			cut := Cut(s, n)
			if !clipCutMatches(s, n, clip, cut) {
				t.Fatalf("seed %d iter %d: Clip(%q, %d) = %q, Cut = %q; refs = %q / %q", seed, i, s, n, clip, cut, clipReference(s, n), cutReference(s, n))
			}
			if cut != Cut(s, n) || clip != Clip(s, n) {
				t.Fatalf("seed %d iter %d: non-deterministic Clip/Cut", seed, i)
			}
			distinct[clip+"\x00"+cut] = true

			if isCutCase(s, n) {
				cutCases++
				if !strings.HasPrefix(clip, cut) || clip != cut+"\u2026" {
					t.Fatalf("seed %d iter %d: cut %q is not prefix of clip %q", seed, i, cut, clip)
				}
			} else {
				uncutCases++
				if clip != s || cut != s {
					t.Fatalf("seed %d iter %d: uncut Clip/Cut changed %q -> %q / %q", seed, i, s, clip, cut)
				}
			}
			if n <= 0 {
				nonPositive++
				if cut != "" {
					t.Fatalf("seed %d iter %d: Cut(%q, %d) = %q, want empty", seed, i, s, n, cut)
				}
				wantClip := ""
				if s != "" {
					wantClip = "\u2026"
				}
				if clip != wantClip {
					t.Fatalf("seed %d iter %d: Clip(%q, %d) = %q, want %q", seed, i, s, n, clip, wantClip)
				}
			}

			// Idempotence of both helpers at the same limit.
			if again := Cut(cut, n); again != cut {
				t.Fatalf("seed %d iter %d: Cut not idempotent: %q -> %q", seed, i, cut, again)
			}
			if again := Clip(clip, n); again != clip {
				t.Fatalf("seed %d iter %d: Clip not idempotent: %q -> %q", seed, i, clip, again)
			}

			// Uncut identity for limits at or above the rune count.
			if n >= utf8.RuneCountInString(s) {
				if Cut(s, n) != s || Clip(s, n) != s {
					t.Fatalf("seed %d iter %d: limit %d >= rune count changed %q", seed, i, n, s)
				}
			}

			valid := utf8.ValidString(s)
			if !valid {
				invalidInputs++
				if !isCutCase(s, n) {
					// Uncut invalid input is preserved byte-for-byte.
					if cut != s || clip != s {
						t.Fatalf("seed %d iter %d: uncut invalid UTF-8 changed: %q -> %q / %q", seed, i, s, cut, clip)
					}
				} else if !utf8.ValidString(cut) || !utf8.ValidString(clip) {
					t.Fatalf("seed %d iter %d: cut invalid UTF-8 not sanitized: %q / %q", seed, i, cut, clip)
				}
			} else {
				if utf8.RuneCountInString(s) > 1 {
					multibyteInputs++
				}
				if isCutCase(s, n) {
					if !utf8.ValidString(cut) || !utf8.ValidString(clip) {
						t.Fatalf("seed %d iter %d: valid input produced invalid output", seed, i)
					}
					limit := n
					if limit < 0 {
						limit = 0
					}
					if rc := utf8.RuneCountInString(cut); rc > limit {
						t.Fatalf("seed %d iter %d: Cut rune count %d > %d", seed, i, rc, limit)
					}
					if rc := utf8.RuneCountInString(clip); rc > limit+1 {
						t.Fatalf("seed %d iter %d: Clip rune count %d > %d", seed, i, rc, limit+1)
					}
					if len(cut) > limit*4 {
						t.Fatalf("seed %d iter %d: Cut byte length %d > %d", seed, i, len(cut), limit*4)
					}
					if len(clip) > limit*4+len("\u2026") {
						t.Fatalf("seed %d iter %d: Clip byte length %d > %d", seed, i, len(clip), limit*4+len("\u2026"))
					}
				}
				// Monotonic prefix property for valid UTF-8.
				if n >= 0 {
					shorter := Cut(s, n)
					longer := Cut(s, n+1)
					if !strings.HasPrefix(longer, shorter) {
						t.Fatalf("seed %d iter %d: Cut(%q,%d)=%q not prefix of Cut(%q,%d)=%q", seed, i, s, n, shorter, s, n+1, longer)
					}
				}
			}
			if strings.ContainsAny(s, "\x00\x1f\x7f\r\n\t") {
				controlInputs++
			}
			if strings.ContainsAny(s, "\u202e\u2066\u2069\u200f\u200e\u200b\ufeff") {
				bidiInputs++
			}
		}
	}

	// Witness gate: the predicate rejects wrong outputs and accepts a known one.
	if clipCutMatches("abcdef", 2, "ab", "ab") {
		t.Fatal("witness: predicate accepted a missing ellipsis")
	}
	if clipCutMatches("abcdef", 2, "ab\u2026", "abc") {
		t.Fatal("witness: predicate accepted an over-long cut")
	}
	if !clipCutMatches("abcdef", 2, "ab\u2026", "ab") {
		t.Fatal("witness: predicate rejected the known good output")
	}
	if clipReference("abcdef", 2) == cutReference("abcdef", 2) {
		t.Fatal("witness: reference helpers are not discriminating")
	}

	if cutCases < 500 || uncutCases < 500 {
		t.Fatalf("anti-vacuity: cut=%d uncut=%d", cutCases, uncutCases)
	}
	if nonPositive == 0 || invalidInputs == 0 || multibyteInputs == 0 {
		t.Fatalf("anti-vacuity: nonPositive=%d invalid=%d multibyte=%d", nonPositive, invalidInputs, multibyteInputs)
	}
	if controlInputs == 0 || bidiInputs == 0 || longInputs == 0 {
		t.Fatalf("anti-vacuity: control=%d bidi=%d long=%d", controlInputs, bidiInputs, longInputs)
	}
	if len(distinct) < 500 {
		t.Fatalf("anti-vacuity: only %d distinct Clip/Cut pairs", len(distinct))
	}
}

// TestClipCutControlWhitespaceAndBidiBoundaries pins rune counting of control
// bytes, whitespace, combining marks, ZWJ sequences, BiDi controls and invalid
// UTF-8 sequences without normalizing or stripping any of them.
func TestClipCutControlWhitespaceAndBidiBoundaries(t *testing.T) {
	cases := []struct {
		name string
		s    string
		n    int
		clip string
		cut  string
	}{
		{"nul and del counted as runes", "a\x00b\x7fc", 2, "a\x00\u2026", "a\x00"},
		{"c1 control counted", "a\u0085b", 1, "a\u2026", "a"},
		{"newline tab cr preserved", "a\nb\tc\rd", 3, "a\nb\u2026", "a\nb"},
		{"multiple spaces preserved", "a  b", 3, "a  \u2026", "a  "},
		{"leading and trailing spaces", "  ab  ", 3, "  a\u2026", "  a"},
		{"nbsp and ideographic space", "a\u00a0b\u3000c", 2, "a\u00a0\u2026", "a\u00a0"},
		{"bidi rlo counted as rune", "ab\u202ecd", 3, "ab\u202e\u2026", "ab\u202e"},
		{"bidi isolates counted as runes", "a\u2066b\u2069c", 2, "a\u2066\u2026", "a\u2066"},
		{"bidi marks and zero width", "\u200f\u200e\u200b\ufeffx", 4, "\u200f\u200e\u200b\ufeff\u2026", "\u200f\u200e\u200b\ufeff"},
		{"combining mark split from base", "e\u0301x", 1, "e\u2026", "e"},
		{"combining mark kept together", "e\u0301x", 2, "e\u0301\u2026", "e\u0301"},
		{"zwj emoji cut mid sequence", "\U0001F468\u200d\U0001F469\u200d\U0001F467x", 2, "\U0001F468\u200d\u2026", "\U0001F468\u200d"},
		{"overlong sequence replaced per byte", "\xc0\xaf", 1, "\ufffd\u2026", "\ufffd"},
		{"surrogate sequence replaced per byte", "\xed\xa0\x80", 2, "\ufffd\ufffd\u2026", "\ufffd\ufffd"},
		{"truncated four byte sequence", "\xf0\x9f\x98x", 2, "\ufffd\ufffd\u2026", "\ufffd\ufffd"},
		{"lone continuation byte", "\x80a", 1, "\ufffd\u2026", "\ufffd"},
		{"invalid uncut preserved", "\xc0\xaf\xed\xa0\x80", 10, "\xc0\xaf\xed\xa0\x80", "\xc0\xaf\xed\xa0\x80"},
		{"invalid mixed with valid uncut", "a\xffb", 3, "a\xffb", "a\xffb"},
		{"invalid mixed cut sanitized", "a\xffbcd", 3, "a\ufffdb\u2026", "a\ufffdb"},
		{"zero limit non-empty", "a", 0, "\u2026", ""},
		{"zero limit empty", "", 0, "", ""},
		{"negative limit multibyte", "\u8fdb\u5ea6", -2, "\u2026", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Clip(tc.s, tc.n); got != tc.clip {
				t.Fatalf("Clip(%q, %d) = %q, want %q", tc.s, tc.n, got, tc.clip)
			}
			if got := Cut(tc.s, tc.n); got != tc.cut {
				t.Fatalf("Cut(%q, %d) = %q, want %q", tc.s, tc.n, got, tc.cut)
			}
			if !clipCutMatches(tc.s, tc.n, tc.clip, tc.cut) {
				t.Fatalf("case %q disagrees with reference helpers", tc.name)
			}
		})
	}
}

// TestClipCutLargeInputBounded exercises one-megabyte valid and invalid inputs
// and checks output size bounds and prefix relations.
func TestClipCutLargeInputBounded(t *testing.T) {
	unit := "\u8fdb\u5ea6\u540c\u6b65\U0001F600ab"
	var b strings.Builder
	for b.Len() < 1<<20 {
		b.WriteString(unit)
	}
	large := b.String()
	if len(large) < 1<<20 || !utf8.ValidString(large) {
		t.Fatalf("test setup: large input len=%d valid=%v", len(large), utf8.ValidString(large))
	}
	totalRunes := utf8.RuneCountInString(large)

	for _, n := range []int{0, 1, 10, 1000, totalRunes - 1, totalRunes, totalRunes + 5, len(large)} {
		cut := Cut(large, n)
		clip := Clip(large, n)
		if !utf8.ValidString(cut) || !utf8.ValidString(clip) {
			t.Fatalf("n=%d produced invalid UTF-8", n)
		}
		if cut != cutReference(large, n) || clip != clipReference(large, n) {
			t.Fatalf("n=%d: Cut/Clip disagree with rune-slice reference", n)
		}
		if !strings.HasPrefix(clip, cut) {
			t.Fatalf("n=%d: cut is not prefix of clip", n)
		}
		if n >= totalRunes {
			if cut != large || clip != large {
				t.Fatalf("n=%d >= runes=%d changed the input", n, totalRunes)
			}
			continue
		}
		limit := n
		if limit < 0 {
			limit = 0
		}
		if rc := utf8.RuneCountInString(cut); rc != limit {
			t.Fatalf("n=%d: cut rune count %d, want exactly %d", n, rc, limit)
		}
		if limit == 0 {
			if cut != "" || clip != "\u2026" {
				t.Fatalf("n=%d: Cut=%q Clip=%q, want empty and ellipsis", n, cut, clip)
			}
		} else {
			if clip != cut+"\u2026" {
				t.Fatalf("n=%d: clip is not cut plus ellipsis", n)
			}
			if !strings.HasPrefix(large, cut) {
				t.Fatalf("n=%d: cut is not a prefix of the input", n)
			}
			if rc := utf8.RuneCountInString(clip); rc != limit+1 {
				t.Fatalf("n=%d: clip rune count %d, want exactly %d", n, rc, limit+1)
			}
		}
		if len(cut) > limit*4 || len(clip) > limit*4+len("\u2026") {
			t.Fatalf("n=%d: byte bounds exceeded: cut=%d clip=%d", n, len(cut), len(clip))
		}
	}

	invalid := strings.Repeat("\xff", 1<<20)
	if got := Cut(invalid, 5); got != strings.Repeat("\ufffd", 5) {
		t.Fatalf("invalid 1 MiB Cut = %q", got)
	}
	if got := Clip(invalid, 5); got != strings.Repeat("\ufffd", 5)+"\u2026" {
		t.Fatalf("invalid 1 MiB Clip = %q", got)
	}
	if got := Cut(invalid, 1<<20); got != invalid {
		t.Fatalf("invalid 1 MiB uncut changed: len=%d", len(got))
	}
	if got := Clip(invalid, 1<<20); got != invalid {
		t.Fatalf("invalid 1 MiB uncut Clip changed: len=%d", len(got))
	}
}

func safeIDAllowed(r rune) bool {
	return unicode.Is(unicode.L, r) || unicode.Is(unicode.N, r) || strings.ContainsRune("._@+-", r)
}

// safeIDInvariant checks every structural contract of SafeID; it is also used
// with deliberately bad outputs as a witness gate.
func safeIDInvariant(in, out string) bool {
	if !utf8.ValidString(out) || len(out) > 120 {
		return false
	}
	if strings.ContainsAny(out, `/\`) || out == "." || out == ".." {
		return false
	}
	if out != "" {
		first, _ := utf8.DecodeRuneInString(out)
		last, _ := utf8.DecodeLastRuneInString(out)
		if first == '.' || first == '_' || last == '.' || last == '_' {
			return false
		}
	}
	for _, r := range out {
		if !safeIDAllowed(r) {
			return false
		}
	}
	if SafeID(out) != out {
		return false
	}
	hasLN := false
	for _, r := range in {
		if unicode.Is(unicode.L, r) || unicode.Is(unicode.N, r) {
			hasLN = true
			break
		}
	}
	if hasLN && out == "" {
		return false
	}
	return true
}

// TestSafeIDPropertiesAcrossSeeds drives SafeID with 16 deterministic seeds of
// hostile inputs (path traversal, Unicode letters and marks, emoji, BiDi
// controls, control bytes, invalid UTF-8 and long multibyte strings) and checks
// validity, bounds, trimming, idempotence and determinism.
func TestSafeIDPropertiesAcrossSeeds(t *testing.T) {
	const seeds = 16
	const perSeed = 300

	changed := 0
	unchanged := 0
	truncatedInputs := 0
	emptyOutputs := 0
	invalidUTF8Inputs := 0
	bidiInputs := 0
	controlInputs := 0
	multibyteOutputs := 0
	distinct := map[string]bool{}

	for seed := int64(1); seed <= seeds; seed++ {
		r := rand.New(rand.NewSource(seed))
		for i := 0; i < perSeed; i++ {
			var in string
			if i%25 == 0 {
				in = strings.Repeat(propTextString(r, 1, 3), 50)
			} else {
				in = propTextString(r, 0, 50)
			}
			out := SafeID(in)
			if !safeIDInvariant(in, out) {
				t.Fatalf("seed %d iter %d: SafeID(%q) = %q violates invariant", seed, i, in, out)
			}
			if again := SafeID(in); again != out {
				t.Fatalf("seed %d iter %d: SafeID not deterministic", seed, i)
			}
			distinct[out] = true
			if out == in {
				unchanged++
			} else {
				changed++
			}
			if len(in) > 120 {
				truncatedInputs++
			}
			if out == "" {
				emptyOutputs++
			}
			if !utf8.ValidString(in) {
				invalidUTF8Inputs++
			}
			if strings.ContainsAny(in, "\u202e\u2066\u2069\u200f\u200e\u200b\ufeff") {
				bidiInputs++
			}
			if strings.ContainsAny(in, "\x00\x1f\x7f\r\n\t") {
				controlInputs++
			}
			if hasMultibyte(out) {
				multibyteOutputs++
			}
		}
	}

	// Witness gate: the invariant must reject known unsafe outputs.
	if safeIDInvariant("../x", "../x") {
		t.Fatal("witness: invariant accepted a traversal path")
	}
	if safeIDInvariant("a\xff", "a\xff") {
		t.Fatal("witness: invariant accepted invalid UTF-8")
	}
	if safeIDInvariant("a", "_a") {
		t.Fatal("witness: invariant accepted a leading underscore")
	}
	if safeIDInvariant("a", strings.Repeat("a", 121)) {
		t.Fatal("witness: invariant accepted an over-long name")
	}
	if !safeIDInvariant("../x", SafeID("../x")) {
		t.Fatal("witness: invariant rejected the sanitized output")
	}

	if changed < 1000 || unchanged < 100 {
		t.Fatalf("anti-vacuity: changed=%d unchanged=%d", changed, unchanged)
	}
	if truncatedInputs < 100 || emptyOutputs < 100 {
		t.Fatalf("anti-vacuity: truncated=%d empty=%d", truncatedInputs, emptyOutputs)
	}
	if invalidUTF8Inputs == 0 || bidiInputs == 0 || controlInputs == 0 {
		t.Fatalf("anti-vacuity: invalidUTF8=%d bidi=%d control=%d", invalidUTF8Inputs, bidiInputs, controlInputs)
	}
	if multibyteOutputs < 100 {
		t.Fatalf("anti-vacuity: only %d outputs kept multibyte runes", multibyteOutputs)
	}
	if len(distinct) < 500 {
		t.Fatalf("anti-vacuity: only %d distinct SafeID outputs", len(distinct))
	}
}

func hasMultibyte(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}

// TestSafeIDCategoryAndBoundaryTable covers Unicode categories, collapse of
// unsafe runs, trimming, invalid bytes and the 120-byte cut boundary.
func TestSafeIDCategoryAndBoundaryTable(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"combining mark replaced then trimmed", "cafe\u0301", "cafe"},
		{"zwj replaced", "a\u200db", "a_b"},
		{"bidi override replaced", "a\u202eb", "a_b"},
		{"bidi isolates replaced", "a\u2066b\u2069c", "a_b_c"},
		{"zero width and bom replaced", "a\u200bb\ufeffc", "a_b_c"},
		{"emoji run collapses", "a\U0001F600\U0001F603b", "a_b"},
		{"space run collapses", "a   b", "a_b"},
		{"slash run collapses", "a///b", "a_b"},
		{"control bytes replaced", "a\x00b\nc\td\x7fe", "a_b_c_d_e"},
		{"fullwidth letters kept", "\uff21\uff22", "\uff21\uff22"},
		{"roman numeral kept", "\u216b", "\u216b"},
		{"superscript digit kept", "\u00b2", "\u00b2"},
		{"circled digit kept", "\u2460", "\u2460"},
		{"devanagari letter kept", "\u0915\u0916", "\u0915\u0916"},
		{"arabic letters kept", "\u0627\u0644\u0639\u0631\u0628\u064a\u0629", "\u0627\u0644\u0639\u0631\u0628\u064a\u0629"},
		{"cjk letters kept", "\u4e2d\u6587\u9879\u76ee", "\u4e2d\u6587\u9879\u76ee"},
		{"leading and trailing dot underscore trimmed", "._@+hello-+_.", "@+hello-+"},
		{"leading and trailing punctuation kept", "@+hello-+@", "@+hello-+@"},
		{"only dots", "...", ""},
		{"only underscores", "___", ""},
		{"only unsafe", "   ", ""},
		{"only control and invalid", "\x00\xff", ""},
		{"only emoji", "\U0001F600", ""},
		{"invalid utf8 at both edges", "\xffabc\xfe", "abc"},
		{"invalid utf8 trailing underscore trimmed", "a\xff\xfe", "a"},
		{"invalid utf8 leading trimmed", "\xffa", "a"},
		{"exact 120 ascii kept", strings.Repeat("a", 120), strings.Repeat("a", 120)},
		{"121 ascii cut to 120", strings.Repeat("a", 121), strings.Repeat("a", 120)},
		{"118 ascii plus 2-byte rune exact 120", strings.Repeat("a", 118) + "\u00e9", strings.Repeat("a", 118) + "\u00e9"},
		{"119 ascii plus 2-byte rune cut removes partial", strings.Repeat("a", 119) + "\u00e9", strings.Repeat("a", 119)},
		{"cut exposes trailing dot underscore then trims", strings.Repeat("a", 117) + "._\u4e2d", strings.Repeat("a", 117)},
		{"119 ascii plus 4-byte letter cut removes partial", strings.Repeat("a", 119) + "\U00020000", strings.Repeat("a", 119)},
		{"116 ascii plus 4-byte letter exact 120", strings.Repeat("a", 116) + "\U00020000", strings.Repeat("a", 116) + "\U00020000"},
		{"40 cjk runes exact 120 bytes", strings.Repeat("\u4e2d", 40), strings.Repeat("\u4e2d", 40)},
		{"41 cjk runes cut to 40", strings.Repeat("\u4e2d", 41), strings.Repeat("\u4e2d", 40)},
		{"cut removes partial 4-byte letter", strings.Repeat("a", 117) + "\U00020000b", strings.Repeat("a", 117)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SafeID(tc.in)
			if got != tc.want {
				t.Fatalf("SafeID(%q) = %q (%d bytes), want %q (%d bytes)", tc.in, got, len(got), tc.want, len(tc.want))
			}
			if !safeIDInvariant(tc.in, got) {
				t.Fatalf("SafeID(%q) = %q violates invariant", tc.in, got)
			}
		})
	}
}
