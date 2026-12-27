//go:build !node_shard || node_codex

package node

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const codexHooksReviewFooterOnly = "  enter confirm · esc skip\n"

// A prepared Codex start that pauses on "Hooks need review" fails promptly
// without waiting for the composer timeout, pressing any key, or sending its
// queued first message. Even when recent-unwrapped only captures the footer,
// the visible screen and actionable refusal reason are preserved.
func TestCodexPreparedStartHooksReviewFailsPromptly(t *testing.T) {
	for _, tc := range []struct {
		name               string
		footerOnlyUnwrap   bool
		cleanupUnavailable bool
	}{
		{name: "full hooks review frame"},
		{name: "tall pane with footer-only recent-unwrapped", footerOnlyUnwrap: true},
		{name: "cleanup failure keeps actionable reason", cleanupUnavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withCodexWaits(t)
			n, f, cwd, rf, _ := codexStartSettingsFixture(t)
			oldWait := codexStartWait
			codexStartWait = time.Minute
			t.Cleanup(func() { codexStartWait = oldWait })

			if tc.footerOnlyUnwrap {
				f.handle("pane.read", func(p map[string]any) any {
					if str(p["pane_id"]) == "w1:p2" && str(p["source"]) == "recent-unwrapped" {
						return map[string]any{"read": map[string]any{"text": codexHooksReviewFooterOnly}}
					}
					f.mu.Lock()
					text := f.screen[str(p["pane_id"])]
					f.mu.Unlock()
					return map[string]any{"read": map[string]any{"text": text}}
				})
			}
			f.after(func(c herdrCall) {
				if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
					f.setScreen("w1:p2", codexHooksReviewScreen)
				}
			})
			if tc.cleanupUnavailable {
				f.reply("tab.close", herdrFail{Code: "unavailable", Message: "terminal unavailable"})
			}

			began := time.Now()
			_, err := n.startCodex(i18n.With(t.Context(), i18n.En), n.defaultHost().(host.Launcher), cwd, "codex", []string{"codex"}, modelExecution{Model: "example", Effort: "low"}, "Review the change.", "w1", "", "")
			if took := time.Since(began); took > 15*time.Second {
				t.Fatalf("took %s: waited out composer timeout on Hooks need review", took)
			}
			code, data := refusalOf(t, err)
			if code != proto.CodeAgentStartStalled {
				t.Fatalf("code = %q, want %q: %v", code, proto.CodeAgentStartStalled, err)
			}
			if strings.Contains(err.Error(), "codex box late") {
				t.Fatalf("reported raw codex box late instead of actionable hooks review reason: %v", err)
			}
			if !strings.Contains(err.Error(), "Hooks need review") || !strings.Contains(err.Error(), "Review hooks") {
				t.Fatalf("missing hooks review reason or screen details: %v", err)
			}
			if keys := f.trace("pane.send_keys"); len(keys) != 0 {
				t.Fatalf("sent keys to hooks review dialog: %v", keys)
			}
			if turns := rf.sent("turn/start"); len(turns) != 0 {
				t.Fatalf("sent queued first message while blocked on hooks review: %v", turns)
			}
			if tc.cleanupUnavailable {
				if !strings.Contains(err.Error(), "terminal unavailable") {
					t.Fatalf("cleanup failure detail lost: %v", err)
				}
				if len(n.codexAbandoned) != 1 {
					t.Fatalf("pending cleanups = %d, want 1", len(n.codexAbandoned))
				}
				return
			}
			if data["delivered"] != "none" || data["reason"] != codexHooksReviewReason {
				t.Fatalf("refusal data = %v, want delivered=none reason=%s", data, codexHooksReviewReason)
			}
			if closed := f.trace("tab.close", "pane.close"); len(closed) == 0 {
				t.Fatal("left the failed start's tab open")
			}
			if len(n.codexAbandoned) != 0 {
				t.Fatalf("closed tab remains pending: %d", len(n.codexAbandoned))
			}
			if unsub := rf.sent("thread/unsubscribe"); len(unsub) == 0 {
				t.Fatal("prepared thread was not discarded after hooks review failure")
			}
		})
	}
}

// A generic footer alone ("enter confirm · esc skip") must not be treated as a
// hooks review on prepared starts: ordinary startup still succeeds once the
// composer appears, and a persistent footer-only stall does not claim hooks review.
func TestCodexPreparedStartFooterOnlyNegativeControl(t *testing.T) {
	t.Run("recovers when composer arrives", func(t *testing.T) {
		withCodexWaits(t)
		n, f, cwd, rf, _ := codexStartSettingsFixture(t)
		oldWait := codexStartWait
		codexStartWait = 5 * time.Second
		t.Cleanup(func() { codexStartWait = oldWait })

		var visibleReads atomic.Int32
		f.after(func(c herdrCall) {
			switch c.Method {
			case "pane.send_input":
				if strings.Contains(str(c.Params["text"]), "codex-start") {
					f.setScreen("w1:p2", codexHooksReviewFooterOnly)
				}
			case "pane.read":
				if str(c.Params["pane_id"]) == "w1:p2" && str(c.Params["source"]) == "visible" {
					if visibleReads.Add(1) >= 3 {
						f.setScreen("w1:p2", cxReady)
					}
				}
			}
		})

		s, err := n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", []string{"codex"}, modelExecution{Model: "example", Effort: "low"}, "Review the change.", "w1", "", "")
		if err != nil || s == nil || s.SessionID != remoteRaw {
			t.Fatalf("ordinary start after footer-only frame failed: session=%+v err=%v", s, err)
		}
		if visibleReads.Load() < 3 {
			t.Fatalf("visible reads = %d, expected negative control to be polled before composer", visibleReads.Load())
		}
		if keys := f.trace("pane.send_keys"); len(keys) != 0 {
			t.Fatalf("sent keys on footer-only control: %v", keys)
		}
		if turns := rf.sent("turn/start"); len(turns) != 1 {
			t.Fatalf("turn/start count = %d, want 1", len(turns))
		}
	})

	t.Run("timeout on footer only does not report hooks review", func(t *testing.T) {
		withCodexWaits(t)
		n, f, cwd, rf, _ := codexStartSettingsFixture(t)
		oldWait := codexStartWait
		codexStartWait = 120 * time.Millisecond
		t.Cleanup(func() { codexStartWait = oldWait })

		f.after(func(c herdrCall) {
			if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
				f.setScreen("w1:p2", codexHooksReviewFooterOnly)
			}
		})

		_, err := n.startCodex(i18n.With(t.Context(), i18n.En), n.defaultHost().(host.Launcher), cwd, "codex", []string{"codex"}, modelExecution{Model: "example", Effort: "low"}, "Review the change.", "w1", "", "")
		if err == nil {
			t.Fatal("expected timeout error on persistent footer-only screen")
		}
		if isCodexHooksReviewRefusal(err) || strings.Contains(err.Error(), "Hooks need review") {
			t.Fatalf("treated footer-only screen as hooks review: %v", err)
		}
		if keys := f.trace("pane.send_keys"); len(keys) != 0 {
			t.Fatalf("sent keys on footer-only control: %v", keys)
		}
		if turns := rf.sent("turn/start"); len(turns) != 0 {
			t.Fatalf("sent queued prompt on timed-out start: %v", turns)
		}
		if closed := f.trace("tab.close", "pane.close"); len(closed) == 0 {
			t.Fatal("failed start did not close tab")
		}
	})
}

// Unprepared Codex starts (with or without a first message) also fail promptly
// on "Hooks need review" without pressing any keys, and clean up the new tab.
func TestCodexUnpreparedStartHooksReviewFailsPromptly(t *testing.T) {
	for name, prompt := range map[string]string{
		"with a message":    "do the task",
		"without a message": "",
	} {
		t.Run(name, func(t *testing.T) {
			withCodexWaits(t)
			n, f := stalledCodexNode(t)
			codexStartWait = time.Minute
			tallPane(f, 51)
			f.setScreen("w1:p2", codexHooksReviewScreen)

			began := time.Now()
			_, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "codex", "prompt": prompt})
			if took := time.Since(began); took > 15*time.Second {
				t.Fatalf("took %s: waited out startup timeout on Hooks need review", took)
			}
			code, data := refusalOf(t, err)
			if code != proto.CodeAgentStartStalled || data["delivered"] != "none" || data["reason"] != codexHooksReviewReason {
				t.Fatalf("refusal = (%q, %v): %v", code, data, err)
			}
			if !strings.Contains(err.Error(), "Hooks need review") || !strings.Contains(err.Error(), "Review hooks") {
				t.Fatalf("missing hooks review explanation or screen: %v", err)
			}
			if keys := f.trace("pane.send_keys"); len(keys) != 0 {
				t.Fatalf("answered hooks review dialog: %v", keys)
			}
			if closed := f.trace("tab.close", "pane.close"); len(closed) == 0 {
				t.Fatal("left the failed start's tab open")
			}
			if len(n.codexAbandoned) != 0 {
				t.Fatalf("closed tab remains pending: %d", len(n.codexAbandoned))
			}
		})
	}
}

func TestCodexUnpreparedStartHooksReviewCleanupFailure(t *testing.T) {
	withCodexWaits(t)
	n, f := stalledCodexNode(t)
	codexStartWait = time.Minute
	f.setScreen("w1:p2", codexHooksReviewScreen)
	f.reply("tab.close", herdrFail{Code: "unavailable", Message: "terminal unavailable"})

	_, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "codex", "prompt": "do the task"})
	if code, _ := refusalOf(t, err); code != proto.CodeAgentStartStalled ||
		!strings.Contains(err.Error(), "Hooks need review") ||
		!strings.Contains(err.Error(), "terminal unavailable") {
		t.Fatalf("refusal %q: %v", code, err)
	}
	if keys := f.trace("pane.send_keys"); len(keys) != 0 {
		t.Fatalf("sent keys on hooks review dialog: %v", keys)
	}
	if len(n.codexAbandoned) != 1 {
		t.Fatalf("pending cleanups = %d, want 1", len(n.codexAbandoned))
	}
}

func TestCodexUnpreparedStartFooterOnlyNegativeControl(t *testing.T) {
	t.Run("ordinary start succeeds when rollout arrives", func(t *testing.T) {
		withCodexWaits(t)
		withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
		n, f, _, _ := codexStartHerdr(t, 120*time.Millisecond)
		oldWait := codexStartWait
		codexStartWait = 5 * time.Second
		t.Cleanup(func() { codexStartWait = oldWait })

		f.setScreen("w1:p2", codexHooksReviewFooterOnly)
		res, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "codex", "prompt": "hello"})
		if err != nil {
			t.Fatalf("ordinary start failed on footer-only control: %v", err)
		}
		if s := decodeSessions(t, []any{res["session"]})[0]; s.SessionID != startThread {
			t.Fatalf("session = %+v, want %s", s, startThread)
		}
		if keys := f.trace("pane.send_keys"); len(keys) != 0 {
			t.Fatalf("sent keys on footer-only control: %v", keys)
		}
	})

	t.Run("timeout on footer only does not report hooks review", func(t *testing.T) {
		withCodexWaits(t)
		n, f := stalledCodexNode(t)
		codexStartWait = 120 * time.Millisecond
		f.setScreen("w1:p2", codexHooksReviewFooterOnly)

		_, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "codex", "prompt": "do the task"})
		if code, _ := refusalOf(t, err); code != proto.CodeAgentStartStalled {
			t.Fatalf("code = %q, want %q: %v", code, proto.CodeAgentStartStalled, err)
		}
		if isCodexHooksReviewRefusal(err) || strings.Contains(err.Error(), "Hooks need review") {
			t.Fatalf("treated footer-only control as hooks review: %v", err)
		}
		if keys := f.trace("pane.send_keys"); len(keys) != 0 {
			t.Fatalf("sent keys on footer-only control: %v", keys)
		}
		if closed := f.trace("tab.close", "pane.close"); len(closed) == 0 {
			t.Fatal("failed start did not close tab")
		}
	})
}

func TestCodexHooksReviewLocalization(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		got := i18n.T(lang, "node-codex-start.hooks_review")
		if strings.TrimSpace(got) == "" || !strings.Contains(got, "Hooks need review") {
			t.Errorf("locale %s hooks_review = %q, want non-empty message mentioning Hooks need review", lang, got)
		}
	}
}
