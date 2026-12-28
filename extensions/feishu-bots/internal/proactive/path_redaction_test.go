package proactive

import (
	"strings"
	"testing"
)

func TestSanitizeOutboundRedactsHostAbsolutePaths(t *testing.T) {
	paths := []string{
		"/home/alice/secret.env",
		"/private/var/folders/ab/secret.log",
		"/opt/app/config.yaml",
		"/etc/shadow",
		"/Library/Application Support/secret.db",
		"/workspace/repo/secret.env",
		"/usr/local/bin/secret",
		"/data/private/secret.json",
		"C:\\Users\\alice\\secret.txt",
		`\/home\/alice\/escaped.json`,
	}
	input := "failed at " + strings.Join(paths, " and ")
	got := SanitizeOutbound(input)
	for _, p := range paths {
		if strings.Contains(got, p) {
			t.Fatalf("SanitizeOutbound leaked host path %q in %q", p, got)
		}
	}
	if !strings.Contains(got, "[local-path]") {
		t.Fatalf("expected local path marker, got %q", got)
	}
	if got := SanitizeOutbound("see https://example.com/docs/guide"); strings.Contains(got, "[local-path]") {
		t.Fatalf("normal URL was over-redacted: %q", got)
	}
}
