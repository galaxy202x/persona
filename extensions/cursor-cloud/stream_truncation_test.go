package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type streamRoundTripFunc func(*http.Request) (*http.Response, error)

func (f streamRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type errAfterReader struct {
	data []byte
	err  error
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

func (r *errAfterReader) Close() error { return nil }

func streamClientWithBody(body io.ReadCloser) *client {
	c := newClient("https://api.cursor.com", testKey, "")
	c.http = &http.Client{
		Transport: streamRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       body,
				Request:    req,
			}, nil
		}),
	}
	return c
}

func TestStreamTruncatedResultAndTransportErrors(t *testing.T) {
	t.Run("truncated result JSON at EOF does not mark stream done", func(t *testing.T) {
		raw := runningHead + "event: result\ndata: {\"status\":\"FINISHED\",\"text\":\"halfway"
		c := streamClientWithBody(io.NopCloser(strings.NewReader(raw)))
		s, err := c.streamRun(t.Context(), agentID, runID, toolStream)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if s.Done || s.Cut != "eof" {
			t.Fatalf("truncated result at EOF: Done=%v Cut=%q Status=%q, want Done=false Cut=\"eof\"", s.Done, s.Cut, s.Status)
		}
	})

	t.Run("oversized result line clipped by maxStreamLine marks bytes cut even if done follows", func(t *testing.T) {
		huge := strings.Repeat("a", maxStreamLine+4096)
		raw := runningHead + fmt.Sprintf("event: result\ndata: {\"status\":\"FINISHED\",\"text\":%q}\n\nevent: done\ndata: {}\n\n", huge)
		c := streamClientWithBody(io.NopCloser(strings.NewReader(raw)))
		s, err := c.streamRun(t.Context(), agentID, runID, streamLimits{
			Total:  5 * time.Second,
			Idle:   2 * time.Second,
			Events: 100,
			Bytes:  2 << 20,
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if s.Done || s.Cut != "bytes" {
			t.Fatalf("oversized result line: Done=%v Cut=%q ResultLen=%d, want Done=false Cut=\"bytes\"", s.Done, s.Cut, len(s.Result))
		}
	})

	t.Run("non-EOF transport read error does not dispatch unterminated done frame", func(t *testing.T) {
		raw := runningHead + "event: done\ndata: {}"
		c := streamClientWithBody(&errAfterReader{
			data: []byte(raw),
			err:  io.ErrUnexpectedEOF,
		})
		s, err := c.streamRun(t.Context(), agentID, runID, toolStream)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if s.Done || s.Cut != "eof" {
			t.Fatalf("transport error with unterminated done: Done=%v Cut=%q, want Done=false Cut=\"eof\"", s.Done, s.Cut)
		}
	})
}

func TestStreamResultCompletionProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		deltas := rapid.IntRange(0, 4).Draw(rt, "deltas")
		// 0: valid result, 1: valid result + done, 2: truncated result at EOF,
		// 3: oversized result line + done, 4: unterminated done + ErrUnexpectedEOF, 5: clean done only
		mode := rapid.IntRange(0, 5).Draw(rt, "mode")
		replyText := rapid.StringMatching(`[a-zA-Z0-9 ]{1,32}`).Draw(rt, "replyText")

		var buf bytes.Buffer
		buf.WriteString("event: status\ndata: {\"status\":\"RUNNING\"}\n\n")
		for i := range deltas {
			fmt.Fprintf(&buf, "event: assistant\ndata: {\"text\":\"chunk-%d \"}\n\n", i)
		}

		var body io.ReadCloser
		switch mode {
		case 0:
			payload, _ := json.Marshal(map[string]string{"status": "FINISHED", "text": replyText})
			fmt.Fprintf(&buf, "event: result\ndata: %s\n\n", payload)
			body = io.NopCloser(bytes.NewReader(buf.Bytes()))
		case 1:
			payload, _ := json.Marshal(map[string]string{"status": "FINISHED", "text": replyText})
			fmt.Fprintf(&buf, "event: result\ndata: %s\n\nevent: done\ndata: {}\n\n", payload)
			body = io.NopCloser(bytes.NewReader(buf.Bytes()))
		case 2:
			payload, _ := json.Marshal(map[string]string{"status": "FINISHED", "text": replyText})
			cutAt := rapid.IntRange(1, len(payload)-1).Draw(rt, "cutAt")
			fmt.Fprintf(&buf, "event: result\ndata: %s", payload[:cutAt])
			body = io.NopCloser(bytes.NewReader(buf.Bytes()))
		case 3:
			oversized := strings.Repeat("x", maxStreamLine+1024)
			fmt.Fprintf(&buf, "event: result\ndata: {\"status\":\"FINISHED\",\"text\":\"%s\"}\n\nevent: done\ndata: {}\n\n", oversized)
			body = io.NopCloser(bytes.NewReader(buf.Bytes()))
		case 4:
			buf.WriteString("event: done\ndata: {}")
			body = &errAfterReader{data: buf.Bytes(), err: errors.New("connection reset")}
		case 5:
			buf.WriteString("event: done\ndata: {}\n\n")
			body = io.NopCloser(bytes.NewReader(buf.Bytes()))
		}

		c := streamClientWithBody(body)
		s, err := c.streamRun(t.Context(), agentID, runID, streamLimits{
			Total:  5 * time.Second,
			Idle:   2 * time.Second,
			Events: 200,
			Bytes:  2 << 20,
		})
		if err != nil {
			rt.Fatalf("unexpected error: %v", err)
		}

		switch mode {
		case 0, 1:
			if !s.Done || s.Cut != "" || s.Status != "FINISHED" || s.Result != replyText {
				rt.Fatalf("valid result mode=%d: got Done=%v Cut=%q Status=%q Result=%q", mode, s.Done, s.Cut, s.Status, s.Result)
			}
		case 2, 4:
			if s.Done || s.Cut != "eof" {
				rt.Fatalf("incomplete stream mode=%d: got Done=%v Cut=%q, want Done=false Cut=\"eof\"", mode, s.Done, s.Cut)
			}
		case 3:
			if s.Done || s.Cut != "bytes" {
				rt.Fatalf("oversized result mode=3: got Done=%v Cut=%q, want Done=false Cut=\"bytes\"", s.Done, s.Cut)
			}
		case 5:
			if !s.Done || s.Cut != "" {
				rt.Fatalf("clean done mode=5: got Done=%v Cut=%q, want Done=true Cut=\"\"", s.Done, s.Cut)
			}
		}
		// Universal invariant: incomplete reads always carry a non-empty Cut reason.
		if !s.Done && s.Cut == "" {
			rt.Fatalf("invariant violation: Done=false with empty Cut (mode=%d)", mode)
		}
		if s.Done && s.Cut != "" {
			rt.Fatalf("invariant violation: Done=true with non-empty Cut=%q (mode=%d)", s.Cut, mode)
		}
	})
}
