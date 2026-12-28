package updateprogram

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/updatelayers"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

const (
	UpdateFirstCheck   = time.Minute
	updateConfirmIn    = 2 * time.Minute
	updateIdleEvery    = 30 * time.Second
	updateManualIdle   = 2 * time.Hour
	updateHistoryKeep  = 50
	UpdateSettingsKey  = "hub_update"
	UpdateRequestLimit = 30 * time.Second
	// androidSyncLimit bounds reading android.json and downloading the APK it names (about 20 MB) at each check.
	androidSyncLimit = 10 * time.Minute
	// DevelopmentQuiesceWait bounds waiting for an in-flight write or the manager's shutdown; a snapshot never waits
	// forever on a stuck handler.
	DevelopmentQuiesceWait = 2 * time.Minute

	// An install script (GET /i/<code>, managers_install.go) carries the release's sha256s: when the hub last read
	// latest.json longer than ReleaseFreshFor ago it reads it again first, waiting at most releaseRefreshLimit, and
	// tries that at most once every ReleaseRefreshEvery whatever the requests. Fresh for no longer than that: someone
	// whose download failed its checksum right after a release gets the new sums by asking again a minute later.
	ReleaseRefreshEvery = time.Minute
	ReleaseFreshFor     = ReleaseRefreshEvery
	releaseRefreshLimit = 5 * time.Second
)

// ErrNoUpdate says that nothing newer is on offer.
var ErrNoUpdate = i18n.Err("hub-selfupdate.err_no_update")

func (u *updateState) checkIntervalLocked() time.Duration {
	return CheckInterval(u.Settings.CheckIntervalMinutes)
}

func (u *updateState) CheckInterval() time.Duration {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return u.checkIntervalLocked()
}

func (u *updateState) checkScheduleState() (time.Duration, time.Time) {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return u.checkIntervalLocked(), u.LastCheck
}

func (u *updateState) signalCheckSchedule() {
	select {
	case u.checkScheduleCh <- struct{}{}:
	default:
	}
}

// updateState is what the checks, the update under way and the views share. Mu guards it, except for checkScheduleCh,
// Confirmed, and finishing and refreshing, whose locks are taken before Mu. A method that needs more is the
// coordinator's.
type updateState struct {
	Mu       sync.Mutex
	Settings Settings
	Loaded   bool
	// checkScheduleCh nudges the loop after an interval change; buffered and nil-safe for bare test updaters.
	checkScheduleCh   chan struct{}
	State             string // idle | checking | available | downloading | waiting_idle | restarting | confirming | updated | rolled_back | failed
	Progress, ErrText string
	Release           *update.Published
	// layerSince, layerEpoch, layerRev and LastLayers: the status layers (manager-handover.md §11), when each item took
	// its state, the epoch and revision they are reported at, and the last snapshot.
	layerSince        updatelayers.Since
	layerEpoch        string
	layerRev          int
	LastLayers        assistantwire.UpdateLayers
	blocked           error  // why release cannot be installed here (unreplaced), as of when it was read; nil when it can
	newestImage       string // a Docker hub: the newest release tag of its image
	LastCheck         time.Time
	Busy              []BusyItem
	attempt           *developmentAttempt // nil once adoption wins
	Running, Checking bool
	checkRun          *updateCheckRun
	checkReads        []*updateCheckRun // recent asynchronous results
	OpGen             uint64            // bumped whenever an update or check starts, preventing busy-check ABA races
	Now               bool              // the user confirmed "Update now": stop waiting for idle
	NowBy             Requester
	Confirmed         atomic.Bool // no update to confirm, or this process confirmed it; health reads it without Mu, which is held across database calls

	developmentProgress *update.DevelopmentProgress
	developmentStarted  time.Time
	UpgradeStatus       *proto.HubUpgradeStatus // immutable snapshot
	upgradeFor          *update.Published       // the selection the checks belong to
	upgradeBridge       *string                 // nil for ordinary checks, empty for a bridge without a verified version
	upgradeProblem      string                  // localized key for a declared check that could not run
	ClientConfirmation  *Approval
	lastClientNotice    ImpactSet
	finishing           Finisher

	// refreshing is held by the one request reading latest.json for an install script (FreshRelease); RefreshTried
	// is when one last did. ReleaseRead is when release was read: a read that worked (LastCheck is when the hub last
	// tried, which the app shows).
	refreshing                sync.Mutex
	RefreshTried, ReleaseRead time.Time
	androidNote               string // what SyncAndroid last logged: the same failure is not logged again every hour
	behindNote                string // the update source and release noteBehind last logged as behind: once per pair, not every hour
}

// coordinator checks for updates, installs and confirms them. It reaches the hub through its ports only.
type coordinator struct {
	updateState
	hub    HubPorts
	Dir    string
	Client *http.Client
	// Hooks the tests replace: run another binary in this process, start the watchdog, find the running binary,
	// alert the phones.
	Exec func(path string) error
	// Handover asks the edge to switch to target, the update to build (a slot only, else nil); nil once this slot is
	// released, else why the new one did not come up.
	Handover      func(ctx context.Context, target string, build int64) error
	EdgeConfirmed func() // tells the edge the update this slot is the result of is confirmed (a slot only, else nil)
	EdgeRefresh   func(context.Context, string) error
	FrontWait     *FrontWait // for the edge's replacement
	StartWatch    func(prev, pendingPath string) error
	Target        func() (string, error)
	// Self is the binary this hub runs as (runningBinary): persona-hub goes on as the persona-hub the update
	// swapped, personad as personad (runAs).
	Self func() (string, error)
	// Services finds what runs a program beside personad: a release that would leave one a service runs as it was is
	// not installed (unreplaced).
	Services                         Finder
	Notify                           func(title, body string)
	ConfirmIn, IdleEvery, ManualIdle time.Duration
	DevRun                           func(context.Context, *update.DevelopmentConfig, string, string, map[string]any, any, func(), func(update.DevelopmentProgress)) error

	// TestAfterBackupRecoveryCheck runs in tests right after UnrecoveredSnapshot
	// and before re-acquiring u.Mu in PUT /api/v1/hub/update/settings.
	TestAfterBackupRecoveryCheck func()
}

// Coordinator is the state and the work of the updates of one hub. Connect it before use.
type Coordinator = coordinator

// Connect readies u to update hub. How this process runs another binary, and the Edge, are the hub's to set.
func (u *coordinator) Connect(hub HubPorts) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Private publishers may atomically deliver verified releases over SSH.
	// A file source uses the same manifest, checksum and ancestry checks as HTTPS.
	transport.RegisterProtocol("file", http.NewFileTransport(http.Dir("/")))
	*u = coordinator{hub: hub, Dir: update.Dir(), Client: &http.Client{Timeout: UpdateDownloadLimit, Transport: transport},
		updateState: updateState{checkScheduleCh: make(chan struct{}, 1), State: "idle"},
		DevRun:      update.DevelopmentRequest, StartWatch: StartWatchdog, Target: ResolveServerBinary, Self: RunningBinary,
		Services: SystemServices(), ConfirmIn: updateConfirmIn, IdleEvery: updateIdleEvery, ManualIdle: updateManualIdle, Notify: hub.Notifier.Push}
	u.Confirmed.Store(true)
	// hub.json's update.proxy, for this client alone (proxyFor).
	transport.Proxy = u.proxyFor
}

func (u *updateState) ForceRequested() bool {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return u.Running && u.Now
}

// CanHandoverIdle answers the edge's last-moment idle recheck before releasing this slot for an update.
func (u *coordinator) CanHandoverIdle() error {
	if u.ForceRequested() {
		return nil
	}
	return BusyRefusal(u.hub.Activity.Busy())
}

func (u *coordinator) RollbackDeps() RollbackDeps {
	return RollbackDeps{
		Dir:        u.Dir,
		ConfigDir:  u.hub.Config().Dir,
		Logf:       u.hub.Logf,
		Exec:       u.Exec,
		MirrorSent: u.hub.MirrorSent,
		OnInstallStateErr: func(p update.Pending) {
			if p.ControlledReady {
				u.clearControlledProgress()
			}
			_ = u.AdmitUpdate()
		},
	}
}

// Start loads the settings, records an update that went back, confirms one under way, removes the downloads nothing
// reads any more, and checks for releases.
func (u *coordinator) Start(ctx context.Context, controlled bool) {
	loadErr := u.Load(ctx)
	u.RecordRolledBack(ctx)
	status, err := InstallState(u.Dir).Inspect()
	p, ok := FinishingUpdate(u.Dir, status)
	finish := func(ctx context.Context, _ update.Pending) { u.resumeFinishing(ctx) }
	if err == nil && status.Phase() == installupgrade.Committed() {
		p, ok = CommittedHubCandidate(u.Dir, status)
		finish = u.Confirm
		if ok && p.ToBuild == u.hub.Build().Number && !controlled {
			u.controlledProgress(status.CandidateID(), status.AttemptID(), proto.HubUpgradePhaseConfirming, nil)
		}
	} else if !ok {
		p = update.Pending{}
		ok, _ = update.Load(update.PendingPath(u.Dir), &p)
		finish = u.Confirm
	}
	if ok && p.ToBuild == u.hub.Build().Number {
		u.PruneDownloads(p.ToBuild)
		go finish(ctx, p)
	} else {
		u.PruneDownloads(0)
		if !ok && u.EdgeRefresh != nil && u.hub.Slot() != nil && u.hub.Slot().Serving() && (loadErr != nil || u.hasRefreshProof()) {
			go u.refreshEdgeWhenIdle(ctx, true)
		}
	}
	go u.Loop(ctx)
}

func (u *coordinator) Load(ctx context.Context) error {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return u.loadLocked(ctx)
}

// loadLocked publishes settings only after a complete read, so a failed read can be retried.
func (u *coordinator) loadLocked(ctx context.Context) error {
	if u.Loaded {
		return nil
	}
	if u.hub.Store() != nil {
		var settings Settings
		if _, err := u.hub.Store().Setting(ctx, UpdateSettingsKey, &settings); err != nil {
			u.hub.Logf("update: settings: %v", err)
			return err
		}
		u.Settings = settings
	}
	u.Loaded = true
	return nil
}

// saveLocked writes the settings (called with u.Mu held after a successful load).
func (u *coordinator) saveLocked(ctx context.Context) error {
	if err := u.loadLocked(ctx); err != nil {
		return err
	}
	if len(u.Settings.History) > updateHistoryKeep {
		u.Settings.History = u.Settings.History[len(u.Settings.History)-updateHistoryKeep:]
	}
	if u.hub.Store() != nil {
		if err := u.hub.Store().PutSetting(ctx, UpdateSettingsKey, u.Settings); err != nil {
			u.hub.Logf("update: save settings: %v", err)
			u.Loaded = false // The next attempt must start from the persisted settings.
			return err
		}
	}
	return nil
}

// applyUpdateSettings runs PUT /api/v1/hub/update/settings's transaction. The HTTP layer in updateprogram decodes
// the body and writes the returned refusal; status 0 means the settings were saved and the caller answers the view.
func (u *coordinator) applyUpdateSettings(ctx context.Context, body SettingsBody) (int, error) {
	if body.Source != nil && *body.Source != "release" && *body.Source != "web-dev" && *body.Source != update.ChannelBeta {
		return http.StatusConflict, i18n.Err("hub-selfupdate.err_busy")
	}
	if body.CheckIntervalMinutes != nil && !ValidCheckInterval(*body.CheckIntervalMinutes) {
		return http.StatusConflict, i18n.Err("hub-selfupdate.err_check_interval", i18n.Args{
			"min": MinCheckIntervalMinutes, "max": MaxCheckIntervalMinutes,
		})
	}
	if body.DevelopmentBackupDirectory != nil || body.DevelopmentBackupRetain != nil {
		u.Mu.Lock()
		busy := u.UpdateActiveLocked() || u.Checking
		u.Mu.Unlock()
		if busy {
			return http.StatusConflict, i18n.Err("hub-selfupdate.err_busy")
		}
	}
	// The folder is checked with the backup command's own rules before any
	// setting changes (IO, so outside the lock). An explicitly empty folder
	// is the Web choice of the recommended one: it is stored as that path so
	// it wins over hub.json's directory, while an omitted field keeps it.
	var backupDir *string
	if body.DevelopmentBackupDirectory != nil {
		dir := *body.DevelopmentBackupDirectory
		if dir == "" {
			dir = backup.RecommendedDevelopmentBackupDir(u.hub.Config().Dir)
		}
		validated, err := backup.ValidateOutputDirectory(u.hub.Config().Dir, dir)
		if err != nil {
			return http.StatusConflict, i18n.Err("hub-selfupdate.err_development_backup_path", i18n.Args{"error": err.Error()})
		}
		backupDir = &validated
	}
	if body.DevelopmentBackupRetain != nil && (*body.DevelopmentBackupRetain < 1 || *body.DevelopmentBackupRetain > MaxDevelopmentBackupRetain) {
		return http.StatusConflict, i18n.Err("hub-selfupdate.err_development_backup_retain", i18n.Args{"max": MaxDevelopmentBackupRetain})
	}
	var checkedCurrent string
	var checkedOpGen uint64
	var checkedRecovery bool
	if backupDir != nil {
		// Snapshots in the folder being left must not be stranded: the
		// helper's coordination marker and its incomplete snapshots both
		// stop any retry until someone looked at them.
		u.Mu.Lock()
		if u.UpdateActiveLocked() || u.Checking {
			u.Mu.Unlock()
			return http.StatusConflict, i18n.Err("hub-selfupdate.err_busy")
		}
		checkedCurrent = u.DevelopmentBackupConfigLocked().Directory
		checkedOpGen = u.OpGen
		u.Mu.Unlock()
		if !backup.SamePath(*backupDir, checkedCurrent) {
			if err := backup.UnrecoveredSnapshot(checkedCurrent); err != nil {
				return http.StatusConflict, i18n.Err("hub-selfupdate.err_development_backup_recovery", i18n.Args{"error": err.Error()})
			}
			checkedRecovery = true
		}
		if hook := u.TestAfterBackupRecoveryCheck; hook != nil {
			hook()
		}
	}
	u.Mu.Lock()
	if err := u.loadLocked(ctx); err != nil {
		u.Mu.Unlock()
		return http.StatusServiceUnavailable, i18n.Err("http-status.unavailable")
	}
	prev := u.Settings
	if body.Source != nil && u.AdoptionUnresolved() {
		u.Mu.Unlock()
		return http.StatusConflict, i18n.Err("hub-selfupdate.err_development_recovery")
	}
	if body.Auto != nil && *body.Auto && (u.developmentLocked() || (body.Source != nil && *body.Source == "web-dev")) && !u.DevelopmentAvailable() {
		u.Mu.Unlock()
		return http.StatusConflict, u.developmentUnavailableErr()
	}
	if body.Source != nil && *body.Source != u.Settings.Source {
		if u.UpdateActiveLocked() || u.Checking {
			u.Mu.Unlock()
			return http.StatusConflict, i18n.Err("hub-selfupdate.err_busy")
		}
		if *body.Source == "web-dev" && !u.DevelopmentAvailable() {
			u.Mu.Unlock()
			return http.StatusConflict, u.developmentUnavailableErr()
		}
		if *body.Source == update.ChannelBeta {
			if _, err := update.BetaFeed(u.hub.Source().URL); err != nil {
				u.Mu.Unlock()
				return http.StatusConflict, errInvalidBetaVersion
			}
		}
	}
	if backupDir != nil || body.DevelopmentBackupRetain != nil {
		if u.UpdateActiveLocked() || u.Checking {
			u.Mu.Unlock()
			return http.StatusConflict, i18n.Err("hub-selfupdate.err_busy")
		}
		if backupDir != nil {
			current := u.DevelopmentBackupConfigLocked().Directory
			sameAsChecked := current == checkedCurrent || backup.SamePath(current, checkedCurrent)
			if !sameAsChecked || (!backup.SamePath(*backupDir, current) && !checkedRecovery) {
				u.Mu.Unlock()
				return http.StatusConflict, i18n.Err("hub-selfupdate.err_busy")
			}
			if !backup.SamePath(*backupDir, current) {
				// Re-check under u.Mu so a failed update or helper marker
				// created after the unlocked check cannot be stranded.
				if err := backup.UnrecoveredSnapshot(current); err != nil {
					u.Mu.Unlock()
					return http.StatusConflict, i18n.Err("hub-selfupdate.err_development_backup_recovery", i18n.Args{"error": err.Error()})
				}
			}
			if u.OpGen != checkedOpGen {
				u.Mu.Unlock()
				return http.StatusConflict, i18n.Err("hub-selfupdate.err_busy")
			}
		}
	}
	if body.Source != nil && *body.Source != u.Settings.Source {
		u.Settings.Source = *body.Source
		u.Settings.DevelopmentAuto = false // entering a channel never opts into automatic adoption
		u.Settings.DevelopmentBackup = nil
	}
	if body.AutoUpdateNodes != nil {
		enabled := *body.AutoUpdateNodes
		u.Settings.AutoUpdateNodes = &enabled
	}
	if backupDir != nil {
		u.Settings.DevelopmentBackupDirectory = backupDir
	}
	if body.DevelopmentBackupRetain != nil {
		u.Settings.DevelopmentBackupRetain = *body.DevelopmentBackupRetain
	}
	if body.CheckIntervalMinutes != nil {
		u.Settings.CheckIntervalMinutes = *body.CheckIntervalMinutes
	}
	if body.Auto != nil {
		a := *body.Auto
		if u.developmentLocked() {
			u.Settings.DevelopmentAuto = a
		} else {
			u.Settings.Auto = &a
		}
		u.Settings.AutoNoticeSeen = true // they chose: no need to tell them again
	}
	if body.AutoNoticeSeen != nil {
		u.Settings.AutoNoticeSeen = *body.AutoNoticeSeen
	}
	if body.HideUpdateNotice != nil {
		u.Settings.HideUpdateNotice = *body.HideUpdateNotice
	}
	checkIntervalChanged := body.CheckIntervalMinutes != nil && u.Settings.CheckIntervalMinutes != prev.CheckIntervalMinutes
	err := u.saveLocked(ctx)
	publishStatusChange := false
	if err != nil {
		// Not saved: an update waiting for idle and the view sent to the apps keep acting on the stored choice.
		u.Settings = prev
	} else {
		if checkIntervalChanged {
			publishStatusChange = true
		}
		if u.Settings.HideUpdateNotice != prev.HideUpdateNotice {
			publishStatusChange = true
		}
		if u.Settings.Source != prev.Source {
			u.OpGen++
			u.discardDevelopmentStageLocked(nil)
			u.Release, u.blocked, u.LastCheck = nil, nil, time.Time{}
			u.upgradeFor, u.upgradeProblem = nil, ""
			u.ReleaseRead, u.RefreshTried = time.Time{}, time.Time{}
			u.setLocked("idle", "", "")
			u.androidNote, u.behindNote = "", ""
			if u.UpgradeStatus != nil {
				publishStatusChange = true
				u.SetUpgradeStatusLocked("", nil, u.UpgradeStatus.Attempt)
			}
		}
	}
	u.Mu.Unlock()
	if err != nil {
		return http.StatusServiceUnavailable, i18n.Err("http-status.unavailable")
	}
	if checkIntervalChanged {
		u.signalCheckSchedule()
	}
	if body.AutoUpdateNodes != nil {
		u.hub.NodesDue(*body.AutoUpdateNodes)
	}
	if publishStatusChange {
		u.BroadcastStatus()
	}
	return 0, nil
}

func (u *coordinator) Record(ctx context.Context, r HistoryRecord) error {
	if r.Layers == nil {
		r.Layers = u.layerSummary(time.Now())
	}
	var proof string
	if r.Result == "updated" && r.Reason == "" && u.hub.Slot() != nil && u.EdgeRefresh != nil && u.Self != nil {
		if binary, err := u.Self(); err == nil {
			proof = EdgeRefreshProof(u.hub.Build(), r.Started, binary)
		}
	}
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return u.recordWithProofLocked(ctx, r, proof)
}

func (u *coordinator) recordLocked(ctx context.Context, r HistoryRecord) error {
	return u.recordWithProofLocked(ctx, r, "")
}

func (u *coordinator) recordWithProofLocked(ctx context.Context, r HistoryRecord, proof string) error {
	if err := u.loadLocked(ctx); err != nil {
		return err
	}
	(*Settings)(&u.Settings).Record(r, proof)
	return u.saveLocked(ctx)
}

// RecordRolledBack puts an update that went back into the history and the bad builds, once the database is there.
func (u *coordinator) RecordRolledBack(ctx context.Context) {
	var rb update.RolledBack
	if ok, err := update.Load(update.RolledBackPath(u.Dir), &rb); err != nil || !ok {
		return
	}
	// Do not report a rollback while the build that failed to roll back is still the one serving; the old build
	// records it when it actually runs.
	if rb.ToBuild != 0 && rb.ToBuild == u.hub.Build().Number {
		return
	}
	if err := u.Record(ctx, HistoryRecord{FromVersion: rb.FromVersion, ToVersion: rb.ToVersion, ToBuild: rb.ToBuild, Started: rb.Started,
		Ended: rb.At, Result: "rolled_back", Reason: rb.Reason, Auto: rb.Auto, Source: update.Pending{Development: rb.Development}.HistorySource(), Commit: update.Pending{Development: rb.Development}.HistoryCommit(), Backup: rb.Backup}); err != nil {
		return // Keep the marker until the history and bad-build list have been saved.
	}
	l := u.hub.Lang()
	why := updateText(l, "rolled_back", i18n.Args{"to": rb.ToVersion, "from": u.hub.Version(), "reason": rb.Reason})
	u.Set("rolled_back", "", why)
	_ = os.Remove(update.RolledBackPath(u.Dir))
	u.Notify(updateText(l, "push_failed_title"), updateText(l, "push_failed_body", i18n.Args{"why": why}))
	u.hub.Logf("update: %s went back to %s: %s", rb.ToVersion, u.hub.Version(), rb.Reason)
}

// Confirm checks that the database answers. Ordinary updates wait for all previously connected Nodes,
// accepting one real reconnection per connection kind only at the deadline.
// A controlled cutover starts confirmation once the local Hub listens and waits for its own Manager to be ready.
func (u *coordinator) Confirm(ctx context.Context, p update.Pending) {
	u.Set("confirming", "", "")
	controlled := p.ControlledAttempt != ""
	deadline := time.Now().Add(u.ConfirmIn)
	childGen, childDeadline := hubedge.ChildConfirmDeadline(controlled, u.hub.Slot() != nil, u.hub.Config().AssistantStartsBuiltin, time.Now())
	childConfirmed := childDeadline.IsZero()
	var missing []string
	for ctx.Err() == nil {
		dbOK := u.hub.Store() == nil
		if !dbOK {
			var x Settings
			_, err := u.hub.Store().Setting(ctx, UpdateSettingsKey, &x)
			dbOK = err == nil
		}
		if !childConfirmed {
			var why string
			if childConfirmed, why = u.hub.ChildStep(childGen, childDeadline, dbOK); why != "" {
				if err := u.Rollback(p, why); err != nil {
					u.settleFailedRollback(ctx, p, why, err)
				}
				return
			}
		}
		var blocked []string
		var ready bool
		if controlled {
			ready = u.hub.ManagerReady(p.ToVersion)
		} else {
			missing, blocked = u.missingNodes(p.Online)
			ready = len(missing) == 0 && childConfirmed
		}
		if dbOK && ready {
			break
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			if controlled {
				u.hub.Logf("update: still waiting to confirm committed build %d (database ready: %t, built-in manager ready: %t)", p.ToBuild, dbOK, ready)
				deadline = time.Time{}
			} else if dbOK && childConfirmed && len(blocked) == 0 {
				break
			} else {
				l := u.hub.Lang()
				why := updateText(l, "reason_no_database")
				if dbOK {
					why = updateText(l, "reason_machines_missing", i18n.Args{"machines": strings.Join(blocked, updateText(l, "list_sep"))})
				}
				if err := u.Rollback(p, why); err != nil {
					u.settleFailedRollback(ctx, p, why, err)
				}
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-u.hub.ChildFailed(!childConfirmed):
		case <-time.After(2 * time.Second):
		}
	}
	if ctx.Err() != nil {
		return
	}
	if controlled {
		if missing, _ := u.missingNodes(p.Online); len(missing) > 0 {
			u.hub.Logf("update: %d previously connected Nodes still offline during controlled confirmation", len(missing))
		}
	}
	resolve, err := u.confirmControlled(p)
	if err != nil {
		_ = u.AdmitUpdate()
		u.hub.Logf("update: controlled confirmation requires local recovery: %v", err)
		return
	}
	receipt, claimed := LoadAdoption(u.Dir)
	if !claimed || !receipt.InstallComplete || receipt.ToBuild != p.ToBuild || receipt.ControlledAttempt != p.ControlledAttempt {
		err = update.ClaimConfirmation(u.Dir)
	}
	if err != nil {
		// The watchdog or Edge may have claimed the marker for rollback. Only the winner can finish.
		u.hub.Logf("update: %s -> %s: cannot claim confirmation: %v", p.FromVersion, p.ToVersion, err)
		if resolve != nil {
			u.clearControlledProgress()
			_ = u.AdmitUpdate()
		}
		return
	}
	if resolve != nil {
		if err := resolve(); err != nil {
			_ = u.AdmitUpdate()
			u.hub.Logf("update: finish controlled confirmation: %v", err)
			return
		}
		u.clearControlledProgress()
	}
	if len(missing) > 0 {
		u.hub.Logf("update: build %d accepted at the deadline with computers still offline: %s", p.ToBuild, strings.Join(missing, ", "))
	}
	u.FinishConfirmation(ctx, p)
}

// FinishConfirmation does what is left once p is confirmed; resumeFinishing takes that up after a stop or a failure.
func (u *coordinator) FinishConfirmation(ctx context.Context, p update.Pending) {
	u.finishing.Finish(ctx, u.finishDeps(), p)
}

func (u *coordinator) resumeFinishing(ctx context.Context) string {
	return u.finishing.Resume(ctx, u.finishDeps())
}

func (u *coordinator) finishDeps() FinishDeps {
	return FinishDeps{Dir: u.Dir, Build: u.hub.Build().Number, Logf: u.hub.Logf, Load: u.Load, EdgeConfirmed: u.EdgeConfirmed,
		Text:    func(name string) string { return updateText(u.hub.Lang(), name) },
		Active:  func() bool { u.Mu.Lock(); defer u.Mu.Unlock(); return u.UpdateActiveLocked() },
		Publish: u.publishConfirmed, Record: u.Record,
		Status: func(why string) { u.Set("updated", "", why) }, Done: u.finished}
}

func (u *coordinator) publishConfirmed(ctx context.Context, p update.Pending) error {
	nodeErr := u.UpdateNodes(p)
	// A co-located resident can have an old executable inode even when its
	// relay returned during confirmation. It drains on a main-process HUP.
	// This call stays one signal. If the ack is dropped, the hub slot asks again.
	if nodeErr == nil && u.NodesEnabled() {
		if err := u.hub.ReloadLocalNode(ctx, identity.HomeDir(), u.Services, &update.Manifest{Version: p.ToVersion, Build: p.ToBuild}); err != nil {
			u.hub.Logf("update: local node reload: %v", err)
		}
	}
	if p.Development != nil {
		nodeErr = errors.Join(nodeErr, PublishDevelopmentPackages(u.Dir, p))
	}
	u.Mu.Lock()
	u.Confirmed.Store(true)
	u.Mu.Unlock()
	return nodeErr
}

func (u *coordinator) finished(ctx context.Context, p update.Pending, why string, nodeErr error) {
	PruneDeployedCommits(u.hub.Config().Dir, u.Dir, u.hub.Version(), u.hub.Build().Commit, p.Target, u.hub.Logf)
	u.Set("updated", "", why)
	u.hub.Logf("update: %s -> %s confirmed", p.FromVersion, p.ToVersion)
	if p.Auto { // one the user started is watched in the app
		l := u.hub.Lang()
		u.Notify(updateText(l, "push_updated_title", i18n.Args{"version": p.ToVersion}), updateText(l, "push_updated_body"))
	}
	if p.Development != nil || u.NodesEnabled() || u.PublishedBuild() != nil {
		u.hub.NodesDue(nodeErr == nil && u.NodesEnabled())
	}
	if nodeErr == nil {
		u.RemoveDownloads(u.StagedDir(p.ToBuild))
	} // retain failed package preparation for recovery
	if u.EdgeRefresh != nil {
		go u.refreshEdgeWhenIdle(ctx, false)
	}
}

func (u *updateState) hasRefreshProof() bool {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return u.Loaded && u.Settings.EdgeRefreshProof != ""
}

// reserveEdgeRefresh takes the same exclusion as a release check. No disk,
// socket or native work runs under the updater lock.
func (u *coordinator) reserveEdgeRefresh() (Confirmation, func(), bool) {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	if u.UpdateActiveLocked() || u.Checking {
		return Confirmation{}, nil, false
	}
	u.Checking = true
	u.OpGen++
	release := func() {
		u.Mu.Lock()
		u.Checking = false
		u.Mu.Unlock()
	}
	var c Confirmation
	if u.Loaded {
		c = (*Settings)(&u.Settings).Confirmation(u.hub.Build())
	}
	return c, release, true
}

func (u *coordinator) refreshEdgeWhenIdle(ctx context.Context, resume bool) {
	var slot string
	if u.hub.Slot() != nil {
		slot = u.hub.Slot().Name
	}
	attempt := RefreshAttempt(ctx, resume, u.Dir, u.hub.ControlPath(), slot, u.hub.Build(), u.Self, u.FrontWait.Watch(u.CanHandoverIdle), u.EdgeConfirmed, u.EdgeRefresh)
	if err := WaitForRefresh(ctx, u.IdleEvery, resume, u.Load, u.reserveEdgeRefresh, attempt, u.FrontWait); err != nil && ctx.Err() == nil {
		u.hub.Logf("update: edge refresh: %v", err)
	}
}

// Rollback restores the complete transaction before recording success or
// deleting recovery material. It returns only when restoring or exec fails.
func (u *coordinator) Rollback(p update.Pending, reason string) error {
	return Rollback(u.RollbackDeps(), p, reason)
}

// settleFailedRollback finishes an update whose rollback could not start so the serving build keeps serving, the
// state settles to failed instead of staying confirming forever, and the owner is told.
func (u *coordinator) settleFailedRollback(ctx context.Context, p update.Pending, reason string, rollbackErr error) {
	if u.EdgeConfirmed != nil {
		u.EdgeConfirmed()
	}
	l := u.hub.Lang()
	msg := updateText(l, "rollback_failed", i18n.Args{
		"to":     p.ToVersion,
		"from":   p.FromVersion,
		"reason": reason,
		"error":  rollbackErr.Error(),
	})
	_ = u.Record(ctx, HistoryRecord{
		FromVersion: p.FromVersion, ToVersion: p.ToVersion, ToBuild: p.ToBuild,
		Started: p.Started, Ended: time.Now(), Result: "failed", Reason: msg,
		Auto: p.Auto, Source: p.HistorySource(), Commit: p.HistoryCommit(), Backup: p.Backup,
	})
	u.Mu.Lock()
	u.Confirmed.Store(true)
	u.setLocked("failed", "", msg)
	u.Mu.Unlock()
	u.BroadcastStatus()
	u.Notify(updateText(l, "push_failed_title"), msg)
	u.hub.Logf("update: %s -> %s rollback failed (%v); staying on %s", p.FromVersion, p.ToVersion, rollbackErr, p.ToVersion)
}

// UpdateNodes publishes the confirmed build's packages where Redeploy and standalone Managers can find them. The builds of
// version from that carry no version file go aside first, whether node updates are on or off: only the release's own
// builds may pass for the hub's version (#1825; a platform the release does not carry, #12958).
func (u *coordinator) UpdateNodes(p update.Pending) error {
	return PublishConfirmedNodes(p, identity.NodeBinaryDir(), u.hub.Version(), u.hub.Build(), u.NodesEnabled, u.hub.Logf)
}

// WhyNot is why this hub cannot update itself (begin's error); WhyNotReason is the reason alone (the view's why_not).
func (u *coordinator) WhyNot() error {
	key, args := u.WhyNotKey()
	return i18n.Err("hub-selfupdate.not_release_"+key, args)
}

func (u *coordinator) WhyNotReason(l i18n.Lang) string {
	key, args := u.WhyNotKey()
	return updateText(l, "why_"+key, args)
}

func (u *coordinator) WhyNotKey() (string, i18n.Args) {
	privateOnly := u.hub.Config().PrivateOnly
	return WhyNotKey(u.hub.Build(), u.hub.Version(), func() error { return u.hub.Source().URLErr }, privateOnly)
}

func (u *coordinator) setState(state string) { u.Set(state, "", "") }

func (u *updateState) IsConfirmed() bool { return u.Confirmed.Load() }

func (u *updateState) SetConfirmed(confirmed bool) { u.Confirmed.Store(confirmed) }

// Offered is the release the hub knows of, nil before it read one.
func (u *updateState) Offered() *update.Published { u.Mu.Lock(); defer u.Mu.Unlock(); return u.Release }

// Set changes the state the apps see and tells them.
func (u *coordinator) Set(state, progress, errText string) {
	u.Mu.Lock()
	u.setLocked(state, progress, errText)
	u.Mu.Unlock()
	u.BroadcastStatus()
}

func (u *coordinator) BroadcastStatus() {
	u.hub.Notifier.Broadcast(u.View())
}

func (u *updateState) setLocked(state, progress, errText string) {
	u.State, u.Progress = state, progress
	u.developmentProgress, u.developmentStarted = nil, time.Time{}
	if errText != "" || state != "rolled_back" {
		u.ErrText = errText
	}
}

func (u *coordinator) View() StatusView { return u.ViewIn(u.hub.Lang()) }

// ViewIn is the view with its texts for people in l.
func (u *coordinator) ViewIn(l i18n.Lang) StatusView {
	managers, nodes := u.hub.Layers()
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return u.viewLocked(l, managers, nodes)
}

func (u *coordinator) viewLocked(l i18n.Lang, managers []updatelayers.ManagerInput, nodes []updatelayers.NodeInput) StatusView {
	settings := Settings(u.Settings)
	settings.CheckIntervalMinutes = EffectiveCheckIntervalMinutes(settings.CheckIntervalMinutes)
	in := ViewInput{
		Lang: l, Version: u.hub.Version(), Build: u.hub.Build(), SelfUpdates: u.hub.SelfUpdates(), Source: u.hub.Source(),
		Settings: settings, Confirmed: u.Confirmed.Load(), State: u.State, Progress: u.Progress, Error: u.ErrText, Busy: u.Busy,
		Attempt: u.attempt != nil, Cancelling: u.attempt != nil && u.attempt.cancelling,
		LastCheck: u.LastCheck, NewestImage: u.newestImage, NodesEnabled: u.nodesEnabledLocked(), Process: u.hub.Process(time.Now()),
		DevelopmentProgress: u.developmentProgress, DevelopmentStarted: u.developmentStarted,
		BackupConfig: u.DevelopmentBackupConfigLocked, ConfigPresent: u.hub.Config().Present, ConfigDir: u.hub.Config().Dir,
		Release: u.Release, Blocked: u.blocked, Upgrade: u.UpgradeStatus, UpgradeBridge: u.upgradeBridge,
		UpgradeProblem: u.upgradeProblem, FrontWait: u.FrontWait.View(),
		Layers: func() *assistantwire.RedactedUpdateLayers {
			rl := updatelayers.Redact(u.LayersLocked(time.Now(), managers, nodes))
			return &rl
		},
		DevelopmentAvailable:  u.DevelopmentAvailable,
		DevelopmentWhy:        func() string { return u.developmentUnavailableWhy(l) },
		DevelopmentQuiesceErr: u.developmentQuiesceError,
		WhyNot:                func() string { return u.WhyNotReason(l) },
		BetaSource: func() (Source, error) {
			s, err := u.releaseSourceLocked()
			return s, err
		},
		ConfirmClientCompat: u.confirmationTokenLocked,
		Text:                func(name string, args ...i18n.Args) string { return updateText(l, name, args...) },
	}
	return BuildStatusView(in)
}

// AdmitUpdate is shared by scheduled, HTTP and final switch admission. Recovery details on disk are private. Only
// the phase and opaque IDs go into the update status.
func (u *coordinator) AdmitUpdate() error {
	status, err := InstallState(u.Dir).Inspect()
	u.Mu.Lock()
	old := u.UpgradeStatus
	blocked := err != nil || status.Phase() != installupgrade.NoAttempt()
	var changed bool
	if blocked {
		attempt := &proto.HubUpgradeAttempt{Phase: proto.HubUpgradePhaseRecoveryBlocked, ID: proto.HubUpgradeAttemptID(status.AttemptID().String())}
		candidate := proto.HubUpgradeCandidateID(status.CandidateID().String())
		inFlight := err == nil && old != nil && old.Attempt != nil && old.Attempt.ID == attempt.ID &&
			((u.Running && (status.Phase() == installupgrade.Prepared() || status.Phase() == installupgrade.Quiesced())) ||
				(old.Attempt.Phase == proto.HubUpgradePhaseConfirming && status.Phase() == installupgrade.Committed()))
		if inFlight {
			u.Mu.Unlock()
			return ErrUpdateBusy
		}
		changed = old == nil || old.Attempt == nil || old.Attempt.Phase != attempt.Phase || old.Attempt.ID != attempt.ID || old.CandidateID != candidate
		if changed {
			u.SetUpgradeStatusLocked(candidate, nil, attempt)
		}
	} else if old != nil && old.Attempt != nil && old.Attempt.Phase == proto.HubUpgradePhaseRecoveryBlocked {
		u.SetUpgradeStatusLocked("", nil, nil)
		changed = true
	}
	u.Mu.Unlock()
	if changed {
		u.BroadcastStatus()
	}
	if blocked {
		return ErrUpgradeRecovery
	}
	return nil
}

func (u *coordinator) confirmControlled(p update.Pending) (func() error, error) {
	return ConfirmControlled(u.Dir, u.hub.Build().Number, p)
}

// A development attempt owns the interruptible work from reservation through
// staging and the idle wait. The snapshot and handover retain the parent context.
type developmentAttempt struct {
	ctx        context.Context
	cancel     context.CancelFunc
	cancelling bool
}

func (u *updateState) ReserveDevelopmentLocked(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	u.attempt = &developmentAttempt{ctx: ctx, cancel: cancel}
}

func (u *updateState) finishDevelopmentLocked() {
	if u.attempt != nil {
		u.attempt.cancel()
		u.attempt = nil
	}
}

func (u *updateState) RequestCancel() error {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	if u.attempt == nil {
		return i18n.Err("hub-selfupdate.err_cannot_cancel")
	}
	u.attempt.cancelling = true
	u.attempt.cancel()
	return nil
}

// Claim the adoption boundary under the same lock as cancel. From here onward
// the installer owns recovery even while the adoption journal is being created.
func (u *updateState) claimDevelopmentAdoption() error {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	if u.attempt != nil && u.attempt.cancelling {
		return context.Canceled
	}
	u.finishDevelopmentLocked()
	u.setLocked("restarting", "", "")
	return nil
}

func (u *coordinator) recordCancelledLocked(ctx context.Context, record HistoryRecord) {
	record.Result, record.Reason, record.Ended = "cancelled", "", time.Now()
	if err := u.recordLocked(ctx, record); err != nil {
		u.setLocked("failed", "", updateText(u.hub.Lang(), "err_cancel_history"))
		return
	}
	u.setLocked("idle", "", "")
}

// SetUpgradeStatusLocked publishes a snapshot from the installer for the current candidate or recovery. The caller
// holds u.Mu and has checked that its source and operation are current. An empty snapshot clears the candidate
// while retaining the ordering cursor. It has no effect before the first report.
func (u *updateState) SetUpgradeStatusLocked(candidate proto.HubUpgradeCandidateID, checks []proto.HubUpgradeCheck, attempt *proto.HubUpgradeAttempt) {
	if u.UpgradeStatus == nil && candidate == "" && attempt == nil {
		return
	}
	var epoch proto.HubUpgradeEpoch
	revision := 1
	if previous := u.UpgradeStatus; previous != nil {
		epoch, revision = previous.Epoch, previous.Revision+1
	} else {
		epoch = proto.HubUpgradeEpoch(randomHex(16))
	}
	u.UpgradeStatus = PublicUpgradeStatus(&proto.HubUpgradeStatus{
		Epoch: epoch, Revision: revision, CandidateID: candidate, Checks: checks, Attempt: attempt,
		Risk: installupgrade.DecideHubUpgrade(checks, attempt),
	})
	if u.UpgradeStatus.Risk != proto.HubUpgradeRiskClientCompatWarning {
		u.ClientConfirmation = nil
	}
}

// unreplaced is unreplaced for this hub, nil for a release that is not newer (not installed anyway) and when the hub
// does not know where it runs from (the update fails on that itself).
func (u *coordinator) unreplaced(m *update.Manifest) error {
	if !u.hub.Build().Newer(m.Build) {
		return nil
	}
	target, err := u.Target()
	if err != nil {
		return nil
	}
	self, _ := u.Self()
	return Unreplaced(m, target, self, u.Services)
}

// proxyFor is the update client's Proxy: update.proxy for every request; one that does not read fails the request;
// none, the environment's as before.
func (u *coordinator) proxyFor(r *http.Request) (*url.URL, error) {
	return ProxyFor(u.hub.Source(), r)
}

// LogSource says at the start what hub.json's update section changes, and what in it does not read.
func (u *coordinator) LogSource() {
	LogSource(u.hub.Source(), u.hub.Logf)
}

// randomHex is n random bytes in hexadecimal.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
