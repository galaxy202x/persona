package agentdelivery

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// InboxLauncherIncompatible reports whether switching an existing inbox session c on machine to
// target (with pick) crosses an engine, runtime-vs-native, or managed private-profile boundary.
func InboxLauncherIncompatible(ctx context.Context, m *models.Component, machine string, c proto.Session, target string, pick models.ModelPick) bool {
	sessEngine := models.AssistantKind(strings.TrimSpace(c.Agent))
	cur := strings.TrimSpace(c.Launcher)
	if sessEngine == "" && cur != "" {
		sessEngine = models.AssistantKind(m.LauncherAgent(models.WithUnhidden(ctx, cur), machine, cur))
	}
	targetEngine := models.AssistantKind(m.LauncherAgent(models.WithUnhidden(ctx, target), machine, target))
	targetRt := m.LauncherRuntimeSource(models.WithUnhidden(ctx, target), machine, target)
	var curRt string
	var leaves bool
	if c.SourceKind != proto.SourceRuntime && cur != "" && cur != target {
		curRt = m.LauncherRuntimeSource(models.WithUnhidden(ctx, cur), machine, cur)
		if curRt == targetRt {
			leaves = m.LeavesPrivateProfile(ctx, models.ModelPick{Launcher: cur}, pick)
		}
	}
	return turnrecovery.InboxLauncherIncompatibleInPlace(c.SourceKind, sessEngine, cur, curRt, targetEngine, target, targetRt, leaves)
}

// PeekInboxTransientTarget resolves the read-only target (launcher, model) and compatibility for an
// origin=="inbox" transient retry without claiming any half-open probe lease or mutating fallback
// telemetry.
func PeekInboxTransientTarget(ctx context.Context, m *models.Component, machine string, c proto.Session, logf func(string, ...any)) (launcher, model string, crossEngine, stop bool) {
	pick, hasPick, err := m.ReadModelPick(ctx, machine, c.SessionID)
	if err != nil {
		if logf != nil {
			logf("work %s/%s: inbox retry stopped: %v", machine, textfmt.Short(c.SessionID), err)
		}
		return "", "", false, true
	}
	if hasPick && strings.TrimSpace(pick.Launcher) != "" {
		target := strings.TrimSpace(pick.Launcher)
		if m.OtherKindPick(ctx, machine, c.SessionID, target) != nil || InboxLauncherIncompatible(ctx, m, machine, c, target, pick) {
			if logf != nil {
				logf("work %s/%s: inbox retry stopped: explicit model pick incompatible in place", machine, textfmt.Short(c.SessionID))
			}
			return "", "", false, true
		}
		return target, strings.TrimSpace(pick.Model), false, false
	}
	sessNoID := c
	sessNoID.SessionID = ""
	compat, err := m.InboxSessionEngineCompatible(ctx, machine, sessNoID)
	if err != nil {
		if logf != nil {
			logf("work %s/%s: inbox retry stopped: %v", machine, textfmt.Short(c.SessionID), err)
		}
		return "", "", false, true
	}
	if !compat {
		if logf != nil {
			logf("work %s/%s: inbox retry cleared: session engine diverged from inbox.agent binding", machine, textfmt.Short(c.SessionID))
		}
		return "", "", true, true
	}
	if m.PurposeLaunchPool(ctx, models.PurposeAgent) != "" {
		return "", "", false, false
	}
	configured := false
	for _, id := range []string{models.PurposeAgent, "agent.new"} {
		if rec, rerr := m.ModelRecord(ctx, id); rerr == nil && (rec.Binding.Provider != "" || rec.Binding.Model != "" ||
			rec.Binding.Effort != "" || !rec.Binding.Orchestrator.Empty() || rec.Pool != "" || len(rec.FallbackList()) > 0) {
			configured = true
			break
		}
	}
	if !configured {
		return "", "", false, false
	}
	cands, err := m.LauncherCandidates(models.WithPoolMachine(ctx, machine), models.PurposeAgent)
	if err != nil {
		return "", "", false, false
	}
	pairs := make([][2]string, 0, len(cands))
	for _, cand := range cands {
		if ln, ok := strings.CutPrefix(strings.TrimSpace(cand.Provider), "launcher."); ok && ln != "" && !proto.IsExternalLauncher(ln) {
			pairs = append(pairs, [2]string{ln, strings.TrimSpace(cand.Model)})
		}
	}
	now := time.Now()
	snaps := m.PurposeHealthSnapshots()
	targetL, targetM := turnrecovery.PickInboxTargetCandidate(pairs, func(ln, mod string) bool {
		if _, bad := m.LauncherUnusableFor(ctx, machine, ln, mod); bad {
			return true
		}
		if mod == "" {
			if _, bad := m.LauncherUnusable(ctx, machine, ln); bad {
				return true
			}
		}
		provider := models.LauncherProvider(ln)
		for _, snap := range snaps {
			if snap.Purpose == models.PurposeAgent && snap.Provider == provider && (mod == "" || snap.Model == mod) &&
				snap.State == assistantwire.PurposeCircuitOpen && snap.OpenUntil.After(now) {
				return true
			}
		}
		return false
	}, func(ln string) bool {
		return InboxLauncherIncompatible(ctx, m, machine, c, ln, models.ModelPick{Launcher: ln})
	})
	return targetL, targetM, false, false
}

// PrepareInboxTransientRetry aligns send params for an imminent origin=="inbox" transient retry via
// PrepareInboxSessionSend, passing session_id so existing sessions never receive fresh-session flags.
func PrepareInboxTransientRetry(ctx context.Context, m *models.Component, machine string, c proto.Session, logf func(string, ...any)) (params map[string]any, crossEngine, stop bool) {
	params = map[string]any{"session_id": c.SessionID}
	cross, err := m.PrepareInboxSessionSend(ctx, machine, c.SessionID, params)
	if err != nil {
		if logf != nil {
			logf("work %s/%s: inbox retry stopped: %v", machine, textfmt.Short(c.SessionID), err)
		}
		return nil, false, true
	}
	if cross {
		if logf != nil {
			logf("work %s/%s: inbox retry cleared: session engine diverged from inbox.agent binding", machine, textfmt.Short(c.SessionID))
		}
		return nil, true, true
	}
	return params, false, false
}
