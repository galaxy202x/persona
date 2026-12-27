package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/larkxdm"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/rpc"
)

type coldStartInventory struct {
	*repositorystore.Store
	reads atomic.Int32
}

var _ records.WindowStore = (*coldStartInventory)(nil)

func (s *coldStartInventory) ResidentTodoIDs(context.Context, time.Time) ([]string, error) {
	s.reads.Add(1)
	return nil, context.DeadlineExceeded
}

func TestRegisteredStartWithoutOriginSharesColdInventoryFailure(t *testing.T) {
	store := &coldStartInventory{Store: repositorystore.New(openIntegrationManagerDB(t))}
	hub := &kbVisitorHub{trustSettingsTestHub: newTrustSettingsTestHub(assistant.Device{ID: "server", Online: true, Reachable: true})}
	svc := assistant.New(assistant.Options{Hub: hub, Devices: devices.New(devices.Options{}),
		Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
	t.Cleanup(svc.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	// The node has received the start, but the manager cannot persist its
	// origin until the node returns. Discovery still needs visitor evidence.
	hub.during = map[string]func(){"": func() {
		session := hub.last() // The runtime chooses the ID while the start is registered.
		var origins map[string]json.RawMessage
		if _, err := store.Setting(ctx, "assistant.origins", &origins); err != nil || origins[session] != nil || store.reads.Load() != 0 {
			t.Errorf("expected a pending start with cold inventory: %v, reads=%d", err, store.reads.Load())
			return
		}
		const callers = 8
		done := make(chan struct{}, callers)
		for range callers {
			go func() {
				defer func() { done <- struct{}{} }()
				raw, _ := json.Marshal(map[string]any{"session_id": session, "assistant": true})
				out, handled, err := svc.NodeRequest(ctx, "server", assistantwire.NodeMCPTools, raw)
				if err != nil || !handled {
					t.Errorf("discovery: handled=%v, err=%v", handled, err)
					return
				}
				data, err := json.Marshal(out)
				var reply assistantwire.MCPToolsReply
				if err != nil || json.Unmarshal(data, &reply) != nil || len(reply.Tools) == 0 {
					t.Errorf("missing restricted catalog: %v", err)
					return
				}
				for _, tool := range reply.Tools {
					if !larkxdm.VisitorAllows(tool.Name, true) {
						t.Errorf("unknown visitor identity exposed %q", tool.Name)
						return
					}
				}
			}()
		}
		for range callers {
			select {
			case <-done:
			case <-ctx.Done():
				t.Error("pending discovery stalled")
				return
			}
		}
	}}
	if _, err := svc.Start(ctx, assistant.StartParams{MachineID: "server", Text: "Start a conversation", Untitled: true}); err != nil {
		t.Fatal(err)
	}
	if got := store.reads.Load(); got != 1 {
		t.Fatalf("inventory scans = %d, want one shared failure", got)
	}

	// Preassigned IDs need ownership evidence even before dispatch.
	_, err := svc.Start(ctx, assistant.StartParams{MachineID: "server", Text: "Check ownership", NewSessionID: "preassigned", Untitled: true})
	if refusal, ok := errors.AsType[*rpc.Error](err); !ok || refusal.Code != larkxdm.ErrOwnershipUnavailable.Code {
		t.Fatalf("unverified preassigned start: %v", err)
	}
}
