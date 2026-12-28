package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

func TestArtifactDirectoryErrorsDoNotLeakHostPaths(t *testing.T) {
	root := t.TempDir()
	blocker := filepath.Join(root, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(blocker, "private", "artifacts")
	if err := ensureSafeDir(nested); err == nil {
		t.Fatalf("ensureSafeDir(%q) succeeded under a regular file", nested)
	} else if strings.Contains(err.Error(), root) || strings.Contains(err.Error(), blocker) {
		t.Fatalf("ensureSafeDir error leaked host path: %q", err.Error())
	}
	if runtime.GOOS != "windows" {
		inaccessible := filepath.Join(blocker, "child")
		if err := rejectSymlink(inaccessible); err == nil {
			t.Fatalf("rejectSymlink(%q) succeeded under a regular file", inaccessible)
		} else if strings.Contains(err.Error(), root) || strings.Contains(err.Error(), blocker) {
			t.Fatalf("rejectSymlink error leaked host path: %q", err.Error())
		}
	}
}

func TestScreenshotSaveErrorsDoNotLeakHostPaths(t *testing.T) {
	validPNG := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01")
	h := newFakeHubHarness(t, hubConfig{Machines: []string{"m1"}}, func(ctx context.Context, call adbwire.Call) any {
		return adbwire.Result{OK: true, DataB64: base64.StdEncoding.EncodeToString(validPNG), DataKind: "png"}
	})
	root := t.TempDir()
	blocker := filepath.Join(root, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.app.mu.Lock()
	h.app.dataDir = filepath.Join(blocker, "private", "data")
	h.app.mu.Unlock()
	out, err := h.app.callTool(context.Background(), "personaadb_screenshot", json.RawMessage(`{"serial":"s1"}`), false)
	if err != nil {
		t.Fatalf("screenshot err: %v", err)
	}
	var res adbwire.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decode screenshot result: %v", err)
	}
	if res.OK || res.Error != "save_failed" {
		t.Fatalf("screenshot result = %+v, want save_failed", res)
	}
	if strings.Contains(res.Message, root) || strings.Contains(res.Message, blocker) {
		t.Fatalf("screenshot save error leaked host path: %q", res.Message)
	}
}
