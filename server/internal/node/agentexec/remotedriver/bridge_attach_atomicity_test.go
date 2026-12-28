package remotedriver

import (
	"errors"
	"net"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

type fataler interface {
	Helper()
	Fatalf(format string, args ...any)
}

func newTempPeer() (*rpc.Peer, func()) {
	a, b := net.Pipe()
	return rpc.New("attach-test", a), func() { _ = a.Close(); _ = b.Close() }
}

func assertAllDynamicCapabilitiesPointTo(t fataler, r *agentexec.Registry, key agentexec.AdapterKey, want *Driver, builtinDesc bool, wantDescName string) {
	t.Helper()
	if !builtinDesc {
		d, ok := r.Descriptors.Lookup(key)
		if !ok {
			t.Fatalf("Descriptors missing for %v", key)
		}
		if wantDescName != "" && d.Presentation.DisplayName != wantDescName {
			t.Fatalf("Descriptors display name = %q, want %q", d.Presentation.DisplayName, wantDescName)
		}
	}
	check := func(name string, got any, ok bool) {
		t.Helper()
		if !ok {
			t.Fatalf("%s missing for %v", name, key)
		}
		if got != want {
			t.Fatalf("%s points to wrong driver %p, want %p", name, got, want)
		}
	}
	{
		v, ok := r.Starters.LookupDynamic(key)
		check("Starters", v, ok)
	}
	{
		v, ok := r.Senders.LookupDynamic(key)
		check("Senders", v, ok)
	}
	{
		v, ok := r.Interrupters.LookupDynamic(key)
		check("Interrupters", v, ok)
	}
	{
		v, ok := r.Closers.LookupDynamic(key)
		check("Closers", v, ok)
	}
	{
		v, ok := r.Discoverers.LookupDynamic(key)
		check("Discoverers", v, ok)
	}
	{
		v, ok := r.ModelInvokers.LookupDynamic(key)
		check("ModelInvokers", v, ok)
	}
	{
		v, ok := r.UsageReaders.LookupDynamic(key)
		check("UsageReaders", v, ok)
	}
	{
		v, ok := r.Checkpointers.LookupDynamic(key)
		check("Checkpointers", v, ok)
	}
	{
		v, ok := r.Restorers.LookupDynamic(key)
		check("Restorers", v, ok)
	}
}

func assertAllDynamicCapabilitiesAbsent(t fataler, r *agentexec.Registry, key agentexec.AdapterKey, builtinDesc bool) {
	t.Helper()
	if !builtinDesc {
		if _, ok := r.Descriptors.LookupDynamic(key); ok {
			t.Fatalf("Descriptors still present for %v", key)
		}
	}
	if _, ok := r.Starters.LookupDynamic(key); ok {
		t.Fatalf("Starters still present for %v", key)
	}
	if _, ok := r.Senders.LookupDynamic(key); ok {
		t.Fatalf("Senders still present for %v", key)
	}
	if _, ok := r.Interrupters.LookupDynamic(key); ok {
		t.Fatalf("Interrupters still present for %v", key)
	}
	if _, ok := r.Closers.LookupDynamic(key); ok {
		t.Fatalf("Closers still present for %v", key)
	}
	if _, ok := r.Discoverers.LookupDynamic(key); ok {
		t.Fatalf("Discoverers still present for %v", key)
	}
	if _, ok := r.ModelInvokers.LookupDynamic(key); ok {
		t.Fatalf("ModelInvokers still present for %v", key)
	}
	if _, ok := r.UsageReaders.LookupDynamic(key); ok {
		t.Fatalf("UsageReaders still present for %v", key)
	}
	if _, ok := r.Checkpointers.LookupDynamic(key); ok {
		t.Fatalf("Checkpointers still present for %v", key)
	}
	if _, ok := r.Restorers.LookupDynamic(key); ok {
		t.Fatalf("Restorers still present for %v", key)
	}
}

// When Descriptors is owned by a built-in adapter, the remaining 9 dynamic
// capability tables must still enforce monotonic serial ordering so a late
// lower-serial reconnect cannot overwrite or subsequently revoke the higher-
// serial owner's slots.
func TestAttachBuiltinDescriptorStillEnforcesSerialFence(t *testing.T) {
	r := &agentexec.Registry{}
	key := testKey("traex")
	builtinDesc := agentexec.DriverDescriptor{
		Identity: agentexec.Identity{Family: key.Family, Protocol: key.Protocol},
	}
	if err := r.Descriptors.Register(key, builtinDesc); err != nil {
		t.Fatal(err)
	}
	b := NewBridge(r)

	peerB := newUpdatePeer(t)
	peerA := newUpdatePeer(t)

	regB, err := b.AttachNode(NewNodeHello(peerB, "traex", "agent-traex", "B",
		true, true, true, true, true, validUpdateWire(2, "B"), 2))
	if err != nil {
		t.Fatalf("AttachNode B (serial=2): %v", err)
	}
	assertAllDynamicCapabilitiesPointTo(t, r, key, regB.Driver(), true, "")

	regA, err := b.AttachNode(NewNodeHello(peerA, "traex", "agent-traex", "A",
		true, true, true, true, true, validUpdateWire(1, "A"), 1))
	if !errors.Is(err, ErrPeerSuperseded) {
		t.Fatalf("late low-serial AttachNode A err = %v, want ErrPeerSuperseded", err)
	}
	if regA != nil {
		t.Fatalf("superseded AttachNode A returned non-nil registration")
	}

	assertAllDynamicCapabilitiesPointTo(t, r, key, regB.Driver(), true, "")

	// A's disconnect cleanup must not remove any of B's capability slots.
	b.DetachPeer(peerA)
	assertAllDynamicCapabilitiesPointTo(t, r, key, regB.Driver(), true, "")

	b.DetachPeer(peerB)
	assertAllDynamicCapabilitiesAbsent(t, r, key, true)
}

// Concurrent same-key AttachNode calls (older serial=1 vs newer serial=2) must
// register all 10 tables atomically: serial=1 must never overwrite serial=2's
// capability tables after serial=2 claims Descriptors, and detaching peerA must
// never revoke any capability slot belonging to peerB.
func TestAttachConcurrentSameKeyAtomicAcrossAllTables(t *testing.T) {
	for iter := range 250 {
		r := &agentexec.Registry{}
		b := NewBridge(r)
		peerA, closeA := newTempPeer()
		peerB, closeB := newTempPeer()

		hA := NewNodeHello(peerA, "traex", "agent-traex", "A",
			true, true, true, true, true, validUpdateWire(1, "A"), 1)
		hB := NewNodeHello(peerB, "traex", "agent-traex", "B",
			true, true, true, true, true, validUpdateWire(2, "B"), 2)

		var (
			regA, regB *Registration
			errA, errB error
			wg         sync.WaitGroup
		)
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			regA, errA = b.AttachNode(hA)
		}()
		go func() {
			defer wg.Done()
			<-start
			regB, errB = b.AttachNode(hB)
		}()
		close(start)
		wg.Wait()

		if errB != nil || regB == nil {
			closeA()
			closeB()
			t.Fatalf("iter %d: higher-serial B AttachNode failed: reg=%v err=%v", iter, regB, errB)
		}
		if errA != nil && !errors.Is(errA, ErrPeerSuperseded) {
			closeA()
			closeB()
			t.Fatalf("iter %d: unexpected errA = %v", iter, errA)
		}
		_ = regA
		key := regB.Key()

		// All 10 tables must consistently point to B before and after A detaches.
		assertAllDynamicCapabilitiesPointTo(t, r, key, regB.Driver(), false, "B")
		b.DetachPeer(peerA)
		assertAllDynamicCapabilitiesPointTo(t, r, key, regB.Driver(), false, "B")

		b.DetachPeer(peerB)
		assertAllDynamicCapabilitiesAbsent(t, r, key, false)
		closeA()
		closeB()
	}
}

// Property test over arbitrary serial orderings, concurrent reconnect races,
// builtin-descriptor configurations, and detach orders: all dynamic tables stay
// single-owner consistent, lower-serial late attaches never clobber a newer
// owner, and full teardown leaves zero leaked slots or map entries.
func TestRapidBridgeAttachSerialAndAtomicTables(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		builtinDesc := rapid.Bool().Draw(rt, "builtin_desc")
		r := &agentexec.Registry{}
		key := testKey("traex")
		if builtinDesc {
			if err := r.Descriptors.Register(key, agentexec.DriverDescriptor{
				Identity: agentexec.Identity{Family: key.Family, Protocol: key.Protocol},
			}); err != nil {
				rt.Fatal(err)
			}
		}
		b := NewBridge(r)

		n := rapid.IntRange(2, 5).Draw(rt, "conns")
		peers := make([]*rpc.Peer, n)
		for i := range n {
			p, closeP := newTempPeer()
			peers[i] = p
			defer closeP()
		}
		serials := make([]int, n)
		for i := range n {
			serials[i] = rapid.IntRange(1, 8).Draw(rt, "serial")
		}
		// Pick two distinct connections to race concurrently, then run the rest
		// sequentially in drawn order.
		iA := rapid.IntRange(0, n-1).Draw(rt, "race_a")
		iB := (iA + 1) % n
		if serials[iA] == serials[iB] {
			serials[iB] = serials[iA] + 1
		}

		makeHello := func(idx int) NodeHello {
			name := "conn-" + string(rune('A'+idx))
			return NewNodeHello(peers[idx], "traex", "agent-traex", name,
				true, true, true, true, true, validUpdateWire(serials[idx], name), serials[idx])
		}

		var wg sync.WaitGroup
		regs := make([]*Registration, n)
		errs := make([]error, n)
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			regs[iA], errs[iA] = b.AttachNode(makeHello(iA))
		}()
		go func() {
			defer wg.Done()
			<-start
			regs[iB], errs[iB] = b.AttachNode(makeHello(iB))
		}()
		close(start)
		wg.Wait()

		winner := iA
		loser := iB
		if serials[iB] > serials[iA] {
			winner, loser = iB, iA
		}
		if errs[winner] != nil || regs[winner] == nil {
			rt.Fatalf("higher-serial conn %d (serial=%d) failed: %v", winner, serials[winner], errs[winner])
		}
		if errs[loser] != nil && !errors.Is(errs[loser], ErrPeerSuperseded) {
			rt.Fatalf("lower-serial conn %d (serial=%d) unexpected err: %v", loser, serials[loser], errs[loser])
		}
		ownerIdx := winner
		ownerSerial := serials[winner]
		assertAllDynamicCapabilitiesPointTo(rt, r, key, regs[ownerIdx].Driver(), builtinDesc, "")

		// Attach remaining connections sequentially.
		for i := range n {
			if i == iA || i == iB {
				continue
			}
			reg, err := b.AttachNode(makeHello(i))
			regs[i], errs[i] = reg, err
			if serials[i] < ownerSerial {
				if !errors.Is(err, ErrPeerSuperseded) {
					rt.Fatalf("conn %d (serial=%d < owner %d) err = %v, want ErrPeerSuperseded", i, serials[i], ownerSerial, err)
				}
			} else {
				if err != nil || reg == nil {
					rt.Fatalf("conn %d (serial=%d >= owner %d) err = %v", i, serials[i], ownerSerial, err)
				}
				ownerIdx = i
				ownerSerial = serials[i]
			}
			assertAllDynamicCapabilitiesPointTo(rt, r, key, regs[ownerIdx].Driver(), builtinDesc, "")
		}

		// Detach all non-owners first: owner must retain every capability slot.
		for i := range n {
			if i == ownerIdx {
				continue
			}
			b.DetachPeer(peers[i])
			assertAllDynamicCapabilitiesPointTo(rt, r, key, regs[ownerIdx].Driver(), builtinDesc, "")
		}

		// Detach the owner: all dynamic slots and internal maps must be empty.
		b.DetachPeer(peers[ownerIdx])
		assertAllDynamicCapabilitiesAbsent(rt, r, key, builtinDesc)
		b.mu.Lock()
		activeLen := len(b.active)
		descOwnerLen := len(b.descriptorOwners)
		keyOwnerLen := len(b.keyOwners)
		b.mu.Unlock()
		if activeLen != 0 || descOwnerLen != 0 || keyOwnerLen != 0 {
			rt.Fatalf("leaked bridge state after full detach: active=%d descriptorOwners=%d keyOwners=%d", activeLen, descOwnerLen, keyOwnerLen)
		}
	})
}

var _ = proto.DriverFamilyTraex
