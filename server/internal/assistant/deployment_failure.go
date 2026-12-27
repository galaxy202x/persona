package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deployverify/deploymentwake"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// reportDeploymentFailure decides whom a failure report wakes (its task's supervisor or the server-resolved main chat, never an arbitrary
// target), what the wake says and which identity de-duplicates it; admitDeploymentWake (state_cas.go) admits it to the relay.
func (s *Service) reportDeploymentFailure(ctx context.Context, machine string, f assistantwire.DeploymentFailure, now time.Time) (string, error) {
	if f.Skip != nil {
		return s.publishDeploymentSkip(ctx, f, now)
	}
	if err := deploymentwake.Check(f); err != nil {
		return "", err
	}
	cfg := s.settings(ctx) //nolint:gocritic
	to, from, fromTitle, route, text := "", "", "", "", ""
	if f.Target == deploymentwake.TargetMain {
		main, ok := deploymentwake.ResolveMain(cfg.Main, cfg.mainRouteMachine(), machine, s.sameMachine)
		if !ok {
			return "unowned", nil
		}
		to, from, fromTitle, route = main, deploymentwake.FromMain, deploymentwake.FromTitleMain, deploymentwake.TargetMain
		text = prompts.RenderDeploymentFailureMain(prompts.DeploymentFailure{Language: answerLanguage(string(s.botLang(ctx))), TodoID: cfg.Main, Batch: f.Batch, Stage: f.Stage, Log: f.Log, PRs: f.PRs, Summary: f.Summary})
	} else {
		if f.TodoID == "" {
			return "unowned", nil
		}
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return "", err
		}
		task, ok := s.todoNow(string(f.TodoID))
		if !ok || task.DoneAt != nil || task.CancelledAt != nil {
			return "unowned", nil
		}
		if !slices.ContainsFunc(task.Agents, func(a TodoAgent) bool {
			return a.MachineID == machine && a.SessionID != "" && a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == ""
		}) {
			return "unowned", nil
		}
		if to = s.effectiveSupervisor(ctx, cfg, task); to == "" {
			return "unowned", nil
		}
		from, fromTitle, route = task.ID, task.Title, task.ID
		text = prompts.RenderDeploymentFailure(prompts.DeploymentFailure{Language: answerLanguage(string(s.botLang(ctx))), TodoID: task.ID, Batch: f.Batch, Stage: f.Stage, Log: f.Log, PRs: f.PRs, Summary: f.Summary})
	}
	key := deploymentwake.Key(machine, route, f.Fingerprint)
	msg := relayMsg{From: from, FromTitle: fromTitle, Tool: "deployment_failure", Text: text, At: now}
	admitted, err := s.admitDeploymentWake(ctx, cfg, to, key, msg)
	if err != nil {
		return "", err
	}
	if !admitted {
		return "duplicate", nil
	}
	return "queued", nil
}
