package sync

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestStorageFailureLogsHideHostPaths(t *testing.T) {
	minute := time.Date(2026, time.January, 2, 3, 4, 0, 0, time.UTC).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/machines":
			write(w, map[string]any{"machines": []hub.Machine{{ID: "m-a", Name: "A"}}})
		case "/api/v1/machines/m-a/usage":
			if r.URL.Query().Get("model") == "" {
				write(w, map[string]any{"usage": map[string]any{
					"models": []hub.Share{{Name: "alpha"}}, "launchers": []hub.Share{{Name: "cli"}},
				}})
				return
			}
			write(w, map[string]any{"usage": hub.Series{Step: 60, Points: []hub.Point{{T: minute, In: 100, Req: 1}}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(old) })

	usageDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(usageDir, "usage.json"), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	pull(context.Background(), hub.New(srv.URL, "tok", nil), store.Open(usageDir), budget.Open(usageDir), time.UTC, map[string]time.Time{})
	if !strings.Contains(logs.String(), "保存机器") {
		t.Fatalf("expected a storage failure log, got %q", logs.String())
	}
	if strings.Contains(logs.String(), usageDir) {
		t.Fatalf("storage failure log leaked host path %q: %s", usageDir, logs.String())
	}

	budgetDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(budgetDir, "budgets.json"), []byte(`{"format":1,"future":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	pull(context.Background(), hub.New(srv.URL, "tok", nil), store.Open(budgetDir), budget.Open(budgetDir), time.UTC, map[string]time.Time{})
	if !strings.Contains(logs.String(), "检查预算失败") {
		t.Fatalf("expected a budget failure log, got %q", logs.String())
	}
	if strings.Contains(logs.String(), budgetDir) {
		t.Fatalf("budget failure log leaked host path %q: %s", budgetDir, logs.String())
	}
}
