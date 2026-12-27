package larkmeetingwire

import (
	"encoding/json"
	"testing"
)

func TestLarkMeetingJoinErrorManualRedirectJSON(t *testing.T) {
	want := LarkMeetingJoinError{
		Message:      "Add the callback URL in the Feishu console, then open the authorize page.",
		Code:         LarkMeetingJoinErrorCodeLarkCalendarGrantUnavailable,
		Manual:       true,
		RedirectUri:  "https://hub.example.com/lark-oauth",
		ConsoleURL:   "https://console.example.com/app/cli_test/safe",
		AuthorizeURL: "https://authorize.example.com/oauth/authorize?state=secret-state",
	}

	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("unmarshal keys: %v", err)
	}
	for _, key := range []string{"error", "code", "manual", "redirect_uri", "console_url", "authorize_url"} {
		if _, ok := keys[key]; !ok {
			t.Fatalf("encoded body %s misses %q", raw, key)
		}
	}

	var got LarkMeetingJoinError
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got != want {
		t.Fatalf("round trip = %+v, want %+v", got, want)
	}
}

func TestLarkMeetingJoinErrorOmitsManualRedirectFields(t *testing.T) {
	raw, err := json.Marshal(LarkMeetingJoinError{
		Message: "the authorization is not offered here",
		Code:    LarkMeetingJoinErrorCodeLarkCalendarGrantUnavailable,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("unmarshal keys: %v", err)
	}
	for _, key := range []string{"manual", "redirect_uri", "console_url", "authorize_url"} {
		if _, ok := keys[key]; ok {
			t.Fatalf("zero-value %q must be omitted, got body %s", key, raw)
		}
	}

	var got LarkMeetingJoinError
	if err := json.Unmarshal([]byte(`{"error":"the authorization is not offered here","code":"lark_calendar_grant_unavailable"}`), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Manual || got.RedirectUri != "" || got.ConsoleURL != "" || got.AuthorizeURL != "" {
		t.Fatalf("optional fields decoded non-zero from absent JSON: %+v", got)
	}
}
