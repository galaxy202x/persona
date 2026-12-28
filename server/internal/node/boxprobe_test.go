package node

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
)

// fastBoxProbe shortens the box probe's waits for a test.
func fastBoxProbe(t *testing.T) {
	t.Helper()
	steady, look, wait, gap, settle := boxSteady, boxLook, boxWait, boxKeyGap, boxSettle
	boxSteady, boxLook, boxWait, boxKeyGap, boxSettle = time.Millisecond, 2*time.Millisecond, 150*time.Millisecond, time.Millisecond, 6*time.Millisecond
	t.Cleanup(func() { boxSteady, boxLook, boxWait, boxKeyGap, boxSettle = steady, look, wait, gap, settle })
}

// claudeBoxSim is Claude Code 2.1.331's input box as the box probe meets it on Orca 1.4.284 (checked live, #17042,
// #19340): the grey suggestion shows while nothing is typed and comes back once the box is empty again; a typed key
// goes in at the cursor; a backspace deletes the character before it; ctrl+k deletes the rest of the cursor's row (at
// its end, the line break after it) and ctrl+u the row before the cursor; the read is Orca's, the box's text trimmed in
// the ❯ row, further lines indented under it.
type claudeBoxSim struct {
	mu         sync.Mutex
	suggestion string
	typed      []rune
	cursor     int
	normal     bool // vim mode's NORMAL state: keys that are no vim command do nothing
	onType     func(s *claudeBoxSim, text string)
	reads      int
	readErr    error
	typedKeys  []string
}

func (s *claudeBoxSim) shown() string {
	if len(s.typed) == 0 {
		return s.suggestion
	}
	return strings.TrimSpace(string(s.typed))
}

func (s *claudeBoxSim) Read(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.readErr != nil {
		return "", s.readErr
	}
	lines := strings.Split(s.shown(), "\n")
	box := "❯ " + lines[0]
	for _, l := range lines[1:] {
		box += "\n  " + l
	}
	return "● Hello there, all done.\n" + orcaRule + "\n" + box + "\n" + orcaRule + "\n" + orcaManualFooter + "\n", nil
}

func (s *claudeBoxSim) Type(_ context.Context, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.typedKeys = append(s.typedKeys, text)
	if s.onType != nil {
		s.onType(s, text)
		return nil
	}
	switch {
	case s.normal:
	case text == boxBackspace:
		if s.cursor > 0 {
			s.typed = append(s.typed[:s.cursor-1:s.cursor-1], s.typed[s.cursor:]...)
			s.cursor--
		}
	case text == boxClearKeys[0]: // ctrl+k
		end := s.cursor
		for end < len(s.typed) && s.typed[end] != '\n' {
			end++
		}
		if end == s.cursor && end < len(s.typed) {
			end++ // at the row's end: the line break goes
		}
		s.typed = append(s.typed[:s.cursor:s.cursor], s.typed[end:]...)
	case text == boxClearKeys[1]: // ctrl+u
		start := s.cursor
		for start > 0 && s.typed[start-1] != '\n' {
			start--
		}
		s.typed = append(s.typed[:start:start], s.typed[s.cursor:]...)
		s.cursor = start
	default:
		r := []rune(text)
		s.typed = append(s.typed[:s.cursor:s.cursor], append(r, s.typed[s.cursor:]...)...)
		s.cursor += len(r)
	}
	return nil
}

func newBoxSim(suggestion, typed string) *claudeBoxSim {
	return &claudeBoxSim{suggestion: suggestion, typed: []rune(typed), cursor: len([]rune(typed))}
}

// The probe tells Claude's suggestion from typed text and leaves the box as it found it; anything it cannot read as
// one or the other stops it, and it never presses a backspace it cannot see the need for.
func TestProbeBox(t *testing.T) {
	fastBoxProbe(t)
	ctx := context.Background()
	text := func(s *claudeBoxSim) string {
		b, _ := s.Read(ctx)
		got, _ := modelpool.TuiPromptText(b)
		return got
	}
	for _, c := range []struct {
		name          string
		sim           *claudeBoxSim
		want          boxVerdict
		keys          string // what the probe typed, joined by |
		cursorFromEnd int
	}{
		{name: "suggestion", sim: newBoxSim("run the tests", ""), want: boxSuggestion(), keys: "z|\x7f"},
		{name: "suggestion starting with the sentinel", sim: newBoxSim("zip the logs", ""), want: boxSuggestion(), keys: "z|\x7f"},
		{name: "draft", sim: newBoxSim("run the tests", "fix the flaky test"), want: boxDraft(), keys: "z|\x7f"},
		{name: "draft ending in spaces", sim: newBoxSim("", "fix the test   "), want: boxDraft(), keys: "z|\x7f"},
		{name: "draft of two lines", sim: newBoxSim("", "line one\nline two"), want: boxDraft(), keys: "z|\x7f"},
		{name: "draft with the cursor inside", sim: newBoxSim("", "abc"), want: boxDraft(), keys: "z|\x7f", cursorFromEnd: 2},
		{name: "draft of the sentinel's letter", sim: newBoxSim("", "zz"), want: boxDraft(), keys: "z|\x7f"},
		{name: "suggestion taken with Tab", sim: newBoxSim("run the tests", "run the tests"), want: boxDraft(), keys: "z|\x7f"},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.sim.cursor -= c.cursorFromEnd
			before := text(c.sim)
			typed := string(c.sim.typed)
			v, why := probeBox(ctx, c.sim, before)
			if v != c.want {
				t.Fatalf("verdict %v (%s), want %v", v, why, c.want)
			}
			if got := strings.Join(c.sim.typedKeys, "|"); got != c.keys {
				t.Fatalf("typed %q, want %q", got, c.keys)
			}
			if string(c.sim.typed) != typed || text(c.sim) != before {
				t.Fatalf("box left as %q (%q), was %q (%q)", string(c.sim.typed), text(c.sim), typed, before)
			}
		})
	}

	// vim mode's NORMAL state ignores the key: nothing changes, so nothing is erased.
	s := newBoxSim("", "fix it")
	s.normal = true
	if v, why := probeBox(ctx, s, text(s)); v != boxUnclear() || strings.Join(s.typedKeys, "|") != "z" {
		t.Fatalf("NORMAL state: %v (%s), typed %q", v, why, s.typedKeys)
	}
	// The box changed between the caller's read and the probe's (someone typing at the computer): nothing typed.
	s = newBoxSim("run the tests", "")
	if v, _ := probeBox(ctx, s, "run the test"); v != boxUnclear() || len(s.typedKeys) != 0 {
		t.Fatalf("changed box: %v, typed %q", v, s.typedKeys)
	}
	// The key showed as something else (someone typed with it): the sentinel is not erased on a guess.
	s = newBoxSim("run the tests", "")
	s.onType = func(s *claudeBoxSim, text string) { s.typed = []rune("hz") }
	if v, _ := probeBox(ctx, s, text(s)); v != boxUnclear() || strings.Join(s.typedKeys, "|") != "z" {
		t.Fatalf("other change: %v, typed %q", v, s.typedKeys)
	}
	// The backspace did not bring the box back: cannot tell, whatever the sentinel showed.
	s = newBoxSim("", "fix it")
	s.onType = func(s *claudeBoxSim, text string) {
		if text == boxSentinel {
			s.typed = append(s.typed, 'z')
		} else {
			s.typed = []rune("fix i")
		}
	}
	if v, _ := probeBox(ctx, s, text(s)); v != boxUnclear() {
		t.Fatalf("backspace that took more: %v", v)
	}
	// A screen that cannot be read stops the probe before anything is typed.
	s = newBoxSim("run the tests", "")
	s.readErr = errors.New("terminal_handle_stale")
	if v, _ := probeBox(ctx, s, "run the tests"); v != boxUnclear() || len(s.typedKeys) != 0 {
		t.Fatalf("unreadable: %v, typed %q", v, s.typedKeys)
	}
}

// Clearing a draft for "clear and send" (#19340): the box is probed again, cleared with ctrl+k ctrl+u, and must then be
// empty or show only Claude's suggestion (probed once more). Anything else stops it with what the box shows.
func TestClearBox(t *testing.T) {
	fastBoxProbe(t)
	ctx := context.Background()
	text := func(s *claudeBoxSim) string {
		b, _ := s.Read(ctx)
		got, _ := modelpool.TuiPromptText(b)
		return got
	}
	const probe, clear = "z|\x7f", "\x0b|\x15"
	for _, c := range []struct {
		name          string
		sim           *claudeBoxSim
		cursorFromEnd int
		want          boxVerdict
		left, keys    string
	}{
		{name: "draft over a suggestion", sim: newBoxSim("run the tests", "fix the flaky test"), want: boxSuggestion(),
			keys: probe + "|" + clear + "|" + probe},
		{name: "draft, the cursor inside", sim: newBoxSim("run the tests", "abcdef"), cursorFromEnd: 3, want: boxSuggestion(),
			keys: probe + "|" + clear + "|" + probe},
		{name: "draft, no suggestion after", sim: newBoxSim("", "fix the test   "), want: boxSuggestion(), keys: probe + "|" + clear},
		{name: "the suggestion after all", sim: newBoxSim("run the tests", ""), want: boxSuggestion(), keys: probe},
		// Never handed in (inputbox.OneRow), but should it be: the confirmation finds the first row left.
		{name: "draft of two rows", sim: newBoxSim("run the tests", "line one\nline two"), want: boxDraft(), left: "line one",
			keys: probe + "|" + clear + "|" + probe},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.sim.cursor -= c.cursorFromEnd
			v, left, why := clearBox(ctx, c.sim, text(c.sim))
			if v != c.want || left != c.left {
				t.Fatalf("verdict %v left %q (%s), want %v %q", v, left, why, c.want, c.left)
			}
			if got := strings.Join(c.sim.typedKeys, "|"); got != c.keys {
				t.Fatalf("typed %q, want %q", got, c.keys)
			}
			if c.want == boxSuggestion() && strings.TrimSpace(string(c.sim.typed)) != "" {
				t.Fatalf("left typed %q", string(c.sim.typed))
			}
		})
	}

	// The box shows other text than the draft the user chose to clear: nothing typed, nothing cleared.
	s := newBoxSim("", "fix the flaky test, then run it")
	if v, left, _ := clearBox(ctx, s, "fix the flaky test"); v != boxUnclear() || left != "fix the flaky test" || len(s.typedKeys) != 0 {
		t.Fatalf("other text: %v %q, typed %q", v, left, s.typedKeys)
	}
	// The clear's keys change nothing (a box that ignores them): the box does not settle into anything else.
	s = newBoxSim("", "fix it")
	s.onType = func(s *claudeBoxSim, text string) {
		switch text {
		case boxSentinel:
			s.typed = append(s.typed, 'z')
		case boxBackspace:
			s.typed = s.typed[:len(s.typed)-1]
		}
	}
	if v, left, _ := clearBox(ctx, s, "fix it"); v != boxUnclear() || left != "fix it" || strings.Join(s.typedKeys, "|") != probe+"|"+clear {
		t.Fatalf("ignored clear: %v %q, typed %q", v, left, s.typedKeys)
	}
	if string(s.typed) != "fix it" {
		t.Fatalf("box left as %q", string(s.typed))
	}
	// Someone types into the box right after the clear: it is not taken for free.
	s = newBoxSim("", "fix it")
	cleared := false
	s.onType = func(s *claudeBoxSim, text string) {
		switch {
		case text == boxSentinel && !cleared:
			s.typed = append(s.typed, 'z')
		case text == boxBackspace && !cleared:
			s.typed = s.typed[:len(s.typed)-1]
		case text == boxClearKeys[1]:
			cleared, s.typed = true, []rune("new words")
		}
	}
	if v, left, _ := clearBox(ctx, s, "fix it"); v == boxSuggestion() || left != "new words" {
		t.Fatalf("typed after the clear: %v %q", v, left)
	}
}
