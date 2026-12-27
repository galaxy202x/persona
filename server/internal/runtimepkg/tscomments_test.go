package runtimepkg

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestPackedTypeScript(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"comments go, lines and spaces stay", "// why\ntype A = { b?: string } // c\n  /**\n   * doc\n   */\n  let a: A<B<c> > = d as E\n",
			"\ntype A = { b?: string }\n\n\n\n  let a: A<B<c> > = d as E\n"},
		{"a comment between two words", "let a/* b */: c = d satisfies/**/e\n", "let a : c = d satisfies e\n"},
		{"what only looks like one", "const a = 'https://b' + `// ${c /* d */} // e` // f\nconst g = /\\/\\/[/*]/\n",
			"const a = 'https://b' + `// ${c } // e`\nconst g = /\\/\\/[/*]/\n"},
		{"what a program reads", "/// <reference types=\"a\" />\n// @ts-expect-error b\n/* @ts-ignore */ c()\n/** @jsxImportSource d */\n/* @license e */\n// @preserve f\n/*! g */\nconst h = /* @__PURE__ */ i() // j\n//# sourceMappingURL=k\n",
			"/// <reference types=\"a\" />\n// @ts-expect-error b\n/* @ts-ignore */ c()\n/** @jsxImportSource d */\n/* @license e */\n// @preserve f\n/*! g */\nconst h = /* @__PURE__ */ i()\n//# sourceMappingURL=k\n"},
		{"a template without an end", "const a = `b // c\n", "const a = `b // c\n"},
		{"a decorator, which the lexer does not know", "@a class B {} // c\n", "@a class B {} // c\n"},
	} {
		if got := string(packedTS("claude-code-plugin/hooks/a.ts", []byte(tc.src))); got != tc.want {
			t.Errorf("%s: %q packed as %q, want %q", tc.name, tc.src, got, tc.want)
		}
	}
	// A `/` that only a parser can read: the rest of the line could be taken for a comment.
	for src, safe := range map[string]bool{
		"log(done! / total, 'a/b', 'http://x') // y":    false,
		"log(a[0]! / total, 'a/b', 'http://x') // y":    false,
		"pct(usage.in / total, 'a/b', 'http://x') // y": false,
		"pct(usage?.of / total) // y":                   false,
		"if (raw) /[//]+$/.exec(raw) // y":              false,
		"pct(of / total, 'a/b', 'http://x') // y":       false,
		"a!! / b // y":                                 false,
		"!!/b/.test(c) // y":                           true,
		"export default /[/*]x/ /* z */ // y":          false,
		"let a: string[]\n/[/*]/.test(b) /* z */ // y": false,
		"a = b ||\n  /c/.test(d) // y":                 true,
		"{ a() } /b/.test(c) // y":                     false,
		"a = b as C<D> / e // y":                       false,
		"a = b / c / (d) // y":                         true,
		"a = !/b/.test(c) || !/d/ // y":                true,
		"return !/b/.test(c) // y":                     true,
		"return /b/.test(c) // y":                      true,
		"/b/.test(c) // y":                             true,
		"a = b[0] / c // y":                            true,
	} {
		want := strings.TrimSuffix(src, " // y")
		if !safe {
			want = src
		}
		if got := string(packedTS("a.ts", []byte(src))); got != want {
			t.Errorf("%q packed as %q, want %q", src, got, want)
		}
	}
	for _, rel := range []string{"claude-code-plugin/hooks/hooks.json", "claude-code-plugin/hooks/a.md", "a/b.d"} {
		if src := []byte("a // b\n"); !bytes.Equal(packedTS(rel, src), src) {
			t.Errorf("%s is no TypeScript and was changed", rel)
		}
	}
}

// Every TypeScript file of the assets is packed without its comments: one that falls back would be packed as it is without
// anyone noticing. Token for token, line for line, the packed file is the source.
func TestAssetsStripCleanly(t *testing.T) {
	root := filepath.Join("..", "..", "..", "integrations")
	if _, err := os.Stat(filepath.Join(root, "claude-code-plugin", "hooks", "hooks.json")); err != nil {
		t.Skipf("no integrations checkout beside server/: %v", err)
	}
	packed, err := PackedFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for name := range Assets {
		for _, f := range packed[name] {
			if filepath.Ext(f.Path) != ".ts" {
				continue
			}
			seen++
			src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f.Path)))
			if err != nil {
				t.Fatal(err)
			}
			if out, ok := stripTSComments(src); !ok || !bytes.Equal(out, f.Data) {
				t.Errorf("%s (%s): it could not be packed safely without its comments; for a `/` that can be read in two ways, put the value before it in a variable (tscomments.go)", f.Path, name)
			}
			if want, got := jsTokens(src), jsTokens(f.Data); !slices.Equal(want, got) {
				t.Errorf("%s: %d tokens and line breaks, packed %d", f.Path, len(want), len(got))
			}
			for n, line := range bytes.Split(f.Data, []byte("\n")) {
				if text := bytes.TrimSpace(line); bytes.HasPrefix(text, []byte("// ")) || bytes.HasPrefix(text, []byte("/**")) {
					t.Errorf("%s:%d: a comment is left: %s", f.Path, n+1, text)
				}
			}
		}
	}
	if seen == 0 {
		t.Fatal("no asset's TypeScript found")
	}
}

// Whatever stands around the comments of generated lines, each line keeps its code, to the letter, and its number.
func TestPackedTypeScriptKeepsEachLine(t *testing.T) {
	code := rapid.SampledFrom([]string{"", "a()", "  let b: C<D<e>> = f as g", "h = 'i // j' + \"/* k */\"", "l = /[/*]\\/\\// ; m?.n!", "o = `p // ${q} /* r */`",
		"type S = { t?: (u: v) => w | 'x' }", "class Z<A> { #b = 1 }", "c = d / e / f", "import type { G } from 'h'"})
	comment := rapid.SampledFrom([]string{"", " // i", "\t/* j */", " /* 'k */ // \"l", " // `m", " /* /n/ */"})
	above := rapid.SampledFrom([]string{"", "// o 'p\n", "/* q\n * r `s\n */\n", "  /** t */\n", "\n"})
	rapid.Check(t, func(t *rapid.T) {
		var src strings.Builder
		var want []string
		for range rapid.IntRange(1, 8).Draw(t, "lines") {
			over, line := above.Draw(t, "above"), code.Draw(t, "code")
			src.WriteString(over + line + comment.Draw(t, "comment") + "\n")
			want = append(append(want, make([]string, strings.Count(over, "\n"))...), line)
		}
		out, ok := stripTSComments([]byte(src.String()))
		if !ok {
			t.Fatalf("%q was packed as it is", src.String())
		}
		got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		for i := range got {
			got[i] = strings.TrimRight(got[i], " \t")
			if strings.TrimSpace(got[i]) == "" {
				got[i] = ""
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%q packed as %q, want the lines %q", src.String(), out, want)
		}
	})
}
