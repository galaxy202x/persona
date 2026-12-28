package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRejectsOversizedWorkspaceData(t *testing.T) {
	s := store(t.TempDir())
	dir, err := s.dir("walk")
	check(t, err)
	check(t, os.MkdirAll(dir, 0700))
	body := `{"workspace_id":"walk"}` + strings.Repeat(" ", 16<<20+1)
	check(t, os.WriteFile(filepath.Join(dir, "workspace.json"), []byte(body), 0600))
	if _, err := s.load("walk"); err == nil {
		t.Fatal("loaded oversized workspace data")
	}
}

func TestUpdateRejectsOversizedWorkspaceState(t *testing.T) {
	s := store(t.TempDir())
	command(t, s, "create", "walk", `{"title":"Walk"}`)
	err := s.update("walk", false, func(w *workspace) error {
		w.Current = strings.Repeat("\x01", 4<<20)
		return nil
	})
	if err == nil {
		t.Fatal("wrote oversized workspace state")
	}
	w := load(t, s, "walk")
	if w.Title != "Walk" || w.Current != "" {
		t.Fatal("oversized update changed stored state")
	}
}
