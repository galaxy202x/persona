package updateprogram

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// installation is a disposable installation that a program of version build starts in.
type installation struct {
	dir   string // its update directory
	build int64
	exec  func(path string) error
	logf  func(string, ...any)
}

func newInstallation(t *testing.T) *installation {
	return &installation{dir: filepath.Join(t.TempDir(), "update"), build: 1,
		exec: func(string) error { return errors.New("exec is not run in tests") }}
}

func (u *installation) boot() (bool, error) {
	return NewBoot(BootOptions{Dir: u.dir, ConfigDir: filepath.Dir(u.dir), Build: u.build, Exec: u.exec, Logf: u.logf}).Recover()
}

// mustBoot is boot where recovery completes without an error.
func (u *installation) mustBoot(t *testing.T) bool {
	t.Helper()
	pending, err := u.boot()
	if err != nil {
		t.Fatal(err)
	}
	return pending
}

func TestRestoreUpdateFailureRetainsRecovery(t *testing.T) {
	for _, failure := range []string{"hub", "companion", "web"} {
		t.Run(failure, func(t *testing.T) {
			u := newInstallation(t)
			if err := os.MkdirAll(u.dir, 0700); err != nil {
				t.Fatal(err)
			}
			target, companion := filepath.Join(u.dir, "personad"), filepath.Join(u.dir, "persona-hub")
			write := func(path, data string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(data), 0700); err != nil {
					t.Fatal(err)
				}
			}
			for _, path := range []string{target, companion} {
				write(path, "new")
				write(path+".prev", "old")
			}
			p := update.Pending{FromBuild: 1, ToBuild: 2, Target: target, Prev: target + ".prev", Run: companion,
				Programs: []update.Swapped{{Target: companion, Prev: companion + ".prev"}}, RecoveryReady: true,
				Development: &update.DevelopmentCandidate{Commit: strings.Repeat("a", 40)}}
			if failure == "web" {
				p.Web, p.WebPrev = filepath.Join(u.dir, "web"), filepath.Join(u.dir, "web-previous")
				for _, path := range []string{p.Web, p.WebPrev} {
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
					write(filepath.Join(path, "index.html"), "Web")
				}
			} else {
				missing := p.Prev
				if failure == "companion" {
					missing = companion + ".prev"
				}
				if err := os.Remove(missing); err != nil {
					t.Fatal(err)
				}
			}
			if err := update.Save(update.PendingPath(u.dir), p); err != nil {
				t.Fatal(err)
			}
			if err := update.BeginDevelopmentAdoption(u.dir, p); err != nil {
				t.Fatal(err)
			}
			staged := StagedDir(u.dir, 2)
			if err := os.MkdirAll(staged, 0700); err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(staged, "node"), "retained package")
			before := map[string][]byte{}
			for _, path := range []string{update.PendingPath(u.dir), update.DevelopmentAdoptionPath(u.dir)} {
				before[path], _ = os.ReadFile(path)
			}
			if bin, ok, err := RestoreEdgeUpdate(u.dir, 2, errors.New("fixture activation failure"), t.Logf); err == nil || ok || bin != "" {
				t.Fatalf("failed restore selected executable %q %v", bin, ok)
			}
			PruneDownloads(u.dir, 0, func(staged string) { RemoveDownloads(staged, t.Logf) }, t.Logf)
			for path, want := range before {
				if got, err := os.ReadFile(path); err != nil || string(got) != string(want) {
					t.Fatal("failed recovery changed journal", path, err)
				}
			}
			if _, err := os.Stat(filepath.Join(staged, "node")); err != nil {
				t.Fatal("staging lost", err)
			}
			if _, err := os.Stat(update.RolledBackPath(u.dir)); !os.IsNotExist(err) {
				t.Fatal("failed restore reported rollback", err)
			}
			if failure == "web" {
				if err := os.Rename(p.Web, p.Web+".conflict"); err != nil {
					t.Fatal(err)
				}
			} else {
				write(p.Prev, "old")
				write(companion+".prev", "old")
			}
			if bin, ok, err := RestoreEdgeUpdate(u.dir, 2, nil, t.Logf); err != nil || !ok || bin != companion {
				t.Fatal("repaired recovery did not select restored Hub", bin, ok)
			}
			for _, path := range []string{target, companion} {
				if got, err := os.ReadFile(path); err != nil || string(got) != "old" {
					t.Fatal("program not restored", path, err)
				}
			}
			for path := range before {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("successful recovery kept journal", path, err)
				}
			}
		})
	}
}

func TestOrdinaryReleaseRecoversAnIncompleteProgramSet(t *testing.T) {
	for _, build := range []int64{1, 2} {
		t.Run(fmt.Sprintf("build-%d", build), func(t *testing.T) {
			u := newInstallation(t)
			u.build = build
			root := t.TempDir()
			target := filepath.Join(root, "personad")
			manager := filepath.Join(root, "persona-manager")
			added := filepath.Join(root, "persona-hub")
			next := filepath.Join(root, "candidate")
			for path, body := range map[string]string{target: "old hub", manager: "old manager", next: "new program"} {
				if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			p := update.Pending{FromBuild: 1, ToBuild: 2, Target: target,
				Programs: []update.Swapped{{Target: added}, {Target: manager}}}
			if err := update.PrepareProgramRecovery(&p); err != nil {
				t.Fatal(err)
			}
			if err := update.Save(update.PendingPath(u.dir), p); err != nil {
				t.Fatal(err)
			}
			// The main program and one split program were replaced before the installer stopped.
			for _, path := range []string{target, added} {
				if err := update.InstallPrepared(path, next); err != nil {
					t.Fatal(err)
				}
			}
			executed := false
			u.exec = func(path string) error {
				if path != target {
					t.Fatalf("wrong restored program: %s", path)
				}
				executed = true
				return nil
			}
			if u.mustBoot(t) != (build == 2) || executed != (build == 2) {
				t.Fatal("startup did not take the recovery path for this build")
			}
			for path, want := range map[string]string{target: "old hub", manager: "old manager"} {
				if got, err := os.ReadFile(path); err != nil || string(got) != want {
					t.Errorf("%s: got %q, %v, want %q", filepath.Base(path), got, err, want)
				}
			}
			for _, path := range []string{added, update.PendingPath(u.dir)} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("recovery left %s: %v", filepath.Base(path), err)
				}
			}
		})
	}
}

func TestPreviousBuildFinishesCompleteProgramRollback(t *testing.T) {
	u := newInstallation(t)
	dir := t.TempDir()
	target, companion := filepath.Join(dir, "personad"), filepath.Join(dir, "persona-hub")
	p := update.Pending{FromBuild: u.build, ToBuild: u.build + 1,
		Target: target, Prev: target + ".prev", Programs: []update.Swapped{{Target: companion, Prev: companion + ".prev"}},
		RecoveryReady: true, InstallComplete: true}
	for path, body := range map[string]string{target: "old hub", p.Prev: "old hub", companion: "new companion"} {
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	path := update.PendingPath(u.dir)
	if err := update.Save(path, p); err != nil {
		t.Fatal(err)
	}
	if _, err := u.boot(); err == nil {
		t.Fatal("boot accepted a partial restore")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("lost pending recovery: %v", err)
	}
	if err := os.WriteFile(companion+".prev", []byte("old companion"), 0o700); err != nil {
		t.Fatal(err)
	}
	if pending, err := u.boot(); err != nil || pending {
		t.Fatalf("boot after repairing recovery: pending=%t, err=%v", pending, err)
	}
	if b, err := os.ReadFile(companion); err != nil || string(b) != "old companion" {
		t.Fatalf("companion after recovery = %q, %v", b, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("complete restore did not close pending: %v", err)
	}
}

func TestDevelopmentUnknownRecoveryIsRetained(t *testing.T) {
	for _, journal := range []string{"unready", "{", "{}"} {
		t.Run(journal, func(t *testing.T) {
			u := newInstallation(t)
			p := update.Pending{FromBuild: u.build, ToBuild: 2, Target: filepath.Join(t.TempDir(), "personad"),
				Development: &update.DevelopmentCandidate{Commit: strings.Repeat("a", 40)}}
			if err := os.WriteFile(p.Target, []byte("untouched"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := update.BeginDevelopmentAdoption(u.dir, p); err != nil {
				t.Fatal(err)
			}
			if journal != "unready" {
				if err := os.WriteFile(update.DevelopmentAdoptionPath(u.dir), []byte(journal), 0600); err != nil {
					t.Fatal(err)
				}
			}
			staged := StagedDir(u.dir, p.ToBuild)
			if err := os.MkdirAll(staged, 0700); err != nil {
				t.Fatal(err)
			}
			if u.mustBoot(t) {
				t.Fatal("unknown adoption replayed")
			}
			PruneDownloads(u.dir, 0, func(staged string) { RemoveDownloads(staged, t.Logf) }, t.Logf)
			if got, _ := os.ReadFile(p.Target); string(got) != "untouched" {
				t.Fatal("unknown preimage restored")
			}
			if !update.AdoptionUnresolved(u.dir) {
				t.Fatal("unknown journal cleared")
			}
			if _, err := os.Stat(staged); err != nil {
				t.Fatal("unknown staging removed", err)
			}
		})
	}
}

func TestDevelopmentCrashRecoveryFailureBlocksAttemptedBuild(t *testing.T) {
	for _, failure := range []string{"preimage", "exec"} {
		t.Run(failure, func(t *testing.T) {
			u := newInstallation(t)
			u.build = 2
			target := filepath.Join(t.TempDir(), "personad")
			p := update.Pending{FromBuild: 1, ToBuild: 2, Target: target, Prev: target + ".prev", RecoveryReady: true,
				Development: &update.DevelopmentCandidate{Commit: strings.Repeat("a", 40)}}
			if err := os.WriteFile(target, []byte("attempted program"), 0700); err != nil {
				t.Fatal(err)
			}
			if failure == "exec" {
				if err := os.WriteFile(p.Prev, []byte("previous program"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := update.BeginDevelopmentAdoption(u.dir, p); err != nil {
				t.Fatal(err)
			}
			staged := StagedDir(u.dir, 2)
			if err := os.MkdirAll(staged, 0700); err != nil {
				t.Fatal(err)
			}
			executed := false
			u.exec = func(string) error { executed = true; return fmt.Errorf("fixture exec failed") }
			if pending, err := u.boot(); pending || err == nil {
				t.Fatal("failed crash recovery allowed attempted build startup", pending, err)
			}
			if executed != (failure == "exec") {
				t.Fatal("wrong restoration/exec boundary", executed)
			}
			PruneDownloads(u.dir, 0, func(staged string) { RemoveDownloads(staged, t.Logf) }, t.Logf)
			if !update.AdoptionUnresolved(u.dir) {
				t.Fatal("failed recovery discarded adoption journal")
			}
			if _, err := os.Stat(staged); err != nil {
				t.Fatal("failed recovery discarded staging", err)
			}
			if err := os.WriteFile(p.Prev, []byte("previous program"), 0700); err != nil {
				t.Fatal(err)
			}
			u.exec = func(string) error { return nil }
			if !u.mustBoot(t) || update.AdoptionUnresolved(u.dir) {
				t.Fatal("repaired recovery could not finish")
			}
			if _, err := os.Stat(staged); !os.IsNotExist(err) {
				t.Fatal("successful recovery kept obsolete staging", err)
			}
		})
	}
}

// startedAs is an installation whose personad starts as build, with the programs it runs instead of itself.
func startedAs(t *testing.T, build int64) (u *installation, target string, execs *[]string) {
	u, target, execs = newInstallation(t), filepath.Join(t.TempDir(), "personad"), new([]string)
	u.build, u.exec = build, func(path string) error { *execs = append(*execs, path); return nil }
	return u, target, execs
}

// A build deployed straight from master during an update's checks clears the marker without calling it a failure.
func TestUpdateDirectDeployIsNotARollback(t *testing.T) {
	u, target, execs := startedAs(t, 202611021800)
	update.Save(update.PendingPath(u.dir), update.Pending{FromBuild: 202611021500, ToBuild: 202611021700, Target: target, Prev: target + ".prev"})
	u.mustBoot(t)
	if _, err := os.Stat(update.RolledBackPath(u.dir)); !os.IsNotExist(err) {
		t.Fatal("a direct deploy was recorded as a rollback (its release would be marked bad)")
	}
	if _, err := os.Stat(update.PendingPath(u.dir)); !os.IsNotExist(err) || len(*execs) != 0 {
		t.Fatal("the marker stayed, or it restarted")
	}
}

// Each start is counted once: the third failed start of a new version still runs it, the fourth goes back.
func TestUpdateStartsCountedOnce(t *testing.T) {
	u, target, execs := startedAs(t, 202611021700)
	os.WriteFile(target+".prev", []byte("old"), 0o755)
	update.Save(update.PendingPath(u.dir), update.Pending{ToBuild: 202611021700, Target: target, Prev: target + ".prev"})
	for i := 1; i <= MaxStarts; i++ {
		if !u.mustBoot(t) || len(*execs) != 0 {
			t.Fatalf("start %d went back already", i)
		}
	}
	u.mustBoot(t)
	if len(*execs) != 1 {
		t.Fatal("start 4 did not go back")
	}
}

// A new version that keeps dying in a service manager's restart loop goes back on its next start.
func TestUpdateCrashLoopGoesBack(t *testing.T) {
	u, target, execs := startedAs(t, 202611021700)
	os.WriteFile(target+".prev", []byte("old"), 0o755)
	update.Save(update.PendingPath(u.dir), update.Pending{ToBuild: 202611021700, Target: target, Prev: target + ".prev", Starts: MaxStarts})
	u.mustBoot(t)
	if b, _ := os.ReadFile(target); string(b) != "old" || len(*execs) != 1 {
		t.Fatal("a crash loop did not go back")
	}
}

// A start count that cannot be saved (full or read-only disk, wrong owner) would leave a crash loop uncounted
// forever: the new version goes back on that start instead, and says why in the log.
func TestUpdateUnsavedStartCountGoesBack(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the test cannot write to")
	}
	u, target, execs := startedAs(t, 202611021700)
	var logs bytes.Buffer
	u.logf = func(format string, args ...any) { fmt.Fprintf(&logs, format+"\n", args...) }
	os.WriteFile(target+".prev", []byte("old"), 0o755)
	if err := update.Save(update.PendingPath(u.dir), update.Pending{ToBuild: 202611021700, Target: target, Prev: target + ".prev", Starts: 1}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(u.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(u.dir, 0o700) })
	u.mustBoot(t)
	if b, _ := os.ReadFile(target); string(b) != "old" || len(*execs) != 1 {
		t.Fatalf("an unsaved start count kept the new version (execd %v)", *execs)
	}
	// Why: the directory's own error.
	if !strings.Contains(logs.String(), os.ErrPermission.Error()) {
		t.Errorf("the log does not say why:\n%s", logs.String())
	}
}

// A watchdog that died while it held the claim (power loss, or a stop of the hub's unit, whose cgroup it shares)
// leaves pending.json.watch: the next start takes it as the marker. The new build counts its start and confirms; the
// old build records the rollback, so the build is marked bad.
func TestUpdateBootTakesBackAWatchdogsClaim(t *testing.T) {
	pending := update.Pending{FromVersion: "v1-202611021500", FromBuild: 202611021500, ToVersion: "v2-202611021700", ToBuild: 202611021700, Online: []string{"box"}}
	t.Run("new build", func(t *testing.T) {
		u, target, execs := startedAs(t, 202611021700)
		pending.Target, pending.Prev = target, target+".prev"
		update.Save(update.PendingPath(u.dir)+".watch", pending)
		if !u.mustBoot(t) || len(*execs) != 0 {
			t.Fatalf("the new build has no update to confirm (execd %v)", *execs)
		}
		var back update.Pending
		if ok, _ := update.Load(update.PendingPath(u.dir), &back); !ok || back.Starts != 1 {
			t.Fatalf("the start is not counted: %v %+v", ok, back)
		}
		if _, err := os.Stat(update.PendingPath(u.dir) + ".watch"); !os.IsNotExist(err) {
			t.Fatal("the claim stayed")
		}
	})
	t.Run("old build", func(t *testing.T) {
		u, target, _ := startedAs(t, 202611021500)
		pending.Target, pending.Prev = target, target+".prev"
		update.Save(update.PendingPath(u.dir)+".watch", pending)
		if u.mustBoot(t) {
			t.Fatal("the old build thinks it has an update to confirm")
		}
		var rb update.RolledBack
		if ok, _ := update.Load(update.RolledBackPath(u.dir), &rb); !ok || rb.ToBuild != 202611021700 {
			t.Fatal("the rollback is not written down")
		}
		if left, _ := filepath.Glob(update.PendingPath(u.dir) + "*"); len(left) != 0 {
			t.Fatalf("left %v behind", left)
		}
	})
}

// controlledAttempt is a controlled switch to build 2 whose programs are in place, before any database work.
func controlledAttempt(t *testing.T, dir string) (installupgrade.InstallState, update.Pending) {
	t.Helper()
	root, store := filepath.Dir(dir), InstallState(dir)
	p := update.Pending{FromBuild: 1, ToBuild: 2, Target: filepath.Join(root, "program"), Prev: filepath.Join(root, "previous")}
	intent, err := installupgrade.NewSwitchIntent(installupgrade.NewCandidateID(), filepath.Join(root, "backup"), []string{"hub"}, []string{p.Prev})
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.Begin(intent.WithCutover(installupgrade.CutoverPlan{}, p.ToBuild))
	if err != nil {
		t.Fatal(err)
	}
	p.ControlledAttempt = id.String()
	if err := update.Save(update.PendingPath(dir), p); err != nil {
		t.Fatal(err)
	}
	return store, p
}

func TestEdgeControlledRollbackBoundary(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"ordinary", "prepared", "may_commit", "committed", "commit_unknown", "damaged", "unknown"} {
		t.Run(phase, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "update")
			p := update.Pending{FromBuild: 1, ToBuild: 2, Target: filepath.Join(root, "program"), Prev: filepath.Join(root, "previous")}
			if phase == "ordinary" {
				if err := update.Save(update.PendingPath(dir), p); err != nil {
					t.Fatal(err)
				}
			} else {
				store, pending := controlledAttempt(t, dir)
				p = pending
				switch phase {
				case "may_commit", "committed", "commit_unknown":
					id, _ := installupgrade.ParseAttemptID(p.ControlledAttempt)
					if err := store.MarkMayCommit(id); err != nil {
						t.Fatal(err)
					}
					var err error
					switch phase {
					case "committed":
						err = store.RecordCommitted(id)
					case "commit_unknown":
						err = store.RecordCommitUnknown(id)
					}
					if err != nil {
						t.Fatal(err)
					}
				case "damaged", "unknown":
					data := map[string]string{"damaged": "{", "unknown": `{"version":100}`}[phase]
					path := filepath.Join(filepath.Dir(store.DiagnosticPath()), "attempt.json")
					if err := os.WriteFile(path, []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			for path, body := range map[string]string{p.Target: "candidate", p.Prev: "previous"} {
				if err := os.WriteFile(path, []byte(body), 0700); err != nil {
					t.Fatal(err)
				}
			}
			claimErr := ClaimEdgeRollback(dir, p.ToBuild, phase != "ordinary")
			if phase == "prepared" {
				id, _ := installupgrade.ParseAttemptID(p.ControlledAttempt)
				if claimErr != nil || !errors.Is(InstallState(dir).MarkMayCommit(id), installupgrade.ErrInstallTransition) {
					t.Fatalf("Edge did not reserve rollback before stopping the candidate: %v", claimErr)
				}
			} else if phase == "ordinary" && claimErr != nil || phase != "ordinary" && !errors.Is(claimErr, installupgrade.ErrInstallState) {
				t.Fatalf("Edge activation rollback in %s: %v", phase, claimErr)
			}
			path, rolledBack, err := RestoreEdgeUpdate(dir, p.ToBuild, nil, t.Logf)
			data, readErr := os.ReadFile(p.Target)
			switch phase {
			case "ordinary", "prepared":
				if !rolledBack || err != nil || path != p.Target || readErr != nil || string(data) != "previous" {
					t.Fatalf("pre-commit rollback: %q %v %v, program %q %v", path, rolledBack, err, data, readErr)
				}
				if controlled, err := AdmitEdgeStart(dir, path, 0); controlled || err != nil {
					t.Fatalf("ordinary start after rollback: controlled=%t, err=%v", controlled, err)
				}
			default:
				if rolledBack || !errors.Is(err, installupgrade.ErrInstallState) || readErr != nil || string(data) != "candidate" {
					t.Fatalf("unsafe rollback: %q %v %v, program %q %v", path, rolledBack, err, data, readErr)
				}
				if errors.Is(err, hubedge.ErrUpdateCommitted) != (phase == "committed") {
					t.Fatalf("%s rollback returned %v, want a keepalive signal only for a committed attempt", phase, err)
				}
				if _, err := AdmitEdgeStart(dir, p.Prev, p.FromBuild); !errors.Is(err, installupgrade.ErrInstallState) {
					t.Fatalf("Edge fallback start returned %v, want install-state refusal", err)
				}
				if _, err := os.Stat(InstallState(dir).DiagnosticPath()); err != nil {
					t.Fatalf("local checklist: %v", err)
				}
			}
		})
	}
}
