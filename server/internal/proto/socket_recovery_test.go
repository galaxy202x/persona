package proto

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"
	"testing"
)

func TestSocketRecoveryCodeForEachFrameType(t *testing.T) {
	for frameType, want := range map[string]SocketRecoveryCode{
		"items": SocketItemsPageRequired, "item_delta": SocketItemsPageRequired, "delta": SocketItemsPageRequired, "revs": SocketItemsPageRequired,
		"machines": SocketSessionsPageRequired, "sessions": SocketSessionsPageRequired, "sessions_delta": SocketSessionsPageRequired,
		"sessions_list": SocketSessionsPageRequired, "session": SocketSessionsPageRequired,
		"hello": SocketHelloTooLarge, "terminal": SocketFrameUnavailable, "": SocketFrameUnavailable,
	} {
		if got := SocketRecoveryCodeFor(frameType); got != want {
			t.Errorf("%q: got %s, want %s", frameType, got, want)
		}
	}
}

func TestSocketRecoveryHintWireFields(t *testing.T) {
	padding := bytes.Repeat([]byte(" "), SocketFrameBytes)
	for _, tc := range []struct {
		name, frame, code string
		fields            map[string]any
	}{
		{"items", `{"type":"items","machine_id":"m","session_id":"s","event_seq":51}`, "ws_items_page_required", map[string]any{"machine_id": "m", "session_id": "s", "event_seq": 51.0}},
		{"sessions", `{"type":"sessions_list","machine_id":"m","session_id":"` + strings.Repeat("s", 4097) + `"}`, "ws_sessions_page_required", map[string]any{"machine_id": "m"}},
		{"hello", `{"type":"hello","event_seq":-1}`, "ws_hello_too_large", nil},
		{"unknown", `{"type":"future","machine_id":"` + strings.Repeat("m", 1025) + `","session_id":"s"}`, "ws_frame_unavailable", nil},
		{"no machine", `{"type":"delta","session_id":"s"}`, "ws_items_page_required", nil},
		{"malformed", `{"type":"items","machine_id":"m","event_seq":"invalid"}`, "ws_frame_unavailable", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := append(padding, tc.frame...)
			want := map[string]any{"type": "error", "code": tc.code, "retryable": false}
			maps.Copy(want, tc.fields)
			var got map[string]any
			if err := json.Unmarshal(BoundedSocketFrame(frame, true), &got); err != nil || !maps.Equal(got, want) {
				t.Fatalf("got %v (%v), want %v", got, err, want)
			}
			if !bytes.Equal(BoundedSocketFrame(frame, false), frame) {
				t.Fatal("legacy socket changed the original frame")
			}
		})
	}
}
