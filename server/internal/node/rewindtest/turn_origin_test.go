//go:build !windows

package rewindtest_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionItemsEmitsTaggedTurnOriginForLongTurn(t *testing.T) {
	sentAt := time.Now().UTC().Truncate(time.Second)

	lines := []any{
		map[string]any{
			"type":      "user",
			"uuid":      "u-open",
			"timestamp": sentAt.Format(time.RFC3339Nano),
			"message":   map[string]any{"role": "user", "content": "Merge every finished PR now"},
		},
	}
	parent := "u-open"
	for i := 0; i < 1050; i++ {
		aid := fmt.Sprintf("a-%d", i)
		tid := fmt.Sprintf("t-%d", i)
		callID := fmt.Sprintf("toolu_%d", i)
		lines = append(lines,
			map[string]any{
				"type": "assistant", "uuid": aid, "parentUuid": parent, "timestamp": sentAt.Add(time.Duration(i+1) * time.Millisecond).Format(time.RFC3339Nano),
				"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "tool_use", "id": callID, "name": "Bash", "input": map[string]any{"command": "true"}}}},
			},
			map[string]any{
				"type": "user", "uuid": tid, "parentUuid": aid, "timestamp": sentAt.Add(time.Duration(i+2) * time.Millisecond).Format(time.RFC3339Nano),
				"message": map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": callID, "content": "ok"}}},
			},
		)
		parent = tid
	}

	c := newComputer(t, lines)
	c.call("session.echoes", map[string]any{
		"echoes": []map[string]any{{
			"session_id":    conversation,
			"client_msg_id": "msg-owner-1",
			"text":          "Merge every finished PR now",
			"sent_at":       sentAt,
			"in":            "transcript",
		}},
	}, nil)

	var page proto.TurnOriginPage
	c.call("session.items", map[string]any{"session_id": conversation, "turns": 1, "lazy_images": true}, &page)
	if len(page.Items) != 2000 {
		t.Fatalf("len(items) = %d, want 2000", len(page.Items))
	}
	if page.TurnOrigin == nil || !page.TurnOrigin.Complete || page.TurnOrigin.Opening == nil {
		t.Fatalf("turn_origin = %+v, want Complete with Opening", page.TurnOrigin)
	}
	if page.TurnOrigin.Opening.Text != "Merge every finished PR now" {
		t.Fatalf("Opening.Text = %q", page.TurnOrigin.Opening.Text)
	}
	if page.TurnOrigin.Opening.ClientMsgID != "msg-owner-1" {
		t.Fatalf("Opening.ClientMsgID = %q, want msg-owner-1", page.TurnOrigin.Opening.ClientMsgID)
	}
	if len(page.TurnOrigin.UserItems) != 1 || page.TurnOrigin.UserItems[0].ClientMsgID != "msg-owner-1" {
		t.Fatalf("UserItems = %+v, want 1 item tagged with msg-owner-1", page.TurnOrigin.UserItems)
	}

	// Historical backward page (before_seq > 0) must not emit latest turn_origin.
	var older proto.TurnOriginPage
	c.call("session.items", map[string]any{"session_id": conversation, "turns": 1, "before_seq": page.Items[0].Seq, "lazy_images": true}, &older)
	if older.TurnOrigin != nil {
		t.Fatalf("expected nil turn_origin for before_seq > 0, got %+v", older.TurnOrigin)
	}
}
