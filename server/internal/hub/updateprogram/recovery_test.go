package updateprogram

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// journalAt is the status of a controlled cutover to build 2 in the given phase, read back from a real journal.
func journalAt(t *testing.T, plan installupgrade.CutoverPlan, phase string) (installupgrade.InstallStatus, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "home")
	writeScene(t, root, plan, recoveryScene{phase, true, "pending", "matching", "ready", "none"})
	status, err := InstallState(filepath.Join(root, "update")).Inspect()
	if err != nil {
		t.Fatal(err)
	}
	var p update.Pending
	if ok, err := update.Load(update.PendingPath(filepath.Join(root, "update")), &p); err != nil || !ok {
		t.Fatalf("scene record: %t %v", ok, err)
	}
	return status, p.ControlledAttempt
}

// TestDecideRecovery is the decision in one table: who asks, about which journal, and what may come next.
func TestDecideRecovery(t *testing.T) {
	t.Parallel()
	plan := seedCutoverPlan(t)
	for _, tc := range []struct {
		name     string
		phase    string // "" is an ordinary update without a journal
		role     recoveryRole
		event    recoveryEvent
		build    int64
		starts   int
		unready  bool
		conflict bool // the record names another attempt
		missing  bool
		want     recoveryStep
	}{
		{name: "standby waits for the old Hub to stop", phase: "prepared", role: standbyRole, build: 2, want: stepWait},
		{name: "standby after the old Hub stopped", phase: "quiesced", role: standbyRole, build: 2, want: stepActivate},
		{name: "cold start of the candidate", phase: "quiesced", role: bootRole, build: 2, want: stepActivate},
		{name: "standby of a half installed candidate", phase: "prepared", role: standbyRole, build: 2, unready: true, want: stepRollBack},
		{name: "standby after a rollback was claimed", phase: "rolling_back", role: standbyRole, build: 2, want: stepRollBack},
		{name: "previous build before the commit", phase: "quiesced", role: bootRole, build: 1, want: stepFinishRollback},
		{name: "unrelated build before the commit", phase: "prepared", role: bootRole, build: 9, want: stepHold},
		{name: "ordinary candidate", role: bootRole, build: 2, want: stepTry},
		{name: "ordinary standby", role: standbyRole, build: 2, want: stepTry},
		{name: "ordinary candidate restarts for the last time", role: bootRole, build: 2, starts: MaxStarts - 1, want: stepTry},
		{name: "ordinary candidate keeps crashing", role: bootRole, build: 2, starts: MaxStarts, want: stepGiveUp},
		{name: "ordinary previous build", role: bootRole, build: 1, want: stepRecordRollback},
		{name: "deployed over an ordinary update", role: bootRole, build: 9, want: stepSupersede},

		{name: "restart in may_commit, candidate", phase: "may_commit", role: bootRole, build: 2, want: stepHold},
		{name: "restart in may_commit, previous", phase: "may_commit", role: bootRole, build: 1, want: stepHold},
		{name: "restart in may_commit, standby", phase: "may_commit", role: standbyRole, build: 2, want: stepHold},
		{name: "restart after an unknown commit", phase: "commit_unknown", role: bootRole, build: 2, want: stepHold},
		{name: "committed candidate restarts", phase: "committed", role: bootRole, build: 2, want: stepConfirm},
		{name: "committed candidate restarts often", phase: "committed", role: bootRole, build: 2, starts: 9, want: stepConfirm},
		{name: "previous build after the commit", phase: "committed", role: bootRole, build: 1, want: stepHold},
		{name: "committed, the record names another attempt", phase: "committed", role: bootRole, build: 2, conflict: true, want: stepHold},
		{name: "previous build after a finished rollback", phase: "resolved_rollback", role: bootRole, build: 1, want: stepCleanResidue},
		{name: "candidate after a finished rollback", phase: "resolved_rollback", role: bootRole, build: 2, want: stepHold},
		{name: "previous build after a confirmation", phase: "resolved_commit", role: bootRole, build: 1, want: stepHold},
		{name: "rolled back, the record names another attempt", phase: "resolved_rollback", role: bootRole, build: 1, conflict: true, want: stepHold},

		{name: "candidate failed before the commit", phase: "quiesced", role: bootRole, event: candidateStartFailed, build: 2, want: stepRollBack},
		{name: "candidate failed in may_commit", phase: "may_commit", role: bootRole, event: candidateStartFailed, build: 2, want: stepHold},
		{name: "candidate failed after a claim", phase: "rolling_back", role: bootRole, event: candidateStartFailed, build: 2, want: stepHold},

		{name: "Edge: ordinary activation failed", role: edgeRole, event: activationFailed, build: 2, want: stepRollBack},
		{name: "Edge: controlled activation failed", phase: "quiesced", role: edgeRole, event: activationFailed, build: 2, want: stepRollBack},
		{name: "Edge: activation failed in may_commit", phase: "may_commit", role: edgeRole, event: activationFailed, build: 2, want: stepHold},
		{name: "Edge: activation failed for another build", phase: "quiesced", role: edgeRole, event: activationFailed, build: 9, want: stepHold},

		{name: "Edge: ordinary unconfirmed", role: edgeRole, event: confirmationOverdue, build: 2, want: stepRollBack},
		{name: "Edge: ordinary confirmed meanwhile", role: edgeRole, event: confirmationOverdue, build: 2, missing: true, want: stepContinue},
		{name: "Edge: controlled unconfirmed", phase: "quiesced", role: edgeRole, event: confirmationOverdue, build: 2, want: stepRollBack},
		{name: "Edge: may_commit", phase: "may_commit", role: edgeRole, event: confirmationOverdue, build: 2, want: stepHold},
		{name: "Edge: committed", phase: "committed", role: edgeRole, event: confirmationOverdue, build: 2, want: stepConfirm},
		{name: "Edge: committed, marker retired", phase: "committed", role: edgeRole, event: confirmationOverdue, build: 2, missing: true, want: stepConfirm},
		{name: "Edge: outcome unknown", phase: "commit_unknown", role: edgeRole, event: confirmationOverdue, build: 2, want: stepHold},
		{name: "Edge: already over", phase: "resolved_commit", role: edgeRole, event: confirmationOverdue, build: 2, want: stepContinue},
		{name: "Edge: another attempt", phase: "quiesced", role: edgeRole, event: confirmationOverdue, build: 2, conflict: true, want: stepHold},

		{name: "watchdog: ordinary", role: watchdogRole, event: confirmationOverdue, want: stepRollBack},
		{name: "watchdog: prepared", phase: "prepared", role: watchdogRole, event: confirmationOverdue, want: stepRollBack},
		{name: "watchdog: may_commit", phase: "may_commit", role: watchdogRole, event: confirmationOverdue, want: stepHold},
		{name: "watchdog: committed", phase: "committed", role: watchdogRole, event: confirmationOverdue, want: stepConfirm},
		{name: "watchdog: outcome unknown", phase: "commit_unknown", role: watchdogRole, event: confirmationOverdue, want: stepHold},
		{name: "watchdog: already over", phase: "resolved_rollback", role: watchdogRole, event: confirmationOverdue, want: stepHold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := recoveryFacts{role: tc.role, event: tc.event, build: tc.build, readable: !tc.missing, missing: tc.missing}
			if !tc.missing {
				f.record = update.Pending{FromBuild: 1, ToBuild: 2, RecoveryReady: true, InstallComplete: true, Starts: tc.starts}
			}
			if tc.phase != "" {
				var attempt string
				f.status, attempt = journalAt(t, plan, tc.phase)
				f.controlled = true
				if !tc.missing {
					f.record.ControlledAttempt, f.record.ControlledReady = attempt, !tc.unready
				}
				if tc.conflict {
					f.record.ControlledAttempt = otherAttempt
				}
			}
			if got := decideRecovery(f).step; got != tc.want {
				t.Fatalf("step %q, want %q", got.name, tc.want.name)
			}
		})
	}
}

// ordinaryUpdate lays out an installed ordinary update that nobody confirmed yet.
func ordinaryUpdate(t *testing.T) (dir string, p update.Pending) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "home")
	writeScene(t, root, installupgrade.CutoverPlan{}, recoveryScene{"absent", false, "pending", "ordinary", "installed", "none"})
	dir = filepath.Join(root, "update")
	if ok, err := update.Load(update.PendingPath(dir), &p); err != nil || !ok {
		t.Fatalf("record: %t %v", ok, err)
	}
	return dir, p
}

func requireFiles(t *testing.T, dir string, p update.Pending, program string, pending, claimed, rolledBack bool) {
	t.Helper()
	if got, err := os.ReadFile(p.Target); err != nil || string(got) != program {
		t.Errorf("program = %q (%v), want %q", got, err, program)
	}
	for path, want := range map[string]bool{update.PendingPath(dir): pending, update.PendingPath(dir) + ".watch": claimed,
		update.RolledBackPath(dir): rolledBack} {
		if _, err := os.Lstat(path); (err == nil) != want {
			t.Errorf("%s exists = %t, want %t", filepath.Base(path), err == nil, want)
		}
	}
}

// A confirmation claims the marker while the Edge's timer fires. Exactly one of them gets the update: either the
// candidate stays and nothing says it went back, or the previous program is back and the confirmation found no marker.
func TestEdgeRestoreAndConfirmationHaveOneWinner(t *testing.T) {
	t.Parallel()
	confirmed, restored := 0, 0
	for range 100 {
		dir, p := ordinaryUpdate(t)
		var confirmErr, restoreErr error
		var ok bool
		var wg sync.WaitGroup
		wg.Go(func() { confirmErr = update.ClaimConfirmation(dir) })
		wg.Go(func() { _, ok, restoreErr = RestoreEdgeUpdate(dir, 2, nil, nil) })
		wg.Wait()
		if restoreErr != nil || ok == (confirmErr == nil) || ok && !errors.Is(confirmErr, os.ErrNotExist) {
			t.Fatalf("restored %t (%v), confirmation %v", ok, restoreErr, confirmErr)
		}
		if ok {
			restored++
			if update.AdoptionUnresolved(dir) {
				t.Fatal("the Edge restored an update with a finishing record")
			}
			requireFiles(t, dir, p, "previous", false, false, true)
		} else {
			confirmed++
			if !update.OwnsAdoption(dir, p) {
				t.Fatal("confirmation lost its finishing record")
			}
			requireFiles(t, dir, p, "candidate", false, false, false)
		}
		if t.Failed() {
			return
		}
	}
	t.Logf("confirmed %d, restored %d", confirmed, restored)
}

// An Edge that cannot claim the marker leaves the programs alone. A directory in the claim's place stops the rename
// for every user, root included.
func TestEdgeRestoreWithoutAClaimTouchesNoProgram(t *testing.T) {
	t.Parallel()
	dir, p := ordinaryUpdate(t)
	blocked := update.PendingPath(dir) + ".watch"
	if err := os.MkdirAll(filepath.Join(blocked, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if path, ok, err := RestoreEdgeUpdate(dir, 2, nil, nil); ok || err == nil || path != "" {
		t.Fatalf("restore = %q %t %v", path, ok, err)
	}
	requireFiles(t, dir, p, "candidate", true, true, false)
}

// A restore that fails gives the marker back, so the next start or the next Edge still finds the update.
func TestEdgeRestoreFailureReturnsTheClaim(t *testing.T) {
	t.Parallel()
	dir, p := ordinaryUpdate(t)
	if err := os.Remove(p.Prev); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := RestoreEdgeUpdate(dir, 2, nil, nil); ok || err == nil {
		t.Fatalf("restore = %t %v", ok, err)
	}
	requireFiles(t, dir, p, "candidate", true, false, false)
}

// The Edge died between its claim and the restore, or after it. The next Hub, of either build and also one that
// predates the Edge's claim (it knows the watchdog's), finds the update as it was.
func TestStartAfterAnEdgeDiedHoldingTheClaim(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]func(*Boot) (bool, error){"this build": (*Boot).Recover, "older build": legacyRecover} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, p := ordinaryUpdate(t)
			if err := update.ClaimPending(update.PendingPath(dir)); err != nil {
				t.Fatal(err)
			}
			if updating, err := start(NewBoot(BootOptions{Dir: dir, Build: 2})); !updating || err != nil {
				t.Fatalf("candidate start = %t %v", updating, err)
			}
			requireFiles(t, dir, p, "candidate", true, false, false)
			if err := update.ClaimPending(update.PendingPath(dir)); err != nil {
				t.Fatal(err)
			}
			if updating, err := start(NewBoot(BootOptions{Dir: dir, Build: 1})); updating || err != nil {
				t.Fatalf("previous start = %t %v", updating, err)
			}
			requireFiles(t, dir, p, "previous", false, false, true)
		})
	}
}

// A supervisor claims the marker between this start reading it and counting the start. MustConfirm runs exactly there.
func TestStartCountDoesNotRecreateAClaimedMarker(t *testing.T) {
	t.Parallel()
	for name, starts := range map[string]int{"counted start": 0, "last start": MaxStarts} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, p := ordinaryUpdate(t)
			pending := update.PendingPath(dir)
			p.Starts = starts
			if err := update.Save(pending, p); err != nil {
				t.Fatal(err)
			}
			boot := NewBoot(BootOptions{Dir: dir, Build: 2,
				Exec: func(string) error { t.Error("went back beside the claimant"); return nil },
				MustConfirm: func() {
					if err := update.ClaimPending(pending); err != nil {
						t.Error(err)
					}
				}})
			if updating, err := boot.Recover(); !updating || err != nil {
				t.Fatalf("Recover() = %t %v", updating, err)
			}
			requireFiles(t, dir, p, "candidate", false, true, false)
			var claimed update.Pending
			if ok, err := update.Load(pending+".watch", &claimed); !ok || err != nil || claimed.Starts != starts {
				t.Fatalf("claim changed: %+v %v", claimed, err)
			}
		})
	}
}

// The journal refuses before the marker moves: a fenced update keeps pending.json for its confirmation or a person.
func TestEdgeRestoreNeverClaimsAFencedUpdate(t *testing.T) {
	t.Parallel()
	plan := seedCutoverPlan(t)
	for _, phase := range []string{"may_commit", "committed", "commit_unknown"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "home")
			writeScene(t, root, plan, recoveryScene{phase, true, "pending", "matching", "ready", "none"})
			before, _ := json.Marshal(readTree(t, root))
			_, ok, err := RestoreEdgeUpdate(filepath.Join(root, "update"), 2, nil, nil)
			if ok || !errors.Is(err, installupgrade.ErrInstallState) || errors.Is(err, hubedge.ErrUpdateCommitted) != (phase == "committed") {
				t.Fatalf("restore = %t %v", ok, err)
			}
			if after, _ := json.Marshal(readTree(t, root)); string(after) != string(before) {
				t.Fatalf("files changed:\n%s\n%s", before, after)
			}
		})
	}
}

// A controlled rollback by the Edge that dies after claiming the marker resumes at the next start of the candidate.
func TestEdgeControlledClaimResumesAtTheNextStart(t *testing.T) {
	t.Parallel()
	root, dir, store, p, id := seedControlledFixture(t, 2, true)
	p.ControlledReady = true
	if err := update.Save(update.PendingPath(dir), p); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimRollback(id); err != nil {
		t.Fatal(err)
	}
	if err := update.ClaimPending(update.PendingPath(dir)); err != nil {
		t.Fatal(err)
	}
	// The next Edge asks for admission before any Hub runs that could put the claim back.
	if _, err := AdmitEdgeStart(dir, p.RunPath(), 0); err != nil {
		t.Fatalf("the restarted Edge cannot start the program that finishes the rollback: %v", err)
	}
	ran := ""
	updating, err := NewBoot(BootOptions{Dir: dir, Build: 2, Standby: true, Exec: func(path string) error { ran = path; return nil }}).Recover()
	if !updating || err != nil || !strings.HasPrefix(ran, root) {
		t.Fatalf("Recover() = %t %v, ran %q", updating, err, ran)
	}
	requireFiles(t, dir, p, "previous-binary", false, false, true)
	if status, err := store.Inspect(); err != nil || !status.RetiredPreCommitRollback(id) {
		t.Fatalf("no rollback receipt: %v", err)
	}
}

// Only the pending build can restore its prior binaries and record rollback.
func TestRestoreUpdate(t *testing.T) {
	dir := t.TempDir()
	target := dir + "/personad"
	os.WriteFile(target, []byte("new"), 0o755)
	os.WriteFile(target+".prev", []byte("old"), 0o755)
	pending := update.Pending{FromVersion: "v1", FromBuild: 1, ToVersion: "v2", ToBuild: 2, Target: target, Prev: target + ".prev", Auto: true}
	if err := update.Save(update.PendingPath(dir), pending); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := RestoreEdgeUpdate(dir, 3, nil, nil); ok || err != nil {
		t.Fatal("restored for another build")
	}
	bin, ok, err := RestoreEdgeUpdate(dir, 2, errors.New("cannot migrate"), nil)
	if err != nil || !ok || bin != target {
		t.Fatalf("restore = %q %v", bin, ok)
	}
	if b, _ := os.ReadFile(target); string(b) != "old" {
		t.Fatal("the old binary is not back")
	}
	var rb update.RolledBack
	if ok, _ := update.Load(update.RolledBackPath(dir), &rb); !ok || rb.ToBuild != 2 || !strings.Contains(rb.Reason, "cannot migrate") || !rb.Auto {
		t.Fatalf("rollback marker %+v", rb)
	}
	if _, err := os.Stat(update.PendingPath(dir)); !os.IsNotExist(err) {
		t.Fatal("the pending marker stayed")
	}
	if _, ok, err := RestoreEdgeUpdate(dir, 2, nil, nil); ok || err != nil {
		t.Fatal("restored twice")
	}
}

// Restore the executable the previous slot actually ran.
func TestRestoreUpdateRunsTheHubsProgram(t *testing.T) {
	dir := t.TempDir()
	target, hubBin := filepath.Join(dir, "personad"), filepath.Join(dir, "persona-hub")
	for path, old := range map[string]string{target: "old personad", hubBin: "old persona-hub"} {
		os.WriteFile(path, []byte("new"), 0o755)
		os.WriteFile(path+".prev", []byte(old), 0o755)
	}
	pending := update.Pending{FromBuild: 1, ToBuild: 2, Target: target, Prev: target + ".prev", Run: hubBin,
		Programs: []update.Swapped{{Target: hubBin, Prev: hubBin + ".prev"}}}
	if err := update.Save(update.PendingPath(dir), pending); err != nil {
		t.Fatal(err)
	}
	bin, ok, err := RestoreEdgeUpdate(dir, 2, nil, nil)
	if err != nil || !ok || bin != hubBin {
		t.Fatalf("restore = %q %v, want %q", bin, ok, hubBin)
	}
	for path, want := range map[string]string{target: "old personad", hubBin: "old persona-hub"} {
		if b, _ := os.ReadFile(path); string(b) != want {
			t.Fatalf("%s is %q after going back", filepath.Base(path), b)
		}
	}
}
