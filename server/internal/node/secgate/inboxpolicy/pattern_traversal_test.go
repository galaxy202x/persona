package inboxpolicy_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate/inboxpolicy"
	"pgregory.net/rapid"
)

func TestPatternCheckRejectsGlobTraversalBypasses(t *testing.T) {
	attacks := []struct {
		name string
		pat  string
	}{
		// Question-mark / dot 2-char traversal segments.
		{"qmark_dot_leading", ".?/.persona/secret.key"},
		{"qmark_dot_trailing", "?./.persona/secret.key"},
		{"qmark_double", "??/.persona/secret.key"},
		{"qmark_nested", "src/??/??/.persona/secret.key"},
		{"qmark_in_brace", "{??,a}/secret.key"},
		{"qmark_dot_in_brace", "{.?,a}/secret.key"},

		// POSIX literal-first ']' inside character class hides '.' from naive IndexByte(']').
		{"bracket_first_close_dot", "[]..][]..]/secret.key"},
		{"bracket_first_close_slash", "[]/]secret.key"},

		// ASCII range spanning '.' (0x2E) or '/' (0x2F) without literal '.' or '/'.
		{"range_dash_to_zero", "[--0][--0]/secret.key"},
		{"range_plus_to_zero", "[+-0][+-0]/secret.key"},
		{"range_comma_to_zero", "[,-0][,-0]/secret.key"},
		{"range_plus_to_dot_only", "[+-0]/secret.key"},

		// POSIX named character classes that match '.' / '/'.
		{"posix_punct_class", "[[:punct:]][[:punct:]]/secret.key"},
		{"posix_graph_class", "[[:graph:]][[:graph:]]/secret.key"},
		{"posix_print_class", "[[:print:]][[:print:]]/secret.key"},

		// Brace concatenation forming ".." across brace boundaries.
		{"brace_concat_prefix_dot", ".{.,a}/secret.key"},
		{"brace_concat_suffix_dot", "{.,a}./secret.key"},
		{"brace_concat_two_braces", "{.,a}{.,a}/secret.key"},
		{"brace_concat_optional_dot", "{.,a}{.,}/secret.key"},
		{"brace_concat_nested", "{a,{.,b}}{.,c}/secret.key"},
		{"brace_concat_with_qmark", ".{?,a}/secret.key"},
	}

	e := secretEngine()
	baseCwd := "/home/tester/work"

	for _, tc := range attacks {
		t.Run(tc.name, func(t *testing.T) {
			if prefix, denied := inboxpolicy.PatternCheck(tc.pat); !denied {
				t.Fatalf("PatternCheck(%q) = (%q, false), want denied=true", tc.pat, prefix)
			}
			// End-to-end verification through Glob and Grep permission checks.
			for _, tool := range []string{"Glob", "Grep"} {
				key := "pattern"
				if tool == "Grep" {
					key = "glob"
				}
				payload, err := json.Marshal(map[string]string{key: tc.pat})
				if err != nil {
					t.Fatal(err)
				}
				if !e.RuntimePermissionSecretDeniedFor(inboxpolicy.OwnSteps{}, tool, payload, baseCwd) {
					t.Fatalf("RuntimePermissionSecretDeniedFor(%s, %q) allowed traversal glob", tool, tc.pat)
				}
			}
		})
	}

	// Safe globs with valid classes, ranges, POSIX alphanumeric classes, and braces stay allowed.
	safe := []string{
		"**/*.ts",
		"src/**/*.go",
		"src/[a-z][0-9]/file.go",
		"src/[A-Za-z0-9_-]/file.go",
		"src/[-a-z]/file.go",
		"src/[[:alpha:]]/file.go",
		"src/[[:digit:]]/file.go",
		"src/*.{ts,tsx}",
		"{src,lib}/**/*.go",
		"logs/0?/app.log",
		"docs/a?.md",
		"./src/main.go",
		"src/.../file.go",
	}
	for _, pat := range safe {
		if _, denied := inboxpolicy.PatternCheck(pat); denied {
			t.Fatalf("safe glob %q was unexpectedly denied", pat)
		}
	}
}

func TestRapidPatternCheckBlocksWildcardRangeAndBraceParentTraversal(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 4).Draw(rt, "kind")
		var seg string
		switch kind {
		case 0:
			// Any 2-char combination of '.' and '?'
			a := rapid.SampledFrom([]string{".", "?"}).Draw(rt, "a")
			b := rapid.SampledFrom([]string{".", "?"}).Draw(rt, "b")
			seg = a + b
		case 1:
			// Brace concatenation expanding to a 2-char [.?] segment
			alt := rapid.StringMatching(`[a-z]{1,4}`).Draw(rt, "alt")
			form := rapid.IntRange(0, 2).Draw(rt, "form")
			switch form {
			case 0:
				seg = ".{.," + alt + "}"
			case 1:
				seg = "{.," + alt + "}."
			default:
				seg = "{.," + alt + "}{?," + alt + "}"
			}
		case 2:
			// ASCII range spanning '.' (46): lo in ['+', '-', ','] (43..45), hi in ['0', '9', 'A', 'z'] (>=48)
			lo := rapid.SampledFrom([]byte{'+', ',', '-'}).Draw(rt, "lo")
			hi := rapid.SampledFrom([]byte{'0', '5', '9', 'A', 'z'}).Draw(rt, "hi")
			cls := "[" + string(lo) + "-" + string(hi) + "]"
			seg = cls + cls
		case 3:
			// POSIX leading ']' character class containing '.'
			extra := rapid.StringMatching(`[a-z]{0,3}`).Draw(rt, "extra")
			cls := "[]" + extra + ".]"
			seg = cls + cls
		default:
			// POSIX character class matching punctuation/printable
			posix := rapid.SampledFrom([]string{"[:punct:]", "[:graph:]", "[:print:]", "[:ascii:]"}).Draw(rt, "posix")
			seg = "[" + posix + "][" + posix + "]"
		}

		prefix := rapid.SampledFrom([]string{"", "src/", "a/b/"}).Draw(rt, "prefix")
		tail := rapid.SampledFrom([]string{".persona/secret.key", ".ssh/id_rsa", "secret.key"}).Draw(rt, "tail")
		pat := prefix + seg + "/" + tail
		if p, denied := inboxpolicy.PatternCheck(pat); !denied {
			rt.Fatalf("traversal pattern %q was not denied (prefix=%q)", pat, p)
		}

		// Safe alphanumeric character classes and extension braces must never be denied.
		dir := rapid.StringMatching(`[a-z]{2,6}`).Draw(rt, "dir")
		ext1 := rapid.StringMatching(`[a-z]{2,4}`).Draw(rt, "ext1")
		ext2 := rapid.StringMatching(`[a-z]{2,4}`).Draw(rt, "ext2")
		safePat := filepath.ToSlash(strings.Join([]string{dir, "[a-z][0-9]", "*." + "{" + ext1 + "," + ext2 + "}"}, "/"))
		if _, denied := inboxpolicy.PatternCheck(safePat); denied {
			rt.Fatalf("safe pattern %q was falsely denied", safePat)
		}
	})
}
