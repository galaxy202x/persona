package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

func TestHubInstallDescribeMatchesExecutedCleanedPath(t *testing.T) {
	var got adbwire.Call
	h := newFakeHubHarness(t, hubConfig{Machines: []string{"m1"}}, func(ctx context.Context, call adbwire.Call) any {
		got = call
		return adbwire.Result{OK: true}
	})
	root := t.TempDir()
	raw := root + string(filepath.Separator) + "." + string(filepath.Separator) + "app.apk"
	cleaned := filepath.Join(root, "app.apk")
	pathJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"serial":"s1","path":` + string(pathJSON) + `}`)
	desc, err := h.app.describeAction(context.Background(), "personaadb_install", args)
	if err != nil {
		t.Fatalf("describeAction: %v", err)
	}
	if !strings.Contains(desc.Summary, cleaned) || strings.Contains(desc.Summary, raw) {
		t.Fatalf("approval summary = %q, want cleaned path %q", desc.Summary, cleaned)
	}
	if _, err := h.app.callTool(context.Background(), "personaadb_install", args, true); err != nil {
		t.Fatalf("install call: %v", err)
	}
	if got.Path != cleaned {
		t.Fatalf("executed node path = %q, want cleaned %q", got.Path, cleaned)
	}
}
