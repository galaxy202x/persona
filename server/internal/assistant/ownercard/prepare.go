package ownercard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const PrepareTool = "owner_action_prepare"
const BatchTool = "owner_action_batch"

func IsProposal(ix proto.Interaction) bool {
	if !ix.OwnerProposal || ix.Kind != proto.IxPermission || ix.ApprovalBatchID == "" {
		return false
	}
	return ix.ID == ActionInteractionID(ix.ApprovalBatchID, ix.ApprovalItemID) && (ix.ApprovalItemID == "") == (ix.ToolName == BatchTool)
}

func CardProof(ix proto.Interaction, source string) ReplyProof {
	return ReplyProof{
		AuthenticatedOwner: true,
		DirectParent:       true, // the press binds the answer to this exact card
		ExactPhrase:        true, // Allow/Deny is a typed answer
		EventID:            "card:" + source + ":" + ix.ID,
		BatchID:            ix.ApprovalBatchID,
		ItemID:             ix.ApprovalItemID,
	}
}

func ItemDecisionClass(item ActionItem, settingClass func(json.RawMessage) proto.DecisionClass) proto.DecisionClass {
	switch item.Tool {
	case "persona_settings":
		if class := settingClass(json.RawMessage(item.Canonical)); class.Valid() {
			return class
		}
		return proto.DecisionDirection
	case TaskUpdateTool, LegacyTodoUpdateTool:
		return proto.DecisionDirection
	case "model_profile_clear":
		return proto.DecisionIrreversible
	case "model_profile_switch", "model_profile_rollback", "model_profile_deactivate":
		return proto.DecisionMoney
	default:
		if class := proto.ConnectorVerbDecisionClass(connector.WriteVerb(item.Tool)); class.Valid() {
			return class
		}
		return proto.DecisionOutward
	}
}

// ProjectDecisions returns the existing durable decisions to each card's
// occurrence-specific resolver. It also supports plans with only a batch card.
func ProjectDecisions(batch ActionBatch, project func(proto.Interaction, proto.Resolution) error) error {
	proposal := func(itemID, tool string) proto.Interaction {
		return proto.Interaction{ID: ActionInteractionID(batch.ID, itemID), MachineID: batch.MachineID, SessionID: batch.SessionID,
			Kind: proto.IxPermission, ToolName: tool, CreatedAt: batch.CreatedAt, ApprovalBatchID: batch.ID, ApprovalItemID: itemID,
			OwnerProposal: true, Resumable: true, NoExpiry: batch.Persistent}
	}
	answer := func(allow bool) proto.Resolution {
		return proto.Resolution{Allow: &allow, Reason: "exact owner-action decision " + batch.ID}
	}
	if batch.CodeScriptHash == "" {
		for _, item := range batch.Items {
			if item.State != ActionPending {
				approved := item.State == ActionGranted || item.State == ActionConsumed || item.State == ActionStopped
				if err := project(proposal(item.ID, item.Tool), answer(approved)); err != nil {
					return err
				}
			}
		}
	}
	var result ActionDecisionResult
	batch.FillResult(&result)
	if result.Complete {
		return project(proposal("", BatchTool), answer(result.Allow))
	}
	return nil
}

func WaitRegistration(ctx context.Context, wait func(chan<- error), registered func() bool) error {
	ready := make(chan error, 1)
	go wait(ready)
	select {
	case err := <-ready:
		return err
	case <-ctx.Done():
		// Announcement precedes readiness, so cancellation can race success.
		if registered() {
			return nil
		}
		select {
		case err := <-ready:
			return err
		default:
		}
		return ctx.Err()
	}
}

func PrepareInput(raw json.RawMessage, codePlan bool, prepare func(string, json.RawMessage) (ActionDraft, error), class func(ActionItem) proto.DecisionClass) ([]ActionDraft, string, string, error) {
	var in struct {
		Items []struct {
			Tool   string          `json:"tool"`
			Input  json.RawMessage `json:"input"`
			Reason string          `json:"reason,omitempty"`
		} `json:"items"`
		Summary string `json:"summary,omitempty"`
		PlanID  string `json:"plan_id,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, "", "", err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, "", "", errors.New("owner_action_prepare accepts exactly one JSON object")
	}
	if in.PlanID != "" {
		if !codePlan || len(in.Items) > 0 || in.Summary != "" || len(in.PlanID) > 64 {
			return nil, "", "", errors.New("invalid plan status request")
		}
		return nil, "", in.PlanID, nil
	}
	if len(in.Items) == 0 || len(in.Items) > ownerActionMaxItems || len(raw) > ownerActionMaxBatch || len(in.Summary) > 960 || !codePlan && in.Summary != "" {
		return nil, "", "", errors.New("invalid owner-action plan size or summary")
	}
	drafts := make([]ActionDraft, 0, len(in.Items))
	seen := make(map[string]bool)
	for _, item := range in.Items {
		canonical, err := CanonicalAction(item.Input)
		if err != nil {
			return nil, "", "", err
		}
		if len(canonical) > MaxDisplay || len(item.Reason) > 960 || !codePlan && item.Reason != "" {
			return nil, "", "", errors.New("an item is too large to display in full; call it directly for its ordinary approval card")
		}
		key := item.Tool + "\x00" + string(canonical)
		if codePlan && seen[key] {
			return nil, "", "", errors.New("the same operation occurs more than once in the plan")
		}
		seen[key] = true
		draft, err := prepare(item.Tool, canonical)
		if err != nil {
			return nil, "", "", err
		}
		draft.Tool, draft.Input, draft.Reason = item.Tool, canonical, item.Reason
		if codePlan {
			draft.DecisionClass = class(ActionItem{Tool: item.Tool, Canonical: string(canonical)})
		}
		drafts = append(drafts, draft)
	}
	return drafts, in.Summary, "", nil
}

// BuildCards renders the same exact operations for either individual approvals
// with a batch card or a Code Mode batch with one decision for all items.
func BuildCards(batch ActionBatch, summary string, phrases []string, l i18n.Lang, decisionClass func(ActionItem) proto.DecisionClass) ([]proto.Interaction, proto.Interaction, error) {
	proposal := func(itemID, tool, display string, input json.RawMessage, class proto.DecisionClass, outward bool) proto.Interaction {
		kept := false
		return proto.Interaction{ID: ActionInteractionID(batch.ID, itemID), MachineID: batch.MachineID,
			SessionID: batch.SessionID, Kind: proto.IxPermission, CreatedAt: batch.CreatedAt,
			ToolName: tool, ToolInput: input, Summary: display, DecisionClass: class, OutwardWrite: outward,
			ApprovalBatchID: batch.ID, ApprovalItemID: itemID, OwnerProposal: true,
			OwnerApprovalPhrases: phrases, AlwaysHonored: &kept, Resumable: true, NoExpiry: batch.Persistent}
	}
	var items []proto.Interaction
	var details strings.Builder
	var highest proto.DecisionClass
	var outward bool
	for i, item := range batch.Items {
		display, err := ItemDisplay(item)
		if err != nil {
			return nil, proto.Interaction{}, err
		}
		class := decisionClass(item)
		if item.DecisionClass.Valid() {
			class = item.DecisionClass
		}
		highest = proto.HigherDecisionClass(highest, class)
		outward = outward || class == proto.DecisionOutward
		if batch.CodeScriptHash != "" {
			fmt.Fprintf(&details, "\n\n%d/%d · %s [%s]\n%s", i+1, len(batch.Items), item.Tool, class, display)
			if item.Reason != "" {
				fmt.Fprintf(&details, "\n%s", item.Reason)
			}
			continue
		}
		if item.Display != "" {
			fmt.Fprintf(&details, "\n\nItem %d/%d · %s\n%s", i+1, len(batch.Items), item.Tool, item.Display)
		}
		items = append(items, proposal(item.ID, item.Tool, display, json.RawMessage(item.Canonical), class, class == proto.DecisionOutward))
	}
	key := "assistant-owner_actions.batch"
	if batch.CodeScriptHash != "" {
		key = "assistant-owner_actions.code_plan"
	}
	head := i18n.T(l, key, i18n.Args{"count": len(batch.Items), "phrases": strings.Join(phrases, " / "), "id": batch.ID})
	if summary != "" {
		head += "\n" + summary
	}
	display := head + details.String()
	if len(display) > MaxDisplay {
		return nil, proto.Interaction{}, errors.New("the batch is too large to display in full; split it into smaller batches")
	}
	return items, proposal("", BatchTool, display, nil, highest, outward), nil
}

func ApprovedInstructions(batch ActionBatch) string {
	var out strings.Builder
	out.WriteString("The owner approved the following exact operations. Call each listed tool exactly once in item order with the canonical arguments below, without edits, and stop at the first error. Built-in calls consume their one-shot grants and report their item position and partial result. Any other call needs its own approval. Do not retry an item after an uncertain external result.\n")
	approved := 0
	for index, item := range batch.Items {
		if item.State != ActionGranted && item.State != ActionConsumed {
			continue
		}
		approved++
		fmt.Fprintf(&out, "\nItem %d/%d · %s\nTool: %s\nArguments: %s\n", index+1, len(batch.Items), item.ID, item.Tool, item.Canonical)
	}
	if approved == 0 {
		return "The batch has no remaining approved items. Execute nothing."
	}
	return out.String()
}
