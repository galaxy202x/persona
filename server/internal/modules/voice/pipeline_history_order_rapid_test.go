package voice

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestPipelineHistoryOrderProperty checks that arbitrary interleavings of active LLM turns,
// queued say/context inputs, text interrupts, and heard-text cuts never invert assistant/user
// history order, never send a Chat Completions request ending with role "assistant", and always
// emit pipeline.interrupted before the following turn's pipeline.reply.start.
func TestPipelineHistoryOrderProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Mid-turn non-interrupting ops while turn 1 is blocked: 0=say, 1=context, 2=heard-partial, 3=heard-empty.
		midOps := rapid.SliceOfN(rapid.IntRange(0, 3), 0, 4).Draw(rt, "mid_ops")
		interruptWithText := rapid.Bool().Draw(rt, "interrupt_with_text")
		emitToolOnTurn1 := rapid.Bool().Draw(rt, "tool_on_turn1")

		var (
			mu       sync.Mutex
			requests []pipelineChatRequest
		)
		turn1Started := make(chan struct{})
		releaseTurn1 := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseTurn1) }) }
		defer release()

		rtTrip := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			var req pipelineChatRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				return nil, err
			}
			mu.Lock()
			requests = append(requests, req)
			turn := len(requests)
			mu.Unlock()

			pr, pw := io.Pipe()
			go func() {
				defer pw.Close()
				if turn == 1 {
					delta := map[string]any{"role": "assistant", "content": "partial-reply-1"}
					if emitToolOnTurn1 {
						delta["tool_calls"] = []any{map[string]any{
							"index": 0, "id": "call-1", "type": "function",
							"function": map[string]any{"name": "status", "arguments": "{}"},
						}}
					}
					b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta}}})
					_, _ = fmt.Fprintf(pw, "data: %s\n\n", b)
					close(turn1Started)
					select {
					case <-releaseTurn1:
						_, _ = io.WriteString(pw, "data: [DONE]\n\n")
					case <-r.Context().Done():
						_ = pw.CloseWithError(r.Context().Err())
					}
					return
				}
				b, _ := json.Marshal(map[string]any{
					"choices": []any{map[string]any{"index": 0, "delta": map[string]any{
						"role": "assistant", "content": fmt.Sprintf("reply-%d", turn),
					}}},
				})
				_, _ = fmt.Fprintf(pw, "data: %s\n\ndata: [DONE]\n\n", b)
			}()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       pr,
			}, nil
		})

		sctx, scancel := context.WithCancel(context.Background())
		pl := &pipelineLink{
			chatURL:       "http://pipeline.test/v1/chat/completions",
			chatClient:    &http.Client{Transport: rtTrip},
			sttURL:        "http://pipeline.test/v1/audio/transcriptions",
			sttModel:      DefaultSTTModel,
			sttClient:     &http.Client{Transport: rtTrip},
			sessionCtx:    sctx,
			sessionCancel: scancel,
			out:           make(chan []byte, 256),
			closed:        make(chan struct{}),
			sttCh:         make(chan []byte, 16),
			turnWake:      make(chan struct{}, 1),
			model:         "local-llm",
			inputRate:     16000,
			vad:           newPipelineVAD(16000),
			pendingTools:  map[string]bool{},
		}
		go pl.turnWorker()
		defer pl.CloseNow()

		w := pipelineWire{}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := writeJSON(ctx, pl, w.start(session{Model: "local-llm", Instructions: "sys", InputRate: 16000, TextOnly: true})); err != nil {
			t.Fatal(err)
		}
		if _, _, err := pl.Read(ctx); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(ctx, pl, w.text("initial-q")); err != nil {
			t.Fatal(err)
		}
		// Wait until turn 1 has emitted its first delta so replyStarted and fullText are live.
		for {
			_, raw, err := pl.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var gotDelta bool
			for _, e := range w.decode(raw) {
				if e.kind == evAssistant && e.text == "partial-reply-1" {
					gotDelta = true
				}
			}
			if gotDelta {
				break
			}
		}
		<-turn1Started

		interrupted := false
		expectTurn2 := false
		var wantQueued []string
		for i, op := range midOps {
			switch op {
			case 0:
				msg := fmt.Sprintf("say-%d", i)
				wantQueued = append(wantQueued, msg)
				expectTurn2 = true
				for _, f := range w.say(msg, "") {
					if err := writeJSON(ctx, pl, f); err != nil {
						t.Fatal(err)
					}
				}
			case 1:
				msg := fmt.Sprintf("ctx-%d", i)
				wantQueued = append(wantQueued, msg)
				for _, f := range w.quietContext(msg) {
					if err := writeJSON(ctx, pl, f); err != nil {
						t.Fatal(err)
					}
				}
			case 2:
				if err := writeJSON(ctx, pl, w.heard("pipe-1", "partial")); err != nil {
					t.Fatal(err)
				}
			case 3:
				if err := writeJSON(ctx, pl, w.heard("pipe-1", "")); err != nil {
					t.Fatal(err)
				}
			}
		}
		if interruptWithText {
			wantQueued = append(wantQueued, "int-final")
			interrupted = true
			expectTurn2 = true
			if err := writeJSON(ctx, pl, w.text("int-final")); err != nil {
				t.Fatal(err)
			}
		} else if !expectTurn2 {
			wantQueued = append(wantQueued, "followup-say")
			for _, f := range w.say("followup-say", "") {
				if err := writeJSON(ctx, pl, f); err != nil {
					t.Fatal(err)
				}
			}
		}
		release()

		var sawInterrupt, sawTurn2Start bool
		for {
			_, raw, err := pl.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			done := false
			for _, e := range w.decode(raw) {
				switch e.kind {
				case evInterrupted:
					if sawTurn2Start {
						t.Fatalf("pipeline.interrupted arrived after pipe-2 start (ops=%v)", midOps)
					}
					sawInterrupt = true
				case evReply:
					if e.id == "pipe-2" {
						if interrupted && !sawInterrupt {
							t.Fatalf("pipe-2 started before pipeline.interrupted (ops=%v)", midOps)
						}
						sawTurn2Start = true
					}
				case evTurnEnd:
					if e.id == "pipe-2" {
						done = true
					}
				}
			}
			if done {
				break
			}
		}

		mu.Lock()
		reqs := append([]pipelineChatRequest(nil), requests...)
		mu.Unlock()
		if len(reqs) < 2 {
			t.Fatalf("expected >= 2 chat requests, got %d", len(reqs))
		}
		msgs := reqs[1].Messages
		if len(msgs) < 2 || msgs[0].Role != "system" {
			t.Fatalf("invalid turn 2 prefix: %+v", msgs)
		}
		if last := msgs[len(msgs)-1]; last.Role != "user" {
			t.Fatalf("turn 2 request ended with role %q instead of user: %+v", last.Role, msgs)
		}
		// Every mid-turn queued message must appear in order AFTER any turn-1 assistant reply.
		assistantIdx := -1
		for i, m := range msgs {
			if m.Role == "assistant" {
				assistantIdx = i
			}
		}
		pos := 2 // after system and initial-q when heard("") removed turn 1's assistant reply
		if assistantIdx >= 0 {
			pos = assistantIdx + 1
		}
		var gotQueued []string
		for _, m := range msgs[pos:] {
			if m.Role == "user" {
				gotQueued = append(gotQueued, m.Content)
			}
		}
		if len(gotQueued) < len(wantQueued) {
			t.Fatalf("queued messages missing after assistant idx=%d: got %v want prefix %v (full=%+v)", assistantIdx, gotQueued, wantQueued, msgs)
		}
		for i, want := range wantQueued {
			if gotQueued[i] != want {
				t.Fatalf("queued message %d = %q, want %q (full=%+v)", i, gotQueued[i], want, msgs)
			}
		}
		// Ensure every assistant tool_calls entry is immediately followed by matching tool responses.
		for i, m := range msgs {
			if m.Role == "assistant" && len(m.ToolCalls) > 0 {
				for j, tc := range m.ToolCalls {
					if i+1+j >= len(msgs) || msgs[i+1+j].Role != "tool" || msgs[i+1+j].ToolCallID != tc.ID {
						t.Fatalf("unsettled tool call %s at msg %d: %+v", tc.ID, i, msgs)
					}
				}
			}
		}
	})
}
