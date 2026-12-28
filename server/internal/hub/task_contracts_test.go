package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestTaskContractsFollowLiveManagers(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = newMemManagerStore()
	srv := httptest.NewServer(h.routes())
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		for _, c := range h.stopBus() {
			_ = c.ws.CloseNow()
		}
	})
	const capability = "tasks_contracts_v1"
	const other = "m-1a2b3c"
	tokenA := busToken(t, h, assistantwire.AssistantID, "Personal")
	tokenB := busToken(t, h, other, "Team")
	connect := func(id, token string, supports bool, extra ...string) *rawBus {
		t.Helper()
		r := dialRawBus(t, srv, token)
		caps := []string{assistantwire.CapabilityConfigOwn}
		if supports {
			caps = append(caps, capability, assistantwire.CapabilityTaskReadRoutes)
		}
		params := map[string]any{"id": id, "capabilities": append(caps, extra...), "features": []string{capability}}
		if err := r.call(assistantwire.MethodHello, params, nil); err != nil {
			t.Fatal(err)
		}
		return r
	}
	snapshot := func(r *rawBus, epoch string, seq int, enabled bool) {
		t.Helper()
		params := map[string]any{"epoch": epoch, "seq": seq}
		if enabled {
			params["tasks_kernel"] = true
		}
		if err := r.call(assistantwire.MethodSnapshot, params, nil); err != nil {
			t.Fatal(err)
		}
	}
	assertCapabilities := func(wantA, wantB, wantCommon bool) {
		t.Helper()
		var roster struct {
			Managers []struct {
				ID        string          `json:"id"`
				Contracts json.RawMessage `json:"tasks_contracts_v1"`
			} `json:"managers"`
		}
		if code := managersDo(t, h, srv, http.MethodGet, "/api/v1/managers", nil, &roster); code != http.StatusOK {
			t.Fatalf("roster HTTP %d", code)
		}
		if len(roster.Managers) != 2 {
			t.Fatalf("expected two known managers, got %+v", roster)
		}
		want := map[string]string{assistantwire.AssistantID: "", other: ""}
		if wantA {
			want[assistantwire.AssistantID] = "true"
		}
		if wantB {
			want[other] = "true"
		}
		for _, manager := range roster.Managers {
			expected, known := want[manager.ID]
			if got := string(manager.Contracts); !known || got != expected {
				t.Errorf("manager %s: tasks_contracts_v1 = %q, want %q", manager.ID, got, expected)
			}
		}
		features := h.hello().Features
		if got := slices.Contains(features, capability); got != wantCommon {
			t.Errorf("hello features contain %s: got %t, want %t", capability, got, wantCommon)
		}
	}
	// The kernel marker cannot replace the read routes. A fresh connection
	// with both may advertise before its first snapshot, which can revoke it.
	connect(assistantwire.AssistantID, tokenA, false, "tasks_kernel_ready_v1")
	assertCapabilities(false, false, false)
	a := connect(assistantwire.AssistantID, tokenA, true, "tasks_kernel_ready_v1")
	assertCapabilities(true, false, true)
	b := connect(other, tokenB, false)
	snapshot(a, "a", 1, false)
	assertCapabilities(false, false, false)
	app := &client{out: make(chan []byte, 32), urlFeatures: map[string]bool{"managers": true}}
	h.mu.Lock()
	h.clients[app] = struct{}{}
	h.mu.Unlock()
	snapshot(a, "a", 2, true)
	select {
	case raw := <-app.out:
		if string(raw) != `{"type":"managers"}` {
			t.Fatalf("unexpected message after enabling task contracts: %s", raw)
		}
	default:
		t.Fatal("enabling task contracts did not invalidate the client roster")
	}
	snapshot(b, "older", 1, true)
	assertCapabilities(true, false, false)

	// Replacing the older manager never inherits its previous connection's state.
	b = connect(other, tokenB, true)
	assertCapabilities(true, false, false)
	snapshot(b, "b", 1, true)
	assertCapabilities(true, true, true)
	snapshot(a, "a", 3, false)
	if err := a.call(assistantwire.MethodSnapshot, map[string]any{"epoch": "a", "seq": 2, "tasks_kernel": true}, nil); err == nil {
		t.Fatal("the hub accepted a stale opt-in snapshot")
	}
	assertCapabilities(false, true, false)
	snapshot(a, "a", 4, true)
	assertCapabilities(true, true, true)

	setDefault := func(id string) {
		t.Helper()
		if code := managersDo(t, h, srv, http.MethodPatch, "/api/v1/managers/"+id, map[string]bool{"default": true}, nil); code != http.StatusOK {
			t.Fatalf("setting the default manager to %s: HTTP %d", id, code)
		}
	}
	setDefault(other)
	if err := b.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "second manager disconnected", func() bool { return h.busConnOf(other) == nil })
	assertCapabilities(true, false, false)
	setDefault(assistantwire.AssistantID)
	assertCapabilities(true, false, true)
	connect(other, tokenB, true)
	assertCapabilities(true, false, false)
}

func TestTaskContractsRequireAManagerAnnouncement(t *testing.T) {
	h := newTestHub(t)
	const capability = "tasks_contracts_v1"
	h.keepExtReport("extension", &extwire.Report{Features: []string{capability}})
	if slices.Contains(h.hello().Features, capability) {
		t.Fatal("an extension report announced task contracts without a supporting manager")
	}
}
