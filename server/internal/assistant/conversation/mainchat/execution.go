package mainchat

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const executionKey = "assistant.main_execution"

// executionView is the reply of the main-runtime view, and the observation as it is stored.
type executionView struct {
	SessionID string `json:"session_id,omitempty"`
	MachineID string `json:"machine_id,omitempty"` // routing only, never a location
	Proxy     string `json:"proxy,omitempty"`
	proto.AssistantExecution
}

// Execution is where the main conversation runs, as JSON for the apps. The zero Execution knows nothing.
type Execution struct{ view executionView }

func (e Execution) MarshalJSON() ([]byte, error) { return json.Marshal(e.view) }

// executionBook is the last confirmed observation, kept across link and manager restarts.
type executionBook struct {
	mu     sync.Mutex
	last   executionView
	loaded bool
}

// Execution asks the main conversation's machine where it runs; the last observation answers for one that is off.
func (c *Chat) Execution(ctx context.Context) Execution {
	return Execution{view: c.observe(ctx)}
}

func (c *Chat) observe(ctx context.Context) executionView {
	now := c.profiles.Profile(ctx)
	main := now.selection.main
	out := executionView{SessionID: main, AssistantExecution: proto.AssistantExecution{State: proto.ExecutionUnknown}}
	out.MachineID = c.sessions.ConfirmedMachine(ctx, now.selection, now.machine)
	if out.MachineID == "" {
		return out
	}
	if now.selection.machine == "" {
		// Remember a legacy main that was confirmed while its row was still available.
		machine := out.MachineID
		_ = c.profiles.Amend(ctx, func(p Profile) (Selection, error) { return p.selection.Bound(main, machine), nil })
	}
	// The hub can move ownership before its configuration event arrives here.
	d, exists := c.core.Device(ctx, out.MachineID)
	if !exists {
		out.MachineID = "" // the manager may no longer own this device
		return out
	}
	if !d.Online && !d.Reachable {
		out.State = proto.ExecutionOffline
	} else {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := c.core.Call(cctx, out.MachineID, assistantwire.DeviceAssistantExecution, map[string]string{"session_id": main}, &out.AssistantExecution)
		cancel()
		if err != nil || out.State == "" {
			out.AssistantExecution = proto.AssistantExecution{State: proto.ExecutionUnknown}
		}
	}
	if out.Source == "runtime" {
		out.Proxy = d.Name
	}
	return c.withLast(ctx, out)
}

// withLast keeps one confirmed observation per manager. A newer observation of a runtime without a location replaces
// any old one.
func (c *Chat) withLast(ctx context.Context, out executionView) executionView {
	b := &c.execution
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.profiles.Profile(ctx).selection.main != out.SessionID {
		return out
	}
	st := c.core.Store()
	if !b.loaded {
		if st == nil {
			b.loaded = true
		} else if _, err := st.Setting(ctx, executionKey, &b.last); err == nil {
			b.loaded = true
		}
	}
	last := b.last
	same := last.SessionID == out.SessionID && last.MachineID == out.MachineID
	if out.State == proto.ExecutionOffline || out.State == proto.ExecutionStopped {
		if same && (out.Source == "" || out.Source == last.Source) &&
			(out.Harness == "" || out.Harness == last.Harness) {
			if out.Location == nil {
				out.Location = last.Location
			}
			if out.Harness == "" {
				out.Harness, out.HarnessLabel = last.Harness, last.HarnessLabel
			}
			if out.Source == "" {
				out.Source, out.Proxy = last.Source, last.Proxy
			}
		}
		return out
	}
	if out.State != proto.ExecutionRunning || out.Source == "" {
		return out
	}
	if same && last.State == out.State && last.Source == out.Source && last.Proxy == out.Proxy &&
		last.Harness == out.Harness && last.HarnessLabel == out.HarnessLabel && sameLocation(last.Location, out.Location) {
		return out
	}
	if st == nil || st.PutSetting(ctx, executionKey, out) == nil {
		b.last = out
	}
	return out
}

func sameLocation(a, b *proto.ExecutionLocation) bool {
	return a == b || a != nil && b != nil && *a == *b
}
