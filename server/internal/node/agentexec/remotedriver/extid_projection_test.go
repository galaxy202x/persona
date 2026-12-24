package remotedriver

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func extIDDescriptor(version int, name, claimedExtID string) *proto.DriverDescriptorWire {
	return &proto.DriverDescriptorWire{
		Version:     version,
		DisplayName: name,
		ExtID:       proto.DriverExtID(claimedExtID),
		RuntimeID:   "claimed-runtime",
		Behaviors:   &proto.DriverBehaviorsWire{FirstMessageDirectStart: true},
	}
}

func TestRelayExtIDIsAuthoritativeOnAttachUpdateAndProjection(t *testing.T) {
	r := &agentexec.Registry{}
	peer := newUpdatePeer(t)
	b := NewBridge(r)
	hello := NewNodeHello(peer, "ext.acme.myagent", "myagent", "Acme", true, true, true, true, true,
		extIDDescriptor(1, "Acme v1", "forged-publisher"), 0).WithExtID("acme")
	reg, err := b.AttachNode(hello)
	if err != nil {
		t.Fatalf("AttachNode: %v", err)
	}
	key := reg.Key()

	assertExt := func(wantName string, wantVersion int) {
		t.Helper()
		d, ok := r.Descriptors.Lookup(key)
		if !ok {
			t.Fatalf("descriptor missing for %v", key)
		}
		if d.Identity.ExtID != "acme" {
			t.Fatalf("stored ext id = %q, want acme", d.Identity.ExtID)
		}
		if d.Identity.RuntimeID != agentexec.RuntimeID("ext.acme.myagent") {
			t.Fatalf("runtime id = %q, want bound peer id", d.Identity.RuntimeID)
		}
		if d.Presentation.DisplayName != wantName || d.Version != wantVersion {
			t.Fatalf("descriptor = version %d name %q, want %d/%q", d.Version, d.Presentation.DisplayName, wantVersion, wantName)
		}
		l := proto.Launcher{Name: "acme-local", Agent: "myagent", Source: "ext.acme.myagent", PromptOptional: true}
		w := r.WireForLauncher(l)
		if w == nil || w.ExtID != "acme" || w.DisplayName != wantName {
			t.Fatalf("launcher projection = %+v, want acme/%q", w, wantName)
		}
	}
	assertExt("Acme v1", 1)

	next := extIDDescriptor(2, "Acme v2", "another-forged-publisher")
	if err := b.UpdateDescriptor(peer, descriptorParams(t, next)); err != nil {
		t.Fatalf("UpdateDescriptor: %v", err)
	}
	assertExt("Acme v2", 2)

	// Detach revokes the hot-swapped generation, not just the hello handle.
	b.DetachPeer(peer)
	if _, ok := r.Descriptors.Lookup(key); ok {
		t.Fatalf("descriptor survived DetachPeer for %v", key)
	}
	l := proto.Launcher{Name: "acme-local", Agent: "myagent", Source: "ext.acme.myagent"}
	if w := r.WireForLauncher(l); w != nil {
		t.Fatalf("launcher projection after detach = %+v, want nil", w)
	}
}

func TestDirectDriverWithoutRelayExtKeepsDeclaredExtID(t *testing.T) {
	r := &agentexec.Registry{}
	peer := newUpdatePeer(t)
	b := NewBridge(r)
	reg, err := b.AttachNode(NewNodeHello(peer, "localdriver", "local", "Local", false, false, false, false, true,
		extIDDescriptor(1, "Local Driver", "declared-publisher"), 0))
	if err != nil {
		t.Fatalf("AttachNode: %v", err)
	}
	t.Cleanup(func() { b.DetachPeer(peer) })
	d, ok := r.Descriptors.Lookup(reg.Key())
	if !ok || d.Identity.ExtID != "declared-publisher" {
		t.Fatalf("direct descriptor identity = %+v, want declared ext id preserved", d.Identity)
	}
}

func TestWireForLauncherRacesDescriptorUpdates(t *testing.T) {
	r := &agentexec.Registry{}
	peer := newUpdatePeer(t)
	b := NewBridge(r)
	reg, err := b.AttachNode(NewNodeHello(peer, "ext.acme.race", "race", "Race", false, false, false, false, true,
		extIDDescriptor(1, "Race v0", "forged"), 0).WithExtID("acme"))
	if err != nil {
		t.Fatalf("AttachNode: %v", err)
	}
	t.Cleanup(func() { b.DetachPeer(peer) })

	l := proto.Launcher{Name: "race", Agent: "race", Source: "ext.acme.race"}
	var wg sync.WaitGroup
	wg.Add(4)
	for range 4 {
		go func() {
			defer wg.Done()
			for range 100 {
				w := r.WireForLauncher(l)
				if w == nil || w.ExtID != "acme" {
					t.Errorf("concurrent projection = %+v, want acme descriptor", w)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 1; i <= 100; i++ {
			desc := extIDDescriptor(i+1, fmt.Sprintf("Race v%d", i), "forged")
			raw, err := json.Marshal(descriptorChangedParams{Descriptor: desc})
			if err != nil {
				t.Errorf("marshal update %d: %v", i, err)
				return
			}
			if err := b.UpdateDescriptor(peer, raw); err != nil {
				t.Errorf("UpdateDescriptor %d: %v", i, err)
				return
			}
		}
	}()
	wg.Wait()

	d, ok := r.Descriptors.Lookup(reg.Key())
	if !ok || d.Presentation.DisplayName != "Race v100" || d.Identity.ExtID != "acme" {
		t.Fatalf("final descriptor = ok %v %+v", ok, d)
	}
}
