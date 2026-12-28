package larkxdm

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type phase1Host struct {
	raw      json.RawMessage
	turns    []assistantwire.LarkxDMGuestTurn
	auditN   int
	callErr  error
	auditLog []auditCall
}

type auditCall struct {
	action string
	reason string
}

func (h *phase1Host) ConfigRaw() json.RawMessage { return h.raw }
func (h *phase1Host) Audit(action, reason string, _ map[string]any) {
	h.auditN++
	h.auditLog = append(h.auditLog, auditCall{action: action, reason: reason})
}
func (h *phase1Host) CallAssistant(_ context.Context, turn assistantwire.LarkxDMGuestTurn) error {
	h.turns = append(h.turns, turn)
	return h.callErr
}

func phase1Message(id, sender, chat string) json.RawMessage {
	return json.RawMessage(`{"id":"` + id + `","text":"首页数据到哪天","chat_id":"` + chat +
		`","chat_kind":"direct","owner":false,"guest":{"version":1,"sender_id":"` + sender +
		`","chat_id":"` + chat + `","trigger":"agent","request_id":"` + id + `"}}`)
}

func TestReceivePhaseOneTurnCarriesRulesTogglesAndSummarySlugs(t *testing.T) {
	raw := json.RawMessage(`{
		"guest_dm_enabled": true, "guest_dm_mode": "auto",
		"guest_dm_allowed_senders": ["u1"], "guest_dm_allowed_chats": ["oc1"],
		"guest_dm_project_summaries": ["p1", "p2"], "guest_dm_topic_summaries": ["t1"],
		"guest_dm_owner_note": "GLOBAL",
		"guest_dm_readonly_tools": true, "guest_dm_review": "rules",
		"guest_dm_visitor_rules": [{"sender_id":"u1","chat_id":"oc1","rules":"VISITOR RULE"}]
	}`)
	h := &phase1Host{raw: raw}
	var s Service
	if _, err := s.Receive(context.Background(), h, "larkx", phase1Message("om_1", "u1", "oc1")); err != nil {
		t.Fatal(err)
	}
	if len(h.turns) != 1 {
		t.Fatalf("turns = %d", len(h.turns))
	}
	turn := h.turns[0]
	if turn.VisitorRules != "VISITOR RULE" {
		t.Fatalf("visitor rules = %q", turn.VisitorRules)
	}
	if !turn.ReadOnlyTools || turn.Review != "rules" {
		t.Fatalf("readonly/review not carried: %+v", turn)
	}
	if !slices.Equal(turn.ProjectSlugs, []string{"p1", "p2"}) {
		t.Fatalf("ProjectSlugs = %v, want [p1 p2]", turn.ProjectSlugs)
	}
	if !slices.Equal(turn.TopicSlugs, []string{"t1"}) {
		t.Fatalf("TopicSlugs = %v, want [t1]", turn.TopicSlugs)
	}
	if turn.OwnerNote != "GLOBAL" {
		t.Fatalf("global note should still be passed for fallback: %q", turn.OwnerNote)
	}
}

func TestReceiveEmptySummaryConfigLeavesSlugsEmpty(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{
			name: "omitted",
			raw: `{
				"guest_dm_enabled": true, "guest_dm_mode": "auto",
				"guest_dm_allowed_senders": ["u1"], "guest_dm_allowed_chats": ["oc1"]
			}`,
		},
		{
			name: "empty and whitespace only",
			raw: `{
				"guest_dm_enabled": true, "guest_dm_mode": "auto",
				"guest_dm_allowed_senders": ["u1"], "guest_dm_allowed_chats": ["oc1"],
				"guest_dm_project_summaries": ["", "   "], "guest_dm_topic_summaries": []
			}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &phase1Host{raw: json.RawMessage(tc.raw)}
			var s Service
			if _, err := s.Receive(context.Background(), h, "larkx", phase1Message("om_empty", "u1", "oc1")); err != nil {
				t.Fatal(err)
			}
			if len(h.turns) != 1 {
				t.Fatalf("turns = %d, want 1", len(h.turns))
			}
			if len(h.turns[0].ProjectSlugs) != 0 || len(h.turns[0].TopicSlugs) != 0 {
				t.Fatalf("expected empty summary slugs, got projects=%v topics=%v", h.turns[0].ProjectSlugs, h.turns[0].TopicSlugs)
			}
		})
	}
}

func TestReceiveSummarySlugsNormalizedAndCapped(t *testing.T) {
	projects := make([]string, 0, 40)
	projects = append(projects, " ", " alpha ", "alpha")
	for i := 1; i <= 38; i++ {
		projects = append(projects, fmt.Sprintf("p%02d", i))
	}
	topics := make([]string, 0, 40)
	topics = append(topics, "", " topic-a ", "topic-a")
	for i := 1; i <= 38; i++ {
		topics = append(topics, fmt.Sprintf("t%02d", i))
	}
	raw, err := json.Marshal(map[string]any{
		"guest_dm_enabled":           true,
		"guest_dm_mode":              "auto",
		"guest_dm_allowed_senders":   []string{"u1"},
		"guest_dm_allowed_chats":     []string{"oc1"},
		"guest_dm_project_summaries": projects,
		"guest_dm_topic_summaries":   topics,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &phase1Host{raw: raw}
	var s Service
	if _, err := s.Receive(context.Background(), h, "larkx", phase1Message("om_cap", "u1", "oc1")); err != nil {
		t.Fatal(err)
	}
	if len(h.turns) != 1 {
		t.Fatalf("turns = %d, want 1", len(h.turns))
	}
	turn := h.turns[0]
	if len(turn.ProjectSlugs) != 32 || turn.ProjectSlugs[0] != "alpha" || turn.ProjectSlugs[1] != "p01" || turn.ProjectSlugs[31] != "p31" {
		t.Fatalf("unexpected capped ProjectSlugs (len=%d): %v", len(turn.ProjectSlugs), turn.ProjectSlugs)
	}
	if len(turn.TopicSlugs) != 32 || turn.TopicSlugs[0] != "topic-a" || turn.TopicSlugs[1] != "t01" || turn.TopicSlugs[31] != "t31" {
		t.Fatalf("unexpected capped TopicSlugs (len=%d): %v", len(turn.TopicSlugs), turn.TopicSlugs)
	}
}

func TestReceiveGroupChatOmitsSummarySlugs(t *testing.T) {
	raw := json.RawMessage(`{
		"guest_dm_enabled": true, "guest_dm_mode": "all_confirm",
		"guest_dm_allowed_senders": ["visitor"], "guest_groups": ["room"],
		"guest_dm_project_summaries": ["p-private"], "guest_dm_topic_summaries": ["t-private"],
		"guest_dm_memory_files": ["shared.md"], "guest_dm_main_chat_summaries": ["published"]
	}`)
	var m message
	if err := json.Unmarshal(phase1Message("om_grp", "visitor", "room"), &m); err != nil {
		t.Fatal(err)
	}
	m.ChatKind = "group"
	m.Guest.Version = 2
	m.Guest.Trigger = "mention"
	m.TopicRoot = "om_root"
	msgRaw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	h := &phase1Host{raw: raw}
	var s Service
	if _, err := s.Receive(context.Background(), h, "larkx", msgRaw); err != nil {
		t.Fatal(err)
	}
	if len(h.turns) != 1 {
		t.Fatalf("turns = %d, want 1", len(h.turns))
	}
	turn := h.turns[0]
	if !turn.Group {
		t.Fatalf("expected group turn: %+v", turn)
	}
	if len(turn.ProjectSlugs) != 0 || len(turn.TopicSlugs) != 0 {
		t.Fatalf("group turn must omit private-DM summary slugs: projects=%v topics=%v", turn.ProjectSlugs, turn.TopicSlugs)
	}
	if len(turn.MemoryFiles) != 0 || len(turn.MainSummaries) != 0 {
		t.Fatalf("group turn must omit private-DM memory and main summaries: %+v", turn)
	}
}

func TestReceiveVisitorAndChatBoundariesProtectSummarySlugs(t *testing.T) {
	raw := json.RawMessage(`{
		"guest_dm_enabled": true, "guest_dm_mode": "all_confirm",
		"guest_dm_allowed_senders": ["allowed", "muted"],
		"guest_dm_allowed_chats": ["oc_allowed"],
		"guest_dm_project_summaries": ["p1"], "guest_dm_topic_summaries": ["t1"],
		"guest_sender_rules": [
			{"sender_id": "allowed", "dm_plain": true, "mode": "auto"},
			{"sender_id": "muted", "mode": "off"}
		]
	}`)
	buildDirect := func(id, sender, chat, trigger string, version int) json.RawMessage {
		var m message
		if err := json.Unmarshal(phase1Message(id, sender, chat), &m); err != nil {
			t.Fatal(err)
		}
		m.Guest.Version = version
		m.Guest.Trigger = trigger
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, tc := range []struct {
		name string
		msg  json.RawMessage
	}{
		{"unauthorized sender", buildDirect("om_u", "stranger", "oc_allowed", "agent", 1)},
		{"disallowed direct chat", buildDirect("om_c", "allowed", "oc_other", "agent", 1)},
		{"sender rule mode off", buildDirect("om_m", "muted", "oc_allowed", "agent", 3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &phase1Host{raw: raw}
			var s Service
			_, _ = s.Receive(context.Background(), h, "larkx", tc.msg)
			if len(h.turns) != 0 {
				t.Fatalf("disallowed request must not emit a turn: %+v", h.turns)
			}
		})
	}
	t.Run("allowed plain direct chat receives selected summaries", func(t *testing.T) {
		h := &phase1Host{raw: raw}
		var s Service
		if _, err := s.Receive(context.Background(), h, "larkx", buildDirect("om_ok", "allowed", "oc_allowed", "plain", 3)); err != nil {
			t.Fatal(err)
		}
		if len(h.turns) != 1 {
			t.Fatalf("turns = %d, want 1", len(h.turns))
		}
		turn := h.turns[0]
		if turn.Group || !turn.Guarded || turn.FullSession {
			t.Fatalf("unexpected plain direct turn flags: %+v", turn)
		}
		if !slices.Equal(turn.ProjectSlugs, []string{"p1"}) || !slices.Equal(turn.TopicSlugs, []string{"t1"}) {
			t.Fatalf("plain direct turn missing selected slugs: projects=%v topics=%v", turn.ProjectSlugs, turn.TopicSlugs)
		}
	})
}

func TestGuestTurnClonesSummarySlices(t *testing.T) {
	cfg := parseConfig(json.RawMessage(`{
		"guest_dm_enabled": true, "guest_dm_mode": "auto",
		"guest_dm_allowed_senders": ["u1"], "guest_dm_allowed_chats": ["oc1"],
		"guest_dm_project_summaries": ["p1", "p2"], "guest_dm_topic_summaries": ["t1"]
	}`))
	var m message
	if err := json.Unmarshal(phase1Message("om_clone", "u1", "oc1"), &m); err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(30 * time.Minute)
	first := cfg.guestTurn(m, exp)
	first.ProjectSlugs[0] = "tampered-project"
	first.TopicSlugs[0] = "tampered-topic"

	if !slices.Equal(cfg.projects, []string{"p1", "p2"}) || !slices.Equal(cfg.topics, []string{"t1"}) {
		t.Fatalf("mutating turn slices corrupted config: projects=%v topics=%v", cfg.projects, cfg.topics)
	}
	second := cfg.guestTurn(m, exp)
	if !slices.Equal(second.ProjectSlugs, []string{"p1", "p2"}) || !slices.Equal(second.TopicSlugs, []string{"t1"}) {
		t.Fatalf("subsequent turn saw mutated slices: projects=%v topics=%v", second.ProjectSlugs, second.TopicSlugs)
	}
}

func TestReceiveCarriesGuestPromptToTurn(t *testing.T) {
	raw := json.RawMessage(`{
		"guest_dm_enabled": true, "guest_dm_mode": "auto",
		"guest_dm_allowed_senders": ["u1"], "guest_dm_allowed_chats": ["oc1"],
		"guest_dm_review": "rules", "guest_dm_prompt": "  CUSTOM-GUEST-PROTOCOL  "
	}`)
	h := &phase1Host{raw: raw}
	var s Service
	if _, err := s.Receive(context.Background(), h, "larkx", phase1Message("om_gp", "u1", "oc1")); err != nil {
		t.Fatal(err)
	}
	if len(h.turns) != 1 || h.turns[0].GuestPrompt != "CUSTOM-GUEST-PROTOCOL" {
		t.Fatalf("guest prompt not trimmed and forwarded: %+v", h.turns)
	}
}

func TestReceiveCarriesVerifiedTopicRootToTurn(t *testing.T) {
	raw := json.RawMessage(`{
		"guest_dm_enabled": true, "guest_dm_mode": "auto",
		"guest_dm_allowed_senders": ["u1"], "guest_dm_allowed_chats": ["oc1"]
	}`)
	msg := json.RawMessage(`{"id":"om_topic","text":"continue","chat_id":"oc1","chat_kind":"direct","owner":false,
		"topic_root":"om_existing_root",
		"guest":{"version":1,"sender_id":"u1","chat_id":"oc1","trigger":"mention","request_id":"om_topic"}}`)
	h := &phase1Host{raw: raw}
	var s Service
	if _, err := s.Receive(context.Background(), h, "larkx", msg); err != nil {
		t.Fatal(err)
	}
	if len(h.turns) != 1 || h.turns[0].TopicRoot != "om_existing_root" {
		t.Fatalf("topic root not carried: %+v", h.turns)
	}
}

func TestReceiveMissingTopicRootStaysEmpty(t *testing.T) {
	raw := json.RawMessage(`{
		"guest_dm_enabled": true, "guest_dm_mode": "auto",
		"guest_dm_allowed_senders": ["u1"], "guest_dm_allowed_chats": ["oc1"]
	}`)
	h := &phase1Host{raw: raw}
	var s Service
	if _, err := s.Receive(context.Background(), h, "larkx", phase1Message("om_root", "u1", "oc1")); err != nil {
		t.Fatal(err)
	}
	if len(h.turns) != 1 || h.turns[0].TopicRoot != "" {
		t.Fatalf("missing topic root must stay empty, got %+v", h.turns)
	}
}

func TestReceiveMissingGuestPromptStaysEmpty(t *testing.T) {
	raw := json.RawMessage(`{
		"guest_dm_enabled": true, "guest_dm_mode": "auto",
		"guest_dm_allowed_senders": ["u1"], "guest_dm_allowed_chats": ["oc1"],
		"guest_dm_review": "rules"
	}`)
	h := &phase1Host{raw: raw}
	var s Service
	if _, err := s.Receive(context.Background(), h, "larkx", phase1Message("om_old", "u1", "oc1")); err != nil {
		t.Fatal(err)
	}
	if len(h.turns) != 1 || h.turns[0].GuestPrompt != "" {
		t.Fatalf("old manifest must yield empty guest prompt: %+v", h.turns)
	}
}
