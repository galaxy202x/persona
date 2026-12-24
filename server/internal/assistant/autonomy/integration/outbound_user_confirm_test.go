package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A message a gated command sends as the owner waits for their card until they turn assistant.outbound_user_confirm
// off, and an Agent that asks to turn it off only raises a card of its own.
func TestGatedSendAsOwnerFollowsOutboundUserConfirm(t *testing.T) {
	svc, hub, st := seedTrustedService(t, settings.OrchestrationAutonomous)
	const text = "The build is green."
	sends := func(id string, mentions ...string) bool {
		t.Helper()
		params, err := json.Marshal(map[string]any{"interaction": proto.Interaction{
			ID: id, MachineID: "server", SessionID: "lead-sess", Kind: proto.IxPermission, ToolName: "IM Gate",
			Summary: "Send a message as you", OutwardWrite: true, WriteOperation: true, EditableText: text,
			ToolInput:      json.RawMessage(`{"command":"ex POST /conversations/7000000000000000001/messages '{\"text\":\"The build is green.\"}'"}`),
			GatedCommand:   &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, LineCount: 1, References: []string{"ex POST"}},
			MessagePreview: &proto.ApprovalMessagePreview{TargetID: "7000000000000000001", Body: text, Mentions: mentions},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return autonomously(t, hub, id, func(ctx context.Context) bool {
			out, _, err := svc.NodeRequest(ctx, "server", "interaction.create", params)
			r, _ := out.(proto.Resolution)
			return err == nil && r.Allow != nil && *r.Allow && r.AnsweredBy == proto.AnsweredByAssistant
		})
	}

	if sends("ix_default") {
		t.Fatal("the default let a message out without a card")
	}
	card := toolWantsCard(t, svc, hub, assistant.ToolCall{Name: settings.ToolName, MachineID: "server", SessionID: "main-sess",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.outbound_user_confirm","value":false}`)})
	if card.DecisionClass != proto.DecisionOutward {
		t.Fatalf("decision class %q", card.DecisionClass)
	}
	if sends("ix_not_approved") {
		t.Fatal("asking for the change was enough to change it")
	}

	if err := st.PutSetting(t.Context(), settings.OutboundUserConfirmKey, false); err != nil {
		t.Fatal(err)
	}
	if !sends("ix_off", "Alice") {
		t.Fatal("still asked with the setting off")
	}
	if sends("ix_everyone", "all") {
		t.Fatal("a message to everyone went out without a card")
	}

	var audit assistantwire.AutonomousAuditList
	rec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit", "full", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &audit); err != nil || audit.Total != 1 || audit.Entries[0].CallerSessionID != "lead-sess" {
		t.Fatalf("audit = %s, %v", rec.Body.String(), err)
	}
	if strings.Contains(rec.Body.String(), text) {
		t.Fatal("the audit kept the message text")
	}
}
