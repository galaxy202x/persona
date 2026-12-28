package devices

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/devices/devicestest"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/testkit"
)

func TestIsolatedHotUpdateProbe(t *testing.T) {
	testkit.Slow(t, "sends once per second across two isolated transport replacements")
	for _, via := range []string{"tailcat", kindLink} {
		t.Run(via, func(t *testing.T) {
			devicestest.CheckHotUpdate(t, via, func(p *devicestest.ProbeNode) devicestest.ProbeTarget {
				p.Handle = (&updatingNode{expected: p.Payload, stayOld: true, committed: p.Committed}).handle
				d := newTestDevices(t)
				st := newHeldMem()
				d.opts.Store, d.held.ctx = st, t.Context()
				d.opts.OnConnected = p.Connected
				var m *Machine
				if via == kindLink {
					d.Configure(devicewire.Config{HubID: "hub-test", HubVersion: "new-build", Machines: []json.RawMessage{linkEntry("Probe")}})
					m = d.cfgMachine("lap")
					dialTestLinkOpening(t, d, link.Message{Type: "hello", Machine: "lap", Version: "test"}, testNodeOverLink(t, d, "lap", p.Dial))
				} else {
					d.cfg.HubVersion = "new-build"
					d.cfg.TailcatDERPMapURL = p.Key.DERPMapURL
					d.tailcat.url, d.tailcat.d = p.Key.DERPMapURL, p.Dialer
					m = newMachine(d, MachineConfig{ID: "probe", Kind: via, TailcatAddr: string(p.Key.Addr())})
					d.addEntry(m)
					runMachine(t, m)
				}
				return devicestest.ProbeTarget{MachineID: m.cfg.ID, Snapshot: m.snapshot, Call: d.Call, HeldCount: func() int { return len(st.all()) }, Hold: func(ctx context.Context, id, session string) error {
					m.mu.Lock()
					m.updateHandoff = true
					m.mu.Unlock()
					_, err := d.Call(ctx, heldSend(m.cfg.ID, session, id, id))
					m.mu.Lock()
					m.updateHandoff = false
					m.mu.Unlock()
					return err
				}, Deploy: func(ctx context.Context, bin string) error {
					run, err := m.startRPCDeploymentRun(nodePackage{Version: "new-build", path: bin}, nil)
					if err != nil {
						return err
					}
					return m.waitDeploy(ctx, run)
				}}
			})
		})
	}
}
