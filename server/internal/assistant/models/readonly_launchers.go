package models

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// LauncherReadonlyCompatible reports whether a launcher entry can safely run an enforced read-only task.
func LauncherReadonlyCompatible(l assistantwire.ConfiguredLauncher) bool {
	if l.ReadonlyUnsupported || isExternalAdapterLauncher(l.Launcher) {
		return false
	}
	agent := cmp.Or(l.AgentType, namedAgent(l.Name, l.Agent), "claude")
	if ReplacementReadonlyCompatible(l.Name, agent, l.Source) && (agent == "claude" || agent == "codex") {
		return true
	}
	return enforcesReadonlyLauncher(l.Name, agent, l.Source, l.EnforceReadonly, l.ReadonlyUnsupported)
}

func mergeConfiguredLaunchers(list []proto.Launcher, overrides []assistantwire.ConfiguredLauncher) []proto.Launcher {
	for _, ov := range overrides {
		if ov.Name == "" || proto.IsExternalLauncher(ov.Name) || ov.Source == proto.ExternalLauncherSource {
			continue
		}
		if idx := slices.IndexFunc(list, func(l proto.Launcher) bool { return l.Name == ov.Name }); idx >= 0 {
			if ov.AgentType != "" && list[idx].Agent != ov.AgentType {
				list[idx].Agent = ov.AgentType
				list[idx].EnforceReadonly = false
			}
			if ov.BaseURL != "" {
				list[idx].BaseURL = ov.BaseURL
			}
			if ov.Model != "" {
				list[idx].Model = ov.Model
			}
			continue
		}
		l := ov.Launcher
		if ov.AgentType != "" {
			l.Agent = ov.AgentType
		}
		list = append(list, l)
	}
	return list
}

func hasLiveNodeRow(nodeLaunchers []proto.LauncherEnvelope, list []proto.Launcher) bool {
	return slices.ContainsFunc(nodeLaunchers, func(env proto.LauncherEnvelope) bool {
		src := compat.Source(env.Source)
		return src != "persona" && src != "builtin"
	}) || slices.ContainsFunc(list, func(l proto.Launcher) bool {
		src := compat.Source(l.Source)
		return src != "persona" && src != "builtin"
	})
}

func readonlyCompatibleLauncherNames(list []proto.Launcher, exclude ...string) []string {
	var matched []assistantwire.ConfiguredLauncher
	seen := map[string]bool{}
	for _, name := range exclude {
		if name != "" {
			seen[name] = true
		}
	}
	for _, raw := range list {
		if raw.Name == "" || seen[raw.Name] {
			continue
		}
		l := assistantwire.ConfiguredLauncher{Launcher: raw, AgentType: cmp.Or(namedAgent(raw.Name, raw.Agent), "claude")}
		if LauncherReadonlyCompatible(l) {
			seen[l.Name] = true
			matched = append(matched, l)
		}
	}
	SortReplacementOrder(matched, func(l assistantwire.ConfiguredLauncher) (string, string) {
		return l.Name, l.AgentType
	})
	names := make([]string, 0, len(matched))
	for _, l := range matched {
		names = append(names, l.Name)
	}
	return names
}

func agyReadonlyRefusal(lang i18n.Lang, entryPoint, machine, launcher, host string, rolesEnabled, hostBlockedCompanion bool, list []proto.Launcher) *rpc.Error {
	alts := readonlyCompatibleLauncherNames(list, launcher)
	launchers := strings.Join(alts, ", ")
	key := "assistant-tasks.readonly_launcher_unsupported"
	if entryPoint != "" && entryPoint != "task_plan" {
		key = "assistant-tasks.readonly_launcher_unsupported_dispatch"
	}
	if rolesEnabled {
		key = "assistant-tasks.readonly_role_unsupported"
		launchers = ""
	}
	args := i18n.Args{
		"machine":   cmp.Or(machine, "—"),
		"launcher":  cmp.Or(launcher, "agy"),
		"agent":     KindName("agy"),
		"launchers": cmp.Or(launchers, "—"),
	}
	if hostBlockedCompanion && host != "" && !rolesEnabled {
		key = "assistant-tasks.readonly_host_unsupported"
		args["host"] = host
	}
	data, _ := json.Marshal(map[string]string{
		"launcher":  cmp.Or(launcher, "agy"),
		"launchers": launchers,
		"delivered": "none",
	})
	return &rpc.Error{Code: "readonly_unsupported", Data: data, Message: i18n.T(lang, key, args)}
}

// ReadonlyLaunchersOn lists launchers on machineID permitted for read-only work,
// falling back to plain claude when the node listing fails and Claude is present.
func (c *Component) ReadonlyLaunchersOn(ctx context.Context, machineID, claudeVersion string) []string {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list, err := c.PickerLaunchers(cctx, machineID)
	if err != nil && claudeVersion != "" {
		return []string{"claude"}
	}
	var matched []assistantwire.ConfiguredLauncher
	seen := map[string]bool{}
	for _, l := range list {
		if l.Name == "" || seen[l.Name] {
			continue
		}
		if LauncherReadonlyCompatible(l) {
			seen[l.Name] = true
			matched = append(matched, l)
		}
	}
	SortReplacementOrder(matched, func(l assistantwire.ConfiguredLauncher) (string, string) {
		return l.Name, l.AgentType
	})
	names := make([]string, 0, len(matched))
	for _, l := range matched {
		names = append(names, l.Name)
	}
	return names
}
