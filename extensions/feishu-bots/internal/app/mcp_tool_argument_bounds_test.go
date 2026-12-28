package app

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func assertInvalidToolMessageContains(t *testing.T, err error, context, want string) {
	t.Helper()
	assertInvalidToolError(t, err, context)
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: error %q does not contain %q", context, err.Error(), want)
	}
}

func mustJSONArgs(t *testing.T, v any) wire.MCPToolArguments {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return wire.MCPToolArguments(b)
}

func TestMCPToolArgumentSchemaBounds(t *testing.T) {
	svc, h, ctx := newMCPContractTestService(t)

	// Seed one bot so rule operations reach validation rather than not-found.
	if _, err := mcpCall(t, ctx, h, "do", wire.MCPToolDoParams{
		Contribution: "feishubots_upsert_bot",
		RequestID:    "bounds-seed",
		Args:         wire.MCPToolArguments(`{"bot_id":"bounds-bot","name":"Bounds Bot"}`),
	}); err != nil {
		t.Fatalf("seed upsert failed: %v", err)
	}

	longASCII := func(n int) string { return strings.Repeat("a", n) }
	longCJK := func(n int) string { return strings.Repeat("测", n) }
	keywords := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "kw"
		}
		return out
	}

	// String maxLength is counted in Unicode code points, not bytes.
	if _, err := mcpCall(t, ctx, h, "do", wire.MCPToolDoParams{
		Contribution: "feishubots_upsert_bot",
		RequestID:    "bounds-cjk-name-ok",
		Args:         mustJSONArgs(t, map[string]any{"bot_id": "bounds-cjk", "name": longCJK(80)}),
	}); err != nil {
		t.Fatalf("80 CJK runes must be accepted for name maxLength=80: %v", err)
	}
	_, err := mcpCall(t, ctx, h, "do", wire.MCPToolDoParams{
		Contribution: "feishubots_upsert_bot",
		RequestID:    "bounds-cjk-name-bad",
		Args:         mustJSONArgs(t, map[string]any{"bot_id": "bounds-cjk2", "name": longCJK(81)}),
	})
	assertInvalidToolMessageContains(t, err, "81 CJK runes name", "exceeds maximum length")

	oversizedUpsert := []struct {
		name string
		args map[string]any
	}{
		{"system_prompt 16001", map[string]any{"bot_id": "bounds-bot", "system_prompt": longASCII(16001)}},
		{"name 81", map[string]any{"bot_id": "bounds-bot", "name": longASCII(81)}},
		{"app_id 81", map[string]any{"bot_id": "bounds-bot", "app_id": longASCII(81)}},
		{"owner_open_id 81", map[string]any{"bot_id": "bounds-bot", "owner_open_id": longASCII(81)}},
		{"space 65", map[string]any{"bot_id": "bounds-bot", "space": longASCII(65)}},
		{"meeting_greeting 401", map[string]any{"bot_id": "bounds-bot", "meeting_greeting": longASCII(401)}},
		{"meeting_summary_prompt 4001", map[string]any{"bot_id": "bounds-bot", "meeting_summary_prompt": longASCII(4001)}},
		{"meeting_title_keywords 33", map[string]any{"bot_id": "bounds-bot", "meeting_title_keywords": keywords(33)}},
		{"meeting_title_keywords item 65", map[string]any{"bot_id": "bounds-bot", "meeting_title_keywords": []string{longASCII(65)}}},
		{"meeting_wake_keywords 33", map[string]any{"bot_id": "bounds-bot", "meeting_wake_keywords": keywords(33)}},
		{"meeting_ack_reaction 65", map[string]any{"bot_id": "bounds-bot", "meeting_ack_reaction": longASCII(65)}},
	}
	for _, tc := range oversizedUpsert {
		t.Run("upsert "+tc.name, func(t *testing.T) {
			_, err := mcpCall(t, ctx, h, "do", wire.MCPToolDoParams{
				Contribution: "feishubots_upsert_bot",
				RequestID:    wire.MCPToolRequestID("bounds-upsert-" + tc.name),
				Args:         mustJSONArgs(t, tc.args),
			})
			want := "exceeds maximum length"
			if strings.HasSuffix(tc.name, " 33") {
				want = "exceeds maximum items"
			}
			assertInvalidToolMessageContains(t, err, tc.name, want)
		})
	}
	cfg, ok := svc.store.GetBot("bounds-bot")
	if !ok || cfg.Name != "Bounds Bot" || cfg.SystemPrompt != "" {
		t.Fatalf("rejected upsert mutated bot: ok=%v cfg=%+v", ok, cfg)
	}

	// Exact boundary values remain accepted (maxLength counts Unicode code points).
	if _, err := mcpCall(t, ctx, h, "do", wire.MCPToolDoParams{
		Contribution: "feishubots_upsert_bot",
		RequestID:    "bounds-exact-ok",
		Args: mustJSONArgs(t, map[string]any{
			"bot_id":                   "bounds-bot",
			"system_prompt":            longASCII(16000),
			"meeting_title_keywords":   keywords(32),
			"meeting_exclude_keywords": keywords(32),
			"meeting_wake_keywords":    keywords(32),
			"meeting_ack_reaction":     longCJK(64),
			"meeting_space":            longCJK(64),
		}),
	}); err != nil {
		t.Fatalf("exact schema boundary values must be accepted: %v", err)
	}

	// A manifest-valid payload whose non-BMP runes are JSON-escaped as 12-byte
	// surrogate pairs must pass the raw byte bound.
	escapedEmoji := strings.Repeat(`\ud83d\ude00`, 64)
	escapedKeywords := make([]string, 32)
	for i := range escapedKeywords {
		escapedKeywords[i] = escapedEmoji
	}
	var escapedList strings.Builder
	escapedList.WriteByte('[')
	for i, item := range escapedKeywords {
		if i > 0 {
			escapedList.WriteByte(',')
		}
		escapedList.WriteByte('"')
		escapedList.WriteString(item)
		escapedList.WriteByte('"')
	}
	escapedList.WriteByte(']')
	escapedPrompt := strings.Repeat(`\ud83d\ude00`, 16000)
	escapedSummary := strings.Repeat(`\ud83d\ude00`, 4000)
	escapedArgs := `{"bot_id":"bounds-surrogate","system_prompt":"` + escapedPrompt +
		`","meeting_summary_prompt":"` + escapedSummary +
		`","meeting_title_keywords":` + escapedList.String() +
		`,"meeting_exclude_keywords":` + escapedList.String() +
		`,"meeting_wake_keywords":` + escapedList.String() + `}`
	if len(escapedArgs) <= 256<<10 || len(escapedArgs) > maxToolArgsBytes {
		t.Fatalf("test fixture must exceed the old 256 KiB cap and fit the current limit: %d bytes", len(escapedArgs))
	}
	if _, err := mcpCall(t, ctx, h, "do", wire.MCPToolDoParams{
		Contribution: "feishubots_upsert_bot",
		RequestID:    "bounds-surrogate-ok",
		Args:         wire.MCPToolArguments(escapedArgs),
	}); err != nil {
		t.Fatalf("surrogate-escaped schema-valid payload must be accepted: %v", err)
	}

	// Set rule bounds.
	oversizedRule := []struct {
		name string
		args map[string]any
	}{
		{"name 81", map[string]any{"bot_id": "bounds-bot", "rule_id": "r1", "chat_id": "*", "name": longASCII(81)}},
		{"chat_id 101", map[string]any{"bot_id": "bounds-bot", "rule_id": "r1", "chat_id": longASCII(101)}},
		{"pattern 257", map[string]any{"bot_id": "bounds-bot", "rule_id": "r1", "chat_id": "*", "pattern": longASCII(257)}},
		{"prompt 4001", map[string]any{"bot_id": "bounds-bot", "rule_id": "r1", "chat_id": "*", "prompt": longASCII(4001)}},
		{"rule_id 49", map[string]any{"bot_id": "bounds-bot", "rule_id": longASCII(49), "chat_id": "*"}},
	}
	for _, tc := range oversizedRule {
		t.Run("rule "+tc.name, func(t *testing.T) {
			_, err := mcpCall(t, ctx, h, "do", wire.MCPToolDoParams{
				Contribution: "feishubots_set_rule",
				RequestID:    wire.MCPToolRequestID("bounds-rule-" + tc.name),
				Args:         mustJSONArgs(t, tc.args),
			})
			assertInvalidToolMessageContains(t, err, tc.name, "exceeds maximum length")
		})
	}

	// Join meeting bounds are enforced during describe and do before any network call.
	joinCases := []struct {
		name string
		args map[string]any
	}{
		{"meeting_no 33", map[string]any{"bot_id": "bounds-bot", "meeting_no": longASCII(33)}},
		{"password 33", map[string]any{"bot_id": "bounds-bot", "meeting_no": "123456789", "password": longASCII(33)}},
		{"leave_meeting_id 65", map[string]any{"bot_id": "bounds-bot", "leave_meeting_id": longASCII(65)}},
	}
	for _, tc := range joinCases {
		t.Run("join describe "+tc.name, func(t *testing.T) {
			_, err := mcpCall(t, ctx, h, "describe", wire.MCPToolCallParams{
				Contribution: "feishubots_join_meeting",
				Args:         mustJSONArgs(t, tc.args),
			})
			assertInvalidToolMessageContains(t, err, tc.name, "exceeds maximum length")
		})
		t.Run("join do "+tc.name, func(t *testing.T) {
			_, err := mcpCall(t, ctx, h, "do", wire.MCPToolDoParams{
				Contribution: "feishubots_join_meeting",
				RequestID:    wire.MCPToolRequestID("bounds-join-do-" + tc.name),
				Args:         mustJSONArgs(t, tc.args),
			})
			assertInvalidToolMessageContains(t, err, tc.name, "exceeds maximum length")
		})
	}

	// Register start bounds are enforced during describe.
	_, err = mcpCall(t, ctx, h, "describe", wire.MCPToolCallParams{
		Contribution: "feishubots_register_start",
		Args: mustJSONArgs(t, map[string]any{
			"bot_id":        "bounds-bot",
			"system_prompt": longASCII(16001),
		}),
	})
	assertInvalidToolMessageContains(t, err, "register_start system_prompt 16001", "exceeds maximum length")
	_, err = mcpCall(t, ctx, h, "describe", wire.MCPToolCallParams{
		Contribution: "feishubots_register_start",
		Args: mustJSONArgs(t, map[string]any{
			"bot_id":                 "bounds-bot",
			"meeting_title_keywords": keywords(33),
		}),
	})
	assertInvalidToolMessageContains(t, err, "register_start keywords 33", "exceeds maximum items")

	// Read tool bounds.
	_, err = mcpCall(t, ctx, h, "call", wire.MCPToolCallParams{
		Contribution: "feishubots_list",
		Args:         mustJSONArgs(t, map[string]any{"bot_id": longASCII(49)}),
	})
	assertInvalidToolMessageContains(t, err, "list bot_id 49", "exceeds maximum length")
	_, err = mcpCall(t, ctx, h, "call", wire.MCPToolCallParams{
		Contribution: "feishubots_meeting_transcript",
		Args:         mustJSONArgs(t, map[string]any{"meeting_id": longASCII(129)}),
	})
	assertInvalidToolMessageContains(t, err, "transcript meeting_id 129", "exceeds maximum length")
	_, err = mcpCall(t, ctx, h, "call", wire.MCPToolCallParams{
		Contribution: "feishubots_register_status",
		Args:         mustJSONArgs(t, map[string]any{"bot_id": longASCII(49)}),
	})
	assertInvalidToolMessageContains(t, err, "register_status bot_id 49", "exceeds maximum length")
}
