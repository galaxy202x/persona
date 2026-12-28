package taskworkspace

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// authorizeLeadCall verifies the tool call is the live lead seat of direction and pins the
// authoritative direction storage scope for a lead-class write. A request tenure that names an
// unrelated or non-active historical term is rejected, while omitting tenure_id or passing the
// live manager tenure or the direction's resolved storage scope converges onto the same record,
// so the current lead can keep writing to cycles created under an earlier tenure.
func (s *okrStore) authorizeLeadCall(ctx context.Context, call modapi.ToolCall, direction string, requestedTenure okrwire.TenureID) (okrwire.TenureID, error) {
	if direction == "" {
		return "", okrInvalidf("direction id is required")
	}
	if s.lead == nil {
		return "", fmt.Errorf("%w: no authoritative direction seat is available", errOKRForbidden)
	}
	managerTenure, err := s.lead.AuthorizeDirectionLead(ctx, call, modapi.WorkspaceDirectionID(direction))
	if err != nil {
		return "", fmt.Errorf("%w: %w", errOKRForbidden, err)
	}
	storageTenure, err := s.resolveTenure(ctx, direction, string(managerTenure))
	if err != nil {
		return "", err
	}
	requested := string(requestedTenure)
	if requested != "" && requested != okrInitialTenure && requested != string(managerTenure) && requested != storageTenure {
		return "", fmt.Errorf("%w: requested tenure %q is not the current lead tenure", errOKRForbidden, requestedTenure)
	}
	return okrwire.TenureID(storageTenure), nil
}

// confirmOwnerWrite runs the manager's owner approval card for a user-approval-class tool write.
// The owner, not the calling lead session, is the authority for proposal decisions.
func confirmOwnerWrite[A any](ctx context.Context, confirmer modapi.WorkspaceWriteConfirmer, call modapi.ToolCall, tool string, in A) error {
	if confirmer == nil {
		return fmt.Errorf("%w: owner confirmation is unavailable", errOKRForbidden)
	}
	raw, err := okrEncode(in)
	if err != nil {
		return err
	}
	call.Args = modapi.ToolArgs(raw)
	return confirmer.ConfirmWrite(ctx, call, tool)
}

func okrTools(store *okrStore, prompts modapi.PromptPort) []modapi.MCPTool {
	tools := []modapi.MCPTool{
		workspaceTool(prompts, "workspace_okr_get", func(ctx context.Context, _ modapi.ToolCall, _ string, in okrwire.DirectionQuery) (modapi.ToolResult, error) {
			return toolWorkspaceResult(store.board(ctx, in))
		}),
		workspaceTool(prompts, "workspace_okr_cycle_save", func(ctx context.Context, call modapi.ToolCall, _ string, in okrwire.CycleSaveRequest) (modapi.ToolResult, error) {
			direction := okrCycleSaveDirection(in)
			tenure, err := store.authorizeLeadCall(ctx, call, direction, in.TenureID)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			pinCycleRequest(&in, direction, tenure)
			return toolWorkspaceResult(store.saveCycle(ctx, in))
		}),
		workspaceTool(prompts, "workspace_okr_key_result_update", func(ctx context.Context, call modapi.ToolCall, _ string, in okrwire.KeyResultUpdateRequest) (modapi.ToolResult, error) {
			tenure, err := store.authorizeLeadCall(ctx, call, string(in.DirectionID), in.TenureID)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			in.TenureID = tenure
			return toolWorkspaceResult(store.updateKeyResult(ctx, in))
		}),
		workspaceTool(prompts, "workspace_okr_observation_record", func(ctx context.Context, call modapi.ToolCall, _ string, in okrwire.ObservationWriteRequest) (modapi.ToolResult, error) {
			tenure, err := store.authorizeLeadCall(ctx, call, string(in.DirectionID), in.TenureID)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			in.TenureID = tenure
			return toolWorkspaceResult(store.recordObservation(ctx, in))
		}),
		workspaceTool(prompts, "workspace_okr_artifact_ingest", func(ctx context.Context, call modapi.ToolCall, _ string, in okrwire.ArtifactIngestRequest) (modapi.ToolResult, error) {
			tenure, err := store.authorizeLeadCall(ctx, call, string(in.DirectionID), in.TenureID)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			in.TenureID = tenure
			return toolWorkspaceResult(store.ingestArtifact(ctx, in))
		}),
		workspaceTool(prompts, "workspace_okr_controls_set", func(ctx context.Context, call modapi.ToolCall, _ string, in okrwire.ControlsPatch) (modapi.ToolResult, error) {
			tenure, err := store.authorizeLeadCall(ctx, call, string(in.DirectionID), in.TenureID)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			in.TenureID = tenure
			return toolWorkspaceResult(store.setControls(ctx, in))
		}),
		workspaceTool(prompts, "workspace_okr_guidance_propose", func(ctx context.Context, call modapi.ToolCall, _ string, in okrwire.ProposalRequest) (modapi.ToolResult, error) {
			tenure, err := store.authorizeLeadCall(ctx, call, string(in.DirectionID), in.TenureID)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			in.TenureID = tenure
			return toolWorkspaceResult(store.propose(ctx, in))
		}),
		workspaceTool(prompts, "workspace_okr_proposal_decide", func(ctx context.Context, call modapi.ToolCall, tool string, in okrwire.DecisionRequest) (modapi.ToolResult, error) {
			// User approval class: the manager shows the decoded decision to the owner and only then
			// commits it. The lead seat is not the decider.
			if err := confirmOwnerWrite(ctx, store.confirmer, call, tool, in); err != nil {
				return modapi.ToolResult{}, err
			}
			return toolWorkspaceResult(store.decide(ctx, in))
		}),
		workspaceTool(prompts, "workspace_okr_cycle_rollover", func(ctx context.Context, call modapi.ToolCall, _ string, in okrwire.RolloverRequest) (modapi.ToolResult, error) {
			tenure, err := store.authorizeLeadCall(ctx, call, string(in.DirectionID), in.TenureID)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			in.TenureID = tenure
			return toolWorkspaceResult(store.rollover(ctx, in))
		}),
	}
	tools = append(tools, okrPresentationTools(store)...)
	return tools
}

// okrCycleSaveDirection reads the direction from the flat or nested request shape before auth.
func okrCycleSaveDirection(in okrwire.CycleSaveRequest) string {
	if in.DirectionID != "" {
		return string(in.DirectionID)
	}
	if in.NestedCycle != nil {
		if in.NestedCycle.DirectionID != "" {
			return string(in.NestedCycle.DirectionID)
		}
		if in.NestedCycle.Cycle.DirectionID != "" {
			return string(in.NestedCycle.Cycle.DirectionID)
		}
	}
	return string(in.Cycle.DirectionID)
}

// pinCycleRequest overwrites client-supplied direction/tenure with the authoritative seat values in
// both accepted request shapes, so a stale nested identity cannot fail the server-side match or act
// on another tenure.
func pinCycleRequest(in *okrwire.CycleSaveRequest, direction string, tenure okrwire.TenureID) {
	directionID := okrwire.DirectionID(direction)
	in.DirectionID = directionID
	in.TenureID = tenure
	in.Cycle.DirectionID = directionID
	in.Cycle.TenureID = tenure
	if in.NestedCycle != nil {
		in.NestedCycle.DirectionID = directionID
		in.NestedCycle.TenureID = tenure
	}
}
