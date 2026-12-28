package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxRPCParamsBytes  = 1 << 20
	maxArgsBytes       = 256 << 10
	maxJSONDepth       = 64
	maxRequestIDBytes  = 128
	maxRemotePathBytes = 4096
)

var errStrictJSON = errors.New("invalid JSON object")

type jsonFrame struct {
	object    bool
	expectKey bool
	seen      map[string]struct{}
}

// foldJSONKey maps a key to the smallest rune in its unicode.SimpleFold orbit.
// The scan is rune based so byte offsets cannot shift when a rune's lowercase
// form changes UTF-8 length.
func foldJSONKey(key string) string {
	var b strings.Builder
	b.Grow(len(key))
	for _, r := range key {
		minRune := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < minRune {
				minRune = next
			}
		}
		b.WriteRune(minRune)
	}
	return b.String()
}

// checkStrictObject validates one bounded JSON value that must be a single
// object: valid UTF-8, depth limit, no duplicate/folded keys and no trailing
// token after the root closes.
func checkStrictObject(raw []byte, maxBytes int) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) || !utf8.Valid(raw) {
		return errStrictJSON
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var frames []jsonFrame
	started := false
	for {
		token, err := dec.Token()
		if err == io.EOF {
			if !started || len(frames) != 0 {
				return errStrictJSON
			}
			return nil
		}
		if err != nil {
			return errStrictJSON
		}
		if !started {
			delim, ok := token.(json.Delim)
			if !ok || delim != '{' {
				return errStrictJSON
			}
		} else if len(frames) == 0 {
			return errStrictJSON
		}
		started = true

		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{':
				if len(frames) >= maxJSONDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{object: true, expectKey: true, seen: map[string]struct{}{}})
			case '[':
				if len(frames) >= maxJSONDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{})
			case '}':
				if len(frames) == 0 || !frames[len(frames)-1].object || !frames[len(frames)-1].expectKey {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].object {
					frames[len(frames)-1].expectKey = true
				}
			case ']':
				if len(frames) == 0 || frames[len(frames)-1].object {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].object {
					frames[len(frames)-1].expectKey = true
				}
			}
			continue
		}

		top := len(frames) - 1
		if top >= 0 && frames[top].object && frames[top].expectKey {
			key, ok := token.(string)
			if !ok {
				return errStrictJSON
			}
			folded := foldJSONKey(key)
			if _, duplicate := frames[top].seen[folded]; duplicate {
				return errStrictJSON
			}
			frames[top].seen[folded] = struct{}{}
			frames[top].expectKey = false
			continue
		}
		if top >= 0 && frames[top].object {
			frames[top].expectKey = true
		}
	}
}

// exactJSONNames returns the canonical JSON names of a struct's top-level
// fields using their explicit json tags.
func exactJSONNames(out any) map[string]struct{} {
	t := reflect.TypeOf(out)
	if t == nil || t.Kind() != reflect.Ptr || t.Elem().Kind() != reflect.Struct {
		return nil
	}
	st := t.Elem()
	names := map[string]struct{}{}
	for i := 0; i < st.NumField(); i++ {
		field := st.Field(i)
		name := field.Name
		if tag := field.Tag.Get("json"); tag != "" {
			name = strings.Split(tag, ",")[0]
			if name == "-" {
				continue
			}
		}
		if name == "" {
			name = field.Name
		}
		names[name] = struct{}{}
	}
	return names
}

// checkKnownSpelling rejects case/fold variants of known top-level keys while
// allowing additive keys from a newer hub.
func checkKnownSpelling(raw []byte, known map[string]struct{}) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	first, err := dec.Token()
	if err != nil {
		return errStrictJSON
	}
	delim, ok := first.(json.Delim)
	if !ok || delim != '{' {
		return errStrictJSON
	}
	for {
		token, err := dec.Token()
		if err == io.EOF {
			return errStrictJSON
		}
		if err != nil {
			return errStrictJSON
		}
		if d, ok := token.(json.Delim); ok && d == '}' {
			return nil
		}
		key, ok := token.(string)
		if !ok {
			return errStrictJSON
		}
		for name := range known {
			if strings.EqualFold(key, name) && key != name {
				return errStrictJSON
			}
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return errStrictJSON
		}
	}
}

func validateStrictObject(raw []byte, maxBytes int, known map[string]struct{}) error {
	trimmed := bytes.TrimSpace(raw)
	if err := checkStrictObject(trimmed, maxBytes); err != nil {
		return err
	}
	if known != nil {
		if err := checkKnownSpelling(trimmed, known); err != nil {
			return err
		}
	}
	return nil
}

// decodeHubConfig strictly validates the initialize-time connector config.
// An absent or literal null config means defaults; additive keys from newer
// hosts are ignored while known keys must use their exact spelling.
func decodeHubConfig(raw json.RawMessage) (hubConfig, error) {
	var cfg hubConfig
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return cfg, nil
	}
	if err := validateStrictObject(trimmed, maxRPCParamsBytes, exactJSONNames(&cfg)); err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(trimmed, &cfg); err != nil {
		return cfg, errStrictJSON
	}
	return cfg, nil
}

// decodeEnvelope strictly validates a connector envelope. An absent or literal
// null params object is skipped for parameter-less calls; additive fields from
// newer hubs are accepted.
func decodeEnvelope(raw json.RawMessage) (connectorEnvelope, error) {
	var in connectorEnvelope
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return in, nil
	}
	if err := validateStrictObject(trimmed, maxRPCParamsBytes, exactJSONNames(&in)); err != nil {
		return in, err
	}
	if err := json.Unmarshal(trimmed, &in); err != nil {
		return in, errStrictJSON
	}
	return in, nil
}

// parseArgs strictly validates one tool argument object. Empty/null arguments
// are tolerated at the decode boundary; write tools enforce a non-empty object
// separately.
func parseArgs(raw json.RawMessage) (toolArgs, error) {
	var a toolArgs
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return a, nil
	}
	if err := validateStrictObject(trimmed, maxArgsBytes, exactJSONNames(&a)); err != nil {
		return a, fmt.Errorf("invalid arguments: %w", err)
	}
	if err := json.Unmarshal(trimmed, &a); err != nil {
		return a, fmt.Errorf("invalid arguments: %w", err)
	}
	return a, nil
}

// hasArgObject reports whether raw is a non-empty JSON object.
func hasArgObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || len(obj) == 0 {
		return false
	}
	return true
}

// isBiDiControl detects Unicode bidirectional formatting controls. Tests and
// source spell them as escapes so no raw control bytes enter the repository.
func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061c, r == 0x200e, r == 0x200f:
		return true
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

// validRequestID bounds the actions.do identifier and keeps control, whitespace
// and bidirectional characters out of persisted/audit keys.
func validRequestID(id string) bool {
	if !utf8.ValidString(id) || len(id) == 0 || len(id) > maxRequestIDBytes {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return false
		}
	}
	return true
}

// validateRemotePath rejects traversal, overlong/non-UTF-8 paths and control or
// bidirectional characters that could smuggle headers into audit/API input.
func validateRemotePath(p string) error {
	if !utf8.ValidString(p) {
		return errors.New("remote path must be valid UTF-8")
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if strings.TrimSpace(seg) == ".." {
			return errors.New("remote path must not contain '..' segments")
		}
	}
	if len(p) > maxRemotePathBytes {
		return errors.New("remote path too long")
	}
	for _, r := range p {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("remote path contains invalid characters")
		}
	}
	return nil
}
