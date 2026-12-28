package remotedriver

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// PeerConn adapts a *rpc.Peer (the node-side runtime.sock connection) to Conn.
// The peer already implements Call and Done; only the hello Info is added.
type PeerConn struct {
	peer *rpc.Peer
	info Info
}

// NewPeerConn wraps one live JSON-RPC peer.
func NewPeerConn(peer *rpc.Peer, info Info) *PeerConn {
	return &PeerConn{peer: peer, info: info}
}

var _ Conn = (*PeerConn)(nil)

func (c *PeerConn) Call(ctx context.Context, method string, params, out any) error {
	return c.peer.Call(ctx, method, params, out)
}

func (c *PeerConn) Done() <-chan struct{} { return c.peer.Done() }
func (c *PeerConn) Info() Info            { return c.info }

// Hello is the neutral hello facts the Bridge needs. The node maps its
// runtimeHello onto this value; remotedriver never imports the node package.
// Build it with NewHello; the fields stay private so callers cannot assemble
// a mismatched identity/capability pair.
type Hello struct {
	runtimeID   string
	agent       string
	protocol    string
	caps        Capabilities
	descriptor  *proto.DriverDescriptorWire
	displayName string
	// extID is the authenticated relay extension that owns this connection.
	// Empty for direct socket drivers, whose descriptor keeps its own ext id.
	extID string
	// serial is the node's monotonic connection order for this runtime. Zero
	// means the legacy/test shape with no ordering fence (last attach wins).
	serial int
}

// NewHello builds the neutral hello facts. An empty protocol defaults to
// agentexec.ProtocolCLI at attach time.
func NewHello(runtimeID, agent, protocol, displayName string, caps Capabilities, descriptor *proto.DriverDescriptorWire) Hello {
	return Hello{
		runtimeID:   runtimeID,
		agent:       agent,
		protocol:    protocol,
		caps:        caps,
		descriptor:  descriptor,
		displayName: displayName,
	}
}

// WithExtID stamps the authenticated relay extension on the hello. Attach
// overwrites any ext id claimed by the descriptor payload with this value.
func (h Hello) WithExtID(extID string) Hello {
	h.extID = extID
	return h
}

// Bridge attaches hello'd remote Drivers to one process agentexec.Registry
// and revokes them by generation. AttachNode tracks each live registration by
// its rpc.Peer so the node's disconnect cleanup can revoke with the peer alone;
// the generation handles are the ultimate guard against a stale late leave.
type Bridge struct {
	registry *agentexec.Registry

	mu     sync.Mutex
	active map[*rpc.Peer]*Registration
	// descriptorOwners is the one registration currently allowed to hot-update
	// and revoke each key's descriptor slot. A reconnect to the same key hands
	// ownership to the newest registration atomically with its generation bump;
	// the previous owner is then fenced, so its late descriptor event cannot
	// overwrite the new descriptor and its leave cannot revoke the new slot.
	descriptorOwners map[agentexec.AdapterKey]*Registration
	// keyOwners tracks the current owner per AdapterKey across all dynamic
	// capability tables (including keys whose Descriptors slot is builtin-owned)
	// so monotonic serial ordering fences every table atomically.
	keyOwners map[agentexec.AdapterKey]*Registration
}

// FeatureDriverSPI is the node hello feature that advertises support for the
// optional driver.* SPI namespace (docs/protocol/protocol.md). It mirrors the
// runtime SDK's FeatureDriverSPI literal; the server module does not import
// the separate SDK module.
const FeatureDriverSPI = "driver_spi"

// DriverSPIFeatures returns the hello features this bridge makes the node
// advertise on a local socket. It is nil-safe and empty when no registry is
// wired, so a RuntimeHost assembled without a driver bridge does not claim
// the namespace. The host appends this to its non-daemon feature list.
func (b *Bridge) DriverSPIFeatures() []string {
	if b == nil || b.registry == nil {
		return nil
	}
	return []string{FeatureDriverSPI}
}

// NewBridge binds a registry. A nil registry makes Attach fail closed.
func NewBridge(registry *agentexec.Registry) *Bridge {
	return &Bridge{
		registry:         registry,
		active:           map[*rpc.Peer]*Registration{},
		descriptorOwners: map[agentexec.AdapterKey]*Registration{},
		keyOwners:        map[agentexec.AdapterKey]*Registration{},
	}
}

// NodeHello is the node-side projection of one runtime.hello the Bridge needs.
// Build it with NewNodeHello; the fields stay private and the wire-bool to
// capability mapping stays inside remotedriver, so the node keeps passing its
// parsed hello shape. It carries the one Driver built for that hello.
type NodeHello struct {
	peer        *rpc.Peer
	driver      *Driver
	displayName string
	descriptor  *proto.DriverDescriptorWire
	extID       string
	// serial is the node connection's monotonic order (runtimeConn.serial).
	// Zero disables the late-attach ordering fence for callers/tests that do
	// not supply one.
	serial int
}

// NewNodeHello builds the node hello projection. The trailing serial is the
// node's monotonic connection order; pass 0 to keep last-attach-wins behavior.
func NewNodeHello(peer *rpc.Peer, runtimeID, agent, displayName string, start, send, interrupt, stop, driverSPI bool, descriptor *proto.DriverDescriptorWire, serial int) NodeHello {
	caps := Capabilities{}.
		WithStart(start).
		WithSend(send).
		WithInterrupt(interrupt).
		WithStop(stop).
		WithDiscover(true).
		WithModelInvoke(driverSPI).
		WithUsage(driverSPI).
		WithCheckpoint(driverSPI).
		WithRestore(driverSPI)
	return NodeHello{
		peer:        peer,
		driver:      New(NewPeerConn(peer, NewInfo(runtimeID, "", agent)), caps),
		displayName: displayName,
		descriptor:  descriptor,
		serial:      serial,
	}
}

// Driver is the connection's driver as of this hello, whether or not a bridge
// ever attaches it. The zero NodeHello has none.
func (h NodeHello) Driver() *Driver { return h.driver }

// WithExtID carries the node's authenticated relay extension id. It is the
// authoritative identity for descriptor projections; an empty id keeps the
// descriptor payload's own ext id (direct socket drivers).
func (h NodeHello) WithExtID(extID string) NodeHello {
	h.extID = extID
	return h
}

// AttachNode registers the hello's own Driver, tracking the
// registration by peer so the node can revoke with the dying peer alone. A nil
// Bridge or peer is a no-op success for callers that wire the registry lazily.
func (b *Bridge) AttachNode(h NodeHello) (*Registration, error) {
	if b == nil || h.peer == nil {
		return nil, nil
	}
	info := h.driver.Info()
	hello := NewHello(info.RuntimeID(), info.Agent(), "", h.displayName, h.driver.Capabilities(), h.descriptor).WithExtID(h.extID)
	hello.serial = h.serial
	return b.attach(h.driver, hello, h.peer)
}

// DetachPeer revokes the registration tracked for Peer, if any. The underlying
// table handles are generation-checked, so a late leave of a replaced peer never
// removes a newer reconnect's slot.
func (b *Bridge) DetachPeer(peer *rpc.Peer) {
	if b == nil || peer == nil {
		return
	}
	b.mu.Lock()
	reg := b.active[peer]
	delete(b.active, peer)
	b.mu.Unlock()
	if reg != nil {
		reg.Detach()
	}
}

// ObserveSessions feeds one runtime.sessions snapshot to the peer's Driver.
func (b *Bridge) ObserveSessions(peer *rpc.Peer, sessions []proto.Session) {
	if b == nil || peer == nil {
		return
	}
	b.mu.Lock()
	reg := b.active[peer]
	b.mu.Unlock()
	if reg != nil {
		reg.Driver().ObserveSessions(sessions)
	}
}

// Registration is one connection's set of dynamic table slots. Detach is
// generation-precise: a stale handle from an old connection never removes a
// newer reconnect's slot.
type Registration struct {
	driver      *Driver
	key         agentexec.AdapterKey
	displayName string
	// extID is the authenticated relay publisher, or empty for a direct
	// socket driver. Hot updates reapply it so a later payload cannot change
	// the publisher identity.
	extID string
	// serial is the node connection order that produced this registration.
	// It orders same-key reconnects so a late Attach from an older connection
	// cannot preempt a newer owner. Zero is the legacy/test shape.
	serial int
	// descriptorClaimed is true only after this registration successfully
	// registered a dynamic descriptor slot (never for a builtin-owned key).
	// It gates the strict owner requirement in UpdateDescriptor: a claimed
	// registration whose owner slot was deleted by the newer owner's detach is
	// stale and must not mint a ghost descriptor.
	descriptorClaimed bool
	revokes           []func()
	skipped           []string

	once sync.Once

	// Descriptor hot-update lifecycle. Every RegisterDynamic mints a fresh
	// generation handle, so the descriptor slot's revocation must use the
	// newest handle: revoking the hello-time handle after a hot replace is a
	// generation mismatch and would leak the updated slot on disconnect.
	// descMu also serializes a hot update against Detach so a late update can
	// never register a slot nothing will revoke.
	descMu       sync.Mutex
	descHandle   agentexec.Handle
	descActive   bool
	descDetached bool
}

// Driver is the registered capability implementation.
func (r *Registration) Driver() *Driver { return r.driver }

// Key is the AdapterKey the registration occupied.
func (r *Registration) Key() agentexec.AdapterKey { return r.key }

// SkippedTables names tables whose key was owned by a built-in and therefore
// stayed builtin-served. It is empty for a fresh external family.
func (r *Registration) SkippedTables() []string { return append([]string(nil), r.skipped...) }

// Detach revokes every slot this registration owns, exactly once.
func (r *Registration) Detach() {
	r.once.Do(func() {
		r.descMu.Lock()
		r.descDetached = true
		r.descMu.Unlock()
		for _, revoke := range r.revokes {
			revoke()
		}
	})
}

// setDescriptorHandle records the handle that currently owns the descriptor
// slot. It is the hello-time handle until a hot update replaces it.
func (r *Registration) setDescriptorHandle(h agentexec.Handle) {
	r.descMu.Lock()
	r.descHandle = h
	r.descActive = true
	r.descMu.Unlock()
}

// replaceDescriptor atomically swaps the bound descriptor and tracks the new
// generation handle for Detach. It fails once Detach has begun so a concurrent
// late update cannot leave an unreferenced slot behind.
func (r *Registration) replaceDescriptor(table *agentexec.Table[agentexec.DriverDescriptor], desc agentexec.DriverDescriptor) error {
	r.descMu.Lock()
	defer r.descMu.Unlock()
	if r.descDetached {
		return ErrRegistrationDetached
	}
	h, err := table.RegisterDynamic(r.key, desc)
	if err != nil {
		return err
	}
	r.descHandle = h
	r.descActive = true
	return nil
}

// revokeDescriptor unregisters the newest descriptor handle only when this
// registration still owns the key. The table's generation check is the second
// guard, but the owner check first prevents a superseded connection's leave
// from touching a slot a reconnect now owns (and from deleting the owner-map
// entry that still points at the newer registration).
func (r *Registration) revokeDescriptor(b *Bridge) {
	r.descMu.Lock()
	h := r.descHandle
	active := r.descActive
	r.descActive = false
	r.descMu.Unlock()
	if !active {
		return
	}
	b.mu.Lock()
	owns := b.descriptorOwners[r.key] == r
	if owns {
		delete(b.descriptorOwners, r.key)
	}
	b.mu.Unlock()
	if owns {
		_ = b.registry.Descriptors.Unregister(h)
	}
}

// revokeKeyOwner removes this registration from keyOwners when it is still the
// current owner for r.key.
func (r *Registration) revokeKeyOwner(b *Bridge) {
	b.mu.Lock()
	if b.keyOwners[r.key] == r {
		delete(b.keyOwners, r.key)
	}
	b.mu.Unlock()
}

// tableSlot is one capability table's dynamic registration binding.
type tableSlot struct {
	name    string
	enabled bool
	insert  func() (agentexec.Handle, error)
	revoke  func(agentexec.Handle)
}

// Attach registers a Driver of its own for conn; AttachNode registers the one the
// node's connection already holds.
func (b *Bridge) Attach(conn Conn, hello Hello) (*Registration, error) {
	return b.attach(New(conn, hello.caps), hello, nil)
}

// attach registers driver and its descriptor into the registry according to
// the advertised caps. Builtin-owned tables are skipped (built-in priority)
// rather than overwritten; the returned Registration still revokes the tables
// this call did own.
func (b *Bridge) attach(driver *Driver, hello Hello, peer *rpc.Peer) (*Registration, error) {
	if b == nil || b.registry == nil {
		return nil, errors.New("remotedriver: bridge has no registry")
	}
	family := agentexec.Family(hello.runtimeID)
	protocol := agentexec.Protocol(hello.protocol)
	if protocol == "" {
		protocol = agentexec.ProtocolCLI
	}
	key := agentexec.AdapterKey{Family: family, Protocol: protocol}
	if strings.TrimSpace(string(key.Family)) == "" || strings.TrimSpace(string(key.Protocol)) == "" {
		return nil, errors.New("remotedriver: cannot attach driver with empty runtime identity")
	}

	desc := agentexec.DriverDescriptorFromWire(hello.descriptor)
	// The resolved runtime id is authoritative for routing; a self-declared
	// descriptor family cannot move the slot to a different key.
	desc.Identity.Family = family
	desc.Identity.Protocol = protocol
	desc.Identity.RuntimeID = agentexec.RuntimeID(hello.runtimeID)
	if hello.extID != "" {
		// The relay authenticated this extension; the payload cannot claim a
		// different publisher identity.
		desc.Identity.ExtID = agentexec.ExtensionID(hello.extID)
	}
	if desc.Presentation.DisplayName == "" {
		desc.Presentation.DisplayName = hello.displayName
	}
	if desc.Presentation.DisplayName == "" {
		desc.Presentation.DisplayName = hello.runtimeID
	}

	caps := driver.Capabilities()
	reg := &Registration{driver: driver, key: key, displayName: desc.Presentation.DisplayName, serial: hello.serial, extID: hello.extID}

	slots := []tableSlot{
		{"descriptors", true,
			func() (agentexec.Handle, error) { return b.registry.Descriptors.RegisterDynamic(key, desc) },
			func(h agentexec.Handle) { _ = b.registry.Descriptors.Unregister(h) }},
		{"starters", caps.Has(CapStart),
			func() (agentexec.Handle, error) { return b.registry.Starters.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Starters.Unregister(h) }},
		{"senders", caps.Has(CapSend),
			func() (agentexec.Handle, error) { return b.registry.Senders.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Senders.Unregister(h) }},
		{"interrupters", caps.Has(CapInterrupt),
			func() (agentexec.Handle, error) { return b.registry.Interrupters.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Interrupters.Unregister(h) }},
		{"closers", caps.Has(CapStop),
			func() (agentexec.Handle, error) { return b.registry.Closers.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Closers.Unregister(h) }},
		{"discoverers", caps.Has(CapDiscover),
			func() (agentexec.Handle, error) { return b.registry.Discoverers.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Discoverers.Unregister(h) }},
		{"model_invokers", caps.Has(CapModelInvoke),
			func() (agentexec.Handle, error) { return b.registry.ModelInvokers.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.ModelInvokers.Unregister(h) }},
		{"usage_readers", caps.Has(CapUsage),
			func() (agentexec.Handle, error) { return b.registry.UsageReaders.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.UsageReaders.Unregister(h) }},
		{"checkpointers", caps.Has(CapCheckpoint),
			func() (agentexec.Handle, error) { return b.registry.Checkpointers.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Checkpointers.Unregister(h) }},
		{"restorers", caps.Has(CapRestore),
			func() (agentexec.Handle, error) { return b.registry.Restorers.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Restorers.Unregister(h) }},
	}
	// Hold b.mu across the serial fence check, every table's RegisterDynamic,
	// ownership updates, and peer tracking so concurrent same-key reconnects
	// commit all capability slots atomically in a single generation order and
	// never split ownership across tables or race with DetachPeer.
	b.mu.Lock()
	if b.descriptorOwners == nil {
		b.descriptorOwners = map[agentexec.AdapterKey]*Registration{}
	}
	if b.keyOwners == nil {
		b.keyOwners = map[agentexec.AdapterKey]*Registration{}
	}
	if b.active == nil {
		b.active = map[*rpc.Peer]*Registration{}
	}
	if hello.serial > 0 {
		if owner := b.keyOwners[key]; owner != nil && owner.serial > hello.serial {
			b.mu.Unlock()
			return nil, ErrPeerSuperseded
		}
	}
	var attachErr error
	for _, slot := range slots {
		if !slot.enabled {
			continue
		}
		handle, err := slot.insert()
		if err != nil {
			if errors.Is(err, agentexec.ErrBuiltinKey) {
				// Built-in priority: leave the builtin slot and skip this table.
				reg.skipped = append(reg.skipped, slot.name)
				continue
			}
			// Validated keys make this unreachable; fail closed rather than
			// returning a half-registered connection.
			attachErr = err
			break
		}
		if slot.name == "descriptors" {
			// The descriptor slot is replaced in place by
			// driver.descriptor.changed; Detach revokes the newest generation
			// handle only while this registration still owns the key.
			b.descriptorOwners[key] = reg
			reg.descriptorClaimed = true
			reg.setDescriptorHandle(handle)
			reg.revokes = append(reg.revokes, func() { reg.revokeDescriptor(b) })
			continue
		}
		reg.revokes = append(reg.revokes, func() { slot.revoke(handle) })
	}
	if attachErr != nil {
		b.mu.Unlock()
		reg.Detach()
		return nil, attachErr
	}
	b.keyOwners[key] = reg
	reg.revokes = append(reg.revokes, func() { reg.revokeKeyOwner(b) })
	if peer != nil {
		b.active[peer] = reg
	}
	b.mu.Unlock()
	return reg, nil
}
