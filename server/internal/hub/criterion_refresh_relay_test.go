package hub

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCriterionEvidenceRefreshReachesOwningManager(t *testing.T) {
	h := newTestHub(t)
	h.store = newMemStore()
	h.bus.idents = newMemManagerStore()
	srv := httptest.NewServer(h.routes())
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		for _, c := range h.stopBus() {
			_ = c.ws.CloseNow()
		}
	})
	personal := connectFakeManager(t, h, srv, assistantwire.AssistantID, assistantwire.CapabilityTaskContracts, assistantwire.CapabilityTaskReadRoutes, assistantwire.CapabilityTaskWriteRoutes)
	owner := connectFakeManager(t, h, srv, "m-1a2b3c", assistantwire.CapabilityTaskContracts, assistantwire.CapabilityTaskReadRoutes, assistantwire.CapabilityTaskWriteRoutes)
	for _, f := range []*fakeManager{personal, owner} {
		if err := f.bus.call(assistantwire.MethodSnapshot, assistantwire.Snapshot{Epoch: "test", Seq: 1, TasksKernel: true}, nil); err != nil {
			t.Fatal(err)
		}
	}
	h.noteTodoOwner("evidence-retry", owner.id)
	const path = "/api/v1/tasks/evidence-retry/evidence/refresh"
	code, out := ownershipGet(t, h, srv, http.MethodPost, path, map[string]string{ManagerHeader: owner.id})
	if code != http.StatusOK || out["who"] != owner.id {
		t.Fatalf("refresh did not reach owning manager: status=%d body=%v", code, out)
	}
	select {
	case got := <-owner.got:
		if got != "POST "+path {
			t.Fatalf("unexpected relay: %s", got)
		}
	default:
		t.Fatal("the owning manager received no refresh")
	}
	select {
	case got := <-personal.got:
		t.Fatalf("refresh reached unrelated manager: %s", got)
	default:
	}
}
