package updateprogram

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/secretkey"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// switchDeps are the running hub's parts of a switch.
type switchDeps struct {
	Rollback RollbackDeps   // how to restore the programs; its directories, log and Exec serve the whole switch
	From     update.Pending // the recovery record's part about the running hub and how the update was started
	Self     func() (string, error)

	// Claim ends the time in which the user can cancel. It fails when they just did.
	Claim    func() error
	Recorded func() // the attempt is on disk: tell the clients

	PrepareControlled func(*update.Pending, installupgrade.CutoverPlan) error
	ClearProgress     func() // of a controlled switch that did not happen

	QuiesceWait  time.Duration
	PauseWriters func(context.Context) error // the hub's own
	PauseAll     func(context.Context) error // the built-in assistant too
	AskAssistant func() error                // the last question to its computers before it stops
	Resume       func()
	DetachWeb    func(*update.Pending) error

	SwitchControlled func(update.Pending) error
	Restarting       func() // the status from here on
	// Handover starts the new version next to this one and returns once this one is released. refusal is what the
	// status shows while a busy hub waits again. It is nil without an Edge.
	Handover    func(ctx context.Context, run string, build int64) (refusal, err error)
	StartWatch  func(prev, pendingPath string) error
	ConfirmIdle func() error // the last look before a restart without an Edge
}

// SwitchDeps configures NewSwitch.
type SwitchDeps = switchDeps

// SwitchTxn is one try to carry out a SwitchPlan: it records how to go back, replaces the programs and hands over.
// Until the handover this process owns the way back, and restoreLocal is the only place that takes it. After it, the
// Edge, the watchdog or the next start does, and nothing here touches a program again. It runs once; the zero
// SwitchTxn cannot run.
type SwitchTxn struct {
	deps SwitchDeps
	plan SwitchPlan

	pending  update.Pending // pending.json
	adoption update.Pending // the attempt that adopting.json belongs to, once it is there

	earlier       bool // an earlier update's recovery is not finished
	swapped       bool // programs may be replaced, and this process has to put them back
	paused        bool
	revertedTools bool
}

// NewSwitch prepares a try of plan. It does nothing before Run.
func NewSwitch(d SwitchDeps, plan SwitchPlan) *SwitchTxn { return &SwitchTxn{deps: d, plan: plan} }

// setback is why a switch stopped after its recovery record was written.
type setback struct {
	err error
	// held is the refusal of a step that may find the hub busy at the last moment, and shown what the status says about
	// it while the update waits again. Any other step leaves held nil, and its failure ends the update.
	held, shown error
}

// busy: the hub is only busy, so waiting for idle again can help.
func (s setback) busy() bool {
	_, _, asked := IdleRefusalParts(s.held)
	return asked || errors.Is(s.held, hubedge.ErrBusy)
}

// Run switches. After a nil error the update is out of this process's hands. waitAgain says that the hub became busy
// at the last moment and everything is back as it was: err is what to show, and the next try is a new SwitchTxn. After
// any other error, Retained says what is left to recovery.
func (t *SwitchTxn) Run(ctx context.Context) (waitAgain bool, err error) {
	if err := t.begin(); err != nil {
		// No program was replaced. A recovery record that was written stays, for the next start to settle.
		update.ClearDevelopmentAdoption(t.dir(), t.adoption)
		return false, err
	}
	stopped := t.carryOut(ctx)
	if stopped.err == nil {
		return false, nil
	}
	t.restoreLocal()
	if t.swapped {
		return false, stopped.err
	}
	update.ClearDevelopmentAdoption(t.dir(), t.adoption)
	if !stopped.busy() {
		return false, stopped.err
	}
	t.logf("update: hub became busy before handover to %s; waiting for idle: %v", t.pending.ToVersion, stopped.held)
	return true, stopped.shown
}

// Retained says why a failed switch leaves files to recovery: an earlier update still needs its own, or this one could
// not put the programs back.
func (t *SwitchTxn) Retained() (earlier, unrestored bool) { return t.earlier, t.swapped }

func (t *SwitchTxn) dir() string { return t.deps.Rollback.Dir }

func (t *SwitchTxn) logf(format string, args ...any) { t.deps.Rollback.logf()(format, args...) }

// begin saves the running programs and puts the recovery record on disk. It replaces nothing.
func (t *SwitchTxn) begin() error {
	p := t.plan.record(t.deps.From)
	if t.earlier = update.HasPendingRecovery(t.dir()); t.earlier {
		return ErrUpgradeRecovery
	}
	if t.plan.policy.recordsAttempt() {
		if err := t.deps.Claim(); err != nil {
			return err
		}
		if err := update.BeginDevelopmentAdoption(t.dir(), p); err != nil {
			return err
		}
		t.deps.Recorded()
		t.adoption = p
	}
	p.Programs = t.plan.programs()
	if t.plan.artifacts.programs["persona-hub"] != "" {
		p.Run = RunAs(t.deps.Self, p.Programs)
	}
	var err error
	if t.plan.policy.recordsAttempt() {
		err = update.PrepareDevelopmentAdoption(t.dir(), &p)
	} else {
		err = update.PrepareProgramRecovery(&p)
	}
	if err != nil {
		return err
	}
	switch {
	case t.plan.controlled():
		if err := t.deps.PrepareControlled(&p, t.plan.cutover); err != nil {
			return err
		}
		t.adoption = p // cleanup must carry the same attempt ID as the bound development journal
	case !t.plan.policy.recordsAttempt():
		// This pending record can restore every program. It becomes confirmable only after all replacements.
		if err := t.save(p); err != nil {
			return err
		}
	}
	t.pending = p
	return nil
}

// save makes p the durable recovery record.
func (t *SwitchTxn) save(p update.Pending) error {
	if err := update.Save(update.PendingPath(t.dir()), p); err != nil {
		return err
	}
	return secretkey.SyncDir(t.dir())
}

// carryOut goes from the recovery record to the handover and stops at the first step that fails.
func (t *SwitchTxn) carryOut(ctx context.Context) setback {
	if t.plan.pausesWriters() {
		if err := t.pause(); err != nil {
			return setback{err: err, held: err, shown: err}
		}
	}
	if err := t.replace(); err != nil {
		return setback{err: err}
	}
	return t.handOver(ctx)
}

func (t *SwitchTxn) pause() error {
	ctx, cancel := context.WithTimeout(context.Background(), t.deps.QuiesceWait)
	defer cancel()
	t.paused = true // even on a drain timeout, going back must release the admission gate
	if err := t.deps.PauseWriters(ctx); err != nil || !t.plan.legacyTools() {
		return err
	}
	if err := t.deps.AskAssistant(); err != nil {
		return err
	}
	return t.deps.PauseAll(ctx)
}

// replace puts the new programs in place and completes the recovery record.
func (t *SwitchTxn) replace() error {
	var err error
	if t.revertedTools, err = PrepareRuntimeReusedToolsForCandidateSwitch(t.plan.release(), t.deps.Rollback.ConfigDir, t.dir()); err != nil {
		return err
	}
	// The durable journal owns all preimages, including when a replacement fails partway through.
	t.swapped = true
	if err := update.InstallPrepared(t.pending.Target, t.plan.artifacts.hub); err != nil {
		return err
	}
	for _, program := range t.pending.Programs {
		name := filepath.Base(program.Target)
		if bin := t.plan.artifacts.programs[name]; bin != "" {
			if err := update.InstallPrepared(program.Target, bin); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	if t.plan.policy.replacesWeb() {
		if err := t.deps.DetachWeb(&t.pending); err != nil {
			return err
		}
	}
	t.pending.InstallComplete = true
	t.pending.ControlledReady = t.pending.ControlledAttempt != ""
	if t.pending.ControlledReady {
		return t.save(t.pending)
	}
	return update.Save(update.PendingPath(t.dir()), t.pending)
}

// handOver gives the update to the new version: through a stop of this hub for a controlled switch, through the Edge
// where there is one, and by running it in this process otherwise.
func (t *SwitchTxn) handOver(ctx context.Context) setback {
	p := t.pending
	if p.ControlledReady {
		t.logf("update: stopping writers for %s", p.ToVersion)
		return setback{err: t.deps.SwitchControlled(p)}
	}
	if t.deps.Handover != nil {
		// Blue-green (docs/operations/hub-restart.md "Blue-green switching: the hub's edge"): the edge starts the new binary next to this one and hands over
		// only once it checked itself; this process goes on serving until then, and stops when the edge releases it.
		// The edge is the watchdog too (it goes back when the new one does not confirm the update in time).
		t.deps.Restarting()
		t.logf("update: handing over to %s", p.ToVersion)
		refusal, err := t.deps.Handover(ctx, p.RunPath(), p.ToBuild)
		if err == nil {
			return setback{}
		}
		return setback{err: i18n.Err("hub-selfupdate.err_no_start", i18n.Args{"error": err.Error()}), held: err, shown: refusal}
	}
	if err := t.deps.StartWatch(p.Prev, update.PendingPath(t.dir())); err != nil {
		t.logf("update: watchdog: %v (the new version still checks itself)", err)
	}
	t.deps.Restarting()
	t.logf("update: restarting into %s", p.ToVersion)
	time.Sleep(500 * time.Millisecond) // the apps get the restarting event before the socket goes
	// No Edge: a node may have started work or gone away while the
	// watchdog was starting. Restoring removes its pending marker.
	if err := t.deps.ConfirmIdle(); err != nil {
		return setback{err: err}
	}
	return setback{err: t.deps.Rollback.Exec(p.RunPath())}
}

// restoreLocal puts everything back as it was before the switch, while this process still owns the way back. When the
// programs cannot be restored it stops there: the recovery record stays, and so does the pause, because programs of
// two versions may be on disk.
func (t *SwitchTxn) restoreLocal() {
	if t.swapped {
		if err := RestorePrograms(t.deps.Rollback, t.pending); err != nil {
			t.logf("update: restore failed, recovery retained: %v", err)
			return
		}
		t.swapped = false
	}
	RestoreRuntimeReusedToolsAfterFailedSwitch(t.revertedTools, t.deps.Rollback.ConfigDir, t.dir())
	if t.pending.ControlledAttempt != "" {
		ClearFailedControlled(t.dir(), t.deps.Rollback.Logf, t.deps.ClearProgress)
	} else {
		_ = os.Remove(update.PendingPath(t.dir()))
	}
	if t.paused {
		t.deps.Resume()
	}
}
