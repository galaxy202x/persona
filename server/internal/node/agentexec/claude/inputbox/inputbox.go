// Package inputbox holds what the node's box probe decides about the text in Claude Code's input box without touching a
// terminal: whether a typed character was added to it, whether it fills one row, and which text was found typed. The
// probe itself, its reads and its keys stay in the node (boxprobe.go).
//
//persona:layer library
package inputbox

import (
	"strings"
	"sync"
	"time"
	"unicode"
)

// Added: after is before with key typed in at one place. Orca's draft drops the box's trailing spaces, which come back
// in front of a key typed after them.
func Added(before, after, key string) bool {
	trim := func(s string) string { return strings.TrimRightFunc(s, unicode.IsSpace) }
	for i := 0; i+len(key) <= len(after); i++ {
		if strings.HasPrefix(after[i:], key) && trim(after[:i]+after[i+len(key):]) == trim(before) {
			return true
		}
	}
	return false
}

// OneRow: the box's text fills one row of Claude's box, so ctrl+k ctrl+u empty it whole.
func OneRow(text string) bool { return text != "" && !strings.Contains(text, "\n") }

// DraftMemory remembers, per pane, the last text the probe found typed, so a check of the same box again (a retried
// change, a queued switch waiting on the box) refuses without typing into it once more. It never remembers a
// suggestion: Tab turns the suggestion into typed text that reads the same. The zero DraftMemory remembers nothing.
type DraftMemory struct {
	mu    sync.Mutex
	texts map[string]draftSeen
}

type draftSeen struct {
	text string
	at   time.Time
}

// draftKeep is how long a draft found by the probe is taken as still there when the box shows the same text.
const draftKeep = 10 * time.Minute

// Seen: the probe found text typed in pane's box a short while ago.
func (m *DraftMemory) Seen(pane, text string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.texts[pane]
	return ok && s.text == text && time.Since(s.at) < draftKeep
}

// Note remembers that text was found typed in pane's box.
func (m *DraftMemory) Note(pane, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.texts == nil {
		m.texts = map[string]draftSeen{}
	}
	for p, s := range m.texts {
		if time.Since(s.at) >= draftKeep {
			delete(m.texts, p)
		}
	}
	m.texts[pane] = draftSeen{text: text, at: time.Now()}
}

// Forget drops what the memory holds for pane: its draft was cleared.
func (m *DraftMemory) Forget(pane string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.texts, pane)
}
