//go:build unix

package tuisubmit_test

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit/tuisubmittest"
)

const firstTextRow = `{"type":"assistant","message":{"content":[{"type":"text","text":"A"}]}}`

func outputSubmitter(j *tuisubmit.InputJournal, tr *tuisubmit.Translator, typeText func(context.Context, string) error) *tuisubmit.Submitter {
	return tuisubmit.NewSubmitter(j, "", tuisubmit.InputPane{}).Typing("", typeText, func() string { return "" }).Following(tr)
}

func outputJournal(t *testing.T) *tuisubmit.InputJournal {
	t.Helper()
	j, err := tuisubmit.OpenInputJournal(filepath.Join(t.TempDir(), "inputs.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	return j
}

func TestTUIFirstOutput(t *testing.T) {
	for name, row := range map[string]string{
		"text":          firstTextRow,
		"tool":          `{"type":"assistant","message":{"content":[{"type":"tool_use"}]}}`,
		"end":           `{"type":"system","subtype":"turn_duration"}`,
		"timeout":       "",
		"long_thinking": firstTextRow,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tr := tuisubmit.NewTranslator()
				var mu sync.Mutex
				var typed []string
				typeText := func(_ context.Context, text string) error {
					mu.Lock()
					typed = append(typed, text)
					mu.Unlock()
					return nil
				}
				s := outputSubmitter(outputJournal(t), tr, typeText)
				submit := func(i int) error {
					return s.Submit(t.Context(), tuisubmittest.Line(fmt.Sprint(i)), i, false)
				}
				if err := submit(1); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- submit(2) }()
				synctest.Wait()
				// Output still belonging to the previous turn cannot release this pair.
				tr.Row([]byte(firstTextRow))
				mu.Lock()
				firstTyped := typed[0]
				mu.Unlock()
				tr.Row([]byte(fmt.Sprintf(`{"type":"user","uuid":"read","message":{"content":%q}}`, firstTyped)))
				tr.Row([]byte(`{"type":"assistant","isSidechain":true,"message":{"content":"other"}}`))
				tr.Row([]byte(`{"type":"assistant","message":{"model":"<synthetic>","content":"No response requested."}}`))
				synctest.Wait()
				mu.Lock()
				nTyped := len(typed)
				mu.Unlock()
				if nTyped != 1 {
					t.Fatalf("Claude can combine both inputs before the first output, leaving input 1 without a reply: %v", typed)
				}
				if name == "long_thinking" {
					tr.Row([]byte(`{"type":"assistant","message":{"content":[{"type":"thinking"}]}}`))
					select {
					case <-done:
						t.Fatal("thinking alone released the next paste")
					case <-time.After(24 * time.Second):
					}
				}
				if row == "" {
					start := time.Now()
					if err := <-done; err != nil || time.Since(start) != 30*time.Second || len(typed) != 2 || !strings.HasPrefix(typed[1], "2\n") {
						t.Fatalf("timeout after %v: typed %v, error %v", time.Since(start), typed, err)
					}
					return
				}
				tr.Row([]byte(row))
				synctest.Wait()
				select {
				case err := <-done:
					if err != nil || len(typed) != 2 || !strings.HasPrefix(typed[0], "1\n") || !strings.HasPrefix(typed[1], "2\n") {
						t.Fatalf("typed %v, error %v", typed, err)
					}
				default:
					t.Fatal("still waiting")
				}
			})
		})
	}
}

func TestTUIFirstOutputLifecycle(t *testing.T) {
	for _, action := range []string{"stop", "stop_exit", "restart", "delete", "output", "queued"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "inputs.json")
				j, err := tuisubmit.OpenInputJournal(path)
				if err != nil {
					t.Fatal(err)
				}
				defer j.Close()
				tr := tuisubmit.NewTranslator()
				var typed []string
				typeText := func(_ context.Context, text string) error {
					typed = append(typed, strings.SplitN(text, "\n", 2)[0])
					row := []byte(fmt.Sprintf(`{"type":"user","uuid":"read","message":{"content":%q}}`, text))
					if action == "queued" && len(typed) == 1 {
						tr.Row([]byte(`{"type":"queue-operation","operation":"enqueue"}`))
						tr.Row([]byte(firstTextRow))
						row = []byte(fmt.Sprintf(`{"type":"attachment","uuid":"read","attachment":{"type":"queued_command","commandMode":"prompt","prompt":%q}}`, text))
					}
					j.Observe(row)
					tr.Row(row)
					return nil
				}
				s := outputSubmitter(j, tr, typeText)
				if err := s.Submit(t.Context(), tuisubmittest.Line("one"), 1, false); err != nil {
					t.Fatal(err)
				}
				second := tuisubmittest.Line("two")
				if err := tuisubmit.AcceptInput(path, second); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- s.Submit(ctx, second, 2, true) }()
				synctest.Wait()
				if len(typed) != 1 {
					t.Fatalf("staged before %s: %v", action, typed)
				}
				switch action {
				case "stop", "stop_exit":
					if err := tuisubmit.StopInputs(path, time.Now()); err != nil {
						t.Fatal(err)
					}
					if action == "stop_exit" {
						cancel()
					}
				case "restart":
					cancel()
				case "delete":
					tuisubmit.ReleaseInput(path, second)
				}
				if action != "restart" && action != "stop_exit" {
					tr.Row([]byte(firstTextRow))
				}
				synctest.Wait()
				select {
				case err := <-done:
					var want error
					if action == "stop" {
						want = tuisubmit.ErrInputStopped
					}
					if action == "restart" || action == "stop_exit" {
						want = context.Canceled
					}
					if err != want {
						t.Fatalf("got %v, want %v", err, want)
					}
				default:
					t.Fatal("still waiting")
				}
				if action == "stop_exit" {
					replay, _, err := j.Recover(t.Context())
					if err != nil || len(replay) != 0 {
						t.Fatalf("replayed after stop: %d, error %v", len(replay), err)
					}
				}
				if action == "restart" {
					replay, _, err := j.Recover(t.Context())
					if err != nil || len(replay) != 1 {
						t.Fatalf("replay count %d, error %v", len(replay), err)
					}
					tr = tuisubmit.NewTranslator()
					next := outputSubmitter(j, tr, typeText)
					if err := next.Submit(t.Context(), replay[0], 1, true); err != nil {
						t.Fatal(err)
					}
					tr.Row([]byte(firstTextRow))
					if err := next.Submit(t.Context(), replay[0], 2, true); err != nil {
						t.Fatal(err)
					}
				}
				want := "one"
				if action == "restart" || action == "output" || action == "queued" {
					want = "one,two"
				}
				if strings.Join(typed, ",") != want {
					t.Fatalf("typed %v, want %s", typed, want)
				}
			})
		})
	}
}

// Model the observed Claude behavior: until output starts, a new paste
// replaces the pending request and only the last input gets a reply.
// A settled input with no reply is the web client's emptyResponse case.
func TestTUIBusyPairReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := tuisubmit.NewTranslator()
		var pending string
		replies := map[string]int{}
		typeText := func(_ context.Context, text string) error {
			pending, _, _ = strings.Cut(text, "\n")
			tr.Row([]byte(fmt.Sprintf(`{"type":"user","uuid":"read","message":{"content":%q}}`, text)))
			return nil
		}
		answer := func() {
			if pending != "" {
				replies[pending]++
				pending = ""
				tr.Row([]byte(firstTextRow))
			}
		}
		tr.Row([]byte(firstTextRow)) // busy with earlier work
		s := outputSubmitter(outputJournal(t), tr, typeText)
		done := make(chan error, 1)
		go func() {
			for i := 1; i <= 2; i++ {
				if err := s.Submit(t.Context(), tuisubmittest.Line(fmt.Sprint(i)), i, false); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
		synctest.Wait()
		answer()
		synctest.Wait()
		answer()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if replies["1"] != 1 || replies["2"] != 1 {
			t.Fatalf("combined requests left an empty response: reply counts %v", replies)
		}
	})
}

func TestTUIFirstOutputWriteFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		s := outputSubmitter(outputJournal(t), tuisubmit.NewTranslator(), func(context.Context, string) error {
			calls++
			if calls == 1 {
				return context.DeadlineExceeded
			}
			return nil
		})
		if err := s.Submit(t.Context(), tuisubmittest.Line("one"), 1, false); err != context.DeadlineExceeded {
			t.Fatal(err)
		}
		start := time.Now()
		if err := s.Submit(t.Context(), tuisubmittest.Line("two"), 2, false); err != nil {
			t.Fatal(err)
		}
		if calls != 2 || time.Since(start) != 0 {
			t.Fatalf("after a failed write: %d calls, waited %v", calls, time.Since(start))
		}
	})
}

func TestTUIUntrackedInputDoesNotWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := tuisubmit.NewTranslator()
		var typed []string
		s := outputSubmitter(outputJournal(t), tr, func(_ context.Context, text string) error {
			typed = append(typed, strings.SplitN(text, "\n", 2)[0])
			return nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		lines := make(chan []byte, 2)
		lines <- tuisubmittest.Line("one")
		lines <- []byte(`{"type":"user","message":{"content":"/compact"}}`)
		done := make(chan struct{})
		go func() { defer close(done); s.Loop(ctx, nil, lines) }()
		synctest.Wait()
		cancel()
		<-done
		if strings.Join(typed, ",") != "one,/compact" {
			t.Fatalf("typed before exit: %v", typed)
		}
	})
}

func TestTUILocalCommandsDoNotDelayQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := outputSubmitter(outputJournal(t), tuisubmit.NewTranslator(), func(context.Context, string) error { return nil })
		start := time.Now()
		for i := 1; i <= 3; i++ {
			if err := s.Submit(t.Context(), []byte(`{"type":"user","message":{"content":"/rename notes"}}`), i, false); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Submit(t.Context(), tuisubmittest.Line("next"), 4, false); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("local commands delayed question by %v", elapsed)
		}
	})
}

func TestTUIOutputEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, row string
		want      time.Duration
	}{
		{"missing", "", 3 * time.Second},
		{"api", `{"type":"assistant","isApiErrorMessage":true,"message":{"content":"API Error"}}`, 0},
		{"synthetic_error", `{"type":"assistant","isApiErrorMessage":true,"message":{"model":"<synthetic>","content":"API Error"}}`, 0},
		{"old_text", `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","message":{"content":"old"}}`, 30 * time.Second},
		{"old_end", `{"type":"system","timestamp":"2026-01-01T00:00:01Z","subtype":"turn_duration"}`, 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tr := tuisubmit.NewTranslator()
				s := outputSubmitter(outputJournal(t), tr, func(_ context.Context, text string) error {
					if tc.row != "" && strings.HasPrefix(text, "one\n") {
						tr.Row([]byte(fmt.Sprintf(`{"type":"user","timestamp":"2026-01-01T00:00:02Z","uuid":"read","message":{"content":%q}}`, text)))
						tr.Row([]byte(tc.row))
					}
					return nil
				})
				if err := s.Submit(t.Context(), tuisubmittest.Line("one"), 1, false); err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				if err := s.Submit(t.Context(), tuisubmittest.Line("two"), 2, false); err != nil {
					t.Fatal(err)
				}
				if elapsed := time.Since(start); elapsed != tc.want {
					t.Fatalf("second paste at %v, want %v", elapsed, tc.want)
				}
			})
		})
	}
}

func TestTUIUntrackedBehindWaitingOwned(t *testing.T) {
	for _, tc := range []struct {
		name   string
		replay [][]byte
		inputs [][]byte
		want   string
	}{
		{
			name: "direct",
			inputs: [][]byte{
				tuisubmittest.Line("one"),
				tuisubmittest.Line("two"),
				[]byte(`{"type":"user","message":{"content":"/compact"}}`),
			},
			want: "one,two,/compact",
		},
		{
			name: "multi_owned",
			inputs: [][]byte{
				tuisubmittest.Line("one"),
				tuisubmittest.Line("two"),
				tuisubmittest.Line("three"),
				[]byte(`{"type":"user","message":{"content":"/compact"}}`),
			},
			want: "one,two,three,/compact",
		},
		{
			name: "behind_replay",
			replay: [][]byte{
				tuisubmittest.Line("r1"),
				tuisubmittest.Line("r2"),
			},
			inputs: [][]byte{
				[]byte(`{"type":"user","message":{"content":"/compact"}}`),
			},
			want: "r1,r2,/compact",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "inputs.json")
				for _, l := range tc.replay {
					if err := tuisubmit.AcceptInput(path, l); err != nil {
						t.Fatal(err)
					}
				}
				j, err := tuisubmit.OpenInputJournal(path)
				if err != nil {
					t.Fatal(err)
				}
				defer j.Close()
				tr := tuisubmit.NewTranslator()
				var typed []string
				s := outputSubmitter(j, tr, func(_ context.Context, text string) error {
					typed = append(typed, strings.SplitN(text, "\n", 2)[0])
					if len(typed) == 1 {
						tr.Row([]byte(fmt.Sprintf(`{"type":"user","uuid":"read","message":{"content":%q}}`, text)))
					}
					return nil
				}).Telling(io.Discard, func([]devicewire.ModelInputReport) {}, func(error, int) {})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				lines := make(chan []byte, len(tc.inputs))
				for _, l := range tc.inputs {
					lines <- l
				}
				start := time.Now()
				done := make(chan struct{})
				go func() { defer close(done); s.Loop(ctx, tc.replay, lines) }()
				synctest.Wait()
				elapsed := time.Since(start)
				cancel()
				<-done
				if got := strings.Join(typed, ","); got != tc.want || elapsed != 0 {
					t.Fatalf("typed=%q (want %q), elapsed=%v", got, tc.want, elapsed)
				}
			})
		})
	}
}

func TestTUIWaitDrainsChannelAndSettles(t *testing.T) {
	t.Run("exit_persists_queued", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "inputs.json")
			j, err := tuisubmit.OpenInputJournal(path)
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			tr := tuisubmit.NewTranslator()
			var typed []string
			s := outputSubmitter(j, tr, func(_ context.Context, text string) error {
				typed = append(typed, strings.SplitN(text, "\n", 2)[0])
				row := []byte(fmt.Sprintf(`{"type":"user","uuid":"read","message":{"content":%q}}`, text))
				j.Observe(row)
				tr.Row(row)
				return nil
			}).Telling(io.Discard, func([]devicewire.ModelInputReport) {}, func(error, int) {})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			lines := make(chan []byte, 4)
			lines <- tuisubmittest.Line("one")
			lines <- tuisubmittest.Line("two")
			<-time.After(time.Millisecond)
			lines <- tuisubmittest.Line("three")
			done := make(chan struct{})
			go func() { defer close(done); s.Loop(ctx, nil, lines) }()
			synctest.Wait()
			if len(lines) != 0 || strings.Join(typed, ",") != "one" {
				t.Fatalf("expected channel drained into local queue while waiting: len=%d typed=%v", len(lines), typed)
			}
			cancel()
			<-done
			replay, _, err := j.Recover(t.Context())
			if err != nil || len(replay) != 2 {
				t.Fatalf("recover: len=%d err=%v", len(replay), err)
			}
			if !strings.Contains(string(replay[0]), `"two"`) || !strings.Contains(string(replay[1]), `"three"`) {
				t.Fatalf("recovered order mismatch: %s, %s", replay[0], replay[1])
			}
		})
	})

	t.Run("stop_cancels_queued", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "inputs.json")
			j, err := tuisubmit.OpenInputJournal(path)
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			tr := tuisubmit.NewTranslator()
			var typed []string
			var cancelled int
			s := outputSubmitter(j, tr, func(_ context.Context, text string) error {
				typed = append(typed, strings.SplitN(text, "\n", 2)[0])
				tr.Row([]byte(fmt.Sprintf(`{"type":"user","uuid":"read","message":{"content":%q}}`, text)))
				return nil
			}).Telling(io.Discard, func(reports []devicewire.ModelInputReport) {
				for _, r := range reports {
					if r.State == devicewire.ModelInputCancelled {
						cancelled++
					}
				}
			}, func(error, int) {})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			lines := make(chan []byte, 4)
			lines <- tuisubmittest.Line("one")
			lines <- tuisubmittest.Line("two")
			lines <- tuisubmittest.Line("three")
			done := make(chan struct{})
			go func() { defer close(done); s.Loop(ctx, nil, lines) }()
			synctest.Wait()
			if err := tuisubmit.StopInputs(path, time.Now()); err != nil {
				t.Fatal(err)
			}
			<-time.After(time.Millisecond)
			lines <- tuisubmittest.Line("four")
			tr.Row([]byte(firstTextRow))
			synctest.Wait()
			cancel()
			<-done
			if strings.Join(typed, ",") != "one,four" || cancelled != 2 {
				t.Fatalf("typed=%v cancelled=%d, want [one four] and 2 cancelled", typed, cancelled)
			}
		})
	})

	t.Run("giveup_settles_queued", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			tr := tuisubmit.NewTranslator()
			var typed []string
			var undeliveredCount, unconfirmed int
			s := outputSubmitter(outputJournal(t), tr, func(_ context.Context, text string) error {
				word := strings.SplitN(text, "\n", 2)[0]
				if word == "two" {
					return context.DeadlineExceeded
				}
				typed = append(typed, word)
				tr.Row([]byte(fmt.Sprintf(`{"type":"user","uuid":"read","message":{"content":%q}}`, text)))
				return nil
			}).Telling(io.Discard, func(reports []devicewire.ModelInputReport) {
				for _, r := range reports {
					if r.State == devicewire.ModelInputUnconfirmed {
						unconfirmed++
					}
				}
			}, func(_ error, count int) {
				undeliveredCount += count
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			lines := make(chan []byte, 4)
			lines <- tuisubmittest.Line("one")
			lines <- tuisubmittest.Line("two")
			lines <- tuisubmittest.Line("three")
			done := make(chan struct{})
			go func() { defer close(done); s.Loop(ctx, nil, lines) }()
			synctest.Wait()
			tr.Row([]byte(firstTextRow))
			synctest.Wait()
			cancel()
			<-done
			if strings.Join(typed, ",") != "one" || undeliveredCount != 2 || unconfirmed != 2 {
				t.Fatalf("typed=%v undelivered=%d unconfirmed=%d, want [one], 2, 2", typed, undeliveredCount, unconfirmed)
			}
		})
	})

	t.Run("channel_capacity_unblocked", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "inputs.json")
			j, err := tuisubmit.OpenInputJournal(path)
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			tr := tuisubmit.NewTranslator()
			s := outputSubmitter(j, tr, func(_ context.Context, text string) error {
				row := []byte(fmt.Sprintf(`{"type":"user","uuid":"read","message":{"content":%q}}`, text))
				j.Observe(row)
				tr.Row(row)
				return nil
			}).Telling(io.Discard, func([]devicewire.ModelInputReport) {}, func(error, int) {})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			lines := make(chan []byte, 256)
			done := make(chan struct{})
			go func() { defer close(done); s.Loop(ctx, nil, lines) }()
			const burst = 260
			pushed := make(chan struct{})
			go func() {
				defer close(pushed)
				lines <- tuisubmittest.Line("one")
				lines <- tuisubmittest.Line("two")
				for i := range burst {
					lines <- tuisubmittest.Line(fmt.Sprintf("m%03d", i))
				}
			}()
			synctest.Wait()
			select {
			case <-pushed:
			default:
				t.Fatal("producer blocked on full inputs channel while waiting for first output")
			}
			cancel()
			<-done
			replay, _, err := j.Recover(t.Context())
			if err != nil || len(replay) != burst+1 {
				t.Fatalf("recover after burst: len=%d (want %d) err=%v", len(replay), burst+1, err)
			}
		})
	})
}

func TestTUICompactSerialDelivery(t *testing.T) {
	for _, mode := range []string{"late_boundary", "disconnect_retry", "command_failure", "timeout", "restart", "ordinary_mismatch", "paste_failure"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tr := tuisubmit.NewTranslator()
				j := outputJournal(t)
				var typed []string
				var failed int
				s := outputSubmitter(j, tr, func(_ context.Context, text string) error {
					prompt := strings.SplitN(text, "\n", 2)[0]
					typed = append(typed, prompt)
					if mode == "paste_failure" && prompt == "/compact" {
						return tuisubmit.ReasonError(tuisubmit.ReasonPaste)
					}
					if mode == "ordinary_mismatch" || prompt == "/compact" && mode != "late_boundary" {
						return tuisubmit.ReasonError(tuisubmit.ReasonMismatch)
					}
					return nil
				}).Telling(io.Discard, func([]devicewire.ModelInputReport) {}, func(_ error, count int) { failed += count })
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				lines := make(chan []byte, 3)
				if mode != "ordinary_mismatch" {
					lines <- []byte(`{"type":"user","message":{"content":"/compact"}}`)
				}
				lines <- tuisubmittest.Line("one")
				if mode != "ordinary_mismatch" {
					<-time.After(time.Millisecond) // the recovery journal orders by send time
					lines <- tuisubmittest.Line("two")
				}
				close(lines)
				done := make(chan struct{})
				go func() { defer close(done); s.Loop(ctx, nil, lines) }()
				synctest.Wait()
				if mode == "ordinary_mismatch" {
					if failed != 1 || strings.Join(typed, ",") != "one" {
						t.Fatalf("ordinary mismatch: %v failures=%d", typed, failed)
					}
					return
				}
				if mode == "paste_failure" {
					<-done
					if failed != 1 || strings.Join(typed, ",") != "/compact,one,two" {
						t.Fatalf("paste failure: %v failures=%d", typed, failed)
					}
					return
				}
				tr.Row([]byte(`{"type":"queue-operation","operation":"enqueue"}`))
				if mode == "disconnect_retry" {
					tr.Row([]byte(`{"type":"assistant","isApiErrorMessage":true,"message":{"content":"connection lost"}}`))
					if events := tr.Row([]byte(`{"type":"system","subtype":"turn_duration"}`)); len(events) != 0 {
						t.Fatalf("retry ended the command: %v", events)
					}
				}
				<-time.After(13 * time.Minute)
				synctest.Wait()
				if failed != 0 || strings.Join(typed, ",") != "/compact" {
					t.Fatalf("premature settlement: %v failures=%d", typed, failed)
				}
				switch mode {
				case "restart":
					cancel()
					<-done
					replay, _, err := j.Recover(t.Context())
					if err != nil || len(replay) != 2 || !strings.Contains(string(replay[0]), `"one"`) || !strings.Contains(string(replay[1]), `"two"`) {
						t.Fatalf("restart lost input or replayed command: %q %v", replay, err)
					}
					return
				case "timeout":
					<-time.After(2*time.Minute + time.Second)
					synctest.Wait()
					if failed != 1 {
						t.Fatalf("timeout failures=%d", failed)
					}
				case "command_failure":
					tr.Row([]byte(`{"type":"user","message":{"content":"<command-name>/compact</command-name>"}}`))
					tr.Idle()
				default:
					tr.Row([]byte(`{"type":"system","subtype":"compact_boundary"}`))
				}
				<-done
				if strings.Join(typed, ",") != "/compact,one,two" || mode != "timeout" && failed != 0 {
					t.Fatalf("after compact: %v failures=%d", typed, failed)
				}
			})
		})
	}
}
