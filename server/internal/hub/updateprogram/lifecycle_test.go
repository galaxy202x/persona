package updateprogram

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func seedCutoverPlan(t *testing.T) installupgrade.CutoverPlan {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "update")
	store := InstallState(dir)
	prev := filepath.Join(root, "personad.prev")
	intent, err := installupgrade.NewSwitchIntent(
		installupgrade.NewCandidateID(),
		filepath.Join(root, "backup"),
		[]string{"hub"},
		[]string{prev},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Begin(intent.WithCutover(installupgrade.CutoverPlan{}, 2)); err != nil {
		t.Fatal(err)
	}
	attemptPath := filepath.Join(filepath.Dir(store.DiagnosticPath()), "attempt.json")
	raw, err := os.ReadFile(attemptPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["cutover"] = []map[string]any{{
		"part":            "hub",
		"identity":        "hub-db-1",
		"from_generation": 1,
		"to_generation":   2,
	}}
	patched, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(attemptPath, patched, 0o600); err != nil {
		t.Fatal(err)
	}
	status, err := store.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	plan := status.Intent().Cutover()
	if plan.Empty() {
		t.Fatal("failed to build non-empty CutoverPlan fixture")
	}
	return plan
}

func seedControlledFixture(t *testing.T, toBuild int64, withCutover bool) (root, dir string, store installupgrade.InstallState, p update.Pending, id installupgrade.AttemptID) {
	t.Helper()
	root = t.TempDir()
	dir = filepath.Join(root, "update")
	target := filepath.Join(root, "personad")
	prev := target + ".prev"
	if err := os.WriteFile(target, []byte("candidate-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prev, []byte("previous-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	store = InstallState(dir)
	p = update.Pending{
		FromVersion:   "v1.0.0",
		ToVersion:     "v2.0.0",
		FromBuild:     1,
		ToBuild:       toBuild,
		Target:        target,
		Prev:          prev,
		RecoveryReady: true,
		Started:       time.Date(2026, 12, 26, 6, 0, 0, 0, time.UTC),
	}
	var plan installupgrade.CutoverPlan
	if withCutover {
		plan = seedCutoverPlan(t)
	}
	intent, err := installupgrade.NewSwitchIntent(
		installupgrade.NewCandidateID(),
		filepath.Join(root, "backup"),
		[]string{"hub"},
		[]string{prev},
	)
	if err != nil {
		t.Fatal(err)
	}
	id, err = store.BeginCutover(intent.WithCutover(plan, toBuild), func(id installupgrade.AttemptID) error {
		p.ControlledAttempt = id.String()
		return update.Save(update.PendingPath(dir), p)
	})
	if err != nil {
		t.Fatal(err)
	}
	return root, dir, store, p, id
}

func TestBootPreHubRecoveryAndFailedControlledStart(t *testing.T) {
	t.Parallel()

	t.Run("ordinary start exceeding MaxStarts rolls back without Hub or MirrorSent", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		dir := filepath.Join(root, "update")
		target := filepath.Join(root, "personad")
		prev := target + ".prev"
		if err := os.WriteFile(target, []byte("new-build"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(prev, []byte("old-build"), 0o700); err != nil {
			t.Fatal(err)
		}
		p := update.Pending{
			FromVersion:     "v1.0.0",
			ToVersion:       "v2.0.0",
			FromBuild:       1,
			ToBuild:         2,
			Target:          target,
			Prev:            prev,
			RecoveryReady:   true,
			InstallComplete: true,
			Starts:          MaxStarts,
		}
		if err := update.Save(update.PendingPath(dir), p); err != nil {
			t.Fatal(err)
		}
		var execPaths []string
		mustConfirmCalled := false
		boot := NewBoot(BootOptions{
			Dir:         dir,
			Build:       2,
			Exec:        func(path string) error { execPaths = append(execPaths, path); return nil },
			MustConfirm: func() { mustConfirmCalled = true },
		})
		updating, err := boot.Recover()
		if err != nil || !updating {
			t.Fatalf("Recover() = (%v, %v), want (true, nil)", updating, err)
		}
		if !mustConfirmCalled {
			t.Fatal("MustConfirm was not signaled")
		}
		if boot.ControlledBoot() != nil {
			t.Fatalf("ControlledBoot() = %+v, want nil", boot.ControlledBoot())
		}
		if !slices.Equal(execPaths, []string{target}) {
			t.Fatalf("exec paths = %v, want [%s]", execPaths, target)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "old-build" {
			t.Fatalf("restored binary = %q (%v), want old-build", got, err)
		}
		if _, err := os.Stat(update.RolledBackPath(dir)); err != nil {
			t.Fatalf("rolledback.json missing after boot rollback: %v", err)
		}
		if _, err := os.Stat(update.PendingPath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("pending.json not removed after boot rollback: %v", err)
		}
	})

	t.Run("controlled candidate start failure rolls back before commit fence", func(t *testing.T) {
		t.Parallel()
		_, dir, store, p, id := seedControlledFixture(t, 2, true)
		if err := store.MarkQuiesced(id); err != nil {
			t.Fatal(err)
		}
		p.ControlledReady = true
		if err := update.Save(update.PendingPath(dir), p); err != nil {
			t.Fatal(err)
		}
		var execPaths []string
		boot := NewBoot(BootOptions{
			Dir:   dir,
			Build: 2,
			Exec:  func(path string) error { execPaths = append(execPaths, path); return nil },
		})
		updating, err := boot.Recover()
		if err != nil || !updating {
			t.Fatalf("Recover() = (%v, %v), want (true, nil)", updating, err)
		}
		controlled := boot.ControlledBoot()
		if controlled == nil || controlled.ControlledAttempt != p.ControlledAttempt {
			t.Fatalf("ControlledBoot() = %+v, want attempt %q", controlled, p.ControlledAttempt)
		}

		cause := errors.New("config load failed")
		err = boot.FailedControlledStart(*controlled, cause)
		if !errors.Is(err, cause) {
			t.Fatalf("FailedControlledStart err = %v, want cause %v", err, cause)
		}
		if !slices.Equal(execPaths, []string{p.Target}) {
			t.Fatalf("exec paths = %v, want [%s]", execPaths, p.Target)
		}
		if got, err := os.ReadFile(p.Target); err != nil || string(got) != "previous-binary" {
			t.Fatalf("restored target = %q (%v), want previous-binary", got, err)
		}
		status, err := store.Inspect()
		if err != nil || status.Phase() != installupgrade.NoAttempt() || !status.RetiredPreCommitRollback(id) {
			t.Fatalf("install state after failed controlled start: phase=%s retired=%v err=%v", status.Phase(), status.RetiredPreCommitRollback(id), err)
		}
	})

	t.Run("failed controlled start after commit fence refuses rollback", func(t *testing.T) {
		t.Parallel()
		_, dir, store, p, id := seedControlledFixture(t, 2, false)
		if err := store.MarkMayCommit(id); err != nil {
			t.Fatal(err)
		}
		execCalled := false
		boot := NewBoot(BootOptions{
			Dir:   dir,
			Build: 2,
			Exec:  func(string) error { execCalled = true; return nil },
		})
		cause := errors.New("late startup error")
		err := boot.FailedControlledStart(p, cause)
		if !errors.Is(err, installupgrade.ErrInstallState) || !errors.Is(err, cause) {
			t.Fatalf("FailedControlledStart err = %v, want ErrInstallState + cause", err)
		}
		if execCalled {
			t.Fatal("exec ran after crossing the commit fence")
		}
		if got, err := os.ReadFile(p.Target); err != nil || string(got) != "candidate-binary" {
			t.Fatalf("target modified after commit fence: %q (%v)", got, err)
		}
	})
}

func TestBootPreCutoverRollbackOnPreviousBuild(t *testing.T) {
	t.Parallel()
	_, dir, store, p, id := seedControlledFixture(t, 2, true)
	p.Development = &update.DevelopmentCandidate{Commit: strings.Repeat("b", 40)}
	if err := update.Save(update.PendingPath(dir), p); err != nil {
		t.Fatal(err)
	}
	if err := update.BeginDevelopmentAdoption(dir, p); err != nil {
		t.Fatal(err)
	}

	execCalled := false
	boot := NewBoot(BootOptions{
		Dir:   dir,
		Build: p.FromBuild,
		Exec:  func(string) error { execCalled = true; return nil },
	})
	updating, err := boot.Recover()
	if err != nil || updating {
		t.Fatalf("Recover() = (%v, %v), want (false, nil)", updating, err)
	}
	if execCalled {
		t.Fatal("previous build should not exec during FinishPreCutoverRollback")
	}
	if got, err := os.ReadFile(p.Target); err != nil || string(got) != "previous-binary" {
		t.Fatalf("target = %q (%v), want previous-binary", got, err)
	}
	if _, err := os.Stat(update.RolledBackPath(dir)); err != nil {
		t.Fatalf("rolledback.json missing: %v", err)
	}
	if _, err := os.Stat(update.PendingPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending.json retained: %v", err)
	}
	if update.AdoptionUnresolved(dir) {
		t.Fatal("development adoption journal was not cleared")
	}
	status, err := store.Inspect()
	if err != nil || status.Phase() != installupgrade.NoAttempt() || !status.RetiredPreCommitRollback(id) {
		t.Fatalf("status after pre-cutover rollback: phase=%s retired=%v err=%v", status.Phase(), status.RetiredPreCommitRollback(id), err)
	}
}

func TestRollbackTransactionOrderAndEvidenceRetention(t *testing.T) {
	t.Parallel()

	t.Run("exact step order with MirrorSent and reused-tool revert before exec", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("reused tools use symlinks")
		}
		t.Parallel()
		home := t.TempDir()
		dir := filepath.Join(home, "update")
		target := filepath.Join(home, "personad")
		prev := target + ".prev"
		if err := os.WriteFile(target, []byte("candidate"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(prev, []byte("previous"), 0o700); err != nil {
			t.Fatal(err)
		}
		_, legacyBin, _ := seedRuntimeReusedTool(t, home, true)
		reg := extension.NewRegistry(filepath.Join(home, "extensions"), nil, nil, 0)

		p := update.Pending{
			FromVersion: "v1.0.0",
			ToVersion:   "v2.0.0",
			FromBuild:   1,
			ToBuild:     2,
			Target:      target,
			Prev:        prev,
		}
		if err := update.Save(update.PendingPath(dir), p); err != nil {
			t.Fatal(err)
		}
		staged := StagedDir(dir, p.ToBuild)
		if err := os.MkdirAll(staged, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staged, "artifact"), []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}

		var steps []string
		err := Rollback(RollbackDeps{
			Dir:       dir,
			ConfigDir: home,
			MirrorSent: func(context.Context) error {
				// Restore, rolledback.json, pending removal, and non-dev staged cleanup must happen before MirrorSent.
				if got, err := os.ReadFile(target); err != nil || string(got) != "previous" {
					t.Errorf("binary not restored before MirrorSent: %q (%v)", got, err)
				}
				if _, err := os.Stat(update.RolledBackPath(dir)); err != nil {
					t.Errorf("rolledback.json missing before MirrorSent: %v", err)
				}
				if _, err := os.Stat(update.PendingPath(dir)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("pending.json still exists before MirrorSent: %v", err)
				}
				if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("non-dev staged downloads not removed before MirrorSent: %v", err)
				}
				// Reused tools are reverted right after MirrorSent and before Exec.
				if tools := reg.Tools("demo-ext", "1.0.0"); len(tools) != 1 || tools[0].Bin == legacyBin {
					t.Errorf("reused tools reverted too early (before MirrorSent): %+v", tools)
				}
				steps = append(steps, "mirror_sent")
				return nil
			},
			Exec: func(path string) error {
				if path != target {
					t.Errorf("exec path = %q, want %q", path, target)
				}
				// Reused tools must already be reverted to the legacy layout before exec hands over.
				if tools := reg.Tools("demo-ext", "1.0.0"); len(tools) != 1 || !strings.HasPrefix(tools[0].Bin, filepath.Join(home, "extensions", "tools", "demo-ext", "machine-fakenode")) {
					t.Errorf("reused tools not reverted before Exec: %+v", tools)
				}
				steps = append(steps, "exec")
				return nil
			},
		}, p, "test rollback")
		if err != nil {
			t.Fatalf("Rollback: %v", err)
		}
		if want := []string{"mirror_sent", "exec"}; !slices.Equal(steps, want) {
			t.Fatalf("rollback hook order = %v, want %v", steps, want)
		}
	})

	t.Run("exec failure retains development adoption evidence and staged downloads", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		dir := filepath.Join(home, "update")
		target := filepath.Join(home, "personad")
		prev := target + ".prev"
		if err := os.WriteFile(target, []byte("candidate"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(prev, []byte("previous"), 0o700); err != nil {
			t.Fatal(err)
		}
		p := update.Pending{
			FromVersion: "v1.0.0",
			ToVersion:   "web-dev-2",
			FromBuild:   1,
			ToBuild:     2,
			Target:      target,
			Prev:        prev,
			Development: &update.DevelopmentCandidate{Commit: strings.Repeat("c", 40)},
		}
		if err := update.Save(update.PendingPath(dir), p); err != nil {
			t.Fatal(err)
		}
		if err := update.BeginDevelopmentAdoption(dir, p); err != nil {
			t.Fatal(err)
		}
		staged := StagedDir(dir, p.ToBuild)
		if err := os.MkdirAll(staged, 0o700); err != nil {
			t.Fatal(err)
		}
		execErr := errors.New("exec failed")
		err := Rollback(RollbackDeps{
			Dir:  dir,
			Exec: func(string) error { return execErr },
		}, p, "dev rollback")
		if !errors.Is(err, execErr) {
			t.Fatalf("Rollback err = %v, want %v", err, execErr)
		}
		if !update.AdoptionUnresolved(dir) {
			t.Fatal("failed exec cleared development adoption evidence")
		}
		if _, err := os.Stat(staged); err != nil {
			t.Fatalf("failed exec removed staged downloads: %v", err)
		}

		// A subsequent rollback whose exec succeeds clears adoption evidence and staged downloads.
		if err := os.WriteFile(prev, []byte("previous"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := Rollback(RollbackDeps{
			Dir:  dir,
			Exec: func(string) error { return nil },
		}, p, "dev rollback retry"); err != nil {
			t.Fatalf("Rollback retry: %v", err)
		}
		if update.AdoptionUnresolved(dir) {
			t.Fatal("successful exec left development adoption evidence")
		}
		if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("successful exec left staged downloads: %v", err)
		}
	})

	t.Run("restore failure stops before marking rolled back or calling MirrorSent or Exec", func(t *testing.T) {
		t.Parallel()
		_, dir, store, p, id := seedControlledFixture(t, 2, false)
		if err := store.MarkMayCommit(id); err != nil {
			t.Fatal(err)
		}
		installStateCalled := false
		mirrorCalled := false
		execCalled := false
		err := Rollback(RollbackDeps{
			Dir:               dir,
			OnInstallStateErr: func(update.Pending) { installStateCalled = true },
			MirrorSent:        func(context.Context) error { mirrorCalled = true; return nil },
			Exec:              func(string) error { execCalled = true; return nil },
		}, p, "blocked")
		if !errors.Is(err, installupgrade.ErrInstallState) {
			t.Fatalf("Rollback err = %v, want ErrInstallState", err)
		}
		if !installStateCalled {
			t.Fatal("OnInstallStateErr was not called on ErrInstallState")
		}
		if mirrorCalled || execCalled {
			t.Fatalf("unexpected side effects after restore failure: mirror=%v exec=%v", mirrorCalled, execCalled)
		}
		if _, err := os.Stat(update.RolledBackPath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("rolledback.json written despite restore failure: %v", err)
		}
	})
}

func TestFinishControlledShutdownQuiesceAndRollback(t *testing.T) {
	t.Parallel()

	t.Run("direct mode marks quiesced and execs candidate", func(t *testing.T) {
		t.Parallel()
		_, dir, store, p, id := seedControlledFixture(t, 2, true)
		var execPaths []string
		err := FinishControlledShutdown(ControlledShutdownDeps{
			Rollback: RollbackDeps{
				Dir:  dir,
				Exec: func(path string) error { execPaths = append(execPaths, path); return nil },
			},
			HasSlot: false,
		}, p, nil)
		if err != nil {
			t.Fatalf("FinishControlledShutdown: %v", err)
		}
		if !slices.Equal(execPaths, []string{p.RunPath()}) {
			t.Fatalf("exec paths = %v, want [%s]", execPaths, p.RunPath())
		}
		status, err := store.Inspect()
		if err != nil || status.Phase() != installupgrade.Quiesced() || status.AttemptID() != id {
			t.Fatalf("status = (%s, %v), want Quiesced", status.Phase(), err)
		}
	})

	t.Run("direct mode exec failure triggers rollback", func(t *testing.T) {
		t.Parallel()
		_, dir, store, p, id := seedControlledFixture(t, 2, true)
		execErr := errors.New("candidate exec failed")
		var calls int
		err := FinishControlledShutdown(ControlledShutdownDeps{
			Rollback: RollbackDeps{
				Dir: dir,
				Exec: func(string) error {
					calls++
					if calls == 1 {
						return execErr
					}
					return nil
				},
			},
			HasSlot: false,
		}, p, nil)
		if !errors.Is(err, execErr) {
			t.Fatalf("err = %v, want %v", err, execErr)
		}
		if calls != 2 {
			t.Fatalf("exec calls = %d, want 2 (candidate then rollback)", calls)
		}
		if got, err := os.ReadFile(p.Target); err != nil || string(got) != "previous-binary" {
			t.Fatalf("target = %q (%v), want previous-binary", got, err)
		}
		status, err := store.Inspect()
		if err != nil || status.Phase() != installupgrade.NoAttempt() || !status.RetiredPreCommitRollback(id) {
			t.Fatalf("status after fallback rollback: phase=%s retired=%v err=%v", status.Phase(), status.RetiredPreCommitRollback(id), err)
		}
	})

	t.Run("slot mode with shutdown error does not mark quiesced or exec", func(t *testing.T) {
		t.Parallel()
		_, dir, store, p, _ := seedControlledFixture(t, 2, true)
		stopErr := errors.New("event log write failed")
		execCalled := false
		err := FinishControlledShutdown(ControlledShutdownDeps{
			Rollback: RollbackDeps{
				Dir:  dir,
				Exec: func(string) error { execCalled = true; return nil },
			},
			HasSlot: true,
		}, p, stopErr)
		if !errors.Is(err, stopErr) {
			t.Fatalf("err = %v, want %v", err, stopErr)
		}
		if execCalled {
			t.Fatal("slot mode must not exec on shutdown")
		}
		status, err := store.Inspect()
		if err != nil || status.Phase() != installupgrade.Prepared() {
			t.Fatalf("status = (%s, %v), want Prepared", status.Phase(), err)
		}
	})
}

func TestSwitchControlledAndPrepareAndConfirm(t *testing.T) {
	t.Parallel()

	t.Run("PrepareControlled binds pending and adoption and reports progress", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		dir := filepath.Join(root, "update")
		target := filepath.Join(root, "personad")
		prev := target + ".prev"
		if err := os.WriteFile(prev, []byte("prev"), 0o700); err != nil {
			t.Fatal(err)
		}
		p := update.Pending{
			FromBuild:   1,
			ToBuild:     2,
			Target:      target,
			Prev:        prev,
			Development: &update.DevelopmentCandidate{Commit: strings.Repeat("d", 40)},
		}
		var gotPhase proto.HubUpgradePhase
		var gotPercent *int
		err := PrepareControlled(PrepareControlledDeps{
			Dir: dir,
			Now: func() time.Time { return time.Date(2026, 12, 26, 6, 0, 0, 0, time.UTC) },
			Progress: func(_ installupgrade.CandidateID, _ installupgrade.AttemptID, phase proto.HubUpgradePhase, percent *int) {
				gotPhase, gotPercent = phase, percent
			},
		}, &p, seedCutoverPlan(t))
		if err != nil {
			t.Fatalf("PrepareControlled: %v", err)
		}
		if p.ControlledAttempt == "" {
			t.Fatal("ControlledAttempt was not populated")
		}
		if gotPhase != proto.HubUpgradePhaseBackingUp || gotPercent == nil || *gotPercent != 0 {
			t.Fatalf("progress = (%q, %v), want (backing_up, 0)", gotPhase, gotPercent)
		}
		for _, path := range []string{update.PendingPath(dir), update.DevelopmentAdoptionPath(dir)} {
			var saved update.Pending
			if ok, err := update.Load(path, &saved); err != nil || !ok || saved.ControlledAttempt != p.ControlledAttempt {
				t.Fatalf("%s not bound to %q: ok=%v err=%v", filepath.Base(path), p.ControlledAttempt, ok, err)
			}
		}
	})

	t.Run("SwitchControlled clears stored pending on failure and stops on success", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "update")
		p := update.Pending{ToBuild: 2, Target: "/tmp/personad", Prev: "/tmp/personad.prev"}
		busyErr := errors.New("busy")

		var stored *update.Pending
		stopCalled := false
		err := SwitchControlled(SwitchControlledDeps{
			Dir:              dir,
			StorePending:     func(next *update.Pending) { stored = next },
			RequestStop:      func() { stopCalled = true },
			StartWatch:       func(string, string) error { return nil },
			VerifyIdleRoster: func() error { return errors.New("node busy") },
			BusyErr:          busyErr,
		}, p)
		if !errors.Is(err, busyErr) {
			t.Fatalf("busy switch err = %v, want %v", err, busyErr)
		}
		if stored != nil || stopCalled {
			t.Fatalf("failed switch left stored=%v stopCalled=%v", stored, stopCalled)
		}

		// Forced switch skips idle roster verification and triggers RequestStop.
		err = SwitchControlled(SwitchControlledDeps{
			Dir:              dir,
			StorePending:     func(next *update.Pending) { stored = next },
			ForceRequested:   func() bool { return true },
			RequestStop:      func() { stopCalled = true },
			StartWatch:       func(string, string) error { return nil },
			VerifyIdleRoster: func() error { t.Fatal("VerifyIdleRoster should not run when forced"); return nil },
		}, p)
		if err != nil {
			t.Fatalf("forced switch err = %v", err)
		}
		if stored == nil || !stopCalled {
			t.Fatalf("forced switch did not arm shutdown: stored=%v stopCalled=%v", stored, stopCalled)
		}
	})

	t.Run("ExecuteControlled rejects non-Quiesced attempt", func(t *testing.T) {
		t.Parallel()
		_, dir, _, p, _ := seedControlledFixture(t, 2, true)
		replay, err := ExecuteControlled(context.Background(), ExecuteControlledDeps{Dir: dir}, p)
		if err == nil || replay != nil {
			t.Fatalf("ExecuteControlled on Prepared = (replay!=nil:%v, %v), want error", replay != nil, err)
		}
	})

	t.Run("ConfirmControlled validates committed build and resolves attempt", func(t *testing.T) {
		t.Parallel()
		_, dir, store, p, id := seedControlledFixture(t, 2, false)
		if err := store.MarkMayCommit(id); err != nil {
			t.Fatal(err)
		}
		if err := store.RecordCommitted(id); err != nil {
			t.Fatal(err)
		}
		if _, err := ConfirmControlled(dir, 1, p); !errors.Is(err, installupgrade.ErrInstallState) {
			t.Fatalf("wrong build err = %v, want ErrInstallState", err)
		}
		resolve, err := ConfirmControlled(dir, 2, p)
		if err != nil || resolve == nil {
			t.Fatalf("ConfirmControlled = (resolve!=nil:%v, %v)", resolve != nil, err)
		}
		if err := resolve(); err != nil {
			t.Fatalf("resolve: %v", err)
		}
		status, err := store.Inspect()
		if err != nil || !status.Resolved(id) {
			t.Fatalf("status after resolve: phase=%s resolved=%v err=%v", status.Phase(), status.Resolved(id), err)
		}
	})

	t.Run("RestoreEdgeUpdate distinguishes pre-commit rollback from committed keepalive", func(t *testing.T) {
		t.Parallel()
		_, dir, store, p, id := seedControlledFixture(t, 2, false)
		if err := store.MarkMayCommit(id); err != nil {
			t.Fatal(err)
		}
		if err := store.RecordCommitted(id); err != nil {
			t.Fatal(err)
		}
		_, rolledBack, err := RestoreEdgeUpdate(dir, p.ToBuild, nil, nil)
		if rolledBack || !errors.Is(err, hubedge.ErrUpdateCommitted) || !errors.Is(err, installupgrade.ErrInstallState) {
			t.Fatalf("committed RestoreEdgeUpdate = (%v, %v), want ErrUpdateCommitted+ErrInstallState", rolledBack, err)
		}
	})

	t.Run("concurrent Boot.Recover on independent update homes is race-free", func(t *testing.T) {
		t.Parallel()
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				_, dir, _, p, _ := seedControlledFixture(t, 2, true)
				boot := NewBoot(BootOptions{Dir: dir, Build: p.FromBuild})
				updating, err := boot.Recover()
				if err != nil || updating {
					t.Errorf("Recover() = (%v, %v), want (false, nil)", updating, err)
				}
			})
		}
		wg.Wait()
	})
}
