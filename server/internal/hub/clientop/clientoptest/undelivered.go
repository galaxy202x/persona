package clientoptest

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// OpenRefusal connects the Hub's real send handler and manager bus to a node that returns the given refusal.
type OpenRefusal func(*testing.T, error) (send func(string) *httptest.ResponseRecorder, keeps func() []assistantwire.KeepUndeliveredParams)

// SendAsPrincipal posts a JSON body to the Hub's send handler authenticated as the given device and extension.
type SendAsPrincipal func(device, extension, body string) *httptest.ResponseRecorder

// OpenUndeliveredSend connects the Hub's real send handler and manager bus with optional undelivered_ahead state
// and node refusal, returning a principal-aware sender, recorded keep calls, and node send attempt counter.
type OpenUndeliveredSend func(t *testing.T, ahead bool, refusal error) (SendAsPrincipal, func() []assistantwire.KeepUndeliveredParams, func() int32)

// A connection that drops before the send's result is known is kept too, with the original attempt's start time: the
// manager must look for it in the transcript before trying again, not resend blindly and not leave it only "unknown".
func CheckSendWithUnknownOutcomeIsKeptForLandedCheck(t *testing.T, open OpenRefusal) {
	for _, tc := range []struct {
		name, data, want string
	}{
		{"legacy restart", "", nodeproto.CodeRestarting},
		{"unsent restart", `{"delivered":"none"}`, nodeproto.CodeRestarting},
		{"uncertain restart", `{"delivered":"unknown"}`, assistantwire.CodeDeliveryUnknown},
		{"conflicting restart", `{"delivered":"yes"}`, assistantwire.CodeDeliveryUnknown},
		{"null restart", `{"delivered":null}`, assistantwire.CodeDeliveryUnknown},
		{"numeric restart", `{"delivered":1}`, assistantwire.CodeDeliveryUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			send, keeps := open(t, &rpc.Error{Code: nodeproto.CodeRestarting, Message: "restarting", Data: json.RawMessage(tc.data)})
			for range 2 {
				w := send(`{"text":"isolated message","client_msg_id":"restart-check"}`)
				if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"delivered":"later"`) {
					t.Fatalf("answer: %d %s", w.Code, w.Body)
				}
			}
			got := keeps()
			if len(got) != 1 || got[0].Code != tc.want || got[0].TriedAt.IsZero() != (tc.want == nodeproto.CodeRestarting) {
				t.Fatalf("want one keep with code %s and original attempt time only for reconciliation, got %+v", tc.want, got)
			}
		})
	}
	send, keeps := open(t, &rpc.Error{Code: assistantwire.CodeDeliveryUnknown, Message: "connection lost", Data: json.RawMessage(`{"delivered":"unknown"}`)})
	started := time.Now()
	w := send(`{"text":"check whether this landed","client_msg_id":"keep-unknown"}`)
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"delivered":"later"`) {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	kept := keeps()
	if len(kept) != 1 || kept[0].Code != assistantwire.CodeDeliveryUnknown {
		t.Fatalf("kept %+v, want one delivery_unknown", kept)
	}
	if kept[0].TriedAt.IsZero() || kept[0].TriedAt.Before(started) || time.Since(kept[0].TriedAt) > time.Minute {
		t.Fatalf("first attempt started at %s, want a recent start not before %s", kept[0].TriedAt, started)
	}
}

// Another 409 refusal (here a launcher of another kind) is not a wait: the owner still gets it, and nothing is kept.
func CheckSendRefusedForAnotherReasonIsNotKept(t *testing.T, open OpenRefusal) {
	send, keeps := open(t, &rpc.Error{Code: assistantwire.CodeLauncherOtherKind, Message: "another kind", Data: json.RawMessage(`{"delivered":"none"}`)})
	if w := send(`{"text":"hi","client_msg_id":"keep-other"}`); w.Code != http.StatusConflict {
		t.Fatalf("answer: %d %s, want 409", w.Code, w.Body)
	}
	if kept := keeps(); len(kept) != 0 {
		t.Fatalf("kept %+v", kept)
	}
}

// A conversation whose runtime can no longer read it (404 not_found, reason session_unreadable) fails immediately
// instead of being kept and retried for a day (#17176).
func CheckSendToUnreadableConversationIsNotKept(t *testing.T, open OpenRefusal) {
	const raw = "Failed to read session s1; retry, or load it with session/load"
	send, keeps := open(t, &rpc.Error{
		Code:    proto.CodeNotFound,
		Message: raw,
		Data:    json.RawMessage(`{"delivered":"none","reason":"session_unreadable"}`),
	})
	w := send(`{"text":"hi","client_msg_id":"keep-unreadable"}`)
	if w.Code != http.StatusNotFound {
		t.Fatalf("answer: %d %s, want 404", w.Code, w.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["code"] != proto.CodeNotFound || out["reason"] != proto.NotFoundSessionUnreadable || out["delivered"] != "none" || out["detail"] != raw {
		t.Fatalf("unexpected body: %v", out)
	}
	if kept := keeps(); len(kept) != 0 {
		t.Fatalf("kept %+v", kept)
	}
}

// When the node refuses a send only because background tasks remain running (CodeConversationBusy with
// reason="background_tasks"), the hub forwards the blocker and task details to assistant.keep_undelivered
// and returns the kept message carrying the blocker reason.
func CheckSendRefusedBackgroundTasksForwardsBlockerAndTasksToKept(t *testing.T, open OpenRefusal) {
	started := time.Now().UTC().Add(-12 * time.Minute).Truncate(time.Second)
	rawData, err := json.Marshal(map[string]any{
		"delivered":              "none",
		"reason":                 assistantwire.BusyReasonBackgroundTasks,
		"background_tasks_count": 1,
		"background_tasks": []proto.BlockingBackgroundTask{
			{Description: "sleep 4200", StartedAt: started},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	send, keeps := open(t, &rpc.Error{
		Code:    assistantwire.CodeConversationBusy,
		Message: "This conversation's information categories changed, and 1 background task is still running (sleep 4200).",
		Data:    rawData,
	})
	w := send(`{"text":"ping","client_msg_id":"keep-bg"}`)
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"delivered":"later"`) {
		t.Fatalf("answer: %d %s, want 202 delivered:later", w.Code, w.Body)
	}
	kept := keeps()
	if len(kept) != 1 {
		t.Fatalf("kept %d messages, want 1", len(kept))
	}
	if kept[0].Code != assistantwire.CodeConversationBusy ||
		kept[0].Reason != assistantwire.BusyReasonBackgroundTasks ||
		kept[0].Blocker != proto.UndeliveredBlockerBackgroundTasks ||
		kept[0].BackgroundTasksCount != 1 ||
		len(kept[0].BackgroundTasks) != 1 ||
		kept[0].BackgroundTasks[0].Description != "sleep 4200" ||
		!kept[0].BackgroundTasks[0].StartedAt.Equal(started) {
		t.Fatalf("kept[0] = %+v, want background_tasks blocker and task metadata", kept[0])
	}

	// The same busy code with reason="compacting" (the node compacted while its categories were stale) forwards that
	// reason and no background blocker, so the manager waits for compaction rather than the turn end.
	send2, keeps2 := open(t, &rpc.Error{
		Code:    assistantwire.CodeConversationBusy,
		Message: "refused while compacting",
		Data:    json.RawMessage(`{"delivered":"none","reason":"compacting"}`),
	})
	w = send2(`{"text":"during compact","client_msg_id":"keep-busy-compact"}`)
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"delivered":"later"`) {
		t.Fatalf("compacting answer: %d %s, want 202 delivered:later", w.Code, w.Body)
	}
	kept2 := keeps2()
	if len(kept2) != 1 || kept2[0].Code != assistantwire.CodeConversationBusy ||
		kept2[0].Reason != assistantwire.BusyReasonCompacting || kept2[0].Blocker != "" {
		t.Fatalf("kept2[0] = %+v, want busy refusal with reason=compacting and no background blocker", kept2[0])
	}
}

// CheckLegacyFirstOwnerAuthSend exercises the first send and a replay of its ID across a rolling upgrade.
// An explicit unknown outcome takes priority over the sign-in refusal.
func CheckLegacyFirstOwnerAuthSend(t *testing.T, open OpenRefusal) {
	for _, tc := range []struct{ name, data, wantCode string }{
		{"legacy without delivery metadata", `{"launcher":"agy@work","secret":"private-value"}`, "auth_required"},
		{"none", `{"delivered":"none","launcher":"agy@work","secret":"private-value"}`, "auth_required"},
		{"unknown", `{"delivered":"unknown","launcher":"agy@work","secret":"private-value"}`, assistantwire.CodeDeliveryUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			send, keeps := open(t, &rpc.Error{
				Code: "auth_required", Message: "private-value",
				Data: json.RawMessage(tc.data),
			})
			for range 2 {
				w := send(`{"text":"recover this","client_msg_id":"legacy-id"}`)
				if w.Code != http.StatusAccepted || strings.Contains(w.Body.String(), "private-value") {
					t.Fatalf("answer: %d %s", w.Code, w.Body)
				}
			}
			kept := keeps()
			if len(kept) != 1 || kept[0].Code != tc.wantCode || kept[0].Launcher != "agy@work" ||
				kept[0].Params["text"] != "recover this" || kept[0].Params["client_msg_id"] != "legacy-id" ||
				kept[0].TriedAt.IsZero() == (tc.wantCode == assistantwire.CodeDeliveryUnknown) || strings.Contains(kept[0].Error, "private-value") {
				t.Fatalf("expected one sanitized keep request with code %q, got %+v", tc.wantCode, kept)
			}
		})
	}
}

// CheckSendBehindAndMigrateKept verifies both FIFO queuing behind older kept messages and that an owner device's
// explicit native sign-in migration control (`migrate_auth_mode`) survives every kept-message retention path while
// non-owner or invalid callers remain refused fail-closed without keeping anything.
func CheckSendBehindAndMigrateKept(t *testing.T, open OpenUndeliveredSend) {
	t.Run("plain send behind kept messages", func(t *testing.T) {
		send, keeps, tries := open(t, true, nil)
		if w := send("", "", `{"text":"second","client_msg_id":"keep-2"}`); w.Code != http.StatusAccepted {
			t.Fatalf("answer: %d %s", w.Code, w.Body)
		}
		if kept := keeps(); len(kept) != 1 || kept[0].Code != assistantwire.CodeUndeliveredAhead || tries() != 0 {
			t.Fatalf("kept %+v, tries %d", kept, tries())
		}
	})

	for _, tc := range []struct {
		name     string
		ahead    bool
		refusal  error
		rawMode  string
		wantMode string
		wantCode string
	}{
		{
			name:     "undelivered_ahead preserves canonical gemini-api-key",
			ahead:    true,
			rawMode:  " GEMINI-API-KEY ",
			wantMode: proto.AgyAuthModeGeminiAPIKey,
			wantCode: assistantwire.CodeUndeliveredAhead,
		},
		{
			name:     "conversation_busy preserves canonical oauth",
			refusal:  &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "busy"},
			rawMode:  " OAuth ",
			wantMode: proto.AgyAuthModeOAuth,
			wantCode: assistantwire.CodeConversationBusy,
		},
		{
			name:     "conversation_compacting preserves migrate_auth_mode",
			refusal:  &rpc.Error{Code: assistantwire.CodeConversationCompacting, Message: "compacting"},
			rawMode:  proto.AgyAuthModeGeminiAPIKey,
			wantMode: proto.AgyAuthModeGeminiAPIKey,
			wantCode: assistantwire.CodeConversationCompacting,
		},
		{
			name:     "node 5xx failure preserves migrate_auth_mode",
			refusal:  errors.New("launcher did not start in time"),
			rawMode:  proto.AgyAuthModeGeminiAPIKey,
			wantMode: proto.AgyAuthModeGeminiAPIKey,
		},
		{
			name:     "delivery_unknown preserves migrate_auth_mode and tried_at",
			refusal:  &rpc.Error{Code: assistantwire.CodeDeliveryUnknown, Message: "lost", Data: json.RawMessage(`{"delivered":"unknown"}`)},
			rawMode:  proto.AgyAuthModeGeminiAPIKey,
			wantMode: proto.AgyAuthModeGeminiAPIKey,
			wantCode: assistantwire.CodeDeliveryUnknown,
		},
		{
			name:     "agy_not_logged_in preserves migrate_auth_mode",
			refusal:  &rpc.Error{Code: proto.CodeAgyNotLoggedIn, Message: "sign in", Data: json.RawMessage(`{"delivered":"none","launcher":"agy"}`)},
			rawMode:  proto.AgyAuthModeOAuth,
			wantMode: proto.AgyAuthModeOAuth,
			wantCode: proto.CodeAgyNotLoggedIn,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			send, keeps, _ := open(t, tc.ahead, tc.refusal)
			w := send("dev_owner", "", `{"text":"switch and resume","client_msg_id":"mig-1","migrate_auth_mode":"`+tc.rawMode+`"}`)
			if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"delivered":"later"`) {
				t.Fatalf("answer: %d %s, want 202 delivered:later", w.Code, w.Body)
			}
			kept := keeps()
			if len(kept) != 1 {
				t.Fatalf("kept %d messages, want 1: %+v", len(kept), kept)
			}
			if !kept[0].Human {
				t.Fatalf("kept[0].Human = false, want true for owner device")
			}
			if tc.wantCode != "" && kept[0].Code != tc.wantCode {
				t.Fatalf("kept[0].Code = %q, want %q", kept[0].Code, tc.wantCode)
			}
			if got := kept[0].Params["migrate_auth_mode"]; got != tc.wantMode {
				t.Fatalf("kept[0].Params[migrate_auth_mode] = %#v, want %q", got, tc.wantMode)
			}
			if tc.wantCode == assistantwire.CodeDeliveryUnknown && kept[0].TriedAt.IsZero() {
				t.Fatalf("delivery_unknown kept entry missing TriedAt: %+v", kept[0])
			}
		})
	}

	t.Run("non-owner and invalid migrate_auth_mode fail closed without keeping", func(t *testing.T) {
		send, keeps, tries := open(t, true, &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "busy"})
		if w := send("", "", `{"text":"hi","client_msg_id":"m-hub","migrate_auth_mode":"gemini-api-key"}`); w.Code != http.StatusForbidden {
			t.Fatalf("master token status=%d body=%s, want 403", w.Code, w.Body)
		}
		if w := send("ext_dev", "ext-1", `{"text":"hi","client_msg_id":"m-ext","migrate_auth_mode":"gemini-api-key"}`); w.Code != http.StatusForbidden {
			t.Fatalf("extension status=%d body=%s, want 403", w.Code, w.Body)
		}
		if w := send("dev_owner", "", `{"text":"hi","client_msg_id":"m-bad","migrate_auth_mode":"bogus"}`); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid mode status=%d body=%s, want 400", w.Code, w.Body)
		}
		if len(keeps()) != 0 || tries() != 0 {
			t.Fatalf("disallowed sends must not keep or hit node: keeps=%d tries=%d", len(keeps()), tries())
		}
	})
}
