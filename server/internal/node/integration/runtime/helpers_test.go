package runtime

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

type e2eHelloCaps struct {
	Start     bool `json:"start,omitempty"`
	Send      bool `json:"send,omitempty"`
	Interrupt bool `json:"interrupt,omitempty"`
	Close     bool `json:"close,omitempty"`
	DriverSPI bool `json:"driver_spi,omitempty"`
}

// waitFor polls ready on a short timer until it reports true or the deadline expires.
func waitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if ready() {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		select {
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func waitDescriptorKeys(t *testing.T, reg *agentexec.Registry, want int) []agentexec.AdapterKey {
	t.Helper()
	var keys []agentexec.AdapterKey
	waitFor(t, "the expected descriptor keys", func() bool {
		keys = reg.Descriptors.Keys()
		return len(keys) == want
	})
	return keys
}
