package app_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/push/app"
)

func TestLiveActivitiesWakeWidgetsSkipsDRQuarantineWithoutPoisoningBudget(t *testing.T) {
	h := newFakeLAHost(t)
	prefs := app.LiveActivityPrefs{LiveActivity: true, IslandLeft: app.IslandSlotStatus, IslandRight: app.IslandSlotStatus}
	h.register(db.Device{DeviceID: "phone", Name: "Phone", APNSToken: "apns-1", Credential: "c1", CredentialID: "c1"}, prefs)
	la := h.newRuntime()

	state := assistantwire.FleetState{Phase: "needsYou", NeedsYou: 1}
	h.mu.Lock()
	h.quarantined = true
	h.mu.Unlock()

	la.WakeWidgets(state)

	h.mu.Lock()
	quarantinedWakes := len(h.wakes)
	h.quarantined = false
	h.mu.Unlock()
	if quarantinedWakes != 0 {
		t.Fatalf("WakeWidgets while DR quarantined invoked callback %d times, want 0", quarantinedWakes)
	}

	// Lifting DR quarantine at the same timestamp must wake the phone immediately,
	// proving the quarantined call did not mark these counts as delivered in WidgetWaker.
	la.WakeWidgets(state)

	h.mu.Lock()
	afterWakes := len(h.wakes)
	var wokePhone bool
	if afterWakes > 0 {
		wokePhone = h.wakes[0]["phone"]
	}
	h.mu.Unlock()
	if afterWakes != 1 || !wokePhone {
		t.Fatalf("WakeWidgets after DR quarantine lifted = %d wakes (phone=%v), want 1 wake for phone", afterWakes, wokePhone)
	}
}
