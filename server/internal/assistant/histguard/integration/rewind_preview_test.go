package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The preview says that messages are told again also in a conversation that was never switched or cleared, which has no logical one. It
// does not where the message has no record, nor in an Agent's session, where nothing is told again.
func TestThePreviewOfAPlainConversationSaysWhatIsToldAgain(t *testing.T) {
	at := time.Now().UTC().Add(-time.Hour)
	h := newHistoryTestHarness(t, func(_, method string, params json.RawMessage) (json.RawMessage, error) {
		switch method {
		case assistantwire.DeviceSessionRewindPreview:
			return json.RawMessage(`{"target_item_id":"sup#0","turns":2,"supervision":1,"relayed":1}`), nil
		case assistantwire.DeviceSessionItems:
			var p struct {
				SessionID string `json:"session_id"`
			}
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"history": "h1", "has_more": false, "items": []proto.Item{{ID: "sup#0", Seq: 1, Role: "user", Kind: proto.KindText, TS: at,
				Text: prompts.RelayMessageText("a task asks", &proto.MessageSource{Kind: proto.SourceSupervision}, "relay-of-"+p.SessionID)}}})
		}
		return json.RawMessage(`{}`), nil
	})
	if err := h.store.PutSetting(t.Context(), "assistant.rewind_told", map[string]any{"one": map[string]any{"message": "relay-of-plain", "at": at, "signal": "one"}}); err != nil {
		t.Fatal(err)
	}
	h.devs.setSessions("server", []proto.Session{
		{MachineID: "server", SessionID: "plain", Cwd: "/home/u/.persona/assistant", Agent: "claude", Assistant: true},
		{MachineID: "server", SessionID: "before", Cwd: "/home/u/.persona/assistant", Agent: "claude", Assistant: true}, {MachineID: "server", SessionID: "agent", Cwd: "/home/u/repo", Agent: "claude"}})
	for session, want := range map[string]string{
		"plain":  `{"supervision":1,"relayed":1,"target_item_id":"sup#0","told_again":true,"turns":2}`,
		"before": `{"supervision":1,"relayed":1,"target_item_id":"sup#0","turns":2}`,
		"agent":  `{"supervision":1,"relayed":1,"target_item_id":"sup#0","turns":2}`,
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		var got, wanted assistantwire.RewindPreview
		err := h.peer.Call(ctx, devicewire.MethodCall, devicewire.NodeCall{MachineID: "server", Method: assistantwire.DeviceSessionRewindPreview,
			Params: json.RawMessage(`{"session_id":"` + session + `","target_item_id":"sup#0"}`)}, &got)
		cancel()
		if err != nil {
			t.Fatalf("%s: %v", session, err)
		}
		if err := json.Unmarshal([]byte(want), &wanted); err != nil {
			t.Fatal(err)
		}
		if got != wanted {
			t.Errorf("%s: %+v, want %+v", session, got, wanted)
		}
	}
}
