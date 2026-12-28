package convsrc

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

type stubReader struct {
	convs []Conversation
	msgs  map[string][]Turn
}

func (r stubReader) Conversations(_ context.Context, _, _ time.Time) ([]Conversation, error) {
	return r.convs, nil
}

func (r stubReader) Messages(_ context.Context, id string, _, _ time.Time) ([]Turn, error) {
	return r.msgs[id], nil
}

// When platform message-level origin/sender_kind fields are missing, only explicitly known
// "user" and "channel" conversations attribute user turns to owner ("我"); empty origin and
// unknown sessions stay unresolved, while "extension", "task", and "spawned" are non-owner.
func TestConvsrcMissingPlatformFieldsDirectOwnerPreservation(t *testing.T) {
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	r := stubReader{
		convs: []Conversation{
			{ID: "c-empty", Title: "Empty origin chat", Origin: "", Updated: at},
			{ID: "c-user", Title: "Regular chat", Origin: "user", Updated: at},
			{ID: "c-chan", Title: "Channel chat", Origin: "channel", Updated: at},
			{ID: "c-ext", Title: "Extension chat", Origin: "extension", Updated: at},
			{ID: "c-task", Title: "Space task chat", Origin: "task", Updated: at},
			{ID: "c-spawn", Title: "Spawned chat", Origin: "spawned", Updated: at},
		},
		msgs: map[string][]Turn{
			"c-empty":   {{At: at, User: true, Text: "Empty origin turn"}},
			"c-unknown": {{At: at, User: true, Text: "Unknown session turn"}},
			"c-user":    {{At: at, User: true, Text: "Regular chat owner note"}},
			"c-chan":    {{At: at, User: true, Text: "Channel owner note"}},
			"c-ext":     {{At: at, User: true, Text: "Extension script prompt"}},
			"c-task":    {{At: at, User: true, Text: "Task turn without platform proof"}},
			"c-spawn":   {{At: at, User: true, Text: "Spawned turn without platform proof"}},
		},
	}
	src := With(emptySource{}, r, time.UTC)
	ctx := context.Background()
	if _, err := src.Recent(ctx, at.Add(-time.Hour), time.Time{}); err != nil {
		t.Fatalf("Recent: %v", err)
	}

	wantSpeaker := map[string]string{
		"persona-c-empty":   voice.UnverifiedSpeaker + ":",
		"persona-c-unknown": voice.UnverifiedSpeaker + ":",
		"persona-c-user":    "我:",
		"persona-c-chan":    "我:",
		"persona-c-ext":     "其他会话:",
		"persona-c-task":    "其他会话:",
		"persona-c-spawn":   "其他会话:",
	}
	for chat, want := range wantSpeaker {
		res, err := src.Day(ctx, chat, "2026-12-20")
		if err != nil {
			t.Fatalf("Day(%s): %v", chat, err)
		}
		if len(res.Messages) != 1 || !strings.Contains(res.Messages[0].Text, want) {
			t.Fatalf("Day(%s) = %+v, want speaker %q", chat, res.Messages, want)
		}
	}

	// Verify Get emits hub_origin tag for known origins and omits it for unknown/empty.
	detUser, err := src.Get(ctx, "chats", "persona-c-user")
	if err != nil || !strings.Contains(string(detUser.Meta), `"hub_origin:user"`) {
		t.Fatalf("Get(c-user) meta = %s (err=%v), want hub_origin:user", detUser.Meta, err)
	}
	detEmpty, err := src.Get(ctx, "chats", "persona-c-empty")
	if err != nil || strings.Contains(string(detEmpty.Meta), "hub_origin:") {
		t.Fatalf("Get(c-empty) meta = %s (err=%v), must omit hub_origin", detEmpty.Meta, err)
	}
	detUnknown, err := src.Get(ctx, "chats", "persona-c-unknown")
	if err != nil || strings.Contains(string(detUnknown.Meta), "hub_origin:") {
		t.Fatalf("Get(c-unknown) meta = %s (err=%v), must omit hub_origin", detUnknown.Meta, err)
	}

	// Once per-message platform fields are present, they override conversation-level fallback in both directions.
	r.msgs["c-task"] = []Turn{{At: at, User: true, Text: "Verified human reply", Origin: "human_direct", SenderKind: "human"}}
	r.msgs["c-user"] = []Turn{{At: at, User: true, Text: "Injected alert", Origin: "alert", SenderKind: "system"}}
	resTask, err := src.Day(ctx, "persona-c-task", "2026-12-20")
	if err != nil || !strings.Contains(resTask.Messages[0].Text, "我:") {
		t.Fatalf("verified human_direct in task chat = %+v (err=%v), want owner", resTask, err)
	}
	resAlert, err := src.Day(ctx, "persona-c-user", "2026-12-20")
	if err != nil || !strings.Contains(resAlert.Messages[0].Text, "其他会话:") {
		t.Fatalf("system alert in user chat = %+v (err=%v), want non-owner", resAlert, err)
	}

	// Missing Origin with SenderKind alone (even SenderKind="human") must NOT count as owner.
	r.msgs["c-user"] = []Turn{
		{At: at, User: true, Text: "Human sender without origin", Origin: "", SenderKind: "human"},
		{At: at.Add(time.Minute), User: true, Text: "Bot sender without origin", Origin: "", SenderKind: "bot"},
	}
	resSender, err := src.Day(ctx, "persona-c-user", "2026-12-20")
	if err != nil || len(resSender.Messages) != 2 {
		t.Fatalf("Day(c-user sender_kind) = %+v (err=%v)", resSender, err)
	}
	if !strings.Contains(resSender.Messages[0].Text, voice.UnverifiedSpeaker+":") {
		t.Fatalf("SenderKind=human with empty Origin must stay unresolved, not become owner or a definite non-owner: %+v", resSender.Messages[0])
	}
	if !strings.Contains(resSender.Messages[1].Text, "其他会话:") {
		t.Fatalf("SenderKind=bot with empty Origin misattributed: %+v", resSender.Messages[1])
	}

	// Origin="human_direct" with SenderKind="bot" must be rejected (not owner).
	r.msgs["c-user"] = []Turn{{At: at, User: true, Text: "Bot spoofing human_direct", Origin: "human_direct", SenderKind: "bot"}}
	resSpoof, err := src.Day(ctx, "persona-c-user", "2026-12-20")
	if err != nil || len(resSpoof.Messages) != 1 || !strings.Contains(resSpoof.Messages[0].Text, "其他会话:") {
		t.Fatalf("R2-N4: Origin=human_direct + SenderKind=bot misattributed to owner: %+v (err=%v)", resSpoof, err)
	}
}

// Verify every (Origin, SenderKind) combination and legacy empty-field fallback in isDirectOwnerTurn.
func TestIsDirectOwnerTurnProvenanceMatrix(t *testing.T) {
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	r := stubReader{
		convs: []Conversation{
			{ID: "c-user", Title: "Main chat", Origin: "user", Updated: at},
			{ID: "c-channel", Title: "Feishu topic", Origin: "channel", Updated: at},
			{ID: "c-empty", Title: "Empty origin chat", Origin: "", Updated: at},
			{ID: "c-spawned", Title: "Spawned chat", Origin: "spawned", Updated: at},
		},
		msgs: map[string][]Turn{},
	}
	src := With(emptySource{}, r, time.UTC)
	ctx := context.Background()
	if _, err := src.Recent(ctx, at.Add(-time.Hour), at.Add(time.Hour)); err != nil {
		t.Fatalf("Recent: %v", err)
	}

	cases := []struct {
		name           string
		chatID         string
		origin         string
		senderKind     string
		wantOwner      bool
		wantUnverified bool
	}{
		{"human_direct + empty sender_kind", "c-channel", "human_direct", "", true, false},
		{"human_direct + human", "c-spawned", "human_direct", "human", true, false},
		{"human_direct + bot", "c-user", "human_direct", "bot", false, false},
		{"human_direct + agent", "c-user", "human_direct", "agent", false, false},
		{"human_direct + system", "c-user", "human_direct", "system", false, false},
		{"channel_human + empty sender_kind", "c-channel", "channel_human", "", false, true},
		{"channel_human + human (channel speaker)", "c-channel", "channel_human", "human", false, true},
		{"channel_human + bot", "c-channel", "channel_human", "bot", false, false},
		{"dispatched conversation + agent", "c-spawned", "conversation", "agent", false, false},
		{"other origin conversation + human", "c-user", "conversation", "human", false, true},
		{"other origin alert + system", "c-user", "alert", "system", false, false},
		{"other origin unknown + human", "c-user", "unknown", "human", false, true},
		{"empty origin + human sender_kind only", "c-user", "", "human", false, true},
		{"empty origin + bot sender_kind only", "c-user", "", "bot", false, false},
		{"legacy both empty on user conversation", "c-user", "", "", true, false},
		{"legacy both empty on channel conversation", "c-channel", "", "", true, false},
		{"legacy both empty on empty-origin conversation", "c-empty", "", "", false, true},
		{"legacy both empty on spawned conversation", "c-spawned", "", "", false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r.msgs[tc.chatID] = []Turn{{At: at, User: true, Text: "Check provenance", Origin: tc.origin, SenderKind: tc.senderKind}}
			res, err := src.Day(ctx, Prefix+tc.chatID, "2026-12-20")
			if err != nil || len(res.Messages) != 1 {
				t.Fatalf("Day(%s) = %+v (err=%v)", tc.chatID, res, err)
			}
			gotOwner := strings.Contains(res.Messages[0].Text, "我:")
			if gotOwner != tc.wantOwner {
				t.Fatalf("origin=%q sender_kind=%q chat=%s -> gotOwner=%v (%q), want %v",
					tc.origin, tc.senderKind, tc.chatID, gotOwner, res.Messages[0].Text, tc.wantOwner)
			}
			wantUnverified := strings.Contains(res.Messages[0].Text, voice.UnverifiedSpeaker+":")
			if wantUnverified != tc.wantUnverified {
				t.Fatalf("origin=%q sender_kind=%q chat=%s -> unverified=%v (%q), want %v",
					tc.origin, tc.senderKind, tc.chatID, wantUnverified, res.Messages[0].Text, tc.wantUnverified)
			}
		})
	}
}

// Verify the probed-cache hit path and unverified fallback path both enforce direct-owner attribution.
func TestConvsrcProbedAndUnverifiedDirectOwnerGuard(t *testing.T) {
	dayStart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.AddDate(0, 0, 1)
	at := dayStart.Add(10 * time.Hour)
	r := stubReader{
		convs: []Conversation{
			{
				ID:          "c-probed-spawn",
				Title:       "Probed spawned chat",
				Origin:      "spawned",
				Updated:     at,
				probedStart: dayStart,
				probedEnd:   dayEnd,
				probed: []Turn{
					{At: at, User: true, Text: "Unverified spawned turn"},
					{At: at.Add(time.Minute), User: true, Text: "Verified human reply", Origin: "human_direct", SenderKind: "human"},
				},
			},
			{
				ID:         "c-unverified-task",
				Title:      "Unverified task chat",
				Origin:     "task",
				Updated:    at,
				unverified: true,
			},
		},
		msgs: map[string][]Turn{
			"c-unverified-task": {
				{At: at, User: true, Text: "Fallback unverified task turn"},
				{At: at.Add(time.Minute), User: true, Text: "Bot spoof turn", Origin: "human_direct", SenderKind: "bot"},
			},
		},
	}
	src := With(emptySource{}, r, time.UTC)
	ctx := context.Background()
	if _, err := src.Recent(ctx, dayStart, dayEnd); err != nil {
		t.Fatalf("Recent: %v", err)
	}

	probedRes, err := src.Day(ctx, "persona-c-probed-spawn", "2026-12-20")
	if err != nil || len(probedRes.Messages) != 2 {
		t.Fatalf("Day(probed) = %+v (err=%v)", probedRes, err)
	}
	if !strings.Contains(probedRes.Messages[0].Text, "其他会话:") {
		t.Fatalf("probed spawned turn without proof misattributed to owner: %+v", probedRes.Messages[0])
	}
	if !strings.Contains(probedRes.Messages[1].Text, "我:") {
		t.Fatalf("probed verified human_direct turn lost owner attribution: %+v", probedRes.Messages[1])
	}

	unverifiedRes, err := src.Day(ctx, "persona-c-unverified-task", "2026-12-20")
	if err != nil || len(unverifiedRes.Messages) != 2 {
		t.Fatalf("Day(unverified) = %+v (err=%v)", unverifiedRes, err)
	}
	for i, msg := range unverifiedRes.Messages {
		if !strings.Contains(msg.Text, "其他会话:") {
			t.Fatalf("unverified fallback turn[%d] misattributed to owner: %+v", i, msg)
		}
	}
}

// Verify Hub.Messages wires per-message origin and sender_kind onto Turn.
func TestHubMessagesWiresOriginAndSenderKind(t *testing.T) {
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	hub := hubFor(t, map[string]func(json.RawMessage) (any, error){
		"assistant.messages": func(json.RawMessage) (any, error) {
			return map[string]any{
				"messages": []map[string]any{
					{"seq": 1, "at": at, "role": "user", "text": "Direct owner words", "origin": "human_direct", "sender_kind": "human"},
					{"seq": 2, "at": at.Add(time.Minute), "role": "user", "text": "Relayed task note", "origin": "conversation", "sender_kind": "agent"},
				},
			}, nil
		},
	})
	turns, err := (Hub{H: hub}).Messages(context.Background(), "c-1", at.Add(-time.Hour), at.Add(time.Hour))
	if err != nil || len(turns) != 2 {
		t.Fatalf("Messages = %+v (err=%v), want 2 turns", turns, err)
	}
	if turns[0].Origin != "human_direct" || turns[0].SenderKind != "human" {
		t.Fatalf("turns[0] provenance = (%q, %q), want (human_direct, human)", turns[0].Origin, turns[0].SenderKind)
	}
	if turns[1].Origin != "conversation" || turns[1].SenderKind != "agent" {
		t.Fatalf("turns[1] provenance = (%q, %q), want (conversation, agent)", turns[1].Origin, turns[1].SenderKind)
	}
}
