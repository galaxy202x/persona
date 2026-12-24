package models

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// AgentDefaultPurpose selects the default for a new Agent, never the model of the
// conversation itself. Only the hub's confirmed visitor mark selects a guest record.
func AgentDefaultPurpose(ctx context.Context) string {
	if root := requestrole.Visitor(ctx); root != "" && root != requestrole.UnsureVisitor {
		return PurposeLarkxGuestAgent
	}
	return "agent.new"
}

// VisitorAgentOverride reports whether a visitor's implicit start has its own
// defaults. An empty record must preserve the parent's launch on task_spawn and
// the existing profile and placement policies on ordinary starts.
func (c *Component) VisitorAgentOverride(ctx context.Context, d assistantwire.LaunchDraftInput) (bool, error) {
	if AgentDefaultPurpose(ctx) != PurposeLarkxGuestAgent || hasLaunchSelection(d.Launcher, d.Runtime, d.Channel) ||
		strings.TrimSpace(d.Model) != "" || strings.TrimSpace(d.Preset) != "" {
		return false, nil
	}
	r, err := c.ModelRecord(ctx, PurposeLarkxGuestAgent)
	return r.Binding != (assistantwire.ModelBinding{}) || len(r.FallbackList()) != 0, err
}

func (c *Component) visitorLaunchDefaults(ctx context.Context, machine string, req LaunchResolveReq, d assistantwire.LaunchDraftInput) (*assistantwire.LaunchDefaultsInput, error) {
	if req.SkipModelDefaults || req.KeepLegacyDefaults || req.Keep != nil {
		return nil, nil
	}
	if req.retryDefaultRole {
		// FitTaskLaunch carries the automatic role to the new machine.
		// Only an explicit role should suppress the visitor default.
		d.Preset = ""
	}
	if use, err := c.VisitorAgentOverride(ctx, d); err != nil || !use {
		return nil, err
	}
	// Selection is shared with placement previews. Do not claim a recovery probe
	// or commit a health event just for considering a computer.
	p, _ := builtinModelPurpose(PurposeLarkxGuestAgent)
	p.MachineID = machine
	b, _, _, err := c.purposeBinding(ctx, p.ID, p, true, false, "")
	if err != nil {
		return nil, err
	}
	defaults := launchDefaults(b, false)
	return &defaults, nil
}
