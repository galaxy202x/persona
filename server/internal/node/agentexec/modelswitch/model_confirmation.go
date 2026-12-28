package modelswitch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// ModelCommandPort binds the command to the pane chosen under the input lock.
type ModelCommandPort interface {
	InputReady(context.Context, string, string, *recordwire.QueuedModel) (string, error)
	NoteModel(id, model, from string)
	AwaitModel(string, AwaitedModel)
	Prompt(context.Context, string, string) error
	DeliveryRefusal(error) error
	Uncertain(error) error
	Typed(pane, cmd string)
	WaitForModel(context.Context) bool
	ReadPane(context.Context, string) (string, error)
	DialogRefusal(string) error
	InputHeld(id, text string) bool
	Escape(context.Context, string) error
	NotifySessions()
}

// RunModelCommand never replays an already typed command while its own
// confirmation is outstanding. Only this command's fresh evidence counts.
func RunModelCommand(ctx context.Context, p ModelCommandPort, id, pane, model, cmd, record, from string, recordFrom int64, queued *recordwire.QueuedModel) error {
	var err error
	var before string
	if queued != nil {
		if before, err = p.InputReady(ctx, id, pane, queued); err != nil {
			return err
		}
	}
	if queued != nil && queued.ConfirmationOffset != nil {
		// The CLI asked the user about invalidating the prompt cache. Only
		// fresh evidence from this command can advance the merged effort.
		offset := *queued.ConfirmationOffset
		recorded := false
		if offset >= 0 {
			recorded, _ = ModelRecorded(record, offset, model)
		}
		if !recorded && classifyModelScreen(before, model, cmd, "", true, false) != pollConfirmed {
			return ModelOutcome("", model)
		}
		p.NoteModel(id, model, from)
		return nil
	}
	if err := p.Prompt(ctx, pane, cmd); err != nil {
		if r := p.DeliveryRefusal(err); r != nil {
			return r
		}
		return p.Uncertain(err)
	}
	p.Typed(pane, cmd)
	var last string
	recorded, confirmed := false, false
	for range 15 {
		if ctx.Err() != nil {
			break
		}
		if !p.WaitForModel(ctx) {
			break
		}
		if recorded, _ = ModelRecorded(record, recordFrom, model); recorded {
			break // Claude Code's own word, whatever the screen shows by now
		}
		s, err := p.ReadPane(ctx, pane)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if queued != nil && strings.Contains(s, "Switch model?") && strings.Contains(s, "Yes, switch to") && strings.Contains(s, "No, go back") {
			if record == "" {
				recordFrom = -1
			}
			queued.ConfirmationOffset = &recordFrom
			return p.DialogRefusal(s)
		}
		switch classifyModelScreen(s, model, cmd, before, queued != nil, false) {
		case pollPicker:
			if p.InputHeld(id, s) {
				return p.DialogRefusal(s)
			}
			_ = p.Escape(ctx, pane)
			return fmt.Errorf("Claude Code 打开了模型选择器而没有直接切换，已取消")
		case pollConfirmed:
			last, confirmed = s, true
		case pollContinue:
			last = s
			if queued != nil {
				continue
			}
		}
		if confirmed {
			break
		}
	}
	if !recorded && !confirmed && ctx.Err() != nil {
		if recorded, _ = ModelRecorded(record, recordFrom, model); !recorded {
			if record != "" {
				// Typed, and Claude Code may yet run it: its record, when it comes, is taken up (takeAwaitedModel).
				p.AwaitModel(id, AwaitedModel{Model: model, From: from, Path: record, Offset: recordFrom, Checked: recordFrom, At: time.Now()})
			}
			return ctx.Err()
		}
	}
	if !recorded && !confirmed {
		// A previous /model acknowledgement in scrollback is not evidence
		// for a queued command that never appeared on the screen.
		if queued != nil && (last == before || lastModelCommandIndex(strings.Join(strings.Fields(last), " "), cmd) < 0) {
			last = ""
		}
		if err := ModelOutcome(last, model); err != nil {
			if errors.As(err, &ModelUnconfirmed{}) && record != "" {
				// Typed, and Claude Code may yet run it: its record, when it comes, is taken up (takeAwaitedModel).
				p.AwaitModel(id, AwaitedModel{Model: model, From: from, Path: record, Offset: recordFrom, Checked: recordFrom, At: time.Now()})
			}
			return err
		}
	}
	p.NoteModel(id, model, from)
	if queued == nil {
		p.NotifySessions()
	}
	return nil
}
