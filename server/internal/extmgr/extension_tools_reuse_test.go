package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
)

// TestReusedToolsUsableAtStart (#31218): install recorded that an extension reuses the machine's program; a start
// checks it again and, when the program is gone or (in a Linux sandbox) the sandbox does not show it, refuses with the
// owner's words naming the program and the path, in every language. Legacy machine-<name> records migrate into
// machine-tools/ on Load, and clean-restore startups recreate absent machine-tools links automatically.
func TestReusedToolsUsableAtStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tools are links")
	}
	h, _ := extensionTestHub(t)
	ps := h.extensions
	const id, version = "example-tools", "1.0.0"
	machine := filepath.Join(t.TempDir(), "node")
	if err := os.WriteFile(machine, []byte("#!/bin/sh\necho v24.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	machine, _ = filepath.EvalSymlinks(machine)
	legacyDir := filepath.Join(ps.reg.ToolsDir(id), "machine-node")
	bin := filepath.Join(legacyDir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(machine, filepath.Join(bin, "node")); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal([]extension.ResolvedTool{{Name: "node", Version: "24.0.0", Reused: true, Bin: bin, Path: machine}})
	versions := filepath.Join(ps.reg.ToolsDir(id), "versions")
	if err := os.MkdirAll(versions, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(versions, version+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	// Load migrates legacy tools/<id>/machine-node into machine-tools/<id>/... and removes the legacy dir.
	if err := ps.reg.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("legacy machine-node dir not removed on Load: %v", err)
	}
	old := reusedToolReachable
	t.Cleanup(func() { reusedToolReachable = old })
	reusedToolReachable = sandbox.ToolReachable // a temporary directory is outside the system directories anywhere

	if err := ps.reusedToolsUsable(id, version, false); err != nil {
		t.Fatalf("outside a sandbox the program still runs: %v", err)
	}
	// Clean restore omits extensions/machine-tools/: manager startup recreates the link when the program is usable.
	if err := os.RemoveAll(ps.reg.MachineToolsDir(id)); err != nil {
		t.Fatal(err)
	}
	if err := ps.reusedToolsUsable(id, version, false); err != nil {
		t.Fatalf("clean-restore startup should recreate missing machine-tools link: %v", err)
	}
	tools := ps.reg.Tools(id, version)
	if len(tools) != 1 {
		t.Fatalf("tools = %+v", tools)
	}
	if target, err := os.Readlink(filepath.Join(tools[0].Bin, "node")); err != nil || target != machine {
		t.Fatalf("recreated link = %q (%v), want %q", target, err, machine)
	}
	refused := func(inSandbox bool, key string) {
		t.Helper()
		err := ps.reusedToolsUsable(id, version, inSandbox)
		m, ok := errors.AsType[*i18n.Message](err)
		if !ok || m.Key != key {
			t.Fatalf("want %s, got %v", key, err)
		}
		for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			if text := m.Text(l); !strings.Contains(text, "node") || !strings.Contains(text, machine) || strings.Contains(text, "{") {
				t.Errorf("%s: %q", l, text)
			}
		}
	}
	refused(true, "extension-status.tool_outside_sandbox")
	if err := os.Remove(machine); err != nil {
		t.Fatal(err)
	}
	refused(false, "extension-status.tool_gone")
}

func TestAttachExtensionsDefersReusedToolMigrationWhileUpgradeUnconfirmed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tools are links")
	}
	machine := filepath.Join(t.TempDir(), "node")
	if err := os.WriteFile(machine, []byte("#!/bin/sh\necho v24.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	machine, _ = filepath.EvalSymlinks(machine)

	build := update.Build{Version: "web-dev-aaaaaaaaaaaa-202612250100", Commit: strings.Repeat("a", 40), Number: 202612250100}
	writePromotedState := func(t *testing.T, devDir string) {
		t.Helper()
		state := map[string]any{
			"current": map[string]any{
				"target": map[string]any{
					"commit":  build.Commit,
					"version": build.Version,
					"build":   build.Number,
				},
			},
		}
		if err := update.Save(filepath.Join(devDir, "state.json"), state); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name     string
		subdir   string
		setup    func(t *testing.T, home, mgrDir string) (cleanup func())
		wantHold bool
	}{
		{
			name: "hub pending.json",
			setup: func(t *testing.T, home, _ string) func() {
				p := update.PendingPath(filepath.Join(home, "update"))
				if err := update.Save(p, update.Pending{ToBuild: build.Number}); err != nil {
					t.Fatal(err)
				}
				return func() { _ = os.Remove(p) }
			},
			wantHold: true,
		},
		{
			name: "confirmed ordinary hub update that is not finished",
			setup: func(t *testing.T, home, _ string) func() {
				dir := filepath.Join(home, "update")
				p := update.Pending{ToBuild: build.Number, InstallComplete: true}
				if err := update.Save(update.DevelopmentAdoptionPath(dir), p); err != nil {
					t.Fatal(err)
				}
				return func() { _ = update.ClearAdoption(dir, p) }
			},
			wantHold: true,
		},
		{
			name:   "parent hub adopting.json for managers/assistant",
			subdir: filepath.Join("managers", "assistant"),
			setup: func(t *testing.T, home, _ string) func() {
				p := update.DevelopmentAdoptionPath(filepath.Join(home, "update"))
				if err := update.Save(p, update.Pending{ToBuild: build.Number}); err != nil {
					t.Fatal(err)
				}
				return func() { _ = os.Remove(p) }
			},
			wantHold: true,
		},
		{
			name:   "standalone manager launchd active marker",
			subdir: filepath.Join("managers", "solo"),
			setup: func(t *testing.T, _, mgrDir string) func() {
				p := filepath.Join(mgrDir, ".manager-update-active.json")
				if err := os.WriteFile(p, []byte(`{}`), 0o600); err != nil {
					t.Fatal(err)
				}
				return func() { _ = os.Remove(p) }
			},
			wantHold: true,
		},
		{
			name:   "unpromoted development manager worker trial",
			subdir: filepath.Join("managers", "dev"),
			setup: func(t *testing.T, _, mgrDir string) func() {
				work := filepath.Join(mgrDir, "update", "development-manager", "worker-1")
				if err := os.MkdirAll(work, 0o700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PERSONA_DEVELOPMENT_MANAGER_WORKER", work)
				t.Setenv("PERSONA_MANAGER_UPDATE_REUSED_TOOL_ROLLBACK", "1")
				return func() {
					t.Setenv("PERSONA_DEVELOPMENT_MANAGER_WORKER", "")
					t.Setenv("PERSONA_MANAGER_UPDATE_REUSED_TOOL_ROLLBACK", "")
				}
			},
			wantHold: true,
		},
		{
			name: "built-in assistant service worker trial under managers/assistant",
			setup: func(t *testing.T, home, _ string) func() {
				work := filepath.Join(home, "managers", "assistant", "update", "development-manager", "worker-builtin")
				if err := os.MkdirAll(work, 0o700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PERSONA_DEVELOPMENT_MANAGER_WORKER", work)
				t.Setenv("PERSONA_MANAGER_UPDATE_REUSED_TOOL_ROLLBACK", "1")
				return func() {
					t.Setenv("PERSONA_DEVELOPMENT_MANAGER_WORKER", "")
					t.Setenv("PERSONA_MANAGER_UPDATE_REUSED_TOOL_ROLLBACK", "")
				}
			},
			wantHold: true,
		},
		{
			name:   "promoted worker under N-1 supervisor without rollback capability",
			subdir: filepath.Join("managers", "dev-old-sup"),
			setup: func(t *testing.T, _, mgrDir string) func() {
				devDir := filepath.Join(mgrDir, "update", "development-manager")
				work := filepath.Join(devDir, "worker-old")
				if err := os.MkdirAll(work, 0o700); err != nil {
					t.Fatal(err)
				}
				writePromotedState(t, devDir)
				t.Setenv("PERSONA_DEVELOPMENT_MANAGER_WORKER", work)
				t.Setenv("PERSONA_MANAGER_UPDATE_REUSED_TOOL_ROLLBACK", "")
				return func() { t.Setenv("PERSONA_DEVELOPMENT_MANAGER_WORKER", "") }
			},
			wantHold: true,
		},
		{
			name:   "promoted worker under rollback-capable supervisor",
			subdir: filepath.Join("managers", "dev-promoted"),
			setup: func(t *testing.T, _, mgrDir string) func() {
				devDir := filepath.Join(mgrDir, "update", "development-manager")
				work := filepath.Join(devDir, "worker-2")
				if err := os.MkdirAll(work, 0o700); err != nil {
					t.Fatal(err)
				}
				writePromotedState(t, devDir)
				t.Setenv("PERSONA_DEVELOPMENT_MANAGER_WORKER", work)
				t.Setenv("PERSONA_MANAGER_UPDATE_REUSED_TOOL_ROLLBACK", "1")
				return func() {
					t.Setenv("PERSONA_DEVELOPMENT_MANAGER_WORKER", "")
					t.Setenv("PERSONA_MANAGER_UPDATE_REUSED_TOOL_ROLLBACK", "")
				}
			},
			wantHold: false,
		},
	}

	attachOnce := func(t *testing.T, mgrDir string) *Manager {
		t.Helper()
		h, _ := extensionTestHub(t)
		h.cfg.dir = mgrDir
		h.build = build
		h.extensions = newExtensionsWith(mgrDir, nil, h.logf, h)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		h.attachExtensions(ctx)
		return h
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			mgrDir := home
			if tc.subdir != "" {
				mgrDir = filepath.Join(home, tc.subdir)
				if err := os.MkdirAll(mgrDir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			const id, version = "example-tools", "1.0.0"
			extRoot := filepath.Join(mgrDir, "extensions")
			legacyDir := filepath.Join(extRoot, "tools", id, "machine-node")
			legacyBin := filepath.Join(legacyDir, "bin")
			if err := os.MkdirAll(legacyBin, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(machine, filepath.Join(legacyBin, "node")); err != nil {
				t.Fatal(err)
			}
			versions := filepath.Join(extRoot, "tools", id, "versions")
			if err := os.MkdirAll(versions, 0o755); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal([]extension.ResolvedTool{{Name: "node", Version: "24.0.0", Reused: true, Bin: legacyBin, Path: machine}})
			if err := os.WriteFile(filepath.Join(versions, version+".json"), raw, 0o644); err != nil {
				t.Fatal(err)
			}

			cleanup := tc.setup(t, home, mgrDir)
			h1 := attachOnce(t, mgrDir)

			tools := h1.extensions.reg.Tools(id, version)
			if len(tools) != 1 {
				t.Fatalf("tools = %+v", tools)
			}
			if tc.wantHold {
				if tools[0].Bin != legacyBin {
					t.Fatalf("expected migration deferred at %s, got %s", legacyBin, tools[0].Bin)
				}
				if _, err := os.Lstat(filepath.Join(legacyBin, "node")); err != nil {
					t.Fatalf("legacy symlink missing while deferred: %v", err)
				}
				if err := h1.extensions.reusedToolsUsable(id, version, false); err != nil {
					t.Fatalf("deferred legacy reused tool should remain usable: %v", err)
				}
				// Clearing the unconfirmed marker allows a fresh attachExtensions (or graceful stop) to migrate cleanly.
				cleanup()
				h2 := attachOnce(t, mgrDir)
				tools = h2.extensions.reg.Tools(id, version)
				if len(tools) != 1 || tools[0].Bin == legacyBin {
					t.Fatalf("expected migration after marker cleared, got %+v", tools)
				}
				if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
					t.Fatalf("legacy dir left behind after confirmed load: %v", err)
				}
			} else {
				if tools[0].Bin == legacyBin {
					t.Fatalf("promoted worker should migrate legacy bin, still %s", tools[0].Bin)
				}
				if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
					t.Fatalf("legacy dir left behind on promoted worker: %v", err)
				}
			}
		})
	}

	t.Run("stopExtensions migrates deferred legacy links once confirmed", func(t *testing.T) {
		home := t.TempDir()
		const id, version = "example-tools", "1.0.0"
		extRoot := filepath.Join(home, "extensions")
		legacyDir := filepath.Join(extRoot, "tools", id, "machine-node")
		legacyBin := filepath.Join(legacyDir, "bin")
		if err := os.MkdirAll(legacyBin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(machine, filepath.Join(legacyBin, "node")); err != nil {
			t.Fatal(err)
		}
		versions := filepath.Join(extRoot, "tools", id, "versions")
		if err := os.MkdirAll(versions, 0o755); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal([]extension.ResolvedTool{{Name: "node", Version: "24.0.0", Reused: true, Bin: legacyBin, Path: machine}})
		if err := os.WriteFile(filepath.Join(versions, version+".json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		pending := update.PendingPath(filepath.Join(home, "update"))
		if err := update.Save(pending, update.Pending{ToBuild: build.Number}); err != nil {
			t.Fatal(err)
		}

		h := attachOnce(t, home)
		if got := h.extensions.reg.Tools(id, version); len(got) != 1 || got[0].Bin != legacyBin {
			t.Fatalf("expected deferred legacy bin, got %+v", got)
		}
		// During rollback shutdown, pending.json was removed and rolledback.json written: stopExtensions must NOT migrate.
		_ = os.Remove(pending)
		rolledBack := update.RolledBackPath(filepath.Join(home, "update"))
		if err := update.Save(rolledBack, update.RolledBack{ToBuild: build.Number}); err != nil {
			t.Fatal(err)
		}
		h.stopExtensions()
		if got := h.extensions.reg.Tools(id, version); len(got) != 1 || got[0].Bin != legacyBin {
			t.Fatalf("stopExtensions must not migrate while rolledback.json is present, got %+v", got)
		}
		if _, err := os.Lstat(filepath.Join(legacyBin, "node")); err != nil {
			t.Fatalf("legacy symlink lost during rollback stopExtensions: %v", err)
		}
		// Once confirmed (no pending.json and no rolledback.json), graceful stop migrates deferred legacy links cleanly.
		_ = os.Remove(rolledBack)
		h.stopExtensions()
		if got := h.extensions.reg.Tools(id, version); len(got) != 1 || got[0].Bin == legacyBin {
			t.Fatalf("stopExtensions should migrate deferred legacy links once confirmed, got %+v", got)
		}
		if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
			t.Fatalf("legacy dir still present after graceful stop: %v", err)
		}
	})
}
