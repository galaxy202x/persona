package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
)

// run starts the interactive Claude Code and serves the node until stdin ends, the node stops it, or Claude Code
// exits. Messages and control requests that come while it starts wait for it (control requests are answered at once);
// a start that fails hands them to claude -p (fallback).
func (b *tuiBridge) run(ctx context.Context, lines <-chan []byte, stdout io.Writer) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	b.tr = tuisubmit.NewTranslator()
	if b.spec.InputJournal != "" {
		journal, replay, outcomes, err := tuisubmit.PrepareInputJournal(ctx, b.spec.InputJournal)
		switch {
		case err == nil:
			defer journal.Close()
			b.inputJournal, b.replayInputs = journal, tuisubmit.SentBefore(replay, b.spec.Started)
			b.emitInputOutcomes(outcomes)
			if journal.Quarantined() {
				b.inputRecoveryWarning("preserved a damaged pending input journal")
			}
		case ctx.Err() == nil:
			b.inputRecoveryWarning(err.Error())
		}
	}
	if ctx.Err() != nil {
		return 0
	}
	b.waiting = tuisubmit.NewWaiting(b.inputJournal, b.out.EmitWaiting)
	ready := make(chan error, 1)
	go func() {
		err := b.launch()
		if err == nil {
			err = b.awaitReady(ctx)
		}
		if err == nil {
			err = b.openTranscript()
		}
		if err == nil && b.inputJournal != nil {
			pid, pidErr := b.tmuxRun(ctx, "display-message", "-p", "-t", tuiPane, "#{pane_pid}")
			if pidErr == nil {
				var panePID int
				_, _ = fmt.Sscan(pid, &panePID)
				b.inputPane = tuisubmit.CaptureInputPane(panePID)
			}
		}
		ready <- err
	}()
	var pending [][]byte
	for started := false; !started; {
		select {
		case err := <-ready:
			if err != nil {
				b.shutdown()
				if ctx.Err() != nil {
					return 0
				}
				return b.fallback(ctx, err.Error(), pending, lines, stdout)
			}
			started = true
		case l, ok := <-lines:
			if !ok {
				b.shutdown()
				return 0
			}
			if b.control(ctx, l, false) {
				continue
			}
			b.waiting.Add(l)
			pending = append(pending, l)
		case <-ctx.Done():
			<-ready
			b.shutdown()
			return 0
		}
	}
	defer b.shutdown()
	if b.inputJournal != nil { // read by the process before while this one started
		b.emitInputOutcomes(b.inputJournal.Reinspect())
	}
	b.out.Emit(map[string]any{"type": "system", "subtype": tuiReadySubtype})
	inputs := make(chan []byte, 256)
	submitted := make(chan struct{})
	go func() { defer close(submitted); b.submitLoop(ctx, inputs) }()
	for _, l := range pending {
		inputs <- l
	}
	exited := make(chan int, 1)
	watched := make(chan struct{})
	go func() { defer close(watched); exited <- b.watch(ctx) }()
	defer func() { cancel(); <-submitted; <-watched }()
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				return 0 // the node closed stdin: it lets the process go
			}
			if !b.control(ctx, l, true) {
				b.waiting.Add(l)
				inputs <- l
			}
		case status := <-exited:
			return status
		case <-ctx.Done():
			return 0
		}
	}
}

func (b *tuiBridge) inputRecoveryWarning(reason string) {
	fmt.Fprintln(b.stderr, "assistant-tui: pending message recovery unavailable:", reason)
	b.out.Emit(map[string]any{"type": "persona_input_recovery_warning"})
}

// control answers a control request line (true), or says the line is a message (false). Before Claude Code is ready
// (started false) nothing can be pressed in it.
func (b *tuiBridge) control(ctx context.Context, l []byte, started bool) bool {
	var c tuiControl
	if json.Unmarshal(l, &c) != nil || c.Type != "control_request" {
		return false
	}
	subtype, _ := c.Request["subtype"].(string)
	var err error
	switch subtype {
	case tuisubmit.WithdrawRequest: // answered the same before the start: nothing is typed by then
		token, _ := c.Request["message_uuid"].(string)
		outcomes, withdrawn, err := b.waiting.Withdraw(token)
		b.emitInputOutcomes(outcomes)
		b.out.AnswerWith(c.RequestID, b.waiting.Answer(withdrawn), err)
		return true
	case "initialize":
		if started {
			// The node uses initialize to refresh its inventory even when the screen has not changed.
			b.mu.Lock()
			b.taskInventory.Reset()
			b.mu.Unlock()
		}
	case "interrupt": // the stream-json request; the apps' Stop ends the process, as for claude -p (assistantInterrupt)
		if now, _ := c.Request["send_now"].(bool); now {
			err = errors.New("send now is not available while the assistant runs in interactive Claude Code")
		} else if !started {
			err = errors.New("interactive Claude Code has not started yet")
		} else {
			b.interruptMark.Mark(time.Now()) // bind the next screen settle to this Esc (#33624 R2-Q3)
			err = b.tm.Keys(ctx, tuiPane, "escape")
		}
	case "background_tasks":
		if !started {
			err = errors.New("interactive Claude Code has not started yet")
		} else {
			err = b.tm.Keys(ctx, tuiPane, "ctrl+b") // as in the terminal: what runs in the foreground goes to the background
		}
	case "set_permission_mode", "apply_flag_settings":
		err = errors.New("interactive Claude Code takes this when it starts: the conversation restarts with it")
	default:
		err = fmt.Errorf("%s is not available while the assistant runs in interactive Claude Code", subtype)
	}
	b.out.Answer(c.RequestID, err)
	return true
}

// submitter types what the node writes into Claude Code, replays first (tuisubmit.Submitter).
func (b *tuiBridge) submitter() *tuisubmit.Submitter {
	transcript := func() string {
		path := tuisubmit.FindTranscript(b.spec.ConfigDirs, b.spec.Session)
		b.mu.Lock()
		defer b.mu.Unlock()
		return cmp.Or(path, b.path)
	}
	return tuisubmit.NewSubmitter(b.inputJournal, b.spec.InputJournal, b.inputPane).Typing(b.dir, b.typeIn, transcript).Following(b.tr).Withdrawing(b.waiting).
		Telling(b.stderr, b.emitInputOutcomes, b.undelivered)
}

func (b *tuiBridge) submitLoop(ctx context.Context, inputs <-chan []byte) {
	b.submitter().Loop(ctx, b.replayInputs, inputs)
}

func (b *tuiBridge) emitInputOutcomes(outcomes []devicewire.ModelInputReport) {
	for _, in := range outcomes {
		b.out.Emit(map[string]any{"type": "persona_input_delivery", "client_msg_id": in.ClientMsgID, "model_line": in.ModelLine, "state": in.State})
	}
}

// typeIn types a message's text into Claude Code (submit; typeText in tests).
func (b *tuiBridge) typeIn(ctx context.Context, text string) error {
	if b.typeText != nil {
		return b.typeText(ctx, text)
	}
	return b.submit(ctx, text)
}

// undelivered tells the node that count messages never reached Claude Code, and why.
func (b *tuiBridge) undelivered(err error, count int) {
	fmt.Fprintf(b.stderr, "assistant-tui: %d message(s) not submitted: %v\n", count, err)
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, ev := range b.tr.Undelivered(err, count) {
		b.out.Emit(ev)
	}
}

// tuiTypeableWait bounds the wait for the input box to take a message (a dialog on screen, a permission question being
// answered on the phone).
var tuiTypeableWait = 10 * time.Minute

// submit pastes once and confirms submission (tuisubmit): dual evidence unless
// the manager explicitly turned the confirmation off (the setting's rollback).
func (b *tuiBridge) submit(ctx context.Context, text string) error {
	strict := b.spec.SubmitConfirm == nil || *b.spec.SubmitConfirm
	return tuisubmit.Submit(ctx, b.tm, tuiPane, text,
		tuisubmit.WithStrict(strict),
		tuisubmit.WithRead(b.screens),
		tuisubmit.WithRefusal(func(ctx context.Context) (string, error) {
			_, ansi, err := b.screens(ctx)
			if err != nil {
				return "", err
			}
			code, _ := screenCheck(ansi)
			return code, nil
		}),
		tuisubmit.WithAnchor(b.transcriptAnchor),
		tuisubmit.WithOwn(func(box string) bool { return pendingPrompt(box, text) }),
		tuisubmit.WithWarn(func(format string, args ...any) { fmt.Fprintf(b.stderr, format+"\n", args...) }),
		tuisubmit.WithTypeableTimeout(tuiTypeableWait),
	)
}

// transcriptAnchor snapshots the transcript path and byte offset to watch from.
func (b *tuiBridge) transcriptAnchor() (string, int64) {
	b.mu.Lock()
	path, off := b.path, b.offset
	b.mu.Unlock()
	if path != "" {
		return path, off
	}
	if p := tuisubmit.FindTranscript(b.spec.ConfigDirs, b.spec.Session); p != "" {
		return p, 0
	}
	return "", 0
}
