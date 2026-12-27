// Package jsonsubset checks JSON values against a subset of JSON Schema: model.complete's json_schema (#6102, the
// assistant's model_rpc.go) and a subscription's tool arguments against the tool's input_schema
// (internal/subscriptions) use the same rules.
package jsonsubset

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The common keywords of structured output are checked: type, enum, const, properties, required,
// additionalProperties, items, prefixItems, min/maxItems, min/maxLength, minimum/maximum (and the exclusive ones),
// anyOf / oneOf / allOf, and local $ref (#/$defs/…, #/definitions/…). Others (format, pattern…) are left to the
// model and the caller. The schema itself is never rewritten.

// Compile reads a schema: a JSON object, whose local $refs resolve.
func Compile(raw json.RawMessage) (map[string]any, error) {
	v, err := Decode(raw)
	if err != nil {
		return nil, fmt.Errorf("json_schema is not JSON: %w", err)
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("json_schema must be an object")
	}
	if err := checkRefs(root, root, 0); err != nil {
		return nil, err
	}
	return root, nil
}

func checkRefs(root map[string]any, node any, depth int) error {
	if depth > 64 {
		return fmt.Errorf("json_schema is nested too deep")
	}
	switch n := node.(type) {
	case map[string]any:
		if ref, ok := n["$ref"].(string); ok {
			if _, err := resolveRef(root, ref); err != nil {
				return err
			}
		}
		for k, v := range n {
			switch k {
			case "const", "enum", "default", "examples":
				// Literal JSON values, not subschemas.
				continue
			case "properties", "$defs", "definitions", "patternProperties", "dependentSchemas":
				// Map of user-chosen keys -> subschemas; keys themselves are not schema keywords.
				if submap, ok := v.(map[string]any); ok {
					for _, sub := range submap {
						if err := checkRefs(root, sub, depth+1); err != nil {
							return err
						}
					}
				}
			default:
				if err := checkRefs(root, v, depth+1); err != nil {
					return err
				}
			}
		}
	case []any:
		for _, v := range n {
			if err := checkRefs(root, v, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func resolveRef(root map[string]any, ref string) (any, error) {
	if ref == "#" {
		return root, nil
	}
	path, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil, fmt.Errorf("json_schema: only local $ref is supported, not %q", ref)
	}
	var cur any = root
	for _, part := range strings.Split(path, "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		switch container := cur.(type) {
		case map[string]any:
			cur, ok = container[part]
			if !ok {
				return nil, fmt.Errorf("json_schema: $ref %q does not resolve", ref)
			}
		case []any:
			idx, valid := parsePointerIndex(part, len(container))
			if !valid {
				return nil, fmt.Errorf("json_schema: $ref %q does not resolve", ref)
			}
			cur = container[idx]
		default:
			return nil, fmt.Errorf("json_schema: $ref %q does not resolve", ref)
		}
	}
	switch cur.(type) {
	case map[string]any, bool:
		return cur, nil
	default:
		return nil, fmt.Errorf("json_schema: $ref %q is not a schema", ref)
	}
}

func parsePointerIndex(part string, n int) (int, bool) {
	if part == "" || (len(part) > 1 && part[0] == '0') {
		return 0, false
	}
	for i := 0; i < len(part); i++ {
		if part[i] < '0' || part[i] > '9' {
			return 0, false
		}
	}
	idx, err := strconv.Atoi(part)
	return idx, err == nil && idx >= 0 && idx < n
}

// Decode reads one JSON value with its numbers as json.Number, as Validate expects them.
func Decode(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("more than one JSON value")
	}
	return v, nil
}

// Validate says what in v does not match the compiled schema root, "" when it does. v holds numbers as json.Number
// (Decode).
func Validate(root map[string]any, v any) string { return ValidateAt(root, root, v, "$", 0) }

// ValidateAt says what in v, found at at, does not match schema, a part of root; "" when it does.
func ValidateAt(root, schema map[string]any, v any, at string, depth int) string {
	if depth > 64 {
		return at + ": nested too deep"
	}
	if ref, ok := schema["$ref"].(string); ok {
		target, err := resolveRef(root, ref)
		if err != nil {
			return err.Error()
		}
		if p := validateSub(root, target, v, at, depth+1); p != "" {
			return p
		}
	}
	if t, ok := schema["type"]; ok {
		var types []string
		switch t := t.(type) {
		case string:
			types = []string{t}
		case []any:
			for _, x := range t {
				if s, ok := x.(string); ok {
					types = append(types, s)
				}
			}
		}
		if len(types) > 0 && !anyType(v, types) {
			return fmt.Sprintf("%s: should be %s, is %s", at, strings.Join(types, " or "), jsonType(v))
		}
	}
	if e, ok := schema["enum"].([]any); ok {
		found := false
		for _, x := range e {
			if schemaEqual(x, v) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Sprintf("%s: should be one of %s", at, compact(e))
		}
	}
	if c, ok := schema["const"]; ok && !schemaEqual(c, v) {
		return fmt.Sprintf("%s: should be %s", at, compact(c))
	}
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		list, ok := schema[key].([]any)
		if !ok || len(list) == 0 {
			continue
		}
		var problems []string
		matched := false
		evaluated := 0
		for _, sub := range list {
			switch sub.(type) {
			case bool, map[string]any:
			default:
				continue
			}
			evaluated++
			if p := validateSub(root, sub, v, at, depth+1); p != "" {
				problems = append(problems, p)
				if key == "allOf" {
					return p
				}
			} else {
				matched = true
			}
		}
		if key != "allOf" && evaluated > 0 && !matched { // oneOf is taken as anyOf: a model's answer matching two is fine
			return fmt.Sprintf("%s: matches none of %s (%s)", at, key, problems[0])
		}
	}
	switch x := v.(type) {
	case map[string]any:
		props, _ := schema["properties"].(map[string]any)
		if req, ok := schema["required"].([]any); ok {
			for _, r := range req {
				if name, ok := r.(string); ok {
					if _, has := x[name]; !has {
						return fmt.Sprintf("%s: missing required %q", at, name)
					}
				}
			}
		}
		for name, val := range x {
			if sub, has := props[name]; has {
				if b, isBool := sub.(bool); isBool && !b {
					return fmt.Sprintf("%s: unexpected property %q", at, name)
				}
				if p := validateSub(root, sub, val, at+"."+name, depth+1); p != "" {
					return p
				}
				continue
			}
			switch extra := schema["additionalProperties"].(type) {
			case bool:
				if !extra {
					return fmt.Sprintf("%s: unexpected property %q", at, name)
				}
			case map[string]any:
				if p := ValidateAt(root, extra, val, at+"."+name, depth+1); p != "" {
					return p
				}
			}
		}
	case []any:
		if n, ok := number(schema["minItems"]); ok && float64(len(x)) < n {
			return fmt.Sprintf("%s: should have at least %v items, has %d", at, n, len(x))
		}
		if n, ok := number(schema["maxItems"]); ok && float64(len(x)) > n {
			return fmt.Sprintf("%s: should have at most %v items, has %d", at, n, len(x))
		}
		prefix, _ := schema["prefixItems"].([]any)
		for i, item := range x {
			sub := schema["items"]
			if i < len(prefix) {
				sub = prefix[i]
			}
			if b, isBool := sub.(bool); isBool && !b {
				return fmt.Sprintf("%s[%d]: unexpected item", at, i)
			}
			if p := validateSub(root, sub, item, fmt.Sprintf("%s[%d]", at, i), depth+1); p != "" {
				return p
			}
		}
	case string:
		n := float64(utf8.RuneCountInString(x))
		if m, ok := number(schema["minLength"]); ok && n < m {
			return fmt.Sprintf("%s: should be at least %v characters", at, m)
		}
		if m, ok := number(schema["maxLength"]); ok && n > m {
			return fmt.Sprintf("%s: should be at most %v characters", at, m)
		}
	case json.Number:
		if _, ok := number(x); !ok {
			return at + ": number is out of range"
		}
		if m, c, ok := compareBound(x, schema["minimum"]); ok && c < 0 {
			return fmt.Sprintf("%s: should be at least %s", at, m)
		}
		if m, c, ok := compareBound(x, schema["maximum"]); ok && c > 0 {
			return fmt.Sprintf("%s: should be at most %s", at, m)
		}
		if m, c, ok := compareBound(x, schema["exclusiveMinimum"]); ok && c <= 0 {
			return fmt.Sprintf("%s: should be more than %s", at, m)
		}
		if m, c, ok := compareBound(x, schema["exclusiveMaximum"]); ok && c >= 0 {
			return fmt.Sprintf("%s: should be less than %s", at, m)
		}
	}
	return ""
}

func validateSub(root map[string]any, sub, v any, at string, depth int) string {
	switch s := sub.(type) {
	case bool:
		if !s {
			return fmt.Sprintf("%s: disallowed by schema", at)
		}
		return ""
	case map[string]any:
		return ValidateAt(root, s, v, at, depth)
	}
	return ""
}

func anyType(v any, types []string) bool {
	for _, t := range types {
		switch t {
		case "object":
			if _, ok := v.(map[string]any); ok {
				return true
			}
		case "array":
			if _, ok := v.([]any); ok {
				return true
			}
		case "string":
			if _, ok := v.(string); ok {
				return true
			}
		case "boolean":
			if _, ok := v.(bool); ok {
				return true
			}
		case "null":
			if v == nil {
				return true
			}
		case "number":
			if _, ok := number(v); ok {
				return true
			}
		case "integer":
			if isInteger(v) {
				return true
			}
		}
	}
	return false
}

func jsonType(v any) string {
	switch v.(type) {
	case map[string]any:
		return "an object"
	case []any:
		return "an array"
	case string:
		return "a string"
	case bool:
		return "a boolean"
	case json.Number:
		if _, ok := number(v); !ok {
			return "an out-of-range number"
		}
		return "a number"
	case nil:
		return "null"
	}
	return "unknown"
}

func number(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
}

// jsonDecimal is a finite JSON number normalized into canonical scientific form:
// (-1)^neg * digits[0].digits[1:] * 10^exp, with no leading or trailing '0' in digits ("" iff zero).
// Representing the exponent directly avoids materializing 10^|exp| for tiny subnormals or huge negative exponents.
type jsonDecimal struct {
	neg    bool
	digits string
	exp    big.Int
}

func parseJSONDecimal(s string) (jsonDecimal, bool) {
	if s == "" {
		return jsonDecimal{}, false
	}
	i := 0
	neg := false
	if s[i] == '-' {
		neg = true
		i++
	}
	intStart := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == intStart {
		return jsonDecimal{}, false
	}
	intPart := s[intStart:i]

	var fracPart string
	if i < len(s) && s[i] == '.' {
		i++
		fracStart := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == fracStart {
			return jsonDecimal{}, false
		}
		fracPart = s[fracStart:i]
	}

	var expStr string
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		expSign := ""
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			if s[i] == '-' {
				expSign = "-"
			}
			i++
		}
		expStart := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == expStart {
			return jsonDecimal{}, false
		}
		expStr = expSign + s[expStart:i]
	}
	if i != len(s) {
		return jsonDecimal{}, false
	}

	var rawDigits string
	var shift int64
	found := false
	for k := 0; k < len(intPart); k++ {
		if intPart[k] != '0' {
			rawDigits = intPart[k:] + fracPart
			shift = int64(len(intPart) - 1 - k)
			found = true
			break
		}
	}
	if !found {
		for k := 0; k < len(fracPart); k++ {
			if fracPart[k] != '0' {
				rawDigits = fracPart[k:]
				shift = -int64(k + 1)
				found = true
				break
			}
		}
	}
	if !found {
		return jsonDecimal{}, true
	}

	rawDigits = strings.TrimRight(rawDigits, "0")
	dec := jsonDecimal{neg: neg, digits: rawDigits}
	if expStr != "" {
		if _, ok := dec.exp.SetString(expStr, 10); !ok {
			return jsonDecimal{}, false
		}
	}
	dec.exp.Add(&dec.exp, big.NewInt(shift))
	return dec, true
}

func (d jsonDecimal) isInt() bool {
	if d.digits == "" {
		return true
	}
	return d.exp.Cmp(big.NewInt(int64(len(d.digits)-1))) >= 0
}

func compareDecimal(a, b jsonDecimal) int {
	if a.digits == "" && b.digits == "" {
		return 0
	}
	if a.digits == "" {
		if b.neg {
			return 1
		}
		return -1
	}
	if b.digits == "" {
		if a.neg {
			return -1
		}
		return 1
	}
	if a.neg != b.neg {
		if a.neg {
			return -1
		}
		return 1
	}
	c := a.exp.Cmp(&b.exp)
	if c == 0 {
		c = cmp.Compare(a.digits, b.digits)
	}
	if a.neg {
		return -c
	}
	return c
}

func isInteger(v any) bool {
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	if _, ok := number(n); !ok {
		return false
	}
	d, ok := parseJSONDecimal(string(n))
	return ok && d.isInt()
}

func compareBound(x json.Number, bound any) (string, int, bool) {
	m, ok := bound.(json.Number)
	if !ok {
		return "", 0, false
	}
	if _, ok := number(x); !ok {
		return "", 0, false
	}
	if _, ok := number(m); !ok {
		return "", 0, false
	}
	dx, ok1 := parseJSONDecimal(string(x))
	dm, ok2 := parseJSONDecimal(string(m))
	if !ok1 || !ok2 {
		return "", 0, false
	}
	return string(m), compareDecimal(dx, dm), true
}

func numberEqual(x, y json.Number) bool {
	if _, ok := number(x); !ok {
		return false
	}
	if _, ok := number(y); !ok {
		return false
	}
	dx, ok1 := parseJSONDecimal(string(x))
	dy, ok2 := parseJSONDecimal(string(y))
	return ok1 && ok2 && compareDecimal(dx, dy) == 0
}

func schemaEqual(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case string:
		y, ok := b.(string)
		return ok && x == y
	case json.Number:
		y, ok := b.(json.Number)
		return ok && numberEqual(x, y)
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !schemaEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, vx := range x {
			vy, has := y[k]
			if !has || !schemaEqual(vx, vy) {
				return false
			}
		}
		return true
	}
	return compact(a) == compact(b)
}

func compact(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
