package updateprogram

import (
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// recoveryRole is who asks what to do about an update that is not finished.
type recoveryRole struct{ name string }

var (
	bootRole     = recoveryRole{}           // a Hub that starts to serve
	standbyRole  = recoveryRole{"standby"}  // a candidate that starts while the previous Hub still serves
	watchdogRole = recoveryRole{"watchdog"} // the previous build's update-watch
	edgeRole     = recoveryRole{"edge"}     // the process that holds the ports
)

// recoveryEvent is what made it ask.
type recoveryEvent struct{ name string }

var (
	hubStarted           = recoveryEvent{}                         // before config and database (boot, standby)
	candidateStartFailed = recoveryEvent{"candidate start failed"} // a controlled candidate failed before serving (boot, standby)
	activationFailed     = recoveryEvent{"activation failed"}      // the candidate did not take over; it has not been stopped yet (Edge)
	confirmationOverdue  = recoveryEvent{"confirmation overdue"}   // nobody confirmed the update in time, or it was stopped (Edge, watchdog)
)

// recoveryFacts are everything the decision reads. The caller reads them; the decision does no IO.
type recoveryFacts struct {
	role     recoveryRole
	event    recoveryEvent
	status   installupgrade.InstallStatus // RecoveryBlocked when the journal cannot be read
	record   update.Pending               // pending.json
	readable bool                         // record was read
	missing  bool                         // there is no pending.json
	adoption update.Pending               // adopting.json
	adopting bool                         // adoption was read and owns an installation
	build    int64                        // the running build; for the Edge the candidate's (0: it does not know)
	// controlled: the Edge activated the candidate as a controlled switch.
	controlled bool
}

// recoveryStep is the one next step a caller may take. A step that goes back is a permission to try: the install
// journal decides again under its lock (InstallState.RollbackPrograms, ClaimRollback). The zero step is stepHold.
type recoveryStep struct{ name string }

var (
	stepHold           = recoveryStep{}                  // stop, keep every file: a person has to look
	stepContinue       = recoveryStep{"continue"}        // nothing of this update is left for the caller to do
	stepWait           = recoveryStep{"wait"}            // start as the controlled candidate; the previous Hub has not stopped writing yet
	stepActivate       = recoveryStep{"activate"}        // start as the controlled candidate; migrating still needs the proof of the stop
	stepTry            = recoveryStep{"try"}             // start as the candidate of an ordinary switch
	stepGiveUp         = recoveryStep{"give up"}         // this start is one too many: count it, then go back
	stepConfirm        = recoveryStep{"confirm"}         // committed: only confirming may go on
	stepRollBack       = recoveryStep{"roll back"}       // restore the previous programs and run them
	stepRecoverInstall = recoveryStep{"recover install"} // the installation stopped halfway: restore the previous programs
	stepFinishRollback = recoveryStep{"finish rollback"} // the previous build runs again: finish the controlled rollback
	stepRecordRollback = recoveryStep{"record rollback"} // the previous build runs again: finish the ordinary rollback
	stepCleanResidue   = recoveryStep{"clean residue"}   // remove the marker a finished rollback or an unpublished reserve left
	stepDropReserve    = recoveryStep{"drop reserve"}    // remove the adoption record of an attempt that never replaced a program
	stepSupersede      = recoveryStep{"supersede"}       // another build was deployed over this update: forget the marker
)

// recoveryDecision is the step and the record it applies to.
type recoveryDecision struct {
	step   recoveryStep
	record update.Pending
}

// decideRecovery is the only place that decides how an unfinished update goes on, for a starting Hub, a standby, the
// watchdog and the Edge. It does no IO and grants nothing by itself.
func decideRecovery(f recoveryFacts) recoveryDecision {
	switch f.event {
	case hubStarted:
		return decideStart(f)
	case candidateStartFailed:
		if phase := f.status.Phase(); MatchesAttempt(f.status, f.record) &&
			(phase == installupgrade.Prepared() || phase == installupgrade.Quiesced()) {
			return recoveryDecision{stepRollBack, f.record}
		}
	case activationFailed:
		if f.status.Phase() == installupgrade.NoAttempt() && !f.controlled ||
			!f.status.BlocksRollback() && f.status.Intent().IsCutoverBuild(f.build) {
			return recoveryDecision{stepRollBack, f.record}
		}
	case confirmationOverdue:
		return recoveryDecision{decideOverdue(f), f.record}
	}
	return recoveryDecision{step: stepHold}
}

func decideStart(f recoveryFacts) recoveryDecision {
	hold := recoveryDecision{step: stepHold}
	phase, p := f.status.Phase(), f.record
	if phase == installupgrade.Committed() {
		if c, ok := committedCandidate(f); ok && c.ToBuild == f.build {
			return recoveryDecision{stepConfirm, c}
		}
		return hold
	}
	// The confirmation claimed the update before this start: only its finishing work is left.
	if f.adopting && f.adoption.InstallComplete && f.adoption.ToBuild == f.build {
		if finishing(f) {
			return recoveryDecision{step: stepContinue}
		}
		return hold
	}
	if f.status.BlocksRollback() {
		return hold
	}
	cutover := !f.status.Intent().Cutover().Empty()
	if cutover {
		switch {
		case !f.readable || !MatchesCutoverCandidate(f.status, p):
			return hold
		case f.build == p.FromBuild:
			return recoveryDecision{stepFinishRollback, p}
		case f.build != p.ToBuild:
			return hold
		case !p.ControlledReady:
			return recoveryDecision{stepRollBack, p}
		}
	} else if f.readable {
		if residue, clean := f.status.NoAttemptResidue(p, f.build); clean {
			return recoveryDecision{stepCleanResidue, p}
		} else if residue {
			return hold
		}
	}
	if phase != installupgrade.NoAttempt() || p.ControlledAttempt != "" {
		if !f.readable || !MatchesAttempt(f.status, p) || p.ToBuild != f.build {
			return hold
		}
		if phase == installupgrade.RollingBack() {
			return recoveryDecision{stepRollBack, p}
		}
	}
	if f.missing {
		return decideInterruptedAdoption(f)
	}
	if !f.readable {
		return recoveryDecision{step: stepContinue}
	}
	if p.Development == nil && p.ControlledAttempt == "" && interrupted(p, f.build) {
		return recoveryDecision{stepRecoverInstall, p}
	}
	switch {
	case p.ToBuild != f.build && f.build == p.FromBuild:
		return recoveryDecision{stepRecordRollback, p}
	case p.ToBuild != f.build:
		return recoveryDecision{stepSupersede, p}
	case p.Starts >= MaxStarts:
		return recoveryDecision{stepGiveUp, p}
	case !cutover:
		return recoveryDecision{stepTry, p}
	case f.role == standbyRole && phase == installupgrade.Prepared():
		return recoveryDecision{stepWait, p}
	}
	return recoveryDecision{stepActivate, p}
}

// decideInterruptedAdoption handles a start with an adoption journal but no pending marker. The journal is durable
// before the first replacement, so a crash before pending.json must restore the whole transaction too.
func decideInterruptedAdoption(f recoveryFacts) recoveryDecision {
	a := f.adoption
	switch {
	case !f.adopting || !interrupted(a, f.build):
		return recoveryDecision{step: stepContinue}
	case a.ControlledAttempt != "" && f.build == a.FromBuild:
		// An unpublished intent or a completed pre-commit rollback left only its adoption record.
		return recoveryDecision{stepDropReserve, a}
	}
	return recoveryDecision{stepRecoverInstall, a}
}

// interrupted: every preimage was saved, not every program was replaced, and one of the two builds runs.
func interrupted(p update.Pending, build int64) bool {
	return p.RecoveryReady && !p.InstallComplete && (build == p.FromBuild || build == p.ToBuild)
}

func decideOverdue(f recoveryFacts) recoveryStep {
	phase, p := f.status.Phase(), f.record
	if !f.readable || f.build != 0 && p.ToBuild != f.build {
		switch {
		// Confirming retires the marker before it resolves the attempt. The serving build still owns the commit.
		case f.missing && f.build != 0 && phase == installupgrade.Committed() && f.status.Intent().IsCutoverBuild(f.build):
			return stepConfirm
		case phase != installupgrade.NoAttempt():
			return stepHold
		}
		return stepContinue
	}
	if p.ControlledAttempt == "" {
		if phase == installupgrade.NoAttempt() {
			return stepRollBack
		}
		return stepHold
	}
	id, _ := installupgrade.ParseAttemptID(p.ControlledAttempt)
	switch {
	case f.role == edgeRole && f.status.Resolved(id):
		return stepContinue // confirmed or gone back meanwhile; either way it is over for the Edge
	case !MatchesAttempt(f.status, p):
		return stepHold
	case phase == installupgrade.Committed():
		return stepConfirm
	case f.status.BlocksRollback():
		return stepHold
	}
	return stepRollBack
}

// committedCandidate is the record of the candidate that a committed switch belongs to: still pending, or claimed by
// its confirmation.
func committedCandidate(f recoveryFacts) (update.Pending, bool) {
	if f.readable && MatchesCutoverCandidate(f.status, f.record) {
		return f.record, true
	}
	return f.adoption, f.adopting && f.adoption.InstallComplete && MatchesCutoverCandidate(f.status, f.adoption)
}

// finishing reports whether the adoption record is that of a confirmed update: nothing may go back any more, only the
// work after the confirmation is left. While the attempt of a committed switch is not resolved, the same record still
// waits for its confirmation (committedCandidate).
func finishing(f recoveryFacts) bool {
	if !f.adopting || !f.adoption.InstallComplete {
		return false
	}
	if f.adoption.ControlledAttempt == "" {
		return f.status.Phase() == installupgrade.NoAttempt()
	}
	id, _ := installupgrade.ParseAttemptID(f.adoption.ControlledAttempt)
	return f.status.Resolved(id)
}

// readRecoveryFacts reads the two records beside an already inspected journal.
func readRecoveryFacts(dir string, status installupgrade.InstallStatus) (recoveryFacts, error) {
	f := recoveryFacts{status: status}
	ok, err := update.Load(update.PendingPath(dir), &f.record)
	f.readable, f.missing = err == nil && ok, err == nil && !ok
	f.adoption, f.adopting = LoadAdoption(dir)
	return f, err
}

// WatchdogMayRollBack is the decision for a watchdog whose deadline passed, given the attempt its record names. The
// watchdog still has to claim the attempt in the journal and the marker before it restores anything.
func WatchdogMayRollBack(status installupgrade.InstallStatus, attempt string) bool {
	return decideRecovery(recoveryFacts{role: watchdogRole, event: confirmationOverdue, status: status, readable: true,
		record: update.Pending{ControlledAttempt: attempt}}).step == stepRollBack
}
