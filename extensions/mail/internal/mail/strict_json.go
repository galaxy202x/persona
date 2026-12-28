package mail

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode"
	"unicode/utf8"
)

const (
	maxStrictJSONDepth  = 128
	maxStrictJSONTokens = 250_000
	maxCanonicalBytes   = 1 << 20
)

// DecodeStrictJSON decodes a single JSON value from data into dst.
// It rejects empty input, top-level null, duplicate object keys at any depth,
// excessive nesting depth or token count, and trailing non-whitespace tokens.
// When disallowUnknown is true, unknown struct fields and Unicode SimpleFold
// case-colliding duplicate object keys are also rejected.
func DecodeStrictJSON(data []byte, dst any, disallowUnknown bool) error {
	return DecodeStrictJSONFold(data, dst, disallowUnknown, disallowUnknown)
}

// DecodeStrictJSONFold is DecodeStrictJSON with independent control over
// disallowUnknown (reject unknown struct fields) and foldKeys (reject
// case-colliding object keys under Go's encoding/json unicode.SimpleFold rules).
func DecodeStrictJSONFold(data []byte, dst any, disallowUnknown, foldKeys bool) error {
	if err := validateStrictJSON(data, foldKeys); err != nil {
		return err
	}
	if dst == nil {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if disallowUnknown {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return errors.New("trailing JSON data")
		}
		return err
	}
	return nil
}

// CanonicalJSON validates data with the strict JSON syntax rules (no empty
// input, no top-level null, no duplicate object keys, no trailing tokens) and
// returns its deterministic compact JSON encoding with sorted object keys.
func CanonicalJSON(data []byte) ([]byte, error) {
	if len(data) > maxCanonicalBytes {
		return nil, errors.New("JSON payload too large")
	}
	if err := validateStrictJSON(data, false); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return nil, errors.New("trailing JSON data")
		}
		return nil, err
	}
	return json.Marshal(v)
}

// foldJSONKey maps every rune to the smallest rune in its unicode.SimpleFold
// equivalence class, matching Go encoding/json's case-insensitive struct field
// matching (including U+017F long-s and U+212A Kelvin sign).
func foldJSONKey(s string) string {
	var b []byte
	for i := 0; i < len(s); {
		if c := s[i]; c < 0x80 {
			fc := c
			if 'A' <= fc && fc <= 'Z' {
				fc += 'a' - 'A'
			}
			if b != nil {
				b = append(b, fc)
			} else if fc != c {
				b = make([]byte, 0, len(s))
				b = append(b, s[:i]...)
				b = append(b, fc)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		fr := minSimpleFoldRune(r)
		if b == nil {
			if fr == r {
				i += size
				continue
			}
			b = make([]byte, 0, len(s))
			b = append(b, s[:i]...)
		}
		b = utf8.AppendRune(b, fr)
		i += size
	}
	if b == nil {
		return s
	}
	return string(b)
}

func minSimpleFoldRune(r rune) rune {
	// ASCII letters fold to lowercase in foldJSONKey's fast path, so normalize
	// any fold cycle containing an ASCII letter to that lowercase ASCII rune;
	// otherwise pick the smallest rune in the SimpleFold cycle.
	best := r
	for cur := unicode.SimpleFold(r); cur != r; cur = unicode.SimpleFold(cur) {
		if 'a' <= cur && cur <= 'z' {
			return cur
		}
		if cur < best {
			best = cur
		}
	}
	if 'A' <= best && best <= 'Z' {
		return best + ('a' - 'A')
	}
	return best
}

type strictJSONFrame struct {
	isObject  bool
	expectKey bool
	seen      map[string]struct{}
	seenFold  map[string]struct{}
}

func validateStrictJSON(data []byte, foldKeys bool) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	var (
		stack    []strictJSONFrame
		haveRoot bool
		tokens   int
	)
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			if !haveRoot || len(stack) != 0 {
				return errors.New("empty JSON input")
			}
			return nil
		}
		if err != nil {
			return err
		}
		tokens++
		if tokens > maxStrictJSONTokens {
			return errors.New("JSON token limit exceeded")
		}
		if haveRoot && len(stack) == 0 {
			return errors.New("trailing JSON data")
		}
		if d, ok := tok.(json.Delim); ok && (d == '}' || d == ']') {
			if len(stack) == 0 {
				return fmt.Errorf("unexpected JSON delimiter %q", d)
			}
			stack = stack[:len(stack)-1]
			if len(stack) > 0 && stack[len(stack)-1].isObject {
				stack[len(stack)-1].expectKey = true
			}
			continue
		}
		if len(stack) > 0 && stack[len(stack)-1].isObject && stack[len(stack)-1].expectKey {
			key, ok := tok.(string)
			if !ok {
				return errors.New("expected JSON object key")
			}
			top := &stack[len(stack)-1]
			if top.seen == nil {
				top.seen = make(map[string]struct{})
			}
			if _, dup := top.seen[key]; dup {
				return fmt.Errorf("duplicate JSON key %q", key)
			}
			top.seen[key] = struct{}{}
			if foldKeys {
				if top.seenFold == nil {
					top.seenFold = make(map[string]struct{})
				}
				folded := foldJSONKey(key)
				if _, dup := top.seenFold[folded]; dup {
					return fmt.Errorf("duplicate JSON key %q", key)
				}
				top.seenFold[folded] = struct{}{}
			}
			top.expectKey = false
			continue
		}
		if len(stack) == 0 {
			haveRoot = true
			if tok == nil {
				return errors.New("top-level JSON null is not allowed")
			}
		}
		if d, ok := tok.(json.Delim); ok && (d == '{' || d == '[') {
			if len(stack) >= maxStrictJSONDepth {
				return errors.New("JSON nesting depth exceeded")
			}
			if d == '{' {
				stack = append(stack, strictJSONFrame{isObject: true, expectKey: true})
			} else {
				stack = append(stack, strictJSONFrame{isObject: false})
			}
			continue
		}
		if len(stack) > 0 && stack[len(stack)-1].isObject {
			stack[len(stack)-1].expectKey = true
		}
	}
}
