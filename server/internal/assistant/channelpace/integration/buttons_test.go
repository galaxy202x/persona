//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// buttonHub has one card up and a channel that draws buttons; calls are what the assistant asked of it.
type buttonHub struct {
	conversationHub
	card  proto.Interaction
	take  error // how a message with buttons is taken
	calls chan assistant.AppCall
}

func (h *buttonHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistantwire.DeviceInteractionsList {
		return json.Marshal(map[string]any{"interactions": []proto.Interaction{h.card}})
	}
	return h.conversationHub.DeviceCall(ctx, call)
}

func (h *buttonHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	switch {
	case call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsList:
		return json.Marshal(map[string]any{"channels": []channel.View{{ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, State: channel.StateConnected, Capabilities: channel.Capabilities{MaxText: 4000, Asks: channel.AsksButtons}}}})
	case call.AppID == assistant.AppInteractions && call.Method == assistant.InteractionsResolve:
		h.calls <- call
		return json.RawMessage(`{"ok":true}`), nil
	case call.AppID == assistant.AppChannels:
		h.calls <- call
		if h.take != nil && strings.Contains(string(call.Params), `"ask"`) && strings.Contains(string(call.Params), `"actions"`) {
			return nil, h.take
		}
		return json.RawMessage(`{"message_id":"501"}`), nil
	}
	return h.conversationHub.AppCall(ctx, call)
}

func (h *buttonHub) next(t *testing.T, method string) map[string]any {
	t.Helper()
	select {
	case call := <-h.calls:
		var p map[string]any
		if err := json.Unmarshal(call.Params, &p); err != nil || call.Method != method {
			t.Fatalf("%s %s, %v; want %s", call.Method, call.Params, err, method)
		}
		return p
	case <-time.After(10 * time.Second):
		t.Fatalf("no %s", method)
		return nil
	}
}

func buttons(t *testing.T, take error) (*assistant.Service, *buttonHub) {
	t.Helper()
	h := &buttonHub{conversationHub: conversationHub{sent: map[string][]string{}}, take: take, calls: make(chan assistant.AppCall, 16),
		card: proto.Interaction{ID: "ix_1", MachineID: machine, SessionID: session, Kind: proto.IxPermission, ToolName: "example_tool", Summary: "make deploy", CreatedAt: time.Now().Round(0)}}
	raw, _ := json.Marshal(map[string]any{"runs": []*channel.Run{{ID: "examplechat_a1", Channel: "examplechat", MachineID: machine, SessionID: session,
		ReplyTo: "a1", MsgIDs: []string{"examplechat-a1"}, Started: time.Now(), Seen: true}}})
	store := &platformtest.MemStore{}
	store.SetRaw("channels.state", raw)
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	t.Cleanup(s.Close)
	s.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: h.card})
	return s, h
}

// The way through the service: the question goes with its buttons, the press answers this asking with the press's action,
// and the end of the card, wherever it came from, changes the message.
func TestQuestionWithButtonsThroughTheService(t *testing.T) {
	t.Parallel()
	s, h := buttons(t, nil)
	sent := h.next(t, assistant.ChannelsSend)
	ask, _ := sent["ask"].(map[string]any)
	token, _ := ask["token"].(string)
	if sent["channel"] != "examplechat" || sent["kind"] != channel.OutAsk || token != channel.AskToken("examplechat", "ix_1", h.card.CreatedAt) {
		t.Fatalf("sent %v", sent)
	}
	press := assistantwire.ChannelPress{Channel: "examplechat", MessageID: "501", Token: token, Button: "allow", Action: "oa_1"}
	out, err := s.ChannelPress(t.Context(), func(v any) error {
		*v.(*assistantwire.ChannelPress) = press
		return nil
	})
	if r, _ := out.(wire.ChannelPressResult); err != nil || r.Status != wire.ChannelPressStatusAnswered {
		t.Fatalf("press: %+v, %v", out, err)
	}
	answer := h.next(t, assistant.InteractionsResolve)
	if answer["interaction_id"] != "ix_1" || answer["action"] != "oa_1" || answer["channel"] != "examplechat" || answer["created_at"] == nil {
		t.Fatalf("answered with %v", answer)
	}
	yes := true
	s.InteractionEnded(t.Context(), assistant.InteractionEnded{Interaction: h.card, Resolution: &proto.Resolution{Allow: &yes}})
	edit := h.next(t, assistantwire.ChannelsEdit)
	if text, _ := edit["text"].(string); edit["message_id"] != "501" || edit["channel"] != "examplechat" || !strings.Contains(text, "make deploy") {
		t.Fatalf("edited %v", edit)
	}
}

// A chat app that turns the buttons down gets the question in text.
func TestButtonsTurnedDownThroughTheService(t *testing.T) {
	t.Parallel()
	_, h := buttons(t, &rpc.Error{Code: assistantwire.CodeNoButtons, Message: "no"})
	if first := h.next(t, assistant.ChannelsSend); first["ask"] == nil {
		t.Fatalf("sent first %v", first)
	}
	if second := h.next(t, assistant.ChannelsSend); second["ask"] != nil || !strings.Contains(second["text"].(string), "Reply “allow”") {
		t.Fatalf("sent then %v", second)
	}
	_, h = buttons(t, errors.New("timeout"))
	h.next(t, assistant.ChannelsSend)
	select {
	case call := <-h.calls:
		t.Fatalf("sent again: %s %s", call.Method, call.Params)
	case <-time.After(300 * time.Millisecond):
	}
}
