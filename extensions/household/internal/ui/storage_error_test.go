package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/imports"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func TestPageErrorsDoNotExposeHostPaths(t *testing.T) {
	t.Run("records render error", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "spaces.json"), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		a, _ := newApp(store.Open(dir))
		if _, err := a.Page().Render(context.Background(), request(state{}, nil, "")); err == nil {
			t.Fatal("corrupt records rendered a page")
		} else if strings.Contains(err.Error(), dir) {
			t.Fatalf("render error exposed the host path: %v", err)
		}
	})
	t.Run("draft store toast and page", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "imports.json"), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		a, _ := newApp(newStore(t, true))
		a.UseImports(imports.Open(dir))
		res := act(t, a, state{}, nil, "restock")
		if !strings.Contains(res.Toast, "导入记录读不出来") {
			t.Fatalf("toast = %q, want the draft store error", res.Toast)
		}
		if strings.Contains(res.Toast, dir) {
			t.Fatalf("toast exposed the host path: %q", res.Toast)
		}
		v := render(t, a, state{})
		if strings.Contains(fmt.Sprint(v), dir) {
			t.Fatalf("page exposed the host path: %+v", v)
		}
	})
}
