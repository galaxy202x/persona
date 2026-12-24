package models

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestVisitorAgentDefaults(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	h.settings.collaborationRoles = false
	ctx := t.Context()
	visitor := requestrole.WithVisitor(ctx, "full")
	owner := assistantwire.ModelBinding{Provider: "launcher.codex", Model: "owner-model", Effort: "high"}
	if err := c.SaveModelRecord(ctx, "agent.new", 0, owner); err != nil {
		t.Fatal(err)
	}
	check := func(ctx context.Context, draft assistantwire.LaunchDraftInput, launcher, model string) {
		t.Helper()
		draft.Workdir = "/code/app"
		req := LaunchResolveReq{Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan, EntryPoint: "task_plan", TaskDispatch: true}
		l, m, err := c.TaskStartCompatibilityModel(ctx, req, "box")
		if err != nil || l != launcher || m != model {
			t.Errorf("placement = %q/%q, %v; want %s/%s", l, m, err, launcher, model)
		}
		req.Draft.Machine = "box"
		r, _, err := c.ResolveLaunch(ctx, req)
		if err != nil || r.LegacyLauncher != launcher || r.EffectiveModel() != model {
			t.Errorf("launch = %q/%q, %v; want %s/%s", r.LegacyLauncher, r.EffectiveModel(), err, launcher, model)
		}
	}
	check(visitor, assistantwire.LaunchDraftInput{}, "codex", "owner-model")
	const id = PurposeLarkxGuestAgent
	if err := c.SaveModelRecord(ctx, id, 0, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "guest-model"}); err != nil {
		t.Fatal(err)
	}
	check(visitor, assistantwire.LaunchDraftInput{}, "claude", "guest-model")
	check(ctx, assistantwire.LaunchDraftInput{}, "codex", "owner-model")
	check(requestrole.WithOutward(ctx), assistantwire.LaunchDraftInput{}, "codex", "owner-model")
	check(requestrole.WithVisitor(ctx, requestrole.UnsureVisitor), assistantwire.LaunchDraftInput{}, "codex", "owner-model")
	check(visitor, assistantwire.LaunchDraftInput{Launcher: "codex"}, "codex", "owner-model")
	check(visitor, assistantwire.LaunchDraftInput{Model: "picked-model"}, "codex", "picked-model")
	// The automatic role can carry the owner's defaults. An explicit role still controls the launch.
	h.settings.collaborationRoles = true
	putRoleLaunchProfile(t, h, map[string]ModelTier{"dev": {Launcher: "codex", Model: "role-model"}})
	check(visitor, assistantwire.LaunchDraftInput{}, "claude", "guest-model")
	check(visitor, assistantwire.LaunchDraftInput{Preset: "dev"}, "codex", "role-model")
	check(ctx, assistantwire.LaunchDraftInput{}, "codex", "role-model")
	if s := c.DefaultCodingAgentSummary(visitor); !strings.Contains(s, "guest-model") {
		t.Errorf("visitor summary = %q", s)
	}
	if s := c.DefaultCodingAgentSummary(ctx); !strings.Contains(s, "owner-model") {
		t.Errorf("owner summary = %q", s)
	}
}

func TestVisitorAgentSpaceModel(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	ctx := requestrole.WithVisitor(t.Context(), "full")
	if err := c.SaveModelRecord(ctx, PurposeLarkxGuestAgent, 0, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "guest-model"}); err != nil {
		t.Fatal(err)
	}
	putRoleLaunchProfile(t, h, map[string]ModelTier{"dev": {Launcher: "codex", Model: "role-model"}})
	for _, tc := range []struct {
		name            string
		roles           bool
		space           assistantwire.LaunchDefaultsInput
		launcher, model string
	}{
		{"automatic role", true, assistantwire.LaunchDefaultsInput{Model: "space-model"}, "claude", "guest-model"},
		{"no roles", false, assistantwire.LaunchDefaultsInput{Model: "space-model"}, "claude", "guest-model"},
		{"space binding", false, assistantwire.LaunchDefaultsInput{Launcher: "codex", Model: "space-model"}, "codex", "space-model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.settings.collaborationRoles = tc.roles
			req := LaunchResolveReq{
				Draft:   assistantwire.LaunchDraftInput{Machine: "box", Workdir: "/code/app"},
				DraftFn: launchadapt.DraftFromTaskPlan, EntryPoint: "task_plan", TaskDispatch: true, SpaceDefaults: &tc.space,
			}
			l, m, err := c.TaskStartCompatibilityModel(ctx, req, "box")
			if err != nil || l != tc.launcher || m != tc.model {
				t.Errorf("placement = %q/%q, %v; want %s/%s", l, m, err, tc.launcher, tc.model)
			}
			r, _, err := c.ResolveLaunch(ctx, req)
			if err != nil || r.LegacyLauncher != tc.launcher || r.EffectiveModel() != tc.model {
				t.Errorf("launch = %q/%q, %v; want %s/%s", r.LegacyLauncher, r.EffectiveModel(), err, tc.launcher, tc.model)
			}
		})
	}
}

func TestVisitorAgentSetting(t *testing.T) {
	const id = PurposeLarkxGuestAgent
	c, _, now, _ := newLauncherBackupTestHub(t)
	ctx := t.Context()
	if !slices.Contains(SettingsModelGroupIDs(), id) || !IsConversationModelGroup(id) {
		t.Error("missing launcher setting")
	}
	owner := assistantwire.ModelBinding{Provider: "launcher.codex", Model: "gpt-5.4", Effort: "high", PermissionMode: "plan"}
	setModel(t, c, "agent.new", owner)
	if b, err := c.ResolveModel(ctx, id); err != nil || b != owner {
		t.Fatalf("inherited = %+v, %v; want %+v", b, err, owner)
	}
	edit := func(raw string) {
		t.Helper()
		prep, unchanged, err := c.PrepareGroupSetting(ctx, id, json.RawMessage(raw))
		if err != nil || unchanged != "" {
			t.Fatalf("prepare %s: %s %v", raw, unchanged, err)
		}
		if _, err := c.ApplyModelGroupPatch(ctx, prep); err != nil {
			t.Fatal(err)
		}
	}
	edit(`{"provider":"launcher.claude","model":"claude-opus-4-6"}`)
	if b, err := c.ResolveModel(ctx, id); err != nil || b.Provider != "launcher.claude" || b.Model != "claude-opus-4-6" {
		t.Fatalf("override = %+v, %v", b, err)
	}
	edit("null")
	if b, err := c.ResolveModel(ctx, id); err != nil || b != owner {
		t.Fatalf("reset = %+v, %v", b, err)
	}
	if r := modelRequest(c, "PUT", id, `{"revision":2,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.claude-b","model":"claude-sonnet-4-5"}]}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	checkBackup := func(machine string) {
		t.Helper()
		req := LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Machine: machine, Workdir: "/code/app"}, DraftFn: launchadapt.DraftFromAgentStart, EntryPoint: "agent_start"}
		launcher, model, err := c.TaskStartCompatibilityModel(requestrole.WithVisitor(ctx, "full"), req, machine)
		if err != nil || launcher != "claude-b" || model != "claude-sonnet-4-5" {
			t.Errorf("%s fallback = %q/%q, %v", machine, launcher, model, err)
		}
	}
	checkBackup("box-b") // primary not installed
	c.PurposeHealthState().RecordObservedFailure(PurposeHealthKey{Purpose: id, Provider: "launcher.claude", Model: "claude-opus-4-6"}, assistantwire.PurposeFailureUpstream, "503", "test", *now, nil)
	checkBackup("server") // installed but cooling down
	p := map[string]any{"machine_id": "server"}
	if err := c.ApplyModel(ctx, id, p); err != nil || p["launcher"] != "claude-b" || p["model"] != "claude-sonnet-4-5" || p["launch"] != "engine" {
		t.Fatalf("fallback = %v, %v", p, err)
	}
	if b, err := c.ResolveModel(ctx, "agent.new"); err != nil || b != owner {
		t.Fatalf("changed owner = %+v, %v", b, err)
	}
}

func TestVisitorAgentAutomaticRole(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	h.settings.collaborationRoles = true
	visitor := requestrole.WithVisitor(t.Context(), "full")
	if err := c.SaveModelRecord(visitor, PurposeLarkxGuestAgent, 0, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "guest-model"}); err != nil {
		t.Fatal(err)
	}
	for _, launcher := range []string{"claude", "codex"} {
		t.Run(launcher, func(t *testing.T) {
			putRoleLaunchProfile(t, h, map[string]ModelTier{"dev": {Launcher: launcher, Model: "role-model"}})
			req := LaunchResolveReq{
				Draft:   assistantwire.LaunchDraftInput{Machine: "box", Workdir: "/code/app"},
				DraftFn: launchadapt.DraftFromTaskPlan, EntryPoint: "task_plan", TaskDispatch: true,
			}
			check := func(phase, l, m, wantLauncher, wantModel string, err error) {
				t.Helper()
				if err != nil || l != wantLauncher || m != wantModel {
					t.Errorf("%s = %q/%q, %v; want %s/%s", phase, l, m, err, wantLauncher, wantModel)
				}
			}
			l, m, err := c.TaskStartCompatibilityModel(visitor, req, "box")
			check("placement", l, m, "claude", "guest-model", err)
			r, _, err := c.ResolveLaunch(visitor, req)
			check("launch", r.LegacyLauncher, r.EffectiveModel(), "claude", "guest-model", err)
			r, _, err = c.FitTaskLaunch(visitor, req, "dev", false, nil)
			check("automatic role refit", r.LegacyLauncher, r.EffectiveModel(), "claude", "guest-model", err)
			r, _, err = c.FitTaskLaunch(t.Context(), req, "dev", false, nil)
			check("owner refit", r.LegacyLauncher, r.EffectiveModel(), launcher, "role-model", err)
			req.Draft.Preset = "dev"
			r, _, err = c.FitTaskLaunch(visitor, req, "dev", false, nil)
			check("explicit role refit", r.LegacyLauncher, r.EffectiveModel(), launcher, "role-model", err)
		})
	}
}
