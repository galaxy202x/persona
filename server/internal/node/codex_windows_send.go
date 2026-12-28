package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// A message to a Codex in a terminal on Windows (#19710). The terminal there (ConPTY, under Orca and herdr alike)
// hands Codex a paste as key presses, and Codex gathers them into one paste only once they stop coming: an Enter that
// comes among them goes into the paste instead of submitting it. The pure paste/wait/BoxShows state machine lives in
// agentexec/codex/codexstart; this file binds the node's terminal, clock and localization ports.

// codexSend sends to a Codex pane, or to a TRAE CLI's, which shows the same screen.
type codexSend struct {
	paneSend
	waitsForPaste bool // codexstart.PasteTiming.Waits
}

// send puts the message into the running Codex of pane, after the switch it carries out: to its app-server while that
// has the turn, else into its box.
func (c codexSend) send(ctx context.Context, pane string) error {
	n, id := c.n, c.id
	if _, handled, err := n.engineSwitchFirst(ctx, id, pane, c.kind, c.msg, c.opts); handled {
		return err
	}
	// On the default terminal route a modern Codex still runs its thread on the shared
	// app-server daemon (codex_daemon.go). While a turn is active, steer there or
	// use thread/queue/add so session.send answers {queued:true} at once and the
	// projected queue renders the row + Send now; typing it into the TUI would block the
	// echo until turn end (#21867 real-UI acceptance). An idle session keeps the terminal
	// path below, and a route whose pane lease is gone stays route_unavailable (#18551).
	useQueue, err := n.codexTerminalQueueDispatch(ctx, id, c.kind)
	if err != nil {
		return err
	}
	if useQueue {
		return n.sendToCodexApp(ctx, id, c.msg, c.opts.Steer)
	}
	if route, ok := sessionRouteFrom(ctx); (!ok || route.Kind != proto.SessionRouteTerminal) && n.codexJoined(id) {
		// On its app-server (codex_daemon.go): a turn or a steer, nothing typed — a draft in its box stays as it is.
		return n.sendToCodexApp(ctx, id, c.msg, c.opts.Steer)
	}
	return c.deliver(ctx, pane)
}

// deliver types the message into the box and sees it leave.
func (c codexSend) deliver(ctx context.Context, pane string) error {
	n, id := c.n, c.id
	if err := n.enterPane(ctx, id, pane, c.kind, c.opts); err != nil {
		return err
	}
	text, err := n.withSkillsAndImages(ctx, id, c.msg.Text, c.msg, c.skills)
	if err != nil {
		return err
	}
	telemetry.NodeSendOf(ctx).Via("terminal").Mark("preflight_done", true)
	botmux := host.ParsePane(pane).Kind == host.Botmux // it takes the message as a turn of its own: no box to look at
	if c.waitsForPaste && !botmux {
		// On Windows the paste reaches Codex as key presses and a timed Enter can land among them: Enter only once the
		// box shows the whole message (#19710).
		err = n.codexPasteSubmit(ctx, pane, text)
	} else if err = n.prompt(ctx, pane, text); errors.Is(err, host.ErrAgentBlocked) {
		// herdr refuses to prompt a Codex with an async question open; its box (checked above) takes the message.
		err = n.codexType(ctx, pane, text, func(draft, pasted string) bool {
			return stillPrompted(draft, pasted) || codexask.Pasted(draft, pasted, codexstart.FirstPromptShown)
		})
	}
	if err := n.promptFailed(id, pane, err); err != nil {
		return err
	}
	if !botmux {
		if err := n.codexSubmitted(ctx, pane); err != nil {
			return err
		}
	}
	n.promptTyped(ctx, id, pane, text, false)
	return nil
}

// codexPasteSubmit pastes text into Codex's box (checked empty by codexReady) and presses Enter once, when two looks in
// a row show all of it there (codexstart.BoxShows): the keys have stopped coming, so the Enter is not taken into the
// paste. If the box does not show the text in time, nothing is pressed and delivery is unknown.
func (n *Node) codexPasteSubmit(ctx context.Context, pane, text string) error {
	return codexstart.PasteSubmit(ctx, pane, text, codexstart.PasteSubmitPorts{
		SendText:      n.sendText,
		SendKeys:      n.sendKeys,
		Paste:         func(s string) string { return pasteStart + s + pasteEnd },
		InertControls: inertControls,
		Screen:        n.codexScreen,
		OnError: func(pane string, err error) {
			if errors.Is(err, errTerminalFinished) {
				n.refreshFinishedHerdrPane(pane)
			}
		},
		Uncertain: uncertain,
		PasteUnseen: func(ctx context.Context, wait time.Duration) error {
			return errors.New(i18n.T(i18n.From(ctx), "node-terminal-input.codex_paste_unseen",
				i18n.Args{"seconds": max(1, int(wait.Round(time.Second).Seconds()))}))
		},
		Wait:     sleepCtx,
		ShowWait: n.codexPaste.ShowWait(text),
		Step:     codexStep,
	})
}

// typeCodexFirst handles only startup, including a waiting row's first message.
// The skip/replay state machine lives in codexstart.FirstInput; this method
// binds the node's pane, screen and localization boundaries.
func (n *Node) typeCodexFirst(ctx context.Context, pane, prompt string) error {
	return codexstart.FirstInput(ctx, pane, prompt, codexstart.FirstInputPorts{
		Ready: func(ctx context.Context, pane string) error { return n.codexReady(ctx, pane, true) },
		ReadVisible: func(ctx context.Context, pane string) (string, error) {
			return n.readPane(ctx, pane, "visible", screen.DialogLines)
		},
		SkipUpdateKeys: codexask.SkipUpdateKeys,
		SendKeys:       n.sendKeys,
		SendText:       n.sendText,
		Paste:          func(prompt string) string { return pasteStart + prompt + pasteEnd },
		InertControls:  inertControls,
		Screen:         n.codexScreen,
		Uncertain:      uncertain,
		PromptUnconfirmed: func(view string) error {
			return uncertain(errors.New(i18n.T(i18n.Default, "node-codex-start.paste_unconfirmed", i18n.Args{"view": view})))
		},
		Wait:           sleepCtx,
		ConfirmTimeout: 4*time.Second + codexDialogPause,
		DialogPause:    codexDialogPause,
		Step:           codexStep,
	})
}

// The refusal cadence constant and line renderer live in
// agentexec/codex/codexdaemon (RejectEvery / RejectLine, W10-1a2). This file
// keeps the registry mutex-owned entry points; the transition book is the
// codexdaemon.RejectLog held by codexRegistry.

// noteRejected records that a handshake to endpoint was refused with status at at, and returns the lines to log:
// the first refusal of an (endpoint, status) at once; then one line on the first refusal at least
// codexdaemon.RejectEvery after the previous line; on a status change, a flush of the old status's pending count
// (with its own last_at) and the new status's first line. Callers hold r.mu.
func (r *codexRegistry) noteRejected(endpoint string, status int, at time.Time) []string {
	return r.rejectLog.NoteRejected(endpoint, status, at)
}

// noteReached forgets endpoint's refusals: its handshake went through. Callers hold r.mu.
func (r *codexRegistry) noteReached(endpoint string) {
	r.rejectLog.NoteReached(endpoint)
}
