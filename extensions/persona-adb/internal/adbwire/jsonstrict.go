package adbwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxToolArgsJSONBytes bounds one tool/action argument object.
	MaxToolArgsJSONBytes = 256 << 10
	// MaxRPCJSONBytes bounds one connector envelope or node call params object.
	MaxRPCJSONBytes = 1 << 20
	// MaxJSONNestDepth bounds object/array nesting so a hostile payload cannot
	// make the tokenizer recurse without limit.
	MaxJSONNestDepth = 64
)

var (
	ErrJSONInvalid      = errors.New("invalid JSON object")
	ErrJSONTooLarge     = errors.New("JSON payload exceeds size limit")
	ErrJSONTooDeep      = errors.New("JSON nesting exceeds depth limit")
	ErrJSONDuplicateKey = errors.New("duplicate JSON key")
)

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// FoldJSONKey maps key to the smallest code point in each rune's
// unicode.SimpleFold orbit. encoding/json matches struct fields with ASCII
// case folding plus Unicode simple case folding (including non-ASCII orbits
// such as long s U+017F and Kelvin sign U+212A), so folded spellings must
// collide here too.
func FoldJSONKey(key string) string {
	return strings.Map(foldRune, key)
}

func foldRune(r rune) rune {
	m := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < m {
			m = f
		}
	}
	return m
}

// CheckStrictJSONObject verifies raw is valid UTF-8 holding a single bounded
// JSON object with no trailing tokens and no duplicate keys under JSON field
// folding at any object depth. Unknown fields stay allowed so additive fields
// from newer hubs decode.
func CheckStrictJSONObject(raw []byte, maxBytes int) error {
	if len(raw) == 0 {
		return ErrJSONInvalid
	}
	if maxBytes > 0 && len(raw) > maxBytes {
		return ErrJSONTooLarge
	}
	if !utf8.Valid(raw) {
		return ErrJSONInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var frames []jsonFrame
	started := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			if !started || len(frames) != 0 {
				return ErrJSONInvalid
			}
			return nil
		}
		if err != nil {
			return ErrJSONInvalid
		}
		if !started {
			delim, ok := tok.(json.Delim)
			if !ok || delim != '{' {
				return ErrJSONInvalid
			}
			started = true
			frames = append(frames, jsonFrame{isObj: true, expectKey: true, seen: map[string]struct{}{}})
			continue
		}
		if len(frames) == 0 {
			return ErrJSONInvalid
		}
		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{':
				if len(frames) >= MaxJSONNestDepth {
					return ErrJSONTooDeep
				}
				frames = append(frames, jsonFrame{isObj: true, expectKey: true, seen: map[string]struct{}{}})
			case '[':
				if len(frames) >= MaxJSONNestDepth {
					return ErrJSONTooDeep
				}
				frames = append(frames, jsonFrame{isObj: false})
			case '}':
				last := len(frames) - 1
				if !frames[last].isObj || !frames[last].expectKey {
					return ErrJSONInvalid
				}
				frames = frames[:last]
				if len(frames) > 0 && frames[len(frames)-1].isObj {
					frames[len(frames)-1].expectKey = true
				}
			case ']':
				last := len(frames) - 1
				if frames[last].isObj {
					return ErrJSONInvalid
				}
				frames = frames[:last]
				if len(frames) > 0 && frames[len(frames)-1].isObj {
					frames[len(frames)-1].expectKey = true
				}
			}
			continue
		}
		last := len(frames) - 1
		if frames[last].isObj && frames[last].expectKey {
			key, ok := tok.(string)
			if !ok {
				return ErrJSONInvalid
			}
			norm := FoldJSONKey(key)
			if _, dup := frames[last].seen[norm]; dup {
				return ErrJSONDuplicateKey
			}
			frames[last].seen[norm] = struct{}{}
			frames[last].expectKey = false
			continue
		}
		if frames[last].isObj {
			frames[last].expectKey = true
		}
	}
}
