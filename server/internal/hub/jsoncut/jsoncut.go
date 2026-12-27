// Package jsoncut walks JSON that json.Valid has passed, a byte at a time: where a string, a value or a run of
// whitespace ends, and whether encoding/json would write it as it is. The hub cuts every manager's answer with it
// before merging a list, so the bytes of an answer are read here more often than anywhere else in a merge.
//
//persona:layer library
package jsoncut

// Value is the end of the value at b[i] and whether encoding/json writes it as it is: compact, and no string in it
// with something it escapes.
func Value(b []byte, i int) (int, bool) {
	switch b[i] {
	case '"':
		end, _, encodes := String(b, i)
		return end, !encodes
	case '{', '[':
		asIs := true
		depth := 0
		for i < len(b) {
			switch b[i] {
			case '"':
				end, _, encodes := String(b, i)
				if encodes {
					asIs = false
				}
				i = end
				continue
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return i + 1, asIs
				}
			case ' ', '\t', '\n', '\r':
				asIs = false
			}
			i++
		}
		return i, asIs
	default: // a number, true, false or null
		for i < len(b) {
			switch b[i] {
			case ',', '}', ']', ' ', '\t', '\n', '\r':
				return i, true
			}
			i++
		}
		return i, true
	}
}

// String: b[i] is '"'. It returns the index after the closing quote, whether the string has an escape, and whether
// encoding/json would change it: '<', '>', '&' (escaped for HTML), U+2028 or U+2029 (escaped always). A string b
// does not close ends at len(b) or just past it.
func String(b []byte, i int) (end int, escaped, encodes bool) {
	for i++; i < len(b); i++ {
		c := b[i]
		if !stringStops[c] { // nearly every byte of an answer: one lookup, not a switch's comparisons
			continue
		}
		switch c {
		case '\\':
			escaped = true
			i++
		case '"':
			return i + 1, escaped, encodes
		case '<', '>', '&':
			encodes = true
		case 0xe2: // U+2028 and U+2029 are E2 80 A8 and E2 80 A9
			if i+2 < len(b) && b[i+1] == 0x80 && b[i+2]&^1 == 0xa8 {
				encodes = true
			}
		}
	}
	return i, escaped, encodes
}

// stringStops are the bytes of a string that String looks at; it passes every other one. Never written.
var stringStops = [256]bool{'\\': true, '"': true, '<': true, '>': true, '&': true, 0xe2: true}

// WS is the index of the first byte at or after b[i] that is not JSON whitespace.
func WS(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

// TopLevelValue is where the value of key is in the JSON object b: b[from:to]. Not ok when b is no object, has no such
// member, or ends before it is read that far. A merge's own bytes are valid JSON, but when no manager answered with an
// object the default's answer goes on as it is (writeDecoded), whatever its bytes: a valid member always has more of
// the object after it, so a key, ':' or value that reaches the end of b is no member.
func TopLevelValue(b []byte, key string) (from, to int, ok bool) {
	i := WS(b, 0)
	if i >= len(b) || b[i] != '{' {
		return 0, 0, false
	}
	for i = WS(b, i+1); i < len(b) && b[i] == '"'; {
		ke, _, _ := String(b, i) // len(b) or more when the string does not end before b does
		colon := WS(b, ke)
		if colon >= len(b) || b[colon] != ':' {
			return 0, 0, false
		}
		v := WS(b, colon+1)
		if v >= len(b) {
			return 0, 0, false
		}
		ve, _ := Value(b, v)
		if ve >= len(b) {
			return 0, 0, false
		}
		if string(b[i+1:ke-1]) == key {
			return v, ve, true
		}
		if i = WS(b, ve); i < len(b) && b[i] == ',' {
			i = WS(b, i+1)
		}
	}
	return 0, 0, false
}
