package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testMaxImportFile  = 4 << 20
	testMaxImportTotal = 16 << 20
	testMaxImportDepth = 32
)

func TestImportRejectsOversizedPilotFile(t *testing.T) {
	root := t.TempDir()
	s := store(t.TempDir())
	put(t, filepath.Join(root, "a/direction.json"), `{"workspace_id":"walk","title":"Walk"}`)
	put(t, filepath.Join(root, "a/CURRENT.md"), strings.Repeat("a", testMaxImportFile+1))
	if _, err := s.importPilot(root); err == nil {
		t.Fatal("imported oversized pilot file")
	}
	if _, err := s.load("walk"); !os.IsNotExist(err) {
		t.Fatal("oversized import wrote state")
	}
}

func TestImportBoundsTotalPilotSize(t *testing.T) {
	root := t.TempDir()
	s := store(t.TempDir())
	blob := strings.Repeat("a", testMaxImportFile)
	for i := range 5 {
		dir := filepath.Join(root, fmt.Sprintf("d%d", i))
		put(t, filepath.Join(dir, "direction.json"), fmt.Sprintf(`{"workspace_id":"w%d","title":"W"}`, i))
		put(t, filepath.Join(dir, "CURRENT.md"), blob)
	}
	if _, err := s.importPilot(root); err == nil {
		t.Fatal("imported pilot over total budget")
	}
	if _, err := s.load("w0"); !os.IsNotExist(err) {
		t.Fatal("over-budget import wrote state")
	}
}

func TestImportRejectsWorkspaceExceedingStateLimit(t *testing.T) {
	root := t.TempDir()
	s := store(t.TempDir())
	put(t, filepath.Join(root, "a/direction.json"), `{"workspace_id":"walk","title":"Walk"}`)
	put(t, filepath.Join(root, "a/CURRENT.md"), strings.Repeat("\x01", testMaxImportFile))
	if _, err := s.importPilot(root); err == nil {
		t.Fatal("imported workspace over the state limit")
	}
	if _, err := s.load("walk"); !os.IsNotExist(err) {
		t.Fatal("oversized workspace state was committed")
	}
}

func TestImportSkipsDirectoriesBeyondDepthLimit(t *testing.T) {
	root := t.TempDir()
	s := store(t.TempDir())
	put(t, filepath.Join(root, "shallow", "direction.json"), `{"workspace_id":"shallow","title":"Shallow"}`)
	deep := make([]string, testMaxImportDepth+1)
	for i := range deep {
		deep[i] = "d"
	}
	put(t, filepath.Join(root, filepath.Join(deep...), "direction.json"), `{"workspace_id":"deep","title":"Deep"}`)
	ids, err := s.importPilot(root)
	check(t, err)
	if strings.Join(ids, ",") != "shallow" {
		t.Fatalf("ids = %v", ids)
	}
}
