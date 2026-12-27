package tonecards

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func PendingProposals(cards []proto.Interaction, now time.Time, by string) int {
	var count int
	for _, card := range cards {
		var ask Ask
		if strings.HasPrefix(card.ID, ProposalCardPrefix) && now.Before(card.ExpiresAt) &&
			json.Unmarshal(card.ToolInput, &ask) == nil && ask.By() == by {
			count++
		}
	}
	return count
}

// CommitApproval records the owner's answer to an ix_tone_proposal_ card and commits its planned change on Allow.
// The card id is the approval id. A change already saved by this card still ends allowed when the owner answers later.
func CommitApproval(ctx context.Context, c *Component, ix proto.Interaction, answer proto.Resolution) (string, proto.Resolution, error) {
	var ask Ask
	if err := json.Unmarshal(ix.ToolInput, &ask); err != nil {
		return "", answer, err
	}
	id := assistantwire.ToneApprovalID(ix.ID)
	allow := true
	if _, saved := c.Applied(ctx, id); saved {
		return "resolved", proto.Resolution{Allow: &allow}, nil
	} else if !answer.UserAllowed() {
		if answer.UserDenied() {
			c.Declined(ask.By())
		}
		return cardanswer.EndStatus(answer), answer, nil
	}
	_, err := c.Commit(ctx, ask, id)
	var re *rpc.Error
	if errors.As(err, &re) && (re.Code == assistantwire.CodeToneConflict || re.Code == assistantwire.CodeToneInvalid) {
		return "failed", answer, nil
	}
	return cardanswer.EndStatus(answer), answer, err
}
