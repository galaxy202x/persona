package hub

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestCriterionEvidenceRefreshRelaysToManager(t *testing.T) {
	h, manager, raw := handoffBusHubWithCapabilities(t, []string{
		assistantwire.CapabilityTaskContracts,
		assistantwire.CapabilityTaskReadRoutes,
		assistantwire.CapabilityTaskWriteRoutes,
	})
	if err := raw.call(assistantwire.MethodSnapshot, assistantwire.Snapshot{Epoch: "test", Seq: 1, TasksKernel: true}, nil); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.assistantRoutesRelayed(mux)
	const path = "/api/v1/tasks/example/evidence/refresh"
	const body = `{"url":"https://github.com/example/demo/pull/12"}`
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	if response.Code != http.StatusOK {
		t.Fatalf("evidence refresh did not reach the manager: %d %s", response.Code, response.Body.String())
	}
	requests, _, _ := manager.took()
	if len(requests) != 1 || requests[0].Method != http.MethodPost || requests[0].Path != path || string(requests[0].Body) != body {
		t.Fatalf("refresh request changed or was not relayed: %+v", requests)
	}
	if scope := extwire.RouteScopes["POST /api/v1/tasks/{id}/evidence/refresh"]; scope != "" {
		t.Fatalf("evidence refresh must require full device credentials, got scope %q", scope)
	}
}
