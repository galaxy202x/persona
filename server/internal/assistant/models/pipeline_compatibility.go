package models

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

type suppressPlacementHitKey struct{}

func withSuppressedPlacementHits(ctx context.Context) context.Context {
	return context.WithValue(ctx, suppressPlacementHitKey{}, true)
}

func (c *Component) recordPlacementHit(ctx context.Context, machine, key string, args i18n.Args) {
	if ctx.Value(suppressPlacementHitKey{}) == true {
		return
	}
	c.host.PlacementHit(ctx, machine, key, args)
}

type pipelineStageTarget struct {
	stageIndex int
	stageID    string
	role       assistantwire.CollaborationRoleSlug
	launcher   string
	readonly   bool
	parallel   bool
}

func pipelineStageTargets(stages []assistantwire.RolePipelineStage) []pipelineStageTarget {
	out := make([]pipelineStageTarget, 0, len(stages))
	for i, st := range stages {
		if st.PersonalAgent != nil {
			continue
		}
		if len(st.ParallelRoles) > 0 {
			for _, role := range st.ParallelRoles {
				out = append(out, pipelineStageTarget{
					stageIndex: i,
					stageID:    string(st.ID),
					role:       role,
					readonly:   true,
					parallel:   true,
				})
			}
			continue
		}
		out = append(out, pipelineStageTarget{
			stageIndex: i,
			stageID:    string(st.ID),
			role:       st.Role,
			launcher:   strings.TrimSpace(st.Launcher),
			readonly:   st.ReadOnly,
		})
	}
	return out
}

// PipelineStageCompatibility validates provider scope, reachability, and launcher compatibility across every
// non-personal stage (including parallel verification seats) of stages on machine.
//
// When checkPresence is true (automatic placement and rerouting), each stage's resolved launcher must also be
// installed/available on machine (LauncherOn). When checkPresence is false (explicit-machine preflight), presence is
// enforced when the machine reported a live launcher inventory while managed provider scope rules (including
// loopback-only err_scope_loopback) always fail closed. When allowOffline is true, an offline-machine refusal is
// ignored so plan-card previews and reconnect-queued starts keep their offline handling while scope errors still
// fail fast.
func (c *Component) PipelineStageCompatibility(
	ctx context.Context,
	baseReq LaunchResolveReq,
	stages []assistantwire.RolePipelineStage,
	machine string,
	checkPresence, allowOffline bool,
) error {
	machine = strings.TrimSpace(machine)
	if machine == "" || len(stages) == 0 {
		return nil
	}
	lang := cmp.Or(baseReq.Lang, c.RequestCtxLang(ctx))
	probeCtx := withSuppressedPlacementHits(ctx)

	for _, target := range pipelineStageTargets(stages) {
		stageReq := stageCompatibilityReq(baseReq, target, machine, lang)
		resolved, _, err := c.TaskStartCompatibilityModel(probeCtx, stageReq, machine)
		if err != nil && stageReq.Draft.ReadonlyElsewhere && IsReadonlyRefusal(err) {
			if wire, _, fbErr := c.readonlyElsewhere(probeCtx, stageReq, err); fbErr == nil {
				resolved, err = c.StartLauncher(probeCtx, cmp.Or(wire.LegacyLauncher, wire.Runtime)), nil
			} else {
				err = fbErr
			}
		}
		if err != nil {
			if allowOffline && errors.Is(err, apierr.ErrOffline) {
				continue
			}
			return c.pipelineStageFailure(ctx, machine, lang, target, err)
		}
		if resolved == "" {
			continue
		}
		if scopeErr := c.LauncherScopeErr(probeCtx, machine, resolved); scopeErr != nil {
			return c.pipelineStageFailure(ctx, machine, lang, target, scopeErr)
		}
		if checkPresence && !c.LauncherOn(probeCtx, machine, resolved) {
			missingErr := i18n.Err("assistant-tasks.placement_hit_launcher_missing", i18n.Args{"launcher": resolved})
			return c.pipelineStageFailure(ctx, machine, lang, target, missingErr)
		}
	}
	return nil
}

func stageCompatibilityReq(base LaunchResolveReq, target pipelineStageTarget, machine string, lang i18n.Lang) LaunchResolveReq {
	req := base
	req.Lang = lang
	req.Target = nil
	req.OutAgent = nil
	req.Keep = nil
	req.TaskDispatch = true
	req.FailClosedReadonly = true
	req.SkipModelDefaults = false
	req.KeepLegacyDefaults = false
	req.RequireLauncher = false
	req.ExcludeLauncher = ""
	req.ExcludeModel = ""
	if req.EntryPoint == "" {
		req.EntryPoint = "task_plan"
	}

	d := assistantwire.LaunchDraftInput{
		Machine:      machine,
		Workdir:      base.Draft.Workdir,
		Todo:         base.Draft.Todo,
		ReadonlyWork: target.readonly,
	}
	if target.stageIndex == 0 && !target.parallel {
		d.Host = base.Draft.Host
	}
	if role := strings.TrimPrefix(strings.TrimSpace(string(target.role)), "@"); role != "" {
		d.Preset = role
	} else if !target.parallel && target.launcher != "" {
		d.Launcher = target.launcher
	}
	if target.readonly {
		d.Capability = "readonly"
		d.LegacyPermissionMode = "plan"
		d.ReadonlyElsewhere = !target.parallel
	}
	req.Draft = d
	return req
}

func (c *Component) pipelineStageFailure(ctx context.Context, machine string, lang i18n.Lang, target pipelineStageTarget, cause error) error {
	roleLabel := cmp.Or(strings.TrimSpace(string(target.role)), target.stageID, "stage")
	reason := cause.Error()
	var msg *i18n.Message
	if errors.As(cause, &msg) {
		reason = msg.Text(lang)
	}
	reason = textfmt.Clip(textfmt.OneLine(reason), 240)
	c.recordPlacementHit(ctx, machine, "pipeline_stage_incompatible", i18n.Args{
		"stage":  target.stageIndex + 1,
		"role":   roleLabel,
		"reason": reason,
	})
	return fmt.Errorf("pipeline stage %d (%s): %w", target.stageIndex+1, roleLabel, cause)
}
