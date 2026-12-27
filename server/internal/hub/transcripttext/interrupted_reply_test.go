package transcripttext

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMarkSettledAfterRecoveryNotice(t *testing.T) {
	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"}
	placeholder := proto.Item{
		ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true,
	}
	noticeID := replyNoticeID("box", "chat", "u1#0")
	var gotReq assistantwire.HTTPRequest
	call := func(_ context.Context, req assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		gotReq = req
		body := map[string]any{"items": []assistantwire.FeedItem{{
			ID:           noticeID,
			Conversation: "chat", Kind: assistantwire.FeedNotice,
		}}}
		raw, _ := json.Marshal(body)
		return assistantwire.HTTPResponse{Status: 200, Body: raw}, nil
	}

	got := MarkSettled(t.Context(), "box", "chat", []proto.Item{owner, placeholder}, call)
	if got[1].Kind != proto.KindNotice || got[1].Text != "已中断" {
		t.Fatalf("placeholder = %+v, want interrupted notice", got[1])
	}
	if gotReq.Path != "/api/v1/assistant/conversations/chat/feed" || gotReq.Header[assistantwire.RoleHeader][0] != "full" {
		t.Fatalf("unexpected manager request: %+v", gotReq)
	}
	if placeholder.Kind != proto.KindText {
		t.Fatalf("input item mutated: %+v", placeholder)
	}
}

func TestMarkSettledUsesOwnerBeforeLastPlaceholderInMultiTurnPage(t *testing.T) {
	first := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "first"}
	firstReply := proto.Item{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "answer"}
	owner := proto.Item{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "second"}
	placeholder := proto.Item{
		ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true,
	}
	noticeID := replyNoticeID("box", "chat", owner.ID)
	var requestedOwner string
	call := func(_ context.Context, req assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		requestedOwner = req.Path
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: noticeID, Conversation: "chat", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: 200, Body: body}, nil
	}

	got := MarkSettled(t.Context(), "box", "chat",
		[]proto.Item{first, firstReply, owner, placeholder}, call)
	if got[3].Kind != proto.KindNotice || got[3].Text != "已中断" {
		t.Fatalf("placeholder = %+v, want notice for the latest turn", got[3])
	}
	if requestedOwner == "" {
		t.Fatal("manager feed was not queried")
	}
}

func TestMarkSettledAcceptsChannelOwnerBeforePlaceholder(t *testing.T) {
	owner := proto.Item{
		ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText,
		Text: "channel message", From: "other-chat",
		Source: &proto.MessageSource{Kind: proto.SourceConversation},
	}
	placeholder := proto.Item{
		ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true,
	}
	noticeID := replyNoticeID("box", "chat", owner.ID)
	call := func(_ context.Context, _ assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: noticeID, Conversation: "chat", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: 200, Body: body}, nil
	}

	got := MarkSettled(t.Context(), "box", "chat", []proto.Item{owner, placeholder}, call)
	if got[1].Kind != proto.KindNotice {
		t.Fatalf("channel owner placeholder = %+v, want interrupted notice", got[1])
	}
}

func TestMarkSettledSkipsAnswerAgainFollowUpWhenChoosingOwner(t *testing.T) {
	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"}
	followUp := proto.Item{
		ID: "u2#0", Seq: 2, Role: "user", Kind: proto.KindText,
		Injected: &proto.Injected{State: "answer_again"},
	}
	placeholder := proto.Item{
		ID: "a1#0", Seq: 3, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true,
	}
	noticeID := replyNoticeID("box", "chat", owner.ID)
	call := func(_ context.Context, _ assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: noticeID, Conversation: "chat", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: 200, Body: body}, nil
	}

	got := MarkSettled(t.Context(), "box", "chat", []proto.Item{owner, followUp, placeholder}, call)
	if got[2].Kind != proto.KindNotice {
		t.Fatalf("placeholder = %+v, want notice bound to the original owner", got[2])
	}
}

func TestMarkSettledWithoutNoticeKeepsPlaceholder(t *testing.T) {
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true},
	}
	call := func(context.Context, assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		return assistantwire.HTTPResponse{Status: 200, Body: []byte(`{"items":[]}`)}, nil
	}
	got := MarkSettled(t.Context(), "box", "chat", items, call)
	if got[1].Kind != proto.KindText {
		t.Fatalf("kind = %q, want text while recovery is unsettled", got[1].Kind)
	}
}

func TestMarkSettledFailsOpen(t *testing.T) {
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true},
	}
	for _, tc := range []struct {
		name   string
		status int
		err    error
	}{
		{name: "offline", err: errors.New("offline")},
		{name: "old route", status: 404},
		{name: "bad body", status: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := func(context.Context, assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
				if tc.name == "bad body" {
					return assistantwire.HTTPResponse{Status: tc.status, Body: []byte("{")}, nil
				}
				return assistantwire.HTTPResponse{Status: tc.status}, tc.err
			}
			got := MarkSettled(t.Context(), "box", "chat", items, call)
			if got[1].Kind != proto.KindText {
				t.Fatalf("kind = %q, want fail-open text", got[1].Kind)
			}
		})
	}
}

func TestMarkSettledDoesNotAttributeWakeTurnToOlderOwner(t *testing.T) {
	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText}
	oldPlaceholder := proto.Item{
		ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "answer",
	}
	wake := proto.Item{ID: "w1#0", Seq: 3, Role: "user", Kind: proto.KindText, Wake: true}
	wakePlaceholder := proto.Item{
		ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true,
	}
	oldNoticeID := replyNoticeID("box", "chat", owner.ID)
	call := func(_ context.Context, _ assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: oldNoticeID, Conversation: "chat", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: 200, Body: body}, nil
	}

	got := MarkSettled(t.Context(), "box", "chat",
		[]proto.Item{owner, oldPlaceholder, wake, wakePlaceholder}, call)
	if got[3].Kind != proto.KindText {
		t.Fatalf("wake placeholder = %+v, want fail-open text rather than older owner notice", got[3])
	}
}

func TestMarkSettledIgnoresUnrelatedNoticeWithSameRef(t *testing.T) {
	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText}
	placeholder := proto.Item{
		ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true,
	}
	call := func(_ context.Context, _ assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: "some-other-notice", Conversation: "chat", Kind: assistantwire.FeedNotice, Ref: owner.ID,
		}}})
		return assistantwire.HTTPResponse{Status: 200, Body: body}, nil
	}

	got := MarkSettled(t.Context(), "box", "chat", []proto.Item{owner, placeholder}, call)
	if got[1].Kind != proto.KindText {
		t.Fatalf("unrelated notice matched: %+v", got[1])
	}
}

func TestMarkSettledSkipsRealModelTextAndMissingOwner(t *testing.T) {
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "No response requested."},
	}
	called := false
	call := func(context.Context, assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		called = true
		return assistantwire.HTTPResponse{Status: 200}, nil
	}
	got := MarkSettled(t.Context(), "box", "chat", items, call)
	if called || got[1].Kind != proto.KindText {
		t.Fatalf("called=%v item=%+v", called, got[1])
	}

	items[1].RuntimePlaceholder = true
	items = items[1:]
	got = MarkSettled(t.Context(), "box", "chat", items, call)
	if called || got[0].Kind != proto.KindText {
		t.Fatalf("missing owner called=%v item=%+v", called, got[0])
	}
}

// TestRefreshPageSpansOnlyTheChangedItem keeps the node page's own bounds off a one-item update: a client that has not
// received the rows before it must see a gap, not coverage through the end of the page.
func TestRefreshPageSpansOnlyTheChangedItem(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{
		"session_id": "chat", "history": "h1", "clear_floor_seq": 3,
		"to_seq": 140, "committed_to_seq": 130,
		"has_more": true, "more_after": true, "batch_more": true, "backlog": true,
		"tail_branches": []map[string]any{{"id": "b1"}},
		"items": []proto.Item{
			{ID: "u1#0", Seq: 100, Role: "user", Kind: proto.KindText},
			{ID: "a1#0", Seq: 105, Role: "assistant", Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true},
		},
	})
	call := func(context.Context, assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID:           replyNoticeID("box", "chat", "u1#0"),
			Conversation: "chat", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: 200, Body: body}, nil
	}
	out, ok := RefreshPage(t.Context(), "box", "chat", raw, call)
	if !ok {
		t.Fatal("RefreshPage did not accept the page")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(out, &fields); err != nil {
		t.Fatal(err)
	}
	var items []proto.Item
	if err := json.Unmarshal(fields["items"], &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Kind != proto.KindNotice || items[0].Seq != 105 {
		t.Fatalf("items = %+v, want only the interrupted reply", items)
	}
	delete(fields, "items")
	want := map[string]string{"session_id": `"chat"`, "history": `"h1"`, "clear_floor_seq": "3", "from_seq": "104", "to_seq": "105"}
	for name, value := range want {
		if got := string(fields[name]); got != value {
			t.Errorf("%s = %s, want %s", name, got, value)
		}
		delete(fields, name)
	}
	if len(fields) != 0 {
		t.Errorf("page-level fields left on a one-item update: %v", fields)
	}
}

// TestMarkPageFindsOwnerBeforeCatchUp covers a gap fill that starts after the user's message: the page has the
// placeholder but not its owner, and must not turn a shown interruption back into the runtime's English text.
func TestMarkPageFindsOwnerBeforeCatchUp(t *testing.T) {
	owner := proto.Item{ID: "u1#0", Seq: 100, Role: "user", Kind: proto.KindText}
	tool := proto.Item{ID: "t1", Seq: 101, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1"}
	placeholder := proto.Item{ID: "a1#0", Seq: 105, Role: "assistant", Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true}
	nodeCalls := 0
	node := func(_ context.Context, _ string, _ any, out any) error {
		nodeCalls++
		raw, _ := json.Marshal(map[string]any{"items": []proto.Item{owner, tool, placeholder}})
		return json.Unmarshal(raw, out)
	}
	call := func(context.Context, assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: replyNoticeID("box", "chat", owner.ID), Conversation: "chat", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: 200, Body: body}, nil
	}
	got := MarkPage(t.Context(), "box", "chat", []proto.Item{tool, placeholder}, node, call)
	if nodeCalls != 1 || got[1].Kind != proto.KindNotice || got[0].Kind != proto.KindToolUse {
		t.Fatalf("calls=%d items=%+v, want the reply interrupted", nodeCalls, got)
	}
	real := placeholder
	real.RuntimePlaceholder = false
	got = MarkPage(t.Context(), "box", "chat", []proto.Item{tool, real}, node, call)
	if nodeCalls != 1 || got[1].Kind != proto.KindText {
		t.Fatalf("calls=%d items=%+v, want the model's own text", nodeCalls, got)
	}
}

func TestMarkItemUsesLatestTurnPage(t *testing.T) {
	item := proto.Item{ID: "a1#0", Role: "assistant", Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true}
	nodeCalls := 0
	node := func(_ context.Context, _ string, _ any, out any) error {
		nodeCalls++
		page := struct {
			Items   []proto.Item `json:"items"`
			HasMore bool         `json:"has_more"`
		}{Items: []proto.Item{
			{ID: "u1#0", Role: "user", Kind: proto.KindText},
			item,
		}, HasMore: false}
		raw, _ := json.Marshal(page)
		return json.Unmarshal(raw, out)
	}
	call := func(context.Context, assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID:           replyNoticeID("box", "chat", "u1#0"),
			Conversation: "chat", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: 200, Body: body}, nil
	}
	got := MarkItem(t.Context(), "box", "chat", item, node, call)
	if nodeCalls != 1 || got.Kind != proto.KindNotice {
		t.Fatalf("calls=%d item=%+v", nodeCalls, got)
	}
}
