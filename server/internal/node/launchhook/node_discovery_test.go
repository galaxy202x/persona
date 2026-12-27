package launchhook_test

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/launchhook"
)

func writeExecutable(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// Moved verbatim from the node root's launcher_nodejs_test.go (#33387,
// W10-1b5): the assertion and fixture are unchanged; only the package and
// qualifier changed.
func TestLauncherNodeDirUsesResolvedNPMPrefix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix npm launcher")
	}
	home := t.TempDir()
	prefix := filepath.Join(home, "node-install")
	script := writeExecutable(t, filepath.Join(prefix, "lib", "node_modules", "fixture", "cli.js"), "#!/usr/bin/env node\n")
	matched := filepath.Dir(writeExecutable(t, filepath.Join(prefix, "bin", "node"), "#!/bin/sh\n"))
	other := filepath.Dir(writeExecutable(t, filepath.Join(home, ".local", "bin", "node"), "#!/bin/sh\n"))
	launcher := filepath.Join(other, "claude")
	if err := os.Symlink(script, launcher); err != nil {
		t.Fatal(err)
	}
	matched, err := filepath.EvalSymlinks(matched)
	if err != nil {
		t.Fatal(err)
	}
	if dir, needsNode := launchhook.LauncherNodeDir(launcher); !needsNode || dir != matched {
		t.Fatalf("launcher needs Node: %t, matching bin: %q, want %q", needsNode, dir, matched)
	}
}

func TestFnmNodePathsHandlesGlobMetaInHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "user[1]")
	fnmDir := filepath.Join(home, "custom[fnm]")
	t.Setenv("FNM_DIR", fnmDir)
	t.Setenv("XDG_DATA_HOME", "")

	relBin := filepath.Join("installation", "bin", "node")
	if runtime.GOOS == "windows" {
		relBin = filepath.Join("installation", "node.exe")
	}
	v9 := writeExecutable(t, filepath.Join(fnmDir, "node-versions", "v9.11.2", relBin), "#!/bin/sh\n")
	v22Old := writeExecutable(t, filepath.Join(fnmDir, "node-versions", "v22.9.0", relBin), "#!/bin/sh\n")
	v22New := writeExecutable(t, filepath.Join(fnmDir, "node-versions", "v22.15.0", relBin), "#!/bin/sh\n")

	got := launchhook.FnmNodePaths(home)
	want := []string{v22New, v22Old, v9}
	if !slices.Equal(got, want) {
		t.Fatalf("FnmNodePaths(glob meta) = %v, want %v", got, want)
	}
}

func TestNvmBinPathsSemverAndGlobMeta(t *testing.T) {
	versionsDir := filepath.Join(t.TempDir(), "nvm[1]", "versions", "node")
	v9 := writeExecutable(t, filepath.Join(versionsDir, "v9.11.2", "bin", "codex"), "#!/bin/sh\n")
	v22Old := writeExecutable(t, filepath.Join(versionsDir, "v22.9.0", "bin", "codex"), "#!/bin/sh\n")
	v22New := writeExecutable(t, filepath.Join(versionsDir, "v22.15.0", "bin", "codex"), "#!/bin/sh\n")
	_ = writeExecutable(t, filepath.Join(versionsDir, ".hidden", "bin", "codex"), "#!/bin/sh\n")

	got := launchhook.NvmBinPaths(versionsDir, "codex")
	want := []string{v22New, v22Old, v9}
	if !slices.Equal(got, want) {
		t.Fatalf("NvmBinPaths = %v, want %v", got, want)
	}
}
