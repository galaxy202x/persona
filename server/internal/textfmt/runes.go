package textfmt

import "strings"

// ClipRunes keeps at most n runes of s; a budget of 0 or less leaves nothing.
func ClipRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// CmpOr returns s when it contains non-whitespace text, otherwise fallback.
func CmpOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
