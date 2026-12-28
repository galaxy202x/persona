package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/imports"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestToolErrorsDoNotExposeHostPaths(t *testing.T) {
	t.Run("corrupt records", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "spaces.json"), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		h := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, nil)
		_, err := callExt(t, h, "call", wire.MCPToolCallParams{Contribution: "household_status"})
		if err == nil {
			t.Fatal("corrupt records were accepted")
		}
		if strings.Contains(err.Error(), dir) {
			t.Fatalf("tool error exposed the host path: %v", err)
		}
	})
	t.Run("corrupt receipts", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, receiptFileName), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		h := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, nil)
		_, err := callExt(t, h, "do", wire.MCPToolDoParams{
			Contribution: "household_save",
			Args:         wire.MCPToolArguments([]byte(`{"type":"place","title":"阳台"}`)),
			RequestID:    "path-1",
		})
		if err == nil {
			t.Fatal("corrupt receipts were accepted")
		}
		if strings.Contains(err.Error(), dir) {
			t.Fatalf("tool error exposed the host path: %v", err)
		}
	})
	t.Run("unwritable receipt directory", func(t *testing.T) {
		dataDir := t.TempDir()
		blocker := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		h := NewExtHandler(blocker, store.Open(dataDir), imports.Open(dataDir), shanghai, nil)
		_, err := callExt(t, h, "do", wire.MCPToolDoParams{
			Contribution: "household_save",
			Args:         wire.MCPToolArguments([]byte(`{"type":"place","title":"阳台"}`)),
			RequestID:    "path-2",
		})
		if err == nil {
			t.Fatal("receipt write under a regular file succeeded")
		}
		if strings.Contains(err.Error(), blocker) || strings.Contains(err.Error(), dataDir) {
			t.Fatalf("tool error exposed a host path: %v", err)
		}
	})
	t.Run("stdio corrupt records", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "spaces.json"), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		s := start(t, store.Open(dir))
		defer s.finish()
		msg := s.failed("household_status", `{}`)
		if strings.Contains(msg, dir) {
			t.Fatalf("stdio tool error exposed the host path: %q", msg)
		}
	})
}
