package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// ClaudeControl exercises the real control loop with a test writer and synthetic replies.
type ClaudeControl struct {
	Send    func(context.Context, map[string]any) error
	Reply   func(id, subtype, message string)
	Pending func() int
	Started func()
	Timeout func(error) (string, time.Duration)
}

type ClaudeControlSink interface {
	io.WriteCloser
	String() string
}

type controlWriteError struct{}

func (controlWriteError) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func (controlWriteError) Close() error              { return nil }

func CheckClaudeControlWriteFailure(t *testing.T, newControl func(io.WriteCloser) ClaudeControl) {
	p := newControl(controlWriteError{})
	err := p.Send(context.Background(), map[string]any{"subtype": "set_permission_mode", "mode": "plan"})
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write error = %v", err)
	}
	if p.Pending() != 0 {
		t.Fatalf("failed write retained %d pending requests", p.Pending())
	}
}

type blockedControlWriter struct {
	*io.PipeWriter
	entered, finished chan struct{}
}

func (w *blockedControlWriter) Write(data []byte) (int, error) {
	close(w.entered)
	defer close(w.finished)
	return w.PipeWriter.Write(data)
}

func CheckClaudeControlCancellationWhileStdinBlocked(t *testing.T, newControl func(io.WriteCloser) ClaudeControl) {
	reader, writer := io.Pipe()
	sink := &blockedControlWriter{PipeWriter: writer, entered: make(chan struct{}), finished: make(chan struct{})}
	t.Cleanup(func() {
		_ = writer.Close()
		_ = reader.Close()
	})
	p := newControl(sink)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.Send(ctx, map[string]any{"subtype": "set_permission_mode", "mode": "plan"}) }()
	select {
	case <-sink.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the control request never reached stdin")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("blocked write cancellation = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a blocked stdin write prevented cancellation")
	}
	pending := p.Pending()
	if pending != 0 {
		t.Fatalf("blocked write left %d pending requests", pending)
	}
	// The production caller retires the process after an unconfirmed control, closing its stdin.
	_ = sink.Close()
	select {
	case <-sink.finished:
	case <-time.After(5 * time.Second):
		t.Fatal("closing stdin did not release the writer")
	}
}

func controlRequestIDs(t *testing.T, sink ClaudeControlSink, count int, wait func(*testing.T, string, func() bool)) []string {
	t.Helper()
	var ids []string
	wait(t, "control request writes", func() bool {
		ids = nil
		for _, line := range strings.Split(strings.TrimSpace(sink.String()), "\n") {
			var req struct {
				RequestID string `json:"request_id"`
			}
			if json.Unmarshal([]byte(line), &req) == nil && req.RequestID != "" {
				ids = append(ids, req.RequestID)
			}
		}
		return len(ids) == count
	})
	return ids
}

// Cancellation removes the pending request. Its late response and a duplicate response must not complete a new one.
func CheckClaudeControlCancellationAndLateResponses(t *testing.T, newControl func(io.WriteCloser) ClaudeControl, sink ClaudeControlSink, wait func(*testing.T, string, func() bool)) {
	p := newControl(sink)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	request := map[string]any{"subtype": "set_permission_mode", "mode": "plan"}
	go func() { done <- p.Send(ctx, request) }()
	first := controlRequestIDs(t, sink, 1, wait)[0]
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
	pending := p.Pending()
	if pending != 0 {
		t.Fatalf("cancellation retained %d pending requests", pending)
	}
	go func() { done <- p.Send(context.Background(), request) }()
	second := controlRequestIDs(t, sink, 2, wait)[1]
	if first == second {
		t.Fatal("request ID reused")
	}
	p.Reply(first, "error", "late refusal")
	p.Reply("unrelated", "success", "")
	select {
	case err := <-done:
		t.Fatalf("stale response completed the new request: %v", err)
	default:
	}
	p.Reply(second, "success", "")
	p.Reply(second, "error", "duplicate")
	if err := <-done; err != nil {
		t.Fatalf("matching success: %v", err)
	}
}

func CheckClaudeControlMCPDeadlines(t *testing.T, newControl func(io.WriteCloser) ClaudeControl, budgets map[string]time.Duration) {
	for subtype, budget := range budgets {
		for _, state := range []string{"warm", "cold", "ready_during_request"} {
			t.Run(subtype+"/"+state, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					p := newControl(nil)
					start := time.Now()
					if state == "warm" {
						p.Started()
					}
					ctx, cancel := context.WithTimeout(context.Background(), budget)
					defer cancel()
					done := make(chan error, 1)
					go func() {
						done <- p.Send(ctx, map[string]any{"subtype": subtype})
					}()
					synctest.Wait()
					if state == "ready_during_request" {
						p.Started()
						synctest.Wait()
					}
					err := <-done
					stage, elapsed := p.Timeout(err)
					if !errors.Is(err, context.DeadlineExceeded) || elapsed != budget || time.Since(start) != budget {
						t.Fatalf("control ended after %v, want %v: %v", time.Since(start), budget, err)
					}
					if state == "ready_during_request" && stage != "control_response_timeout" {
						t.Fatalf("readiness transition missed, stage = %s", stage)
					}
				})
			})
		}
	}
}

// ClaudeProbe connects a send to its process and delivery receipt while MCP startup is pending.
type ClaudeProbe struct {
	Handle       func(context.Context, string, json.RawMessage) (any, error)
	WaitForProbe func() <-chan struct{}
	HasProcess   func() bool
	HasReceipt   func(string) bool
	File         func(string) string
	Refusal      func(error) (string, json.RawMessage)
}

func CheckClaudeProbeCallerEnds(t *testing.T, start func(*testing.T, string) ClaudeProbe, deadline func() (context.Context, func())) {
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled} {
		t.Run(cause.Error(), func(t *testing.T) {
			const id = "00000000-0000-4000-8000-000000000042"
			f := start(t, id)
			var ctx context.Context
			var finish func()
			if cause == context.DeadlineExceeded {
				ctx, finish = deadline()
			} else {
				ctx, finish = context.WithCancel(context.Background())
			}
			defer finish()
			params, err := json.Marshal(map[string]any{
				"new_session_id": id, "cwd": t.TempDir(), "launcher": "claude",
				"text": "first", "client_msg_id": "first", "origin_known": true,
			})
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := f.Handle(ctx, "assistant.send", params)
				done <- err
			}()
			exited := f.WaitForProbe()
			if exited == nil {
				t.Fatal("missing process during probe")
			}
			finish()
			select {
			case err := <-done:
				code, raw := f.Refusal(err)
				var data map[string]any
				if !errors.Is(err, cause) || code != "deadline" ||
					json.Unmarshal(raw, &data) != nil || data["delivered"] != "none" ||
					data["retryable"] != (cause == context.DeadlineExceeded) {
					t.Fatalf("unexpected refusal: %v, data=%v", err, data)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("send did not finish after the caller ended")
			}
			if f.HasReceipt("first") {
				t.Fatal("a refused send must not retain a receipt")
			}
			select {
			case <-exited:
			case <-time.After(10 * time.Second):
				t.Fatal("refused process did not exit")
			}
			if f.HasProcess() || strings.Contains(f.File("stdin.jsonl"), `"type":"user"`) {
				t.Fatal("refused process remained registered or received a user turn")
			}
		})
	}
}

func CheckClaudeMCPStartupExemptions(t *testing.T, send func(t *testing.T, legacy, disabled bool) string) {
	for _, tc := range []struct {
		name                        string
		legacy, disabled, wantProbe bool
	}{
		{name: "current", wantProbe: true},
		{name: "legacyMCP", legacy: true},
		{name: "TurnResumeToolsDisabled", disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := send(t, tc.legacy, tc.disabled)
			if strings.Contains(input, `"subtype":"mcp_status"`) != tc.wantProbe || strings.Count(input, `"type":"user"`) != 1 {
				t.Fatalf("unexpected startup input: %s", input)
			}
		})
	}
}
