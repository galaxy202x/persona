package assistantwire

import (
	"strings"
	"testing"
)

func TestNormalizeInboxFolder(t *testing.T) {
	long := strings.Repeat("x", 50)
	for in, want := range map[string]string{
		"":                           "",
		"  ":                         "",
		"work/alerts/engine":         "work/alerts/engine",
		" /work//alerts/ ":           "work/alerts",
		"work /  build   bot ":       "work/build bot",
		"../etc/./passwd":            "etc/passwd",
		`a\b`:                        "a/b",
		"a\tb/c\nd":                  "a b/c d",
		"Projects/Foo":               "Projects/Foo",
		"a/b/c/d/e/f/g/h":            "a/b/c/d/e/f",
		long:                         strings.Repeat("x", inboxFolderMaxSeg),
		"工作/告警":                      "工作/告警",
		"/":                          "",
		strings.Repeat(long+"/", 10): strings.TrimSuffix(strings.Repeat(strings.Repeat("x", 40)+"/", 4), "/"),
	} {
		if got := NormalizeInboxFolder(in); got != want {
			t.Errorf("NormalizeInboxFolder(%q) = %q, want %q", in, got, want)
		}
		if got := NormalizeInboxFolder(in); len(got) > inboxFolderMaxBytes {
			t.Errorf("NormalizeInboxFolder(%q) is %d bytes", in, len(got))
		}
	}
}
