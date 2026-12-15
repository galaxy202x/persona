package mail

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Consume the approval before attempting a write, even when its result is unknown.
func (s *Service) PrepareMove(ctx context.Context, args json.RawMessage) (string, mailwire.PreparedMove, error) {
	summary, apply, err := s.moves(ctx).PrepareMove(ctx, args)
	if err != nil {
		return "", nil, moveResponseError(moveHostError(err))
	}
	var consumed atomic.Bool
	return summary, func(ctx context.Context) (MoveOutcome, error) {
		if !consumed.CompareAndSwap(false, true) {
			return MoveOutcome{}, moveApprovalRequired
		}
		single, batch, err := apply(ctx)
		if err != nil {
			return MoveOutcome{}, moveResponseError(moveHostError(err))
		}
		return MoveOutcome{Single: single, Batch: batch}, nil
	}, nil
}

func (s *Service) callMove(ctx context.Context, args json.RawMessage, approve func(context.Context, string, json.RawMessage) bool) proto.ToolResult {
	if approve == nil {
		return proto.TextResult(i18n.Localize(moveApprovalRequired, i18n.From(ctx)), true)
	}
	summary, move, err := s.PrepareMove(ctx, args)
	if err != nil {
		return proto.TextResult(moveToolError(ctx, err), true)
	}
	if !approve(ctx, summary, args) || ctx.Err() != nil {
		return proto.TextResult(i18n.Localize(moveApprovalRequired, i18n.From(ctx)), true)
	}
	result, err := move(ctx)
	if err != nil {
		return proto.TextResult(moveToolError(ctx, err), true)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return proto.TextResult(moveToolError(ctx, err), true)
	}
	return proto.TextResult(string(raw), false)
}

func moveToolError(ctx context.Context, err error) string {
	failure := moveResponseError(err)
	return failure.Code() + ": " + i18n.Localize(failure, i18n.From(ctx))
}
