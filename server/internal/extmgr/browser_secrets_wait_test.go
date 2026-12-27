package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func (f *fillHarness) runCtx(ctx context.Context, sessionID, script string) proto.ToolResult {
	args, _ := json.Marshal(map[string]any{"machine": "mac", "script": script})
	return f.h.callBrowserTool(ctx, "", sessionID, "browser_run", args)
}

func TestProviderErrorClassifiesSecretCodes(t *testing.T) {
	prov := extension.SecretProvider{Extension: "example-vault", Name: "Example Vault"}
	const rawSecretStderr = "raw-provider-stderr-must-not-leak-9c4f"

	cases := []struct {
		rpcCode     string
		wantCode    string
		recoverable bool
		leaksRaw    bool
	}{
		{"locked", "locked", true, false},
		{"authorization_required", "authorization_required", true, false},
		{"not_signed_in", "not_signed_in", false, false},
		{"app_missing", "app_missing", false, false},
		{"op_missing", "app_missing", false, false},
		{"offline", "offline", false, false},
		{"not_found", "not_found", false, false},
		{"rate_limited", "rate_limited", false, false},
		{"refused", "refused", false, true},
		{"unexpected_code", "failed", false, true},
	}

	for _, tc := range cases {
		t.Run(tc.rpcCode, func(t *testing.T) {
			se := providerError(prov, &rpc.Error{Code: tc.rpcCode, Message: rawSecretStderr}, false)
			if se.Code != tc.wantCode {
				t.Fatalf("code = %q, want %q", se.Code, tc.wantCode)
			}
			_, gotRecoverable := isRecoverableLockError(se)
			if gotRecoverable != tc.recoverable {
				t.Fatalf("recoverable = %v, want %v", gotRecoverable, tc.recoverable)
			}
			for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
				text := se.Text(lang)
				if strings.TrimSpace(text) == "" || strings.Contains(text, "hub-extension_secrets.") {
					t.Fatalf("lang %s: missing localized text: %q", lang, text)
				}
				if !tc.leaksRaw && strings.Contains(text, rawSecretStderr) {
					t.Fatalf("lang %s: structured code %q leaked raw provider text: %q", lang, tc.rpcCode, text)
				}
			}
		})
	}

	if _, ok := isRecoverableLockError(errors.New("plain error")); ok {
		t.Fatal("plain error must not be classified as recoverable lock")
	}
	if se := providerError(prov, errors.New("boom"), true); se.Code != "failed" {
		t.Fatalf("timeout code = %q, want failed", se.Code)
	}
}

func setMachineConfigForTest(m *Machine, name, kind string) {
	cfg := m.config()
	if name != "" {
		cfg.Name = name
	}
	cfg.Kind = kind
	m.listed.Store(&cfg)
}

func newLocalUnlockFillHarness(t *testing.T) *fillHarness {
	t.Helper()
	f := newFillHarness(t)
	setMachineConfigForTest(f.h.machineByID("mac"), "mac", "local")
	return f
}

func TestBrowserRunWaitsWhenProviderLockedAndResumes(t *testing.T) {
	for _, lockCode := range []string{"locked", "authorization_required"} {
		t.Run(lockCode, func(t *testing.T) {
			f := newLocalUnlockFillHarness(t)
			f.h.opts.Lang = func() i18n.Lang { return i18n.En }
			lockFile := f.providers + ".locked"
			if err := os.WriteFile(lockFile, []byte(lockCode), 0o600); err != nil {
				t.Fatal(err)
			}
			var unlockCards []proto.Interaction
			yes := true
			f.h.opts.Ask = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
				unlockCards = append(unlockCards, ix)
				if err := os.Remove(lockFile); err != nil {
					return proto.Resolution{}, err
				}
				return proto.Resolution{Allow: &yes, Text: "owner-note-never-store"}, nil
			}

			out := f.run(fillTestScript)
			if out.IsError {
				t.Fatalf("locked provider (%s) failed instead of waiting and resuming: %+v", lockCode, out)
			}
			if len(unlockCards) != 1 {
				t.Fatalf("unlock cards = %d, want 1", len(unlockCards))
			}
			card := unlockCards[0]
			if card.DecisionClass != proto.DecisionInPerson {
				t.Fatalf("unlock card DecisionClass = %q, want %q", card.DecisionClass, proto.DecisionInPerson)
			}
			if card.AlwaysLabel != "" || card.AlwaysHonored != nil {
				t.Fatalf("unlock card must not offer Always: label=%q honored=%v", card.AlwaysLabel, card.AlwaysHonored)
			}
			for _, want := range []string{"login.example.com", "mac", "Example Vault", "10 minutes"} {
				if !strings.Contains(card.Summary, want) {
					t.Fatalf("unlock card summary %q missing %q", card.Summary, want)
				}
			}
			rawCard, _ := json.Marshal(card)
			for _, forbidden := range []string{"exv://", "Site Login", "page.fill", "username", "password"} {
				if strings.Contains(string(rawCard), forbidden) {
					t.Fatalf("unlock card leaked %q: %s", forbidden, rawCard)
				}
			}
			f.noFillValues("unlock card", string(rawCard))
			if len(f.cards) != 1 {
				t.Fatalf("hand-off cards = %d, want 1 (unlock card must not approve the secret)", len(f.cards))
			}
			if len(f.calls) != 1 || len(f.staged) != 2 {
				t.Fatalf("fill did not complete after unlock: calls=%d staged=%d", len(f.calls), len(f.staged))
			}
			if got := f.h.secretUnlockWaits.pendingCount(); got != 0 {
				t.Fatalf("pending waits after completion = %d, want 0", got)
			}

			resultJSON, _ := json.Marshal(out)
			logsJoined := strings.Join(f.logs, "\n")
			f.noFillValues("tool result", string(resultJSON))
			f.noFillValues("logs", logsJoined)
			if strings.Contains(string(resultJSON), "owner-note-never-store") || strings.Contains(logsJoined, "owner-note-never-store") {
				t.Fatal("owner-typed words leaked into result or logs")
			}
		})
	}
}

func TestBrowserRunPermanentProviderErrorsFailImmediatelyWithoutCard(t *testing.T) {
	for _, tc := range []struct {
		code string
		want string
	}{
		{"not_signed_in", "not signed in"},
		{"not_found", "has nothing at this reference"},
		{"app_missing", "not installed"},
		{"op_missing", "not installed"},
		{"offline", "offline"},
		{"refused", "refused"},
		{"rate_limited", "too many requests"},
		{"boom", "could not supply"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			f := newLocalUnlockFillHarness(t)
			f.h.opts.Lang = func() i18n.Lang { return i18n.En }
			lockFile := f.providers + ".locked"
			if err := os.WriteFile(lockFile, []byte(tc.code), 0o600); err != nil {
				t.Fatal(err)
			}
			askCount := 0
			f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
				askCount++
				return proto.Resolution{}, errors.New("unexpected ask")
			}

			out := f.run(fillTestScript)
			if !out.IsError || !strings.Contains(out.Content[0].Text, "Nothing was filled") || !strings.Contains(out.Content[0].Text, tc.want) {
				t.Fatalf("answer = %+v, want %q", out, tc.want)
			}
			if askCount != 0 || len(f.cards) != 0 || len(f.resolves()) != 0 || f.staged != nil || len(f.calls) != 0 {
				t.Fatalf("permanent error suspended or acted: asks=%d handoff=%d resolves=%d calls=%d",
					askCount, len(f.cards), len(f.resolves()), len(f.calls))
			}
			if got := f.h.secretUnlockWaits.pendingCount(); got != 0 {
				t.Fatalf("pending waits = %d, want 0", got)
			}
		})
	}

	t.Run("not_signed_in_during_resolve_fails_immediately", func(t *testing.T) {
		f := newLocalUnlockFillHarness(t)
		f.h.opts.Lang = func() i18n.Lang { return i18n.En }
		lockFile := f.providers + ".locked"
		f.approve = func(proto.SecretHandoffInput) (string, string) {
			_ = os.WriteFile(lockFile, []byte("not_signed_in"), 0o600)
			return "device:phone-1", ""
		}
		askCount := 0
		f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
			askCount++
			return proto.Resolution{}, errors.New("unexpected unlock card for revoked/unconfigured credentials")
		}

		out := f.run(fillTestScript)
		if !out.IsError || !strings.Contains(out.Content[0].Text, "not signed in") {
			t.Fatalf("resolve not_signed_in = %+v, want not signed in error", out)
		}
		if askCount != 0 || len(f.cards) != 1 || f.staged != nil || len(f.calls) != 0 {
			t.Fatalf("resolve not_signed_in suspended or filled: asks=%d handoff=%d calls=%d",
				askCount, len(f.cards), len(f.calls))
		}
		if got := f.h.secretUnlockWaits.pendingCount(); got != 0 {
			t.Fatalf("pending waits = %d, want 0", got)
		}
	})
}

func TestBrowserRunUnlockCardOutcomesProduceDistinctNonRetryingErrors(t *testing.T) {
	yes := true
	no := false
	baseTime := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name     string
		res      proto.Resolution
		askErr   error
		advance  time.Duration
		wantText string
	}{
		{"declined", proto.Resolution{Allow: &no, Text: "owner-private-word"}, nil, 0, "declined unlocking"},
		{"closed", proto.Resolution{Dismiss: true, Text: "owner-private-word"}, nil, 0, "closed without confirmation"},
		{"cancelled_card", proto.Resolution{Cancel: true}, nil, 0, "closed without confirmation"},
		{"expired_by_reason", proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}, nil, 0, "expired after"},
		{"expired_by_clock", proto.Resolution{Allow: &yes}, nil, 11 * time.Minute, "expired after"},
		{"expired_late", proto.Resolution{Allow: &yes, Late: true}, nil, 0, "expired after"},
		{"expired_by_ask_deadline", proto.Resolution{}, context.DeadlineExceeded, 0, "expired after"},
		{"supervisor_rejected", proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}, nil, 0, "only the owner in person"},
		{"autonomous_rejected", proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByDefault}, nil, 0, "only the owner in person"},
		{"remembered_rule_rejected", proto.Resolution{Allow: &yes, Remembered: true}, nil, 0, "only the owner in person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLocalUnlockFillHarness(t)
			f.h.opts.Lang = func() i18n.Lang { return i18n.En }
			now := baseTime
			f.h.secretUnlockNow = func() time.Time { return now }
			if err := os.WriteFile(f.providers+".locked", []byte("locked"), 0o600); err != nil {
				t.Fatal(err)
			}
			askCount := 0
			f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
				askCount++
				now = now.Add(tc.advance)
				return tc.res, tc.askErr
			}

			out := f.run(fillTestScript)
			if !out.IsError || !strings.Contains(out.Content[0].Text, "Nothing was filled") || !strings.Contains(out.Content[0].Text, tc.wantText) {
				t.Fatalf("answer = %+v, want %q", out, tc.wantText)
			}
			if strings.Contains(out.Content[0].Text, "owner-private-word") || strings.Contains(strings.Join(f.logs, "\n"), "owner-private-word") {
				t.Fatal("owner-typed words leaked")
			}
			if askCount != 1 || len(f.cards) != 0 || len(f.resolves()) != 0 || f.staged != nil || len(f.calls) != 0 {
				t.Fatalf("unexpected side effects: asks=%d handoff=%d resolves=%d calls=%d",
					askCount, len(f.cards), len(f.resolves()), len(f.calls))
			}
			if got := f.h.secretUnlockWaits.pendingCount(); got != 0 {
				t.Fatalf("pending waits = %d, want 0", got)
			}
		})
	}

	t.Run("task_context_cancelled", func(t *testing.T) {
		f := newLocalUnlockFillHarness(t)
		f.h.opts.Lang = func() i18n.Lang { return i18n.En }
		if err := os.WriteFile(f.providers+".locked", []byte("locked"), 0o600); err != nil {
			t.Fatal(err)
		}
		askStarted := make(chan struct{})
		f.h.opts.Ask = func(ctx context.Context, _ proto.Interaction) (proto.Resolution, error) {
			close(askStarted)
			<-ctx.Done()
			return proto.Resolution{}, ctx.Err()
		}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- f.runCtx(ctx, "conv-cancel-001", fillTestScript)
		}()
		<-askStarted
		cancel()
		out := <-done
		if !out.IsError || !strings.Contains(out.Content[0].Text, "cancelled") {
			t.Fatalf("cancelled task answer = %+v, want cancelled", out)
		}
		if len(f.cards) != 0 || len(f.calls) != 0 || f.h.secretUnlockWaits.pendingCount() != 0 {
			t.Fatalf("leaked state after cancel: handoff=%d calls=%d pending=%d",
				len(f.cards), len(f.calls), f.h.secretUnlockWaits.pendingCount())
		}
	})
}

func TestBrowserRunUnlockPostConfirmValidationBlocksUnsafeResume(t *testing.T) {
	yes := true

	for _, tc := range []struct {
		name      string
		mutate    func(t *testing.T, f *fillHarness, lockFile string)
		wantErr   string
		wantFill  bool
		wantAsks  int
		wantCards int
	}{
		{
			name:     "still_locked",
			mutate:   func(*testing.T, *fillHarness, string) {},
			wantErr:  "still locked",
			wantAsks: 1,
		},
		{
			name: "page_changed_path",
			mutate: func(t *testing.T, f *fillHarness, lockFile string) {
				_ = os.Remove(lockFile)
				f.mu.Lock()
				f.probe = "https://login.example.com/settings"
				f.mu.Unlock()
			},
			wantErr:  "page on mac changed",
			wantAsks: 1,
		},
		{
			name: "page_changed_host",
			mutate: func(t *testing.T, f *fillHarness, lockFile string) {
				_ = os.Remove(lockFile)
				f.mu.Lock()
				f.probe = "https://evil.example.net/signin"
				f.mu.Unlock()
			},
			wantErr:  "page on mac changed",
			wantAsks: 1,
		},
		{
			name: "page_changed_blank",
			mutate: func(t *testing.T, f *fillHarness, lockFile string) {
				_ = os.Remove(lockFile)
				f.mu.Lock()
				f.probe = "about:blank"
				f.mu.Unlock()
			},
			wantErr:  "open the sign-in page",
			wantAsks: 1,
		},
		{
			name: "browser_disabled",
			mutate: func(t *testing.T, f *fillHarness, lockFile string) {
				_ = os.Remove(lockFile)
				if err := f.h.deviceSettings(egoExtensionID).put(context.Background(), "machines", "mac", false); err != nil {
					t.Fatal(err)
				}
			},
			wantErr:  "no longer allowed",
			wantAsks: 1,
		},
		{
			name: "machine_offline",
			mutate: func(t *testing.T, f *fillHarness, lockFile string) {
				_ = os.Remove(lockFile)
				m := f.h.machineByID("mac")
				m.mu.Lock()
				m.online = false
				m.mu.Unlock()
			},
			wantErr:  "went offline",
			wantAsks: 1,
		},
		{
			name: "not_ready",
			mutate: func(t *testing.T, f *fillHarness, lockFile string) {
				_ = os.Remove(lockFile)
				f.ready = errors.New("mac cannot fill secrets now: node changed")
			},
			wantErr:  "node changed",
			wantAsks: 1,
		},
		{
			name: "item_missing_after_unlock",
			mutate: func(t *testing.T, _ *fillHarness, lockFile string) {
				if err := os.WriteFile(lockFile, []byte("not_found"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantErr:  "has nothing at this reference",
			wantAsks: 1,
		},
		{
			name: "app_missing_after_unlock",
			mutate: func(t *testing.T, _ *fillHarness, lockFile string) {
				if err := os.WriteFile(lockFile, []byte("op_missing"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantErr:  "not installed",
			wantAsks: 1,
		},
		{
			name: "offline_after_unlock",
			mutate: func(t *testing.T, _ *fillHarness, lockFile string) {
				if err := os.WriteFile(lockFile, []byte("offline"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantErr:  "offline",
			wantAsks: 1,
		},
		{
			name: "same_page_with_new_query",
			mutate: func(t *testing.T, f *fillHarness, lockFile string) {
				_ = os.Remove(lockFile)
				f.mu.Lock()
				f.probe = "https://login.example.com/signin?nonce=999"
				f.mu.Unlock()
			},
			wantFill:  true,
			wantAsks:  1,
			wantCards: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLocalUnlockFillHarness(t)
			f.h.opts.Lang = func() i18n.Lang { return i18n.En }
			lockFile := f.providers + ".locked"
			if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
				t.Fatal(err)
			}
			asks := 0
			f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
				asks++
				tc.mutate(t, f, lockFile)
				return proto.Resolution{Allow: &yes}, nil
			}

			out := f.run(fillTestScript)
			if asks != tc.wantAsks {
				t.Fatalf("unlock asks = %d, want %d", asks, tc.wantAsks)
			}
			if tc.wantFill {
				if out.IsError || len(f.cards) != tc.wantCards || len(f.calls) != 1 {
					t.Fatalf("expected fill to resume: out=%+v cards=%d calls=%d", out, len(f.cards), len(f.calls))
				}
				return
			}
			if !out.IsError || !strings.Contains(out.Content[0].Text, tc.wantErr) {
				t.Fatalf("out = %+v, want error containing %q", out, tc.wantErr)
			}
			if len(f.cards) != 0 || len(f.resolves()) != 0 || len(f.calls) != 0 {
				t.Fatalf("unsafe resume acted: handoff=%d resolves=%d calls=%d", len(f.cards), len(f.resolves()), len(f.calls))
			}
		})
	}

	t.Run("conversation_changed", func(t *testing.T) {
		f := newLocalUnlockFillHarness(t)
		f.h.opts.Lang = func() i18n.Lang { return i18n.En }
		lockFile := f.providers + ".locked"
		if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
			t.Fatal(err)
		}
		var assistantMachine atomic.Value
		assistantMachine.Store("hub-a")
		f.h.opts.AssistantMachine = func() string { return assistantMachine.Load().(string) }
		f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
			_ = os.Remove(lockFile)
			assistantMachine.Store("hub-b")
			return proto.Resolution{Allow: &yes}, nil
		}

		out := f.run(fillTestScript)
		if !out.IsError || !strings.Contains(out.Content[0].Text, "conversation changed") {
			t.Fatalf("out = %+v, want conversation changed", out)
		}
		if len(f.cards) != 0 || len(f.calls) != 0 {
			t.Fatalf("resumed after conversation changed: cards=%d calls=%d", len(f.cards), len(f.calls))
		}
	})
}

func TestBrowserRunConcurrentLockedCallsShareOneCardAndResumeAtMostOnce(t *testing.T) {
	f := newLocalUnlockFillHarness(t)
	f.h.opts.Lang = func() i18n.Lang { return i18n.En }
	lockFile := f.providers + ".locked"
	if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
		t.Fatal(err)
	}

	var askCount atomic.Int32
	askEntered := make(chan struct{})
	releaseAsk := make(chan struct{})
	yes := true
	f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
		if askCount.Add(1) == 1 {
			close(askEntered)
		}
		<-releaseAsk
		_ = os.Remove(lockFile)
		return proto.Resolution{Allow: &yes}, nil
	}

	const total = 4
	results := make([]proto.ToolResult, total)
	joined := make(chan struct{}, total)
	f.h.secretUnlockWaits.onWaiterJoined = func() { joined <- struct{}{} }
	var wg sync.WaitGroup

	// Start leader first so the single card is definitely pending before followers join.
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[0] = f.runCtx(context.Background(), "conv-shared-01", fillTestScript)
	}()
	<-askEntered

	// Start a follower that cancels before approval, ensuring it exits without cancelling the leader.
	followerCtx, cancelFollower := context.WithCancel(context.Background())
	followerDone := make(chan proto.ToolResult, 1)
	go func() {
		followerDone <- f.runCtx(followerCtx, "conv-shared-01", fillTestScript)
	}()
	<-joined
	cancelFollower()
	cancelledOut := <-followerDone
	if !cancelledOut.IsError || !strings.Contains(cancelledOut.Content[0].Text, "cancelled") {
		t.Fatalf("cancelled follower = %+v, want cancelled", cancelledOut)
	}

	// Start remaining concurrent followers and wait until all have joined the active wait.
	for i := 1; i < total; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[idx] = f.runCtx(context.Background(), "conv-shared-01", fillTestScript)
		}()
	}
	for range total - 1 {
		<-joined
	}

	// Release the single unlock card; wait for all callers to settle.
	close(releaseAsk)
	wg.Wait()

	if got := askCount.Load(); got != 1 {
		t.Fatalf("unlock cards raised = %d, want 1", got)
	}
	succeeded := 0
	alreadyContinuing := 0
	for _, r := range results {
		if !r.IsError {
			succeeded++
		} else if strings.Contains(r.Content[0].Text, "already continuing") {
			alreadyContinuing++
		}
	}
	if succeeded != 1 || alreadyContinuing != total-1 {
		t.Fatalf("resumed=%d alreadyContinuing=%d, want 1/%d (results=%+v)", succeeded, alreadyContinuing, total-1, results)
	}
	if len(f.calls) != 1 || len(f.cards) != 1 {
		t.Fatalf("browser calls=%d handoff cards=%d, want 1 each", len(f.calls), len(f.cards))
	}
	if got := f.h.secretUnlockWaits.pendingCount(); got != 0 {
		t.Fatalf("pending waits after concurrent batch = %d, want 0", got)
	}
}

func TestBrowserRunMultiRoundAndTurnBoundaryCleanup(t *testing.T) {
	devs := &sessionItemsDevices{
		machine: "hub-multi",
		items:   map[string][]proto.Item{},
	}
	f := newFillHarnessWithDevices(t, devs)
	setMachineConfigForTest(f.h.machineByID("mac"), "mac", "local")
	f.h.opts.Lang = func() i18n.Lang { return i18n.En }
	f.h.opts.AssistantMachine = func() string { return "hub-multi" }
	lockFile := f.providers + ".locked"
	yes := true
	no := false

	// Round 1: cancelled wait cleans up so round 2 can wait cleanly.
	if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	f.h.opts.Ask = func(ctx context.Context, _ proto.Interaction) (proto.Resolution, error) {
		close(entered)
		<-ctx.Done()
		return proto.Resolution{}, ctx.Err()
	}
	ctx1, cancel1 := context.WithCancel(context.Background())
	r1 := make(chan proto.ToolResult, 1)
	go func() { r1 <- f.runCtx(ctx1, "conv-multi-01", fillTestScript) }()
	<-entered
	cancel1()
	if out := <-r1; !out.IsError || f.h.secretUnlockWaits.pendingCount() != 0 {
		t.Fatalf("round 1 cancel: out=%+v pending=%d", out, f.h.secretUnlockWaits.pendingCount())
	}

	// Round 2: same conversation succeeds after unlocking.
	asks := 0
	f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
		asks++
		_ = os.Remove(lockFile)
		return proto.Resolution{Allow: &yes}, nil
	}
	if out := f.runCtx(context.Background(), "conv-multi-01", fillTestScript); out.IsError {
		t.Fatalf("round 2 failed after prior cancel cleanup: %+v", out)
	}
	if asks != 1 {
		t.Fatalf("round 2 asks = %d, want 1", asks)
	}

	// Round 3: turn-scoped non-re-raise prevents a second card in the same turn, allows a new turn.
	devs.mu.Lock()
	devs.items["conv-multi-01"] = []proto.Item{{ID: "1#0", Seq: 1, Role: "user", Kind: proto.KindText}}
	devs.mu.Unlock()
	if err := os.WriteFile(lockFile, []byte("authorization_required"), 0o600); err != nil {
		t.Fatal(err)
	}
	turnAsks := 0
	f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
		turnAsks++
		if turnAsks == 1 {
			return proto.Resolution{Allow: &no}, nil
		}
		_ = os.Remove(lockFile)
		return proto.Resolution{Allow: &yes}, nil
	}
	outDeclined := f.runCtx(context.Background(), "conv-multi-01", fillTestScript)
	if !outDeclined.IsError || !strings.Contains(outDeclined.Content[0].Text, "declined") {
		t.Fatalf("turn-1 first attempt = %+v, want declined", outDeclined)
	}
	outSameTurn := f.runCtx(context.Background(), "conv-multi-01", fillTestScript)
	if !outSameTurn.IsError || turnAsks != 1 {
		t.Fatalf("same turn raised a second card: asks=%d out=%+v", turnAsks, outSameTurn)
	}
	devs.mu.Lock()
	devs.items["conv-multi-01"] = []proto.Item{{ID: "2#0", Seq: 2, Role: "user", Kind: proto.KindText}}
	devs.mu.Unlock()
	outNextTurn := f.runCtx(context.Background(), "conv-multi-01", fillTestScript)
	if outNextTurn.IsError || turnAsks != 2 {
		t.Fatalf("new turn did not raise a fresh card and resume: asks=%d out=%+v", turnAsks, outNextTurn)
	}
}

func TestBrowserRunUnlockDuringResolveRestartsWithFreshHandoffCard(t *testing.T) {
	f := newLocalUnlockFillHarness(t)
	f.h.opts.Lang = func() i18n.Lang { return i18n.En }
	lockFile := f.providers + ".locked"

	// Lock the provider right after the first hand-off card approves so ResolveSecret hits locked.
	handoffs := 0
	f.approve = func(proto.SecretHandoffInput) (string, string) {
		handoffs++
		if handoffs == 1 {
			_ = os.WriteFile(lockFile, []byte("locked"), 0o600)
		}
		return "device:phone-1", ""
	}
	yes := true
	unlockAsks := 0
	f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
		unlockAsks++
		_ = os.Remove(lockFile)
		return proto.Resolution{Allow: &yes}, nil
	}

	out := f.run(fillTestScript)
	if out.IsError {
		t.Fatalf("resolve-time lock did not recover: %+v", out)
	}
	if unlockAsks != 1 || handoffs != 2 || len(f.calls) != 1 || len(f.staged) != 2 {
		t.Fatalf("unlockAsks=%d handoffs=%d calls=%d staged=%d, want 1/2/1/2",
			unlockAsks, handoffs, len(f.calls), len(f.staged))
	}
}

type sessionItemsDevices struct {
	mu      sync.Mutex
	machine string
	items   map[string][]proto.Item
	queries []string
}

func (d *sessionItemsDevices) Has(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return id == d.machine
}

func (d *sessionItemsDevices) CallNode(_ context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if method != assistantwire.DeviceSessionItems {
		return nil, errors.New("unexpected method: " + method)
	}
	var p struct {
		SessionID string `json:"session_id"`
		Turns     int    `json:"turns"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if id != d.machine {
		return nil, errors.New("unknown machine: " + id)
	}
	d.queries = append(d.queries, fmt.Sprintf("%s:%s:%d", id, p.SessionID, p.Turns))
	out, err := json.Marshal(map[string]any{"items": d.items[p.SessionID]})
	return out, err
}

func namedSecretProviderPackage(t *testing.T, id, contribID, name, scheme, out string) string {
	t.Helper()
	dir := t.TempDir()
	self, _ := os.Executable()
	_ = os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "bin", "vault"), []byte("#!/bin/sh\nPERSONA_TEST_PLUGIN=secrets exec "+self+" \"$@\"\n"), 0o755)
	manifest := fmt.Sprintf(`{"manifest_version": 1, "id": %q, "name": %q, "version": "1.0.0",
		"engines": {"plugin_protocol": 1}, "runtime": {"command": {%q: "bin/vault"}, "env": {"SECRETS_OUT": %q, "SECRETS_ID": %q}},
		"contributes": {"secret_providers": [{"id": %q, "name": %q, "schemes": [%q]}]}}`,
		id, name, runtime.GOOS+"-"+runtime.GOARCH, out, id, contribID, name, scheme)
	_ = os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644)
	return dir
}

func TestBrowserRunMultiProviderUnlocksEachProviderOnce(t *testing.T) {
	f := newLocalUnlockFillHarness(t)
	f.h.opts.Lang = func() i18n.Lang { return i18n.En }

	// Install a second secret provider ("second-vault", scheme "sv2").
	secondOut := filepath.Join(t.TempDir(), "calls-second.jsonl")
	mux := f.h.routes()
	pc, pv := call(t, mux, "POST", "/api/v1/plugins/-/preview", f.h.cfg.Token,
		`{"source": "dir:`+namedSecretProviderPackage(t, "second-vault", "vault-two", "Second Vault", "sv2", secondOut)+`"}`)
	if pc != 200 {
		t.Fatalf("preview second provider: %d %v", pc, pv)
	}
	if c, body := call(t, mux, "POST", "/api/v1/plugins/-/install", f.h.cfg.Token,
		fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"])); c != 200 {
		t.Fatalf("install second provider: %d %v", c, body)
	}
	waitLong(t, "second provider found", func() bool {
		p, ok := f.h.SecretProviderOf("sv2://Example/Site Login/password")
		return ok && p.Extension == "second-vault"
	})

	lockA := f.providers + ".locked"
	lockB := secondOut + ".locked"
	if err := os.WriteFile(lockA, []byte("locked"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockB, []byte("authorization_required"), 0o600); err != nil {
		t.Fatal(err)
	}

	var askedProviders []string
	yes := true
	f.h.opts.Ask = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
		var in struct {
			Provider string `json:"provider"`
		}
		_ = json.Unmarshal(ix.ToolInput, &in)
		askedProviders = append(askedProviders, in.Provider)
		switch in.Provider {
		case "example-vault":
			if err := os.Remove(lockA); err != nil {
				return proto.Resolution{}, err
			}
		case "second-vault":
			if err := os.Remove(lockB); err != nil {
				return proto.Resolution{}, err
			}
		default:
			return proto.Resolution{}, fmt.Errorf("unexpected provider %q", in.Provider)
		}
		return proto.Resolution{Allow: &yes}, nil
	}

	multiScript := `await page.fill("@3", {secret: "exv://Example/Site Login/username"});
await page.fill("@4", {secret: "sv2://Example/Site Login/password"});`
	out := f.run(multiScript)
	if out.IsError {
		t.Fatalf("multi-provider fill failed after unlocking both providers: %+v", out)
	}
	if len(askedProviders) != 2 || askedProviders[0] != "example-vault" || askedProviders[1] != "second-vault" {
		t.Fatalf("asked providers = %v, want [example-vault second-vault]", askedProviders)
	}
	if len(f.cards) != 1 || len(f.calls) != 1 || len(f.staged) != 2 {
		t.Fatalf("multi-provider fill state: handoffs=%d calls=%d staged=%d", len(f.cards), len(f.calls), len(f.staged))
	}

	// If provider B stays locked after its own confirmation, it must still fail without re-asking.
	if err := os.WriteFile(lockA, []byte("locked"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockB, []byte("locked"), 0o600); err != nil {
		t.Fatal(err)
	}
	askedProviders = nil
	f.h.opts.Ask = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
		var in struct {
			Provider string `json:"provider"`
		}
		_ = json.Unmarshal(ix.ToolInput, &in)
		askedProviders = append(askedProviders, in.Provider)
		if in.Provider == "example-vault" {
			_ = os.Remove(lockA)
		}
		// Leave lockB in place to verify second-vault is only asked once.
		return proto.Resolution{Allow: &yes}, nil
	}
	outStillLocked := f.run(multiScript)
	if !outStillLocked.IsError || !strings.Contains(outStillLocked.Content[0].Text, "still locked") {
		t.Fatalf("second provider still locked = %+v, want still locked error", outStillLocked)
	}
	if len(askedProviders) != 2 || askedProviders[0] != "example-vault" || askedProviders[1] != "second-vault" {
		t.Fatalf("asked providers when second stayed locked = %v, want [example-vault second-vault]", askedProviders)
	}
}

func TestBrowserRunTurnSuppressionUsesLiveSessionItems(t *testing.T) {
	devs := &sessionItemsDevices{
		machine: "hub-box",
		items: map[string][]proto.Item{
			"conv-live-turn": {
				{ID: "10#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "owner-turn-words-must-not-store"},
				{ID: "11#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolName: "browser_run"},
			},
			"phys-sess-1": {
				{ID: "30#0", Seq: 30, Role: "user", Kind: proto.KindText, Text: "logical-owner-words-must-not-store"},
			},
		},
	}
	f := newFillHarnessWithDevices(t, devs)
	setMachineConfigForTest(f.h.machineByID("mac"), "mac", "local")
	f.h.opts.Lang = func() i18n.Lang { return i18n.En }
	f.h.opts.AssistantMachine = func() string { return "hub-box" }

	lockFile := f.providers + ".locked"
	if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
		t.Fatal(err)
	}

	no := false
	yes := true
	asks := 0
	f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
		asks++
		if asks == 1 {
			return proto.Resolution{Allow: &no}, nil
		}
		_ = os.Remove(lockFile)
		return proto.Resolution{Allow: &yes}, nil
	}

	args, _ := json.Marshal(map[string]any{"machine": "mac", "script": fillTestScript})
	// Turn 1 first attempt: raises unlock card and gets declined.
	out1 := f.h.callBrowserTool(context.Background(), "hub-box", "conv-live-turn", "browser_run", args)
	if !out1.IsError || !strings.Contains(out1.Content[0].Text, "declined") || asks != 1 {
		t.Fatalf("turn 1 first call = %+v (asks=%d), want declined with 1 card", out1, asks)
	}
	// Turn 1 second attempt (more tool items appended in the same turn): must suppress without raising a second card.
	devs.mu.Lock()
	devs.items["conv-live-turn"] = append(devs.items["conv-live-turn"],
		proto.Item{ID: "12#0", Seq: 12, Role: "user", Kind: proto.KindToolResult},
		proto.Item{ID: "13#0", Seq: 13, Role: "assistant", Kind: proto.KindToolUse, ToolName: "browser_run"},
	)
	devs.mu.Unlock()
	out2 := f.h.callBrowserTool(context.Background(), "hub-box", "conv-live-turn", "browser_run", args)
	if !out2.IsError || !strings.Contains(out2.Content[0].Text, "declined") || asks != 1 {
		t.Fatalf("turn 1 second call = %+v (asks=%d), want suppressed declined with still 1 card", out2, asks)
	}

	// Verify no owner-typed words leaked into wait keys or logs.
	f.h.secretUnlockWaits.mu.Lock()
	for tk := range f.h.secretUnlockWaits.endedTurns {
		if strings.Contains(tk.turn, "owner-turn-words-must-not-store") {
			f.h.secretUnlockWaits.mu.Unlock()
			t.Fatalf("endedTurns key leaked owner text: %q", tk.turn)
		}
	}
	f.h.secretUnlockWaits.mu.Unlock()

	// Turn 2 (owner sends a new message): new opening item allows a fresh unlock card and succeeds.
	devs.mu.Lock()
	devs.items["conv-live-turn"] = []proto.Item{
		{ID: "20#0", Seq: 20, Role: "user", Kind: proto.KindText, Text: "please try again"},
	}
	devs.mu.Unlock()
	out3 := f.h.callBrowserTool(context.Background(), "hub-box", "conv-live-turn", "browser_run", args)
	if out3.IsError || asks != 2 {
		t.Fatalf("turn 2 call = %+v (asks=%d), want resumed success with 2 cards", out3, asks)
	}

	// Same turn 2 after an approved unlock: if provider locks again in turn 2, suppress with turn-ended.
	if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
		t.Fatal(err)
	}
	out4 := f.h.callBrowserTool(context.Background(), "hub-box", "conv-live-turn", "browser_run", args)
	if !out4.IsError || !strings.Contains(out4.Content[0].Text, "already ended in this turn") || asks != 2 {
		t.Fatalf("turn 2 re-lock after approval = %+v (asks=%d), want turn-ended without new card", out4, asks)
	}

	// Logical conversation routing: LogicalAuthenticatedKey resolves physical machine/session + epoch.
	live := make(chan struct{})
	defer close(live)
	logicalCtx := context.WithValue(context.Background(), logicalhistory.LogicalAuthenticatedKey{}, logicalhistory.LogicalAuthenticated{
		Machine:         "hub-box",
		Session:         "logical-conv-1",
		PhysicalMachine: "hub-box",
		PhysicalSession: "phys-sess-1",
		Epoch:           3,
		Live:            live,
	})
	logicalAsks := 0
	f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
		logicalAsks++
		return proto.Resolution{Allow: &no}, nil
	}
	outLog1 := f.h.callBrowserTool(logicalCtx, "hub-box", "logical-conv-1", "browser_run", args)
	if !outLog1.IsError || logicalAsks != 1 {
		t.Fatalf("logical turn first call = %+v (asks=%d), want declined with 1 card", outLog1, logicalAsks)
	}
	outLog2 := f.h.callBrowserTool(logicalCtx, "hub-box", "logical-conv-1", "browser_run", args)
	if !outLog2.IsError || logicalAsks != 1 {
		t.Fatalf("logical turn second call = %+v (asks=%d), want suppressed with still 1 card", outLog2, logicalAsks)
	}
	// A new epoch allows a fresh card even if the physical transcript line ID restarts.
	logicalNextEpochCtx := context.WithValue(context.Background(), logicalhistory.LogicalAuthenticatedKey{}, logicalhistory.LogicalAuthenticated{
		Machine:         "hub-box",
		Session:         "logical-conv-1",
		PhysicalMachine: "hub-box",
		PhysicalSession: "phys-sess-1",
		Epoch:           4,
		Live:            live,
	})
	outLog3 := f.h.callBrowserTool(logicalNextEpochCtx, "hub-box", "logical-conv-1", "browser_run", args)
	if !outLog3.IsError || logicalAsks != 2 {
		t.Fatalf("logical next epoch call = %+v (asks=%d), want fresh card (asks=2)", outLog3, logicalAsks)
	}
}

func nodeSecretProviderPackage(t *testing.T, id, contribID, name, scheme, out string) string {
	t.Helper()
	dir := t.TempDir()
	self, _ := os.Executable()
	_ = os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "bin", "vault"), []byte("#!/bin/sh\nPERSONA_TEST_PLUGIN=secrets exec "+self+" \"$@\"\n"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "bin", "node-vault"), []byte("#!/bin/sh\n"), 0o755)
	manifest := fmt.Sprintf(`{"manifest_version": 1, "id": %q, "name": %q, "version": "1.0.0",
		"engines": {"plugin_protocol": 1},
		"runtime": {"command": {%q: "bin/vault"}, "env": {"SECRETS_OUT": %q, "SECRETS_ID": %q}},
		"node": {"command": {"darwin-arm64": "bin/node-vault", "linux-amd64": "bin/node-vault"}, "machines": "machines"},
		"contributes": {"secret_providers": [{"id": %q, "name": %q, "schemes": [%q]}]},
		"configuration": {"type": "object", "properties": {"machines": {"type": "array", "title": "Computers",
			"items": {"type": "string", "format": "machine", "x-os": ["darwin", "linux"]}}}}}`,
		id, name, runtime.GOOS+"-"+runtime.GOARCH, out, id, contribID, name, scheme)
	_ = os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644)
	return dir
}

func TestBrowserRunUnlockTargetsConfiguredProviderMachine(t *testing.T) {
	setupCrossMachine := func(t *testing.T, machinesJSON string) (f *fillHarness, macA, macB *Machine, lockFile string) {
		t.Helper()
		f = newFillHarness(t)
		f.h.opts.Lang = func() i18n.Lang { return i18n.En }
		macA = f.h.machineByID("mac")
		setMachineConfigForTest(macA, "Mac A", "link")
		macA.mu.Lock()
		macA.info.OS, macA.info.Arch = "darwin", "arm64"
		macA.mu.Unlock()

		macB, _ = extensionNodeMachine(t, f.h, "mac-b", "darwin", "arm64", false)
		setMachineConfigForTest(macB, "Mac B", "link")

		outPath := filepath.Join(t.TempDir(), "node-vault-calls.jsonl")
		mux := f.h.routes()
		pc, pv := call(t, mux, "POST", "/api/v1/plugins/-/preview", f.h.cfg.Token,
			`{"source": "dir:`+nodeSecretProviderPackage(t, "node-vault", "vault-node", "Node Vault", "nvp", outPath)+`"}`)
		if pc != 200 {
			t.Fatalf("preview node provider: %d %v", pc, pv)
		}
		if c, body := call(t, mux, "POST", "/api/v1/plugins/-/install", f.h.cfg.Token,
			fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"])); c != 200 {
			t.Fatalf("install node provider: %d %v", c, body)
		}
		if err := f.h.extensions.reg.SetConfig(context.Background(), "node-vault", json.RawMessage(`{"machines":`+machinesJSON+`}`), "test"); err != nil {
			t.Fatalf("set node-vault config: %v", err)
		}
		waitLong(t, "node provider found", func() bool {
			p, ok := f.h.SecretProviderOf("nvp://Example/Site Login/password")
			return ok && p.Extension == "node-vault"
		})
		return f, macA, macB, outPath + ".locked"
	}

	const nodeVaultScript = `await page.fill("@3", {secret: "nvp://Example/Site Login/username"});
await page.fill("@4", {secret: "nvp://Example/Site Login/password"});`

	t.Run("cross_machine_card_names_provider_computer_and_resumes", func(t *testing.T) {
		f, _, _, lockFile := setupCrossMachine(t, `["mac-b"]`)
		if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
			t.Fatal(err)
		}
		var cards []proto.Interaction
		yes := true
		f.h.opts.Ask = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
			cards = append(cards, ix)
			if err := os.Remove(lockFile); err != nil {
				return proto.Resolution{}, err
			}
			return proto.Resolution{Allow: &yes}, nil
		}

		out := f.run(nodeVaultScript)
		if out.IsError {
			t.Fatalf("cross-machine unlock failed: %+v", out)
		}
		if len(cards) != 1 {
			t.Fatalf("unlock cards = %d, want 1", len(cards))
		}
		var input struct {
			Machine            string `json:"machine"`
			MachineName        string `json:"machine_name"`
			BrowserMachine     string `json:"browser_machine"`
			BrowserMachineName string `json:"browser_machine_name"`
			Provider           string `json:"provider"`
		}
		if err := json.Unmarshal(cards[0].ToolInput, &input); err != nil {
			t.Fatalf("unmarshal card input: %v", err)
		}
		if input.Machine != "mac-b" || input.MachineName != "Mac B" {
			t.Fatalf("unlock card named machine=%q (%q), want mac-b (Mac B)", input.Machine, input.MachineName)
		}
		if input.BrowserMachine != "mac" || input.BrowserMachineName != "Mac A" {
			t.Fatalf("unlock card browser_machine=%q (%q), want mac (Mac A)", input.BrowserMachine, input.BrowserMachineName)
		}
		if !strings.Contains(cards[0].Summary, "browser on Mac A") || !strings.Contains(cards[0].Summary, "Unlock Node Vault on Mac B") {
			t.Fatalf("unlock card summary did not separate browser and provider machines: %q", cards[0].Summary)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			loc := buildUnlockCard(asker{machine: "hub", session: "s1"}, f.h.machineByID("mac"), f.h.machineByID("mac-b"),
				extension.SecretProvider{Extension: "node-vault", Name: "Node Vault"}, "login.example.com",
				time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC), 10*time.Minute, lang)
			if !strings.Contains(loc.Summary, "Mac A") || !strings.Contains(loc.Summary, "Mac B") {
				t.Fatalf("lang %s summary missing browser/unlock machines: %q", lang, loc.Summary)
			}
		}
		if len(f.cards) != 1 || len(f.calls) != 1 || len(f.staged) != 2 {
			t.Fatalf("fill after cross-machine unlock: handoffs=%d calls=%d staged=%d", len(f.cards), len(f.calls), len(f.staged))
		}
	})

	t.Run("cross_machine_provider_computer_goes_offline_blocks_resume", func(t *testing.T) {
		f, _, macB, lockFile := setupCrossMachine(t, `["mac-b"]`)
		if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
			t.Fatal(err)
		}
		yes := true
		f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
			_ = os.Remove(lockFile)
			macB.mu.Lock()
			macB.online = false
			macB.mu.Unlock()
			return proto.Resolution{Allow: &yes}, nil
		}

		out := f.run(nodeVaultScript)
		if !out.IsError || !strings.Contains(out.Content[0].Text, "Mac B went offline") {
			t.Fatalf("offline provider computer = %+v, want Mac B went offline", out)
		}
		if len(f.cards) != 0 || len(f.calls) != 0 {
			t.Fatalf("resumed despite provider computer offline: handoffs=%d calls=%d", len(f.cards), len(f.calls))
		}
	})

	t.Run("cross_machine_provider_route_changes_blocks_resume", func(t *testing.T) {
		f, _, _, lockFile := setupCrossMachine(t, `["mac-b"]`)
		if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
			t.Fatal(err)
		}
		yes := true
		f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
			_ = os.Remove(lockFile)
			if err := f.h.extensions.reg.SetConfig(context.Background(), "node-vault", json.RawMessage(`{"machines":["mac"]}`), "test"); err != nil {
				return proto.Resolution{}, err
			}
			return proto.Resolution{Allow: &yes}, nil
		}

		out := f.run(nodeVaultScript)
		if !out.IsError || !strings.Contains(out.Content[0].Text, "changed while waiting") {
			t.Fatalf("changed provider computer = %+v, want changed while waiting", out)
		}
		if len(f.cards) != 0 || len(f.calls) != 0 {
			t.Fatalf("resumed despite provider route change: handoffs=%d calls=%d", len(f.cards), len(f.calls))
		}
	})

	t.Run("cross_machine_still_locked_names_provider_computer", func(t *testing.T) {
		f, _, _, lockFile := setupCrossMachine(t, `["mac-b"]`)
		if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
			t.Fatal(err)
		}
		yes := true
		asks := 0
		f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
			asks++
			return proto.Resolution{Allow: &yes}, nil
		}

		out := f.run(nodeVaultScript)
		if !out.IsError || !strings.Contains(out.Content[0].Text, "still locked on Mac B") {
			t.Fatalf("still locked = %+v, want still locked on Mac B", out)
		}
		if asks != 1 || len(f.cards) != 0 || len(f.calls) != 0 {
			t.Fatalf("asks=%d handoffs=%d calls=%d, want 1/0/0", asks, len(f.cards), len(f.calls))
		}
	})

	t.Run("node_provider_without_configured_machine_skips_wait", func(t *testing.T) {
		f, _, _, lockFile := setupCrossMachine(t, `[]`)
		if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
			t.Fatal(err)
		}
		asks := 0
		f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
			asks++
			return proto.Resolution{}, errors.New("unexpected unlock wait without configured machine")
		}

		out := f.run(nodeVaultScript)
		if !out.IsError || !strings.Contains(out.Content[0].Text, "locked") {
			t.Fatalf("unconfigured node provider = %+v, want immediate locked error", out)
		}
		if asks != 0 || len(f.calls) != 0 {
			t.Fatalf("asks=%d calls=%d, want 0/0", asks, len(f.calls))
		}
	})

	t.Run("node_provider_with_multiple_machines_skips_wait", func(t *testing.T) {
		f, _, _, lockFile := setupCrossMachine(t, `["mac","mac-b"]`)
		if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
			t.Fatal(err)
		}
		asks := 0
		f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
			asks++
			return proto.Resolution{}, errors.New("unexpected unlock wait for ambiguous multi-machine route")
		}

		out := f.run(nodeVaultScript)
		if !out.IsError || !strings.Contains(out.Content[0].Text, "locked") {
			t.Fatalf("multi-machine node provider = %+v, want immediate locked error", out)
		}
		if asks != 0 || len(f.calls) != 0 {
			t.Fatalf("asks=%d calls=%d, want 0/0", asks, len(f.calls))
		}
	})

	t.Run("node_provider_with_offline_machine_skips_wait", func(t *testing.T) {
		f, _, macB, lockFile := setupCrossMachine(t, `["mac-b"]`)
		macB.mu.Lock()
		macB.online = false
		macB.mu.Unlock()
		if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
			t.Fatal(err)
		}
		asks := 0
		f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
			asks++
			return proto.Resolution{}, errors.New("unexpected unlock wait for offline provider machine")
		}

		out := f.run(nodeVaultScript)
		if !out.IsError || !strings.Contains(out.Content[0].Text, "locked") {
			t.Fatalf("offline node provider = %+v, want immediate locked error", out)
		}
		if asks != 0 || len(f.calls) != 0 {
			t.Fatalf("asks=%d calls=%d, want 0/0", asks, len(f.calls))
		}
	})

	t.Run("hub_only_provider_on_remote_browser_without_local_machine_skips_wait", func(t *testing.T) {
		f := newFillHarness(t)
		f.h.opts.Lang = func() i18n.Lang { return i18n.En }
		setMachineConfigForTest(f.h.machineByID("mac"), "Remote Mac", "link")
		if err := os.WriteFile(f.providers+".locked", []byte("locked"), 0o600); err != nil {
			t.Fatal(err)
		}
		asks := 0
		f.h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
			asks++
			return proto.Resolution{}, errors.New("unexpected unlock wait for hub-only provider on remote machine")
		}

		out := f.run(fillTestScript)
		if !out.IsError || !strings.Contains(out.Content[0].Text, "locked") {
			t.Fatalf("hub-only remote browser = %+v, want immediate locked error", out)
		}
		if asks != 0 || len(f.calls) != 0 {
			t.Fatalf("asks=%d calls=%d, want 0/0", asks, len(f.calls))
		}
	})
}

func TestBrowserSecretUnlockStateMachineProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var waits browserSecretUnlockWaits
		base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
		ttl := 10 * time.Minute

		type modelEntry struct {
			key      secretUnlockWaitKey
			turn     string
			entry    *secretUnlockWaitEntry
			outcome  string
			resumes  int
			finished bool
		}

		keys := []secretUnlockWaitKey{
			{convMachine: "hub", session: "s1", machine: "mac1", unlockMachine: "mac1", site: "https://a.example.com", provider: "vault"},
			{convMachine: "hub", session: "s1", machine: "mac1", unlockMachine: "mac2", site: "https://a.example.com", provider: "vault"},
			{convMachine: "hub", session: "s2", machine: "mac1", unlockMachine: "mac1", site: "https://a.example.com", provider: "vault"},
			{convMachine: "hub", session: "s1", machine: "mac2", unlockMachine: "mac2", site: "https://b.example.com", provider: "vault"},
		}
		turns := []string{"", "turn-1", "turn-2"}
		nonApprovedOutcomes := []string{
			waitOutcomeDeclined, waitOutcomeExpired, waitOutcomeClosed, waitOutcomeNotOwner, waitOutcomeCancelled,
		}

		var entries []*modelEntry
		activeByKey := map[secretUnlockWaitKey]*modelEntry{}
		endedByTurn := map[secretUnlockTurnKey]string{}

		steps := rapid.IntRange(10, 60).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("op_%d", step))
			switch op {
			case 0: // begin
				k := keys[rapid.IntRange(0, len(keys)-1).Draw(rt, fmt.Sprintf("k_%d", step))]
				turn := turns[rapid.IntRange(0, len(turns)-1).Draw(rt, fmt.Sprintf("t_%d", step))]
				entry, leader, blocked := waits.begin(k, turn, fmt.Sprintf("ix_%d", step), k.site+"/signin", base, ttl)

				if turn != "" {
					if prev, ok := endedByTurn[secretUnlockTurnKey{key: k, turn: turn}]; ok {
						if leader || entry != nil || blocked != prev {
							rt.Fatalf("ended turn (%+v, %q) was not blocked: leader=%v entry=%v blocked=%q want=%q",
								k, turn, leader, entry, blocked, prev)
						}
						continue
					}
				}
				if existing, ok := activeByKey[k]; ok {
					if leader || entry != existing.entry || blocked != waitOutcomePending {
						rt.Fatalf("concurrent begin for active key did not join leader: leader=%v same=%v blocked=%q",
							leader, entry == existing.entry, blocked)
					}
				} else {
					if !leader || entry == nil || blocked != waitOutcomePending {
						rt.Fatalf("fresh begin did not become leader: leader=%v entry=%v blocked=%q", leader, entry, blocked)
					}
					me := &modelEntry{key: k, turn: turn, entry: entry}
					entries = append(entries, me)
					activeByKey[k] = me
				}

			case 1: // finish approved and claim
				if len(entries) == 0 {
					continue
				}
				me := entries[rapid.IntRange(0, len(entries)-1).Draw(rt, fmt.Sprintf("e_%d", step))]
				ok := waits.finishApprovedAndClaim(me.key, me.turn, me.entry)
				if !me.finished {
					if !ok {
						rt.Fatal("first finishApprovedAndClaim on pending entry must succeed")
					}
					me.finished = true
					me.outcome = waitOutcomeApproved
					me.resumes++
					delete(activeByKey, me.key)
					if me.turn != "" {
						endedByTurn[secretUnlockTurnKey{key: me.key, turn: me.turn}] = waitOutcomeTurnEnded
					}
				} else if ok {
					rt.Fatal("late or duplicate finishApprovedAndClaim must be a no-op")
				}

			case 2: // finish non-approved
				if len(entries) == 0 {
					continue
				}
				me := entries[rapid.IntRange(0, len(entries)-1).Draw(rt, fmt.Sprintf("e_%d", step))]
				o := nonApprovedOutcomes[rapid.IntRange(0, len(nonApprovedOutcomes)-1).Draw(rt, fmt.Sprintf("o_%d", step))]
				ok := waits.finish(me.key, me.turn, me.entry, o)
				if !me.finished {
					if !ok {
						rt.Fatal("first finish on pending entry must succeed")
					}
					me.finished = true
					me.outcome = o
					delete(activeByKey, me.key)
					if me.turn != "" {
						endedByTurn[secretUnlockTurnKey{key: me.key, turn: me.turn}] = o
					}
				} else if ok {
					rt.Fatal("late or duplicate finish must be a no-op")
				}

			case 3: // claimResume attempt (must never double-resume or resume non-approved)
				if len(entries) == 0 {
					continue
				}
				me := entries[rapid.IntRange(0, len(entries)-1).Draw(rt, fmt.Sprintf("e_%d", step))]
				claimed := me.entry.claimResume()
				if claimed {
					if me.outcome != waitOutcomeApproved || me.resumes > 0 {
						rt.Fatalf("invalid claimResume succeeded: outcome=%q priorResumes=%d", me.outcome, me.resumes)
					}
					me.resumes++
				}

			case 4: // classifyUnlockResolution owner-only invariant
				allowKind := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("allow_%d", step))
				var allow *bool
				if allowKind == 1 {
					v := true
					allow = &v
				} else if allowKind == 2 {
					v := false
					allow = &v
				}
				answeredBy := rapid.SampledFrom([]string{"", proto.AnsweredByAssistant, proto.AnsweredByDefault, proto.AnsweredByTerminal}).Draw(rt, fmt.Sprintf("by_%d", step))
				remembered := rapid.Bool().Draw(rt, fmt.Sprintf("rem_%d", step))
				late := rapid.Bool().Draw(rt, fmt.Sprintf("late_%d", step))
				dismiss := rapid.Bool().Draw(rt, fmt.Sprintf("dis_%d", step))
				cancel := rapid.Bool().Draw(rt, fmt.Sprintf("can_%d", step))
				expiredClock := rapid.Bool().Draw(rt, fmt.Sprintf("exp_%d", step))
				ctxCancelled := rapid.Bool().Draw(rt, fmt.Sprintf("ctx_%d", step))
				askFailed := rapid.Bool().Draw(rt, fmt.Sprintf("ask_%d", step))

				ix := proto.Interaction{ID: "ix_prop", CreatedAt: base, ExpiresAt: base.Add(ttl), DecisionClass: proto.DecisionInPerson}
				r := proto.Resolution{Allow: allow, AnsweredBy: answeredBy, Remembered: remembered, Late: late, Dismiss: dismiss, Cancel: cancel}
				now := base.Add(time.Minute)
				if expiredClock {
					now = base.Add(ttl)
				}
				var ctxErr, askErr error
				if ctxCancelled {
					ctxErr = context.Canceled
				}
				if askFailed {
					askErr = errors.New("ask transport closed")
				}
				got := classifyUnlockResolution(ix, r, askErr, ctxErr, nil, now)
				wantApproved := allow != nil && *allow && answeredBy == "" && !remembered && !late && !dismiss && !cancel && !expiredClock && !ctxCancelled && !askFailed
				if (got == waitOutcomeApproved) != wantApproved {
					rt.Fatalf("classifyUnlockResolution=%q, wantApproved=%v (r=%+v exp=%v ctx=%v ask=%v)",
						got, wantApproved, r, expiredClock, ctxCancelled, askFailed)
				}

			case 5: // isRecoverableLockError only accepts local lock/authorization codes, never not_signed_in or permanent codes
				rpcCode := rapid.SampledFrom([]string{
					"locked", "authorization_required", "not_signed_in", "not_found",
					"app_missing", "op_missing", "offline", "rate_limited", "refused", "failed", "unknown_code",
				}).Draw(rt, fmt.Sprintf("code_%d", step))
				timedOut := rapid.Bool().Draw(rt, fmt.Sprintf("timeout_%d", step))
				se := providerError(extension.SecretProvider{Extension: "vault", Name: "Vault"}, &rpc.Error{Code: rpcCode, Message: "detail"}, timedOut)
				_, gotRec := isRecoverableLockError(se)
				wantRec := !timedOut && (rpcCode == "locked" || rpcCode == "authorization_required")
				if gotRec != wantRec {
					rt.Fatalf("isRecoverableLockError(rpc=%q timedOut=%v -> code=%q) = %v, want %v",
						rpcCode, timedOut, se.Code, gotRec, wantRec)
				}
			}

			// Invariant check at every step: pending count matches active model map and terminal entries stay immutable.
			if waits.pendingCount() != len(activeByKey) {
				rt.Fatalf("pendingCount=%d, want %d", waits.pendingCount(), len(activeByKey))
			}
			for _, me := range entries {
				if me.finished && me.entry.resolvedOutcome() != me.outcome {
					rt.Fatalf("terminal outcome mutated: got=%q want=%q", me.entry.resolvedOutcome(), me.outcome)
				}
				if me.resumes > 1 {
					rt.Fatalf("entry resumed %d times (> 1)", me.resumes)
				}
			}
		}

		// Cleanup all remaining active waits and verify zero leaks.
		for k, me := range activeByKey {
			waits.abortIfPending(k, me.turn, me.entry, waitOutcomeCancelled)
		}
		if waits.pendingCount() != 0 {
			rt.Fatalf("pendingCount after cleanup = %d, want 0", waits.pendingCount())
		}
	})
}
