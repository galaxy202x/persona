package dingtalk

import (
	"strings"
	"testing"
	"unicode"
)

func TestSanitizeFileNameDropsPathOnlyAndControlOnlyNames(t *testing.T) {
	for _, raw := range []string{"/", "///", "...", "..", ".", "\u0085", "\u0000\u0085"} {
		if got := sanitizeFileName(raw); got != "" {
			t.Errorf("sanitizeFileName(%q) = %q, want empty", raw, got)
		}
	}
	got := sanitizeFileName("dir/\u0085report\xff.pdf")
	if strings.ContainsAny(got, `/\`) || strings.IndexFunc(got, unicode.IsControl) >= 0 || strings.ContainsRune(got, '\uFFFD') {
		t.Fatalf("sanitizeFileName kept a separator, control or replacement rune: %q", got)
	}
	if got != "report.pdf" {
		t.Fatalf("sanitizeFileName = %q, want report.pdf", got)
	}
}
