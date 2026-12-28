package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/inputbox"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
)

// The box probe (#17042): telling Claude Code's grey suggested next message from a typed draft on a screen read
// without colors (Orca's). Both come back as the same text in the input box, but they take a typed character
// differently: the suggestion goes away and the box holds only that character, while a draft keeps its text and gets
// the character added at the cursor. So before a slash command goes into a box that shows text, the probe types one
// sentinel character, reads the box, and erases the character with one backspace. Enter is never pressed.
//
// Checked on an isolated Orca 1.4.284 with Claude Code 2.1.331, docs/integrations/orca.md "The box probe (#17042)":
// the sentinel replaces the suggestion (a typed letter does so also when the suggestion starts with it) and the
// suggestion comes back after the backspace; a draft (one line, several lines, ending in spaces, the cursor inside it,
// the suggestion taken with Tab) gets the sentinel at the cursor and is exactly as before after the backspace; nothing
// is submitted; the box answers a key within about 35 ms. In vim mode's NORMAL state the sentinel does nothing, which
// the probe reads as "cannot tell".
//
// Every step is checked before the next: the box must read the same twice before anything is typed (nobody is typing
// at the computer, Claude is not redrawing it), the sentinel is erased only when the box shows exactly the expected
// change, and the box must read as before once it is erased. Anything else stops the probe and refuses the command
// ("cannot tell"); a backspace is never pressed on a guess. All reads and keys go to one terminal process (the host's
// pinnedBox).

// boxSentinel is the character the probe types. Claude Code's prompt gives a leading z no meaning (unlike / ! # @ ? &
// and space), it does not start any history or command completion, and in vim mode's NORMAL state Claude Code's vim
// keys leave it alone (x, s, r, ~ and the motions would edit the text).
const boxSentinel = "z"

// boxBackspace is the key that erases the sentinel (DEL, what a terminal sends for backspace).
const boxBackspace = "\x7f"

// Timing of the probe (variables so a test can shorten them).
var (
	boxSteady = 250 * time.Millisecond // between the two reads that must agree before the sentinel goes in
	boxLook   = 40 * time.Millisecond  // between reads while waiting for the box to change
	boxWait   = 2 * time.Second        // how long a key may take to show in the box
)

// boxProbeHost is a host that can pin one terminal for the probe: orcaHost, whose screens have no colors, and herdrHost,
// for a message into a box whose colors cannot be read or say nothing (holdsSuggestion).
type boxProbeHost interface {
	PinBox(ctx context.Context, pane host.PaneRef) (pinnedBox, error)
}

// pinnedBox is one terminal held to the process it ran when pinned: a read or a key after that process went away
// fails instead of reaching another. Pinning checked that an agent is in front and no permission dialog is open.
type pinnedBox interface {
	// Read is the visible screen as plain text, the input box's text in its row (host.Host.Read's form).
	Read(ctx context.Context) (string, error)
	// Type writes text into the terminal as is: no paste, no enter.
	Type(ctx context.Context, text string) error
}

// boxVerdict is what the probe found in a box that showed text, a closed set with one constructor per value
// (docs/server/architecture.md "Closed sets and lifecycles"). It is comparable. The zero boxVerdict is boxUnclear, so a
// verdict nobody set refuses the command.
type boxVerdict struct{ verdict uint8 }

// boxUnclear is a box the probe could not tell: nothing may be typed.
func boxUnclear() boxVerdict { return boxVerdict{} }

// boxDraft is a box whose text is typed: nothing may be typed.
func boxDraft() boxVerdict { return boxVerdict{verdict: 1} }

// boxSuggestion is a box that holds only Claude's suggestion: the box is free.
func boxSuggestion() boxVerdict { return boxVerdict{verdict: 2} }

// String names the verdict, for a test's failure.
func (v boxVerdict) String() string {
	switch v {
	case boxDraft():
		return "draft"
	case boxSuggestion():
		return "suggestion"
	}
	return "unclear"
}

// boxText is the text of the box b shows (tuiPromptText); ok false when it cannot be read or shows no box.
func boxText(ctx context.Context, b pinnedBox) (string, bool) {
	s, err := b.Read(ctx)
	if err != nil {
		return "", false
	}
	return modelpool.TuiPromptText(s)
}

// waitBoxChange reads the box until it is no longer was; ok false when it did not change in time or went away.
func waitBoxChange(ctx context.Context, b pinnedBox, was string) (string, bool) {
	for end := time.Now().Add(boxWait); ; {
		if now, ok := boxText(ctx, b); !ok {
			return "", false
		} else if now != was {
			return now, true
		}
		if time.Now().After(end) || !sleepCtx(ctx, boxLook) {
			return "", false
		}
	}
}

// probeBox runs the probe on b, whose box showed before (not empty). why says what stopped a probe that could not
// tell, for the log.
func probeBox(ctx context.Context, b pinnedBox, before string) (v boxVerdict, why string) {
	// The box as the caller saw it, twice a moment apart: nobody typing, nothing redrawing it.
	for i := range 2 {
		if i > 0 && !sleepCtx(ctx, boxSteady) {
			return boxUnclear(), "cancelled"
		}
		if now, ok := boxText(ctx, b); !ok || now != before {
			return boxUnclear(), "the box changed before the probe"
		}
	}
	waitChange := func(was string) (string, bool) { return waitBoxChange(ctx, b, was) }
	if err := b.Type(ctx, boxSentinel); err != nil {
		return boxUnclear(), "the sentinel did not go in: " + err.Error()
	}
	after, ok := waitChange(before)
	switch {
	case !ok:
		// Nothing to erase that the box shows (vim's NORMAL state ignores the key): no backspace on a guess.
		return boxUnclear(), "the box did not show the sentinel"
	case after == boxSentinel:
		v = boxSuggestion()
	case inputbox.Added(before, after, boxSentinel):
		v = boxDraft()
	default:
		return boxUnclear(), "the box changed another way"
	}
	if err := b.Type(ctx, boxBackspace); err != nil {
		return boxUnclear(), "the backspace did not go in: " + err.Error()
	}
	final, ok := waitChange(after)
	switch {
	case !ok:
		return boxUnclear(), "the box did not show the backspace"
	case final == before, v == boxSuggestion() && final == "":
		return v, ""
	}
	return boxUnclear(), "the box is not as before after the backspace"
}

// Clearing a probed draft (#19340): a send whose user saw a draft refused and chose "clear and send" (clear_draft)
// names the draft it may clear. Checked on an isolated Orca 1.4.284 with Claude Code 2.1.331, docs/integrations/orca.md
// "The box probe (#17042)": ctrl+k then ctrl+u (herdr's clear, screen.ClearKeys) empty a draft that fills one row of
// the box wherever the cursor is in it (in vim mode's INSERT state too), and Claude's suggestion comes back; over the
// suggestion alone they change nothing on the screen; a draft of several rows (pasted lines, or one long line wrapped)
// loses only the cursor's row. Orca's draft puts each row of the box on a line of its own, a wrapped line's rows too, so
// a draft of one line is one row (inputbox.OneRow): only such a draft is offered for clearing, and cleared.

// boxClearKeys are ctrl+k (the row after the cursor) and ctrl+u (the row before it), as a terminal sends them.
var boxClearKeys = []string{"\x0b", "\x15"}

// Timing of the clear (variables so a test can shorten them).
var (
	boxKeyGap = 40 * time.Millisecond  // between the clear's two keys: each its own key, never read as one paste
	boxSettle = 150 * time.Millisecond // how long the box must read the same after the clear before it is judged
)

// clearBox empties the box b shows draft in, for a send whose user chose to clear that draft, and confirms it: the
// box is probed again (it must still show draft, and draft must be typed), cleared with ctrl+k ctrl+u, read until it
// settles, and then must be empty or show only Claude's suggestion (probed once more). boxSuggestion: the box is free
// (draft was the suggestion after all and nothing was cleared, or it was cleared). boxDraft: text is still typed in
// the box (left). boxUnclear: it cannot tell (left: the box as last read); why says what stopped it, for the log.
// Only a draft of one row may be handed in (inputbox.OneRow): the clear empties no more than the cursor's row.
func clearBox(ctx context.Context, b pinnedBox, draft string) (v boxVerdict, left, why string) {
	switch v, why := probeBox(ctx, b, draft); v {
	case boxSuggestion():
		return boxSuggestion(), "", ""
	case boxUnclear():
		return boxUnclear(), draft, why
	}
	for i, k := range boxClearKeys {
		if i > 0 && !sleepCtx(ctx, boxKeyGap) {
			return boxUnclear(), draft, "cancelled"
		}
		if err := b.Type(ctx, k); err != nil {
			return boxUnclear(), draft, "the clear did not go in: " + err.Error()
		}
	}
	now, ok := settledBox(ctx, b, draft)
	switch {
	case !ok:
		return boxUnclear(), draft, "the box did not settle after the clear"
	case modelpool.PromptTextEmpty(now):
		return boxSuggestion(), "", ""
	}
	switch v, why := probeBox(ctx, b, now); v {
	case boxSuggestion():
		return boxSuggestion(), "", ""
	case boxDraft():
		return boxDraft(), now, "text is left in the box after the clear"
	default:
		return boxUnclear(), now, why
	}
}

// settledBox reads the box until it no longer shows was and then reads the same for boxSettle (the clear's keys may
// show one at a time); ok false when it did not change within boxWait, kept changing, or could not be read.
func settledBox(ctx context.Context, b pinnedBox, was string) (string, bool) {
	now, ok := waitBoxChange(ctx, b, was)
	if !ok {
		return "", false
	}
	for end, since := time.Now().Add(boxWait), time.Now(); ; {
		if !sleepCtx(ctx, boxLook) {
			return "", false
		}
		next, ok := boxText(ctx, b)
		switch {
		case !ok:
			return "", false
		case next != now:
			now, since = next, time.Now()
		case time.Since(since) >= boxSettle:
			return now, true
		}
		if time.Now().After(end) {
			return "", false
		}
	}
}

// probeClaudeBox tells what the text in Claude's box on a plain screen is, before a message or a command is typed
// into it. probed is false when the pane's host cannot probe (botmux, herdr-core: then any text counts as typed). err
// is why the terminal could not be pinned for the probe (no agent in front, a permission dialog…; v is boxUnclear),
// nothing typed.
func (n *Node) probeClaudeBox(ctx context.Context, pane, text string) (v boxVerdict, probed bool, err error) {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return boxUnclear(), false, nil
	}
	p, ok := h.(boxProbeHost)
	if !ok {
		return boxDraft(), false, nil
	}
	if n.boxDrafts.Seen(pane, text) {
		return boxDraft(), true, nil
	}
	b, err := p.PinBox(ctx, ref)
	if errors.Is(err, errBoxUnfenced) {
		return boxDraft(), false, nil
	}
	if err != nil {
		n.logf("box probe in %s: not run: %v", pane, err)
		return boxUnclear(), true, err
	}
	v, why := probeBox(ctx, b, text)
	switch v {
	case boxDraft():
		n.boxDrafts.Note(pane, text)
	case boxUnclear():
		// Never the box's text: only what stopped the probe.
		n.logf("box probe in %s: cannot tell: %s", pane, why)
	}
	return v, true, nil
}

// clearClaudeBox clears draft, the one-row text Claude's box on a plain screen shows, for a send whose user chose to
// clear it (clear_draft), and confirms the box is free after (clearBox): the draft memory is not trusted here, the
// box is probed again. The result is the box's state after, as claudeBox gives it; err as probeClaudeBox's.
func (n *Node) clearClaudeBox(ctx context.Context, pane, draft string) (boxState, error) {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return boxState{text: draft, draft: true, unclear: true}, nil
	}
	p, ok := h.(boxProbeHost)
	if !ok {
		return boxState{text: draft, draft: true, plain: true}, nil
	}
	b, err := p.PinBox(ctx, ref)
	if errors.Is(err, errBoxUnfenced) {
		return boxState{text: draft, draft: true, plain: true}, nil
	}
	if err != nil {
		n.logf("box clear in %s: not run: %v", pane, err)
		return boxState{text: draft, draft: true, unclear: true}, err
	}
	v, left, why := clearBox(ctx, b, draft)
	switch v {
	case boxSuggestion():
		n.boxDrafts.Forget(pane)
		n.logf("box clear in %s: the box is free", pane)
		return boxState{}, nil
	case boxDraft():
		n.logf("box clear in %s: text is left in the box", pane)
		n.boxDrafts.Note(pane, left)
		return boxState{text: left, draft: true}, nil
	}
	n.logf("box clear in %s: cannot tell: %s", pane, why)
	return boxState{text: left, draft: true, unclear: true}, nil
}

// herdrBox is one herdr pane held for the box probe. No process fences the keys: the box has just been read twice.
type herdrBox struct {
	h    *herdrHost
	pane host.PaneRef
}

func (h *herdrHost) PinBox(_ context.Context, pane host.PaneRef) (pinnedBox, error) {
	return herdrBox{h: h, pane: pane}, nil
}

// Read is the visible screen, or its bottom rows, where the box is, when herdr cuts a bigger answer (bottomRead).
func (b herdrBox) Read(ctx context.Context) (s string, err error) {
	for _, lines := range []int{60, 24, 12} {
		if s, err = b.h.Read(ctx, b.pane, host.ReadOpts{Source: "visible", Lines: lines}); !errors.Is(err, herdr.ErrTruncated) {
			break
		}
	}
	return s, err
}

func (b herdrBox) Type(ctx context.Context, text string) error {
	return b.h.SendText(ctx, b.pane, text)
}

// holdsSuggestion asks the box itself whether the text it shows is Claude's suggestion, which a message typed over it
// replaces (#46483): for a box whose colors cannot tell. False when the text is typed, or may be, and with nothing typed
// for a check that is not a message's: one that retries in the background would type into a box its owner may be using.
func (n *Node) holdsSuggestion(ctx context.Context, pane string, opts sendOpts) bool {
	h, ref, _ := n.paneHost(pane)
	p, ok := h.(boxProbeHost)
	if !ok || opts.lockedSession == "" {
		return false
	}
	if b, err := p.PinBox(ctx, ref); err == nil {
		if text, ok := boxText(ctx, b); ok && !modelpool.PromptTextEmpty(text) {
			box, _ := n.probedBox(ctx, pane, text)
			return !box.draft
		}
	}
	return false
}
