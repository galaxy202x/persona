package hub

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

var hubCutoverRegistry, hubCutoverPolicy = installupgrade.HubMigrationRegistry, installupgrade.PublishedHubPolicy
var hubCutoverCompatibility = db.CurrentCompatibility

var publishedManagerPredecessor func() int64 // optional handover fixture
var managerPredecessor = sync.OnceValues(func() (int64, error) {
	return installupgrade.ManagerPredecessor(installupgrade.PublishedHubPolicy())
})

// The Hub restarts its child or service-bound Manager during a controlled switch. Its authenticated
// hello comes after the Manager opens its stores, even when it has no Nodes to reconnect.
func (h *Hub) builtinManagerReady(version string) bool {
	if !h.cfg.Assistant.StartsBuiltin() && !h.cfg.Assistant.ServiceBound() {
		return true
	}
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	c := h.bus.current[busAssistant]
	return c != nil && c.presence.Version == version
}

func loadStartupConfig(controlled *update.Pending) (*Config, error) {
	if controlled != nil {
		return runningHubConfig()
	}
	return LoadConfig()
}

func (u *updater) prepareControlled(p *update.Pending, plan installupgrade.CutoverPlan) error {
	return updateprogram.PrepareControlled(updateprogram.PrepareControlledDeps{
		Dir:           u.dir,
		Logf:          u.h.logf,
		ClearProgress: u.clearControlledProgress,
		Progress:      u.controlledProgress,
	}, p, plan)
}

func (u *updater) switchControlled(p update.Pending) error {
	var slotSwitch func(context.Context, string, int64, bool) error
	if u.h.slot != nil {
		slotSwitch = u.h.slot.SwitchControlled
	}
	return updateprogram.SwitchControlled(updateprogram.SwitchControlledDeps{
		Dir:              u.dir,
		StorePending:     func(pending *update.Pending) { u.cutoverShutdown.Store(pending) },
		HasSlot:          u.h.slot != nil,
		SlotSwitch:       slotSwitch,
		ForceRequested:   u.forceRequested,
		RequestStop:      u.requestCutoverStop,
		StartWatch:       u.startWatch,
		VerifyIdleRoster: func() error { return u.h.verifyIdleRoster(true) },
		BusyErr:          errUpdateBusy,
	}, p)
}

// finishControlledShutdown runs after the previous Hub's last DB writes and pool close. The standby can
// read its configuration beforehand, but the durable writer acknowledgement is required before any dump.
func (u *updater) finishControlledShutdown(p update.Pending, stopped error) error {
	return updateprogram.FinishControlledShutdown(updateprogram.ControlledShutdownDeps{
		Rollback: u.rollbackDeps(),
		Lang:     u.h.userLang,
		HasSlot:  u.h.slot != nil,
	}, p, stopped)
}

func (u *updater) executeControlled(ctx context.Context, p update.Pending) (func(), error) {
	cfg := u.h.cfg
	return updateprogram.ExecuteControlled(ctx, updateprogram.ExecuteControlledDeps{
		Dir:         u.dir,
		ConfigDir:   cfg.dir,
		DatabaseURL: cfg.DatabaseURL,
		Topology: updateprogram.AssistantTopologyConfig{
			External:      cfg.Assistant.External,
			StartsBuiltin: cfg.Assistant.StartsBuiltin(),
			ServiceBound:  cfg.Assistant.ServiceBound(),
		},
		Lang:          u.h.userLang(),
		QuiesceWait:   developmentQuiesceWait,
		Registry:      hubCutoverRegistry,
		Policy:        hubCutoverPolicy,
		Compatibility: hubCutoverCompatibility,
		Logf:          u.h.logf,
		Progress:      u.controlledProgress,
	}, p)
}

func (u *updater) controlledProgress(candidate installupgrade.CandidateID, id installupgrade.AttemptID, phase proto.HubUpgradePhase, percent *int) {
	u.mu.Lock()
	var checks []proto.HubUpgradeCheck
	if u.upgradeStatus != nil {
		checks = u.upgradeStatus.Checks
	}
	u.setUpgradeStatusLocked(proto.HubUpgradeCandidateID(candidate.String()), checks,
		&proto.HubUpgradeAttempt{ID: proto.HubUpgradeAttemptID(id.String()), Phase: phase, Percent: percent})
	u.mu.Unlock()
	u.broadcastStatus()
}

func (u *updater) clearControlledProgress() {
	u.mu.Lock()
	u.setUpgradeStatusLocked("", nil, nil)
	u.mu.Unlock()
}
