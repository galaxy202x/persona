package codexstart_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/screen"
)

const cxWinText = "First line of a synthetic message.\nSecond line, still the same message.\nThird and last line."

func cxWinTall() string {
	all := []string{"A synthetic message of many short lines."}
	for i := 2; i <= 40; i++ {
		all = append(all, fmt.Sprintf("line %d", i))
	}
	return strings.Join(all, "\n")
}

// TestCodexBoxShows moved verbatim from server/internal/node/codex_windows_send_test.go:
// the whole message is in the box, as the first message's check reads it, with at most
// Codex's status row under it (Orca without blank rows, Codex without its shortcuts hint
// while the box holds text).
func TestCodexBoxShows(t *testing.T) {
	chip := fmt.Sprintf("[Pasted Content %d chars]", len([]rune(cxWinText)))
	first2 := strings.Join(strings.Split(cxWinText, "\n")[:2], "\n")
	for _, tc := range []struct {
		draft string
		want  bool
	}{
		{cxWinText, true},
		{strings.ReplaceAll(cxWinText, " ", "\n "), true}, // rows the pane wrapped
		{cxWinText + "\ngpt-6 low · ~\\project", true},
		{cxWinText + "\ngpt-6 low · /work/project", true},
		{cxWinText + "\ngpt-6 low · C:\\Users\\me\\project", true},
		{cxWinText + "\ngpt-6 low ·\n~\\a\\long\\project\\path", true}, // the status row wrapped
		{chip, true},
		{chip + "\ngpt-6 low · ~\\project", true},
		{"", false},
		{"Ask Codex to do anything\ngpt-6 low · ~\\project", false},
		{first2, false},
		{first2 + "\ngpt-6 low · ~\\project", false},
		{cxWinText + "\nsomething else typed in the box", false},
		{cxWinText + "\nsomething else typed in the box\ngpt-6 low · ~\\project", false}, // not part of the status row
		{"[Pasted Content 12 chars]\ngpt-6 low · ~\\project", false},
	} {
		if got := codexstart.BoxShows(tc.draft, cxWinText); got != tc.want {
			t.Errorf("BoxShows(%q) = %v, want %v", tc.draft, got, tc.want)
		}
	}
	// A box too short for the message shows its end, which is enough once it shows that end over enough rows.
	tall := cxWinTall()
	rows := strings.Split(tall, "\n")
	status := "\ngpt-6 low · ~\\project"
	for _, tc := range []struct {
		draft string
		want  bool
	}{
		{strings.Join(rows[4:], "\n") + status, true},                                  // lines 5 to 40
		{"short lines.\n" + strings.Join(rows[1:], "\n"), true},                        // its top row a wrapped line's end
		{strings.Join(rows[37:], "\n") + status, false},                                // three rows: too few to tell
		{strings.Join(rows[4:30], "\n") + status, false},                               // not the end
		{strings.Join(rows[4:], "\n") + "\nline 41" + status, false},                   // more than the message
		{strings.Join(rows[4:20], "\n") + "\n" + strings.Join(rows[30:], "\n"), false}, // a part left out
	} {
		if got := codexstart.BoxShows(tc.draft, tall); got != tc.want {
			t.Errorf("BoxShows(%q) = %v, want %v", tc.draft, got, tc.want)
		}
	}
}

func TestPasteShowWaitCapsAtMax(t *testing.T) {
	timing := codexstart.DefaultPasteTiming()
	if got := timing.ShowWait("hello"); got != 2*time.Second+10*time.Millisecond {
		t.Fatalf("short wait = %v", got)
	}
	huge := strings.Repeat("a", 50000)
	if got := timing.ShowWait(huge); got != codexstart.PasteShowMax {
		t.Fatalf("capped wait = %v, want %v", got, codexstart.PasteShowMax)
	}
}

func TestPasteSubmitRequiresTwoConsecutiveShownLooks(t *testing.T) {
	var sentText []string
	var sentKeys [][]string
	looks := 0
	now := time.Unix(1700000000, 0)
	err := codexstart.PasteSubmit(context.Background(), "pane-1", cxWinText, codexstart.PasteSubmitPorts{
		SendText: func(_ context.Context, _ string, text string) error {
			sentText = append(sentText, text)
			return nil
		},
		SendKeys: func(_ context.Context, _ string, keys ...string) error {
			sentKeys = append(sentKeys, keys)
			return nil
		},
		Paste:         func(s string) string { return "<P>" + s + "</P>" },
		InertControls: func(s string) string { return s },
		Screen: func(context.Context, string) (screen.CodexScreen, error) {
			looks++
			if looks < 3 {
				return screen.CodexScreen{View: screen.CodexComposer, Draft: ""}, nil
			}
			// Blink once on look 4 to verify two *consecutive* looks are required.
			if looks == 4 {
				return screen.CodexScreen{View: screen.CodexComposer, Draft: ""}, nil
			}
			return screen.CodexScreen{View: screen.CodexComposer, Draft: cxWinText + "\ngpt-6 low · ~\\project"}, nil
		},
		Uncertain:   func(err error) error { return err },
		PasteUnseen: func(context.Context, time.Duration) error { return errors.New("unseen") },
		Wait: func(_ context.Context, d time.Duration) bool {
			now = now.Add(d)
			return true
		},
		Now:      func() time.Time { return now },
		ShowWait: time.Second,
		Step:     10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("PasteSubmit: %v", err)
	}
	if len(sentText) != 1 || sentText[0] != "<P>"+cxWinText+"</P>" {
		t.Fatalf("sentText = %q", sentText)
	}
	if len(sentKeys) != 1 || len(sentKeys[0]) != 1 || sentKeys[0][0] != "enter" {
		t.Fatalf("sentKeys = %v, want single enter", sentKeys)
	}
	if looks != 6 {
		t.Fatalf("looks = %d, want 6 (two consecutive shown looks after blink)", looks)
	}
}

func TestPasteSubmitTimeoutSkipsEnterAndMarksUncertain(t *testing.T) {
	var sentKeys int
	var uncertainCalled bool
	now := time.Unix(1700000000, 0)
	sentinel := errors.New("paste unseen")
	err := codexstart.PasteSubmit(context.Background(), "pane-1", cxWinText, codexstart.PasteSubmitPorts{
		SendText: func(context.Context, string, string) error { return nil },
		SendKeys: func(context.Context, string, ...string) error {
			sentKeys++
			return nil
		},
		Screen: func(context.Context, string) (screen.CodexScreen, error) {
			return screen.CodexScreen{View: screen.CodexComposer, Draft: ""}, nil
		},
		Uncertain: func(err error) error {
			uncertainCalled = true
			return err
		},
		PasteUnseen: func(context.Context, time.Duration) error { return sentinel },
		Wait: func(_ context.Context, d time.Duration) bool {
			now = now.Add(d)
			return true
		},
		Now:      func() time.Time { return now },
		ShowWait: 50 * time.Millisecond,
		Step:     20 * time.Millisecond,
	})
	if !errors.Is(err, sentinel) || !uncertainCalled || sentKeys != 0 {
		t.Fatalf("err=%v uncertain=%v sentKeys=%d", err, uncertainCalled, sentKeys)
	}
}
