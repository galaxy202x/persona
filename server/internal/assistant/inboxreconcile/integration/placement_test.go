package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type placementHub struct {
	*inboxModelTestHub
	machine, checked string
	offline          bool
}

func (hub *placementHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := hub.inboxModelTestHub.Hello(ctx)
	hello.Assistant.Machines = []string{"server", "second"}
	return hello, err
}

func (hub *placementHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method == w.InboxConfigMethod {
		return json.Marshal(w.InboxConfig{Agent: w.InboxAgentConfig{Enabled: true, Machine: hub.machine, Concurrency: 1}})
	}
	return hub.inboxModelTestHub.AppCall(ctx, call)
}

func (hub *placementHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": []assistant.Device{{ID: "server", Online: !hub.offline}, {ID: "second", Online: true}}, "complete": true})
	case w.DeviceLaunchersCheck:
		hub.checked = call.Device
		return json.Marshal(proto.LauncherCheck{OK: true})
	}
	return hub.inboxModelTestHub.DeviceCall(ctx, call)
}

func TestModelGroupInboxConnectionMachine(t *testing.T) {
	for machine, want := range map[string]string{"second": "second", "": "server"} {
		hub := &placementHub{inboxModelTestHub: newInboxModelTestHub(), machine: machine}
		store := &failingReconcileStore{}
		service := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: t.Logf})
		result := service.Tool(t.Context(), assistant.ToolCall{Name: "persona_settings", MachineID: "server", Arguments: json.RawMessage(`{"action":"test","key":"model_config.inbox.agent","value":"launcher.claude"}`)})
		if result.IsError || hub.checked != want {
			t.Fatalf("machine %q: checked %q, want %q: %+v", machine, hub.checked, want, result)
		}
	}
}

func TestInboxRetryRecordsBackup(t *testing.T) {
	hub := &placementHub{inboxModelTestHub: newInboxModelTestHub(), offline: true}
	store := &failingReconcileStore{items: map[string][]byte{}}
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "machine_fallbacks": []string{"second"}}); err != nil {
		t.Fatal(err)
	}
	seedFailedInboxItem(t, store, "retry", "", time.Now().UTC())
	seedInboxAgentModelSetting(t, store, w.ModelBinding{Provider: "launcher.claude"})
	service := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: t.Logf})
	postInboxRetry(t, service, "retry")
	waitUntil(t, 5*time.Second, "backup handling event", func() bool {
		item := readStoredInboxItem(t, store, "retry")
		for _, event := range item.Chain {
			if event.Kind == assistant.ChainHandling && event.Detail == "second" && item.Agent.MachineID == "second" {
				return true
			}
		}
		return false
	})
}
