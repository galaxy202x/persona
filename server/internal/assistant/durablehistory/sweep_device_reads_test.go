package durablehistory

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// inventoryAnswer is one answer of the hub to devices.list.
type inventoryAnswer struct {
	devices  []assistantwire.Device
	others   []string
	complete bool
	err      error
}

// inventoryHost is a countingSweepHost whose machines come from the hub's devices.list alone, whether the component
// calls it or asks for the DeviceList: answers are taken in turn, the last one staying, and reads counts them all.
type inventoryHost struct {
	*countingSweepHost
	answers []inventoryAnswer
	reads   int
	aliases map[string][]string
}

func (h *inventoryHost) DeviceList(ctx context.Context) []assistantwire.Device {
	var res struct {
		Devices []assistantwire.Device `json:"devices"`
	}
	if h.Call(ctx, assistantwire.DeviceAll, assistantwire.DeviceDevicesList, map[string]any{}, &res) != nil {
		return nil
	}
	return res.Devices
}

func (h *inventoryHost) PhysicalAliases(machine string) []string {
	return append([]string{machine}, h.aliases[machine]...)
}

func (h *inventoryHost) answer(_ context.Context, target, method string, params any) (any, error) {
	switch {
	case target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList:
		a := h.answers[0]
		if len(h.answers) > 1 {
			h.answers = h.answers[1:]
		}
		h.reads++
		return map[string]any{"devices": a.devices, "others": a.others, "complete": a.complete}, a.err
	case method == assistantwire.DeviceSessionItems:
		after, _ := params.(map[string]any)["after_seq"].(int)
		items := []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"}}
		if after >= 1 {
			items = nil
		}
		return map[string]any{"items": items, "history": "h1", "from_seq": after, "to_seq": 1}, nil
	case method == assistantwire.DeviceAssistantHandoff:
		return map[string]any{"summary": "summary"}, nil
	}
	return nil, fmt.Errorf("unexpected call %s %s", target, method)
}

var sweepClock = time.Date(2030, 2, 3, 10, 0, 0, 0, time.UTC)

// newInventorySweep is a component whose machines each list one conversation, chat-<machine>, and are tracked for the
// clean-up of the wake tracker when tracked says so.
func newInventorySweep(t *testing.T, tracked bool, machines ...string) (*Component, *inventoryHost, *countingPageStore) {
	t.Helper()
	base, st := newCountingSweepHost(t)
	h := &inventoryHost{countingSweepHost: base}
	h.HandleCalls(h.answer)
	c := New(h)
	UseClock(c, func() time.Time { return sweepClock })
	c.history.quiet.next = map[string]time.Time{}
	for _, m := range machines {
		c.history.quiet.next[m] = sweepClock.Add(time.Hour)
		h.revise(m, 1)
		if tracked {
			c.ObserveSessions(m, h.sessions[m])
		}
	}
	return c, h, st
}

// revise has machine list its conversation at revision rev.
func (h *inventoryHost) revise(machine string, rev int64) {
	h.setSessions(machine, []proto.Session{{MachineID: machine, SessionID: "chat-" + machine, Assistant: true,
		Status: proto.StatusIdle, Rev: rev, UpdatedAt: sweepClock}})
}

// sweep runs one round and returns how often it asked the hub for the device list.
func (h *inventoryHost) sweep(t *testing.T, c *Component, st PageStore) int {
	t.Helper()
	before := h.reads
	c.Sweep(t.Context(), st)
	return h.reads - before
}

func storedRevision(t *testing.T, st PageStore, machine string) int64 {
	t.Helper()
	got, err := st.ConversationHistory(t.Context(), machine, "chat-"+machine)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		return 0
	}
	return got.Revision
}

func upDevice(id string) assistantwire.Device {
	return assistantwire.Device{ID: id, Online: true, Reachable: true}
}

// The clean-up's complete list serves the sweep it is part of; a list that failed or is incomplete does not, and the
// sweep reads its own (#40003).
func TestSweepReadsTheDeviceListOnceWhenItIsComplete(t *testing.T) {
	up := []assistantwire.Device{upDevice("pc")}
	for _, tc := range []struct {
		name    string
		tracked bool
		answers []inventoryAnswer
		reads   int
		stored  int64
	}{
		{"complete", true, []inventoryAnswer{{devices: up, complete: true}}, 1, 1},
		{"complete and empty", true, []inventoryAnswer{{complete: true}}, 1, 0},
		{"nothing to clean up", false, []inventoryAnswer{{devices: up, complete: true}}, 1, 1},
		{"incomplete", true, []inventoryAnswer{{devices: up}}, 2, 1},
		{"incomplete without the machine, then with it", true, []inventoryAnswer{{}, {devices: up, complete: true}}, 2, 1},
		{"failed, then read", true, []inventoryAnswer{{err: errors.New("hub away")}, {devices: up, complete: true}}, 2, 1},
		{"failed twice", true, []inventoryAnswer{{err: errors.New("hub away")}}, 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h, st := newInventorySweep(t, tc.tracked, "pc")
			h.answers = tc.answers
			if reads := h.sweep(t, c, st); reads != tc.reads {
				t.Fatalf("the round asked for the device list %d times, want %d", reads, tc.reads)
			}
			if got := storedRevision(t, st, "pc"); got != tc.stored {
				t.Fatalf("stored revision %d, want %d", got, tc.stored)
			}
			gone := tc.tracked && tc.answers[0].complete && len(tc.answers[0].devices) == 0
			if tc.tracked && c.history.wakeDiff.HasMachine("pc") == gone {
				t.Fatalf("still tracked %t, want %t", !gone, gone)
			}
		})
	}
}

// A round after which nothing changed asks once and reads nothing else; what the machines are is asked anew each round.
func TestSweepFollowsAMachineBetweenRounds(t *testing.T) {
	c, h, st := newInventorySweep(t, true, "pc")
	for i, step := range []struct {
		name   string
		rev    int64
		device assistantwire.Device
		stored int64
	}{
		{"first look", 1, upDevice("pc"), 1},
		{"idle", 1, upDevice("pc"), 1},
		{"changed while offline", 2, assistantwire.Device{ID: "pc"}, 1},
		{"reachable again", 2, assistantwire.Device{ID: "pc", Reachable: true}, 2},
		{"offline again", 3, assistantwire.Device{ID: "pc"}, 2},
		{"online again", 3, assistantwire.Device{ID: "pc", Online: true}, 3},
	} {
		h.revise("pc", step.rev)
		h.answers = []inventoryAnswer{{devices: []assistantwire.Device{step.device}, complete: true}}
		writes := st.pageWrites.Load()
		if reads := h.sweep(t, c, st); reads != 1 {
			t.Fatalf("%d %s: %d device lists, want 1", i, step.name, reads)
		}
		if got := storedRevision(t, st, "pc"); got != step.stored {
			t.Fatalf("%d %s: stored revision %d, want %d", i, step.name, got, step.stored)
		}
		if step.name == "idle" && st.pageWrites.Load() != writes {
			t.Fatalf("idle round wrote %d pages", st.pageWrites.Load()-writes)
		}
		if !c.history.wakeDiff.HasMachine("pc") {
			t.Fatalf("%d %s: a paired machine was cleaned up", i, step.name)
		}
	}
}

// On one list the clean-up still keeps what "others" and the physical aliases name, and the sweep still goes through
// the manager's own machines alone.
func TestSweepCleansUpAndGoesThroughMachinesOnOneList(t *testing.T) {
	c, h, st := newInventorySweep(t, true, "pc", "pc-old", "elsewhere", "removed")
	h.aliases = map[string][]string{"pc": {"pc-old"}}
	h.answers = []inventoryAnswer{{devices: []assistantwire.Device{upDevice("pc")}, others: []string{"elsewhere"}, complete: true}}
	if reads := h.sweep(t, c, st); reads != 1 {
		t.Fatalf("the round asked for the device list %d times, want 1", reads)
	}
	for machine, want := range map[string]struct {
		tracked bool
		stored  int64
	}{"pc": {true, 1}, "pc-old": {true, 0}, "elsewhere": {true, 0}, "removed": {false, 0}} {
		if got := c.history.wakeDiff.HasMachine(machine); got != want.tracked {
			t.Errorf("%s: tracked %t, want %t", machine, got, want.tracked)
		}
		if got := storedRevision(t, st, machine); got != want.stored {
			t.Errorf("%s: stored revision %d, want %d", machine, got, want.stored)
		}
	}
}

func TestSweepStopsMidListWhenPressureEngages(t *testing.T) {
	base, st := newCountingSweepHost(t)
	h := &inventoryHost{countingSweepHost: base}
	var c *Component
	var synced []string
	h.HandleCalls(func(_ context.Context, target, method string, params any) (any, error) {
		switch {
		case target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList:
			return map[string]any{"devices": []assistantwire.Device{upDevice("pc")}, "complete": true}, nil
		case method == assistantwire.DeviceSessionItems:
			sid, _ := params.(map[string]any)["session_id"].(string)
			synced = append(synced, sid)
			// Engage pressure backoff during the first session's read.
			for range 8 {
				c.history.pressure.Failed(sweepClock)
			}
			return nil, context.DeadlineExceeded
		}
		return nil, fmt.Errorf("unexpected call %s %s", target, method)
	})
	c = New(h)
	UseClock(c, func() time.Time { return sweepClock })
	c.history.quiet.next = map[string]time.Time{"pc": sweepClock.Add(time.Hour)}
	h.setSessions("pc", []proto.Session{
		{MachineID: "pc", SessionID: "chat-1", Assistant: true, Status: proto.StatusIdle, Rev: 1, UpdatedAt: sweepClock},
		{MachineID: "pc", SessionID: "chat-2", Assistant: true, Status: proto.StatusIdle, Rev: 1, UpdatedAt: sweepClock},
		{MachineID: "pc", SessionID: "chat-3", Assistant: true, Status: proto.StatusIdle, Rev: 1, UpdatedAt: sweepClock},
	})

	c.Sweep(t.Context(), st)

	if len(synced) != 1 || synced[0] != "chat-1" {
		t.Fatalf("Sweep kept probing sessions after pressure engaged: synced=%v, want [chat-1]", synced)
	}
}

func TestSweepStopsBeforeQuietScanAndNextMachineWhenPressureEngages(t *testing.T) {
	base, st := newCountingSweepHost(t)
	h := &inventoryHost{countingSweepHost: base}
	var c *Component
	var calls []string
	h.HandleCalls(func(_ context.Context, target, method string, params any) (any, error) {
		switch {
		case target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList:
			return map[string]any{"devices": []assistantwire.Device{upDevice("pc-1"), upDevice("pc-2")}, "complete": true}, nil
		case method == assistantwire.DeviceSessionItems:
			sid, _ := params.(map[string]any)["session_id"].(string)
			calls = append(calls, target+":"+sid)
			for range 8 {
				c.history.pressure.Failed(sweepClock)
			}
			return nil, context.DeadlineExceeded
		default:
			calls = append(calls, target+":"+method)
			return map[string]any{"sessions": []any{}}, nil
		}
	})
	c = New(h)
	UseClock(c, func() time.Time { return sweepClock })
	// Leave quiet.next due on pc-1 so sweepQuiet would invoke quietScan if Sweep did not stop.
	h.setSessions("pc-1", []proto.Session{
		{MachineID: "pc-1", SessionID: "last-chat", Assistant: true, Status: proto.StatusIdle, Rev: 1, UpdatedAt: sweepClock},
	})
	h.setSessions("pc-2", []proto.Session{
		{MachineID: "pc-2", SessionID: "other-chat", Assistant: true, Status: proto.StatusIdle, Rev: 1, UpdatedAt: sweepClock},
	})

	c.Sweep(t.Context(), st)

	if len(calls) != 1 || calls[0] != "pc-1:last-chat" {
		t.Fatalf("Sweep continued to quietScan or next machine after pressure engaged: calls=%v, want [pc-1:last-chat]", calls)
	}
}
