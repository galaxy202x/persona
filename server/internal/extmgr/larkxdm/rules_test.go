package larkxdm

import (
	"encoding/json"
	"testing"
)

const scopedSettings = `{"guest_dm_enabled":true,"guest_dm_mode":"all_confirm",
 "guest_dm_full_session":true,"guest_dm_allowed_senders":["A","B","C"],
 "guest_sender_rules":[{"sender_id":"A","dm_plain":true,"group_scope":"all_except","mode":"auto","excluded_groups":["private"],"topic_allow":"science","topic_deny":"scores"},
 {"sender_id":"B","group_scope":"off","dm_plain":"false"}],
 "guest_group_rules":[{"chat_id":"room","allowed_senders":"A, B","mode":"shadow","topic_allow":"books","topic_deny":"sales"},
 {"chat_id":"other","allowed_senders":["B"]},{"chat_id":"closed","mode":"off"}],
 "guest_topic_deny":"names","guest_topic_overrides":[{"sender_id":"A","deny":"addresses"}]}`

func scopedMessage(t *testing.T, sender, chat string, group bool) message {
	t.Helper()
	var m message
	if err := json.Unmarshal(phase1Message("request", sender, chat), &m); err != nil {
		t.Fatal(err)
	}
	m.Guest.Version = 3
	m.Guest.Trigger = "plain"
	if group {
		m.ChatKind = "group"
		m.TopicRoot = "root"
		m.Guest.Trigger = "mention"
	}
	return m
}

func TestScopedGuestHandover(t *testing.T) {
	for _, tc := range []struct {
		sender, chat      string
		group             bool
		mode, allow, deny string
	}{
		{"A", "new", true, "auto", "science", "names\naddresses\nscores"},
		{"A", "room", false, "auto", "science", "names\naddresses\nscores"},
		{"A", "room", true, "shadow", "books", "names\naddresses\nscores\nsales"},
		{"A", "other", true, "", "", ""}, {"A", "closed", true, "", "", ""}, {"A", "private", true, "", "", ""},
		{"B", "room", true, "", "", ""}, {"B", "new", true, "", "", ""}, {"C", "new", true, "", "", ""},
		{"B", "direct", false, "", "", ""}, {"C", "direct", false, "", "", ""}, {"unknown", "new", true, "", "", ""},
	} {
		h := &phase1Host{raw: json.RawMessage(scopedSettings)}
		raw, _ := json.Marshal(scopedMessage(t, tc.sender, tc.chat, tc.group))
		s := new(Service)
		_, err := s.Receive(t.Context(), h, "larkx", raw)
		if tc.mode == "" {
			if err == nil || len(h.turns) != 0 || s.HourlyCount(tc.sender+"/"+tc.chat) != 0 {
				t.Fatalf("failed to reject %+v", tc)
			}
			continue
		}
		if err != nil || len(h.turns) != 1 {
			t.Fatalf("missing turn %+v: %v", tc, err)
		}
		turn := h.turns[0]
		if turn.FullSession || !turn.Guarded || turn.Mode != tc.mode || turn.TopicAllow != tc.allow || turn.TopicDeny != tc.deny {
			t.Fatalf("unexpected policy for %+v", tc)
		}
	}
}

func TestScopedGuestIntersection(t *testing.T) {
	c := parseConfig(json.RawMessage(scopedSettings))
	m := scopedMessage(t, "B", "room", true)
	c.policy.Scope = "all_except"
	m.Guest.Version = 2
	if admission(c, m) == "" {
		t.Fatal("room membership overrode personal off")
	}
	m.Guest.SenderID = "A"
	if admission(c, m) != "" {
		t.Fatal("allowed visitor blocked")
	}
	c.policy.Excluded = []string{"room"}
	if admission(c, m) == "" {
		t.Fatal("global exclusion lost")
	}
	c.policy.Excluded = nil
	c.enabled = false
	if admission(c, m) == "" {
		t.Fatal("disabled")
	}
	c.enabled = true
	c.mode = modeOff
	if admission(c, m) == "" {
		t.Fatal("global off")
	}
	c.mode = modeAuto
	delete(c.senders, "A")
	if admission(c, m) == "" {
		t.Fatal("allowlist bypass")
	}
}

func TestScopedGuestDefaults(t *testing.T) {
	const base = `{"guest_dm_enabled":true,"guest_dm_mode":"auto","guest_dm_plain":true,"guest_dm_allowed_senders":["A"],"guest_topic_deny":"global","guest_topic_overrides":[{"sender_id":"A","deny":"legacy"}]`
	c := parseConfig(json.RawMessage(base + "}"))
	m := scopedMessage(t, "A", "dm", false)
	if admission(c, m) == "" {
		t.Fatal("stale scoped request admitted")
	}
	m.Guest.Version = 2
	if _, deny := c.policy.topics("A"); deny != "legacy" || admission(c, m) != "" {
		t.Fatal("legacy settings changed")
	}
	c = parseConfig(json.RawMessage(base + `,"guest_sender_rules":[{"sender_id":"A","dm_plain":"false","group_scope":"allowlist","groups":"room, second","mode":"all_confirm"}],"guest_group_rules":[{"chat_id":"room","mode":"auto"}]}`))
	if admission(c, m) == "" {
		t.Fatal("plain override ignored")
	}
	m.Guest.Trigger = "agent"
	if admission(c, m) != "" {
		t.Fatal("explicit direct request refused")
	}
	g := scopedMessage(t, "A", "room", true)
	if admission(c, g) != "" || c.forMessage(g).mode != modeConfirm || admission(c, scopedMessage(t, "A", "new", true)) == "" {
		t.Fatal("scope or mode widened")
	}
	c.workspaceEnabled = true
	c.workspaceGrants = []workspaceGrant{{Sender: "A", Chat: "dm", Profile: "example", CodeRead: true, AutoSend: true}}
	if grant, ok := c.workspaceGrant("A", "dm"); !ok || grant.AutoSend {
		t.Fatal("confirmation bypass")
	}
	for _, rows := range []string{`[{"sender_id":"A"},{"sender_id":"A"}]`, `[{"sender_id":"A","mode":"bad"}]`, `[{"sender_id":"A","groups":"room,,other"}]`, `[{"sender_id":"A","dm_plain":null}]`, `[{"sender_id":"A","group_skope":"off"}]`} {
		if admission(parseConfig(json.RawMessage(base+`,"guest_sender_rules":`+rows+"}")), m) == "" {
			t.Fatal(rows)
		}
	}
}

func TestScopedGuestModeMatrix(t *testing.T) {
	// Rows are personal modes, columns are group limits. The global default requires confirmation.
	choices := []string{"inherit", "off", "shadow", "all_confirm", "auto"}
	want := [][]string{
		{modeConfirm, modeOff, modeShadow, modeConfirm, modeConfirm},
		{modeOff, modeOff, modeOff, modeOff, modeOff},
		{modeShadow, modeOff, modeShadow, modeShadow, modeShadow},
		{modeConfirm, modeOff, modeShadow, modeConfirm, modeConfirm},
		{modeAuto, modeOff, modeShadow, modeConfirm, modeAuto},
	}
	for i, person := range choices {
		for j, room := range choices {
			c := parseConfig(json.RawMessage(`{"guest_dm_mode":"all_confirm","guest_sender_rules":[{"sender_id":"A","mode":"` + person + `"}],"guest_group_rules":[{"chat_id":"room","mode":"` + room + `"}]}`))
			if got := c.resolve("A", "room", true).mode; got != want[i][j] {
				t.Fatalf("%s/%s: %s", person, room, got)
			}
		}
	}
	if parseConfig(json.RawMessage(`{"guest_dm_enabled":true,"guest_dm_mode":"auto","guest_group_rules":null}`)).enabled {
		t.Fatal("null erased restrictions")
	}
}
