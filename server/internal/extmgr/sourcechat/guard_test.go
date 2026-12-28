package sourcechat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/connector"
)

type memStore struct{ state map[string]any }

func (m *memStore) Setting(_ context.Context, key string, out any) (bool, error) {
	raw, ok := m.state[key]
	if !ok {
		return false, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, out)
}

func putAnchor(t *testing.T, st *memStore, machine, session, chatID string, replyTo string) {
	t.Helper()
	st.state[ChannelsStateKey] = map[string]any{
		"channel_anchor": map[string]any{
			machine + "/" + session: map[string]any{
				"contribution": "larkx", "chat_id": chatID, "reply_to": replyTo, "sequence": 57,
			},
		},
	}
}

func newGuard(st *memStore, peer PeerResolver) Guard {
	return NewGuard(st, peer)
}

func TestMediaOnlyPassesInEveryWireForm(t *testing.T) {
	st := &memStore{state: map[string]any{}}
	putAnchor(t, st, "box", "sess-media", "chat-779", "msg-1")
	g := newGuard(st, nil)

	cases := []struct {
		name string
		tool string
		args string
	}{
		{"image only", "larkx_send", `{"chat":"chat-779","image":"/tmp/a.png"}`},
		{"file only", "larkx_send", `{"chat":"chat-779","file":"/tmp/a.zip"}`},
		{"image and file", "larkx_send", `{"chat":"chat-779","image":"/tmp/a.png","file":"/tmp/a.zip"}`},
		{"blank text", "larkx_send", `{"chat":"chat-779","text":"  \n\t","image":"/tmp/a.png"}`},
		{"ideographic blank text", "larkx_send", `{"chat":"chat-779","text":"　","file":"/tmp/a.zip"}`},
		{"folded envelope", "persona_tool_call", `{"name":"larkx_send","arguments":{"chat":"chat-779","file":"/tmp/a.zip"}}`},
		{"legacy fold alias", "persona_call", `{"name":"larkx_send","arguments":{"chat":"chat-779","image":"/tmp/a.png"}}`},
		{"mcp name", "mcp__larkx__larkx_send", `{"chat":"chat-779","image":"/tmp/a.png"}`},
		{"flattened mcp name", "mcp_larkx_larkx_send", `{"chat":"chat-779","file":"/tmp/a.zip"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := g.Check(context.Background(), "sess-media", tc.tool, json.RawMessage(tc.args))
			if got.Blocked() {
				t.Fatalf("media-only send must pass: %q", got.Text())
			}
			if tc.tool == "persona_tool_call" || tc.tool == "persona_call" {
				if got.Name() != ToolSend {
					t.Fatalf("fold must dispatch inner tool, got %q", got.Name())
				}
				var inner map[string]any
				if err := json.Unmarshal(got.Args(), &inner); err != nil || inner["chat"] != "chat-779" {
					t.Fatalf("inner args wrong: %s (%v)", got.Args(), err)
				}
			}
		})
	}
}

func TestDMPeerMediaPasses(t *testing.T) {
	st := &memStore{state: map[string]any{}}
	putAnchor(t, st, "box", "sess-dm", "dm-chat", "msg-9")
	g := newGuard(st, func(_ context.Context, chatID string) (string, bool, error) {
		if chatID == "dm-chat" {
			return "peer-9", true, nil
		}
		return "", false, nil
	})
	got := g.Check(context.Background(), "sess-dm", "larkx_send_dm",
		json.RawMessage(`{"user":"peer-9","image":"/tmp/a.png"}`))
	if got.Blocked() {
		t.Fatalf("media-only DM must pass: %q", got.Text())
	}
}

func TestTextStillBlockedAndNamesCorrectPractice(t *testing.T) {
	st := &memStore{state: map[string]any{}}
	putAnchor(t, st, "box", "sess-text", "chat-779", "msg-1")
	g := newGuard(st, nil)
	for _, args := range []string{
		`{"chat":"chat-779","text":"caption","image":"/tmp/a.png"}`,
		`{"chat":"chat-779","text":"hello"}`,
		`{"chat":"chat-779","text":"你好","file":"/tmp/a.zip"}`,
	} {
		got := g.Check(context.Background(), "sess-text", "larkx_send", json.RawMessage(args))
		if !got.Blocked() {
			t.Fatalf("text send must be blocked: %s", args)
		}
		if !strings.Contains(got.Text(), "只传") && !strings.Contains(got.Text(), "image") {
			t.Fatalf("refusal must describe media-only practice: %q", got.Text())
		}
	}
}

func TestGuestStaysBlockedForMedia(t *testing.T) {
	st := &memStore{state: map[string]any{}}
	putAnchor(t, st, "box", "sess-guest", "chat-779", "msg-1")
	g := newGuard(st, nil)
	scopeCtx := connector.WithSpaceToolCallScope(context.Background(), true, "", true, true, "sess-guest",
		connector.SpaceBinding{})
	got := g.Check(scopeCtx, "sess-guest", "larkx_send",
		json.RawMessage(`{"chat":"chat-779","image":"/tmp/a.png"}`))
	if !got.Blocked() {
		t.Fatal("scope-marked guest media send must be blocked")
	}
	visitorCtx := requestrole.WithVisitor(context.Background(), "visitor-root")
	if got := g.Check(visitorCtx, "sess-guest", "larkx_send",
		json.RawMessage(`{"chat":"chat-779","image":"/tmp/a.png"}`)); !got.Blocked() {
		t.Fatal("visitor-marked media send must be blocked")
	}
	// An unmarked direct call is not classified here.
	if got := g.Check(context.Background(), "sess-guest", "larkx_send",
		json.RawMessage(`{"chat":"chat-779","image":"/tmp/a.png"}`)); got.Blocked() {
		t.Fatal("unmarked direct call must pass the media exception")
	}
}

func TestReplyToBackfill(t *testing.T) {
	st := &memStore{state: map[string]any{}}
	putAnchor(t, st, "box", "sess-topic", "chat-779", "msg-1")
	g := newGuard(st, nil)

	args := json.RawMessage(`{"chat":"chat-779","image":"/tmp/a.png"}`)
	got := g.Check(context.Background(), "sess-topic", "larkx_send", args)
	if got.Blocked() {
		t.Fatalf("must pass: %q", got.Text())
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(got.Args(), &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["reply_to"]) != `"msg-1"` {
		t.Fatalf("reply_to not backfilled: %s", got.Args())
	}
	if strings.Contains(string(args), "reply_to") {
		t.Fatalf("input must not be mutated: %s", args)
	}

	explicit := json.RawMessage(`{"chat":"chat-779","file":"/tmp/a.zip","reply_to":"msg-other"}`)
	got = g.Check(context.Background(), "sess-topic", "larkx_send", explicit)
	if got.Blocked() || string(got.Args()) != string(explicit) {
		t.Fatalf("explicit reply_to must be preserved: blocked=%v args=%s", got.Blocked(), got.Args())
	}

	textArgs := json.RawMessage(`{"chat":"chat-779","text":"hi","image":"/tmp/a.png"}`)
	got = g.Check(context.Background(), "sess-topic", "larkx_send", textArgs)
	if !got.Blocked() || string(got.Args()) != string(textArgs) {
		t.Fatalf("blocked text call must not be mutated: %s", got.Args())
	}
}

func TestOtherDestinationsAndPreviousAnchor(t *testing.T) {
	st := &memStore{state: map[string]any{}}
	st.state[ChannelsStateKey] = map[string]any{
		"channel_anchor": map[string]any{
			"box/sess-retarget": map[string]any{
				"contribution": "larkx", "chat_id": "chat-new", "reply_to": "msg-new", "sequence": 2,
				"previous": []map[string]any{{"contribution": "larkx", "chat_id": "chat-old", "reply_to": "msg-old", "sequence": 1}},
			},
		},
	}
	g := newGuard(st, nil)
	// Current chat media passes.
	if got := g.Check(context.Background(), "sess-retarget", "larkx_send",
		json.RawMessage(`{"chat":"chat-new","file":"/tmp/a.zip"}`)); got.Blocked() {
		t.Fatal("current chat media must pass")
	}
	// A previous destination stays on the normal gate, not hard-refused.
	if got := g.Check(context.Background(), "sess-retarget", "larkx_send",
		json.RawMessage(`{"chat":"chat-old","file":"/tmp/a.zip"}`)); got.Blocked() {
		t.Fatal("previous chat media must not be hard-refused")
	}
	// Another session is untouched.
	if got := g.Check(context.Background(), "sess-other", "larkx_send",
		json.RawMessage(`{"chat":"chat-new","image":"/tmp/a.png"}`)); got.Blocked() {
		t.Fatal("unrelated session must not be blocked")
	}
}
