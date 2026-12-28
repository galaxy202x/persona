package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxToolArgsBytes bounds one MCP tool arguments payload before JSON decoding.
	// It fits the manifest's maximum schema values even when every non-BMP rune
	// is escaped as a 12-byte surrogate pair.
	maxToolArgsBytes = 384 << 10
	// maxToolArgsDepth bounds JSON nesting for tool arguments (inputs are flat
	// objects with scalar fields and string arrays).
	maxToolArgsDepth = 64
	// maxMCPParamsBytes bounds one complete mcp_tools RPC params document.
	maxMCPParamsBytes = maxToolArgsBytes + 64<<10
)

var (
	errJSONTrailing  = errors.New("trailing JSON data")
	errJSONDuplicate = errors.New("duplicate JSON key after case folding")
	errJSONTooDeep   = errors.New("JSON nesting exceeds maximum depth")
	errJSONTooLarge  = fmt.Errorf("arguments exceed %d bytes", maxToolArgsBytes)
	errJSONNoValue   = errors.New("missing JSON value")
	errJSONBadObject = errors.New("malformed JSON object")
	errJSONBadArray  = errors.New("malformed JSON array")
)

// foldJSONKey mirrors encoding/json's foldName so parameter canonicalization
// matches struct field matching: ASCII letters fold to upper case, and non-ASCII
// runes fold to the smallest rune in their unicode.SimpleFold cycle.
func foldJSONKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < utf8.RuneSelf {
			if r >= 'a' && r <= 'z' {
				r -= 'a' - 'A'
			}
			b.WriteByte(byte(r))
			continue
		}
		b.WriteRune(minFoldRune(r))
	}
	return b.String()
}

func minFoldRune(r rune) rune {
	for {
		r2 := unicode.SimpleFold(r)
		if r2 <= r {
			return r2
		}
		r = r2
	}
}

// canonicalizeJSONArgs parses one JSON value with exact number preservation,
// folds every object key with encoding/json's rules, and rejects duplicate
// folded keys so ambiguous objects can neither collide nor bypass idempotency.
func canonicalizeJSONArgs(raw []byte) ([]byte, error) {
	if len(raw) > maxToolArgsBytes {
		return nil, errJSONTooLarge
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	value, err := parseCanonicalJSONValue(dec, 1)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return nil, errJSONTrailing
		}
		return nil, err
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return canonical, nil
}

func parseCanonicalJSONValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxToolArgsDepth {
		return nil, errJSONTooDeep
	}
	tok, err := dec.Token()
	if err != nil {
		if err == io.EOF {
			return nil, errJSONNoValue
		}
		return nil, err
	}
	delim, isDelim := tok.(json.Delim)
	if !isDelim {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := map[string]any{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyTok.(string)
			if !ok {
				return nil, errJSONBadObject
			}
			folded := foldJSONKey(key)
			if _, exists := obj[folded]; exists {
				return nil, errJSONDuplicate
			}
			val, err := parseCanonicalJSONValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			obj[folded] = val
		}
		end, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if end != json.Delim('}') {
			return nil, errJSONBadObject
		}
		return obj, nil
	case '[':
		arr := []any{}
		for dec.More() {
			val, err := parseCanonicalJSONValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, val)
		}
		end, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if end != json.Delim(']') {
			return nil, errJSONBadArray
		}
		return arr, nil
	default:
		return nil, errJSONBadObject
	}
}
