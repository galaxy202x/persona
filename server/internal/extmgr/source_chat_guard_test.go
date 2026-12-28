package extmgr

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// putChannelAnchor seeds the persisted channel anchor the guard reads.
func putChannelAnchor(t *testing.T, ms *memStore, machine, session, chatID string, previous ...map[string]any) {
	t.Helper()
	entry := map[string]any{
		"contribution": "larkx",
		"chat_id":      chatID,
		"reply_to":     "msg-1",
		"sequence":     57,
	}
	if len(previous) > 0 {
		entry["previous"] = previous
	}
	state := map[string]any{"channel_anchor": map[string]any{machine + "/" + session: entry}}
	if err := ms.PutSetting(context.Background(), channelsStateKey, state); err != nil {
		t.Fatal(err)
	}
}

func resultText(res proto.ToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

func TestCallConnectorGuardNeverOpensCardForText(t *testing.T) {
	ms := newMemStore()
	putChannelAnchor(t, ms, "box", "sess-card", "chat-card")
	cards := 0
	h := &Manager{
		store: ms,
		opts: Options{Ask: func(context.Context, proto.Interaction) (proto.Resolution, error) {
			cards++
			allow := false
			return proto.Resolution{Allow: &allow}, nil
		}},
	}
	res := h.callConnector(context.Background(), asker{machine: "box", session: "sess-card"},
		"larkx_send", json.RawMessage(`{"chat":"chat-card","text":"dup"}`))
	if !res.IsError {
		t.Fatalf("guard result must be an error tool result, got %+v", res)
	}
	if cards != 0 {
		t.Fatalf("a phone approval was requested %d times despite the hard refusal", cards)
	}
	if got := resultText(res); !strings.Contains(got, "只传") && !strings.Contains(got, "image") {
		t.Fatalf("refusal must explain the media-only path: %q", got)
	}
}

type larkxMediaTestConnector struct {
	doArgs []json.RawMessage
}

func (*larkxMediaTestConnector) ID() string   { return "larkx" }
func (*larkxMediaTestConnector) Name() string { return "LarkX" }
func (*larkxMediaTestConnector) Manifest() connector.Manifest {
	return connector.Manifest{
		Capabilities:  []connector.Capability{connector.CapStatus, connector.CapActions},
		ConfirmAlways: []string{"larkx_*"},
	}
}
func (*larkxMediaTestConnector) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (*larkxMediaTestConnector) Actions() []proto.Tool {
	return []proto.Tool{{Name: "larkx_send"}, {Name: "larkx_send_dm"}}
}
func (*larkxMediaTestConnector) Describe(_ context.Context, name string, _ json.RawMessage) (connector.Action, string, error) {
	return connector.Action{Name: name, Visible: "chat"}, "send", nil
}
func (c *larkxMediaTestConnector) Do(_ context.Context, _ string, args json.RawMessage) (string, error) {
	c.doArgs = append(c.doArgs, args)
	return "ok", nil
}

// A textless media send passes the duplicate guard, backfills the source topic,
// and still goes through the normal prepared phone confirmation; approval
// applies the exact backfilled payload hash.
func TestCallConnectorGuardAllowsMediaAndOpensCard(t *testing.T) {
	h := newTestManager(t)
	ms := newMemStore()
	putChannelAnchor(t, ms, "box", "sess-card-media", "chat-card")
	h.store = ms
	h.connectors = h.newConnectors(nil)
	larkx := &larkxMediaTestConnector{}
	if err := h.addConnector(larkx); err != nil {
		t.Fatal(err)
	}

	var capturedIX proto.Interaction
	var capturedOp approval.Operation
	prepared := 0
	h.opts.AskPrepared = func(_ context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		prepared++
		capturedIX, capturedOp = ix, op
		return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
	}
	h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
		t.Fatal("Ask must not run when AskPrepared is wired")
		return proto.Resolution{}, nil
	}

	res := h.callConnector(context.Background(), asker{machine: "box", session: "sess-card-media"},
		"persona_tool_call", json.RawMessage(`{"name":"larkx_send","arguments":{"chat":"chat-card","image":"/tmp/a.png"}}`))
	if res.IsError {
		t.Fatalf("clarifying result expected, got error %+v", res)
	}
	if prepared != 1 {
		t.Fatalf("media-only send must reach the normal confirmation, prepared=%d", prepared)
	}
	if capturedIX.ToolName != "larkx_send" {
		t.Fatalf("fold envelope must resolve to the inner tool, got %q", capturedIX.ToolName)
	}
	var input struct {
		ReplyTo string `json:"reply_to"`
		Image   string `json:"image"`
	}
	if err := json.Unmarshal(capturedIX.ToolInput, &input); err != nil {
		t.Fatalf("card input not JSON: %v (%s)", err, capturedIX.ToolInput)
	}
	if input.ReplyTo != "msg-1" || input.Image != "/tmp/a.png" {
		t.Fatalf("card input must carry image and source reply_to, got %s", capturedIX.ToolInput)
	}

	allow := true
	if _, err := capturedOp.Apply(context.Background(), proto.Resolution{Allow: &allow}); err != nil {
		t.Fatalf("approved media send must apply, got %v", err)
	}
	if len(larkx.doArgs) != 1 {
		t.Fatalf("Do calls = %d, want 1", len(larkx.doArgs))
	}
	var sent struct {
		ReplyTo string `json:"reply_to"`
		Image   string `json:"image"`
	}
	if err := json.Unmarshal(larkx.doArgs[0], &sent); err != nil {
		t.Fatal(err)
	}
	if sent.ReplyTo != "msg-1" || sent.Image != "/tmp/a.png" {
		t.Fatalf("connector received %s", larkx.doArgs[0])
	}
}
