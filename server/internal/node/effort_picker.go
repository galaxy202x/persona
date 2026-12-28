package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/screen"
)

// Claude Code's /effort picker is a settings picker: Esc closes it ("Cancelled") and nothing changes. Persona opens it
// to change a running session's effort (tuiSetEffort). When the picker is drawn late (a loaded computer), or a step
// after it is opened fails, the picker can be left open. It then holds the terminal: herdr calls the agent blocked,
// sends are refused as dialog_open and a later effort change takes the blocked agent for a working one. So every way out
// of tuiSetEffort after /effort was typed closes it and checks that it stayed closed. A picker that one of Persona's
// earlier changes left behind (or the user opened and walked away from) is closed before the next effort change, and
// by a send that asked to close notices (dismiss_notice).

// effortPickerSettle is how long a closed picker must stay off the screen before it counts as closed: a picker drawn
// after the Esc meant for it would otherwise stay. effortPickerPoll is the interval between reads. Tests shorten both.
var (
	effortPickerSettle = time.Second
	effortPickerPoll   = 200 * time.Millisecond
)

// closeEffortPicker presses Esc on the /effort picker in pane until it stays off the screen for effortPickerSettle,
// within a few seconds of its own: the caller's context may be the one that ran out mid-change. Only a picker at the bottom of
// the screen (modelpool.EffortPickerShown) gets Esc: a second Esc on Claude's empty box would open its rewind. A screen that cannot be read is an error; a picker still there after that is
// modelpool.ErrEffortPickerStuck. Nothing but Esc is pressed, and only while a picker is on the screen.
func (n *Node) closeEffortPicker(ctx context.Context, pane string) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var gone time.Time // when the picker was last seen gone, zero while it is shown
	for {
		s, err := n.readPane(cctx, pane, "visible", 60)
		if err != nil {
			return err
		}
		if modelpool.EffortPickerShown(screen.Plain(s)) {
			if (modesPaneDriver{n: n}).AwaitingInput(pane) {
				return dialogRefusal(screen.Plain(s))
			}
			gone = time.Time{}
			if err := n.sendKeys(cctx, pane, "esc"); err != nil {
				return err
			}
			n.forgetDialog(pane)
		} else if gone.IsZero() {
			gone = time.Now()
		} else if time.Since(gone) >= effortPickerSettle {
			return nil
		}
		select {
		case <-cctx.Done():
			return modelpool.ErrEffortPickerStuck
		case <-time.After(effortPickerPoll):
		}
	}
}

// strayEffortPicker reports whether pane's screen shows a /effort picker that holds it, and closes it when it does:
// closed true once it is gone (err nil). A screen with no picker leaves closed false and presses nothing.
func (n *Node) strayEffortPicker(ctx context.Context, pane string) (closed bool, err error) {
	s, err := n.readPane(ctx, pane, "visible", 60)
	if err != nil || !modelpool.EffortPickerShown(screen.Plain(s)) {
		return false, err
	}
	n.logf("pane %s: closing a /effort picker left open", pane)
	if err := n.closeEffortPicker(ctx, pane); err != nil {
		return false, err
	}
	return true, nil
}

// effortPickerNotice is the end of a dialog_open refusal for a /effort picker: Esc closes it with nothing changed, and a
// send that asks to close notices (dismiss_notice) closes it first. The hub matches it to word it (devices/held.go).
const effortPickerNotice = "它是 Claude Code 的思考强度选择框，按 Esc 关掉不会改动任何设置，可以让发送先关掉它再发。"

// closeStrayEffortPicker closes the /effort picker a send that asked to close notices (dismiss_notice) found on pane,
// and returns the screen after it (with colors when ansi, as the send's own check reads it). A picker that does not
// close refuses the send as the dialog it is: nothing was typed.
func (n *Node) closeStrayEffortPicker(ctx context.Context, pane string, ansi bool) (string, error) {
	n.logf("closing a /effort picker in %s before sending (dismiss_notice)", pane)
	if err := n.closeEffortPicker(ctx, pane); err != nil {
		if s, rerr := n.readPane(ctx, pane, "visible", 60); rerr == nil && modelpool.EffortPickerShown(screen.Plain(s)) {
			return "", dialogRefusal(screen.Plain(s))
		}
		return "", err
	}
	if ansi {
		if s, err := n.readPaneANSI(ctx, pane, "visible", 60); err == nil {
			return s, nil
		}
	}
	return n.readPane(ctx, pane, "visible", 60)
}
