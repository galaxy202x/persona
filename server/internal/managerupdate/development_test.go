//go:build unix

package managerupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/update"
)

func stageFixtureManager(t *testing.T, dir, letter, script string) *DevelopmentImage {
	t.Helper()
	target := devicewire.DevelopmentBuild(strings.Repeat(letter, 40), "web-dev-"+strings.Repeat(letter, 12)+"-202611230907", 202611230907)
	path := filepath.Join(t.TempDir(), "persona-manager")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	image, err := StageDevelopment(dir, path, target)
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func TestDevelopmentManagerFailedTrialKeepsThePreviousProgram(t *testing.T) {
	dir := t.TempDir()
	bad := stageFixtureManager(t, dir, "b", "exit 23\n")
	// The previous program asks once for a new image. After the trial fails it
	// starts again, using exactly the same manager directory and working binary.
	good := stageFixtureManager(t, dir, "a", `if [ -f "$4/offer.json" ]; then
    mv "$4/offer.json" "$PERSONA_DEVELOPMENT_MANAGER_WORKER/next.json"
else
    echo recovered > "$4/recovered"
fi
`)
	if err := update.Save(filepath.Join(dir, "offer.json"), bad); err != nil {
		t.Fatal(err)
	}
	if err := update.Save(developmentStatePath(dir), developmentState{Launcher: "stable/1/", Current: good}); err != nil {
		t.Fatal(err)
	}
	launcher := func(context.Context) error { return errors.New("unexpected use of original launcher") }
	if err := RunDevelopment(t.Context(), dir, update.Build{Version: "stable", Number: 1}, io.Discard, launcher); err != nil {
		t.Fatal(err)
	}
	var s developmentState
	if ok, err := update.Load(developmentStatePath(dir), &s); !ok || err != nil || s.Current == nil || *s.Current != *good || s.Tried != bad.Target.Version {
		t.Fatalf("rollback state: %+v, %v", s, err)
	}
	if tried, err := DevelopmentTried(dir, bad.Target); !tried || err != nil {
		t.Fatal("failed image can repeat", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "recovered")); err != nil {
		t.Fatal("old manager did not restart", err)
	}
	if err := good.check(dir); err != nil {
		t.Fatal("previous binary changed", err)
	}
}

func TestDevelopmentManagerFailedTrialRevertsReusedToolsToLegacy(t *testing.T) {
	seedMigrated := func(t *testing.T, extDir, hostBin string) {
		t.Helper()
		legacyBin := filepath.Join(extDir, "tools", "demo", "machine-fakenode", "bin")
		if err := os.MkdirAll(legacyBin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(hostBin, filepath.Join(legacyBin, "fakenode")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(extDir, "tools", "demo", "versions"), 0o755); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal([]extension.ResolvedTool{{Name: "fakenode", Version: "1.0.0", Reused: true, Bin: legacyBin, Path: hostBin}})
		if err := os.WriteFile(filepath.Join(extDir, "tools", "demo", "versions", "1.0.0.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		extension.MigrateReusedToolsInDir(extDir)
	}
	hostBin := filepath.Join(t.TempDir(), "fakenode")
	if err := os.WriteFile(hostBin, []byte("#!/bin/sh\necho v1.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	hostBin, _ = filepath.EvalSymlinks(hostBin)

	t.Run("standalone manager", func(t *testing.T) {
		dir := t.TempDir()
		extDir := filepath.Join(dir, "extensions")
		seedMigrated(t, extDir, hostBin)

		envSeen := filepath.Join(dir, "rollback-env")
		bad := stageFixtureManager(t, dir, "b", `printf '%s' "${PERSONA_MANAGER_UPDATE_REUSED_TOOL_ROLLBACK:-}" > `+envSeen+"\nexit 23\n")
		calls := 0
		var revertedBeforeFallback bool
		err := RunDevelopment(t.Context(), dir, update.Build{Version: "stable", Number: 1}, io.Discard, func(context.Context) error {
			calls++
			if calls == 1 {
				return bad
			}
			reg := extension.NewRegistry(extDir, nil, nil, 0)
			tools := reg.Tools("demo", "1.0.0")
			_, mErr := os.Stat(filepath.Join(extDir, "machine-tools"))
			revertedBeforeFallback = len(tools) == 1 && strings.HasPrefix(tools[0].Bin, reg.ToolsDir("demo")+string(filepath.Separator)) && os.IsNotExist(mErr) && reg.CheckReusedTools("demo", "1.0.0", nil) == nil
			return nil
		})
		if err != nil || calls != 2 {
			t.Fatalf("RunDevelopment: calls=%d err=%v", calls, err)
		}
		if got, err := os.ReadFile(envSeen); err != nil || string(got) != "1" {
			t.Fatalf("worker did not receive %s=1: got %q (%v)", reusedToolRollbackEnv, string(got), err)
		}
		if !revertedBeforeFallback {
			t.Fatal("failed development trial did not revert machine-tools/ to legacy before falling back")
		}
	})

	t.Run("built-in assistant service reverts runtime root extensions", func(t *testing.T) {
		home := t.TempDir()
		dir := filepath.Join(home, "managers", "assistant")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		extDir := filepath.Join(home, "extensions")
		seedMigrated(t, extDir, hostBin)

		bad := stageFixtureManager(t, dir, "b", "exit 23\n")
		calls := 0
		var revertedHome bool
		err := RunDevelopment(t.Context(), dir, update.Build{Version: "stable", Number: 1}, io.Discard, func(context.Context) error {
			calls++
			if calls == 1 {
				return bad
			}
			reg := extension.NewRegistry(extDir, nil, nil, 0)
			tools := reg.Tools("demo", "1.0.0")
			_, mErr := os.Stat(filepath.Join(extDir, "machine-tools"))
			revertedHome = len(tools) == 1 && strings.HasPrefix(tools[0].Bin, reg.ToolsDir("demo")+string(filepath.Separator)) && os.IsNotExist(mErr) && reg.CheckReusedTools("demo", "1.0.0", nil) == nil
			return nil
		}, "assistant")
		if err != nil || calls != 2 {
			t.Fatalf("built-in RunDevelopment: calls=%d err=%v", calls, err)
		}
		if !revertedHome {
			t.Fatal("failed built-in assistant trial did not revert runtime root extensions/machine-tools/")
		}
	})
}

func TestDevelopmentManagerDoesNotBlacklistBeforeRunningATrial(t *testing.T) {
	for _, name := range []string{"controlled preflight", "process start"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			image := stageFixtureManager(t, dir, "b", "exit 23\n")
			diagnostic := "permission denied"
			if name == "controlled preflight" {
				image.FromGeneration = 1
				diagnostic = "requires the active Manager database identity"
			} else if err := os.Chmod(image.binary(dir), 0600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			var log bytes.Buffer
			err := RunDevelopment(t.Context(), dir, update.Build{Version: "stable", Number: 1}, &log, func(context.Context) error {
				calls++
				if calls == 1 {
					return image
				}
				return nil
			})
			if err != nil || calls != 2 || !strings.Contains(log.String(), diagnostic) {
				t.Fatalf("previous Manager should resume after environment failure: calls %d, err %v, log %q", calls, err, log.String())
			}
			if tried, err := DevelopmentTried(dir, image.Target); tried || err != nil {
				t.Fatalf("an image that never ran a trial was blacklisted: tried=%t err=%v", tried, err)
			}
		})
	}
}

func TestDevelopmentManagerPromotesOnlyReadyImageAndRecoversDamage(t *testing.T) {
	dir := t.TempDir()
	build := update.Build{Version: "stable", Number: 1}
	gate := filepath.Join(dir, "gate")
	if err := syscall.Mkfifo(gate, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(gate, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	good := stageFixtureManager(t, dir, "a", `cp "$4/fixture-ready.json" "$PERSONA_DEVELOPMENT_MANAGER_WORKER/ready.json"
if [ -p "$4/gate" ]; then read -r reply < "$4/gate"; fi
`)
	if err := update.Save(filepath.Join(dir, "fixture-ready.json"), good.Target); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- RunDevelopment(ctx, dir, build, io.Discard, func(context.Context) error { return good })
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var s developmentState
		if ok, _ := update.Load(developmentStatePath(dir), &s); ok && s.Current != nil && *s.Current == *good && s.Tried == "" {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("launcher exited before promotion: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
	}
	if _, err := f.WriteString("stop\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gate); err != nil {
		t.Fatal(err)
	}
	// Later startup detects damage to a confirmed slot and restores the original launcher.
	if err := os.WriteFile(good.binary(dir), []byte("corrupt"), 0700); err != nil {
		t.Fatal(err)
	}
	var restored bool
	if err := RunDevelopment(t.Context(), dir, build, io.Discard, func(context.Context) error { restored = true; return nil }); err != nil || !restored {
		t.Fatal("original launcher did not recover", err)
	}
	if tried, err := DevelopmentTried(dir, good.Target); err != nil || tried {
		t.Fatal("a freshly verified copy of the damaged image should be eligible for retry", err)
	}
}

func TestDevelopmentManagerRejectsReadinessForDifferentCommit(t *testing.T) {
	dir := t.TempDir()
	bad := stageFixtureManager(t, dir, "b", `cp "$4/fixture-ready.json" "$PERSONA_DEVELOPMENT_MANAGER_WORKER/ready.json"
exit 0
`)
	wrong := bad.Target
	wrong.Commit = strings.Repeat("c", 40)
	encoded, err := json.Marshal(wrong)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fixture-ready.json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
	count := 0
	err = RunDevelopment(t.Context(), dir, update.Build{Version: "original"}, io.Discard, func(context.Context) error {
		count++
		if count == 1 {
			return bad
		}
		return nil
	})
	var s developmentState
	ok, loadErr := update.Load(developmentStatePath(dir), &s)
	if err != nil || !ok || loadErr != nil || count != 2 || s.Current != nil || s.Tried != bad.Target.Version {
		t.Fatalf("wrong identity advanced state: %+v, run %v, load %v", s, err, loadErr)
	}
}

// A manager that keeps its own build starts the installed program although an earlier follow staged a worker, and goes
// back to that worker once the switch is off. A completed database migration still needs the staged worker.
func TestDevelopmentManagerKeepsItsOwnBuild(t *testing.T) {
	dir := t.TempDir()
	build := update.Build{Version: "own", Number: 1}
	staged := stageFixtureManager(t, dir, "a", `echo ran >> "$4/staged-ran"
`)
	conf := filepath.Join(dir, managerconf.ManagerFile)
	run := func(raw string, s developmentState) (installed, worker bool) {
		t.Helper()
		if err := os.WriteFile(conf, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if err := update.Save(developmentStatePath(dir), s); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(filepath.Join(dir, "staged-ran"))
		if err := RunDevelopment(t.Context(), dir, build, io.Discard, func(context.Context) error { installed = true; return nil }); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(filepath.Join(dir, "staged-ran"))
		return installed, err == nil
	}
	state := developmentState{Launcher: launcherIdentity(build), Current: staged}
	if installed, worker := run(`{"keep_own_build":true}`, state); !installed || worker {
		t.Fatalf("keep_own_build: installed %v, staged worker %v; want only the installed program", installed, worker)
	}
	var kept developmentState
	if ok, err := update.Load(developmentStatePath(dir), &kept); !ok || err != nil || kept.Current == nil || *kept.Current != *staged {
		t.Fatalf("keep_own_build changed the recorded worker: %+v, %v", kept, err)
	}
	for _, raw := range []string{`{}`, `{"keep_own_build":false}`} {
		if installed, worker := run(raw, state); installed || !worker {
			t.Fatalf("%s: installed %v, staged worker %v; want the staged worker", raw, installed, worker)
		}
	}
	state.RequiresCurrent = true
	if installed, worker := run(`{"keep_own_build":true}`, state); installed || !worker {
		t.Fatalf("migrated database: installed %v, staged worker %v; want the staged worker", installed, worker)
	}

	// An interrupted cutover is recovered with the followed build; the installed program must not start on a database
	// held partway. Once that is settled, keep_own_build applies again.
	state.RequiresCurrent = false
	next := stageFixtureManager(t, dir, "b", "exit 1\n")
	assertRecovered := interruptDevelopmentCutover(t, dir, build, staged, next)
	if installed, worker := run(`{"keep_own_build":true}`, state); installed || !worker {
		t.Fatalf("interrupted cutover: installed %v, staged worker %v; want the staged worker", installed, worker)
	}
	assertRecovered()
	if installed, worker := run(`{"keep_own_build":true}`, state); !installed || worker {
		t.Fatalf("after recovery: installed %v, staged worker %v; want only the installed program", installed, worker)
	}
}
