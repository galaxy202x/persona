package mcp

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
	// maxArgsBytes bounds one tool argument value on the wire.
	maxArgsBytes = 1 << 20
	// maxEnvelopeBytes leaves room for the envelope fields around the arguments.
	maxEnvelopeBytes = 2 << 20
	// maxLineBytes bounds one line of the stdio JSON-RPC server.
	maxLineBytes = 4 << 20
	// maxJSONNestDepth bounds nested objects and arrays in tool arguments.
	maxJSONNestDepth = 64
)

var (
	errInvalidJSON      = errors.New("invalid JSON")
	errDuplicateJSONKey = errors.New("duplicate JSON key")
	errJSONTooDeep      = errors.New("JSON nesting too deep")
	errJSONTooLarge     = errors.New("JSON payload too large")
)

// foldJSONKey maps every rune to the smallest rune in its Unicode simple
// case-folding orbit, matching how encoding/json matches field names.
func foldJSONKey(key string) string {
	return strings.Map(func(r rune) rune {
		m := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < m {
				m = f
			}
		}
		return m
	}, key)
}

// validateJSONShape checks that raw is one valid UTF-8 JSON value within the
// size and nesting bounds, and that no object repeats a key under Unicode
// simple case folding. Duplicate folded keys make encoding/json's result
// depend on key order, so they are refused before decoding.
func validateJSONShape(raw []byte, maxBytes, maxDepth int) error {
	if len(raw) == 0 {
		return errInvalidJSON
	}
	if maxBytes > 0 && len(raw) > maxBytes {
		return errJSONTooLarge
	}
	if !utf8.Valid(raw) {
		return errInvalidJSON
	}
	type frame struct {
		isObj     bool
		expectKey bool
		seen      map[string]struct{}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var frames []frame
	started := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			if !started || len(frames) != 0 {
				return errInvalidJSON
			}
			return nil
		}
		if err != nil {
			return errInvalidJSON
		}
		if started && len(frames) == 0 {
			return errInvalidJSON
		}
		started = true
		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{':
				if len(frames) >= maxDepth {
					return errJSONTooDeep
				}
				frames = append(frames, frame{isObj: true, expectKey: true, seen: map[string]struct{}{}})
			case '[':
				if len(frames) >= maxDepth {
					return errJSONTooDeep
				}
				frames = append(frames, frame{isObj: false})
			case '}':
				if len(frames) == 0 || !frames[len(frames)-1].isObj || !frames[len(frames)-1].expectKey {
					return errInvalidJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObj {
					frames[len(frames)-1].expectKey = true
				}
			case ']':
				if len(frames) == 0 || frames[len(frames)-1].isObj {
					return errInvalidJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObj {
					frames[len(frames)-1].expectKey = true
				}
			}
			continue
		}
		if len(frames) > 0 && frames[len(frames)-1].isObj && frames[len(frames)-1].expectKey {
			key, ok := tok.(string)
			if !ok {
				return errInvalidJSON
			}
			norm := foldJSONKey(key)
			if _, dup := frames[len(frames)-1].seen[norm]; dup {
				return errDuplicateJSONKey
			}
			frames[len(frames)-1].seen[norm] = struct{}{}
			frames[len(frames)-1].expectKey = false
			continue
		}
		if len(frames) > 0 && frames[len(frames)-1].isObj {
			frames[len(frames)-1].expectKey = true
		}
	}
}

func invalidJSONParams(err error) error {
	switch {
	case errors.Is(err, errJSONTooLarge):
		return invalidParams("参数不对：内容太大")
	case errors.Is(err, errDuplicateJSONKey):
		return invalidParams("参数不对：参数里有重复的字段")
	case errors.Is(err, errJSONTooDeep):
		return invalidParams("参数不对：嵌套太深")
	default:
		return invalidParams("参数不对：JSON 格式不对")
	}
}
