package autonomy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

// unreadableSettings fails every read.
type unreadableSettings struct{ *memSettingStore }

func (unreadableSettings) Setting(context.Context, string, any) (bool, error) {
	return false, errors.New("database is away")
}

func confirmStore(t *testing.T, raw string) *memSettingStore {
	t.Helper()
	st := newMemSettingStore()
	if raw != "" {
		st.vals[settings.OutboundUserConfirmKey] = []byte(raw)
	}
	return st
}

// previewedSend is the card of one gated send whose recipient and whole text the node could read.
func previewedSend(edit func(*proto.Interaction)) proto.Interaction {
	ix := proto.Interaction{
		Kind: proto.IxPermission, MachineID: "srv", SessionID: "lead-1", ToolName: "IM Gate",
		OutwardWrite: true, WriteOperation: true, EditableText: "The build is green.",
		GatedCommand:   &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, LineCount: 1, References: []string{"ex POST"}},
		MessagePreview: &proto.ApprovalMessagePreview{TargetID: "7000000000000000001", Body: "The build is green."},
		ToolInput:      json.RawMessage(`{"command":"ex POST /conversations/7000000000000000001/messages '{\"text\":\"The build is green.\"}'"}`),
	}
	if edit != nil {
		edit(&ix)
	}
	return ix
}

// replyByMessage is the card of one reply that names the message it answers and no chat.
func replyByMessage() proto.Interaction {
	return previewedSend(func(ix *proto.Interaction) {
		ix.MessagePreview.TargetID = ""
		ix.ToolInput = json.RawMessage(`{"command":"ex POST /messages/7000000000000000002/replies '{\"text\":\"The build is green.\"}'"}`)
	})
}

func runAgentCard(t *testing.T, st SettingStore, caller TrustDecision, ix proto.Interaction, authLink, privateSpace bool) bool {
	t.Helper()
	res, ok := ExecuteAgentCard(t.Context(), NewEngine(), st, caller, ix, authLink, privacy(privateSpace))
	if ok && (res.Allow == nil || !*res.Allow) {
		t.Fatalf("handled without an allow: %+v", res)
	}
	return ok
}

// Until the owner saves a readable false, a message sent as them waits for their card.
func TestOutboundUserConfirmKeepsCardByDefault(t *testing.T) {
	leader := EvaluateCaller(NewCallerContext("autonomous", "srv", "lead-1").WithRoles(false, true, false, false))
	for name, st := range map[string]SettingStore{
		"never saved":    confirmStore(t, ""),
		"on":             confirmStore(t, `true`),
		"null":           confirmStore(t, `null`),
		"not a boolean":  confirmStore(t, `"off"`),
		"cannot be read": unreadableSettings{confirmStore(t, `false`)},
		"no store":       nil,
	} {
		if runAgentCard(t, st, leader, previewedSend(nil), false, false) || runAgentCard(t, st, leader, replyByMessage(), false, false) {
			t.Errorf("%s: the message went out without a card", name)
		}
	}
	// The gate itself knows nothing of the setting: only ExecuteAgentCard reads it.
	if gate := EvaluateAgentCard(leader, previewedSend(nil), false, privacy(false)); gate.Allowed() || gate.Reason() != "outbound_user_identity_owner_approval_required" {
		t.Fatalf("allowed=%v reason=%q", gate.Allowed(), gate.Reason())
	}
}

func TestOutboundUserConfirmOff(t *testing.T) {
	leader := EvaluateCaller(NewCallerContext("autonomous", "srv", "lead-1").WithRoles(false, true, false, false))
	off := confirmStore(t, `false`)

	allowed := map[string]proto.Interaction{
		"send": previewedSend(nil),
		"reply in a topic": previewedSend(func(ix *proto.Interaction) {
			ix.MessagePreview.TargetKind = proto.ApprovalMessageTargetTopic
			ix.ToolInput = json.RawMessage(`{"command":"ex POST /messages/7000000000000000002/replies '{\"text\":\"The build is green.\"}'"}`)
		}),
		"reply that names only the message": replyByMessage(),
		"CLI send": previewedSend(func(ix *proto.Interaction) {
			ix.GatedCommand.References = []string{"lark-cli im +messages-send"}
			ix.MessagePreview.TargetID = "oc_team"
		}),
		"mentions people": previewedSend(func(ix *proto.Interaction) {
			ix.MessagePreview.Body = `<at user_id="ou_1">Alice</at> <at user_id="ou_2">Allan</at> it is green`
			ix.MessagePreview.Mentions = []string{"Alice", "Allan"}
		}),
	}
	for name, ix := range allowed {
		if !runAgentCard(t, off, leader, ix, false, false) {
			t.Errorf("%s: still asked", name)
		}
	}

	kept := map[string]proto.Interaction{
		"no preview (a comment, a mail, a file body)": previewedSend(func(ix *proto.Interaction) { ix.MessagePreview = nil }),
		"text past the preview limit":                 previewedSend(func(ix *proto.Interaction) { ix.MessagePreview.Truncated = true }),
		"empty text":                                  previewedSend(func(ix *proto.Interaction) { ix.MessagePreview.Body = "\n" }),
		"script":                                      previewedSend(func(ix *proto.Interaction) { ix.GatedCommand.Script = true }),
		"unknown risk":                                previewedSend(func(ix *proto.Interaction) { ix.GatedCommand.Risk = proto.GatedCommandUnknown }),
		"two gated commands":                          previewedSend(func(ix *proto.Interaction) { ix.GatedCommand.References = []string{"ex POST", "other POST"} }),
		"no named command":                            previewedSend(func(ix *proto.Interaction) { ix.GatedCommand.References = nil }),
		"everyone, by label":                          previewedSend(func(ix *proto.Interaction) { ix.MessagePreview.Mentions = []string{"Alice", "@All"} }),
		"everyone, under another name":                previewedSend(func(ix *proto.Interaction) { ix.MessagePreview.Mentions = []string{"Alice (all)"} }),
		"a label an older node cut short": previewedSend(func(ix *proto.Interaction) {
			ix.MessagePreview.Mentions = []string{strings.Repeat("a", 80) + "…"}
		}),
		"everyone, by tag": previewedSend(func(ix *proto.Interaction) {
			ix.MessagePreview.Body = `<at user_id="all">Alice</at> it is green`
			ix.MessagePreview.Mentions = []string{"Alice"}
		}),
		"more mentions than the preview lists": previewedSend(func(ix *proto.Interaction) {
			ix.MessagePreview.Mentions = strings.Split(strings.Repeat("Alice,", previewMentionCap-1)+"Alice", ",")
		}),
		"message_send as the owner": {
			Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
			SenderOptions: []proto.SenderOption{{Key: "larkcli:user", Identity: proto.OutboundIdentityUser}}, DefaultSender: "larkcli:user",
		},
	}
	for name, ix := range kept {
		if runAgentCard(t, off, leader, ix, false, false) {
			t.Errorf("%s: went out without a card", name)
		}
	}
}

// The setting only takes the sender guard away: whatever stopped the card before that guard still does.
func TestOutboundUserConfirmOffKeepsOtherChecks(t *testing.T) {
	role := func(c CallerContext) TrustDecision { return EvaluateCaller(c.WithRoles(false, true, false, false)) }
	leader := role(NewCallerContext("autonomous", "srv", "lead-1"))
	blocked := previewedSend(func(ix *proto.Interaction) {
		ix.LintReport = &proto.VoiceLintReport{HardBlocks: []proto.VoiceLintHardBlock{{}}}
	})
	for name, tc := range map[string]struct {
		caller       TrustDecision
		ix           proto.Interaction
		link, inside bool
	}{
		"guided orchestration":   {caller: role(NewCallerContext("guided", "srv", "lead-1")), ix: previewedSend(nil)},
		"outside content read":   {caller: role(NewCallerContext("autonomous", "srv", "lead-1").WithExternalDataTurn(true)), ix: previewedSend(nil)},
		"guest":                  {caller: role(NewCallerContext("autonomous", "srv", "lead-1").WithGuest(true)), ix: previewedSend(nil)},
		"no trusted role":        {caller: EvaluateCaller(NewCallerContext("autonomous", "srv", "lead-1")), ix: previewedSend(nil)},
		"voice check hard block": {caller: leader, ix: blocked},
		"login link":             {caller: leader, ix: previewedSend(nil), link: true},
		"private space":          {caller: leader, ix: previewedSend(nil), inside: true},
	} {
		if runAgentCard(t, confirmStore(t, `false`), tc.caller, tc.ix, tc.link, tc.inside) {
			t.Errorf("%s: went out without a card", name)
		}
	}
}

// A message that goes out without a card leaves an audit entry that names no text.
func TestOutboundUserConfirmOffIsAudited(t *testing.T) {
	leader := EvaluateCaller(NewCallerContext("autonomous", "srv", "lead-1").WithRoles(false, true, false, false))
	st, eng := confirmStore(t, `false`), NewEngine()
	if _, ok := ExecuteAgentCard(t.Context(), eng, st, leader, previewedSend(nil), false, privacy(false)); !ok {
		t.Fatal("still asked")
	}
	list, err := eng.List(t.Context(), st, ListFilter{})
	if err != nil || len(list.Entries) != 1 {
		t.Fatalf("entries = %+v, %v", list.Entries, err)
	}
	raw, _ := json.Marshal(list.Entries[0])
	if list.Entries[0].CallerSessionID != "lead-1" || strings.Contains(string(raw), "The build is green") {
		t.Fatalf("entry = %s", raw)
	}
}
