package lark

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Clearing live streamed text (e.g. when a turn transitions from text output into a tool call) must update the card
// entity via FeishuCardUpdate instead of calling FeishuCardStream with an empty string, which Feishu CardKit rejects
// with 99992402 ("field validation failed") and permanently disables streaming for the run.
func TestKitProgressClearsStreamedTextWithoutEmptyStreamCall(t *testing.T) {
	f := newFakeHub()
	f.answerApp(AppFeishu, FeishuCardUpdate, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	f.answerApp(AppFeishu, FeishuCardStream, func(raw json.RawMessage) (any, error) {
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.Text == "" {
			return nil, feishuAPIError(99992402)
		}
		return map[string]any{}, nil
	})
	s := newTestService(t, f)
	sink := s.sink()
	r := &channel.Run{ID: "run1", Ext: map[string]string{"card_id": "card_1"}}
	prog := &runLive{kit: &cardKit{id: "card_1"}}

	// 1. Initial streamed text.
	c1 := progressCard("", "Persona", 5*time.Second, []string{"读 `a.go`"}, "正在分析...", assistantwire.RunProgress{})
	if !sink.kitProgress(context.Background(), r, prog, c1) {
		t.Fatal("initial kitProgress failed")
	}
	if prog.kit.off || prog.kit.streamed != "正在分析..." {
		t.Fatalf("after initial stream: off=%v streamed=%q", prog.kit.off, prog.kit.streamed)
	}

	// 2. Live words clear to "" while shape is unchanged or updated: must use FeishuCardUpdate, never empty FeishuCardStream.
	c2 := progressCard("", "Persona", 5*time.Second, []string{"读 `a.go`"}, "", assistantwire.RunProgress{})
	if !sink.kitProgress(context.Background(), r, prog, c2) {
		t.Fatal("clearing kitProgress failed (likely sent empty FeishuCardStream)")
	}
	if prog.kit.off || prog.kit.streamed != "" {
		t.Fatalf("after clear: off=%v streamed=%q", prog.kit.off, prog.kit.streamed)
	}

	// 3. Subsequent non-empty text resumes streaming cleanly.
	c3 := progressCard("", "Persona", 8*time.Second, []string{"读 `a.go`", "运行 `go test`"}, "测试通过", assistantwire.RunProgress{})
	if !sink.kitProgress(context.Background(), r, prog, c3) {
		t.Fatal("resumed kitProgress failed")
	}
	if prog.kit.off || prog.kit.streamed != "测试通过" {
		t.Fatalf("after resume: off=%v streamed=%q", prog.kit.off, prog.kit.streamed)
	}

	streams := f.appParams(AppFeishu, FeishuCardStream)
	if len(streams) != 2 {
		t.Fatalf("FeishuCardStream calls = %d, want 2: %+v", len(streams), streams)
	}
	for i, p := range streams {
		if p["text"] == "" {
			t.Fatalf("FeishuCardStream[%d] sent empty text: %+v", i, p)
		}
	}
	updates := f.appParams(AppFeishu, FeishuCardUpdate)
	if len(updates) < 2 {
		t.Fatalf("FeishuCardUpdate calls = %d, want at least 2 (initial + clear)", len(updates))
	}
}

func TestKitPostCooldownPolicy(t *testing.T) {
	t.Run("transient_failures_do_not_set_kitDown", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			cancelCtx bool
			err       error
			emptyID   bool
		}{
			{"network_blip", false, feishuAPIError(feishuTransport), false},
			{"rpc_dropped", false, rpc.ErrDropped, false},
			{"rate_limit_429", false, feishuAPIError(http.StatusTooManyRequests), false},
			{"rate_limit_99991400", false, feishuAPIError(99991400), false},
			{"http_503", false, errors.New("feishu create card: HTTP 503"), false},
			{"ctx_canceled", true, context.Canceled, false},
			{"ctx_deadline_exceeded", false, context.DeadlineExceeded, false},
			{"empty_card_id", false, nil, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f, _ := feishuHub("ou_a", time.Unix(100, 0))
				calls := 0
				f.answerApp(AppFeishu, FeishuCardCreate, func(json.RawMessage) (any, error) {
					calls++
					if calls == 1 {
						if tc.emptyID {
							return map[string]any{"card_id": ""}, nil
						}
						return nil, tc.err
					}
					return map[string]any{"card_id": "card_recovered"}, nil
				})
				s := newTestService(t, f)
				now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
				s.chans.now = func() time.Time { return now }

				ctx := context.Background()
				if tc.cancelCtx {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				c := progressCard("", "Persona", time.Second, []string{"Inspect"}, "Working", assistantwire.RunProgress{})
				r1 := &channel.Run{ID: "run1", ReplyTo: "om_1", Ext: map[string]string{}}
				if _, _, ok := s.sink().kitPost(ctx, r1, &runLive{}, c, feishuTarget{}); ok {
					t.Fatal("first kitPost unexpectedly succeeded")
				}
				if !s.layer.turns.kitDown.IsZero() {
					t.Fatalf("kitDown = %v, want zero for transient error", s.layer.turns.kitDown)
				}

				// Second call must retry FeishuCardCreate immediately and succeed.
				r2 := &channel.Run{ID: "run2", ReplyTo: "om_2", Ext: map[string]string{}}
				mid, err, ok := s.sink().kitPost(context.Background(), r2, &runLive{}, c, feishuTarget{})
				if !ok || err != nil || mid == "" {
					t.Fatalf("second kitPost = (%q, %v, %v), want recovery", mid, err, ok)
				}
				if calls != 2 {
					t.Fatalf("FeishuCardCreate calls = %d, want 2", calls)
				}
			})
		}
	})

	t.Run("permanent_failures_set_kitDown", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{"missing_scope_99991672", feishuAPIError(99991672)},
			{"missing_scope_99991679", feishuAPIError(99991679)},
			{"http_404_code", feishuAPIError(http.StatusNotFound)},
			{"http_404_text", errors.New("feishu create card: HTTP 404")},
			{"older_hub_has_no_method", errors.New("app feishu has no method feishu.card_create")},
			{"unknown_method", errors.New("unknown method feishu.card_create")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f, _ := feishuHub("ou_a", time.Unix(100, 0))
				calls := 0
				f.answerApp(AppFeishu, FeishuCardCreate, func(json.RawMessage) (any, error) {
					calls++
					if calls == 1 {
						return nil, tc.err
					}
					return map[string]any{"card_id": "card_later"}, nil
				})
				s := newTestService(t, f)
				now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
				s.chans.now = func() time.Time { return now }

				c := progressCard("", "Persona", time.Second, []string{"Inspect"}, "Working", assistantwire.RunProgress{})
				r1 := &channel.Run{ID: "run1", ReplyTo: "om_1", Ext: map[string]string{}}
				if _, _, ok := s.sink().kitPost(context.Background(), r1, &runLive{}, c, feishuTarget{}); ok {
					t.Fatal("first kitPost unexpectedly succeeded")
				}
				if !s.layer.turns.kitDown.Equal(now.Add(kitDownFor)) {
					t.Fatalf("kitDown = %v, want %v", s.layer.turns.kitDown, now.Add(kitDownFor))
				}

				// Within cooldown window, kitPost skips FeishuCardCreate.
				now = now.Add(time.Minute)
				r2 := &channel.Run{ID: "run2", ReplyTo: "om_2", Ext: map[string]string{}}
				if _, _, ok := s.sink().kitPost(context.Background(), r2, &runLive{}, c, feishuTarget{}); ok {
					t.Fatal("cooldown kitPost unexpectedly succeeded")
				}
				if calls != 1 {
					t.Fatalf("FeishuCardCreate calls during cooldown = %d, want 1", calls)
				}

				// After cooldown expires, kitPost probes again.
				now = now.Add(kitDownFor)
				if _, err, ok := s.sink().kitPost(context.Background(), r2, &runLive{}, c, feishuTarget{}); !ok || err != nil {
					t.Fatalf("post-cooldown kitPost = (%v, %v), want recovery", err, ok)
				}
				if calls != 2 {
					t.Fatalf("FeishuCardCreate calls after cooldown = %d, want 2", calls)
				}
			})
		}
	})
}

func TestKitWriteSequenceConflictRetriesOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"rpc_200810", feishuAPIError(200810)},
		{"rpc_300317", feishuAPIError(300317)},
		{"text_200810", errors.New("feishu stream card: 200810 sequence conflict")},
		{"text_300317", errors.New("feishu stream card: 300317 sequence out of order")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub()
			var seqs []int64
			f.answerApp(AppFeishu, FeishuCardStream, func(raw json.RawMessage) (any, error) {
				var p struct {
					Sequence int64 `json:"sequence"`
				}
				_ = json.Unmarshal(raw, &p)
				seqs = append(seqs, p.Sequence)
				if len(seqs) == 1 {
					return nil, tc.err
				}
				return map[string]any{}, nil
			})
			s := newTestService(t, f)
			now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			s.chans.now = func() time.Time { return now }

			k := &cardKit{id: "card_seq"}
			err := s.sink().kitWrite(context.Background(), k, assistantwire.FeishuCardStream, func(seq int64) map[string]any {
				return map[string]any{"card_id": k.id, "element": progressLiveID, "text": "hello", "sequence": seq}
			})
			if err != nil {
				t.Fatalf("kitWrite failed after sequence retry: %v", err)
			}
			if len(seqs) != 2 {
				t.Fatalf("attempts = %d, want 2", len(seqs))
			}
			if seqs[0] < 1 || seqs[1] <= seqs[0] {
				t.Fatalf("sequences = %v, want strictly increasing positive retry sequence", seqs)
			}
			if k.seq != seqs[1] {
				t.Fatalf("k.seq = %d, want %d", k.seq, seqs[1])
			}
		})
	}

	t.Run("bounded_single_retry", func(t *testing.T) {
		f := newFakeHub()
		calls := 0
		f.answerApp(AppFeishu, FeishuCardStream, func(json.RawMessage) (any, error) {
			calls++
			return nil, feishuAPIError(200810)
		})
		s := newTestService(t, f)
		now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		s.chans.now = func() time.Time { return now }

		k := &cardKit{id: "card_seq_bound"}
		err := s.sink().kitWrite(context.Background(), k, assistantwire.FeishuCardStream, func(seq int64) map[string]any {
			return map[string]any{"card_id": k.id, "element": progressLiveID, "text": "hello", "sequence": seq}
		})
		if err == nil {
			t.Fatal("expected error when both attempts return 200810")
		}
		if calls != 2 {
			t.Fatalf("calls = %d, want 2 (initial + single retry)", calls)
		}
	})
}

func TestKitProgressTransientBackoffAndPermanentFallback(t *testing.T) {
	t.Run("transient_429_and_5xx_back_off_without_disabling_kit", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{"code_429", feishuAPIError(http.StatusTooManyRequests)},
			{"code_230020", feishuAPIError(230020)},
			{"code_230429", feishuAPIError(230429)},
			{"code_99991400", feishuAPIError(99991400)},
			{"http_503", errors.New("feishu stream card: HTTP 503")},
			{"transport_err", feishuAPIError(feishuTransport)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakeHub()
				failStream := true
				f.answerApp(AppFeishu, FeishuCardUpdate, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
				f.answerApp(AppFeishu, FeishuCardStream, func(json.RawMessage) (any, error) {
					if failStream {
						return nil, tc.err
					}
					return map[string]any{}, nil
				})
				s := newTestService(t, f)
				now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
				s.chans.now = func() time.Time { return now }

				r := &channel.Run{ID: "run1", Ext: map[string]string{"card_id": "card_1"}}
				prog := &runLive{kit: &cardKit{id: "card_1"}}
				c1 := progressCard("", "Persona", time.Second, []string{"Inspect"}, "Draft 1", assistantwire.RunProgress{})

				if !s.sink().kitProgress(context.Background(), r, prog, c1) {
					t.Fatal("transient error must return handled=true to suppress fallback PATCH")
				}
				if prog.kit.off {
					t.Fatal("transient error must not set k.off=true")
				}
				if !prog.quietUntil.Equal(now.Add(cardBackoffFirst)) {
					t.Fatalf("quietUntil = %v, want %v", prog.quietUntil, now.Add(cardBackoffFirst))
				}

				// Another direct call before quietUntil must be suppressed.
				now = now.Add(time.Second)
				c2 := progressCard("", "Persona", time.Second, []string{"Inspect"}, "Draft 2", assistantwire.RunProgress{})
				if !s.sink().kitProgress(context.Background(), r, prog, c2) {
					t.Fatal("suppressed quiet call must return handled=true")
				}
				if got := len(f.appParams(AppFeishu, FeishuCardStream)); got != 1 {
					t.Fatalf("FeishuCardStream calls during quiet window = %d, want 1", got)
				}

				// After quietUntil passes, streaming resumes and backoff resets.
				now = now.Add(cardBackoffFirst)
				failStream = false
				if !s.sink().kitProgress(context.Background(), r, prog, c2) {
					t.Fatal("resumed kitProgress failed")
				}
				if prog.backoff != 0 || prog.kit.streamed != "Draft 2" {
					t.Fatalf("after recovery: backoff=%v streamed=%q", prog.backoff, prog.kit.streamed)
				}
			})
		}
	})

	t.Run("ctx_canceled_does_not_backoff_or_disable_kit", func(t *testing.T) {
		f := newFakeHub()
		f.answerApp(AppFeishu, FeishuCardUpdate, func(json.RawMessage) (any, error) { return nil, context.Canceled })
		s := newTestService(t, f)
		now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		s.chans.now = func() time.Time { return now }

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		r := &channel.Run{ID: "run_cancel", Ext: map[string]string{"card_id": "card_1"}}
		prog := &runLive{kit: &cardKit{id: "card_1"}}
		c := progressCard("", "Persona", time.Second, []string{"Inspect"}, "Draft", assistantwire.RunProgress{})
		if s.sink().kitProgress(ctx, r, prog, c) {
			t.Fatal("canceled ctx must return false")
		}
		if prog.kit.off {
			t.Fatal("canceled ctx must not set k.off=true")
		}
		if !prog.quietUntil.IsZero() {
			t.Fatalf("canceled ctx must not set quietUntil, got %v", prog.quietUntil)
		}
	})

	t.Run("permanent_error_still_falls_back", func(t *testing.T) {
		f := newFakeHub()
		f.answerApp(AppFeishu, FeishuCardUpdate, func(json.RawMessage) (any, error) {
			return nil, errors.New("feishu update card entity: 300500 internal error")
		})
		s := newTestService(t, f)
		r := &channel.Run{ID: "run_perm", Ext: map[string]string{"card_id": "card_1"}}
		prog := &runLive{kit: &cardKit{id: "card_1"}}
		c := progressCard("", "Persona", time.Second, []string{"Inspect"}, "Draft", assistantwire.RunProgress{})
		if s.sink().kitProgress(context.Background(), r, prog, c) {
			t.Fatal("permanent error must return false to allow message fallback")
		}
		if !prog.kit.off {
			t.Fatal("permanent error must set k.off=true")
		}
	})
}
