package runtimepkg

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/js"
	"pgregory.net/rapid"
)

func TestStripJSComments(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"line comments, line breaks kept", "const a = 1 // one\n// alone\nconst b = 2\n", "const a = 1\n\nconst b = 2\n"},
		{"block comment keeps its line breaks", "f(1)\n  /**\n   * doc\n   */\nf(2)\n", "f(1)\n\n\n\nf(2)\n"},
		{"inline block comment keeps tokens apart", "const x = a/**/+b\nfunction f() { return/* c */x }", "const x = a +b\nfunction f() { return x }"},
		{"strings", "const s = '// not' + \"/* not */\" // yes\n", "const s = '// not' + \"/* not */\"\n"},
		{"templates", "const t = `// not ${a /* yes */ + `/* not ${b}*/`} // not` // yes\n", "const t = `// not ${a + `/* not ${b}*/`} // not`\n"},
		{"regular expressions", "const r = /\\/\\/ not/.test(s) && /[/*]/.exec(s) // yes\n", "const r = /\\/\\/ not/.test(s) && /[/*]/.exec(s)\n"},
		{"division before a comment", "const q = a / b // yes\nconst p = (a) / 2 /* yes */\n", "const q = a / b\nconst p = (a) / 2\n"},
		{"regex after keywords and punctuation", "function f(s) { return /\\/\\//.test(s) } // yes\nx = [1, /a\\/\\//]\n", "function f(s) { return /\\/\\//.test(s) }\nx = [1, /a\\/\\//]\n"},
		{"regex in a template expression", "const t = `${/\\/\\//.source}` // yes\n", "const t = `${/\\/\\//.source}`\n"},
		{"kept comments", "/*! keep */\n/* @license keep */\n// @preserve keep\n// drop\n", "/*! keep */\n/* @license keep */\n// @preserve keep\n\n"},
		{"hashbang", "#!/usr/bin/env node\n// drop\nrun()\n", "#!/usr/bin/env node\n\nrun()\n"},
		{"automatic semicolons stay", "function f() {\n  return /*\n  */ 1\n}\n", "function f() {\n  return\n1\n}\n"},
		{"nothing to strip", "export const a = 1\n", "export const a = 1\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := stripJSComments([]byte(tc.src), false)
			if !ok || string(got) != tc.want {
				t.Fatalf("stripJSComments(%q) = %q, %v; want %q, true", tc.src, got, ok, tc.want)
			}
			if bytes.Count(got, []byte("\n")) != bytes.Count([]byte(tc.src), []byte("\n")) {
				t.Fatalf("line count changed: %q -> %q", tc.src, got)
			}
		})
	}
}

// HTML-like comments are code in a module, yet the parser stripJSComments checks with takes them for comments: they
// must never be removed.
func TestStripJSCommentsKeepsHTMLLikeComments(t *testing.T) {
	src := "x = 1\n--> not a comment in a module\n<!-- nor this\n// drop\n"
	got, ok := stripJSComments([]byte(src), false)
	if !ok || !bytes.Contains(got, []byte("--> not a comment in a module")) || !bytes.Contains(got, []byte("<!-- nor this")) || bytes.Contains(got, []byte("drop")) {
		t.Fatalf("stripJSComments(%q) = %q, %v", src, got, ok)
	}
}

// A file that does not parse, or whose stripped text would not parse to the same tree, is packed as it is.
func TestStripJSCommentsFallsBack(t *testing.T) {
	for _, src := range []string{
		"const a = // drop\n", // does not parse
		"`unterminated // template\n",
		"const s = '// unterminated\n",
	} {
		got, ok := stripJSComments([]byte(src), false)
		if ok || string(got) != src {
			t.Fatalf("stripJSComments(%q) = %q, %v; want it unchanged and false", src, got, ok)
		}
	}
	if sameSyntax([]byte("a.b(1)"), []byte("a.c(1)")) || !sameSyntax([]byte("a.b(1) // x"), []byte("a.b(1)")) {
		t.Fatal("sameSyntax must tell code apart and ignore comments")
	}
}

func TestPackedJSOnlyTouchesJavaScript(t *testing.T) {
	for _, rel := range []string{"pi/package.json", "dsh/README.md", "x/notes.txt"} {
		data := []byte("// not code\n")
		if got := packedJS(rel, data); !bytes.Equal(got, data) {
			t.Fatalf("packedJS(%s) changed %q to %q", rel, data, got)
		}
	}
	if got := packedJS("pi/lib/a.mjs", []byte("run() // drop\n")); string(got) != "run()\n" {
		t.Fatalf("packedJS(.mjs) = %q", got)
	}
}

// Every JavaScript file of the runtime packages in integrations/ is packed without its comments and with its lines joined:
// a file that falls back would be packed as it is without anyone noticing, and the budget (TestDistBudget) would carry it.
// Token for token the packed file is the source, and each token is found again there.
func TestRuntimePackagesStripCleanly(t *testing.T) {
	root := filepath.Join("..", "..", "..", "integrations")
	if _, err := os.Stat(filepath.Join(root, "runtime-sdk", "package.json")); err != nil {
		t.Skipf("no integrations checkout beside server/: %v", err)
	}
	seen := map[string]bool{}
	for name, patterns := range Packages {
		for _, pattern := range patterns {
			matches, err := matchPattern(root, pattern)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range matches {
				if ext := filepath.Ext(m); seen[m] || (ext != ".js" && ext != ".mjs") {
					continue
				}
				seen[m] = true
				data, err := os.ReadFile(m)
				if err != nil {
					t.Fatal(err)
				}
				out, ok := joinedJS(data)
				if !ok {
					t.Errorf("%s (%s): it could not be packed safely without its comments and layout; see jscomments.go", m, name)
					continue
				}
				if want, got := withoutBreaks(jsTokens(data)), withoutBreaks(jsTokens(out)); !slices.Equal(want, got) {
					t.Errorf("%s: %d tokens, packed %d", m, len(want), len(got))
				}
				checkSourcePositions(t, m, data, out)
			}
		}
	}
	if len(seen) == 0 {
		t.Fatal("no runtime package JavaScript found")
	}
}

func TestPackedRuntimeIndentation(t *testing.T) {
	src := []byte("#!/usr/bin/env node\n/*! keep */\n  const value = `a\n  b`\n\n\tread(value) // drop\n")
	want := "#!/usr/bin/env node\n/*! keep */\nconst value=`a\n  b`\nread(value)\n"
	for _, rel := range []string{"antigravity/lib/runtime.js", "antigravity/companion.mjs", "runtime-sdk/index.js"} {
		if got := packedJS(rel, src); string(got) != want {
			t.Fatalf("packed %s = %q, want %q", rel, got, want)
		}
	}
}

func TestPackedRuntimeLines(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"after what goes on", "f({\n  a: 1,\n  b: [\n    2,\n  ],\n});\ng();\n", "f({a:1,b:[2,],});g();\n"},
		{"before what continues", "x = a\n  ? b\n  : c\n    .d()\n    ?.e\ny = a\n  && b\n  || c\n", "x=a?b:c\n.d()?.e\ny=a&&b||c\n"},
		{"a statement's end stays", "const a = 1\nlet b = {}\nf()\n(b)\n", "const a=1\nlet b={}\nf()\n(b)\n"},
		{"restricted words", "function f() {\n  return\n  a\n}\nfor (;;) {\n  break\n  b\n}\n", "function f(){return\na}\nfor(;;){break\nb}\n"},
		{"the start of the file", "// drop\n\n// drop\nrun()\n", "run()\n"},
		{"after a hashbang", "#!/usr/bin/env node\n// drop\n\nrun()\n", "#!/usr/bin/env node\nrun()\n"},
		{"steps", "a\n++b\nc = d++\ne\n", "a\n++b\nc=d++\ne\n"},
		{"class members", "class A {\n  a = 1\n  b\n  ['c'] = 2\n  static d\n  e() {}\n}\n", "class A{a=1\nb\n['c']=2\nstatic d\ne(){}}\n"},
		{"a number before or after a dot", "x = a\n.5\ny = 1\n.toFixed()\nz = b ?\n.5 : 1\n", "x=a\n.5\ny=1\n.toFixed()\nz=b?\n.5:1\n"},
		{"signs that would join", "x = a -\n-b\ny = a +\n++b\nz = a <\n!--b\n", "x=a-\n-b\ny=a+\n++b\nz=a<\n!--b\n"},
		{"templates", "x = `a\n  ${\n  b\n  }\n  c`\n", "x=`a\n  ${b}\n  c`\n"},
		{"kept comments", "f(1,\n  /*! keep */\n  2,\n  // @preserve keep\n  3)\n", "f(1,\n/*! keep */\n2,\n// @preserve keep\n3)\n"},
		{"HTML-like comments", "x = 1;\n--> keep\ny = 2;\n", "x=1;\n--> keep\ny=2;\n"},
		{"other line breaks", "f(\r\n  1,\u2028  2)\r\n\r\ng()\u2029", "f(1,2)\ng()\n"},
		{"empty statements", "if (a);\nelse;\nfor (;;)\n  ;\n", "if(a);else;for(;;)\n;\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := joinedJS([]byte(tc.src))
			if !ok || string(got) != tc.want {
				t.Fatalf("%q packed as %q, %t; want %q", tc.src, got, ok, tc.want)
			}
			checkSourcePositions(t, tc.name, []byte(tc.src), got)
		})
	}
}

// A script whose tokens would read differently without a space is packed with its lines and its space: the lexer takes the
// `/` after `if (x)` for a division, and the syntax tree tells.
func TestPackedRuntimeFallsBackToItsLines(t *testing.T) {
	src := "if (x) /a,  b/.test(y)\nf(\n  1,\n)\n"
	if out, ok := joinedJS([]byte(src)); ok || string(out) != src {
		t.Errorf("joined as %q, %t", out, ok)
	}
	if out := string(packedJS("pi/lib/a.js", []byte(src))); !strings.Contains(out, "/a,  b/") || strings.Count(out, "\n") != strings.Count(src, "\n") {
		t.Errorf("packed as %q", out)
	}
}

// Places by hand, in the units that Node counts: a carriage return and U+2028 end a line too, and an emoji is two columns.
func TestSourcePosition(t *testing.T) {
	src := "#!/usr/bin/env node\n// drop\r\nconst a = '\U0001F600'\r\n\r\nf(a,\u2028  /* drop */ `x\ny`,\r  b.c)\n"
	packed := "#!/usr/bin/env node\nconst a='\U0001F600'\nf(a,`x\ny`,b.c)\n"
	if got := string(packedJS("pi/lib/a.js", []byte(src))); got != packed {
		t.Fatalf("packed as %q", got)
	}
	for _, tc := range []struct {
		line, column int
		want         place
	}{
		{1, 3, place{1, 3, "#!/usr/bin/env node"}},
		{2, 7, place{3, 7, "const a = '\U0001F600'"}},   // a
		{2, 12, place{3, 14, "const a = '\U0001F600'"}}, // the quote after the emoji
		{3, 1, place{5, 1, "f(a,"}},                     // f
		{3, 5, place{6, 14, "/* drop */ `x"}},           // the template
		{4, 1, place{7, 1, "y`,"}},                      // its second line
		{4, 6, place{8, 5, "b.c)"}},                     // c
	} {
		if got, ok := sourcePlace([]byte(src), []byte(packed), tc.line, tc.column); !ok || got != tc.want {
			t.Errorf("%d:%d: %+v, %t; want %+v", tc.line, tc.column, got, ok, tc.want)
		}
	}
	for name, tc := range map[string]struct {
		src, packed  string
		line, column int
	}{
		"no such line":        {src, packed, 9, 1},
		"no such column":      {src, packed, 3, 99},
		"column zero":         {src, packed, 3, 0},
		"a token more":        {src + "g\n", packed, 3, 1},
		"another token":       {strings.Replace(src, "b.c", "b.d", 1), packed, 4, 6},
		"it is no JavaScript": {"'\n" + src, "'\n" + packed, 4, 1},
	} {
		if got, ok := sourcePlace([]byte(tc.src), []byte(tc.packed), tc.line, tc.column); ok {
			t.Errorf("%s: found %+v", name, got)
		}
	}
	long := strings.Repeat("a;", 5000) + "b;" + strings.Repeat("c;", 5000)
	if got, ok := sourcePlace([]byte(long), []byte(long), 1, 10001); !ok || got.column != 10001 || len(got.text) != 2*placeText || !strings.Contains(got.text, "a;b;c;") {
		t.Errorf("in a long line: %+v, %t", got, ok)
	}
}

// checkSourcePositions looks up some tokens of packed, at their first and at their last byte.
func checkSourcePositions(t testing.TB, name string, src, packed []byte) {
	t.Helper()
	from, fromOK := tokenStarts(packed)
	to, toOK := tokenStarts(src)
	if !fromOK || !toOK || len(from) != len(to) {
		t.Errorf("%s: %d tokens packed of %d", name, len(from), len(to))
		return
	}
	step := 1 + len(from)/10 // each look reads the file again
	for i := 0; i < len(from); i += step {
		if from[i].text == "" {
			continue // no `#!` line
		}
		for _, in := range []int{0, len(from[i].text) - 1} {
			if !utf8.RuneStart(from[i].text[in]) {
				continue
			}
			at, want := placeOf(packed, from[i].offset+in), placeOf(src, to[i].offset+in)
			if got, ok := sourcePlace(src, packed, at.line, at.column); !ok || got != want {
				t.Errorf("%s: %q at %d:%d is said to come from %+v (%t), not from %+v", name, from[i].text, at.line, at.column, got, ok, want)
				return
			}
		}
	}
}

func TestPackedRuntimeSpacing(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"operators and blocks", "if (a && b !== 1) { c = d ? e : f } else { g += 2 }\n", "if(a&&b!==1){c=d?e:f}else{g+=2}\n"},
		{"words stay apart", "export async function f() { return await new X(typeof a) }\n", "export async function f(){return await new X(typeof a)}\n"},
		{"strings and templates need no space", "f = 'a' in b ? typeof 'c' : `d ${ e } f` in g\n", "f='a'in b?typeof'c':`d ${e} f`in g\n"},
		{"text in literals stays", "f('a  =  b', `c  +  ${d + 1}  e`)\n", "f('a  =  b',`c  +  ${d+1}  e`)\n"},
		{"signs that would join", "x = a + +b - -c + ++d - --e\n", "x=a+ +b- -c+ ++d- --e\n"},
		{"a regular expression's flags", "x = /a/ in b\ny = /a/g in b\n", "x= /a/ in b\ny= /a/g in b\n"},
		{"division by a regular expression", "x = a / /b/.c\n", "x=a/ /b/.c\n"},
		{"comment look-alikes", "x = a < ! --b\ny = a-- > b\n", "x=a< ! --b\ny=a-- >b\n"},
		{"a number before a dot", "x = 1 .toFixed()\ny = a ? .5 : b\n", "x=1 .toFixed()\ny=a? .5:b\n"},
		{"private names", "class A { static #a = 1; b(c) { return #a in c } }\n", "class A{static #a=1;b(c){return #a in c}}\n"},
		{"a name that ends in an escape", "let \\u{61} = \\u{62} in x ? \\u{63} .d : 1\n", "let \\u{61}=\\u{62} in x?\\u{63} .d:1\n"},
		{"names outside ASCII", "let \u00e9 = \u00fc in x\n", "let \u00e9=\u00fc in x\n"},
		{"line breaks stay", "let a = b\n  ++c\n", "let a=b\n++c\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := packedJS("antigravity/lib/runtime.js", []byte(tc.src)); string(got) != tc.want {
				t.Fatalf("packed %q = %q, want %q", tc.src, got, tc.want)
			}
		})
	}
}

func withoutBreaks(tokens []string) []string {
	return slices.DeleteFunc(tokens, func(token string) bool { return token == "line break" })
}

// jsTokens reads src the way the packer does, without spaces and dropped comments; line breaks count one by one.
func jsTokens(src []byte) (found []string) {
	l := js.NewLexer(parse.NewInputBytes(append([]byte(nil), src...)))
	prev, prevText := js.ErrorToken, []byte(nil)
	for {
		tt, text := l.Next()
		if (tt == js.DivToken || tt == js.DivEqToken) && regexAfter(prev, prevText) {
			tt, text = l.RegExp()
		}
		switch tt {
		case js.ErrorToken:
			return append(found, "end: "+l.Err().Error())
		case js.WhitespaceToken:
			continue
		case js.LineTerminatorToken, js.CommentToken, js.CommentLineTerminatorToken:
			if tt != js.LineTerminatorToken && keptComment(text) {
				found = append(found, "kept "+string(text))
			}
			for range bytes.Count(text, []byte("\n")) {
				found = append(found, "line break")
			}
			continue
		}
		found = append(found, tt.String()+" "+string(text))
		prev, prevText = tt, append([]byte(nil), text...)
	}
}

// Whatever two tokens meet, the space between them only goes when a reader still finds the same two.
func TestPackedRuntimeSpacingKeepsTokensApart(t *testing.T) {
	tokens := strings.Fields("a $b _c #d \u00e9 \\u{61} in of return 1 .5 1.5 0x1f 1n 's' \"s\" `t` { } ( ) [ ] ; , : ? ?. ?? ... . " +
		"+ - * / % ** ++ -- += -= *= /= < > <= >= << >> >>> == != === !== & | ^ ! ~ && || &&= ||= ??= = =>")
	dropped := 0
	for _, a := range tokens {
		for _, b := range tokens {
			src := []byte("x\n" + a + " " + b + "\n")
			want := jsTokens(src)
			out, _, ok := withoutComments(src, true)
			if !ok {
				continue // the pair does not lex: `/` with nothing to end the regular expression
			}
			if got := jsTokens(out); !slices.Equal(want, got) {
				t.Errorf("%q packed as %q reads %q, want %q", src, out, got, want)
			}
			if len(out) < len(src) {
				dropped++
			}
		}
	}
	if dropped < len(tokens) {
		t.Fatalf("only %d of the pairs lost their space", dropped)
	}
}

// The same for whole runs of generated tokens, with comments, tabs and line breaks between them.
func TestPackedRuntimeSpacingKeepsGeneratedTokens(t *testing.T) {
	token := rapid.OneOf(
		rapid.StringMatching(`[a-zA-Z_$\x{e0}-\x{f6}\x{4e00}-\x{4e20}][a-z0-9_$\x{e0}-\x{f6}]{0,4}`),
		rapid.StringMatching(`#[a-z]{1,3}|(\\u\{6[1-9]\}|\\u006[1-9]){1,2}[a-z]?`),
		rapid.StringMatching(`[1-9][0-9]{0,2}n?|[0-9]?\.[0-9]{1,2}|[1-9]\.|0x[0-9a-f]{1,3}|[1-9]e[+-]?[1-9]`),
		rapid.StringMatching("'[a-z =/*]{0,6}'|\"[a-z +/*]{0,6}\"|`[a-z =/*]{0,6}`"),
		rapid.StringMatching(`/[a-z =+][a-z =+]{0,4}/[gimsuy]{0,2}`),
		rapid.SampledFrom(strings.Fields("{ } ( ) [ ] ; , : ? ?. ?? ... . + - * / % ** ++ -- += -= *= /= < > <= >= << >> >>> == != === !== & | ^ ! ~ && || &&= ||= ??= = => in of return typeof")),
	)
	gap := rapid.SampledFrom([]string{" ", "  ", "\t", " \t ", " /* c */", " /* c */ ", " /* c\n */ ", " /*! k */ ", " // c\n  ", "\n", " \n\t", "\r\n "})
	rapid.Check(t, func(t *rapid.T) {
		var src strings.Builder
		for range rapid.IntRange(2, 14).Draw(t, "tokens") {
			src.WriteString(token.Draw(t, "token"))
			src.WriteString(gap.Draw(t, "gap"))
		}
		out, _, ok := withoutComments([]byte(src.String()), true)
		if !ok {
			t.Skip("does not lex")
		}
		if want, got := jsTokens([]byte(src.String())), jsTokens(out); !slices.Equal(want, got) {
			t.Fatalf("%q packed as %q reads %q, want %q", src.String(), out, got, want)
		}
	})
}

// Generated programs keep their syntax tree, and none has to fall back to being packed as it is.
func TestPackedRuntimeSpacingKeepsGeneratedPrograms(t *testing.T) {
	gap := rapid.SampledFrom([]string{" ", "  ", "\t", " /* c */", " /* c */ ", "\n", " // c\n\t", "\n\n"})
	name := rapid.StringMatching(`v[0-9a-z]{0,2}|\$v|_v|\x{e9}v|\\u\{7[0-9]\}|\\u0076x`)
	rapid.Check(t, func(t *rapid.T) {
		join := func(parts ...string) string {
			var b strings.Builder
			for i, part := range parts {
				if i > 0 {
					b.WriteString(gap.Draw(t, "gap"))
				}
				b.WriteString(part)
			}
			return b.String()
		}
		id := func() string { return name.Draw(t, "name") }
		var expr func(depth int) string
		operand := func(depth int) string {
			switch kind := rapid.IntRange(0, 13).Draw(t, "operand"); {
			case kind == 0:
				return rapid.SampledFrom([]string{"1", "1.5", ".5", "2.", "0x1f", "3n", "1e+2"}).Draw(t, "number")
			case kind == 1:
				return rapid.SampledFrom([]string{"'a  =  b'", `"c /* d */ e"`, "'// f'"}).Draw(t, "string")
			case kind == 2:
				return rapid.SampledFrom([]string{"/a  = b/", "/[/ ]+ c/g", `/\/ \/ d/iu`}).Draw(t, "regular expression")
			case kind == 3 && depth > 0:
				return "`g  ${" + join("", expr(depth-1), "") + "}  // h`"
			case kind == 4 && depth > 0:
				return join("(", expr(depth-1), ")")
			case kind == 5 && depth > 0:
				return join("[", expr(depth-1), ",", "...", id(), "]")
			case kind == 6 && depth > 0:
				return join("(", "{", id(), ":", expr(depth-1), ",", "[", id(), "]", ":", "1", "}", ")")
			case kind == 7 && depth > 0:
				return join(id(), "(", expr(depth-1), ",", id(), ")")
			case kind == 8:
				return join(id(), rapid.SampledFrom([]string{".", "?."}).Draw(t, "member"), id())
			case kind == 9:
				return join("new", id(), "(", ")")
			case kind == 10 && depth > 0:
				return join("(", "(", id(), ") =>", "{", "return", expr(depth-1), ";", "}", ")") // nor there
			case kind == 11:
				return join("1", ".", id())
			}
			return id()
		}
		expr = func(depth int) string {
			switch kind := rapid.IntRange(0, 6).Draw(t, "expression"); {
			case kind == 0:
				return join(rapid.SampledFrom([]string{"+", "-", "!", "~", "typeof", "void", "delete"}).Draw(t, "sign"), operand(depth))
			case kind == 1:
				return join(rapid.SampledFrom([]string{"++", "--"}).Draw(t, "step"), id())
			case kind == 2:
				return id() + " " + rapid.SampledFrom([]string{"++", "--"}).Draw(t, "step") // no line break may stand there
			case kind == 3 && depth > 0:
				op := rapid.SampledFrom(strings.Fields("+ - * / % < > <= >= << >> >>> == != === !== & | ^ && || in instanceof")).Draw(t, "operator")
				return join("(", expr(depth-1), op, expr(depth-1), ")")
			case kind == 4 && depth > 0:
				return join("(", expr(depth-1), "?", expr(depth-1), ":", expr(depth-1), ")")
			case kind == 5:
				return join(operand(depth), rapid.SampledFrom([]string{"**", "??"}).Draw(t, "operator"), operand(depth))
			}
			return operand(depth)
		}
		var src strings.Builder
		for range rapid.IntRange(1, 3).Draw(t, "statements") {
			src.WriteString(join(rapid.SampledFrom([]string{"var x =", "x =", "x +=", "if ( x ) x =", "for ( const x of y ) x ="}).Draw(t, "statement"), expr(3), ";"))
			src.WriteString(rapid.SampledFrom([]string{"\n", " // c\n  ", "\n\t"}).Draw(t, "end"))
		}
		if _, ok := stripJSComments([]byte(src.String()), false); !ok {
			t.Skip("the parser does not take it")
		}
		out, ok := stripJSComments([]byte(src.String()), true)
		if !ok || !sameSyntax([]byte(src.String()), out) {
			t.Fatalf("%q was packed as it is", src.String())
		}
		if want, got := jsTokens([]byte(src.String())), jsTokens(out); !slices.Equal(want, got) {
			t.Fatalf("%q packed as %q reads %q, want %q", src.String(), out, got, want)
		}
		joined, ok := joinedJS([]byte(src.String()))
		if !ok {
			t.Fatalf("the lines of %q were not joined", src.String())
		}
		if want, got := withoutBreaks(jsTokens([]byte(src.String()))), withoutBreaks(jsTokens(joined)); !slices.Equal(want, got) {
			t.Fatalf("%q packed as %q reads %q, want %q", src.String(), joined, got, want)
		}
	})
}

func TestPackedRuntimeSeparatorsPreserveSyntax(t *testing.T) {
	src := []byte("const x = { a: [ 1, 2], b: 'a, b' }; f( x, /, /.test('a, '))\nfunction g() { return\n  [ 1 ] }\n")
	got := packedJS("antigravity/lib/runtime.js", src)
	if !sameSyntax(src, got) || !bytes.Contains(got, []byte("{a:[1,2],b:'a, b'")) || !bytes.Contains(got, []byte("return\n[")) {
		t.Fatalf("unexpected packed runtime: %s", got)
	}
}
