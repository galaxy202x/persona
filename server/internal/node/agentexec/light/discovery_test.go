package light

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func writeFakeExec(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestFindKiroExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable mode fixture")
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	sysDir := filepath.Join(dir, "sys")
	localBin := filepath.Join(home, ".local", "bin", "kiro-cli")
	sysBin := filepath.Join(sysDir, "kiro-cli")
	envBin := filepath.Join(dir, "custom-kiro")
	altBin := filepath.Join(dir, "alt-kiro")
	for _, p := range []string{localBin, sysBin, envBin, altBin} {
		writeFakeExec(t, p)
	}

	t.Setenv("PATH", filepath.Join(dir, "empty-path"))
	t.Setenv("PERSONA_KIRO_BIN", envBin)
	t.Setenv("KIRO_BIN", altBin)
	if got := FindKiroExecutable([]string{sysDir}, home); got != envBin {
		t.Fatalf("PERSONA_KIRO_BIN: got %q, want %q", got, envBin)
	}
	t.Setenv("PERSONA_KIRO_BIN", "")
	if got := FindKiroExecutable([]string{sysDir}, home); got != altBin {
		t.Fatalf("KIRO_BIN: got %q, want %q", got, altBin)
	}
	t.Setenv("KIRO_BIN", "")
	if got := FindKiroExecutable([]string{sysDir}, home); got != localBin {
		t.Fatalf("~/.local/bin/kiro-cli: got %q, want %q", got, localBin)
	}
	if err := os.Remove(localBin); err != nil {
		t.Fatal(err)
	}
	if got := FindKiroExecutable([]string{sysDir}, home); got != sysBin {
		t.Fatalf("systemDir: got %q, want %q", got, sysBin)
	}
	if got := FindKiroExecutable([]string{filepath.Join(dir, "none")}, filepath.Join(dir, "nohome")); got != "" {
		t.Fatalf("missing binary: got %q, want empty", got)
	}
}

func TestFindOpencodeExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable mode fixture")
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	sysDir := filepath.Join(dir, "sys")
	localBin := filepath.Join(home, ".local", "bin", "opencode")
	nvmOld := filepath.Join(home, ".nvm", "versions", "node", "v20.1.0", "bin", "opencode")
	nvmNew := filepath.Join(home, ".nvm", "versions", "node", "v22.5.0", "bin", "opencode")
	envBin := filepath.Join(dir, "custom-opencode")
	altBin := filepath.Join(dir, "alt-opencode")
	for _, p := range []string{localBin, nvmOld, nvmNew, envBin, altBin} {
		writeFakeExec(t, p)
	}

	t.Setenv("PATH", filepath.Join(dir, "empty-path"))
	t.Setenv("PERSONA_OPENCODE_BIN", envBin)
	t.Setenv("OPENCODE_BIN", altBin)
	if got := FindOpencodeExecutable([]string{sysDir}, home); got != envBin {
		t.Fatalf("PERSONA_OPENCODE_BIN: got %q, want %q", got, envBin)
	}
	t.Setenv("PERSONA_OPENCODE_BIN", "")
	if got := FindOpencodeExecutable([]string{sysDir}, home); got != altBin {
		t.Fatalf("OPENCODE_BIN: got %q, want %q", got, altBin)
	}
	t.Setenv("OPENCODE_BIN", "")
	if got := FindOpencodeExecutable([]string{sysDir}, home); got != localBin {
		t.Fatalf("~/.local/bin/opencode: got %q, want %q", got, localBin)
	}
	if err := os.Remove(localBin); err != nil {
		t.Fatal(err)
	}
	if got := FindOpencodeExecutable([]string{sysDir}, home); got != nvmNew {
		t.Fatalf("newest nvm version: got %q, want %q", got, nvmNew)
	}
}

func TestFindOpencodeExecutableNvmSemverAndGlobMeta(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable mode fixture")
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "home[1]")
	v9 := filepath.Join(home, ".nvm", "versions", "node", "v9.11.2", "bin", "opencode")
	v22Old := filepath.Join(home, ".nvm", "versions", "node", "v22.9.0", "bin", "opencode")
	v22New := filepath.Join(home, ".nvm", "versions", "node", "v22.15.0", "bin", "opencode")
	for _, p := range []string{v9, v22Old, v22New} {
		writeFakeExec(t, p)
	}
	t.Setenv("PATH", filepath.Join(dir, "empty-path"))
	t.Setenv("PERSONA_OPENCODE_BIN", "")
	t.Setenv("OPENCODE_BIN", "")
	if got := FindOpencodeExecutable(nil, home); got != v22New {
		t.Fatalf("FindOpencodeExecutable(semver + glob meta) = %q, want %q", got, v22New)
	}
}

func TestBridgeDisabled(t *testing.T) {
	for _, v := range []string{"0", "false", "no", "off", " FALSE ", " Off "} {
		t.Setenv("PERSONA_TEST_SWITCH", v)
		if !BridgeDisabled("PERSONA_TEST_SWITCH") {
			t.Errorf("BridgeDisabled(%q) = false, want true", v)
		}
	}
	for _, v := range []string{"", "1", "true", "yes", "on"} {
		t.Setenv("PERSONA_TEST_SWITCH", v)
		if BridgeDisabled("PERSONA_TEST_SWITCH") {
			t.Errorf("BridgeDisabled(%q) = true, want false", v)
		}
	}
}
