package codexstart_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type stubOrganizer struct {
	host.Launcher
	host.Organizer
	closeErr error
	closed   int
}

func (s *stubOrganizer) Close(context.Context, host.PaneRef, string, string) error {
	s.closed++
	return s.closeErr
}

func TestCloseStartMapsMissingPaneAndProofRequiredErrors(t *testing.T) {
	created := &host.Created{Pane: host.ParsePane("w1:p2"), SpaceID: "w1", SlotID: "w1:t2"}
	msg := func(pane, reason string) string { return fmt.Sprintf("cleanup %s: %s", pane, reason) }

	// pane_not_found succeeds directly without needing a layout proof.
	org := &stubOrganizer{closeErr: &herdr.Error{Code: "pane_not_found", Message: "already gone"}}
	if err := codexstart.CloseStart(context.Background(), codexstart.NewAbandonedStart(org, created, "w1", ""), nil, msg); err != nil {
		t.Fatalf("pane_not_found returned error: %v", err)
	}

	// tab_not_found and workspace_not_found require gone proof to return true.
	for _, code := range []string{"tab_not_found", "workspace_not_found"} {
		org = &stubOrganizer{closeErr: &herdr.Error{Code: code, Message: "gone"}}
		if err := codexstart.CloseStart(context.Background(), codexstart.NewAbandonedStart(org, created, "w1", ""), func(context.Context, codexstart.AbandonedStart) bool { return true }, msg); err != nil {
			t.Fatalf("%s with gone=true failed: %v", code, err)
		}
		err := codexstart.CloseStart(context.Background(), codexstart.NewAbandonedStart(org, created, "w1", ""), func(context.Context, codexstart.AbandonedStart) bool { return false }, msg)
		var coded *rpc.Error
		if !errors.As(err, &coded) || coded.Code != proto.CodeAgentStartStalled {
			t.Fatalf("%s with gone=false = %v, want CodeAgentStartStalled", code, err)
		}
	}
}

func TestPaneGonePredicate(t *testing.T) {
	if !codexstart.PaneGone(
		[]host.Agent{{PaneID: "w1:p1"}},
		[]host.Agent{{PaneID: "w1:p3"}},
		"w1:p2",
	) {
		t.Fatal("absent pane reported as still present")
	}
	if codexstart.PaneGone([]host.Agent{{PaneID: "w1:p2"}}, nil, "w1:p2") {
		t.Fatal("pane present in layout panes reported as gone")
	}
	if codexstart.PaneGone(nil, []host.Agent{{PaneID: "w1:p2"}}, "w1:p2") {
		t.Fatal("pane present in layout agents reported as gone")
	}
}

func TestWaitThreadTimeoutAndSignInClassification(t *testing.T) {
	now := time.Now()
	basePorts := func(paneIsCodex bool, screenText string) codexstart.ThreadWaitPorts {
		cur := now
		return codexstart.ThreadWaitPorts{
			Poll:        10 * time.Millisecond,
			MaxWait:     20 * time.Millisecond,
			DialogPause: time.Millisecond,
			HomeBudget:  func() time.Duration { return time.Second },
			Homes:       func(string) []string { return nil },
			Rollouts:    func(string, time.Time) []codexstart.Rollout { return nil },
			ReadPane:    func(context.Context, string) (string, error) { return screenText, nil },
			StartupFailure: func(context.Context, string, string) error {
				return nil
			},
			SendKeys:       func(context.Context, string, ...string) error { return nil },
			SkipUpdateKeys: func(string) []string { return nil },
			Sleep: func(_ context.Context, d time.Duration) bool {
				cur = cur.Add(d)
				return true
			},
			Now:          func() time.Time { return cur },
			EvalSymlinks: func(p string) (string, error) { return p, nil },
			PaneIsCodex:  func(context.Context, string) bool { return paneIsCodex },
			SignInError:  &rpc.Error{Code: proto.CodeCodexNotLoggedIn, Message: "sign in"},
			StallError:   func(m string) error { return &rpc.Error{Code: proto.CodeAgentStartStalled, Message: m} },
		}
	}

	// Timeout without a Codex agent keeps a generic launcher error (not *rpc.Error).
	_, err := codexstart.WaitThread(context.Background(), "w1:p2", "/proj", "hi", now, basePorts(false, ""))
	var coded *rpc.Error
	if err == nil || errors.As(err, &coded) {
		t.Fatalf("timeout without agent = %v, want generic error", err)
	}

	// Timeout with a Codex agent returns CodeAgentStartStalled.
	_, err = codexstart.WaitThread(context.Background(), "w1:p2", "/proj", "hi", now, basePorts(true, ""))
	if !errors.As(err, &coded) || coded.Code != proto.CodeAgentStartStalled {
		t.Fatalf("timeout with agent = %v, want CodeAgentStartStalled", err)
	}

	// Sign-in screen returns SignInError immediately.
	_, err = codexstart.WaitThread(context.Background(), "w1:p2", "/proj", "hi", now, basePorts(true, codexSignIn))
	if !errors.As(err, &coded) || coded.Code != proto.CodeCodexNotLoggedIn {
		t.Fatalf("sign-in screen = %v, want CodeCodexNotLoggedIn", err)
	}
}

func TestWaitThreadHooksReviewAndFooterNegativeControl(t *testing.T) {
	const hooksReview = "  Hooks need review\n  8 hooks are new or changed.\n  Hooks can run outside the sandbox after you trust them.\n\n" +
		"› 1. Review hooks\n  2. Trust all and continue\n  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"
	const footerOnly = "  enter confirm · esc skip\n"

	hooksErr := &rpc.Error{Code: proto.CodeAgentStartStalled, Message: "hooks review required"}
	run := func(screenText string) (error, int, time.Duration) {
		now := time.Now()
		cur := now
		sentKeys := 0
		ports := codexstart.ThreadWaitPorts{
			Poll:        10 * time.Millisecond,
			MaxWait:     time.Minute,
			DialogPause: time.Millisecond,
			HomeBudget:  func() time.Duration { return time.Second },
			Homes:       func(string) []string { return nil },
			Rollouts:    func(string, time.Time) []codexstart.Rollout { return nil },
			ReadPane:    func(context.Context, string) (string, error) { return screenText, nil },
			StartupFailure: func(context.Context, string, string) error {
				return nil
			},
			SendKeys: func(context.Context, string, ...string) error {
				sentKeys++
				return nil
			},
			SkipUpdateKeys: func(string) []string { return nil },
			Sleep: func(_ context.Context, d time.Duration) bool {
				cur = cur.Add(d)
				return true
			},
			Now:              func() time.Time { return cur },
			EvalSymlinks:     func(p string) (string, error) { return p, nil },
			PaneIsCodex:      func(context.Context, string) bool { return true },
			SignInError:      &rpc.Error{Code: proto.CodeCodexNotLoggedIn, Message: "sign in"},
			HooksReviewError: hooksErr,
			StallError:       func(m string) error { return &rpc.Error{Code: proto.CodeAgentStartStalled, Message: m} },
		}
		_, err := codexstart.WaitThread(context.Background(), "w1:p2", "/proj", "hi", now, ports)
		return err, sentKeys, cur.Sub(now)
	}

	err, keys, elapsed := run(hooksReview)
	if !errors.Is(err, hooksErr) || keys != 0 || elapsed >= time.Second {
		t.Fatalf("hooks review = (%v, keys=%d, elapsed=%s), want immediate HooksReviewError with no keys", err, keys, elapsed)
	}

	err, keys, elapsed = run(footerOnly)
	var coded *rpc.Error
	if errors.Is(err, hooksErr) || !errors.As(err, &coded) || coded.Code != proto.CodeAgentStartStalled || keys != 0 || elapsed < time.Minute {
		t.Fatalf("footer-only control = (%v, keys=%d, elapsed=%s), want ordinary timeout without hooks-review match or keys", err, keys, elapsed)
	}
}
