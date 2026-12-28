package adbnode

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstallAndADBErrorsDoNotLeakHostPaths(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "private-user", "app.apk")
	r := New(filepath.Join(t.TempDir(), "private-user", "adb"))

	res := r.Install(context.Background(), "emulator-5554", missing, true, 5)
	if res.OK || res.Error != "bad_args" {
		t.Fatalf("Install(missing) = %+v, want bad_args", res)
	}
	if strings.Contains(res.Message, missing) || strings.Contains(res.Message, filepath.Dir(missing)) {
		t.Fatalf("Install error leaked host path: %q", res.Message)
	}

	dev := r.Devices(context.Background())
	if dev.OK || dev.Error != "adb_missing" {
		t.Fatalf("Devices with missing adb = %+v, want adb_missing", dev)
	}
	if strings.Contains(dev.Message, r.ADBPath) || strings.Contains(dev.Message, filepath.Dir(r.ADBPath)) {
		t.Fatalf("Devices error leaked host path: %q", dev.Message)
	}

	shot := r.Screenshot(context.Background(), "emulator-5554")
	if shot.OK || shot.Error != "adb_missing" {
		t.Fatalf("Screenshot with missing adb = %+v, want adb_missing", shot)
	}
	if strings.Contains(shot.Message, r.ADBPath) || strings.Contains(shot.Message, filepath.Dir(r.ADBPath)) {
		t.Fatalf("Screenshot error leaked host path: %q", shot.Message)
	}
}

func TestADBStderrErrorRedactsHostPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mock adb script requires POSIX sh")
	}
	fakeHome := filepath.Join(t.TempDir(), "private-home")
	t.Setenv("HOME", fakeHome)
	adb := writeMockADB(t, `echo "cannot open $HOME/secret/adbkey" >&2
exit 1
`)
	r := New(adb)
	res := r.Shell(context.Background(), "emulator-5554", []string{"id"}, 5, 1024)
	if res.OK || res.Error != "exit_nonzero" {
		t.Fatalf("Shell = %+v, want exit_nonzero", res)
	}
	if strings.Contains(res.Message, fakeHome) || strings.Contains(res.Stderr, fakeHome) {
		t.Fatalf("stderr-derived error leaked home path: %q", res.Message)
	}
	if !strings.Contains(res.Message, "~/secret/adbkey") {
		t.Fatalf("expected redacted home path in message, got %q", res.Message)
	}
}

func TestADBStderrErrorRedactsHomeADBBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mock adb script requires POSIX sh")
	}
	fakeHome := filepath.Join(t.TempDir(), "home-user")
	if err := os.MkdirAll(filepath.Join(fakeHome, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	adb := filepath.Join(fakeHome, "bin", "adb")
	if err := os.WriteFile(adb, []byte("#!/bin/sh\necho \"cannot exec $0\" >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", fakeHome)
	r := New(adb)
	res := r.Shell(context.Background(), "emulator-5554", []string{"id"}, 5, 1024)
	if res.OK || res.Error != "exit_nonzero" {
		t.Fatalf("Shell = %+v, want exit_nonzero", res)
	}
	if strings.Contains(res.Message, fakeHome) || strings.Contains(res.Message, "bin/adb") {
		t.Fatalf("adb stderr leaked home binary path: %q", res.Message)
	}
	if !strings.Contains(res.Message, "cannot exec adb") {
		t.Fatalf("expected redacted adb basename in message, got %q", res.Message)
	}
}

func TestInstallStderrErrorRedactsInstallPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mock adb script requires POSIX sh")
	}
	apk := filepath.Join(t.TempDir(), "app.apk")
	if err := os.WriteFile(apk, []byte("PK\x03\x04"), 0o600); err != nil {
		t.Fatal(err)
	}
	adb := writeMockADB(t, `echo "adb: failed to install `+apk+`: Failure [INSTALL_FAILED_INVALID_APK]" >&2
exit 1
`)
	r := New(adb)
	res := r.Install(context.Background(), "emulator-5554", apk, true, 5)
	if res.OK || res.Error != "exit_nonzero" {
		t.Fatalf("Install = %+v, want exit_nonzero", res)
	}
	if strings.Contains(res.Message, apk) || strings.Contains(res.Stderr, apk) {
		t.Fatalf("install stderr leaked host path: %q", res.Message)
	}
	if !strings.Contains(res.Message, "app.apk") {
		t.Fatalf("expected redacted path base in message, got %q", res.Message)
	}
}

func TestInstallStderrErrorRedactsHomeAPKPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mock adb script requires POSIX sh")
	}
	fakeHome := filepath.Join(t.TempDir(), "home-user")
	t.Setenv("HOME", fakeHome)
	builds := filepath.Join(fakeHome, "builds")
	if err := os.MkdirAll(builds, 0o700); err != nil {
		t.Fatal(err)
	}
	apk := filepath.Join(builds, "app.apk")
	if err := os.WriteFile(apk, []byte("PK\x03\x04"), 0o600); err != nil {
		t.Fatal(err)
	}
	adb := writeMockADB(t, `echo "adb: failed to install `+apk+`: Failure [INSTALL_FAILED_INVALID_APK]" >&2
exit 1
`)
	r := New(adb)
	res := r.Install(context.Background(), "emulator-5554", apk, true, 5)
	if res.OK || res.Error != "exit_nonzero" {
		t.Fatalf("Install = %+v, want exit_nonzero", res)
	}
	for _, out := range []string{res.Message, res.Stderr} {
		if strings.Contains(out, fakeHome) || strings.Contains(out, builds) || strings.Contains(out, "builds") {
			t.Fatalf("install stderr leaked home APK path: %q", out)
		}
		if !strings.Contains(out, "app.apk") {
			t.Fatalf("expected redacted basename in %q", out)
		}
	}
}
