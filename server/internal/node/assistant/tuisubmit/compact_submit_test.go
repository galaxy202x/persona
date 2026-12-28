package tuisubmit

import (
	"context"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// withConfig overrides the timing config for the Submit-level wiring tests.
func withConfig(c config) Option {
	return func(o *options) { o.cfg = &c }
}

// submitPane is the minimal Pane the Submit entry point drives.
type submitPane struct {
	pastes int
	enters int
}

func (p *submitPane) SendText(context.Context, string, string) error {
	p.pastes++
	return nil
}

func (p *submitPane) Keys(context.Context, string, ...string) error {
	p.enters++
	return nil
}

// typedCompactScreen is the freshly pasted /compact draft; emptyScreen is the
// box after Enter accepted the command. Both are plain screens without colors,
// which screen.ClaudeInput still classifies as a draft / empty box.
const typedCompactScreen = "────────────\n❯ /compact focus on auth tests\n────────────\n"
const emptyBoxScreen = "────────────\n❯\n────────────\n"

// TestSubmitCompactAcceptsEmptyBoxWithoutTranscript proves the production
// wiring detects /compact from the pasted text and accepts the emptied box
// even though the anchored transcript is known but never contains the row.
func TestSubmitCompactAcceptsEmptyBoxWithoutTranscript(t *testing.T) {
	pane := &submitPane{}
	reads := 0
	read := func(context.Context) (string, string, error) {
		reads++
		if reads == 1 {
			return typedCompactScreen, typedCompactScreen, nil
		}
		return emptyBoxScreen, emptyBoxScreen, nil
	}
	cfg := fastConfig()
	err := Submit(context.Background(), pane, "pane-0", "/compact focus on auth tests",
		WithStrict(true),
		WithRead(read),
		WithAnchor(func() (string, int64) { return "/nonexistent/compact-submit.jsonl", 0 }),
		WithOwn(func(box string) bool { return strings.Contains(box, "/compact") }),
		withConfig(cfg),
	)
	if err != nil {
		t.Fatalf("/compact must be confirmed by the empty box, got %v", err)
	}
	if pane.pastes != 1 || pane.enters != 1 {
		t.Fatalf("want one paste and one Enter, got paste=%d enter=%d", pane.pastes, pane.enters)
	}
}

// TestSubmitOrdinaryPromptStillRequiresTranscriptRow is the wiring-level
// counterpart: the same empty box and missing transcript row must fail for an
// ordinary prompt, so the compact classification is text-specific.
func TestSubmitOrdinaryPromptStillRequiresTranscriptRow(t *testing.T) {
	pane := &submitPane{}
	reads := 0
	read := func(context.Context) (string, string, error) {
		reads++
		if reads == 1 {
			return "────────────\n❯ fix the flaky test\n────────────\n",
				"────────────\n❯ fix the flaky test\n────────────\n", nil
		}
		return emptyBoxScreen, emptyBoxScreen, nil
	}
	cfg := fastConfig()
	cfg.transcriptGrace = 5 * time.Millisecond
	err := Submit(context.Background(), pane, "pane-0", "fix the flaky test",
		WithStrict(true),
		WithRead(read),
		WithAnchor(func() (string, int64) { return "/nonexistent/ordinary-submit.jsonl", 0 }),
		WithOwn(func(box string) bool { return strings.Contains(box, "flaky") }),
		withConfig(cfg),
	)
	if err == nil {
		t.Fatal("ordinary prompt without a transcript row must still fail confirmation")
	}
	if pane.enters != 1 {
		t.Fatalf("ordinary mismatch must not re-Enter, got %d", pane.enters)
	}
}

func TestTUICompactTimeoutRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, first string
		keys        int
		retire      bool
	}{
		{"stuck", "✻ Compacting conversation…", 1, false},
		{"other_work", "✻ Reading…", 0, true},
		{"draft", typedCompactScreen, 0, true},
		{"unreadable", "", 0, true},
		{"idle", emptyBoxScreen, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pane := &submitPane{}
			retired := false
			s := new(Submitter).WithCompactRecovery(pane, "pane", func(context.Context) (string, string, error) {
				if pane.enters != 0 {
					return emptyBoxScreen, emptyBoxScreen, nil
				}
				return tc.first, tc.first, nil
			}, func() { retired = true })
			s.expire(t.Context())
			if retired != tc.retire || pane.enters != tc.keys {
				t.Fatalf("retired=%v keys=%d", retired, pane.enters)
			}
		})
	}
}

func TestCompactOtherDraftWaitsForBoundary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := NewTranslator()
		pane := &submitPane{}
		read := func(context.Context) (string, string, error) {
			box := emptyBoxScreen
			if pane.pastes > 0 {
				box = typedCompactScreen
			}
			if pane.enters > 0 {
				box = "────────────\n❯ another draft\n────────────\n"
			}
			return box, box, nil
		}
		s := NewSubmitter(nil, "", InputPane{}).Following(tr).Typing("", func(ctx context.Context, text string) error {
			return Submit(ctx, pane, "pane", text, WithClaudeScreen(read),
				WithOwn(func(box string) bool { return strings.Contains(box, "/compact") }),
				WithAnchor(func() (string, int64) { return "absent.jsonl", 0 }))
		}, nil)
		done := make(chan error, 1)
		go func() {
			done <- s.Submit(t.Context(), []byte(`{"type":"user","message":{"content":"/compact focus on auth tests"}}`), 1, false)
		}()
		<-time.After(13 * time.Minute)
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("settled before command evidence: %v", err)
		default:
		}
		tr.Row([]byte(`{"type":"system","subtype":"compact_boundary"}`))
		if err := <-done; err != nil || pane.pastes != 1 || pane.enters != 1 {
			t.Fatalf("submit=%v, pastes=%d enters=%d", err, pane.pastes, pane.enters)
		}
	})
}

func TestOrdinaryMismatchAfterSlowCompact(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := NewTranslator()
		lines := make(chan []byte, 2)
		lines <- []byte(`{"type":"user","message":{"content":"/compact"}}`)
		lines <- []byte(`{"type":"user","message":{"content":"ordinary"}}`)
		close(lines)
		var typed []string
		var failures []error
		pane := new(submitPane)
		s := NewSubmitter(nil, "", InputPane{}).Following(tr).Typing("", func(ctx context.Context, text string) error {
			typed = append(typed, text)
			if text == "/compact" {
				return ReasonError(ReasonMismatch)
			}
			return Submit(ctx, pane, "pane", text, WithAnchor(func() (string, int64) { return "missing.jsonl", 0 }),
				WithOwn(func(box string) bool { return strings.Contains(box, text) }),
				WithRead(func(context.Context) (string, string, error) {
					if pane.enters == 0 {
						return "", "────────────\n❯ ordinary\n────────────\n", nil
					}
					return "", emptyBoxScreen, nil
				}))
		}, nil).Telling(io.Discard, nil, func(err error, count int) {
			for range count {
				failures = append(failures, err)
			}
		})
		done := make(chan struct{})
		go func() { defer close(done); s.Loop(t.Context(), nil, lines) }()
		<-time.After(2 * time.Minute)
		synctest.Wait()
		tr.Row([]byte(`{"type":"system","subtype":"compact_boundary"}`))
		<-done
		if strings.Join(typed, ",") != "/compact,ordinary" || pane.pastes != 1 || pane.enters != 1 || len(failures) != 1 || failures[0] != errMismatch {
			t.Fatalf("typed=%v pastes=%d enters=%d failures=%v", typed, pane.pastes, pane.enters, failures)
		}
	})
}
