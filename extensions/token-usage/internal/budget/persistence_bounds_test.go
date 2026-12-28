package budget

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestBudgetFileRefusesOversizedSaveAndKeepsExistingFile(t *testing.T) {
	dir := t.TempDir()
	f := Open(dir)
	good := Budget{Span: Daily, Model: "alpha", Limit: 1000}
	if err := f.Set(good); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(f.path())
	if err != nil {
		t.Fatal(err)
	}
	huge := strings.Repeat("a", int(maxBudgetBytes)+1024)
	err = f.Set(Budget{Span: Daily, Model: huge, Limit: 1})
	if err == nil {
		t.Fatal("oversized budget save succeeded")
	}
	if !errors.Is(err, store.ErrFileTooLarge) {
		t.Fatalf("oversized budget save error = %v, want store.ErrFileTooLarge", err)
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("oversized budget save error leaked host path: %v", err)
	}
	after, err := os.ReadFile(f.path())
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("failed oversized budget save changed the existing budget file")
	}
	listed, err := Open(dir).List()
	if err != nil || len(listed) != 1 || listed[0] != good {
		t.Fatalf("budgets after rejected save = %+v, %v", listed, err)
	}

	emptyDir := t.TempDir()
	if err := Open(emptyDir).Set(Budget{Span: Daily, Model: huge, Limit: 1}); !errors.Is(err, store.ErrFileTooLarge) {
		t.Fatalf("oversized first save error = %v, want store.ErrFileTooLarge", err)
	}
	if _, err := os.Stat(filepath.Join(emptyDir, fileName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("oversized first save created a budget file: %v", err)
	}
}

func TestBudgetFileErrorsDoNotExposeHostPaths(t *testing.T) {
	cases := []struct {
		name, raw string
		directory bool
	}{
		{"unknown field", `{"format":1,"future":1}`, false},
		{"wrong format", `{"format":2}`, false},
		{"unsupported span", `{"format":1,"budgets":[{"span":"month","limit":1}]}`, false},
		{"trailing data", `{"format":1} {}`, false},
		{"directory", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, fileName)
			if tc.directory {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte(tc.raw), 0o600); err != nil {
				t.Fatal(err)
			}
			f := Open(dir)
			calls := map[string]func() error{
				"list": func() error {
					_, err := f.List()
					return err
				},
				"set": func() error {
					return f.Set(Budget{Span: Daily, Limit: 10})
				},
				"delete": func() error {
					_, err := f.DeleteIfPresent(Daily, "")
					return err
				},
				"alerts": func() error {
					_, err := f.Alerts(&store.State{Format: 2}, nowAt("2026-11-13 12:00"), loc)
					return err
				},
			}
			for name, call := range calls {
				err := call()
				if err == nil {
					t.Fatalf("%s accepted a corrupt budget file", name)
				}
				if strings.Contains(err.Error(), dir) {
					t.Errorf("%s error leaked host path: %v", name, err)
				}
			}
		})
	}
}
