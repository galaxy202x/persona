package agy

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestIsNativeDarwinExecutable(t *testing.T) {
	dir := t.TempDir()
	writeFile := func(name string, body []byte, perm os.FileMode) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, perm); err != nil {
			t.Fatal(err)
		}
		return p
	}

	machoMagic := func(magic uint32) []byte {
		var b [8]byte
		binary.BigEndian.PutUint32(b[:4], magic)
		return b[:]
	}
	validPE := make([]byte, 68)
	validPE[0], validPE[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(validPE[60:64], 64)
	copy(validPE[64:68], []byte{'P', 'E', 0, 0})

	// All Mach-O magic formats (32-bit, 64-bit, universal fat, both endiannesses).
	for name, magic := range map[string]uint32{
		"mh_magic_32_be": 0xfeedface,
		"mh_cigam_32_le": 0xcefaedfe,
		"mh_magic_64_be": 0xfeedfacf,
		"mh_cigam_64_le": 0xcffaedfe,
		"fat_magic_32":   0xcafebabe,
		"fat_cigam_32":   0xbebafeca,
		"fat_magic_64":   0xcafebabf,
		"fat_cigam_64":   0xbfbafeca,
	} {
		p := writeFile(name, machoMagic(magic), 0o755)
		if !IsNativeDarwinExecutable(p) {
			t.Errorf("IsNativeDarwinExecutable(%s) = false, want true", name)
		}
	}

	// Non-Mach-O executables, wrapper scripts, and invalid/empty files fail open (false).
	for name, body := range map[string][]byte{
		"shim_sh":          []byte("#!/bin/sh\nexec /opt/agy \"$@\"\n"),
		"shim_env_bash":    []byte("#!/usr/bin/env bash\nexport SSL_CERT_FILE=/tmp/ca.pem\nexec agy \"$@\"\n"),
		"shim_env_python3": []byte("#!/usr/bin/env python3\nimport sys\n"),
		"shim_env_node":    []byte("#!/usr/bin/env node\nconsole.log('ok')\n"),
		"shebang_free":     []byte("exec /usr/local/bin/agy \"$@\"\n"),
		"empty":            {},
		"short_2_bytes":    []byte("#!"),
		"short_3_bytes":    []byte{0xcf, 0xfa, 0xed},
		"elf_binary":       []byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0},
		"pe_binary":        validPE,
	} {
		p := writeFile(name, body, 0o755)
		if IsNativeDarwinExecutable(p) {
			t.Errorf("IsNativeDarwinExecutable(%s) = true, want false", name)
		}
	}

	// Empty, whitespace, missing, and directory paths fail open.
	if IsNativeDarwinExecutable("") || IsNativeDarwinExecutable("   ") ||
		IsNativeDarwinExecutable(filepath.Join(dir, "does-not-exist")) ||
		IsNativeDarwinExecutable(dir) {
		t.Fatal("empty, missing, and directory paths must return false")
	}

	// Relative binary path works without PATH lookup.
	relMachO := writeFile("rel/agy", machoMagic(0xcffaedfe), 0o755)
	relShim := writeFile("rel/agy-shim", []byte("#!/bin/sh\necho ok\n"), 0o755)
	t.Chdir(dir)
	if !IsNativeDarwinExecutable(filepath.Join(".", "rel", "agy")) {
		t.Fatalf("relative Mach-O path %s should return true", relMachO)
	}
	if IsNativeDarwinExecutable(filepath.Join(".", "rel", "agy-shim")) {
		t.Fatalf("relative shim path %s should return false", relShim)
	}

	// Symlink and symlink-chain resolution for Mach-O, shim, broken symlink, and loop.
	if runtime.GOOS != "windows" {
		realMachO := writeFile("real/agy-macho", machoMagic(0xcffaedfe), 0o755)
		linkMachO1 := filepath.Join(dir, "link-macho-1")
		linkMachO2 := filepath.Join(dir, "link-macho-2")
		if err := os.Symlink(realMachO, linkMachO1); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(linkMachO1, linkMachO2); err != nil {
			t.Fatal(err)
		}
		if !IsNativeDarwinExecutable(linkMachO1) || !IsNativeDarwinExecutable(linkMachO2) {
			t.Fatal("symlink and symlink chain to Mach-O binary must return true")
		}

		realShim := writeFile("real/agy-shim.sh", []byte("#!/bin/sh\nexec real \"$@\"\n"), 0o755)
		linkShim1 := filepath.Join(dir, "link-shim-1")
		linkShim2 := filepath.Join(dir, "link-shim-2")
		if err := os.Symlink(realShim, linkShim1); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(linkShim1, linkShim2); err != nil {
			t.Fatal(err)
		}
		if IsNativeDarwinExecutable(linkShim1) || IsNativeDarwinExecutable(linkShim2) {
			t.Fatal("symlink and symlink chain to shim script must return false")
		}

		broken := filepath.Join(dir, "broken-link")
		if err := os.Symlink(filepath.Join(dir, "missing-target"), broken); err != nil {
			t.Fatal(err)
		}
		if IsNativeDarwinExecutable(broken) {
			t.Fatal("broken symlink must return false")
		}

		loopA := filepath.Join(dir, "loop-a")
		loopB := filepath.Join(dir, "loop-b")
		if err := os.Symlink(loopB, loopA); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(loopA, loopB); err != nil {
			t.Fatal(err)
		}
		if IsNativeDarwinExecutable(loopA) {
			t.Fatal("symlink loop must return false")
		}

		// Unreadable Mach-O file fails open (skip when root bypasses permission bits).
		if os.Geteuid() != 0 {
			unreadable := writeFile("unreadable-macho", machoMagic(0xcffaedfe), 0o000)
			t.Cleanup(func() { _ = os.Chmod(unreadable, 0o600) })
			if IsNativeDarwinExecutable(unreadable) {
				t.Fatal("unreadable file must fail open (return false)")
			}
		}

		// Bare name lookup via PATH resolves Mach-O vs shim vs missing.
		machoBinDir := filepath.Join(dir, "path-macho")
		writeFile("path-macho/agy", machoMagic(0xcffaedfe), 0o755)
		t.Setenv("PATH", machoBinDir)
		if !IsNativeDarwinExecutable("agy") {
			t.Fatal("bare name lookup for Mach-O on PATH must return true")
		}

		shimBinDir := filepath.Join(dir, "path-shim")
		writeFile("path-shim/agy", []byte("#!/bin/sh\necho ok\n"), 0o755)
		t.Setenv("PATH", shimBinDir)
		if IsNativeDarwinExecutable("agy") {
			t.Fatal("bare name lookup for shim script on PATH must return false")
		}

		t.Setenv("PATH", filepath.Join(dir, "empty-path"))
		if IsNativeDarwinExecutable("agy") {
			t.Fatal("bare name missing from PATH must return false")
		}
	}
}

func TestNativeNotLoggedInDarwinShimAndBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable PATH semantics")
	}
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")

	machoBytes := []byte{0xcf, 0xfa, 0xed, 0xfe, 0x00, 0x00, 0x00, 0x00}
	shimBytes := []byte("#!/usr/bin/env bash\nexport SSL_CERT_FILE=/tmp/gw.pem\nexec /opt/agy \"$@\"\n")
	keychainNone := func() string { return "keychain:none" }
	keychainValid := func() string { return "keychain:20261228000000Z:20261228010000Z" }

	makeBinDir := func(t *testing.T, write func(binDir string)) string {
		t.Helper()
		binDir := filepath.Join(t.TempDir(), "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		write(binDir)
		return binDir
	}

	home := t.TempDir()

	t.Run("shim_script_fails_open", func(t *testing.T) {
		binDir := makeBinDir(t, func(d string) {
			if err := os.WriteFile(filepath.Join(d, "agy"), shimBytes, 0o755); err != nil {
				t.Fatal(err)
			}
		})
		t.Setenv("PATH", binDir)
		if NativeNotLoggedIn(home, "", true, "darwin", keychainNone) {
			t.Fatal("macOS shebang shim must fail open (return false)")
		}
	})

	t.Run("symlink_to_shim_fails_open", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "agy-gateway.sh")
		if err := os.WriteFile(target, shimBytes, 0o755); err != nil {
			t.Fatal(err)
		}
		binDir := makeBinDir(t, func(d string) {
			if err := os.Symlink(target, filepath.Join(d, "agy")); err != nil {
				t.Fatal(err)
			}
		})
		t.Setenv("PATH", binDir)
		if NativeNotLoggedIn(home, "", true, "darwin", keychainNone) {
			t.Fatal("macOS symlink to shim script must fail open (return false)")
		}
	})

	t.Run("native_macho_short_circuits", func(t *testing.T) {
		binDir := makeBinDir(t, func(d string) {
			if err := os.WriteFile(filepath.Join(d, "agy"), machoBytes, 0o755); err != nil {
				t.Fatal(err)
			}
		})
		t.Setenv("PATH", binDir)
		if !NativeNotLoggedIn(home, "", true, "darwin", keychainNone) {
			t.Fatal("macOS native Mach-O binary with no token and keychain:none must short-circuit (return true)")
		}
		if NativeNotLoggedIn(home, "", false, "darwin", keychainNone) {
			t.Fatal("unverified launcher snapshot (e.g. shell function/alias override) must fail open")
		}
		if NativeNotLoggedIn(home, "", true, "darwin", keychainValid) {
			t.Fatal("macOS native Mach-O binary with valid keychain item must return false")
		}
		if NativeNotLoggedIn(home, "", true, "darwin", nil) {
			t.Fatal("nil keychain callback must fail open (return false)")
		}
		if NativeNotLoggedIn(home, "", true, "linux", keychainNone) || NativeNotLoggedIn(home, "", true, "windows", keychainNone) {
			t.Fatal("Linux and Windows must continue to fail open (#19638)")
		}
	})

	t.Run("shell_rc_override_fails_open", func(t *testing.T) {
		rcHome := t.TempDir()
		t.Setenv("ZDOTDIR", "")
		if err := os.WriteFile(filepath.Join(rcHome, ".zshrc"), []byte("export AGY_ACCOUNT=gateway\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		binDir := makeBinDir(t, func(d string) {
			if err := os.WriteFile(filepath.Join(d, "agy"), machoBytes, 0o755); err != nil {
				t.Fatal(err)
			}
		})
		t.Setenv("PATH", binDir)
		if NativeNotLoggedIn(rcHome, "", true, "darwin", keychainNone) {
			t.Fatal("shell RC overriding AGY account must fail open")
		}
	})

	t.Run("symlink_chain_to_native_macho_short_circuits", func(t *testing.T) {
		realDir := t.TempDir()
		realBin := filepath.Join(realDir, "agy-real")
		if err := os.WriteFile(realBin, machoBytes, 0o755); err != nil {
			t.Fatal(err)
		}
		midLink := filepath.Join(realDir, "agy-mid")
		if err := os.Symlink(realBin, midLink); err != nil {
			t.Fatal(err)
		}
		binDir := makeBinDir(t, func(d string) {
			if err := os.Symlink(midLink, filepath.Join(d, "agy")); err != nil {
				t.Fatal(err)
			}
		})
		t.Setenv("PATH", binDir)
		if !NativeNotLoggedIn(home, "", true, "darwin", keychainNone) {
			t.Fatal("macOS symlink chain to native Mach-O binary must short-circuit (return true)")
		}
	})

	t.Run("missing_from_path_fails_open", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		if NativeNotLoggedIn(home, "", true, "darwin", keychainNone) {
			t.Fatal("unresolved agy on PATH must fail open (return false)")
		}
	})

	t.Run("cached_bin_and_snapshot_precedence", func(t *testing.T) {
		machoPath := filepath.Join(t.TempDir(), "agy-native")
		if err := os.WriteFile(machoPath, machoBytes, 0o755); err != nil {
			t.Fatal(err)
		}
		shimPath := filepath.Join(t.TempDir(), "agy-shim")
		if err := os.WriteFile(shimPath, shimBytes, 0o755); err != nil {
			t.Fatal(err)
		}

		// LaunchAgent case: empty PATH, but login-shell cachedBin is native Mach-O -> still short-circuits.
		t.Setenv("PATH", t.TempDir())
		if !NativeNotLoggedIn(home, machoPath, true, "darwin", keychainNone) {
			t.Fatal("cached native Mach-O binary with empty PATH should short-circuit")
		}

		// Login-shell cachedBin is a shim even if process PATH has native Mach-O -> fails open.
		machoBinDir := makeBinDir(t, func(d string) {
			if err := os.WriteFile(filepath.Join(d, "agy"), machoBytes, 0o755); err != nil {
				t.Fatal(err)
			}
		})
		t.Setenv("PATH", machoBinDir)
		if NativeNotLoggedIn(home, shimPath, true, "darwin", keychainNone) {
			t.Fatal("cached shim binary must fail open even when process PATH has native Mach-O")
		}
		if NativeNotLoggedIn(home, machoPath, false, "darwin", keychainNone) {
			t.Fatal("shell function/alias override must fail open even when cachedBin and PATH are native Mach-O")
		}
	})

	t.Run("api_key_and_token_files_allow_probe", func(t *testing.T) {
		binDir := makeBinDir(t, func(d string) {
			if err := os.WriteFile(filepath.Join(d, "agy"), machoBytes, 0o755); err != nil {
				t.Fatal(err)
			}
		})
		t.Setenv("PATH", binDir)

		t.Run("gemini_api_key", func(t *testing.T) {
			t.Setenv("GEMINI_API_KEY", "k")
			if NativeNotLoggedIn(home, "", true, "darwin", keychainNone) {
				t.Fatal("GEMINI_API_KEY must prevent short-circuit")
			}
		})
		t.Run("google_api_key", func(t *testing.T) {
			t.Setenv("GOOGLE_API_KEY", "k")
			if NativeNotLoggedIn(home, "", true, "darwin", keychainNone) {
				t.Fatal("GOOGLE_API_KEY must prevent short-circuit")
			}
		})
		t.Run("legacy_and_unified_token_files", func(t *testing.T) {
			cfgDir := t.TempDir()
			t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", cfgDir)
			if !NativeNotLoggedIn(home, "", true, "darwin", keychainNone) {
				t.Fatal("empty config dir + native Mach-O + keychain:none must short-circuit")
			}
			legacyPath := filepath.Join(cfgDir, LegacyTokenFile)
			if err := os.WriteFile(legacyPath, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if !NativeNotLoggedIn(home, "", true, "darwin", keychainNone) {
				t.Fatal("zero-byte legacy token file + keychain:none must still short-circuit")
			}
			if err := os.WriteFile(legacyPath, []byte("token"), 0o600); err != nil {
				t.Fatal(err)
			}
			if NativeNotLoggedIn(home, "", true, "darwin", keychainNone) {
				t.Fatal("non-empty legacy token file must allow probe")
			}
			_ = os.Remove(legacyPath)
			if err := os.WriteFile(filepath.Join(cfgDir, UnifiedSessionFile), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cfgDir, UnifiedTokenFile), []byte("unified"), 0o600); err != nil {
				t.Fatal(err)
			}
			if NativeNotLoggedIn(home, "", true, "darwin", keychainNone) {
				t.Fatal("non-empty unified token file pair must allow probe")
			}
		})
	})
}
