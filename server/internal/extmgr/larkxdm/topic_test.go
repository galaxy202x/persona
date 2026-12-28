package larkxdm

import (
	"encoding/json"
	"testing"
	"time"
)

func TestGuestTopicAdmission(t *testing.T) {
	h := &phase1Host{raw: json.RawMessage(`{"guest_dm_enabled":true,"guest_dm_allowed_senders":["visitor"],"guest_dm_allowed_chats":["private"],"guest_dm_mode":"all_confirm","guest_dm_full_session":true,"guest_dm_readonly_tools":true,"guest_groups":["room"],"guest_topic_allow":"books","guest_topic_deny":"secrets","guest_topic_overrides":[{"sender_id":"visitor","allow":"sports"}]}`)}
	var m message
	if err := json.Unmarshal(phase1Message("req", "visitor", "room"), &m); err != nil {
		t.Fatal(err)
	}
	m.ChatKind = "group"
	m.Guest.Version = 2
	m.Guest.Trigger = "mention"
	m.TopicRoot = "root"
	c := parseConfig(h.raw)
	check := func(want bool) {
		t.Helper()
		if why := admission(c, m); (why == "") != want {
			t.Fatalf("allowed=%v, reason=%q", want, why)
		}
	}
	check(true)
	raw, _ := json.Marshal(m)
	s := new(Service)
	if _, err := s.Receive(t.Context(), h, "larkx", raw); err != nil || len(h.turns) != 1 {
		t.Fatalf("handover %v %d", err, len(h.turns))
	}
	turn := h.turns[0]
	if !turn.Group || !turn.Guarded || turn.FullSession || !turn.ReadOnlyTools || turn.TopicRoot != "root" || turn.TopicAllow != "sports" || turn.TopicDeny != "secrets" || turn.Mode != "all_confirm" {
		t.Fatal("wrong group policy")
	}
	c.policy.Groups = nil
	check(false)
	c.policy.Scope = "all_except"
	check(true)
	c.policy.Excluded = []string{"room"}
	check(false)
	c.policy.Excluded = nil
	m.Guest.Trigger = "agent"
	check(false)
	m.Guest.Trigger = "mention"
	m.TopicRoot = ""
	check(false)
	m.ChatKind = "direct"
	m.Guest.Trigger = "plain"
	c.chats = nil
	check(false)
	c.policy.Plain = true
	check(true)
	m.Guest.Version = 1
	check(false)
}

func TestGuestTopicDuplicate(t *testing.T) {
	s := new(Service)
	now := time.Now()
	if s.Take("one", "message", now, 8, 30) != "" {
		t.Fatal("first delivery blocked")
	}
	s.Done("one")
	if s.Take("one", "message", now, 8, 30) != "duplicate" {
		t.Fatal("duplicate admitted after completion")
	}
}
