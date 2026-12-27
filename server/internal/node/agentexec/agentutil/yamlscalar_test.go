package agentutil_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/node/agentexec/agentutil"
	"pgregory.net/rapid"
)

func TestYAMLUnquoteDoubleValidationAndEscapes(t *testing.T) {
	t.Run("rejects short and unquoted inputs without panicking", func(t *testing.T) {
		for _, raw := range []string{"", `"`, "a", "plain", `"unclosed`, `unopened"`} {
			if got, ok := agentutil.YAMLUnquoteDouble(raw); ok || got != "" {
				t.Fatalf("YAMLUnquoteDouble(%q) = (%q, %v), want (\"\", false)", raw, got, ok)
			}
		}
	})

	t.Run("rejects malformed quoted structure", func(t *testing.T) {
		for _, raw := range []string{
			`"a" "b"`,
			`""foo""`,
			`"a\"`,
			`"\"`,
			`"a\\\"`,
		} {
			if got, ok := agentutil.YAMLUnquoteDouble(raw); ok || got != "" {
				t.Fatalf("YAMLUnquoteDouble(%q) = (%q, %v), want (\"\", false)", raw, got, ok)
			}
		}
	})

	t.Run("decodes valid escapes as valid UTF-8", func(t *testing.T) {
		cases := []struct {
			raw  string
			want string
		}{
			{`""`, ""},
			{`"a\\"`, `a\`},
			{`"\\"`, `\`},
			{`"a\"b"`, `a"b`},
			{`"\x00\x1b\x7f"`, "\x00\x1b\x7f"},
			{`"\xe9"`, "é"},
			{`"\xff"`, "ÿ"},
			{`"\u00e9"`, "é"},
			{`"\U0001f600"`, "😀"},
		}
		for _, tc := range cases {
			got, ok := agentutil.YAMLUnquoteDouble(tc.raw)
			if !ok || got != tc.want {
				t.Fatalf("YAMLUnquoteDouble(%q) = (%q, %v), want (%q, true)", tc.raw, got, ok, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("YAMLUnquoteDouble(%q) returned invalid UTF-8: %x", tc.raw, got)
			}
		}
	})

	t.Run("rejects invalid unicode escapes", func(t *testing.T) {
		for _, raw := range []string{
			`"\uD800"`,
			`"\uDFFF"`,
			`"\U00110000"`,
			`"\UFFFFFFFF"`,
			`"\xZZ"`,
			`"\u12"`,
			`"\U1234"`,
		} {
			if got, ok := agentutil.YAMLUnquoteDouble(raw); ok || got != "" {
				t.Fatalf("YAMLUnquoteDouble(%q) = (%q, %v), want (\"\", false)", raw, got, ok)
			}
		}
	})
}

func TestYAMLScalarQuotedValidation(t *testing.T) {
	t.Run("rejects malformed single and double quoted scalars", func(t *testing.T) {
		for _, raw := range []string{
			`'a' 'b'`,
			`'''`,
			`'`,
			`'unclosed`,
			`"a" "b"`,
			`"a\"`,
			`"`,
			`"unclosed`,
			`"\uD800"`,
		} {
			if got, ok := agentutil.YAMLScalar(raw); ok {
				t.Fatalf("YAMLScalar(%q) = (%#v, true), want ok=false", raw, got)
			}
		}
	})

	t.Run("accepts valid quoted scalars", func(t *testing.T) {
		cases := []struct {
			raw  string
			want any
		}{
			{`''`, ""},
			{`''''`, "'"},
			{`'it''s #2' # note`, "it's #2"},
			{`""`, ""},
			{`"a\"b" # note`, `a"b`},
			{`"\xe9" # cafe`, "é"},
		}
		for _, tc := range cases {
			got, ok := agentutil.YAMLScalar(tc.raw)
			if !ok || got != tc.want {
				t.Fatalf("YAMLScalar(%q) = (%#v, %v), want (%#v, true)", tc.raw, got, ok, tc.want)
			}
		}
	})
}

func TestYAMLFormatScalarIndicatorsAndControls(t *testing.T) {
	mustQuote := []string{
		"-",
		"?",
		"- foo",
		"? key",
		"-\tbar",
		"?\tbar",
		"a\x00b",
		"a\x1bb",
		"a\x7fb",
		"a\u0085b",
		"a\u2028b",
		"a\u2029b",
	}
	for _, s := range mustQuote {
		formatted := agentutil.YAMLFormatScalar(s)
		if !strings.HasPrefix(formatted, `"`) || !strings.HasSuffix(formatted, `"`) {
			t.Fatalf("YAMLFormatScalar(%q) = %q, expected double-quoted scalar", s, formatted)
		}
		parsed, ok := agentutil.YAMLScalar(formatted)
		if !ok || parsed != s {
			t.Fatalf("round-trip %q -> %q -> (%#v, %v), want (%q, true)", s, formatted, parsed, ok, s)
		}
	}

	// Plain values that do not start a YAML block indicator or contain control chars remain unquoted.
	for _, plain := range []string{"auto", "model-1", "-foo", "?foo"} {
		if got := agentutil.YAMLFormatScalar(plain); got != plain {
			t.Fatalf("YAMLFormatScalar(%q) = %q, want unquoted %q", plain, got, plain)
		}
	}
}

func TestYAMLScalarProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Arbitrary valid UTF-8 strings round-trip through YAMLFormatScalar and YAMLScalar.
		s := rapid.OneOf(
			rapid.String(),
			rapid.StringOf(rapid.SampledFrom([]rune{
				'a', ' ', '\t', '\n', '\r', '\x00', '\x1b', '\x7f',
				'-', '?', ':', '#', '"', '\'', '\\', 'é', '\u0085', '\u2028', '\u2029', '😀',
			})),
		).Draw(t, "scalar")
		formatted := agentutil.YAMLFormatScalar(s)
		parsed, ok := agentutil.YAMLScalar(formatted)
		if !ok || parsed != s {
			t.Fatalf("round-trip failed for %q: formatted=%q parsed=(%#v, %v)", s, formatted, parsed, ok)
		}
		if again := agentutil.YAMLFormatScalar(parsed); again != formatted {
			t.Fatalf("formatting drifted for %q: first=%q second=%q", s, formatted, again)
		}

		// Arbitrary inputs to YAMLUnquoteDouble and YAMLScalar must never panic, and
		// valid UTF-8 inputs accepted by YAMLUnquoteDouble must yield valid UTF-8.
		rawBytes := rapid.SliceOf(rapid.Byte()).Draw(t, "rawBytes")
		_, _ = agentutil.YAMLUnquoteDouble(string(rawBytes))
		_, _ = agentutil.YAMLScalar(string(rawBytes))

		rawUTF8 := rapid.String().Draw(t, "rawUTF8")
		if out, ok := agentutil.YAMLUnquoteDouble(rawUTF8); ok && !utf8.ValidString(out) {
			t.Fatalf("YAMLUnquoteDouble(%q) produced invalid UTF-8 %x", rawUTF8, out)
		}
	})
}
