package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxConfigBytes    = 1 << 20
	maxFrameBytes     = 1 << 20
	maxSpeakBodyBytes = 64 << 10
	maxJSONDepth      = 64

	maxURIRunes      = 2048
	maxSecretRunes   = 4096
	maxModelRunes    = 128
	maxVoiceRunes    = 128
	maxLanguageRunes = 32
)

var (
	errInvalidJSON   = errors.New("invalid JSON object")
	errInvalidConfig = errors.New("invalid extension configuration")

	languagePattern = regexp.MustCompile(`^([A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})?)?$`)
)

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// foldRune returns the smallest rune in r's Unicode simple case-folding orbit.
func foldRune(r rune) rune {
	minRune := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		if next < minRune {
			minRune = next
		}
	}
	return minRune
}

func foldJSONKey(key string) string {
	return strings.Map(foldRune, key)
}

// checkStrictJSONObject validates one bounded JSON object with no duplicate keys
// (compared across Unicode fold orbits), no trailing tokens and a depth cap.
// Unknown keys are allowed so a newer hub can add fields without breaking a
// rolling upgrade.
func checkStrictJSONObject(raw []byte, maxBytes int) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) || !utf8.Valid(raw) {
		return errInvalidJSON
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	// UseNumber keeps valid JSON numbers outside float64 range (for example a
	// future additive field's large literal) from failing the envelope check;
	// the typed decoder still rejects out-of-range values for known fields.
	dec.UseNumber()
	var frames []jsonFrame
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
		if !started {
			delim, ok := tok.(json.Delim)
			if !ok || delim != '{' {
				return errInvalidJSON
			}
		} else if len(frames) == 0 {
			return errInvalidJSON
		}
		started = true

		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{':
				if len(frames) >= maxJSONDepth {
					return errInvalidJSON
				}
				frames = append(frames, jsonFrame{isObj: true, expectKey: true, seen: map[string]struct{}{}})
			case '[':
				if len(frames) >= maxJSONDepth {
					return errInvalidJSON
				}
				frames = append(frames, jsonFrame{})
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
			normalized := foldJSONKey(key)
			seen := frames[len(frames)-1].seen
			if _, duplicate := seen[normalized]; duplicate {
				return errInvalidJSON
			}
			seen[normalized] = struct{}{}
			frames[len(frames)-1].expectKey = false
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObj {
			frames[len(frames)-1].expectKey = true
		}
	}
}

// decodeStrictObject validates the raw object envelope and decodes it into out.
// Empty input decodes to the zero value; an explicit null is rejected so it can
// never silently become an empty configuration.
func decodeStrictObject(raw json.RawMessage, maxBytes int, out any) error {
	data := bytes.TrimSpace(raw)
	if len(data) == 0 {
		return nil
	}
	if err := checkStrictJSONObject(data, maxBytes); err != nil {
		return err
	}
	if bytes.Equal(data, []byte("null")) {
		return errInvalidJSON
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errInvalidJSON
	}
	return nil
}

// isBiDiControl reports invisible directional formatting marks that can spoof
// the displayed direction of a URL, identifier or spoken text.
func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061C || r == 0x200E || r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

// hasUnsafeToken rejects whitespace, control and BiDi formatting characters in
// identifiers, URLs and secrets, where any such character is invalid.
func hasUnsafeToken(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || isBiDiControl(r)
	})
}

// hasUnsafeText rejects control characters and BiDi formatting marks in free
// text while keeping ordinary line breaks and tabs, which speech content may use.
func hasUnsafeText(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		if r == '\t' || r == '\n' || r == '\r' {
			return false
		}
		return unicode.IsControl(r) || isBiDiControl(r)
	})
}

func validBoundedText(s string, maxRunes int, freeText bool) bool {
	if utf8.RuneCountInString(s) > maxRunes {
		return false
	}
	if freeText {
		return !hasUnsafeText(s)
	}
	return !hasUnsafeToken(s)
}

// schemaField describes one JSON field of a known struct type.
type schemaField struct {
	canonical string
	typ       reflect.Type
}

// schemaFields returns the canonical JSON names and types of a struct's fields.
// Fields tagged "-" or embedded without a name are skipped; json.RawMessage
// fields are not descended into because their contents are validated separately.
func schemaFields(t reflect.Type) map[string]schemaField {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	out := map[string]schemaField{}
	if t.Kind() != reflect.Struct {
		return out
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name := f.Tag.Get("json")
		if name == "-" || name == "" {
			if f.Anonymous {
				// Embedded struct: merge its fields under the same object.
				for k, v := range schemaFields(f.Type) {
					out[k] = v
				}
			}
			continue
		}
		name = strings.Split(name, ",")[0]
		if name == "" || name == "-" {
			continue
		}
		out[name] = schemaField{canonical: name, typ: f.Type}
	}
	return out
}

// validateSchemaKeys rejects a case-folded spelling of a known key that differs
// from its exact canonical spelling (for example STT_URL). Unknown keys are
// allowed so a newer hub can add extension fields. Nested struct fields that
// are themselves part of the schema are checked recursively.
func validateSchemaKeys(raw []byte, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return errInvalidJSON
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return errInvalidJSON
	}
	fields := schemaFields(t)
	folded := make(map[string]string, len(fields))
	for canonical := range fields {
		folded[foldJSONKey(canonical)] = canonical
	}
	for key, value := range obj {
		canonical, known := folded[foldJSONKey(key)]
		if known && key != canonical {
			return errInvalidConfig
		}
		if !known {
			continue
		}
		sf := fields[canonical]
		ft := sf.typ
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		trimmed := bytes.TrimSpace(value)
		switch ft.Kind() {
		case reflect.Struct:
			if len(trimmed) > 0 && trimmed[0] == '{' {
				if err := validateSchemaKeys(trimmed, ft); err != nil {
					return err
				}
			}
		case reflect.Slice, reflect.Array:
			if len(trimmed) > 0 && trimmed[0] == '[' {
				var items []json.RawMessage
				if err := json.Unmarshal(trimmed, &items); err != nil {
					return errInvalidJSON
				}
				et := ft.Elem()
				for et.Kind() == reflect.Pointer {
					et = et.Elem()
				}
				if et.Kind() != reflect.Struct {
					continue
				}
				for _, item := range items {
					if bytes.TrimSpace(item)[0] == '{' {
						if err := validateSchemaKeys(item, et); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	return nil
}

// validateExactKeys requires every object key to match one of the allowed
// canonical names verbatim. Unknown and case-variant keys are rejected.
func validateExactKeys(raw []byte, allowed map[string]struct{}) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return errInvalidJSON
	}
	for key := range obj {
		if _, ok := allowed[key]; !ok {
			return errInvalidConfig
		}
	}
	return nil
}
