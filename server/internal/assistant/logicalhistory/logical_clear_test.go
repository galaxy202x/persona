package logicalhistory

import "testing"

type deliveryWakePort struct {
	WritePort
	wakes, relays int
}

func (p *deliveryWakePort) WakeSchedule()                { p.wakes++ }
func (p *deliveryWakePort) WakeRelaysFor(string, string) { p.relays++ }

func TestResumeDirectionClearDeliveriesWakesScheduleAndRelays(t *testing.T) {
	port := &deliveryWakePort{}
	New(nil, port).ResumeDirectionClearDeliveries("mac-1", "sess-1")
	if port.wakes != 1 || port.relays != 1 {
		t.Fatalf("wakes=%d relays=%d, want 1 and 1", port.wakes, port.relays)
	}
}
