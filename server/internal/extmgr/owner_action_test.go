package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extmgr/owneraction"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOwnerApprovalProofWireIsSeparateFromLegacyAnswers(t *testing.T) {
	h := newTestManager(t)
	original := assistantwire.OwnerApprovalProof{MessageID: "om_reply", ParentID: "om_card", ChatID: "oc_owner", Text: "同意"}
	action := h.chans.in.actions.Reply(channel.Feishu, original)
	if err := h.chans.in.actions.Take(action, channel.Feishu, "ix_perm", proto.IxPermission, time.Time{}); !errors.Is(err, owneraction.ErrNone) {
		t.Fatalf("legacy typed-answer path gained permission approval: %v", err)
	}
	params, _ := json.Marshal(map[string]any{
		"interaction_id": "ix_perm", "action": action, "channel": channel.Feishu, "kind": proto.IxPermission,
		"approval_reply": true, "message_id": original.MessageID, "parent_id": original.ParentID,
		"chat_id": original.ChatID, "text": original.Text,
	})
	raw, handled, err := h.AppCall(context.Background(), assistantwire.AppCall{AppID: assistantwire.AppInteractions,
		Method: assistantwire.InteractionsOwnerAction, Params: params})
	if err != nil || !handled {
		t.Fatalf("strict owner proof call: handled=%v err=%v", handled, err)
	}
	var out struct {
		Proof assistantwire.OwnerApprovalProof `json:"owner_approval_proof"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Proof != original {
		t.Fatalf("wire proof = %+v, %v", out.Proof, err)
	}
	_, _, err = h.AppCall(context.Background(), assistantwire.AppCall{AppID: assistantwire.AppInteractions,
		Method: assistantwire.InteractionsOwnerAction, Params: params})
	if !errors.Is(err, owneraction.ErrNone) {
		t.Fatalf("wire proof replay: %v", err)
	}
}

// The assistant's interactions.owner_action carries the channel and the card's kind; a call without them (an
// assistant of before #5011) is refused.
func TestOwnerActionCallNeedsChannelAndKind(t *testing.T) {
	h := newTestManager(t)
	call := func(params map[string]any) error {
		p, _ := json.Marshal(params)
		_, _, err := h.AppCall(context.Background(), assistantwire.AppCall{AppID: assistantwire.AppInteractions,
			Method: assistantwire.InteractionsOwnerAction, Params: p})
		return err
	}
	a := h.chans.in.actions.Message(channel.Feishu, proto.IxQuestion)
	if err := call(map[string]any{"interaction_id": "ix_q", "action": a}); !errors.Is(err, owneraction.ErrNone) {
		t.Fatalf("without channel and kind: %v", err)
	}
	if err := call(map[string]any{"interaction_id": "ix_q", "action": a, "channel": channel.Feishu, "kind": proto.IxQuestion}); err != nil {
		t.Fatalf("with them: %v", err)
	}
}

// End to end through a plugin channel's real inbound path: the owner action handed over with a received message
// (channels_extension.go issues it for the channel's typed-answer kinds) approves the plan and permission asked in
// that same channel, answers a question there, cannot be spent through Feishu, and is single use. The unit-level
// card/channel/kind matrix is owneraction/ledger_test.go's; this guards the issuance half of the extension-channel
// text-approval chain (docs/extensions/channels.md"Questions and approvals"), which #5011's tightening must not break.
func TestExtensionChannelTextApprovalEndToEnd(t *testing.T) {
	w := newChannelWorld(t)
	// A message in the plugin channel: the action the hub hands the assistant with it.
	actionFor := func(text string) string {
		before := len(w.received())
		w.receive(t, "m_"+text, text)
		eventually(t, 5*time.Second, "the message handed to the assistant", func() bool { return len(w.received()) > before })
		return w.received()[before].Action
	}
	ownerAction := func(action, kind, ch string) error {
		p, _ := json.Marshal(map[string]any{"interaction_id": "ix_card", "action": action, "kind": kind, "channel": ch})
		_, _, err := w.h.AppCall(context.Background(), assistantwire.AppCall{AppID: assistantwire.AppInteractions,
			Method: assistantwire.InteractionsOwnerAction, Params: p})
		return err
	}
	if err := ownerAction(actionFor("批准"), proto.IxPlan, "examplechat"); err != nil {
		t.Fatalf("the channel's plan approval refused: %v", err)
	}
	if err := ownerAction(actionFor("允许"), proto.IxPermission, "examplechat"); err != nil {
		t.Fatalf("the channel's permission approval refused: %v", err)
	}
	if err := ownerAction(actionFor("北京"), proto.IxQuestion, "examplechat"); err != nil {
		t.Fatalf("the channel's question answer refused: %v", err)
	}
	// The same message action cannot answer a card through another channel, even for a kind that channel takes.
	if err := ownerAction(actionFor("1"), proto.IxPlan, channel.Feishu); !errors.Is(err, owneraction.ErrNone) {
		t.Fatalf("the channel's action spent through Feishu: %v", err)
	}
	last := actionFor("2")
	if err := ownerAction(last, proto.IxPlan, "examplechat"); err != nil {
		t.Fatalf("spend: %v", err)
	}
	if err := ownerAction(last, proto.IxPlan, "examplechat"); !errors.Is(err, owneraction.ErrNone) {
		t.Fatalf("spent twice: %v", err)
	}
}
