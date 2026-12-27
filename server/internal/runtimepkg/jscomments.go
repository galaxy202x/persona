package runtimepkg

import (
	"bytes"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/js"
)

// Comments and layout in a runtime's JavaScript are for the people reading integrations/, not for the runtime: every
// personad embeds the packages and every update sends them (TestDistBudget bounds them), so Generate packs a runtime
// package's .js and .mjs files without them (#28442). Only what stands between two tokens goes, so token for token the
// packed file is the one in integrations/, and SourcePosition leads a stack trace back. The Claude Code plugin's TypeScript
// loses its comments only (packedTS).
func packedJS(rel string, data []byte) []byte {
	if ext := path.Ext(rel); ext != ".js" && ext != ".mjs" {
		return data
	}
	if out, ok := joinedJS(data); ok {
		return out
	}
	out, _ := stripJSComments(data, true)
	return out
}

// joinedJS is src without its comments, the spaces and the line breaks that mean nothing. ok is false when src does not
// parse, or not to the same syntax tree after that.
func joinedJS(src []byte) (out []byte, ok bool) {
	head, body := splitHashbang(src)
	stripped, _, ok := withoutComments(body, true)
	if !ok {
		return src, false
	}
	joined, ok := joinLines(stripped)
	if len(head) == 0 {
		joined = bytes.TrimLeft(joined, "\n")
	}
	if !ok || !sameSyntax(body, joined) {
		return src, false
	}
	return append(append([]byte(nil), head...), joined...), true
}

// joinLines drops the line breaks of src that cannot end a statement, and all but one of several in a row. It keeps one
// next to a comment, one that starts src (a `#!` line may stand before it), and one between two tokens of which a reader
// would make another one.
func joinLines(src []byte) (out []byte, ok bool) {
	b := bytes.NewBuffer(make([]byte, 0, len(src)))
	last := js.CommentToken // of the last token written; a comment, which src may start with, keeps its line break
	broken := false
	ok = scanJS(src, func(tt js.TokenType, text []byte) {
		if tt == js.LineTerminatorToken {
			broken = true
			return
		}
		if broken && tt == js.WhitespaceToken {
			return
		}
		if broken && (isComment(last) || isComment(tt) || !goesOn(last) && !continues(tt) || keepsApart(last, b.Bytes(), text)) {
			b.WriteByte('\n')
		}
		broken = false
		b.Write(text)
		if tt != js.WhitespaceToken {
			last = tt
		}
	})
	if broken {
		b.WriteByte('\n')
	}
	return b.Bytes(), ok
}

// goesOn: no statement ends after a token of type tt, so a line break there means nothing. `++` and `--` may end one.
func goesOn(tt js.TokenType) bool {
	switch tt {
	case js.CloseBraceToken, js.CloseParenToken, js.CloseBracketToken, js.IncrToken, js.DecrToken:
		return false
	case js.TemplateStartToken, js.TemplateMiddleToken:
		return true
	}
	return js.IsPunctuator(tt)
}

// continues: no statement or class member starts with a token of type tt, so a line break before it means nothing. A
// closing `}` ends a statement with or without one.
func continues(tt js.TokenType) bool {
	switch tt {
	case js.CloseBraceToken, js.CloseParenToken, js.CloseBracketToken, js.CommaToken, js.ColonToken, js.QuestionToken, js.DotToken, js.OptChainToken,
		js.TemplateMiddleToken, js.TemplateEndToken, js.EqToken, js.EqEqToken, js.NotEqToken, js.EqEqEqToken, js.NotEqEqToken, js.AndToken, js.OrToken, js.NullishToken,
		js.BitAndToken, js.BitOrToken, js.BitXorToken, js.LtToken, js.LtEqToken, js.GtToken, js.GtEqToken:
		return true
	}
	return false
}

func isComment(tt js.TokenType) bool {
	return tt == js.CommentToken || tt == js.CommentLineTerminatorToken
}

// scanJS calls each with every token of src, comments, spaces and line breaks too. It tells the lexer where a `/` starts a
// regular expression, as withoutComments does; false when src does not lex.
func scanJS(src []byte, each func(tt js.TokenType, text []byte)) bool {
	l := js.NewLexer(parse.NewInputBytes(src))
	prev, prevText := js.ErrorToken, []byte(nil)
	for {
		tt, text := l.Next()
		if (tt == js.DivToken || tt == js.DivEqToken) && regexAfter(prev, prevText) {
			tt, text = l.RegExp()
		}
		if tt == js.ErrorToken {
			return l.Err() == io.EOF
		}
		each(tt, text)
		if tt != js.WhitespaceToken && tt != js.LineTerminatorToken && !isComment(tt) {
			prev, prevText = tt, text
		}
	}
}

// stripJSComments returns src without its `//` and `/* */` comments. Every line break stays; the spaces before a removed
// comment on its line go with it. A leading `#!` line stays, and so do `/*!`, `///`, `//#` and `//@` comments, comments
// naming @license, @preserve, @ts-…, @jsx… or __PURE__, and HTML-like comments (`<!--`, `-->`), which are code in a
// module. ok is false, and src comes back as it is, when src does not lex or parse, or when the stripped text does not
// parse to the same syntax tree as src. trimIndent also removes the spaces and tabs outside literals that no two tokens
// need to stay apart (keepsApart).
func stripJSComments(src []byte, trimIndent bool) (out []byte, ok bool) {
	head, body := splitHashbang(src)
	stripped, changed, ok := withoutComments(body, trimIndent)
	if !ok {
		return src, false
	}
	if !changed {
		return src, true
	}
	if !sameSyntax(body, stripped) {
		return src, false
	}
	return append(append([]byte(nil), head...), stripped...), true
}

// splitHashbang separates a leading `#!` line (kept as it is, line break excluded) from the code after it.
func splitHashbang(src []byte) (head, body []byte) {
	if !bytes.HasPrefix(src, []byte("#!")) {
		return nil, src
	}
	end := bytes.IndexAny(src, "\r\n")
	if end < 0 {
		return src, nil
	}
	return src[:end], src[end:]
}

// withoutComments drops the comments of src, telling the lexer where a `/` starts a regular expression the way a
// parser would (regexAfter). A guess that is wrong comes out in sameSyntax, which the caller runs on the result; for
// TypeScript, stripTSComments takes no guess.
func withoutComments(src []byte, trimIndent bool) (out []byte, changed, ok bool) {
	l := js.NewLexer(parse.NewInputBytes(src))
	var b bytes.Buffer
	b.Grow(len(src))
	prev, prevText := js.ErrorToken, []byte(nil)
	cut := false   // a comment went since the last token: spaces before the next line break go too
	space := false // and it sat between two tokens with nothing else apart them (`a/**/b`)
	var gap []byte // with trimIndent, the spaces since the last token, until the next one says whether they are needed
	for {
		tt, text := l.Next()
		switch tt {
		case js.ErrorToken:
			if l.Err() != io.EOF {
				return nil, false, false
			}
			if cut {
				trimTrailingSpace(&b)
			}
			return b.Bytes(), changed, true
		case js.DivToken, js.DivEqToken:
			if regexAfter(prev, prevText) {
				if tt, text = l.RegExp(); tt == js.ErrorToken {
					return nil, false, false
				}
			}
		case js.CommentToken, js.CommentLineTerminatorToken:
			b.Write(gap)
			gap = nil
			if !keptComment(text) {
				changed, cut = true, true
				if breaks := lineBreaks(text); len(breaks) > 0 {
					trimTrailingSpace(&b)
					b.Write(breaks)
					space = false
				} else if bytes.HasPrefix(text, []byte("/*")) && b.Len() > 0 && !endsInSpace(b.Bytes()) {
					space = true
				}
				continue
			}
			if space {
				b.WriteByte(' ')
			}
			cut, space = false, false
			b.Write(text) // a kept comment is no token: the `/` after it is read as after the token before it
			continue
		case js.LineTerminatorToken:
			b.Write(gap)
			gap = nil
			if cut {
				trimTrailingSpace(&b)
			}
			cut, space = false, false
			b.Write(text)
			continue
		case js.WhitespaceToken:
			data := b.Bytes()
			// These delimiters already separate tokens. Keep line terminators for ASI and the
			// original stack trace locations. sameSyntax still validates every packed script.
			if trimIndent && (len(data) == 0 || bytes.IndexByte([]byte("\r\n,;:([{"), data[len(data)-1]) >= 0) {
				trimmed := bytes.TrimLeft(text, " \t")
				changed = changed || len(trimmed) != len(text)
				text = trimmed
			}
			space = false // these spaces keep the tokens apart
			if !cut || !endsInSpace(b.Bytes()) {
				if trimIndent {
					gap = text
				} else {
					b.Write(text)
				}
			}
			continue
		}
		if len(gap) > 0 {
			if keepsApart(prev, b.Bytes(), text) {
				b.Write(gap)
			} else {
				changed = true
			}
			gap = nil
		}
		if space {
			b.WriteByte(' ')
		}
		cut, space = false, false
		b.Write(text)
		prev, prevText = tt, text
	}
}

// keepsApart reports whether next, written right after before (whose last token is of type prev), could be read as part
// of the same token as its end: two words, a word and a regular expression's flags, two signs that make another
// operator, or a pair some reader takes for a comment. Two signs always keep their space, needed or not.
func keepsApart(prev js.TokenType, before, next []byte) bool {
	if len(before) == 0 || len(next) == 0 {
		return false
	}
	last, first := before[len(before)-1], next[0]
	// a name can end in `}`: `\u{61}`
	if isWordByte(last) || js.IsIdentifierName(prev) || prev == js.PrivateIdentifierToken || prev == js.RegExpToken {
		return isWordByte(first) || first == '.'
	}
	const signs = "+-*/%<>=!&|^~?."
	return strings.IndexByte(signs, last) >= 0 && (strings.IndexByte(signs, first) >= 0 || last == '.' && isWordByte(first))
}

// isWordByte: c is part of a name, a number, a private name or a `\u` escape.
func isWordByte(c byte) bool {
	return c == '_' || c == '$' || c == '#' || c == '\\' || c >= 0x80 ||
		'0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// endsInSpace: data is empty or ends in a space, tab or line break, so nothing written next sticks to a token.
func endsInSpace(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	switch data[len(data)-1] {
	case ' ', '\t', '\v', '\f', '\n', '\r':
		return true
	}
	return false
}

// regexAfter reports whether a `/` after a token of type tt (js.ErrorToken: nothing before it) starts a regular
// expression rather than a division.
func regexAfter(tt js.TokenType, text []byte) bool {
	switch {
	case tt == js.ErrorToken, tt == js.TemplateStartToken, tt == js.TemplateMiddleToken:
		return true
	case tt == js.CloseParenToken, tt == js.CloseBracketToken, tt == js.IncrToken, tt == js.DecrToken:
		return false
	case js.IsPunctuator(tt), js.IsOperator(tt):
		return true // `}` included: a block's end comes before a statement far more often than an object literal's
	case js.IsIdentifierName(tt):
		return regexKeywords[string(text)]
	}
	return false // a string, number, template's end, regular expression or private name
}

// regexKeywords are the words after which an expression, so a regular expression, starts.
var regexKeywords = map[string]bool{
	"return": true, "typeof": true, "instanceof": true, "in": true, "of": true, "new": true, "delete": true,
	"void": true, "throw": true, "case": true, "do": true, "else": true, "yield": true, "await": true,
}

// keptComment: a comment packed as it is, since a licence asks for it or a program reads it (stripJSComments says which).
func keptComment(text []byte) bool {
	if !bytes.HasPrefix(text, []byte("//")) && !bytes.HasPrefix(text, []byte("/*")) {
		return true // HTML-like
	}
	return slices.ContainsFunc([]string{"/*!", "///", "//#", "//@"}, func(start string) bool { return bytes.HasPrefix(text, []byte(start)) }) ||
		slices.ContainsFunc([]string{"@license", "@preserve", "@ts-", "@jsx", "__PURE__"}, func(mark string) bool { return bytes.Contains(text, []byte(mark)) })
}

// lineBreaks is the line terminators in a block comment, in order: what keeps line numbers, and automatic semicolon
// insertion, as they were.
func lineBreaks(comment []byte) []byte {
	var out []byte
	for i := 0; i < len(comment); i++ {
		switch {
		case comment[i] == '\n' || comment[i] == '\r':
			out = append(out, comment[i])
		case bytes.HasPrefix(comment[i:], []byte(" ")) || bytes.HasPrefix(comment[i:], []byte(" ")):
			out = append(out, comment[i:i+3]...)
			i += 2
		}
	}
	return out
}

// trimTrailingSpace drops the spaces and tabs at the end of b, which only whitespace tokens put there.
func trimTrailingSpace(b *bytes.Buffer) {
	data := b.Bytes()
	n := len(data)
	for n > 0 && (data[n-1] == ' ' || data[n-1] == '\t' || data[n-1] == '\v' || data[n-1] == '\f') {
		n--
	}
	b.Truncate(n)
}

// sameSyntax reports whether a and b both parse and print the same syntax tree. Comments are not in the tree, so a and b
// differing only in comments print the same; any other difference, or a parse error, prints differently.
func sameSyntax(a, b []byte) bool {
	ta, err := js.Parse(parse.NewInputBytes(a), js.Options{})
	if err != nil {
		return false
	}
	tb, err := js.Parse(parse.NewInputBytes(b), js.Options{})
	if err != nil {
		return false
	}
	return ta.JSString() == tb.JSString()
}
