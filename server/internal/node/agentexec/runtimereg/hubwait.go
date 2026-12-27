package runtimereg

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agentutil"
)

// defaultHubSwitchWindow is how long after the hub went away a runtime tool
// call still waits for the next hub connection: the apps' own grace after a
// restart (30 s), well past a slot switch (under 2 s) and a plain restart.
const defaultHubSwitchWindow = 30 * time.Second

// HubGate tracks when the hub connection went away so runtime tool calls can
// wait out a planned restart or slot switch. Callers synchronize access under
// their own lock.
type HubGate struct {
	back   chan struct{}
	lost   time.Time
	window time.Duration
}

// SetWindow overrides the switch wait window for this gate; non-positive values
// restore defaultHubSwitchWindow.
func (g *HubGate) SetWindow(d time.Duration) {
	if g == nil {
		return
	}
	g.window = d
}

func (g *HubGate) switchWindow() time.Duration {
	if g == nil || g.window <= 0 {
		return defaultHubSwitchWindow
	}
	return g.window
}

// Up marks a hub connection present and wakes any waiters.
func (g *HubGate) Up() {
	if g == nil {
		return
	}
	if g.back != nil {
		close(g.back)
		g.back = nil
	}
	g.lost = time.Time{}
}

// Down records the first hub loss at now; a subsequent loss before Up keeps the
// original deadline so a flap never extends the switch window.
func (g *HubGate) Down(now time.Time) {
	if g == nil {
		return
	}
	if g.back == nil {
		g.back = make(chan struct{})
		g.lost = now
	}
}

// WaitState returns the channel closed on reconnection and the remaining switch
// wait budget relative to now. A nil channel means no hub loss is being waited
// on (either a hub is attached or none was ever attached). A backward wall-clock
// step before lost expires the wait budget so callers do not stall past the window.
func (g *HubGate) WaitState(now time.Time) (<-chan struct{}, time.Duration) {
	if g == nil || g.back == nil {
		return nil, 0
	}
	elapsed := now.Sub(g.lost)
	if elapsed < 0 {
		return g.back, 0
	}
	return g.back, g.switchWindow() - elapsed
}

// AwaitHub returns the current hub endpoint, waiting while the hub is switching
// (gone for less than the gate's switch window). probe reads the endpoint and
// gate wait state atomically under the host's lock; current checks the endpoint
// once more if the switch window timer expires.
func AwaitHub[T any](
	ctx context.Context,
	probe func() (ep T, ok bool, back <-chan struct{}, left time.Duration),
	current func() (T, bool),
) (T, bool) {
	var zero T
	if probe == nil {
		return zero, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		ep, ok, back, left := probe()
		if ok {
			return ep, true
		}
		if back == nil || left <= 0 {
			return zero, false
		}
		timer := time.NewTimer(left)
		select {
		case <-back: // attached; it may be gone again by the time it is read: look once more
			timer.Stop()
		case <-timer.C:
			if current == nil {
				return zero, false
			}
			return current()
		case <-ctx.Done():
			timer.Stop()
			return zero, false
		}
	}
}

// MCPOpID returns the caller's trimmed operation id when non-empty, or mints a
// fresh UUID so each tool call carries a unique id to the hub.
func MCPOpID(id string) string {
	if id = strings.TrimSpace(id); id != "" {
		return id
	}
	return agentutil.NewUUID()
}
