package clientop

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestKeepableConflictAndLauncher(t *testing.T) {
	p := map[string]any{"text": "hi", "visitor": true, "Visitor": true}
	StripReservedSendFields(p)
	if _, has := p["visitor"]; has || p["Visitor"] != nil || p["text"] != "hi" {
		t.Fatalf("StripReservedSendFields did not strip visitor: %+v", p)
	}
	for _, code := range []string{
		assistantwire.CodeConversationBusy,
		assistantwire.CodeConversationCompacting,
		"node_restarting", "runtime_away", "handover",
		proto.CodeAgyNotLoggedIn,
		"auth_required", // Older Antigravity nodes still send this code.
	} {
		if !KeepableConflictCode(http.StatusConflict, code) {
			t.Fatalf("KeepableConflictCode(409, %q) = false, want true", code)
		}
		if KeepableConflictCode(http.StatusBadRequest, code) {
			t.Fatalf("KeepableConflictCode(400, %q) = true, want false", code)
		}
	}
	if KeepableConflictCode(http.StatusConflict, "not_found") {
		t.Fatal("KeepableConflictCode(409, not_found) = true, want false")
	}
	if got := KeepLauncher([]byte(`{"code":"agy_not_logged_in","launcher":"agy@work"}`), map[string]any{"launcher": "agy"}); got != "agy@work" {
		t.Fatalf("KeepLauncher error-body precedence = %q, want agy@work", got)
	}
	if got := KeepLauncher([]byte(`{"code":"agy_not_logged_in"}`), map[string]any{"launcher": "agy"}); got != "agy" {
		t.Fatalf("KeepLauncher message fallback = %q, want agy", got)
	}
	if got := KeepLauncher(nil, nil); got != "" {
		t.Fatalf("KeepLauncher empty = %q, want empty", got)
	}
	reason, blocker, tasks, count := ParseBusyRefusal(assistantwire.CodeConversationBusy,
		[]byte(`{"reason":"background_tasks","background_tasks":[{"id":"t1","description":"build"}],"background_tasks_count":2}`))
	if reason != assistantwire.BusyReasonBackgroundTasks || blocker != proto.UndeliveredBlockerBackgroundTasks || len(tasks) != 1 || count != 2 {
		t.Fatalf("ParseBusyRefusal = (%q, %q, %d, %d), want background_tasks blocker with 1 task and count 2", reason, blocker, len(tasks), count)
	}
	reason, blocker, tasks, count = ParseBusyRefusal(assistantwire.CodeConversationBusy, []byte(`{"reason":"compacting"}`))
	if reason != assistantwire.BusyReasonCompacting || blocker != "" || len(tasks) != 0 || count != 0 {
		t.Fatalf("ParseBusyRefusal(compacting) = (%q, %q, %d, %d), want reason only", reason, blocker, len(tasks), count)
	}
	if reason, blocker, _, _ = ParseBusyRefusal(assistantwire.CodeConversationCompacting, []byte(`{"reason":"compacting"}`)); reason != "" || blocker != "" {
		t.Fatalf("ParseBusyRefusal must ignore non-busy codes, got %q %q", reason, blocker)
	}
}

func TestSendWait(t *testing.T) {
	if switchSendWait < 8*time.Minute {
		t.Errorf("the hub waits %v, less than the node's checks (1 min), handoff and switch to the other engine (5½ min) with a margin", switchSendWait)
	}
	for _, tc := range []struct {
		p    map[string]any
		s    proto.Session
		want time.Duration
	}{
		{map[string]any{"text": "hi"}, proto.Session{Status: proto.StatusIdle}, 90 * time.Second},
		{map[string]any{"text": "hi"}, proto.Session{Status: proto.StatusOffline}, 5 * time.Minute},
		{map[string]any{"text": "continue"}, proto.Session{Agent: "claude", Status: proto.StatusIdle, PaneID: "p1"}, proto.LauncherRefreshSendWait},
		{map[string]any{"text": "continue"}, proto.Session{Agent: "codex", Status: proto.StatusIdle, PaneID: "p1"}, 90 * time.Second},
		// a switch picked a moment ago, not on the cached row yet: the request says so
		{map[string]any{"text": "hi", "apply_switch": true}, proto.Session{Status: proto.StatusIdle}, switchSendWait},
	} {
		if got := SendWait(tc.p, tc.s); got != tc.want {
			t.Errorf("SendWait(%v, %s) = %v, want %v", tc.p, tc.s.Status, got, tc.want)
		}
	}
}

func TestConvergeSendResult(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		body          string
		wantState     proto.MessageSendStatus
		wantForget    bool
		wantDelivered string
	}{
		{"delivered", http.StatusOK, `{}`, proto.MessageSendDelivered, false, ""},
		{"kept", http.StatusAccepted, `{"delivered":"later"}`, proto.MessageSendKept, false, "later"},
		{"confirmed none", http.StatusServiceUnavailable, `{"code":"receipt_unavailable","delivered":"none"}`, proto.MessageSendFailed, true, "none"},
		{"conflict refusal", http.StatusConflict, `{"code":"runtime_error","error":"paused"}`, proto.MessageSendFailed, true, ""},
		{"explicit unknown", http.StatusBadGateway, `{"code":"timeout","delivered":"unknown"}`, proto.MessageSendUnknown, false, "unknown"},
		{"yes with error stays unknown", http.StatusConflict, `{"delivered":"yes"}`, proto.MessageSendUnknown, false, "yes"},
		{"504 timeout without delivered converges unknown", http.StatusGatewayTimeout, `{"code":"timeout","error":"deadline exceeded"}`, proto.MessageSendUnknown, false, "unknown"},
		{"503 without delivered converges unknown", http.StatusServiceUnavailable, `{"error":"service unavailable"}`, proto.MessageSendUnknown, false, "unknown"},
		{"502 without delivered converges unknown", http.StatusBadGateway, `{"code":"node_unreachable"}`, proto.MessageSendUnknown, false, "unknown"},
		{"408 request timeout converges unknown", http.StatusRequestTimeout, `{"code":"timeout"}`, proto.MessageSendUnknown, false, "unknown"},
		{"500 non-json converges unknown", http.StatusInternalServerError, ``, proto.MessageSendUnknown, false, "unknown"},
		{"500 empty delivered string converges unknown", http.StatusInternalServerError, `{"code":"timeout","delivered":""}`, proto.MessageSendUnknown, false, "unknown"},
		{"502 null delivered converges unknown", http.StatusBadGateway, `{"code":"node_unreachable","delivered":null}`, proto.MessageSendUnknown, false, "unknown"},
		{"503 existing non-empty delivered preserved", http.StatusServiceUnavailable, `{"code":"error","delivered":"later"}`, proto.MessageSendUnknown, false, "later"},
		{"500 case-variant Delivered key converges unknown", http.StatusInternalServerError, `{"code":"timeout","Delivered":""}`, proto.MessageSendUnknown, false, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, outBody, forget := ConvergeSendResult(tc.status, []byte(tc.body))
			if state != tc.wantState || forget != tc.wantForget {
				t.Fatalf("ConvergeSendResult(%d, %s) = (%q, forget=%v), want (%q, forget=%v)",
					tc.status, tc.body, state, forget, tc.wantState, tc.wantForget)
			}
			var decoded struct {
				Delivered string `json:"delivered"`
			}
			_ = json.Unmarshal(outBody, &decoded)
			if decoded.Delivered != tc.wantDelivered {
				t.Fatalf("ConvergeSendResult(%d, %s) body delivered = %q (body=%s), want %q",
					tc.status, tc.body, decoded.Delivered, string(outBody), tc.wantDelivered)
			}
			if tc.wantDelivered == "unknown" && strings.Contains(string(outBody), `"Delivered"`) {
				t.Fatalf("ConvergeSendResult(%d, %s) retained duplicate case-variant Delivered key: %s",
					tc.status, tc.body, string(outBody))
			}
		})
	}
}

func TestSentSession(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusOK, `{"ok":true,"session":{"session_id":"thread-1","agent":"codex"}}` + "\n", "thread-1"}, // a waiting Codex's thread
		{http.StatusOK, `{"ok":true}`, ""},                          // no thread named (two began with the message)
		{http.StatusOK, `{"ok":true,"session":{}}`, ""},             // none named
		{http.StatusOK, `not json`, ""},                             // unreadable
		{http.StatusConflict, `{"session":{"session_id":"x"}}`, ""}, // not delivered
	} {
		got, ok := SentSession(c.status, []byte(c.body))
		if ok != (c.want != "") || got.SessionID != c.want {
			t.Errorf("SentSession(%d, %s) = %q %v, want %q", c.status, c.body, got.SessionID, ok, c.want)
		}
	}
}

func TestSendOutcomeDispatchBoundary(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{rpc.NotSent(context.DeadlineExceeded), ""},
		{rpc.ErrNotWritten, ""},
		{context.DeadlineExceeded, db.SendStateUnknown},
		{rpc.NotSent(rpc.ErrDropped), db.SendStateUnknown},
		{rpc.NotSent(&rpc.Error{Data: json.RawMessage(`{"delivered":"unknown"}`)}), db.SendStateUnknown},
		{rpc.NotSent(&rpc.Error{Code: rpc.CodeLimitExceeded, Data: json.RawMessage(`{"delivered":"none","not_dispatched":true}`)}), ""},
		{&rpc.Error{Code: rpc.CodeLimitExceeded, Message: "rpc: outgoing reply is too large"}, db.SendStateUnknown},
		{&rpc.Error{Code: devicewire.CodeHeld, Data: json.RawMessage(`{"delivered":"later"}`)}, ""},
		{&rpc.Error{Code: devicewire.CodeHeld, Data: json.RawMessage(`{"delivered":"unknown"}`)}, db.SendStateUnknown},
		{&rpc.Error{Code: devicewire.CodeNodeClosed, Message: "closed"}, ""},
		{&rpc.Error{Code: devicewire.CodeNodeClosed, Message: "closed", Data: json.RawMessage(`{"reason":"eof"}`)}, ""},
		{&rpc.Error{Code: devicewire.CodeNodeClosed, Message: "closed", Data: json.RawMessage(`{"delivered":"unknown"}`)}, db.SendStateUnknown},
		{&rpc.Error{Code: "busy", Data: json.RawMessage(`{"queued":true}`)}, db.SendStateUnknown},
		{&rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":"yes"}`)}, db.SendStateUnknown},
		{&rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":""}`)}, db.SendStateUnknown},
		{&rpc.Error{Code: "busy", Data: json.RawMessage("   ")}, db.SendStateUnknown},
		{&rpc.Error{Code: "busy", Data: json.RawMessage("null")}, db.SendStateUnknown},
		{&rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":"no\u006ee"}`)}, db.SendStateUnknown},
		{&rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":null}`)}, db.SendStateUnknown},
		{&rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":1}`)}, db.SendStateUnknown},
		{&rpc.Error{Code: assistantwire.CodeChannelSendInDoubt}, db.SendStateUnknown},
		{&rpc.Error{Code: assistantwire.CodeChannelStartEpoch}, db.SendStateUnknown},
		{&rpc.Error{Code: assistantwire.CodeDeliveryUnknown}, db.SendStateUnknown},
		{&rpc.Error{Code: proto.CodeStartOutcomeUnknown}, db.SendStateUnknown},
		{&rpc.Error{Code: proto.CodeEchoUnconfirmed}, db.SendStateUnknown},
	} {
		if got := SendOutcome(tc.err); got != tc.want {
			t.Errorf("%v: got %q, want %q", tc.err, got, tc.want)
		}
	}
}
