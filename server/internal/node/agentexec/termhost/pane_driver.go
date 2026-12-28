package termhost

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
)

const (
	// ctrlCFirstWait is the pause between the first and second Ctrl+C of a terminal close.
	ctrlCFirstWait = 200 * time.Millisecond
	// ctrlCSecondWait is the pause after the second Ctrl+C, before the tab is closed.
	ctrlCSecondWait = 500 * time.Millisecond
)

// PaneDriver quits the Agent in one pane and closes its tab. The keys are the same whether the pane runs Claude Code,
// Codex or another CLI, so it names no agent. The node resolves the host and pane and owns every state change around the
// keys; the driver only performs the host calls.
type PaneDriver struct {
	host host.Host
	pane host.PaneRef

	// organizer closes the pane or its tab for a live Agent's close. It is nil when the driver only quits.
	organizer host.Organizer
	space     string
	slot      string

	// before rechecks the session before each irreversible step of a close. It is a read-only check the node owns;
	// a non-nil error stops the sequence and is returned unchanged.
	before func() error
}

// NewPaneDriver binds a driver to the pane ref resolved on host.
func NewPaneDriver(h host.Host, pane host.PaneRef) *PaneDriver {
	return &PaneDriver{host: h, pane: pane}
}

// NewPaneCloseDriver binds the organizer and the read-only recheck used by a live Agent's close.
func NewPaneCloseDriver(h host.Host, organizer host.Organizer, pane host.PaneRef, space, slot string, before func() error) *PaneDriver {
	return &PaneDriver{host: h, pane: pane, organizer: organizer, space: space, slot: slot, before: before}
}

var _ agentexec.Closer = (*PaneDriver)(nil)

// Close quits a live Agent with Ctrl+C twice, rechecking before each press, and closes its tab through the
// organizer. A non-pane-not-found error on either Ctrl+C is ignored and the sequence continues; a
// pane-not-found error stops the sequence and is returned unchanged. The organizer's error,
// including pane-not-found, is returned for the caller to settle.
func (d *PaneDriver) Close(ctx context.Context, _ agentexec.Binding, _ agentexec.CloseRequest) (agentexec.CloseAnswer, error) {
	if err := d.pressCtrlC(ctx, false, d.before); err != nil {
		return agentexec.CloseAnswer{}, err
	}
	if d.before != nil {
		if err := d.before(); err != nil {
			return agentexec.CloseAnswer{}, err
		}
	}
	return agentexec.CloseAnswer{}, d.organizer.Close(ctx, d.pane, d.space, d.slot)
}

// Quit sends Ctrl+C twice to a pane whose Agent already exited and whose occupant was confirmed, rechecking before
// each press. Every key error stops the sequence and is returned unchanged for the caller to classify (a gone pane
// is settled by the caller too). The caller closes the pane itself after Quit returns.
func (d *PaneDriver) Quit(ctx context.Context, before func() error) error {
	return d.pressCtrlC(ctx, true, before)
}

// pressCtrlC sends Ctrl+C twice, waiting ctrlCFirstWait and ctrlCSecondWait between presses. When strict is false a
// key error other than pane-not-found is ignored and the sequence continues; when strict is true every key error
// stops it and is returned. A pane-not-found error always stops the sequence and is returned unchanged.
func (d *PaneDriver) pressCtrlC(ctx context.Context, strict bool, before func() error) error {
	for _, wait := range []time.Duration{ctrlCFirstWait, ctrlCSecondWait} {
		if before != nil {
			if err := before(); err != nil {
				return err
			}
		}
		err := d.host.SendKeys(ctx, d.pane, "ctrl+c")
		if herdr.IsPaneNotFound(err) {
			return err
		}
		if err != nil && strict {
			return err
		}
		time.Sleep(wait)
	}
	return nil
}
