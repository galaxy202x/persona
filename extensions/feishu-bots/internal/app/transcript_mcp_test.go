package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMCPMeetingTranscriptToolAndUIRendering(t *testing.T) {
	dataDir := t.TempDir()
	svc := New("0.1.11", nil)
	prog := svc.Program()

	initParams := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.11", DataDir: dataDir},
			Secrets:   map[string]string{store.SecretKeyName: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := prog.Init(ctx, initParams, nil); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	mcpHandler := prog.Namespaces[ext.MCPToolsNamespace]

	callTranscript := func(argsJSON string) (map[string]any, error) {
		raw, _ := json.Marshal(wire.MCPToolCallParams{
			Contribution: "feishubots_meeting_transcript",
			Args:         wire.MCPToolArguments(argsJSON),
		})
		res, err := mcpHandler(ctx, "call", raw)
		if err != nil {
			return nil, err
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(res.(wire.MCPToolCallResult).Text), &out); err != nil {
			t.Fatalf("unmarshal transcript output: %v", err)
		}
		return out, nil
	}

	// 1. Empty store returns an error cleanly.
	if _, err := callTranscript(`{}`); err == nil {
		t.Fatal("expected error when no meetings exist")
	}

	// 2. Write operations (describe / do) must be rejected for this read-only tool.
	descRaw, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution: "feishubots_meeting_transcript",
		Args:         wire.MCPToolArguments(`{}`),
	})
	if _, err := mcpHandler(ctx, "describe", descRaw); err == nil {
		t.Fatal("expected describe on read-only feishubots_meeting_transcript to be rejected")
	}
	doRaw, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: "feishubots_meeting_transcript",
		RequestID:    "req-ro-1",
		Args:         wire.MCPToolArguments(`{}`),
	})
	if _, err := mcpHandler(ctx, "do", doRaw); err == nil {
		t.Fatal("expected do on read-only feishubots_meeting_transcript to be rejected")
	}

	// Seed two bots and two meetings with persisted transcript lines.
	if _, err := svc.store.UpsertBot(store.BotConfig{
		ID:        "bot-a",
		Name:      "Bot A",
		Enabled:   false,
		AppID:     "cli_bot_a",
		AppSecret: "super-secret-a",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.UpsertBot(store.BotConfig{
		ID:        "bot-b",
		Name:      "Bot B",
		Enabled:   false,
		AppID:     "cli_bot_b",
		AppSecret: "super-secret-b",
	}); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	m1 := store.MeetingRecord{
		ID:            "mt_first",
		BotID:         "bot-a",
		MeetingID:     "vc_111",
		MeetingNo:     "111222333",
		Topic:         "Design Sync",
		Status:        "ended",
		EndReason:     "event:vc.bot.meeting_ended_v1",
		JoinedAt:      t0,
		EndedAt:       t0.Add(30 * time.Minute),
		LinesCount:    4,
		PollPageToken: "secret_cursor_1",
		Summary:       "Agreed on persistence layout.",
	}
	m2 := store.MeetingRecord{
		ID:            "mt_second",
		BotID:         "bot-b",
		MeetingID:     "vc_222",
		MeetingNo:     "444555666",
		Topic:         "Incident Review",
		Status:        "active",
		JoinedAt:      t0.Add(time.Hour),
		LinesCount:    2,
		PollPageToken: "secret_cursor_2",
		Error:         `poll: Get "https://open.feishu.cn/open-apis/vc/v1/bots/events?meeting_id=vc_222&page_token=secret_cursor_2": code=99991672 msg=missing scope api_key=sk-abcdefghijklmnopqrstuvwx`,
	}
	if err := svc.store.SaveMeeting(m1); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.SaveMeeting(m2); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 4; i++ {
		if err := svc.store.AppendMeetingTranscript(m1.ID, store.TranscriptEntry{
			Speaker: "Alice",
			Text:    "Design line " + string(rune('0'+i)),
			IsChat:  i == 4,
			At:      t0.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.store.AppendMeetingTranscript(m2.ID, store.TranscriptEntry{
		Speaker: "Bob",
		Text:    "Incident line 1",
		At:      t0.Add(61 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.AppendMeetingTranscript(m2.ID, store.TranscriptEntry{
		Speaker: "Carol",
		Text:    "Incident line 2",
		IsChat:  true,
		At:      t0.Add(62 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Default call (empty meeting_id) returns the latest meeting (mt_second) and never leaks secrets or poll cursor.
	latestOut, err := callTranscript(`{}`)
	if err != nil {
		t.Fatalf("default call failed: %v", err)
	}
	if latestOut["id"] != "mt_second" || latestOut["total_lines"].(float64) != 2 || latestOut["returned_lines"].(float64) != 2 {
		t.Fatalf("unexpected latest meeting output: %+v", latestOut)
	}
	rawLatest, _ := json.Marshal(latestOut)
	if strings.Contains(string(rawLatest), "super-secret") || strings.Contains(string(rawLatest), "secret_cursor") || strings.Contains(string(rawLatest), "sk-abcdefghijklmnopqrstuvwx") {
		t.Fatalf("transcript output leaked secret or internal cursor: %s", string(rawLatest))
	}
	if errStr, _ := latestOut["error"].(string); !strings.Contains(errStr, "[REDACTED]") {
		t.Fatalf("expected secret in meeting error to be redacted in MCP output, got %q", errStr)
	}

	// 4. Query by mt_ ID with tail=true & limit=2.
	byID, err := callTranscript(`{"meeting_id":"mt_first","limit":2,"tail":true}`)
	if err != nil {
		t.Fatalf("by id failed: %v", err)
	}
	entries := byID["entries"].([]any)
	if byID["total_lines"].(float64) != 4 || byID["returned_lines"].(float64) != 2 || byID["truncated"] != true {
		t.Fatalf("unexpected tail metadata: %+v", byID)
	}
	if entries[0].(map[string]any)["text"] != "Design line 3" || entries[1].(map[string]any)["text"] != "Design line 4" {
		t.Fatalf("unexpected tail entries: %+v", entries)
	}

	// 5. Query by Feishu meeting_id with offset pagination (tail omitted -> false when offset > 0).
	byVC, err := callTranscript(`{"meeting_id":"vc_111","limit":2,"offset":1}`)
	if err != nil {
		t.Fatalf("by meeting_id failed: %v", err)
	}
	vcEntries := byVC["entries"].([]any)
	if len(vcEntries) != 2 || vcEntries[0].(map[string]any)["text"] != "Design line 2" || vcEntries[1].(map[string]any)["text"] != "Design line 3" {
		t.Fatalf("unexpected offset entries: %+v", vcEntries)
	}

	// 6. Query by 9-digit meeting_no + bot_id filter.
	byNo, err := callTranscript(`{"bot_id":"bot-a","meeting_id":"111-222-333","tail":false,"limit":10}`)
	if err != nil {
		t.Fatalf("by meeting_no failed: %v", err)
	}
	if byNo["id"] != "mt_first" || byNo["summary"] != "Agreed on persistence layout." || byNo["end_reason"] != "event:vc.bot.meeting_ended_v1" || byNo["truncated"] != false {
		t.Fatalf("unexpected meeting_no result: %+v", byNo)
	}

	// 7. Unknown meeting returns error; feishubots_list strips PollPageToken.
	if _, err := callTranscript(`{"meeting_id":"mt_missing"}`); err == nil {
		t.Fatal("expected error for unknown meeting_id")
	}
	listRaw, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution: "feishubots_list",
		Args:         wire.MCPToolArguments(`{}`),
	})
	listRes, err := mcpHandler(ctx, "call", listRaw)
	if err != nil {
		t.Fatalf("feishubots_list failed: %v", err)
	}
	if strings.Contains(listRes.(wire.MCPToolCallResult).Text, "secret_cursor") || strings.Contains(listRes.(wire.MCPToolCallResult).Text, "sk-abcdefghijklmnopqrstuvwx") {
		t.Fatalf("feishubots_list leaked PollPageToken or secret in error: %s", listRes.(wire.MCPToolCallResult).Text)
	}

	// 8. UI rendering: verify meetings section displays status, lines count, summary indicator,
	// redacted error hint, and passes all split-layout assertions (no Collapsible sections).
	settingsView := svc.buildView(pageState{Tab: tabSettings})
	assertValidSplitView(t, settingsView)

	row1 := findComponentByKey(settingsView, "settings-meetings-mt-mt_first")
	if row1 == nil {
		t.Fatal("missing row for mt_first in settings meetings section")
	}
	if !strings.Contains(row1.Subtitle, "字幕行: 4") || !strings.Contains(row1.Subtitle, "纪要: 已生成") {
		t.Fatalf("unexpected mt_first subtitle: %q", row1.Subtitle)
	}
	if row1.Badge == nil || row1.Badge.Text != "已纪要" {
		t.Fatalf("unexpected mt_first badge: %+v", row1.Badge)
	}

	row2 := findComponentByKey(settingsView, "settings-meetings-mt-mt_second")
	if row2 == nil {
		t.Fatal("missing row for mt_second in settings meetings section")
	}
	if !strings.Contains(row2.Subtitle, "字幕行: 2") || !strings.Contains(row2.Subtitle, "异常:") || !strings.Contains(row2.Subtitle, "99991672") {
		t.Fatalf("unexpected mt_second subtitle: %q", row2.Subtitle)
	}
	if strings.Contains(row2.Subtitle, "sk-abcdefghijklmnopqrstuvwx") {
		t.Fatalf("UI meeting error hint leaked secret: %q", row2.Subtitle)
	}
	if row2.Badge == nil || row2.Badge.Tone != wire.ToneDanger {
		t.Fatalf("expected danger badge for meeting with error, got %+v", row2.Badge)
	}

	// Also verify per-bot tab view passes layout validation.
	botView := svc.buildView(pageState{Tab: tabBot, BotID: "bot-b"})
	assertValidSplitView(t, botView)
	if findComponentByKey(botView, "bot-meetings-bot-b-mt-mt_second") == nil {
		t.Fatal("missing per-bot meeting row on bot-b tab")
	}
}
