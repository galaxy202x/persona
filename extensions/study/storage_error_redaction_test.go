package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// Host paths must not reach tool or UI errors when the state file or the node data directory is unusable.
func TestStorageAndNodeErrorsRedactHostPaths(t *testing.T) {
	container := filepath.Join(t.TempDir(), "private-host-directory")
	if err := os.WriteFile(container, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("ui action save", func(t *testing.T) {
		a := sheetLearner(t, "")
		card := reviewCard(t, a, "Private question", "Private answer", "Private topic")
		a.path = filepath.Join(container, "study.json")
		before := a.st.clone()
		_, err := a.action(t.Context(), request("pause", pageState{Mode: modeCard, Card: card.ID}, nil))
		if err == nil || strings.Contains(err.Error(), container) || !reflect.DeepEqual(a.st, before) {
			t.Fatalf("UI save error leaked the path or changed state: %v", err)
		}
	})

	t.Run("tool action save", func(t *testing.T) {
		a := sheetLearner(t, "")
		card := reviewCard(t, a, "Private question", "Private answer", "Private topic")
		a.path = filepath.Join(container, "study.json")
		before := a.st.clone()
		raw := sheetJSON(t, map[string]string{"id": card.ID, "rating": "good"})
		text, err := a.doAction(t.Context(), "save-error", "study_grade", raw)
		if err == nil || text != "" || strings.Contains(err.Error(), container) || !reflect.DeepEqual(a.st, before) || len(a.done) != 0 {
			t.Fatalf("tool save error leaked the path or changed state: %q %v", text, err)
		}
	})

	t.Run("startup load", func(t *testing.T) {
		_, err := openApp(container, defaults(), "", nil, "UTC")
		if err != nil && strings.Contains(err.Error(), container) {
			t.Fatalf("load error leaked the path: %v", err)
		}
		if runtime.GOOS != "windows" && err == nil {
			t.Fatal("expected a load error when the data directory is a regular file")
		}
	})

	t.Run("node data directory", func(t *testing.T) {
		ran := false
		w := &nodeWorker{
			data: container,
			look: func() string { return "/usr/local/bin/notebooklm" },
			run: func(context.Context, string, ...string) ([]byte, error) {
				ran = true
				return nil, nil
			},
		}
		_, err := w.nlmDownload(t.Context(), "nb_1", "art_1", "flashcards")
		if err == nil || ran || strings.Contains(err.Error(), container) {
			t.Fatalf("node data error leaked the path or ran the command: ran=%v err=%v", ran, err)
		}
	})
}
