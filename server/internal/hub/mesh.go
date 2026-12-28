package hub

import (
	"cmp"
	"context"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/hub/federation"
)

// Refresh round trips and expire stale records at this interval.
var meshRefreshEvery = 30 * time.Second

// meshState holds only root-owned gateway, credential-handover, LAN-discovery,
// routing-view, and peer-stream-server state. All federation runtime state
// (peers, links, records, dialers, election, snapshot persistence) is owned
// solely by Hub.peerFed (server/internal/hub/federation).
type meshState struct {
	// mu guards handedTo, handoverRetry, handoverGen, discovered and server. It
	// is never nested with federation.Peer's internal mutexes.
	mu sync.Mutex

	// handedTo: the center (and term) this hub last handed its device credentials to.
	handedTo      federation.Group
	handoverRetry *time.Timer
	handoverGen   uint64

	view atomic.Pointer[federation.TopologyView]
	// kick coalesces work for viewLoop outside the link reader.
	kick chan struct{}

	discovered map[string]federation.DiscoveredHub // mDNS (mesh_discovery.go)

	server *peerServer

	// centerAPI is the API as the center serves it (http.go): the requests members pass on go there.
	centerAPI atomic.Value
	// localAuthedAPI is the post-auth API stack (quiesceGate -> extensionAPIs -> api) used by standby local voice
	// fallback after the caller has been verified by the primary hub over the authenticated mesh link.
	localAuthedAPI atomic.Value
}

// Load durable group membership before the machines reconnect.
func (h *Hub) initMesh(ctx context.Context) {
	h.mesh.mu.Lock()
	h.mesh.kick = make(chan struct{}, 1)
	h.mesh.mu.Unlock()
	p := h.peerComponent()
	p.StartState(ctx)
	go h.viewLoop(ctx)
	p.Bootstrap(ctx)
}

// startMesh starts what needs the hub's TLS identity and addresses: the dialers, discovery and the record loop.
func (h *Hub) startMesh(ctx context.Context) {
	h.startPeerServer(ctx)
	h.peerComponent().StartLinkTunnelServer(ctx)
	h.peerComponent().StartAllPairedDialers()
	go h.meshLoop(ctx)
	if h.cfg.Mesh.discovery() {
		go h.runDiscovery(ctx)
	}
	h.peerComponent().MeshTouch()
}

// topologyView is the current lock-free routing picture; nil while the mesh is not running.
func (h *Hub) topologyView() *federation.TopologyView { return h.mesh.view.Load() }

// buildRecord is this hub's record as things are now (epoch and rev are set when it is published).
func (h *Hub) buildRecord() *federation.Record {
	port, fp, fpNext := h.tlsPins()
	rec := &federation.Record{HubID: h.hubID(), Name: h.hubName(), Version: h.version, TLSPort: port, FP: fp, FPNext: fpNext, PlainEndpoints: h.plainEndpoints(), Instance: h.drInstance(), CenterInstance: h.drCenterInstance()}
	rec.Endpoints = h.meshEndpoints(false)
	rec.Neighbors, rec.Center, rec.Term = h.peerComponent().RecordHeader()
	rec.Machines = h.recordEntries() // how the manager reaches each (devices_link.go)
	rec.AppOrigins = h.localArtifactAppOrigins()
	rec.ShareOrigins = h.sharing().LocalPublicShareOrigins()
	if h.peerComponent().IsCenter() {
		if origin, _, dedicated := h.sharing().SharingOriginTarget(); origin != "" {
			rec.SharingOrigin = origin
			rec.SharingDedicated = dedicated
		}
		if origin := h.artifactsOrigin(); origin != "" {
			rec.ArtifactsOrigin = origin
			rec.ArtifactsAliasOrigins = h.localArtifactsAliasOrigins()
			rec.ArtifactsAllowIndexing = h.cfg != nil && h.cfg.Artifacts != nil && h.cfg.Artifacts.AllowIndexing
		}
		ctx, cancel := context.WithTimeout(context.Background(), meshSignInTimeout)
		rec.SignIn = h.meshSignInIdentity(ctx)
		cancel()
		rec.RevokedSync = true
		rec.RevokedMachines, rec.RevokedNodeUIDs = h.trust.revocations.Snapshot()
		rec.RevokedEntries = h.trust.revocations.SnapshotEntries(h.machinesWithUID)
	}
	return rec
}

func (h *Hub) maybeSyncCenterRevocations(from *federation.Link, rec *federation.Record) {
	if from != nil && from.HubID == rec.HubID && !h.peerComponent().IsCenter() && rec.HubID == h.peerComponent().CenterID() && rec.RevokedSync {
		go h.syncCenterMachineRevocations(rec)
	}
}

func meshWake(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func meshPut[K comparable, V any](m *map[K]V, key K, value V) {
	if *m == nil {
		*m = make(map[K]V)
	}
	(*m)[key] = value
}

// meshRebuild works the picture out again from the records and acts on what changed.
func (h *Hub) meshRebuild() {
	if h.peerComponent().RebuildTopology(h.mesh.view.Load(), h.mesh.view.Store) {
		meshWake(h.mesh.kick)
	}
}

// Apply the newest topology and periodically resend revocations.
func (h *Hub) viewLoop(ctx context.Context) {
	ms := &h.mesh
	resend := time.NewTicker(revocationResendEvery)
	defer resend.Stop()
	var applied *federation.TopologyView
	var lastShareOrigin string
	var lastShareDedicated bool
	for {
		select {
		case <-ctx.Done():
			return
		case <-resend.C:
			h.peerComponent().SendRevocations(federation.NewlyReachable(nil, ms.view.Load()))
			continue
		case <-ms.kick:
		}
		v := ms.view.Load()
		if federation.ReachableHubs(applied) != federation.ReachableHubs(v) {
			h.sendLinkEndpoints()
		}
		if h.peerComponent().IsCenter() {
			shareOrigin, _, shareDedicated := h.sharing().SharingOriginTarget()
			if shareOrigin != lastShareOrigin || shareDedicated != lastShareDedicated {
				lastShareOrigin, lastShareDedicated = shareOrigin, shareDedicated
				h.devicesConfigChanged()
				h.peerComponent().MeshTouch()
			}
		}
		h.fleetRegroup()
		h.handOverCredentials()
		h.peerComponent().SendRevocations(federation.NewlyReachable(applied, v))
		applied = v
	}
}

// Retry pending writes and refresh liveness on idle meshes.
func (h *Hub) meshLoop(ctx context.Context) {
	t := time.NewTicker(meshRefreshEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		h.peerComponent().RefreshTick(ctx)
		h.fleetRegroup()
	}
}

func (h *Hub) resumeMeshPersist() {
	if h.store == nil || !h.peerComponent().TakeDeferredPersist() {
		return
	}
	h.nodeWorkers.Add(1)
	go func() {
		defer h.nodeWorkers.Done()
		h.peerComponent().MeshPersist(true)
	}()
}

// meshHub is the app's projection of a group member, including offline pairings.
type meshHub struct {
	HubID     string   `json:"hub_id"`
	Name      string   `json:"name"`
	Online    bool     `json:"online"`
	Self      bool     `json:"self,omitempty"`
	Center    bool     `json:"center"`
	Endpoints []string `json:"endpoints"`
	TLSPort   int      `json:"tls_port,omitempty"`
	FP        string   `json:"fp,omitempty"`
	FPNext    string   `json:"fp_next,omitempty"`
}

func (h *Hub) meshEndpoints(includePlain bool) []string {
	var urls []string
	for _, e := range h.endpointList() {
		if includePlain || e.Scheme == "https" {
			urls = append(urls, e.URL)
		}
	}
	return urls
}

func (h *Hub) meshHubs() []meshHub {
	self := h.hubID()
	center := h.peerComponent().CenterID()
	port, fp, fpNext := h.tlsPins()
	me := meshHub{HubID: self, Name: h.hubName(), Online: true, Self: true, Center: center == self,
		TLSPort: port, FP: fp, FPNext: fpNext}
	me.Endpoints = nonNilSlice(h.meshEndpoints(port == 0))
	out := []meshHub{me}
	v := h.topologyView()
	if v == nil {
		return out
	}
	peers := h.peerComponent().PeersSnapshot()
	rest := make([]meshHub, 0, len(peers))
	for id, vh := range v.AllHubs {
		p, paired := peers[id]
		if id == self || !vh.Reachable && !paired && id != center {
			continue
		}
		fp, fpNext := federation.ResolvedMemberPins(p, paired, vh.Rec.FP, vh.Rec.FPNext)
		mh := meshHub{HubID: id, Name: vh.Rec.Name, Online: vh.Reachable, Center: id == center,
			Endpoints: append([]string{}, vh.Rec.Endpoints...), TLSPort: vh.Rec.TLSPort, FP: fp, FPNext: fpNext}
		if paired {
			mh.Name = cmp.Or(mh.Name, p.Name)
			if len(mh.Endpoints) == 0 {
				mh.Endpoints = httpsOnly(p.Endpoints)
			}
		}
		rest = append(rest, mh)
	}
	for id, p := range peers {
		if v.Hub(id) == nil {
			fp, fpNext := federation.ResolvedMemberPins(p, true, "", "")
			rest = append(rest, meshHub{HubID: id, Name: p.Name, Center: id == center, Endpoints: httpsOnly(p.Endpoints), FP: fp, FPNext: fpNext})
		}
	}
	sort.Slice(rest, func(i, j int) bool {
		if rest[i].Center != rest[j].Center {
			return rest[i].Center
		}
		return cmp.Or(cmp.Compare(rest[i].Name, rest[j].Name), cmp.Compare(rest[i].HubID, rest[j].HubID)) < 0
	})
	return append(out, rest...)
}

// hubLabel is a hub for the log: its name and the start of its id.
func (h *Hub) hubLabel(id string) string {
	if n := h.hubNameOf(id); n != "" {
		return "\"" + n + "\" (" + shortID(id) + ")"
	}
	return shortID(id)
}

// hubNameOf is what a hub of the group is called ("" when unknown).
func (h *Hub) hubNameOf(id string) string {
	if id == h.hubID() {
		return h.hubName()
	}
	if name := h.topologyView().Name(id); name != "" {
		return name
	}
	return h.peerComponent().KnownHubName(id)
}
