package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type stubRoundTrip func(*http.Request) (*http.Response, error)

func (f stubRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func jsonResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func TestWebSocketDialErrorRedactsEndpointSecretsAndHeaders(t *testing.T) {
	t.Run("transport dial error strips URL query credentials", func(t *testing.T) {
		rt := stubRoundTrip(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/callback/ws/endpoint" {
				return jsonResponse(req, http.StatusOK, `{"code":0,"data":{"URL":"ws://127.0.0.1:9/ws/v2?ticket=secret-tok&access_key=k123&service_id=7"}}`), nil
			}
			return nil, &url.Error{Op: req.Method, URL: req.URL.String(), Err: errors.New("dial tcp: connection refused")}
		})
		api := NewClient("cli_1", "sec_1", "feishu").WithHTTP(&http.Client{Transport: rt}).WithBaseURL("http://127.0.0.1:9")
		conn := NewConn(api, nil, nil)
		err := conn.runOnce(context.Background())
		if err == nil {
			t.Fatal("expected dial error")
		}
		msg := err.Error()
		for _, forbidden := range []string{"secret-tok", "k123", "ticket=", "access_key="} {
			if strings.Contains(msg, forbidden) {
				t.Fatalf("dial error leaked %q: %q", forbidden, msg)
			}
		}
		if !strings.Contains(msg, "127.0.0.1") || !strings.Contains(msg, "/ws/v2") {
			t.Fatalf("dial error lost host/path: %q", msg)
		}
	})

	t.Run("runOnce sanitizes handshake response headers", func(t *testing.T) {
		rt := stubRoundTrip(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/callback/ws/endpoint" {
				return jsonResponse(req, http.StatusOK, `{"code":0,"data":{"URL":"ws://127.0.0.1:9/ws/v2?service_id=7&ticket=secret-tok"}}`), nil
			}
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Header: http.Header{
					"Handshake-Status": []string{"514\r\nInjected"},
					"Handshake-Msg":    []string{"retry\x00 wss://u:p@example.com/ws?ticket=secret-tok&access_key=k123 " + strings.Repeat("\u4e2d", 60)},
				},
				Body:    io.NopCloser(strings.NewReader("")),
				Request: req,
			}, nil
		})
		api := NewClient("cli_1", "sec_1", "feishu").WithHTTP(&http.Client{Transport: rt}).WithBaseURL("http://127.0.0.1:9")
		conn := NewConn(api, nil, nil)
		err := conn.runOnce(context.Background())
		if err == nil {
			t.Fatal("expected handshake error")
		}
		msg := err.Error()
		for _, forbidden := range []string{"secret-tok", "k123", "ticket=", "access_key=", "u:p", "\r", "\n", "\x00"} {
			if strings.Contains(msg, forbidden) {
				t.Fatalf("runOnce error leaked %q: %q", forbidden, msg)
			}
		}
		if len(msg) > 400 {
			t.Fatalf("runOnce handshake error not bounded: len=%d %q", len(msg), msg)
		}
	})
}

func TestUnmarshalFrameBoundsHeaderCount(t *testing.T) {
	headers := make([]Header, 1100)
	for i := range headers {
		headers[i] = Header{Key: "k", Value: "v"}
	}
	raw := (&Frame{Method: FrameData, Headers: headers}).Marshal()
	if _, err := UnmarshalFrame(raw); err == nil {
		t.Fatal("UnmarshalFrame accepted an unbounded header list")
	}
	okRaw := (&Frame{Method: FrameData, Headers: []Header{{Key: "type", Value: "event"}, {Key: "sum", Value: "1"}}}).Marshal()
	f, err := UnmarshalFrame(okRaw)
	if err != nil {
		t.Fatalf("valid frame rejected: %v", err)
	}
	if f.Header("type") != "event" || f.Header("sum") != "1" {
		t.Fatalf("unexpected decoded headers: %+v", f.Headers)
	}
}

func TestMeetingActivityPayloadCollectionBounds(t *testing.T) {
	const items = 600
	transcripts := make([]map[string]any, items)
	for i := range transcripts {
		transcripts[i] = map[string]any{"speaker": map[string]any{"name": "S"}, "text": "line"}
	}
	raw, err := json.Marshal(map[string]any{
		"meeting_id":                "mt_bounded",
		"activity_event_type":       "transcript_received",
		"transcript_received_items": transcripts,
	})
	if err != nil {
		t.Fatal(err)
	}
	events, err := ParseMeetingActivityEvents("ev_bounded", raw)
	if err != nil {
		t.Fatalf("ParseMeetingActivityEvents failed: %v", err)
	}
	if len(events) != 512 {
		t.Fatalf("transcript batch size = %d, want 512", len(events))
	}

	mentions := make([]map[string]any, 200)
	for i := range mentions {
		mentions[i] = map[string]any{"name": "M", "open_id": "ou_user"}
	}
	chatRaw, err := json.Marshal(map[string]any{
		"meeting_id":          "mt_bounded",
		"activity_event_type": "chat_received",
		"chat_received_items": []map[string]any{{
			"text":     "hi",
			"msg_id":   "om_1",
			"mentions": mentions,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	chatEvents, err := ParseMeetingActivityEvents("ev_chat", chatRaw)
	if err != nil {
		t.Fatalf("ParseMeetingActivityEvents chat failed: %v", err)
	}
	if len(chatEvents) != 1 {
		t.Fatalf("chat events = %d, want 1", len(chatEvents))
	}
	if n := len(chatEvents[0].Mentions); n != 64 {
		t.Fatalf("mention count = %d, want 64", n)
	}
}
