package orcart_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

func TestCallCancellationReturnsContextCanceledNotDeadlineExceeded(t *testing.T) {
	f := orcarttest.New(t)
	l := &logs{}
	c := client(f, l)
	if _, _, _, err := c.Worktrees(context.Background(), ""); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.Handle("worktree.ps", func(map[string]any) any {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, _, _, err := c.Worktrees(ctx, "")
		errCh <- err
	}()

	<-entered
	cancel()
	err := <-errCh
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("in-flight cancel err = %v, want errors.Is(context.Canceled)", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("in-flight cancel misclassified as DeadlineExceeded: %v", err)
	}
	if got := l.all(); got != "" {
		t.Fatalf("caller cancellation logged an Orca failure: %q", got)
	}

	// Deadline expiry must still report context.DeadlineExceeded.
	tctx, tcancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer tcancel()
	_, _, _, err = c.Worktrees(tctx, "")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("in-flight timeout err = %v, want errors.Is(context.DeadlineExceeded)", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("in-flight timeout misclassified as Canceled: %v", err)
	}
}

func TestCallPreCanceledContextDoesNotExecuteRPC(t *testing.T) {
	f := orcarttest.New(t)
	f.SetTerminals(orcarttest.Terminal("term_1", "tab1", "leaf1", "wt1", "/tmp/p", "", "x", "claude"))
	l := &logs{}
	c := client(f, l)
	if _, err := c.Terminals(context.Background(), false); err != nil {
		t.Fatal(err)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Send(canceledCtx, orcart.Target{Handle: "term_1"}, "must-not-send"); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled Send err = %v, want context.Canceled", err)
	}
	if got := f.Count("terminal.send"); got != 0 {
		t.Fatalf("pre-canceled Send executed %d RPC(s) on server", got)
	}

	expiredCtx, tcancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer tcancel()
	if err := c.Send(expiredCtx, orcart.Target{Handle: "term_1"}, "must-not-send"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("pre-expired Send err = %v, want context.DeadlineExceeded", err)
	}
	if got := f.Count("terminal.send"); got != 0 {
		t.Fatalf("pre-expired Send executed %d RPC(s) on server", got)
	}

	// Even when Orca is stopped, a pre-canceled context must report ctx.Err() without retrying.
	f.Stop()
	if _, err := c.Terminals(canceledCtx, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled Terminals on stopped Orca err = %v, want context.Canceled", err)
	}
	if got := l.all(); got != "" {
		t.Fatalf("pre-canceled calls logged a failure: %q", got)
	}
}

func TestCallCancelVsTimeoutInvariantsRapid(t *testing.T) {
	f := orcarttest.New(t)
	f.SetTerminals(orcarttest.Terminal("term_1", "tab1", "leaf1", "wt1", "/tmp/p", "", "x", "claude"))
	l := &logs{}
	c := client(f, l)
	if _, err := c.Terminals(context.Background(), false); err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.SampledFrom([]string{
			"pre_cancel",
			"pre_timeout",
			"inflight_cancel",
			"inflight_timeout",
			"ok",
		}).Draw(rt, "mode")
		writeCall := rapid.Bool().Draw(rt, "write_call")
		method := "terminal.list"
		if writeCall {
			method = "terminal.send"
		}

		beforeCount := f.Count(method)
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		released := false
		closeRelease := func() {
			if !released {
				released = true
				close(release)
			}
		}
		defer closeRelease()

		if mode == "inflight_cancel" || mode == "inflight_timeout" {
			f.Handle(method, func(map[string]any) any {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-release
				return nil
			})
		} else {
			f.Handle(method, nil)
		}

		invoke := func(ctx context.Context) error {
			if writeCall {
				return c.Send(ctx, orcart.Target{Handle: "term_1"}, "ping")
			}
			_, err := c.Terminals(ctx, false)
			return err
		}

		var err error
		switch mode {
		case "pre_cancel":
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			err = invoke(ctx)
			if !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				rt.Fatalf("pre_cancel %s: err = %v, want context.Canceled only", method, err)
			}
			if f.Count(method) != beforeCount {
				rt.Fatalf("pre_cancel %s reached server", method)
			}
		case "pre_timeout":
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancel()
			err = invoke(ctx)
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				rt.Fatalf("pre_timeout %s: err = %v, want context.DeadlineExceeded only", method, err)
			}
			if f.Count(method) != beforeCount {
				rt.Fatalf("pre_timeout %s reached server", method)
			}
		case "inflight_cancel":
			ctx, cancel := context.WithCancel(context.Background())
			errCh := make(chan error, 1)
			go func() { errCh <- invoke(ctx) }()
			<-entered
			cancel()
			err = <-errCh
			closeRelease()
			if !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				rt.Fatalf("inflight_cancel %s: err = %v, want context.Canceled only", method, err)
			}
		case "inflight_timeout":
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			err = invoke(ctx)
			closeRelease()
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				rt.Fatalf("inflight_timeout %s: err = %v, want context.DeadlineExceeded only", method, err)
			}
		case "ok":
			err = invoke(context.Background())
			if err != nil {
				rt.Fatalf("ok %s: unexpected err = %v", method, err)
			}
		}
		f.Handle(method, nil)
		if got := l.all(); got != "" {
			rt.Fatalf("mode %s logged unexpected failure: %q", mode, got)
		}
	})
}
