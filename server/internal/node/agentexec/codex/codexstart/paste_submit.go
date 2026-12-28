package codexstart

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/screen"
)

// PasteShowMax caps the wait for the longest pasted messages to appear in the
// Codex terminal composer on Windows.
const PasteShowMax = 30 * time.Second

// boxTailRows is how many rows a box must show of a message's end for boxEndShown.
const boxTailRows = 8

// PasteTiming is how a send pastes into Codex's box. The zero value leaves the paste and its Enter to the host's prompt.
// It is an alias of an unexported struct, as the ports below.
type PasteTiming = pasteTiming

type pasteTiming struct {
	// Waits: the send pastes and presses Enter itself, once the box shows the paste. Only where a terminal hands a
	// program a paste as key presses (Windows' ConPTY); elsewhere it delivers the paste whole.
	Waits bool
	// ShowBase is how long the box may take to show a paste, and PerRune the time added for each character of it.
	ShowBase, PerRune time.Duration
}

// DefaultPasteTiming is this system's: Windows took about 0.8 ms a character to show a paste of 800 (Orca 1.4.287,
// Codex 0.164); twice that keeps room for a busier machine.
func DefaultPasteTiming() PasteTiming {
	return PasteTiming{Waits: runtime.GOOS == "windows", ShowBase: 2 * time.Second, PerRune: 2 * time.Millisecond}
}

// ShowWait is how long PasteSubmit waits for the composer to display text.
func (t pasteTiming) ShowWait(text string) time.Duration {
	return min(t.ShowBase+time.Duration(len([]rune(text)))*t.PerRune, PasteShowMax)
}

// PasteSubmitPorts are the node-owned terminal/clock boundaries PasteSubmit needs.
// Exposed via a type alias over an unexported struct so the library adds no
// exported-field record.
type PasteSubmitPorts = pasteSubmitPorts

type pasteSubmitPorts struct {
	SendText      func(ctx context.Context, pane, text string) error
	SendKeys      func(ctx context.Context, pane string, keys ...string) error
	Paste         func(text string) string
	InertControls func(text string) string
	Screen        func(ctx context.Context, pane string) (screen.CodexScreen, error)
	OnError       func(pane string, err error)
	Uncertain     func(err error) error
	PasteUnseen   func(ctx context.Context, wait time.Duration) error
	Wait          func(ctx context.Context, d time.Duration) bool
	Now           func() time.Time
	ShowWait      time.Duration
	Step          time.Duration
}

// PasteSubmit pastes text into Codex's box and presses Enter once two consecutive
// looks show all of it there (BoxShows): the ConPTY keys have stopped coming, so
// Enter is not taken into the paste. If the box does not show the text within
// ShowWait, nothing is pressed and delivery is unknown.
func PasteSubmit(ctx context.Context, pane, text string, p PasteSubmitPorts) error {
	payload := text
	if p.InertControls != nil {
		payload = p.InertControls(payload)
	}
	if p.Paste != nil {
		payload = p.Paste(payload)
	}
	if err := p.SendText(ctx, pane, payload); err != nil {
		return err
	}
	now := p.Now
	if now == nil {
		now = time.Now
	}
	deadline := now().Add(p.ShowWait)
	for shown := 0; shown < 2; {
		if !p.Wait(ctx, p.Step) {
			return p.Uncertain(ctx.Err())
		}
		s, err := p.Screen(ctx, pane)
		if err != nil {
			if p.OnError != nil {
				p.OnError(pane, err)
			}
			return p.Uncertain(err)
		}
		if s.View == screen.CodexComposer && BoxShows(s.Draft, text) {
			shown++
			continue
		}
		shown = 0
		if now().After(deadline) {
			return p.Uncertain(p.PasteUnseen(ctx, p.ShowWait))
		}
	}
	err := p.SendKeys(ctx, pane, "enter")
	if err != nil && p.OnError != nil {
		p.OnError(pane, err)
	}
	return p.Uncertain(err)
}

// TypeAndSubmitPorts are the node-owned terminal/clock boundaries TypeAndSubmit needs.
type TypeAndSubmitPorts = typeAndSubmitPorts

type typeAndSubmitPorts struct {
	SendText      func(ctx context.Context, pane, text string) error
	SendKeys      func(ctx context.Context, pane string, keys ...string) error
	Paste         func(text string) string
	InertControls func(text string) string
	Screen        func(ctx context.Context, pane string) (screen.CodexScreen, error)
	OnError       func(pane string, err error)
	Uncertain     func(err error) error
	PasteUnseen   func(view string) error
	Wait          func(d time.Duration)
	Now           func() time.Time
	Timeout       time.Duration
	Step          time.Duration
}

// TypeAndSubmit pastes text into an empty Codex input box as one paste and presses
// Enter once shows reports the composer holds it. Callers check the empty box first.
func TypeAndSubmit(ctx context.Context, pane, text string, shows func(draft, pasted string) bool, p TypeAndSubmitPorts) error {
	if p.InertControls != nil {
		text = p.InertControls(text)
	}
	payload := text
	if p.Paste != nil {
		payload = p.Paste(payload)
	}
	if err := p.SendText(ctx, pane, payload); err != nil {
		return err
	}
	now := p.Now
	if now == nil {
		now = time.Now
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	var s screen.CodexScreen
	for deadline := now().Add(timeout); ; {
		if p.Wait != nil {
			p.Wait(p.Step)
		} else {
			time.Sleep(p.Step)
		}
		var err error
		if s, err = p.Screen(ctx, pane); err != nil {
			if p.OnError != nil {
				p.OnError(pane, err)
			}
			return p.Uncertain(err)
		}
		if s.View == screen.CodexComposer && shows(s.Draft, text) {
			break
		}
		if now().After(deadline) {
			return p.Uncertain(p.PasteUnseen(s.View))
		}
	}
	err := p.SendKeys(ctx, pane, "enter")
	if err != nil && p.OnError != nil {
		p.OnError(pane, err)
	}
	return p.Uncertain(err)
}

// SubmitQuestionReply submits an answer after the caller has checked the composer.
// Herdr Core only supports whole prompts; an ambiguous prompt must never be retried
// with separate paste or Enter operations. Other hosts keep their checked paste.
func SubmitQuestionReply(ctx context.Context, pane, text string,
	typeReply func(context.Context, string, string, func(string, string) bool) error,
	prompt func(context.Context, string, string) error,
	refusal, uncertain func(error) error) error {
	if host.ParsePane(pane).Kind != host.HerdrCore {
		return typeReply(ctx, pane, text, BoxShows)
	}
	err := prompt(ctx, pane, text)
	if refused := refusal(err); refused != nil {
		return refused
	}
	return uncertain(err)
}

// ConfirmSubmittedPorts are the node-owned terminal/clock boundaries ConfirmSubmitted needs.
type ConfirmSubmittedPorts = confirmSubmittedPorts

type confirmSubmittedPorts struct {
	Screen         func(ctx context.Context, pane string) (screen.CodexScreen, error)
	OnError        func(pane string, err error)
	Uncertain      func(err error) error
	Wait           func(ctx context.Context, d time.Duration) bool
	ConfirmTimeout time.Duration
	Step           time.Duration
}

// ConfirmSubmitted confirms that a terminal send left the composer, not just that
// the host accepted Enter. A remaining draft or another view is never cleared,
// submitted again, or treated as proof of delivery.
func ConfirmSubmitted(ctx context.Context, pane string, p ConfirmSubmittedPorts) error {
	confirm, cancel := context.WithTimeout(ctx, p.ConfirmTimeout)
	defer cancel()
	for {
		if !p.Wait(confirm, p.Step) {
			return p.Uncertain(fmt.Errorf("Codex submission was not confirmed; check the computer before sending again: %w", confirm.Err()))
		}
		s, err := p.Screen(confirm, pane)
		if err != nil {
			if p.OnError != nil {
				p.OnError(pane, err)
			}
			return p.Uncertain(err)
		}
		if s.View == screen.CodexComposer && s.Draft == "" {
			return nil
		}
	}
}

// BoxShows reports whether draft holds all of text (as FirstPromptShown reads it:
// the text itself or Codex's [Pasted Content N chars] chips adding up to it), or
// a box too short for it shows its end (boxEndShown), with at most Codex's status
// row under it.
func BoxShows(draft, text string) bool {
	rows := strings.Split(draft, "\n")
	for k := 0; k <= screen.CodexStatusWrapRows && k < len(rows); k++ {
		if k > 0 && !screen.CodexStatusRow(rows[len(rows)-k:]...) {
			continue
		}
		box := rows[:len(rows)-k]
		if FirstPromptShown(strings.Join(box, "\n"), text) || boxEndShown(box, text) {
			return true
		}
	}
	return false
}

// boxEndShown reports whether box shows the end of text, and nothing else, over
// at least boxTailRows non-empty rows.
func boxEndShown(box []string, text string) bool {
	rows := 0
	for _, r := range box {
		if strings.TrimSpace(r) != "" {
			rows++
		}
	}
	squash := func(s string) string { return strings.Join(strings.Fields(s), "") }
	return rows >= boxTailRows && strings.HasSuffix(squash(text), squash(strings.Join(box, "\n")))
}
