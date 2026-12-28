package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// streamLimits bound one read of GET /v1/agents/{id}/runs/{runId}/stream. The run stream replays the run from its start
// and closes after done; while the run is still going it stays open, so the read stops at the first of: done, end of
// stream, total time, idle time (no byte), event count or byte count. The agent-wide /v1/agents/{id}/stream never
// closes on its own and is never used.
type streamLimits struct {
	Total, Idle time.Duration
	Events      int
	Bytes       int64
}

var (
	toolStream = streamLimits{Total: 8 * time.Second, Idle: 2 * time.Second, Events: 4000, Bytes: 2 << 20}
	pageStream = streamLimits{Total: 4 * time.Second, Idle: 1500 * time.Millisecond, Events: 2000, Bytes: 1 << 20}
)

const maxStreamLine = 256 << 10

// streamMessage is one entry of the reconstructed conversation: consecutive assistant deltas joined into one message,
// and one line per tool call (updated in place as the call completes).
type streamMessage struct {
	Kind   string // "assistant", "tool" or "error"
	Text   string
	callID string
}

// streamRead is what one bounded read of a run stream saw.
type streamRead struct {
	Messages []streamMessage
	Status   string // the latest status or result status
	Result   string // result.text, the final assistant reply
	Git      *runGit
	Done     bool   // done or result arrived
	Cut      string // why the read stopped early: "time", "idle", "events", "bytes" or "eof" (closed without done)
	Events   int
}

// streamRun reads the run's SSE stream within lim. An HTTP error before the stream starts is returned as an error;
// once events flow, an interruption only sets Cut, and what was read is kept, except that caller cancellation always
// propagates.
func (c *client) streamRun(parentCtx context.Context, id, runID string, lim streamLimits) (streamRead, error) {
	var out streamRead
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if err := parentCtx.Err(); err != nil {
		return out, err
	}
	if lim.Total <= 0 {
		lim.Total = toolStream.Total
	}
	if lim.Idle <= 0 {
		lim.Idle = toolStream.Idle
	}
	if lim.Events <= 0 {
		lim.Events = toolStream.Events
	}
	if lim.Bytes <= 0 {
		lim.Bytes = toolStream.Bytes
	}
	streamCtx, cancel := context.WithTimeout(parentCtx, lim.Total)
	defer cancel()
	res, err := c.send(streamCtx, http.MethodGet, runPath(id, runID, "/stream"), nil, nil, "text/event-stream")
	if err != nil {
		if perr := parentCtx.Err(); perr != nil {
			return out, perr
		}
		if streamCtx.Err() != nil && !errors.Is(err, errRedirect) {
			return out, errStreamSilent
		}
		return out, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		data, rerr := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		if rerr != nil {
			if perr := parentCtx.Err(); perr != nil {
				return out, perr
			}
		}
		return out, c.statusError(res.StatusCode, data)
	}
	var mu sync.Mutex
	idled := false
	// Start the idle timer only after response headers arrive.
	idle := time.AfterFunc(lim.Idle, func() {
		mu.Lock()
		idled = true
		mu.Unlock()
		cancel()
	})
	defer idle.Stop()
	counted := &countingReader{
		r:   res.Body,
		max: lim.Bytes,
		touch: func() {
			mu.Lock()
			already := idled
			mu.Unlock()
			if !already {
				idle.Reset(lim.Idle)
			}
		},
	}
	r := bufio.NewReaderSize(counted, 32<<10)
	var event string
	var data strings.Builder
	eventTruncated := false
	dispatch := func() {
		if event == "" && data.Len() == 0 {
			eventTruncated = false
			return
		}
		out.Events++
		if event == "result" && eventTruncated {
			out.Cut = "bytes"
			event = ""
			data.Reset()
			eventTruncated = false
			return
		}
		out.applyWithRedact(event, data.String(), c.redact)
		event = ""
		data.Reset()
		eventTruncated = false
	}
	for !out.Done && out.Cut == "" {
		if out.Events >= lim.Events {
			out.Cut = "events"
			break
		}
		line, truncated, err := readLine(r)
		if err != nil {
			if perr := parentCtx.Err(); perr != nil {
				return out, perr
			}
			mu.Lock()
			wasIdle := idled
			mu.Unlock()
			switch {
			case counted.over:
				out.Cut = "bytes"
			case wasIdle:
				out.Cut = "idle"
			case streamCtx.Err() != nil:
				out.Cut = "time"
			default:
				if errors.Is(err, io.EOF) {
					dispatch()
				}
				if !out.Done && out.Cut == "" {
					out.Cut = "eof"
				}
			}
			break
		}
		switch {
		case line == "":
			dispatch()
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			if truncated {
				eventTruncated = true
			}
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			if truncated {
				eventTruncated = true
			}
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	return out, nil
}

var errStreamSilent = errors.New("the run stream did not answer in time")

// readLine reads one line without its end; a line longer than maxStreamLine is cut and the rest skipped.
func readLine(r *bufio.Reader) (string, bool, error) {
	var b strings.Builder
	truncated := false
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return "", false, err
		}
		if b.Len() < maxStreamLine {
			take := min(len(chunk), maxStreamLine-b.Len())
			b.Write(chunk[:take])
			if take < len(chunk) {
				truncated = true
			}
		} else if len(chunk) > 0 {
			truncated = true
		}
		if !isPrefix {
			return b.String(), truncated, nil
		}
	}
}

type countingReader struct {
	r     io.Reader
	n     int64
	max   int64
	over  bool
	touch func()
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.over {
		return 0, io.EOF
	}
	if c.n >= c.max {
		var probe [1]byte
		n, err := c.r.Read(probe[:])
		if n > 0 {
			c.over = true
			return 0, io.EOF
		}
		if err != nil {
			return 0, err
		}
		return 0, nil
	}
	if int64(len(p)) > c.max-c.n {
		p = p[:c.max-c.n]
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	if n > 0 {
		c.touch()
	}
	return n, err
}

// apply folds one event into the read. Unknown events, heartbeat, thinking and interaction_update are skipped.
func (s *streamRead) apply(event, data string) {
	s.applyWithRedact(event, data, nil)
}

func (s *streamRead) applyWithRedact(event, data string, redact func(string) string) {
	switch event {
	case "status":
		var v struct{ Status string }
		if json.Unmarshal([]byte(data), &v) == nil && v.Status != "" {
			s.Status = v.Status
		}
	case "assistant":
		var v struct{ Text string }
		if json.Unmarshal([]byte(data), &v) != nil || v.Text == "" {
			return
		}
		const maxAssistantMsg = 64 << 10
		if n := len(s.Messages); n > 0 && s.Messages[n-1].Kind == "assistant" {
			if len(s.Messages[n-1].Text) < maxAssistantMsg {
				s.Messages[n-1].Text = clipBytesUTF8(s.Messages[n-1].Text+v.Text, maxAssistantMsg)
			}
			return
		}
		s.Messages = append(s.Messages, streamMessage{Kind: "assistant", Text: clipBytesUTF8(v.Text, maxAssistantMsg)})
	case "tool_call":
		var v struct {
			CallID string `json:"callId"`
			Name   string `json:"name"`
			Status string `json:"status"`
		}
		if json.Unmarshal([]byte(data), &v) != nil || v.Name == "" {
			return
		}
		text := clipText(oneLine(v.Name), 80) + " (" + clipText(oneLine(v.Status), 20) + ")"
		for i := len(s.Messages) - 1; i >= 0 && v.CallID != ""; i-- {
			if s.Messages[i].Kind == "tool" && s.Messages[i].callID == v.CallID {
				s.Messages[i].Text = text
				return
			}
		}
		s.Messages = append(s.Messages, streamMessage{Kind: "tool", Text: text, callID: v.CallID})
	case "result":
		var v struct {
			Status string  `json:"status"`
			Text   string  `json:"text"`
			Git    *runGit `json:"git"`
		}
		if json.Unmarshal([]byte(data), &v) == nil {
			if v.Status != "" {
				s.Status = v.Status
			}
			s.Result, s.Git = v.Text, v.Git
			s.Done = true
		}
	case "error":
		var v struct{ Code, Message string }
		if json.Unmarshal([]byte(data), &v) == nil {
			code := oneLine(v.Code)
			msg := oneLine(v.Message)
			var text string
			switch {
			case code != "" && msg != "":
				text = code + ": " + msg
			case code != "":
				text = code
			case msg != "":
				text = msg
			}
			if text != "" {
				if redact != nil {
					text = redact(text)
				}
				s.Messages = append(s.Messages, streamMessage{Kind: "error", Text: clipText(text, 500)})
			}
		}
	case "done":
		s.Done = true
	}
	if len(s.Messages) > 2000 {
		s.Messages = append([]streamMessage(nil), s.Messages[len(s.Messages)-1000:]...)
	}
}
