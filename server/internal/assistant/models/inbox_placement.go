package models

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/placement"
)

func (c *Component) InboxMachine(ctx context.Context, explicit, primary string, backups []string, link placement.PhysicalLink) string {
	if explicit != "" {
		if _, ok := c.host.Device(ctx, explicit); ok {
			primary = explicit
		}
	}
	return placement.Resolve(ctx, primary, backups, link, c.inboxBackupReady)
}

func (c *Component) inboxBackupReady(ctx context.Context, machine string) bool {
	if _, ok := c.host.Device(ctx, machine); !ok {
		return false
	}
	ctx = WithPoolMachine(ctx, machine)
	binding, err := c.DefaultOf(PurposeAgent).resolve(ctx)
	if err != nil {
		return false
	}
	name, ok := strings.CutPrefix(binding.Provider, "launcher.")
	if !ok || name == "" {
		return false
	}
	if health, found := c.launcherHealthWithSessionLimits(ctx, machine, name); found && health.Unusable() {
		return false
	}
	picker, known, err := c.PickerLaunchersKnown(ctx, machine, "")
	if err != nil || !known {
		return false
	}
	fits, err := c.inboxLaunchersOf(ctx, machine, picker)
	if err == nil {
		for _, launcher := range fits {
			if launcher.Name == name {
				return c.LauncherScopeErr(ctx, machine, name) == nil
			}
		}
	}
	return false
}
