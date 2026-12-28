package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func makeQuickpickInit(dir string, cfg Config) *ext.Init {
	raw, _ := json.Marshal(cfg)
	return &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:    raw,
			Extension: &wire.ExtensionInfo{DataDir: dir},
		},
	}
}

func TestAppReinitClosesOldExecutorAndOldCtxDoesNotKillNewExecutor(t *testing.T) {
	dir := t.TempDir()
	a := newApp(time.Now, nil)
	defer a.close()

	ctx1, cancel1 := context.WithCancel(t.Context())
	cfg1 := DefaultConfig()
	cfg1.UndoWindowSeconds = 10
	cfg1.DigestEnabled = false
	if _, err := a.init(ctx1, makeQuickpickInit(dir, cfg1), nil); err != nil {
		t.Fatalf("first init failed: %v", err)
	}
	a.mu.RLock()
	exec1 := a.executor
	a.mu.RUnlock()

	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	cfg2 := DefaultConfig()
	cfg2.UndoWindowSeconds = 0
	cfg2.DigestEnabled = false
	if _, err := a.init(ctx2, makeQuickpickInit(dir, cfg2), nil); err != nil {
		t.Fatalf("second init failed: %v", err)
	}

	// Old executor must have been closed when re-init replaced it.
	if exec1.ctx.Err() == nil {
		t.Fatal("previous executor remained open after re-init")
	}

	// Canceling the first init's context must NOT close the newly installed executor.
	cancel1()
	time.Sleep(30 * time.Millisecond)

	a.mu.RLock()
	st2 := a.store
	ex2 := a.executor
	a.mu.RUnlock()

	p, err := st2.AddProposal(sampleInput(CategoryFocus, "Keep alive after old ctx cancel", 90, nil))
	if err != nil {
		t.Fatalf("AddProposal after re-init: %v", err)
	}
	if _, err := ex2.Decide(p.ID, DecisionApprove, "dec-after-reinit", ""); err != nil {
		t.Fatalf("new executor failed after old ctx canceled: %v", err)
	}
}

func TestAppInitNilParamsReturnsError(t *testing.T) {
	a := newApp(time.Now, nil)
	if _, err := a.init(t.Context(), nil, nil); err == nil {
		t.Fatal("expected error for nil *ext.Init")
	}
}

func TestExecutorRunnerPanicTransitionsProposalToFailed(t *testing.T) {
	cfg := DefaultConfig()
	cfg.UndoWindowSeconds = 0
	st := receiptStore(t, t.TempDir(), cfg, time.Now)
	p := receiptProposal(t, st)

	var updates atomic.Int32
	ex := NewExecutor(st, func(context.Context, Proposal) (string, error) {
		panic("boom in runner")
	}, func() { updates.Add(1) })
	defer ex.Close()

	if _, err := ex.Decide(p.ID, DecisionApprove, "dec-panic-1", ""); err != nil {
		t.Fatalf("Decide: %v", err)
	}

	got := waitForStatus(t, st, p.ID, StatusFailed)
	if got.ErrorMessage == "" || got.ResultSummary != "" {
		t.Fatalf("panicked proposal state = %+v, want StatusFailed with error and empty summary", got)
	}
	if updates.Load() == 0 {
		t.Fatal("expected UI update notification after runner panic recovery")
	}
}

func TestExecutorPreservesConfirmedReceiptOnConcurrentClose(t *testing.T) {
	cfg := DefaultConfig()
	cfg.UndoWindowSeconds = 0
	st := receiptStore(t, t.TempDir(), cfg, time.Now)
	p := receiptProposal(t, st)

	started := make(chan struct{})
	release := make(chan struct{})
	ex := NewExecutor(st, func(ctx context.Context, _ Proposal) (string, error) {
		close(started)
		<-release
		// External side effect already succeeded and produced a confirmed receipt
		// even though ctx was canceled while returning.
		return "confirmed-receipt-42", nil
	}, nil)

	if _, err := ex.Decide(p.ID, DecisionApprove, "dec-close-race", ""); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	<-started

	closed := make(chan struct{})
	go func() {
		ex.Close()
		close(closed)
	}()
	// Wait until Close() has canceled ex.ctx before releasing runner.
	deadline := time.Now().Add(2 * time.Second)
	for ex.ctx.Err() == nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	close(release)
	<-closed

	got, err := st.Get(p.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != StatusDone || got.ResultSummary != "confirmed-receipt-42" {
		t.Fatalf("confirmed receipt lost on concurrent Close: got status=%s summary=%q err=%q", got.Status, got.ResultSummary, got.ErrorMessage)
	}
}

type staticInboxReader struct {
	item *hubInboxItem
}

func (r *staticInboxReader) InboxItem(_ context.Context, _ string) (*hubInboxItem, error) {
	return r.item, nil
}

func TestProposerInboxClearedNotifiesOnUpdateAfterExpiry(t *testing.T) {
	st := receiptStore(t, t.TempDir(), DefaultConfig(), time.Now)
	reader := &staticInboxReader{
		item: &hubInboxItem{
			ID:     "msg-77",
			Source: "Mail",
			Title:  "Reply needed",
			Status: "action",
			Suggestion: &hubInboxSuggestion{
				Version: 1,
				Kind:    "reply",
				Text:    "Sure, let's meet tomorrow.",
			},
		},
	}
	var updates atomic.Int32
	pr := NewProposer(st, nil, nil, time.Now, func() { updates.Add(1) })
	pr.inbox = reader

	evRaw, _ := json.Marshal(inboxChangedEvent{ID: "msg-77", Source: "Mail", Title: "Reply needed"})
	if _, err := pr.HandleEvent(t.Context(), "inbox.changed", evRaw); err != nil {
		t.Fatalf("first HandleEvent: %v", err)
	}
	before := updates.Load()
	if before == 0 {
		t.Fatal("expected onUpdate after creating inbox proposal")
	}

	// Mark the inbox item done; the pending proposal expires and UI MUST be notified.
	doneAt := time.Now().UTC()
	reader.item = &hubInboxItem{
		ID:     "msg-77",
		Source: "Mail",
		Title:  "Reply needed",
		Status: "done",
		DoneAt: &doneAt,
	}
	if _, err := pr.HandleEvent(t.Context(), "inbox.changed", evRaw); err != nil {
		t.Fatalf("second HandleEvent: %v", err)
	}
	if updates.Load() <= before {
		t.Fatalf("expected onUpdate after inbox expiry (before=%d after=%d)", before, updates.Load())
	}
}

func TestPropertyExecutorOutcomesAlwaysTerminal(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.SampledFrom([]string{"ok", "err", "empty", "panic", "ok_on_close"}).Draw(rt, "mode")
		receipt := fmt.Sprintf("rcpt-%d", rapid.IntRange(1, 9999).Draw(rt, "rcpt"))

		cfg := DefaultConfig()
		cfg.UndoWindowSeconds = 0
		st := receiptStore(t, t.TempDir(), cfg, time.Now)
		p := receiptProposal(t, st)

		started := make(chan struct{})
		release := make(chan struct{})
		ex := NewExecutor(st, func(ctx context.Context, _ Proposal) (string, error) {
			switch mode {
			case "ok":
				return receipt, nil
			case "err":
				return "", errors.New("rejected")
			case "empty":
				return "   ", nil
			case "panic":
				panic("runner fault")
			case "ok_on_close":
				close(started)
				<-release
				return receipt, nil
			default:
				return "", nil
			}
		}, nil)

		if _, err := ex.Decide(p.ID, DecisionApprove, DecisionID("d-"+receipt), ""); err != nil {
			ex.Close()
			rt.Fatalf("Decide: %v", err)
		}

		if mode == "ok_on_close" {
			<-started
			doneClose := make(chan struct{})
			go func() {
				ex.Close()
				close(doneClose)
			}()
			for ex.ctx.Err() == nil {
				time.Sleep(time.Millisecond)
			}
			close(release)
			<-doneClose
		} else {
			want := StatusFailed
			if mode == "ok" {
				want = StatusDone
			}
			waitForStatus(t, st, p.ID, want)
			ex.Close()
		}

		got, err := st.Get(p.ID)
		if err != nil {
			rt.Fatalf("Get: %v", err)
		}
		switch mode {
		case "ok", "ok_on_close":
			if got.Status != StatusDone || got.ResultSummary != receipt {
				rt.Fatalf("mode=%s got (%s, %q), want (done, %q)", mode, got.Status, got.ResultSummary, receipt)
			}
		default:
			if got.Status != StatusFailed || got.ResultSummary != "" || got.ErrorMessage == "" {
				rt.Fatalf("mode=%s got (%s, %q, %q), want failed", mode, got.Status, got.ResultSummary, got.ErrorMessage)
			}
		}
	})
}
