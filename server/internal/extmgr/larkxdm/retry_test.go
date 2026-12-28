package larkxdm

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func guestIgnored(message string) error {
	return &rpc.Error{Code: assistantwire.CodeGuestIgnored, Message: message}
}

const guestGroupRetryConfig = `{
	"guest_dm_enabled": true, "guest_dm_mode": "all_confirm",
	"guest_dm_allowed_senders": ["visitor"], "guest_groups": ["room"]
}`

// TestGuestRetryAfterLostReceipt reproduces the transport-loss case from #41360: the first receive starts the
// turn and its positive response is lost, so the connector retries the same message id. The retry must recover
// the same acknowledgement and must not start a second assistant turn.
func TestGuestRetryAfterLostReceipt(t *testing.T) {
	h := &phase1Host{raw: json.RawMessage(guestGroupRetryConfig)}
	var m message
	if err := json.Unmarshal(phase1Message("om_retry", "visitor", "room"), &m); err != nil {
		t.Fatal(err)
	}
	m.ChatKind = "group"
	m.Guest.Version = 2
	m.Guest.Trigger = "mention"
	m.TopicRoot = "topic_root"
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}

	s := new(Service)
	if _, err := s.Receive(t.Context(), h, "larkx", raw); err != nil {
		t.Fatalf("first receive: %v", err)
	}
	if got := s.outcome("om_retry"); got != seenAdmitted {
		t.Fatalf("outcome after accept = %q, want admitted", got)
	}

	// The connector discarded the first successful receipt and retries the identical payload.
	handled, err := s.Receive(t.Context(), h, "larkx", raw)
	if !handled || err != nil {
		t.Fatalf("retry after lost receipt: handled=%v err=%v", handled, err)
	}
	if len(h.turns) != 1 {
		t.Fatalf("assistant calls=%d, want exactly 1", len(h.turns))
	}
	if h.turns[0].RequestID != "om_retry" {
		t.Fatalf("recovered turn identity = %q, want original request id", h.turns[0].RequestID)
	}
	if got := s.outcome("om_retry"); got != seenAdmitted {
		t.Fatalf("outcome after retry = %q, want admitted", got)
	}
}

// A topic-gate miss is deliberately silent and stays idempotent across retries: it must not recover a positive
// receipt or start a turn on the duplicate.
func TestGuestIgnoredDuplicateStaysSilent(t *testing.T) {
	h := &phase1Host{raw: json.RawMessage(guestGroupRetryConfig)}
	h.callErr = guestIgnored("topic_miss")
	var m message
	if err := json.Unmarshal(phase1Message("om_miss", "visitor", "room"), &m); err != nil {
		t.Fatal(err)
	}
	m.ChatKind = "group"
	m.Guest.Version = 2
	m.Guest.Trigger = "mention"
	m.TopicRoot = "topic_root"
	raw, _ := json.Marshal(m)

	s := new(Service)
	if _, err := s.Receive(t.Context(), h, "larkx", raw); err == nil {
		t.Fatal("first miss must carry the ignored error")
	}
	if got := s.outcome("om_miss"); got != seenIgnored {
		t.Fatalf("outcome = %q, want ignored", got)
	}
	if _, err := s.Receive(t.Context(), h, "larkx", raw); err == nil {
		t.Fatal("ignored duplicate must stay silent to the connector")
	}
	if len(h.turns) != 1 {
		t.Fatalf("assistant calls=%d, want exactly 1", len(h.turns))
	}
}
