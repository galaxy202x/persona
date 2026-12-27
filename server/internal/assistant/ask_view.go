package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ixView is what ix's card says of the core (assistantwire.AskView).
func (s *Service) ixView(ctx context.Context, ix proto.Interaction) assistantwire.AskView {
	var v assistantwire.AskView
	v.Agent, v.Machine, v.Secondary = s.feishuAgentPlaceParts(ctx, ix)
	v.Task, v.TaskSame = s.ixTask(ctx, ix)
	v.OpenLabel, v.OpenURL = s.openLink(ctx, ix.MachineID, ix.SessionID)
	v.OpenInline = boardLinkOK(v.OpenURL)
	v.Tool = ixToolName(ix)
	if v.Terminal = ownercard.TerminalQuestion(ix); v.Terminal {
		v.TerminalText = ownercard.TerminalQuestionText(ix)
	}
	v.ExactProposal = ownerActionProposal(ix)
	return v
}

// ixRoute is where ix's card goes (assistantwire.AskRoute).
func (s *Service) ixRoute(ctx context.Context, ix proto.Interaction) assistantwire.AskRoute {
	isMain := ix.SessionID != "" && s.isMainOn(ctx, ix.MachineID, ix.SessionID)
	return channelpace.BuildAskRoute(s.channelRuns(channel.Feishu), ix, targetAgent, isMain, s.runExt, s.runExts)
}

// ixSensitive protects automatic broadcasts when a card is sensitive or its supporting content cannot be tagged in full.
func (s *Service) ixSensitive(ctx context.Context, ix proto.Interaction) bool {
	text := interactionText(ix)
	return ((len(ix.ContextView) > 0 || ix.HasQuestionBody()) && infoTagClip(text) != text) || s.exitPolicy(ctx, text, ix.SessionID, s.ixSpace(ctx, ix)).Redacts()
}

func (s *Service) interactionRuns(ix proto.Interaction) (private, topic *channel.Run) {
	return channelpace.InteractionRuns(s.channelRuns(channel.Feishu), ix, s.runExt, s.runExts)
}

// ixTask is the task ix's agent works on as the cards name it: its direction and title; "" when it works on none. same:
// the agent's own title is the task's, so the label is the direction alone, to go before the agent. A card closing after
// its task ended or its session moved on keeps the task it was posted for when that name is available.
func (s *Service) ixTask(ctx context.Context, ix proto.Interaction) (label string, same bool) {
	machine := s.canonical(ix.MachineID)
	t, ok := s.taskOf(ctx, machine, ix.SessionID)
	if ix.TaskTitle != "" && (!ok || t.Title != ix.TaskTitle) {
		t, ok = s.closedTaskOf(ctx, machine, ix.SessionID)
		if !ok || t.Title != ix.TaskTitle {
			return clip(oneLine(ix.TaskTitle), 70), false
		}
	}
	task := clip(oneLine(t.Title), 70)
	if !ok || task == "" {
		return "", false
	}
	direction := s.feishuDirection(ctx, t, s.feishuDirections(ctx))
	if transcript.Title(ix.SessionTitle) == t.Title {
		return direction, true
	}
	return direction + task, false
}

func pendingQuestion(ix proto.Interaction) string {
	return channelpace.PendingQuestion(ix, questionSummary, planTitle, ixToolName, oneLine)
}
