package modelswitch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

func TestShownModelDecision(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	pick := &ModePick{Model: "opus", From: "claude-sonnet-4", At: now.Add(-time.Minute)}

	if got := ShownModelDecision(nil, "claude-sonnet-4", now, time.Time{}); got != "claude-sonnet-4" {
		t.Errorf("nil pick: %q", got)
	}
	if got := ShownModelDecision(pick, "claude-sonnet-4", now, now.Add(-2*time.Minute)); got != "opus" {
		t.Errorf("active pick: %q, want opus", got)
	}
	if got := ShownModelDecision(pick, "claude-opus-4-1", now, time.Time{}); got != "claude-opus-4-1" {
		t.Errorf("transcript moved on: %q", got)
	}
	if got := ShownModelDecision(pick, "claude-sonnet-4", now.Add(PendingModelTTL+time.Second), time.Time{}); got != "claude-sonnet-4" {
		t.Errorf("expired pick: %q", got)
	}
	if got := ShownModelDecision(pick, "claude-sonnet-4", now, pick.At.Add(time.Second)); got != "claude-sonnet-4" {
		t.Errorf("newer transcript evidence: %q", got)
	}
}

func TestAdvanceAwaitedDecision(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	base := &AwaitedSwitch{Model: "opus", From: "sonnet", Offset: 100, Checked: 100, At: now.Add(-time.Minute)}

	if d, checked, pick := AdvanceAwaitedDecision(base, now, 100, true, false); d != awaitedUnchanged || checked != 100 || pick != nil {
		t.Fatalf("same size: (%d, %d, %+v)", d, checked, pick)
	}
	if d, checked, pick := AdvanceAwaitedDecision(base, now, 250, true, true); d != AwaitedPromote || checked != 250 || pick == nil || pick.Model != "opus" || pick.From != "sonnet" || !pick.At.Equal(now) {
		t.Fatalf("recorded: (%d, %d, %+v)", d, checked, pick)
	}
	if d, checked, pick := AdvanceAwaitedDecision(base, now, 250, true, false); d != AwaitedAdvance || checked != 250 || pick != nil {
		t.Fatalf("read but unrecorded: (%d, %d, %+v)", d, checked, pick)
	}
	if d, checked, pick := AdvanceAwaitedDecision(base, now, 100+ModelRecordMost, false, false); d != awaitedUnchanged || checked != 100 || pick != nil {
		t.Fatalf("unread within bound: (%d, %d, %+v)", d, checked, pick)
	}
	if d, checked, pick := AdvanceAwaitedDecision(base, now, 100+ModelRecordMost+1, false, false); d != AwaitedDrop || checked != 100+ModelRecordMost+1 || pick != nil {
		t.Fatalf("unread past bound: (%d, %d, %+v)", d, checked, pick)
	}
	expired := *base
	expired.At = now.Add(-AwaitedModelTTL - time.Second)
	if d, _, pick := AdvanceAwaitedDecision(&expired, now, 250, true, true); d != AwaitedDrop || pick != nil {
		t.Fatalf("expired past TTL: (%d, %+v)", d, pick)
	}
}

type fakeModelCommandPort struct {
	before          string
	inputReadyErr   error
	promptErr       error
	deliveryRefusal error
	screens         []string
	screenErr       error
	readIdx         int
	inputHeld       bool
	waitHook        func(call int) bool

	prompted   []string
	typed      []string
	noted      []string
	awaited    []AwaitedModel
	escaped    int
	notified   int
	dialogRefs int
}

func (f *fakeModelCommandPort) InputReady(context.Context, string, string, *recordwire.QueuedModel) (string, error) {
	return f.before, f.inputReadyErr
}
func (f *fakeModelCommandPort) NoteModel(_ string, model, from string) {
	f.noted = append(f.noted, model+"<-"+from)
}
func (f *fakeModelCommandPort) AwaitModel(_ string, a AwaitedModel) {
	f.awaited = append(f.awaited, a)
}
func (f *fakeModelCommandPort) Prompt(_ context.Context, pane, cmd string) error {
	f.prompted = append(f.prompted, pane+":"+cmd)
	return f.promptErr
}
func (f *fakeModelCommandPort) DeliveryRefusal(err error) error { return f.deliveryRefusal }
func (f *fakeModelCommandPort) Uncertain(err error) error       { return err }
func (f *fakeModelCommandPort) Typed(pane, cmd string) {
	f.typed = append(f.typed, pane+":"+cmd)
}
func (f *fakeModelCommandPort) WaitForModel(ctx context.Context) bool {
	if f.waitHook != nil {
		return f.waitHook(f.readIdx)
	}
	return ctx.Err() == nil
}
func (f *fakeModelCommandPort) ReadPane(context.Context, string) (string, error) {
	if f.screenErr != nil {
		return "", f.screenErr
	}
	if len(f.screens) == 0 {
		return "", nil
	}
	i := f.readIdx
	if i >= len(f.screens) {
		i = len(f.screens) - 1
	}
	f.readIdx++
	return f.screens[i], nil
}
func (f *fakeModelCommandPort) DialogRefusal(string) error {
	f.dialogRefs++
	return errors.New("dialog_open")
}
func (f *fakeModelCommandPort) InputHeld(string, string) bool { return f.inputHeld }
func (f *fakeModelCommandPort) Escape(context.Context, string) error {
	f.escaped++
	return nil
}
func (f *fakeModelCommandPort) NotifySessions() { f.notified++ }

func TestRunModelCommandCoreTransitions(t *testing.T) {
	t.Parallel()

	t.Run("confirms from screen and notifies", func(t *testing.T) {
		p := &fakeModelCommandPort{
			screens: []string{
				"❯ /model opus\n",
				"❯ /model opus\n  ⎿  Set model to Opus 4.1 (claude-opus-4-1)\n",
			},
		}
		if err := RunModelCommand(context.Background(), p, "s1", "p1", "opus", "/model opus", "", "sonnet", 0, nil); err != nil {
			t.Fatalf("RunModelCommand: %v", err)
		}
		if len(p.noted) != 1 || p.noted[0] != "opus<-sonnet" || p.notified != 1 || len(p.awaited) != 0 {
			t.Fatalf("noted=%v notified=%d awaited=%v", p.noted, p.notified, p.awaited)
		}
	})

	t.Run("picker escapes when input is not held and refuses dialog when held", func(t *testing.T) {
		p := &fakeModelCommandPort{screens: []string{"Select model\n ❯ 1. Default\n"}}
		if err := RunModelCommand(context.Background(), p, "s1", "p1", "opus", "/model opus", "", "sonnet", 0, nil); err == nil || p.escaped != 1 {
			t.Fatalf("picker unheld: err=%v escaped=%d", err, p.escaped)
		}
		pHeld := &fakeModelCommandPort{screens: []string{"Select model\n ❯ 1. Default\n"}, inputHeld: true}
		if err := RunModelCommand(context.Background(), pHeld, "s1", "p1", "opus", "/model opus", "", "sonnet", 0, nil); err == nil || pHeld.dialogRefs != 1 || pHeld.escaped != 0 {
			t.Fatalf("picker held: err=%v dialogRefs=%d escaped=%d", err, pHeld.dialogRefs, pHeld.escaped)
		}
	})

	t.Run("unconfirmed switch awaits transcript while refused switch does not", func(t *testing.T) {
		rec := filepath.Join(t.TempDir(), "s.jsonl")
		if err := os.WriteFile(rec, []byte("header\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		p := &fakeModelCommandPort{screens: []string{"❯ /model opus\n"}}
		err := RunModelCommand(context.Background(), p, "s1", "p1", "opus", "/model opus", rec, "sonnet", 7, nil)
		if !errors.As(err, &ModelUnconfirmed{}) || len(p.awaited) != 1 || p.awaited[0].Offset != 7 {
			t.Fatalf("unconfirmed: err=%v awaited=%+v", err, p.awaited)
		}

		pRefused := &fakeModelCommandPort{screens: []string{"❯ /model opus\n  ⎿  Unknown model: opus\n"}}
		err = RunModelCommand(context.Background(), pRefused, "s1", "p1", "opus", "/model opus", rec, "sonnet", 7, nil)
		if err == nil || !strings.Contains(err.Error(), "没接受") || len(pRefused.awaited) != 0 {
			t.Fatalf("refused: err=%v awaited=%+v", err, pRefused.awaited)
		}
	})

	t.Run("queued confirmation dialog records offset and refuses without retyping on retry", func(t *testing.T) {
		rec := filepath.Join(t.TempDir(), "q.jsonl")
		if err := os.WriteFile(rec, []byte("prior\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		q := &recordwire.QueuedModel{Pane: "p1"}
		p := &fakeModelCommandPort{
			before:  "idle prompt\n",
			screens: []string{"Switch model?\nYes, switch to opus\nNo, go back\n"},
		}
		err := RunModelCommand(context.Background(), p, "s1", "p1", "opus", "/model opus", rec, "sonnet", 6, q)
		if err == nil || p.dialogRefs != 1 || q.ConfirmationOffset == nil || *q.ConfirmationOffset != 6 {
			t.Fatalf("confirmation dialog: err=%v dialogRefs=%d offset=%v", err, p.dialogRefs, q.ConfirmationOffset)
		}
		// Retry with outstanding confirmation must never retype /model.
		pRetry := &fakeModelCommandPort{before: "still waiting\n"}
		if err := RunModelCommand(context.Background(), pRetry, "s1", "p1", "opus", "/model opus", rec, "sonnet", 6, q); !errors.As(err, &ModelUnconfirmed{}) || len(pRetry.prompted) != 0 {
			t.Fatalf("retry before confirmation: err=%v prompted=%v", err, pRetry.prompted)
		}
		// Once the transcript records the switch past ConfirmationOffset, retry succeeds without retyping.
		f, err := os.OpenFile(rec, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(`{"content":"<command-name>/model</command-name>\n<command-args>opus</command-args>"}` + "\n" +
			`{"content":"<local-command-stdout>Set model to Opus</local-command-stdout>"}` + "\n")
		_ = f.Close()
		pDone := &fakeModelCommandPort{before: "idle prompt\n"}
		if err := RunModelCommand(context.Background(), pDone, "s1", "p1", "opus", "/model opus", rec, "sonnet", 6, q); err != nil || len(pDone.prompted) != 0 || len(pDone.noted) != 1 {
			t.Fatalf("retry after transcript record: err=%v prompted=%v noted=%v", err, pDone.prompted, pDone.noted)
		}
	})

	t.Run("queued scrollback confirmation without typed command is rejected", func(t *testing.T) {
		q := &recordwire.QueuedModel{Pane: "p1"}
		before := "❯ /model opus\n  ⎿  Set model to Opus\n"
		p := &fakeModelCommandPort{before: before, screens: []string{before}}
		if err := RunModelCommand(context.Background(), p, "s1", "p1", "opus", "/model opus", "", "sonnet", 0, q); !errors.As(err, &ModelUnconfirmed{}) {
			t.Fatalf("stale scrollback accepted: %v", err)
		}
	})

	t.Run("context cancel during poll awaits transcript", func(t *testing.T) {
		rec := filepath.Join(t.TempDir(), "cancel.jsonl")
		if err := os.WriteFile(rec, []byte("header\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		p := &fakeModelCommandPort{
			waitHook: func(int) bool {
				cancel()
				return false
			},
		}
		err := RunModelCommand(ctx, p, "s1", "p1", "opus", "/model opus", rec, "sonnet", 7, nil)
		if !errors.Is(err, context.Canceled) || len(p.awaited) != 1 {
			t.Fatalf("cancel: err=%v awaited=%+v", err, p.awaited)
		}
	})
}
