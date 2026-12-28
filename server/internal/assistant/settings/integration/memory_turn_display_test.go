package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settingsmeta"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestMemoryTurnDisplayDefaultOffAndPreservesExplicitChoices(t *testing.T) {
	store := &platformtest.MemStore{}
	hub := newTrustSettingsTestHub(assistant.Device{ID: "server", Online: true, Reachable: true})
	newSvc := func() *assistant.Service {
		return assistant.New(assistant.Options{
			Hub: hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: t.Logf,
		})
	}
	request := func(s *assistant.Service, method, body string, want int) map[string]any {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/assistant", strings.NewReader(body))
		r.Header.Set(assistantwire.ManagerHeader, "assistant")
		r.Header.Set(assistant.RoleHeader, "full")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: status %d body %s, want %d", method, body, w.Code, w.Body.String(), want)
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	s := newSvc()
	// Unset defaults to false across HTTP profile view and metadata sidecar.
	if got := request(s, http.MethodGet, "", http.StatusOK)["memory_turn_display"]; got != false {
		t.Fatalf("unset GET memory_turn_display = %v, want false", got)
	}
	var persisted struct {
		MemoryTurnDisplay *bool `json:"memory_turn_display"`
	}
	if _, err := store.Setting(t.Context(), "assistant", &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.MemoryTurnDisplay != nil {
		t.Fatalf("unset persisted pointer = %v, want nil", persisted.MemoryTurnDisplay)
	}
	if metaView, ok := settingsmeta.New(true).View(); !ok {
		t.Fatal("settingsmeta sidecar disabled")
	} else {
		found := false
		for _, entry := range metaView.Entries {
			if string(entry.Key) == settings.MemoryTurnDisplayKey {
				found = true
				if entry.Default != "bool:false" {
					t.Fatalf("settingsmeta default for %s = %q, want bool:false", settings.MemoryTurnDisplayKey, entry.Default)
				}
			}
		}
		if !found {
			t.Fatalf("settingsmeta missing %s", settings.MemoryTurnDisplayKey)
		}
	}

	// Explicit true persists across reloads and survives unrelated PUTs.
	if got := request(s, http.MethodPut, `{"memory_turn_display":true}`, http.StatusOK)["memory_turn_display"]; got != true {
		t.Fatalf("PUT true memory_turn_display = %v, want true", got)
	}
	if got := request(s, http.MethodPut, `{"recent_task_chats":true}`, http.StatusOK)["memory_turn_display"]; got != true {
		t.Fatalf("unrelated PUT cleared explicit true: got %v", got)
	}
	reloadedTrue := newSvc()
	if got := request(reloadedTrue, http.MethodGet, "", http.StatusOK)["memory_turn_display"]; got != true {
		t.Fatalf("reloaded GET after true = %v, want true", got)
	}
	persisted.MemoryTurnDisplay = nil
	if _, err := store.Setting(t.Context(), "assistant", &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.MemoryTurnDisplay == nil || !*persisted.MemoryTurnDisplay {
		t.Fatalf("persisted after true = %v, want &true", persisted.MemoryTurnDisplay)
	}

	// Explicit false persists across reloads as stored &false (distinct from nil).
	if got := request(reloadedTrue, http.MethodPut, `{"memory_turn_display":false}`, http.StatusOK)["memory_turn_display"]; got != false {
		t.Fatalf("PUT false memory_turn_display = %v, want false", got)
	}
	reloadedFalse := newSvc()
	if got := request(reloadedFalse, http.MethodGet, "", http.StatusOK)["memory_turn_display"]; got != false {
		t.Fatalf("reloaded GET after false = %v, want false", got)
	}
	persisted.MemoryTurnDisplay = nil
	if _, err := store.Setting(t.Context(), "assistant", &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.MemoryTurnDisplay == nil || *persisted.MemoryTurnDisplay {
		t.Fatalf("persisted after false = %v, want &false", persisted.MemoryTurnDisplay)
	}
}
