package hub

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// The hub updating itself to the publisher's release (docs/operations/hub-update.md"Updating"): check the manifest every hour, download and verify, wait until the assistant and every agent are idle, swap the binary (keeping the old
// one), restart into the new one, and check that computers can reconnect with each connection kind in use;
// otherwise go back to the old binary, by the new process itself or by the old one's watchdog. A build that went
// back is not tried again automatically. Then the nodes follow, through deploy.go.

const (
	updateCheckEvery    = time.Duration(updateprogram.DefaultCheckIntervalMinutes) * time.Minute // docs/operations/hub-update.md "Checking for updates"
	updateFirstCheck    = updateprogram.UpdateFirstCheck
	updateWatchFor      = 3 * time.Minute
	updateMaxStarts     = updateprogram.MaxStarts
	updateSettingsKey   = updateprogram.UpdateSettingsKey
	updateRequestLimit  = updateprogram.UpdateRequestLimit
	updateDownloadLimit = updateprogram.UpdateDownloadLimit
	releaseRefreshEvery = updateprogram.ReleaseRefreshEvery
	releaseFreshFor     = updateprogram.ReleaseFreshFor
)

var (
	errNoUpdate   = updateprogram.ErrNoUpdate
	errNotRelease = updateprogram.ErrNotRelease
	errUpdateBusy = updateprogram.ErrUpdateBusy
)

type updateRecord = updateprogram.HistoryRecord
type updateSettings = updateprogram.Settings

// The busy codes say why a busy[] item blocks the restart. The set is closed (docs/assistant/manager-handover.md §11, the
// hub layer's rows of the blocker codes); a client shows an unknown code as "other".
const (
	busyConversationTurn     = "conversation_turn"      // a conversation is working on a turn
	busyConversationNeedsYou = "conversation_needs_you" // a conversation waits for the owner
	busyMachineRedeploying   = "machine_redeploying"    // a machine is being redeployed
	busyOther                = "other"                  // a node-level idle refusal with no more specific code
)

// busyItem is something the restart would interrupt. It is an alias of the updateprogram wire shape so the
// broadcast allowlist projection and the HTTP view share one JSON contract.
type busyItem = updateprogram.BusyItem

// updater is the hub's end of its updates: the coordinator, and how this process stops for a controlled one.
type updater struct {
	updateprogram.Coordinator
	h                  *Hub
	clientPolicy       *hubPolicy      // the rules clients are admitted by; nil means the compiled ones
	controlledBoot     *update.Pending // set by boot before loading config or opening the database
	cutoverShutdown    atomic.Pointer[update.Pending]
	requestCutoverStop context.CancelFunc
}

func newUpdater(h *Hub) *updater {
	u := &updater{h: h}
	u.Connect(u.hubPorts(h))
	u.Exec, u.FrontWait = execHubBinary, updateprogram.NewFrontWait(h.machineName, h.logf)
	if h.slot != nil {
		u.Exec = h.slotExec
		u.FrontWait.WatchSlot(h.slot, u.CanHandoverIdle, func() error { return h.verifyIdleRoster(true) })
		u.Handover = func(ctx context.Context, target string, build int64) error {
			return hubedge.RunChildHandoverSwitch(ctx, h.slot, target, build, !u.ForceRequested(), h.cfg != nil && h.cfg.Assistant.StartsBuiltin(),
				func() bool { return h.bus.handover.IsHolding(busAssistant) },
				func(cctx context.Context, method string, params, out any) error {
					return h.callBusAsIs(cctx, busAssistant, method, params, out)
				},
				func() {
					h.dropProbationConn(busAssistant, "handover abort fallback")
					_ = h.bus.handover.Abort(busAssistant, 0)
				}, h.logf)
		}
		u.EdgeConfirmed = h.slot.Confirmed
		u.EdgeRefresh = func(ctx context.Context, control string) error {
			return h.slot.RefreshEdge(ctx, control, func(ctx context.Context) bool {
				ok, err := UpgradeCheck(ctx, io.Discard, false)
				return err == nil && ok
			})
		}
	}
	return u
}

// slotExec is how a slot (the edge started it, hub_edge.go) runs the binary at path instead of exec'ing it: once it
// serves, the edge switches to path (rollback: it stops this one); before that (boot) it exits and the edge starts it
// again at once on the binary now at its path.
func (h *Hub) slotExec(path string) error {
	if !h.slot.Serving() {
		h.logf("update: starting again on %s", path)
		os.Exit(hubedge.RespawnCode)
	}
	if !h.bus.childProbation.Confirmed() {
		if gen, takeback, ok := hubedge.InheritedChildHandoverSpec(); ok && !takeback {
			return h.slot.SwitchRollbackHandover(context.Background(), path, "", 0, gen)
		}
	}
	return h.slot.Switch(context.Background(), path, "", hubedge.KindRollback, 0)
}

// ServerBinary is the program that is the whole server: this one, unless it is persona-hub, which runs the hub
// alone: then the personad beside it (docs/server/server.md "Programs"). The update's target goes by it (personad is
// the release's main download; persona-hub is swapped as a program and the hub goes on as it: runAs), and so does
// setup's service binary. What the hub runs goes by the program it runs as: the built-in manager it starts is
// persona-manager beside persona-hub (managerBinary).
func ServerBinary() (string, error) { return updateprogram.ResolveServerBinary() }

// runAs is Pending.Run for an update that swapped programs beside personad: the persona-hub among them when the hub
// runs as that persona-hub, so it goes on as the hub's own program; "" otherwise (it goes on as personad, the target).
// A release without persona-hub leaves it on personad, the same build, rather than on a persona-hub the update did
// not replace.
// startWatchdog runs `<old binary> update-watch <pending>` in its own session, its output in update/watch.log.
func execHubBinary(path string) error {
	// The sockets systemd passed go on to the new binary (listen.go): it could not listen otherwise.
	// The hub's arguments; `hub …` when it runs as persona-hub and path is personad (update.TargetArgs).
	return execKeepingListeners(path, append([]string{path}, update.TargetArgs(os.Args, path)...), os.Environ())
}

func execPreHubSlot(slot *hubedge.Slot, logger *log.Logger, path string) error {
	if !slot.Serving() {
		logger.Printf("update: starting again on %s", path)
		os.Exit(hubedge.RespawnCode)
	}
	return slot.Switch(context.Background(), path, "", hubedge.KindRollback, 0)
}

// newPreHubBoot constructs the pre-Hub startup update lifecycle controller used before hub.json
// or the database exists. It holds no Hub, Config, store, or push handle.
func newPreHubBoot(b update.Build, logger *log.Logger, slot *hubedge.Slot) *updateprogram.Boot {
	execFn := execHubBinary
	if slot != nil {
		execFn = func(path string) error { return execPreHubSlot(slot, logger, path) }
	}
	return updateprogram.NewBoot(updateprogram.BootOptions{
		Dir:     update.Dir(),
		Build:   b.Number,
		Standby: slot != nil && slot.Standby,
		Logf:    logger.Printf,
		Exec:    execFn,
	})
}

// boot runs startup recovery through the updateprogram Boot controller and records any controlled cutover
// candidate on u for root tests and runtime startup flows.
func (u *updater) boot() (bool, error) {
	deps := u.RollbackDeps()
	b := updateprogram.NewBoot(updateprogram.BootOptions{
		Dir:               deps.Dir,
		Build:             u.h.build.Number,
		ConfigDir:         deps.ConfigDir,
		Lang:              u.h.userLang,
		Logf:              deps.Logf,
		Exec:              deps.Exec,
		MirrorSent:        deps.MirrorSent,
		OnInstallStateErr: deps.OnInstallStateErr,
		MustConfirm:       func() { u.SetConfirmed(false) },
	})
	updating, err := b.Recover()
	u.controlledBoot = b.ControlledBoot()
	return updating, err
}

// BootRecoveryForTest runs the real startup recovery against a disposable update home; subpackage tests cannot
// reach the unexported boot and updater. Production startup uses the same pre-Hub Boot controller.
func BootRecoveryForTest(dir string, build int64) (bool, error) {
	return updateprogram.NewBoot(updateprogram.BootOptions{
		Dir:   dir,
		Build: build,
	}).Recover()
}

// NodeConnection is how computer id is connected now; false once it is gone from the configuration.
func (a hubActivity) NodeConnection(id string) (updateprogram.NodeConnection, bool) {
	m := a.h.localMachine(id)
	if m == nil {
		return updateprogram.NodeConnection{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	kind := m.kind()
	if m.snap != nil {
		kind = m.snap.Kind // during a Link switch the Hub's entry can change before the manager starts using it
	}
	// A manager still waiting for a node reports it online, with a WarmUntil.
	return updateprogram.NewNodeConnection(id, kindName(kind), m.online && m.warmUntil.IsZero()), true
}

// su is a hub-selfupdate text in l.
func su(l i18n.Lang, name string, args ...i18n.Args) string {
	return i18n.T(l, "hub-selfupdate."+name, args...)
}

// updateView is GET /api/v1/hub/update. It is an alias of the updateprogram wire shape so the broadcast
// allowlist projection and the HTTP DTO share one JSON contract.
type updateView = updateprogram.StatusView

type latestView = updateprogram.LatestView

// imageView is the image a Docker hub runs, for the app's instructions: a pinned tag has to be changed in .env.
type imageView = updateprogram.ImageView

var errUpgradeRecovery = updateprogram.ErrUpgradeRecovery

type hubPolicy = installupgrade.HubPolicy

// admissionPolicy is the rules this Hub admits clients by: always its own, never a candidate's.
func (h *Hub) admissionPolicy() hubPolicy {
	if h.upd != nil && h.upd.clientPolicy != nil {
		return *h.upd.clientPolicy
	}
	return installupgrade.RunningHubPolicy()
}

func (client requestClient) incompatibility(policy hubPolicy) (string, error) {
	return updateprogram.ClientIncompatibility(policy, updateprogram.BuildInfo{
		Platform: client.Platform, Channel: client.Channel, Build: client.Build,
		ClientProtocol: client.ClientProtocol, MinHubProtocol: client.MinHubProtocol,
	})
}

func installState(dir string) installupgrade.InstallState { return updateprogram.InstallState(dir) }

// AdmitDirectSwitch protects an operator using a new CLI against an Edge started by an older build.
func AdmitDirectSwitch(ctx context.Context, binary string, allowClientIncompat bool) error {
	return updateprogram.AdmitDirectSwitch(ctx, binary, allowClientIncompat)
}

// publicUpdateView is the broadcast allowlist projection. The root DTO is an alias of the package shape.
type updateBroadcastEnvelope = updateprogram.BroadcastEnvelope

// redactUpdateEnvelope projects a raw hub_update envelope for broadcast/replay. An envelope without an update fails,
// so the caller drops it (or restarts the replay) instead of sending a made-up idle status.
func redactUpdateEnvelope(e updateBroadcastEnvelope, lang i18n.Lang) ([]byte, error) {
	var view updateView
	if err := json.Unmarshal(e.Update, &view); err != nil {
		return nil, err
	}
	projected := newHubUpdateEvent(updateprogram.PublicUpdateView(view, lang))
	projected.Redacted = true
	return json.Marshal(projected)
}

// UpgradeCheck reports whether this executable can start against the installation's current databases. It reads
// the journal, configuration and ledgers without using any startup or installer entry point.
func UpgradeCheck(ctx context.Context, out io.Writer, allowClientIncompat bool) (bool, error) {
	return updateprogram.CheckUpgrade(ctx, out, allowClientIncompat, decodeHubJSON)
}

// decodeHubJSON decodes hub.json into the whole Config, as the hub's start does: the upgrade check refuses what it would.
func decodeHubJSON(raw []byte) error {
	return json.Unmarshal(raw, new(Config))
}
