package shellread

import (
	"strings"
	"unicode/utf8"
)

const (
	maxJqFilterBytes = 8192
	maxJqFilterDepth = 32
)

// jqBlockedIdents lists jq/yq primitives that access external files, modules,
// or process environment variables. Field accesses (`.env`, `.load`) and object
// literal keys (`{env: .a}`) remain permitted. yq spells its file loaders as
// the operator family `load`, `load_?str`/`str_?load`, `load_?xml`/`xml_?load`,
// `load_?props`, and `load_?base64`, so every spelling is listed.
var jqBlockedIdents = map[string]bool{
	"import":      true,
	"include":     true,
	"module":      true,
	"env":         true,
	"strenv":      true,
	"envsubst":    true,
	"load":        true,
	"loadstr":     true,
	"load_str":    true,
	"strload":     true,
	"str_load":    true,
	"loadxml":     true,
	"load_xml":    true,
	"xmlload":     true,
	"xml_load":    true,
	"loadprops":   true,
	"load_props":  true,
	"loadbase64":  true,
	"load_base64": true,
	"eval":        true,
}

func isJqIdentStart(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_'
}

func isJqIdentPart(b byte) bool {
	return isJqIdentStart(b) || (b >= '0' && b <= '9')
}

// isSafeJqFilterExpr validates a read-only jq/yq filter expression.
// It allows rich everyday query syntax (if/then/elif/else/end, arithmetic,
// recursive descent `..`, string interpolation `\(...)`, try/catch, variables,
// reduce/foreach/def, and multiline filters up to maxJqFilterBytes) while
// blocking module loading (`import`/`include`/`module`/`::`), environment
// lookups (`env`/`$ENV`/`strenv`/`envsubst`), yq file loading (`load`/`eval`),
// NUL bytes, unbalanced delimiters, and accidental bare filename arguments.
func isSafeJqFilterExpr(expr string) bool {
	expr = strings.TrimSpace(expr)
	if expr == "" || len(expr) > maxJqFilterBytes || !utf8.ValidString(expr) {
		return false
	}
	if strings.ContainsRune(expr, 0) {
		return false
	}
	return scanJqSegment(expr, 0, len(expr), 0)
}

// isSafeYqFilterExpr additionally rejects update/assignment operators on yq queries.
func isSafeYqFilterExpr(expr string) bool {
	if !isSafeJqFilterExpr(expr) {
		return false
	}
	return scanYqNoAssignment(expr, 0, len(expr), 0)
}

func scanYqNoAssignment(s string, start, end, depth int) bool {
	if depth > maxJqFilterDepth {
		return false
	}
	for i := start; i < end; {
		b := s[i]
		if b == '"' {
			i++
			for i < end {
				c := s[i]
				if c == '\\' {
					if i+1 >= end {
						return false
					}
					if s[i+1] == '(' {
						innerStart := i + 2
						innerEnd, ok := findMatchingJqParen(s, innerStart, end)
						if !ok || !scanYqNoAssignment(s, innerStart, innerEnd, depth+1) {
							return false
						}
						i = innerEnd + 1
						continue
					}
					i += 2
					continue
				}
				if c == '"' {
					i++
					break
				}
				i++
			}
			continue
		}
		if b == '#' {
			for i < end && s[i] != '\n' {
				i++
			}
			continue
		}
		if b == '=' {
			prev := byte(0)
			if i > start {
				prev = s[i-1]
			}
			next := byte(0)
			if i+1 < end {
				next = s[i+1]
			}
			// Allow ==, !=, <=, >=; reject =, |=, //=, +=, -=, *=, /=, %=, ===, |==.
			if next == '=' {
				switch prev {
				case '=', '|', '+', '-', '*', '/', '%':
					return false
				}
				i += 2
				continue
			}
			if prev == '!' || prev == '<' || prev == '>' {
				i++
				continue
			}
			return false
		}
		i++
	}
	return true
}

func scanJqSegment(s string, start, end, depth int) bool {
	if depth > maxJqFilterDepth {
		return false
	}
	type jqFrame struct {
		open      byte
		expectKey bool
	}
	var stack []jqFrame
	clearObjKey := func() {
		if len(stack) > 0 && stack[len(stack)-1].open == '{' {
			stack[len(stack)-1].expectKey = false
		}
	}
	var prevKind byte // 0=none, '.'=dot, '$'=var, 'f'=field, 'i'=bare ident, 'o'=other
	hasToken := false
	for i := start; i < end; {
		b := s[i]
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			prevKind = 'o'
			i++
			continue
		}
		if b == '#' {
			for i < end && s[i] != '\n' {
				i++
			}
			prevKind = 'o'
			continue
		}
		if b < 0x20 || b == 0x7f {
			return false
		}
		hasToken = true
		switch {
		case b == '"':
			i++
			closed := false
			for i < end {
				c := s[i]
				if c == '\\' {
					if i+1 >= end {
						return false
					}
					if s[i+1] == '(' {
						// String interpolation `\(expr)`: validate inner expression recursively.
						innerStart := i + 2
						innerEnd, ok := findMatchingJqParen(s, innerStart, end)
						if !ok || !scanJqSegment(s, innerStart, innerEnd, depth+1) {
							return false
						}
						i = innerEnd + 1
						continue
					}
					i += 2
					continue
				}
				if c == '"' {
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return false
			}
			clearObjKey()
			prevKind = 'o'
		case b == '\'' || b == '`':
			return false
		case b == ':':
			if i+1 < end && s[i+1] == ':' {
				return false // reject `mod::fn`
			}
			clearObjKey()
			i++
			prevKind = 'o'
		case b == ',':
			if len(stack) > 0 && stack[len(stack)-1].open == '{' {
				stack[len(stack)-1].expectKey = true
			}
			i++
			prevKind = 'o'
		case b == '$':
			i++
			if i >= end || !isJqIdentStart(s[i]) {
				return false
			}
			idStart := i
			for i < end && isJqIdentPart(s[i]) {
				i++
			}
			if s[idStart:i] == "ENV" {
				return false
			}
			clearObjKey()
			prevKind = '$'
		case b == '.':
			if i+1 < end && s[i+1] == '.' {
				if i+2 < end && (s[i+2] == '.' || isJqIdentStart(s[i+2])) {
					return false // reject `...` and `.a..b`
				}
				clearObjKey()
				i += 2
				prevKind = 'o'
				continue
			}
			// Reject bare `<ident>.<ident>` (accidental filename like `keys.json` or `file.json`).
			if prevKind == 'i' {
				return false
			}
			clearObjKey()
			i++
			prevKind = '.'
		case isJqIdentStart(b):
			idStart := i
			for i < end && isJqIdentPart(s[i]) {
				i++
			}
			ident := s[idStart:i]
			isField := prevKind == '.'
			// Check whether ident is an object literal key (`{env: ...}`) or shorthand (`{id, env}`).
			inObjKeyPos := len(stack) > 0 && stack[len(stack)-1].open == '{' && stack[len(stack)-1].expectKey
			nextNonWS := i
			for nextNonWS < end && (s[nextNonWS] == ' ' || s[nextNonWS] == '\t' || s[nextNonWS] == '\n' || s[nextNonWS] == '\r') {
				nextNonWS++
			}
			isObjKey := false
			if inObjKeyPos && nextNonWS < end {
				switch s[nextNonWS] {
				case ':':
					isObjKey = !(nextNonWS+1 < end && s[nextNonWS+1] == ':')
				case ',', '}':
					isObjKey = true
				}
			}
			if !isField && !isObjKey && jqBlockedIdents[ident] {
				return false
			}
			// Reject bare filename-like `<ident>.<ident>` when not a field access.
			if !isField && prevKind != '$' && i < end && s[i] == '.' && i+1 < end && isJqIdentStart(s[i+1]) {
				return false
			}
			clearObjKey()
			if isField {
				prevKind = 'f'
			} else {
				prevKind = 'i'
			}
		case b == '(' || b == '[' || b == '{':
			if depth+len(stack)+1 > maxJqFilterDepth {
				return false
			}
			clearObjKey()
			stack = append(stack, jqFrame{open: b, expectKey: b == '{'})
			i++
			prevKind = 'o'
		case b == ')' || b == ']' || b == '}':
			if len(stack) == 0 {
				return false
			}
			open := stack[len(stack)-1].open
			if (b == ')' && open != '(') || (b == ']' && open != '[') || (b == '}' && open != '{') {
				return false
			}
			stack = stack[:len(stack)-1]
			clearObjKey()
			i++
			prevKind = 'o'
		default:
			clearObjKey()
			i++
			prevKind = 'o'
		}
	}
	return hasToken && len(stack) == 0
}

func findMatchingJqParen(s string, start, end int) (int, bool) {
	depth := 1
	for i := start; i < end; i++ {
		switch s[i] {
		case '#':
			for i < end && s[i] != '\n' {
				i++
			}
		case '"':
			i++
			for i < end {
				if s[i] == '\\' {
					if i+1 >= end {
						return 0, false
					}
					if s[i+1] == '(' {
						innerEnd, ok := findMatchingJqParen(s, i+2, end)
						if !ok {
							return 0, false
						}
						i = innerEnd + 1
						continue
					}
					i += 2
					continue
				}
				if s[i] == '"' {
					break
				}
				i++
			}
			if i >= end {
				return 0, false
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}
