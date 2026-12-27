package updateprogram

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// rollbackDeps carries the explicit narrow ports used by rollback and recovery transactions.
// Pre-Hub startup leaves ConfigDir, MirrorSent, and OnInstallStateErr unset so rollback never
// depends on a half-initialized Hub or database handle.
type rollbackDeps struct {
	Dir               string
	ConfigDir         string
	Logf              func(string, ...any)
	Exec              func(path string) error
	MirrorSent        func(context.Context) error
	OnInstallStateErr func(update.Pending)
}

// RollbackDeps configures program restoration, rollback transactions, and interrupted-install recovery.
type RollbackDeps = rollbackDeps

func (d rollbackDeps) logf() func(string, ...any) {
	if d.Logf != nil {
		return d.Logf
	}
	return func(string, ...any) {}
}

// RestorePrograms restores the swapped binary set through the install journal.
// When the install journal refuses rollback with ErrInstallState, OnInstallStateErr runs if wired.
func RestorePrograms(d RollbackDeps, p update.Pending) error {
	err := InstallState(d.Dir).RollbackPrograms(p.ControlledAttempt, func() error { return update.RestoreAll(p) })
	if errors.Is(err, installupgrade.ErrInstallState) && d.OnInstallStateErr != nil {
		d.OnInstallStateErr(p)
	}
	return err
}

// Rollback restores the complete transaction before recording success or deleting recovery material.
// It returns only when restoring or exec fails.
//
// Order of effects:
//  1. Restore swapped program binaries through the install journal.
//  2. Persist the rolledback.json marker and remove pending.json.
//  3. Remove staged downloads for non-development rollbacks when no adoption journal remains.
//  4. If MirrorSent is wired (live Hub runtime with a database/pusher), mirror delivered pushes
//     for older builds before exec skips normal shutdown.
//  5. Revert Hub-owned machine-tools/ layout back to the N-1-readable legacy layout.
//  6. Exec / hand over into the restored binary.
//  7. Only if exec returns nil, clear development adoption evidence and remaining staged downloads.
func Rollback(d RollbackDeps, p update.Pending, reason string) error {
	logf := d.logf()
	logf("update: going back to %s: %s", p.FromVersion, reason)
	if err := RestorePrograms(d, p); err != nil {
		logf("update: restore %s: %v", p.Prev, err)
		return err
	}
	MarkRolledBack(d.Dir, p, reason, logf)
	// Keep development recovery evidence until the restored executable runs.
	// A successful exec never returns; the old build clears the journal at boot.
	if p.Development == nil && !update.AdoptionUnresolved(d.Dir) {
		RemoveDownloads(StagedDir(d.Dir, p.ToBuild), logf)
	}
	// The old build reads only the hub.push_sent setting, and an exec skips the stop that writes it (push_grading.go).
	// Pre-Hub startup has no database or pusher, so MirrorSent is nil there.
	if d.MirrorSent != nil {
		if err := d.MirrorSent(context.Background()); err != nil {
			logf("update: delivered pushes for %s: %v", p.FromVersion, err)
		}
	}
	if err := RevertRuntimeReusedToolsForRollback(d.ConfigDir, d.Dir); err != nil {
		logf("update: reused tools for %s: %v", p.FromVersion, err)
	}
	if d.Exec == nil {
		err := errors.New("rollback exec handler is unavailable")
		logf("update: run %s: %v", p.RunPath(), err)
		return err
	}
	if err := d.Exec(p.RunPath()); err != nil {
		logf("update: run %s: %v", p.RunPath(), err)
		return err
	}
	update.ClearDevelopmentAdoption(d.Dir, p)
	if !update.AdoptionUnresolved(d.Dir) {
		RemoveDownloads(StagedDir(d.Dir, p.ToBuild), logf)
	}
	return nil
}

// RecoverInterruptedInstall completes recovery when a crash interrupted an update before all replacements finished.
func RecoverInterruptedInstall(d RollbackDeps, build int64, p update.Pending, reason string) (bool, error) {
	logf := d.logf()
	if build == p.ToBuild {
		if err := Rollback(d, p, reason); err != nil {
			return false, err
		}
		return true, nil // exec normally does not return
	}
	if err := RestorePrograms(d, p); err != nil {
		logf("update: interrupted installation recovery retained: %v", err)
		return false, err
	}
	MarkRolledBack(d.Dir, p, reason, logf)
	update.ClearDevelopmentAdoption(d.Dir, p)
	if !update.AdoptionUnresolved(d.Dir) {
		RemoveDownloads(StagedDir(d.Dir, p.ToBuild), logf)
	}
	return false, nil
}

// FinishPreCutoverRollback restores binaries and cleans up the pending/adoption markers when the previous
// build boots after a pre-commit controlled cutover rollback.
func FinishPreCutoverRollback(d RollbackDeps, p update.Pending, reason string) error {
	if err := RestorePrograms(d, p); err != nil {
		return err
	}
	MarkRolledBack(d.Dir, p, reason, d.logf())
	update.ClearDevelopmentAdoption(d.Dir, p)
	return nil
}

// FailedControlledStart rolls back a controlled candidate that failed to start before crossing the commit fence.
func FailedControlledStart(d RollbackDeps, p update.Pending, cause error, reason string) error {
	state, err := InstallState(d.Dir).Inspect()
	if decideRecovery(recoveryFacts{event: candidateStartFailed, status: state, record: p, readable: true}).step == stepRollBack {
		return errors.Join(cause, Rollback(d, p, reason))
	}
	return errors.Join(installupgrade.ErrInstallState, cause, err)
}

// RestoreEdgeUpdate restores a failed Edge-activated update when the journal still permits pre-commit rollback. The Edge
// claims the pending marker the way the watchdog does before it touches a program, so a confirmation that retired the
// marker first keeps its update, and one that comes later finds the marker gone and yields.
func RestoreEdgeUpdate(dir string, build int64, cause error, logf func(string, ...any)) (string, bool, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	store, pending := InstallState(dir), update.PendingPath(dir)
	p, step, err := decideEdgeRestore(dir, build)
	if step != stepRollBack {
		return "", false, err
	}
	lost := false
	// The journal grants the rollback first (durably, for a controlled switch); only then may the marker move.
	err = store.RollbackPrograms(p.ControlledAttempt, func() error {
		if err := update.ClaimPending(pending); err != nil {
			lost = errors.Is(err, os.ErrNotExist)
			return fmt.Errorf("claim the pending marker: %w", err)
		}
		if err := update.RestoreAll(p); err != nil {
			return errors.Join(err, update.ReturnClaim(pending)) // the update stays under way, as it was
		}
		return nil
	})
	if lost && p.ControlledAttempt == "" {
		return "", false, nil // confirmed, or rolled back by the candidate itself
	}
	if err != nil {
		// The journal can have moved on between the read and its lock: what it says now decides.
		if p.ControlledAttempt != "" && errors.Is(err, installupgrade.ErrInstallState) {
			if _, step, now := decideEdgeRestore(dir, build); step == stepContinue || step == stepConfirm {
				return "", false, now
			}
		}
		logf("hub edge: restore %s: %v", p.Prev, err)
		return "", false, err
	}
	l := i18n.Default
	reason := i18n.T(l, "hub-selfupdate.reason_not_confirmed")
	if cause != nil {
		reason = i18n.T(l, "hub-selfupdate.reason_no_takeover", i18n.Args{"error": cause.Error()})
	}
	if err := update.Save(update.RolledBackPath(dir), update.RolledBack{FromVersion: p.FromVersion, ToVersion: p.ToVersion,
		ToBuild: p.ToBuild, Started: p.Started, At: time.Now(), Reason: reason, Auto: p.Auto, Development: p.Development, Backup: p.Backup}); err != nil {
		logf("hub edge: save rollback marker: %v", err)
		return "", false, errors.Join(err, update.ReturnClaim(pending))
	}
	if err := update.RetireClaim(pending); err != nil {
		return "", false, err
	}
	update.ClearDevelopmentAdoption(dir, p)
	return p.RunPath(), true, nil
}

// decideEdgeRestore reads the records for an update the Edge has to undo. The error is what the Edge gets when the
// step is not to go back.
func decideEdgeRestore(dir string, build int64) (update.Pending, recoveryStep, error) {
	status, inspectErr := InstallState(dir).Inspect()
	f, loadErr := readRecoveryFacts(dir, status)
	f.role, f.event, f.build = edgeRole, confirmationOverdue, build
	d := decideRecovery(f)
	switch d.step {
	case stepRollBack:
		return d.record, d.step, nil
	case stepContinue:
		return d.record, d.step, loadErr
	case stepConfirm:
		return d.record, d.step, fmt.Errorf("%w: %w", hubedge.ErrUpdateCommitted, installupgrade.ErrInstallState)
	}
	return d.record, d.step, errors.Join(installupgrade.ErrInstallState, inspectErr)
}
