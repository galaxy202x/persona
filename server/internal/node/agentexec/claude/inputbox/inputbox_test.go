package inputbox

import (
	"strings"
	"testing"
	"time"
)

func TestAdded(t *testing.T) {
	for _, c := range []struct {
		before, after string
		want          bool
	}{
		{"fix", "fixz", true},
		{"fix", "zfix", true},
		{"fix", "fizx", true},
		{"fix the test", "fix the test   z", true},
		{"line one\nline two", "line one\nline twoz", true},
		{"fix", "fix", false},
		{"fix", "z", false},
		{"fix", "fixzz", false},
		{"fix", "fiz", false},
		{"fix", "hfixz", false},
	} {
		if got := Added(c.before, c.after, "z"); got != c.want {
			t.Errorf("Added(%q, %q) = %v", c.before, c.after, got)
		}
	}
}

// A draft the probe found is taken as still there while the box shows the same text: a retried change types nothing.
func TestDraftMemory(t *testing.T) {
	var m DraftMemory
	if m.Seen("p", "fix") {
		t.Fatal("seen before noted")
	}
	m.Note("p", "fix")
	if !m.Seen("p", "fix") || m.Seen("p", "fix it") || m.Seen("q", "fix") {
		t.Fatal("memory by pane and text")
	}
	m.texts["p"] = draftSeen{text: "fix", at: time.Now().Add(-draftKeep)}
	if m.Seen("p", "fix") {
		t.Fatal("kept past draftKeep")
	}
	m.Note("p", "fix")
	m.Forget("p")
	if m.Seen("p", "fix") {
		t.Fatal("kept after forget")
	}
}

func TestOneRow(t *testing.T) {
	for text, want := range map[string]bool{"fix the flaky test": true, "修复这个测试": true, "": false,
		"line one\nline two": false, strings.Repeat("g", 116) + "\ng": false} {
		if got := OneRow(text); got != want {
			t.Errorf("OneRow(%q) = %v", text, got)
		}
	}
}
