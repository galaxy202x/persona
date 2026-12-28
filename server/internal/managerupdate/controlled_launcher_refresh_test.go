//go:build unix

package managerupdate

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
)

func TestDevelopmentManagerRefreshesLauncherWhenRequiresCurrent(t *testing.T) {
	oldBuild := update.Build{Version: "v1.0.0", Number: 1, Commit: strings.Repeat("1", 40)}
	newBuild := update.Build{Version: "v2.0.0", Number: 2, Commit: strings.Repeat("2", 40)}
	oldLauncher := launcherIdentity(oldBuild)
	newLauncher := launcherIdentity(newBuild)

	probeScript := `printf '%s' "${PERSONA_MANAGER_CHAIN_LAUNCHER:-}" > "$4/seen-launcher"
cp "$4/update/development-manager/state.json" "$4/seen-state.json"
`

	t.Run("refreshes launcher on disk before spawning worker", func(t *testing.T) {
		dir := t.TempDir()
		staged := stageFixtureManager(t, dir, "a", probeScript)
		if err := update.Save(developmentStatePath(dir), developmentState{
			Launcher:        oldLauncher,
			Current:         staged,
			RequiresCurrent: true,
		}); err != nil {
			t.Fatal(err)
		}
		err := RunDevelopment(t.Context(), dir, newBuild, io.Discard, func(context.Context) error {
			return errors.New("unexpected installed launcher execution")
		})
		if err != nil {
			t.Fatalf("RunDevelopment: %v", err)
		}
		seenEnvBytes, err := os.ReadFile(filepath.Join(dir, "seen-launcher"))
		if err != nil {
			t.Fatalf("worker did not record %s: %v", chainLauncherEnv, err)
		}
		seenEnv := string(seenEnvBytes)
		if seenEnv != newLauncher {
			t.Fatalf("worker %s = %q, want %q", chainLauncherEnv, seenEnv, newLauncher)
		}
		var seenState developmentState
		if ok, err := update.Load(filepath.Join(dir, "seen-state.json"), &seenState); !ok || err != nil {
			t.Fatalf("load worker-observed state.json: ok=%v err=%v", ok, err)
		}
		if seenState.Launcher != newLauncher || !seenState.RequiresCurrent || seenState.Current == nil || *seenState.Current != *staged {
			t.Fatalf("worker-observed state.json = %+v, want launcher=%q current=%+v requires_current=true", seenState, newLauncher, staged)
		}
		t.Setenv(chainLauncherEnv, seenEnv)
		if err := requireChainLauncher(dir); err != nil {
			t.Fatalf("requireChainLauncher after launcher upgrade: %v", err)
		}
		var persisted developmentState
		if ok, err := update.Load(developmentStatePath(dir), &persisted); !ok || err != nil {
			t.Fatalf("load persisted state.json: ok=%v err=%v", ok, err)
		}
		if persisted.Launcher != newLauncher || !persisted.RequiresCurrent || persisted.Current == nil || *persisted.Current != *staged {
			t.Fatalf("persisted state.json = %+v, want launcher=%q current=%+v requires_current=true", persisted, newLauncher, staged)
		}
	})

	t.Run("keep_own_build still runs staged worker and refreshes launcher", func(t *testing.T) {
		dir := t.TempDir()
		staged := stageFixtureManager(t, dir, "a", probeScript)
		if err := os.WriteFile(filepath.Join(dir, managerconf.ManagerFile), []byte(`{"keep_own_build":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := update.Save(developmentStatePath(dir), developmentState{
			Launcher:        oldLauncher,
			Current:         staged,
			RequiresCurrent: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := RunDevelopment(t.Context(), dir, newBuild, io.Discard, func(context.Context) error {
			return errors.New("unexpected installed launcher execution")
		}); err != nil {
			t.Fatalf("RunDevelopment: %v", err)
		}
		t.Setenv(chainLauncherEnv, newLauncher)
		if err := requireChainLauncher(dir); err != nil {
			t.Fatalf("requireChainLauncher with keep_own_build: %v", err)
		}
	})

	t.Run("damaged current with valid previous refreshes launcher and falls back", func(t *testing.T) {
		dir := t.TempDir()
		prev := stageFixtureManager(t, dir, "a", probeScript)
		broken := stageFixtureManager(t, dir, "b", "exit 1\n")
		if err := os.WriteFile(broken.binary(dir), []byte("corrupt"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := update.Save(developmentStatePath(dir), developmentState{
			Launcher:        oldLauncher,
			Current:         broken,
			Previous:        prev,
			RequiresCurrent: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := RunDevelopment(t.Context(), dir, newBuild, io.Discard, func(context.Context) error {
			return errors.New("unexpected installed launcher execution")
		}); err != nil {
			t.Fatalf("RunDevelopment: %v", err)
		}
		t.Setenv(chainLauncherEnv, newLauncher)
		if err := requireChainLauncher(dir); err != nil {
			t.Fatalf("requireChainLauncher after fallback to previous: %v", err)
		}
		var persisted developmentState
		if ok, err := update.Load(developmentStatePath(dir), &persisted); !ok || err != nil {
			t.Fatalf("load persisted state.json: ok=%v err=%v", ok, err)
		}
		if persisted.Launcher != newLauncher || persisted.Current == nil || *persisted.Current != *prev || persisted.Previous != nil || !persisted.RequiresCurrent {
			t.Fatalf("fallback persisted state = %+v, want launcher=%q current=%+v previous=nil requires_current=true", persisted, newLauncher, prev)
		}
	})

	t.Run("damaged current without previous fails closed without mutating state", func(t *testing.T) {
		dir := t.TempDir()
		broken := stageFixtureManager(t, dir, "b", "exit 1\n")
		if err := os.WriteFile(broken.binary(dir), []byte("corrupt"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := update.Save(developmentStatePath(dir), developmentState{
			Launcher:        oldLauncher,
			Current:         broken,
			RequiresCurrent: true,
		}); err != nil {
			t.Fatal(err)
		}
		err := RunDevelopment(t.Context(), dir, newBuild, io.Discard, func(context.Context) error {
			return errors.New("unexpected installed launcher execution")
		})
		if !errors.Is(err, upgrade.ErrInstallState) {
			t.Fatalf("RunDevelopment err = %v, want %v", err, upgrade.ErrInstallState)
		}
		var persisted developmentState
		if ok, loadErr := update.Load(developmentStatePath(dir), &persisted); !ok || loadErr != nil {
			t.Fatalf("load state.json: ok=%v err=%v", ok, loadErr)
		}
		if persisted.Launcher != oldLauncher || !persisted.RequiresCurrent || persisted.Current == nil || *persisted.Current != *broken {
			t.Fatalf("unrecoverable startup mutated state.json: %+v", persisted)
		}
	})

	t.Run("interrupted cutover recovery refreshes launcher after rollback", func(t *testing.T) {
		dir := t.TempDir()
		staged := stageFixtureManager(t, dir, "a", probeScript)
		next := stageFixtureManager(t, dir, "b", "exit 1\n")
		if err := update.Save(developmentStatePath(dir), developmentState{
			Launcher:        oldLauncher,
			Current:         staged,
			RequiresCurrent: true,
		}); err != nil {
			t.Fatal(err)
		}
		assertRecovered := interruptDevelopmentCutover(t, dir, oldBuild, staged, next)
		if err := RunDevelopment(t.Context(), dir, newBuild, io.Discard, func(context.Context) error {
			return errors.New("unexpected installed launcher execution")
		}); err != nil {
			t.Fatalf("RunDevelopment: %v", err)
		}
		assertRecovered()
		t.Setenv(chainLauncherEnv, newLauncher)
		if err := requireChainLauncher(dir); err != nil {
			t.Fatalf("requireChainLauncher after cutover recovery: %v", err)
		}
	})

	t.Run("blocked interrupted cutover does not mutate launcher", func(t *testing.T) {
		dir := t.TempDir()
		staged := stageFixtureManager(t, dir, "a", probeScript)
		next := stageFixtureManager(t, dir, "b", "exit 1\n")
		if err := update.Save(developmentStatePath(dir), developmentState{
			Launcher:        oldLauncher,
			Current:         staged,
			RequiresCurrent: true,
		}); err != nil {
			t.Fatal(err)
		}
		_ = interruptDevelopmentCutover(t, dir, oldBuild, staged, next)
		journalPath := managerInstallState(dir).DiagnosticPath()
		var journal map[string]any
		if ok, err := update.Load(journalPath, &journal); !ok || err != nil {
			t.Fatalf("load cutover journal: ok=%v err=%v", ok, err)
		}
		journal["phase"] = upgrade.RecoveryBlocked().String()
		if err := update.Save(journalPath, journal); err != nil {
			t.Fatal(err)
		}
		err := RunDevelopment(t.Context(), dir, newBuild, io.Discard, func(context.Context) error {
			return errors.New("unexpected installed launcher execution")
		})
		if !errors.Is(err, upgrade.ErrInstallState) {
			t.Fatalf("RunDevelopment err = %v, want %v", err, upgrade.ErrInstallState)
		}
		var persisted developmentState
		if ok, loadErr := update.Load(developmentStatePath(dir), &persisted); !ok || loadErr != nil {
			t.Fatalf("load state.json: ok=%v err=%v", ok, loadErr)
		}
		if persisted.Launcher != oldLauncher || !persisted.RequiresCurrent || persisted.Current == nil || *persisted.Current != *staged {
			t.Fatalf("blocked cutover startup mutated state.json: %+v", persisted)
		}
	})

	t.Run("ordinary follow without RequiresCurrent still resets on launcher change", func(t *testing.T) {
		dir := t.TempDir()
		staged := stageFixtureManager(t, dir, "a", probeScript)
		if err := update.Save(developmentStatePath(dir), developmentState{
			Launcher:        oldLauncher,
			Current:         staged,
			RequiresCurrent: false,
		}); err != nil {
			t.Fatal(err)
		}
		var installedRan bool
		if err := RunDevelopment(t.Context(), dir, newBuild, io.Discard, func(context.Context) error {
			installedRan = true
			return nil
		}); err != nil {
			t.Fatalf("RunDevelopment: %v", err)
		}
		if !installedRan {
			t.Fatal("expected upgraded launcher to run in-process when RequiresCurrent is false")
		}
		if _, err := os.Stat(filepath.Join(dir, "seen-launcher")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale worker unexpectedly ran: %v", err)
		}
	})
}
