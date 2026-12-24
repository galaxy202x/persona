package logicalhistory

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type recentStartStubDevices struct {
	ports.Devices
	sessions map[string][]proto.Session
	onCall   func(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error)
}

func (s *recentStartStubDevices) Has(machine string) bool         { return machine == "devbox" }
func (s *recentStartStubDevices) Canonical(machine string) string { return machine }
func (s *recentStartStubDevices) Summary(machine string) (devices.Summary, bool) {
	if machine != "devbox" {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: "devbox", Online: true, Reachable: true}, true
}
func (s *recentStartStubDevices) Shown(machine string) (devices.Shown, bool) {
	return devices.Shown{Listed: true}, machine == "devbox"
}
func (s *recentStartStubDevices) Session(machine, id string) (proto.Session, bool) {
	for _, row := range s.sessions[machine] {
		if row.SessionID == id {
			return row, true
		}
	}
	return proto.Session{}, false
}
func (s *recentStartStubDevices) Sessions(machine string) ([]proto.Session, bool) {
	return append([]proto.Session(nil), s.sessions[machine]...), machine == "devbox"
}
func (s *recentStartStubDevices) AppendSessions(dst []proto.Session, machine string) ([]proto.Session, bool) {
	return append(dst, s.sessions[machine]...), machine == "devbox"
}
func (s *recentStartStubDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	if s.onCall != nil {
		return s.onCall(ctx, machine, method, raw)
	}
	return nil, nil
}

type recentStartWiring struct {
	WritePort
}

func (recentStartWiring) PhysicalAliases(machine string) []string { return []string{machine} }
func (recentStartWiring) PhysicalLogicalIndex(map[[2]string]*db.LogicalConversation, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}
func (recentStartWiring) LogicalCall(context.Context, string, string, json.RawMessage) (json.RawMessage, bool, error) {
	return nil, false, nil
}
func (recentStartWiring) ForgetSearchRefusals() {}

func TestLogicalDevicesObservesAssistantStartUntilNodeListsIt(t *testing.T) {
	devs := &recentStartStubDevices{
		sessions: map[string][]proto.Session{"devbox": {}},
		onCall: func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
			if method != "assistant.send" {
				return json.RawMessage(`{}`), nil
			}
			return json.RawMessage(`{"session_id":"0cc1bb7d-8fef-45bf-a645-ea48416b0aa5","permission_mode":"bypassPermissions"}`), nil
		},
	}
	base := platformtest.NewBase(t)
	c := New(fakeHost{base}, nil)
	c.w = recentStartWiring{}
	ld := NewLogicalDevices(devs, c)

	reqRaw, _ := json.Marshal(map[string]any{
		"cwd":      "/home/user/.persona/assistant",
		"launcher": "claude",
		"model":    "claude-opus",
		"text":     "Check the source code",
	})
	if _, err := ld.CallNode(context.Background(), "devbox", "assistant.send", reqRaw); err != nil {
		t.Fatalf("CallNode(assistant.send): %v", err)
	}

	// 1. Before node lists it, ReadSession and ReadSessionsSnapshot both return the newly started row.
	row, ok, err := ld.ReadSession("devbox", "0cc1bb7d-8fef-45bf-a645-ea48416b0aa5", false)
	if err != nil || !ok || !row.Assistant || row.Status != proto.StatusWorking || row.Launcher != "claude" {
		t.Fatalf("ReadSession before node list = (%+v, ok=%v, err=%v)", row, ok, err)
	}
	list, found, _, _, err := ld.ReadSessionsSnapshot(nil, "devbox", false, nil)
	if err != nil || !found || len(list) != 1 || list[0].SessionID != "0cc1bb7d-8fef-45bf-a645-ea48416b0aa5" {
		t.Fatalf("ReadSessionsSnapshot before node list = (%+v, found=%v, err=%v)", list, found, err)
	}

	// 2. Follow-up sends (with non-empty session_id) do not fabricate new recent-start entries.
	followRaw, _ := json.Marshal(map[string]any{"session_id": "existing-chat", "text": "hello"})
	if _, err := ld.CallNode(context.Background(), "devbox", "assistant.send", followRaw); err != nil {
		t.Fatalf("follow-up CallNode: %v", err)
	}

	// 3. Once the node reports the real row, the real row replaces and clears the fallback.
	devs.sessions["devbox"] = []proto.Session{{
		MachineID: "devbox",
		SessionID: "0cc1bb7d-8fef-45bf-a645-ea48416b0aa5",
		Assistant: true,
		Title:     "Real node title",
		Status:    proto.StatusIdle,
		State:     proto.StateIdle,
	}}
	list, found, _, _, err = ld.ReadSessionsSnapshot(nil, "devbox", false, nil)
	if err != nil || !found || len(list) != 1 || list[0].Title != "Real node title" || list[0].Status != proto.StatusIdle {
		t.Fatalf("ReadSessionsSnapshot after node list = (%+v, found=%v, err=%v)", list, found, err)
	}
	devs.sessions["devbox"] = nil
	list, _, _, _, err = ld.ReadSessionsSnapshot(nil, "devbox", false, nil)
	if err != nil || len(list) != 0 {
		t.Fatalf("ReadSessionsSnapshot after reconciliation = (%+v, err=%v), want empty", list, err)
	}
}
