package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScreenshotSaveDirPrefersDataDir(t *testing.T) {
	root := t.TempDir()
	got, err := screenshotSaveDir(root)
	if err != nil {
		t.Fatalf("screenshotSaveDir: %v", err)
	}
	if want := filepath.Join(root, "screenshots"); got != want {
		t.Fatalf("data dir path = %q, want %q", got, want)
	}
}

func TestScreenshotSaveDirFallbackIsPrivateCache(t *testing.T) {
	cacheRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheRoot)
	t.Setenv("HOME", cacheRoot)
	t.Setenv("LocalAppData", cacheRoot)

	// os.UserCacheDir honours XDG_CACHE_HOME on Linux, HOME/Library/Caches on
	// macOS and LocalAppData on Windows; derive the expectation the same way
	// production code does instead of hard-coding a platform prefix.
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatalf("UserCacheDir: %v", err)
	}
	want := filepath.Join(cacheDir, "persona-phone", "screenshots")

	got, err := screenshotSaveDir("  ")
	if err != nil {
		t.Fatalf("screenshotSaveDir: %v", err)
	}
	if got != want {
		t.Fatalf("fallback dir = %q, want %q", got, want)
	}
	legacy := filepath.Join(os.TempDir(), "persona-phone-screenshots")
	if strings.HasPrefix(got, legacy) {
		t.Fatalf("fallback still uses the legacy shared path %q", legacy)
	}
}

func TestFormatScreenshotCaptureWritesUnderDataDir(t *testing.T) {
	root := t.TempDir()
	obs := screenObserveResponse{
		Screenshot: &screenScreenshot{
			MimeType:   "image/png",
			DataBase64: base64.StdEncoding.EncodeToString([]byte("not-a-real-png")),
		},
	}
	report, err := formatScreenshotCapture(deviceEntry{}, obs, root)
	if err != nil {
		t.Fatalf("formatScreenshotCapture: %v", err)
	}
	wantDir := filepath.Join(root, "screenshots")
	if !strings.Contains(report, wantDir) {
		t.Fatalf("report does not mention %s:\n%s", wantDir, report)
	}
	entries, err := os.ReadDir(wantDir)
	if err != nil {
		t.Fatalf("screenshot dir missing: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected one screenshot, got %d", len(entries))
	}
	fi, err := os.Stat(filepath.Join(wantDir, entries[0].Name()))
	if err != nil {
		t.Fatalf("stat screenshot: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("screenshot mode = %o, want 0600", fi.Mode().Perm())
	}
}

func TestFormatScreenshotCaptureFallbackUsesPrivateCache(t *testing.T) {
	cacheRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheRoot)
	t.Setenv("HOME", cacheRoot)
	t.Setenv("LocalAppData", cacheRoot)

	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatalf("UserCacheDir: %v", err)
	}

	obs := screenObserveResponse{
		Screenshot: &screenScreenshot{
			MimeType:   "image/jpeg",
			DataBase64: base64.StdEncoding.EncodeToString([]byte("jpeg-bytes")),
		},
	}
	report, err := formatScreenshotCapture(deviceEntry{}, obs, "")
	if err != nil {
		t.Fatalf("formatScreenshotCapture: %v", err)
	}
	wantDir := filepath.Join(cacheDir, "persona-phone", "screenshots")
	if !strings.Contains(report, wantDir) {
		t.Fatalf("report does not mention private cache dir %s:\n%s", wantDir, report)
	}
	legacy := filepath.Join(os.TempDir(), "persona-phone-screenshots")
	if strings.Contains(report, legacy) {
		t.Fatalf("report still references legacy shared path %s:\n%s", legacy, report)
	}
}
