package tuisubmit

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

const recoveryCompactLine = `{"type":"user","message":{"content":"/compact"}}`

func TestCompactRetireUntracked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		j, err := OpenInputJournal(filepath.Join(t.TempDir(), "inputs.json"))
		if err != nil {
			t.Fatal(err)
		}
		defer j.Close()
		tr := NewTranslator()
		var typed []string
		var failures []error
		s := NewSubmitter(j, "", InputPane{}).Following(tr).Typing("", func(_ context.Context, text string) error {
			typed = append(typed, text)
			return nil
		}, func() string { return "" }).Telling(io.Discard, func([]devicewire.ModelInputReport) {}, func(err error, n int) {
			if n != 1 || len(tr.Undelivered(err, n)) == 0 {
				t.Errorf("missing individual failure: %v count=%d", err, n)
			}
			failures = append(failures, err)
		}).WithCompactRecovery(&submitPane{}, "pane", func(context.Context) (string, string, error) {
			return "✻ Reading…", "✻ Reading…", nil
		}, cancel)
		lines := make(chan []byte, 4)
		lines <- []byte(recoveryCompactLine)
		lines <- []byte(`{"type":"user","uuid":"x","message":{"role":"user","content":[{"type":"text","text":"ordinary"}]}}`)
		lines <- []byte(`{"type":"user","uuid":"saved","client_msg_id":"owner","sent_at":"1999-12-31T23:59:00Z","message":{"content":"tracked"}}`)
		lines <- []byte(`{"type":"user","uuid":"y","message":{"content":"another"}}`)
		close(lines)
		s.Loop(ctx, nil, lines)
		replay, out, err := j.Recover(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(typed, ",") != "/compact" || len(failures) != 3 || failures[0] != errCompactTimeout ||
			failures[1] == errCompactTimeout || failures[2] == errCompactTimeout || len(replay) != 1 ||
			!strings.Contains(string(replay[0]), `"tracked"`) || len(out) != 0 {
			t.Fatalf("typed=%v failures=%v replay=%d outcomes=%d", typed, failures, len(replay), len(out))
		}
	})
}

func TestCompactLateBoundaryBeforePaste(t *testing.T) {
	for _, stamp := range []string{"2000-01-01T00:14:59Z", "2000-01-01T00:15:00Z", ""} {
		t.Run("stamp_"+stamp, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tr := NewTranslator()
				var failures []error
				attempts := 0
				s := NewSubmitter(nil, "", InputPane{}).Following(tr).Typing("", func(_ context.Context, text string) error {
					attempts++
					if attempts == 1 {
						return nil
					}
					if events := tr.Row(boundaryRow(stamp)); len(events) != 0 {
						t.Errorf("old boundary published to node: %v", events)
					}
					return ReasonError(ReasonPaste)
				}, nil).Telling(io.Discard, nil, func(err error, n int) {
					failures = append(failures, err)
					tr.Undelivered(err, n)
				}).WithCompactRecovery(&submitPane{}, "pane", func(context.Context) (string, string, error) {
					return emptyBoxScreen, emptyBoxScreen, nil
				}, func() { t.Fatal("idle pane retired") })
				for i := 1; i <= 2; i++ {
					if err := s.Submit(t.Context(), []byte(recoveryCompactLine), i, false); err != nil {
						t.Fatal(err)
					}
				}
				if attempts != 2 || len(failures) != 2 || failures[0] != errCompactTimeout || failures[1].Error() != ReasonError(ReasonPaste).Error() {
					t.Fatalf("attempts=%d failures=%v", attempts, failures)
				}
			})
		})
	}
}

func boundaryRow(stamp string) []byte {
	return []byte(fmt.Sprintf(`{"type":"system","subtype":"compact_boundary","timestamp":%q}`, stamp))
}

func TestCompactBoundaryAtEnter(t *testing.T) {
	for _, precision := range []string{"millisecond", "missing", "exact"} {
		t.Run(precision, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				<-time.After(450 * time.Microsecond)
				tr := NewTranslator()
				p := new(submitPane)
				s := NewSubmitter(nil, "", InputPane{}).Following(tr).Typing("", func(ctx context.Context, text string) error {
					return Submit(ctx, p, "pane", text, WithClaudeScreen(func(context.Context) (string, string, error) {
						if p.pastes == 0 {
							return emptyBoxScreen, emptyBoxScreen, nil
						}
						if p.enters == 0 {
							return typedCompactScreen, typedCompactScreen, nil
						}
						return emptyBoxScreen, emptyBoxScreen, nil
					}), WithOwn(func(box string) bool { return strings.Contains(box, text) }))
				}, nil)
				done := make(chan error, 1)
				go func() { done <- s.Submit(t.Context(), []byte(recoveryCompactLine), 1, false) }()
				synctest.Wait()
				if p.enters != 1 {
					t.Fatal("command did not reach Enter")
				}
				if events := tr.Row(boundaryRow(time.Now().Add(-time.Millisecond).Format(time.RFC3339Nano))); len(events) != 0 {
					t.Errorf("accepted stale boundary: %v", events)
				}
				stamp := time.Now().Format(time.RFC3339Nano)
				if precision == "missing" {
					stamp = ""
				} else if precision == "millisecond" {
					stamp = time.Now().Truncate(time.Millisecond).Format(time.RFC3339Nano)
				}
				if len(tr.Row(boundaryRow(stamp))) != 1 {
					t.Error("lost current boundary")
				}
				start := time.Now()
				if err := <-done; err != nil || time.Since(start) > time.Minute {
					t.Fatalf("fast completion lost: %v after %v", err, time.Since(start))
				}
			})
		})
	}
}

func TestCompactStuckDraftIsNotResubmitted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := NewTranslator()
		p := new(submitPane)
		var failures []string
		var typed []string
		read := func(context.Context) (string, string, error) {
			box := emptyBoxScreen
			switch {
			case p.pastes == 1 && p.enters < 5:
				box = typedCompactScreen
			case p.pastes == 2 && p.enters == 5:
				box = "────────────\n❯ ordinary\n────────────\n"
			}
			if p.enters >= 5 {
				box = "✻ Compacting conversation…\n" + box
			}
			return box, box, nil
		}
		s := NewSubmitter(nil, "", InputPane{}).Following(tr).Typing("", func(ctx context.Context, text string) error {
			typed = append(typed, text)
			return Submit(ctx, p, "pane", text, WithClaudeScreen(read),
				WithAnchor(func() (string, int64) { return "absent.jsonl", 0 }),
				WithOwn(func(box string) bool { return strings.Contains(box, text) }))
		}, nil).Telling(io.Discard, nil, func(err error, n int) {
			failures = append(failures, err.Error())
			tr.Undelivered(err, n)
		})
		lines := make(chan []byte, 2)
		lines <- []byte(`{"type":"user","message":{"content":"/compact focus on auth tests"}}`)
		lines <- []byte(`{"type":"user","message":{"content":"ordinary"}}`)
		close(lines)
		s.Loop(t.Context(), nil, lines)
		if p.enters != 4 || p.pastes != 1 || len(failures) != 2 {
			t.Fatalf("typed=%v enters=%d failures=%v", typed, p.enters, failures)
		}
	})
}

func TestCompactRetireProducerTail(t *testing.T) {
	tr := NewTranslator()
	reports := 0
	s := NewSubmitter(nil, "", InputPane{}).Following(tr).Telling(io.Discard, nil, func(err error, count int) {
		for _, event := range tr.Undelivered(err, count) {
			if event["type"] == "result" && event["is_error"] == true {
				reports++
			}
		}
	})
	retired := false
	s.WithCompactRecovery(new(submitPane), "pane", func(context.Context) (string, string, error) {
		return "✻ Reading…", "✻ Reading…", nil
	}, func() { retired = true })
	s.expire(t.Context())
	// The watcher sees a late user row before the producer stops. There
	// will be no later idle event to flush a buffered delivery failure.
	tr.Row([]byte(`{"type":"user","message":{"content":"late"}}`))
	tail := make(chan []byte, 2)
	tail <- []byte(`{"type":"user","message":{"content":"first"}}`)
	tail <- []byte(`{"type":"user","message":{"content":"second"}}`)
	s.KeepPending(tail)
	s.KeepPending(tail)
	if !retired || reports != 2 {
		t.Fatalf("retired=%v individual terminal reports=%d", retired, reports)
	}
}

func TestCompactFailureProtectsReplacementDraft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := new(submitPane)
		replaced := false
		var released time.Time
		read := func(context.Context) (string, string, error) {
			switch {
			case !replaced && p.pastes == 1:
				return typedCompactScreen, typedCompactScreen, nil
			case replaced && time.Now().Before(released):
				return "", "────────────\n❯ user draft\n────────────\n", nil
			case p.pastes == 2 && p.enters == 4:
				return "", "────────────\n❯ ordinary\n────────────\n", nil
			default:
				return emptyBoxScreen, emptyBoxScreen, nil
			}
		}
		s := NewSubmitter(nil, "", InputPane{}).Following(NewTranslator()).Typing("", func(ctx context.Context, text string) error {
			return Submit(ctx, p, "pane", text, WithClaudeScreen(read),
				WithOwn(func(box string) bool { return strings.Contains(box, text) }))
		}, nil).Telling(io.Discard, nil, func(error, int) {
			replaced = true
			released = time.Now().Add(5 * time.Second)
		})
		if err := s.Submit(t.Context(), []byte(recoveryCompactLine), 1, false); err != nil {
			t.Fatal(err)
		}
		err := s.Submit(t.Context(), []byte(`{"type":"user","message":{"content":"ordinary"}}`), 2, false)
		if err != nil || !replaced || p.enters != 5 || p.pastes != 2 || time.Now().Before(released) {
			t.Fatalf("err=%v keys=%d pastes=%d", err, p.enters, p.pastes)
		}
	})
}
