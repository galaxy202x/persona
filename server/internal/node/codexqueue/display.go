package codexqueue

import (
	"strings"
	"unicode"
)

// DisplayText strips leading generated <persona-...> blocks (such as context
// snapshots or view-error notices) from a wire queue text, leaving the user's
// own words. Each leading block is matched to its exact closing tag name with
// nesting awareness so embedded or mismatched tags never leak system markup.
func DisplayText(full string) string {
	s := full
	for {
		next, ok := stripLeadingPersonaBlock(s)
		if !ok {
			break
		}
		s = next
	}
	return strings.TrimSpace(s)
}

// DisplayTexts is DisplayText of each text.
func DisplayTexts(texts []string) []string {
	out := make([]string, len(texts))
	for i, t := range texts {
		out[i] = DisplayText(t)
	}
	return out
}

func isPersonaTagChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-'
}

func isXMLSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func matchOpenPersonaTag(s string) (tag string, end int, selfClosing bool, ok bool) {
	const prefix = "<persona-"
	if !strings.HasPrefix(s, prefix) {
		return "", 0, false, false
	}
	j := len(prefix)
	for j < len(s) && isPersonaTagChar(s[j]) {
		j++
	}
	if j == len(prefix) || j >= len(s) {
		return "", 0, false, false
	}
	tag = s[1:j]
	if s[j] == '>' {
		return tag, j + 1, false, true
	}
	if s[j] == '/' {
		if j+1 < len(s) && s[j+1] == '>' {
			return tag, j + 2, true, true
		}
		return "", 0, false, false
	}
	if !isXMLSpaceByte(s[j]) {
		return "", 0, false, false
	}
	var quote byte
	for k := j + 1; k < len(s); k++ {
		c := s[k]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '>':
			return tag, k + 1, s[k-1] == '/', true
		}
	}
	return "", 0, false, false
}

func matchCloseTag(s, tag string) (end int, ok bool) {
	if !strings.HasPrefix(s, "</") || !strings.HasPrefix(s[2:], tag) {
		return 0, false
	}
	k := 2 + len(tag)
	for k < len(s) && isXMLSpaceByte(s[k]) {
		k++
	}
	if k < len(s) && s[k] == '>' {
		return k + 1, true
	}
	return 0, false
}

func stripLeadingPersonaBlock(s string) (string, bool) {
	trimmed := strings.TrimLeftFunc(s, unicode.IsSpace)
	tag, pos, selfClosing, ok := matchOpenPersonaTag(trimmed)
	if !ok || selfClosing {
		return s, false
	}
	depth := 1
	for pos < len(trimmed) {
		rel := strings.IndexByte(trimmed[pos:], '<')
		if rel < 0 {
			return s, false
		}
		pos += rel
		if end, ok := matchCloseTag(trimmed[pos:], tag); ok {
			depth--
			pos += end
			if depth == 0 {
				return strings.TrimLeftFunc(trimmed[pos:], unicode.IsSpace), true
			}
			continue
		}
		if openTag, end, openSelfClosing, ok := matchOpenPersonaTag(trimmed[pos:]); ok && openTag == tag {
			if !openSelfClosing {
				depth++
			}
			pos += end
			continue
		}
		pos++
	}
	return s, false
}
