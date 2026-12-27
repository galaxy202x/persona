package larkxdm

import (
	"fmt"
	"slices"
	"testing"
)

func TestParseConfigPhaseOneVisitorRulesAndToggles(t *testing.T) {
	raw := []byte(`{
		"guest_dm_readonly_tools": true,
		"guest_dm_review": "rules",
		"guest_dm_visitor_rules": [
			{"sender_id":" u1 ","chat_id":" oc1 ","rules":" only project A"},
			{"sender_id":"u2","rules":"sender-wide rules"},
			{"sender_id":"","chat_id":"oc9","rules":"missing sender dropped"},
			{"sender_id":"u3","chat_id":"oc3","rules":"   "},
			{"sender_id":"u4","chat_id":"oc4"}
		]
	}`)
	cfg := parseConfig(raw)
	if !cfg.readonlyTools || cfg.review != "rules" {
		t.Fatalf("toggles not parsed: %+v", cfg)
	}
	if got := cfg.rulesFor("u1", "oc1"); got != "only project A" {
		t.Fatalf("exact rule = %q", got)
	}
	if got := cfg.rulesFor("u2", "ocX"); got != "sender-wide rules" {
		t.Fatalf("sender-wide fallback = %q", got)
	}
	if got := cfg.rulesFor("u1", "ocOTHER"); got != "" {
		t.Fatalf("a chat-specific rule must not leak to another chat: %q", got)
	}
	if got := cfg.rulesFor("u9", "oc1"); got != "" {
		t.Fatalf("unknown sender rule = %q", got)
	}
	if len(cfg.visitorRules) != 2 {
		t.Fatalf("invalid entries must be dropped, got %+v", cfg.visitorRules)
	}
}

func TestParseConfigKeepsSelectedSummaryKeys(t *testing.T) {
	cfg := parseConfig([]byte(`{"guest_dm_project_summaries":[" p1 ","","p1","p2"],"guest_dm_topic_summaries":[" t1 ","t1"]}`))
	if !slices.Equal(cfg.projects, []string{"p1", "p2"}) || !slices.Equal(cfg.topics, []string{"t1"}) {
		t.Fatalf("selected summary keys normalized unexpectedly: projects=%v topics=%v", cfg.projects, cfg.topics)
	}
	empty := parseConfig([]byte(`{"guest_dm_project_summaries":["  "],"guest_dm_topic_summaries":[]}`))
	if empty.projects != nil || empty.topics != nil {
		t.Fatalf("empty summary lists should normalize to nil: projects=%v topics=%v", empty.projects, empty.topics)
	}
	var many []string
	for i := 0; i < 40; i++ {
		many = append(many, fmt.Sprintf("%q", fmt.Sprintf("slug-%02d", i)))
	}
	raw := []byte(fmt.Sprintf(`{"guest_dm_project_summaries":[%s]}`, joinComma(many)))
	capped := parseConfig(raw)
	if len(capped.projects) != 32 || capped.projects[0] != "slug-00" || capped.projects[31] != "slug-31" {
		t.Fatalf("expected 32-item summary cap, got len=%d: %v", len(capped.projects), capped.projects)
	}
}

func joinComma(items []string) string {
	out := ""
	for i, item := range items {
		if i > 0 {
			out += ","
		}
		out += item
	}
	return out
}
