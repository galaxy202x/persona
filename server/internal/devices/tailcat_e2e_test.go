package devices

import (
	"context"
	"io"
	"log"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devices/devicestest"
	"github.com/nwverse/persona/server/internal/proto"
)

// The whole way with real personad binaries over Tailscale's public relays: a machine the hub cannot ssh to is set up
// with `personad node tailcat init`, its resident node serves the hub over tailcat, and "Redeploy" sends it the hub's
// build over tailcat too. Needs the network and two builds of personad:
//
//	go build -ldflags "-X main.version=v1" -o /tmp/personad-v1 ./cmd/personad
//	go build -ldflags "-X main.version=v2" -o /tmp/personad-v2 ./cmd/personad
//	PERSONA_TEST_TAILCAT=1 PERSONA_TEST_V1=/tmp/personad-v1 PERSONA_TEST_V2=/tmp/personad-v2 go test ./internal/devices -run TailcatEndToEnd
func TestTailcatEndToEnd(t *testing.T) {
	devicestest.CheckTailcatUpgrade(t, func(ctx context.Context, addr string, output io.Writer) devicestest.TailcatManager {
		// The hub: ssh to that machine does not work (no such host); tailcat does.
		h := newTestDevices(t)
		h.cfg.HubVersion = "v2"
		h.opts.OnConnected = func(string) { h.changed() }
		h.logf = log.New(output, "", 0).Printf
		t.Cleanup(h.closeTailcat)
		m := newMachine(h, MachineConfig{ID: "box", Name: "Box", Kind: "ssh", SSHHost: "persona-e2e.invalid", TailcatAddr: addr})
		runMachine(t, m)
		return devicestest.TailcatManager{Changed: h.reportDue, Snapshot: m.snapshot, Call: m.call, Deploy: m.startDeploy, BinaryDir: nodeBinaryDir,
			Disconnected: func() <-chan struct{} {
				m.mu.Lock()
				defer m.mu.Unlock()
				return m.peer.Done()
			}}
	})
}

func waitMachine(t *testing.T, m *Machine, within time.Duration, ok func(proto.Machine) bool) proto.Machine {
	t.Helper()
	return devicestest.WaitMachine(t, m.snapshot, m.d.reportDue, within, ok)
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	devicestest.CopyFile(t, from, to)
}
