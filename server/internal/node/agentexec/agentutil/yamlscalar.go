package agentutil

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// YAMLStripComment removes a trailing `# ...` comment from a YAML value while preserving `#` inside single- or
// double-quoted scalars.
func YAMLStripComment(s string) string {
	s = strings.Trim(s, " \t\r")
	if s == "" || s[0] == '#' {
		return ""
	}
	switch s[0] {
	case '"':
		for i := 1; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if s[i] == '"' {
				rest := strings.TrimLeft(s[i+1:], " \t")
				if rest == "" || rest[0] == '#' {
					return s[:i+1]
				}
				return s
			}
		}
		return s
	case '\'':
		for i := 1; i < len(s); i++ {
			if s[i] == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				rest := strings.TrimLeft(s[i+1:], " \t")
				if rest == "" || rest[0] == '#' {
					return s[:i+1]
				}
				return s
			}
		}
		return s
	default:
		for i := 1; i < len(s); i++ {
			if s[i] == '#' && (s[i-1] == ' ' || s[i-1] == '\t') {
				return strings.TrimRight(s[:i], " \t")
			}
		}
		return s
	}
}

// YAMLUnquoteDouble reads raw, a double-quoted YAML scalar with its quotes.
func YAMLUnquoteDouble(raw string) (string, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", false
	}
	inner := raw[1 : len(raw)-1]
	var b strings.Builder
	b.Grow(len(inner))
	for i := 0; i < len(inner); i++ {
		if inner[i] == '"' {
			return "", false
		}
		if inner[i] != '\\' {
			b.WriteByte(inner[i])
			continue
		}
		if i+1 >= len(inner) {
			return "", false
		}
		i++
		switch inner[i] {
		case '\\':
			b.WriteByte('\\')
		case '"':
			b.WriteByte('"')
		case '/':
			b.WriteByte('/')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'a':
			b.WriteByte('\a')
		case 'v':
			b.WriteByte('\v')
		case '0':
			b.WriteByte(0)
		case 'e':
			b.WriteByte(0x1b)
		case ' ':
			b.WriteByte(' ')
		case 'x', 'u', 'U':
			n := 2
			if inner[i] == 'u' {
				n = 4
			} else if inner[i] == 'U' {
				n = 8
			}
			if i+n >= len(inner) {
				return "", false
			}
			cp, err := strconv.ParseUint(inner[i+1:i+1+n], 16, 32)
			if err != nil || cp > unicode.MaxRune || !utf8.ValidRune(rune(cp)) {
				return "", false
			}
			b.WriteRune(rune(cp))
			i += n
		default:
			b.WriteByte('\\')
			b.WriteByte(inner[i])
		}
	}
	return b.String(), true
}

func yamlUnquoteSingle(raw string) (string, bool) {
	if len(raw) < 2 || raw[0] != '\'' || raw[len(raw)-1] != '\'' {
		return "", false
	}
	inner := raw[1 : len(raw)-1]
	var b strings.Builder
	b.Grow(len(inner))
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\'' {
			b.WriteByte(inner[i])
			continue
		}
		if i+1 < len(inner) && inner[i+1] == '\'' {
			b.WriteByte('\'')
			i++
			continue
		}
		return "", false
	}
	return b.String(), true
}

func needsYAMLControlOrIndicatorQuote(x string) bool {
	if x == "-" || x == "?" ||
		strings.HasPrefix(x, "- ") || strings.HasPrefix(x, "-\t") ||
		strings.HasPrefix(x, "? ") || strings.HasPrefix(x, "?\t") {
		return true
	}
	for _, r := range x {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return true
		}
	}
	return false
}

// YAMLFormatScalar writes v as a YAML scalar.
func YAMLFormatScalar(v any) string {
	switch x := v.(type) {
	case bool:
		if x {
			return "true"
		}
		return "false"
	case string:
		lower := strings.ToLower(x)
		if x == "" || lower == "true" || lower == "false" || lower == "null" || x == "~" ||
			strings.ContainsAny(x, ":#{}[]&*!|>'\"%@`\\\n\r\t") || strings.TrimSpace(x) != x ||
			needsYAMLControlOrIndicatorQuote(x) {
			return fmt.Sprintf("%q", x)
		}
		return x
	default:
		return fmt.Sprint(v)
	}
}

// YAMLLine splits a `key: value` line into its indent, key and value, with a trailing comment removed from the value
// (`computer: # desktop` is a section header). ok is false for blank lines, comments, tab-indented lines, and lines
// without a mapping key.
func YAMLLine(line string) (indent int, k, v string, ok bool) {
	line = strings.TrimSuffix(line, "\r")
	indent = len(line) - len(strings.TrimLeft(line, " "))
	rest := line[indent:]
	if strings.HasPrefix(rest, "\t") {
		return 0, "", "", false
	}
	trimmed := strings.TrimSpace(rest)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return 0, "", "", false
	}
	k, v, ok = strings.Cut(trimmed, ":")
	if !ok {
		return 0, "", "", false
	}
	if v != "" && v[0] != ' ' && v[0] != '\t' {
		return 0, "", "", false
	}
	k = strings.TrimSpace(k)
	if k == "" {
		return 0, "", "", false
	}
	return indent, k, YAMLStripComment(v), true
}

// YAMLScalar reads a YAML scalar.
func YAMLScalar(raw string) (any, bool) {
	raw = YAMLStripComment(raw)
	switch raw {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	if raw != "" && raw[0] == '"' {
		return YAMLUnquoteDouble(raw)
	}
	if raw != "" && raw[0] == '\'' {
		return yamlUnquoteSingle(raw)
	}
	return raw, raw != ""
}
