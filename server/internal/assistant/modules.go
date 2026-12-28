package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/briefingadapt"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/modruntime"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// The built-in feature modules (docs/architecture/core-and-modules.md): the assistant reaches them only through its
// kernel (internal/assistant/kernel), which loads those compiled in (internal/modules/all) and switched on.

const modulesKey = db.ModulesSettingKey

// ModuleSwitch is the value of the modules settings row.
type ModuleSwitch = settings.ModuleSwitch

// ReadStartupModules reads the modules settings row: the ids of the modules switched off, client-only and extensions'
// ones too. The manager reads it when it starts (main.go), with its knowledge base's directory, and hands it to New.
func ReadStartupModules(ctx context.Context, st Store, kbDir string, logf func(string, ...any)) []string {
	return readModuleSwitchFor(ctx, st, kernel.Builtin(), kbDir, logf)
}

// ReadModuleSwitch is ReadStartupModules without a knowledge base.
func ReadModuleSwitch(ctx context.Context, st Store, logf func(string, ...any)) []string {
	return ReadStartupModules(ctx, st, "", logf)
}

// readModuleSwitchFor is ReadStartupModules for an explicit module list, "default": "off" manifests included.
func readModuleSwitchFor(ctx context.Context, st Store, mods []modapi.Module, kbDir string, logf func(format string, args ...any)) []string {
	return settings.StartupSwitch(ctx, st, func(ctx context.Context) (bool, error) {
		var profile Settings
		_, err := st.Setting(ctx, settingsKey, &profile)
		on, _ := profile.hasTaskWorkspaceSettings()
		return on, err
	}, modruntime.SavedData(st, kbDir), logf).Off(mods)
}

func (host settingsHost) ModuleSnapshot(ctx context.Context) settings.ModuleSnapshot {
	return host.s.moduleRuntime.For(ctx)
}

func (host settingsHost) CurrentModuleSnapshot() settings.ModuleSnapshot {
	return host.s.moduleRuntime.Current()
}

// loadModules seals the Core route bindings and supplies the ports once per Manager.
func (s *Service) loadModules(mods []modapi.Module, off []string) {
	s.backgroundComponents.briefing = s.newBriefing(briefingadapt.Installed(func() any { return s.ext }))
	s.origins.publishing = webpublishadapt.Bind(webPublishHost{s, s, s, s}, func() any { return s.ext }, s.appCall).WithExternalReviews(func(ctx context.Context) bool { return s.moduleKernel(ctx).Loaded("external-review") })
	s.moduleChanges.SetPublish(func(ctx context.Context, sw ModuleSwitch) error {
		before := s.moduleRuntime.Current()
		return s.moduleRuntime.PublishSettled(sw, func(toolsChanged bool) {
			if ext, ok := s.ext.(interface{ SyncModules(moduleswitch.Set) }); ok {
				ext.SyncModules(s.moduleRuntime.Current().Switch())
			}
			if toolsChanged {
				s.mcpChanges.Notify()
			}
			if !slices.Equal(before.Kernel().Modules(), s.moduleRuntime.Current().Kernel().Modules()) {
				broadcastSettingsChanged(ctx, s)
			}
			if hub, ok := s.currentHub().(interface{ PublishManagerStatus() }); ok {
				hub.PublishManagerStatus()
			}
		}, schedule.RetireRemovedOwnedModules(ctx, s.schedule, s.logf))
	})
	s.moduleChanges.Routes(s.handle, s.managerIdentity, settingsHost{s, s})
	s.moduleRuntime.Load(mods, off, s.modulePorts(), reservedCoreToolNames(), s.moduleRoute, s.logf)
}

func (s *Service) moduleRoute(pattern string, handler http.HandlerFunc) http.HandlerFunc {
	return s.scopeRoute(pattern, func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(larkhost.WithLayer(r.Context(), s.larkModule)))
	})
}

func (s *Service) moduleKernel(ctx context.Context) *kernel.Kernel {
	return s.moduleRuntime.For(ctx).Kernel()
}

// reservedCoreToolNames are names a module may not take, whether a conditional core tool is enabled now or later;
// the original history tools are reserved before installation discovery.
func reservedCoreToolNames() map[string]bool {
	out := map[string]bool{}
	for _, name := range slices.Concat(agentKnowledgeToolNames, toolfold.TaskKernelToolNames, knowledgeuihost.Tools(moduleswitch.Set{})) {
		out[name] = true
	}
	for _, name := range slices.Concat(append(assembly.ToolNames(toolNames), ownerActionPrepareTool, "todo_split", "todo_merge", "todo_external_run", "todo_evidence_add", "health_intake", "health_strength", "urgent_call", knowledge.FolderSearchTool, knowledge.FolderReadTool, spaceStateTool, externalSourcesReadTool, externalSourcesWriteTool, "kb_graph", "memory_remember", "kb_relations", "direction_get",
		"resource_acquire", "resource_get", "resource_renew", "resource_release", "resource_cancel", assistantwire.ResourceLaneTool, assistantwire.ResourceLaneControlTool, expandEventTool, channelroute.ReplyTool, "outbound_doc_prepare"), healthhost.DeviceToolNames()) {
		out[name] = true
	}
	return out
}

func (s *Service) weeklyReviews() reviews.WeeklyCompat {
	host, _ := s.ext.(reviews.InstallationHost)
	return reviews.NewWeeklyCompat(host)
}

type weeklySettings struct{ reviews.WeeklyCompat }

func (weekly weeklySettings) PrepareChange(ctx context.Context, raw json.RawMessage) (*settings.ModuleValueChange, string, error) {
	proposal, err := weekly.PrepareSetting(ctx, raw)
	if err != nil {
		return nil, "", err
	}
	return settings.WeeklyChange(proposal.Before, proposal.After, proposal.CardText, proposal.Apply)
}

func (s *Service) moduleFeatures() []string {
	features := s.moduleRuntime.Current().Features()
	if s.ext == nil && knowledgeuihost.InBuild(s.moduleSwitch) {
		features = append(features, "module."+knowledgeuihost.ModuleID)
	} else {
		features = s.moduleChanges.Features(s.runCtx(), features)
	}
	return healthhost.ProjectModuleFeatures(features, s.healthProjection(s.runCtx(), true))
}

func (s *Service) moduleTools(ctx context.Context) []proto.Tool {
	out := toolscope.ModuleTools(ctx, s.moduleKernel(ctx), false)
	return append(out, s.origins.publishing.Tools(ctx)...)
}

func (s *Service) runModuleTool(ctx context.Context, machine, self, name string, args json.RawMessage) (string, error, bool) {
	return toolscope.RunModuleTool(ctx, s.moduleKernel(ctx), s.origins.publishing, false, machine, self, name, args, s.reactions().Tool)
}

type moduleValue = settings.ModuleValue

func (host settingsHost) BriefingSetting(ctx context.Context) (modapi.Setting, bool) {
	return briefingadapt.Setting(briefPromptPort{}), host.s.backgroundComponents.briefing.Enabled(ctx)
}

// moduleField locates the stored value shared by reads and writes, including while its module is off.
func moduleField(v *Settings, key string) *moduleValue {
	switch key {
	case settings.BriefingWaitsKey:
		return &v.BriefingWaits
	case modapi.OwnerWordsProgressAwayKey:
		return &v.ProgressAway
	case modapi.OwnerWordsTriageEnabledKey:
		return &v.OwnerWordsTriageEnabled
	case modapi.OwnerWordsTriageEveryKey:
		return &v.OwnerWordsTriageEvery
	}
	return nil
}

func moduleStored(v Settings, key string) json.RawMessage {
	if field := moduleField(&v, key); field != nil {
		return json.RawMessage(*field)
	}
	return nil
}

func (host settingsHost) ReversibleSettingsEnabled(ctx context.Context) bool {
	return host.s.reversibleSettingsEnabled(ctx)
}

func (host settingsHost) ReadModuleValue(ctx context.Context, key string) json.RawMessage {
	return moduleStored(host.s.settings(ctx), key)
}

func (host settingsHost) UpdateModuleValue(ctx context.Context, key string, assign func(*moduleValue) error) error {
	_, err := host.s.updateSettings(ctx, func(profile *Settings) error {
		return assign(moduleField(profile, key))
	})
	if err == nil {
		host.s.settingsChanged(ctx)
	}
	return err
}

func (host settingsHost) SettingsChanged(ctx context.Context) { host.s.settingsChanged(ctx) }

func unavailableModuleSetting(key string) error { return settings.UnavailableModuleSetting(key) }

// briefingWaits are the wait rules of the routine facts' module for the settings v; false when no module gives the
// routine facts (no verified provider is enabled).
func (s *Service) briefingWaits(ctx context.Context, v Settings) (briefingadapt.WaitRules, bool) {
	if !s.backgroundComponents.briefing.Enabled(ctx) {
		return nil, false
	}
	return briefingadapt.WaitsOf(moduleStored(v, briefingadapt.SettingKey)), true
}

// briefingOn says whether the program supplies routine facts: without one a routine with facts on opens with none, and
// a daily report with the north star's lines alone.
func (s *Service) briefingOn() bool {
	return s.backgroundComponents.briefing.Enabled(s.runCtx())
}

// briefingRunner admits new work only while the installed program is enabled.
func (s *Service) briefingRunner(ctx context.Context) (*briefingadapt.Runner, bool) {
	if !s.backgroundComponents.briefing.Enabled(ctx) {
		return nil, false
	}
	return s.backgroundComponents.briefing, true
}
