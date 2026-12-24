package federation

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// AdminDeps binds the administrator peers/mesh/routes pages and the loopback CLI mount to the Hub's state and
// lifecycle. Registrations, request validation, typed wire records and error mapping live here; every method is a
// narrow state, permission or HTTP-framing collaboration the root supplies. The alias keeps the concrete deps
// unexported, matching the other Hub route packages' ratchet shape.
type AdminDeps = adminDeps

type adminDeps struct {
	// Peers returns the paired hubs in admin order, including live link and dial-error state.
	Peers func() []peerItem
	// Routes builds GET /api/v1/admin/routes's routing and machine projection.
	Routes func() meshRoutes
	// Discovered returns the hubs heard on the local network that are not paired.
	Discovered func() []discoveredHub
	// Join pairs this hub with a peer code.
	Join func(ctx context.Context, code string) (*db.Peer, error)
	// NewCode creates a one-time pairing code.
	NewCode func(ctx context.Context) (*Code, error)
	// Unpair removes a pairing; ok is false when no such hub was paired.
	Unpair func(ctx context.Context, hubID string, tell bool) (ok bool, err error)
	// LinkTo returns the live link to a hub, or nil.
	LinkTo func(hubID string) *Link
	// WaitMesh changes when the mesh picture changes.
	WaitMesh func() <-chan struct{}
	// HubID is this hub's id.
	HubID func() string
	// InGroup reports whether a hub is paired or reachable through the group.
	InGroup func(hubID string) bool
	// SetCenter changes this hub's center; confirm allows taking over when the current center is offline.
	SetCenter func(ctx context.Context, target string, confirm bool) (Group, error)
	// CenterOffline is the sentinel SetCenter returns when the current center cannot be reached and confirm is false.
	CenterOffline error
	// WriteMeshSummary writes GET /api/v1/admin/mesh and the set-center response. The root owns the projection and
	// its existing map shape because white-box mesh tests index it.
	WriteMeshSummary func(w http.ResponseWriter)
	// WriteMeshRoutes writes GET /api/v1/admin/routes. The root owns the routing and machine projection.
	WriteMeshRoutes func(w http.ResponseWriter)

	// CLIAuthorized judges a request to /api/v1/admin/cli/: loopback source and the master token.
	CLIAuthorized func(r *http.Request) bool
	// RegisterCLI adds the other loopback CLI endpoint families (DR, TLS, node revocation) to the same mux.
	RegisterCLI func(mux *http.ServeMux)
	// WrapCLI applies the root's JSON fallback for unmatched CLI paths.
	WrapCLI func(mux *http.ServeMux) http.Handler
}

// PeerItem is one paired hub as the admin page lists it. The root aliases it for its white-box CLI test.
type PeerItem = peerItem

type peerItem struct {
	HubID           string     `json:"hub_id"`
	Name            string     `json:"name"`
	State           string     `json:"state"` // connected | connecting | offline | refused
	Address         string     `json:"address,omitempty"`
	RTTMS           *int       `json:"rtt_ms,omitempty"`
	Since           *time.Time `json:"since,omitempty"`
	Error           string     `json:"error,omitempty"`
	Machines        int        `json:"machines"`                   // the computers in its hub.json (a member's go through it to the center)
	MachinesRelayed int        `json:"machines_relayed,omitempty"` // of Machines, separate relayed (derived) computers on this hub
	MachinesDirect  int        `json:"machines_direct,omitempty"`  // of Machines, already reached directly on this hub (folded by machine_uid)
	Role            string     `json:"role"`                       // center | member (plan-hub-center.md 6)
}

// DiscoveredHub is a hub heard through local discovery, before pairing.
type DiscoveredHub = discoveredHub

type discoveredHub struct {
	HubID     string    `json:"hub_id"`
	Name      string    `json:"name"`
	Addresses []string  `json:"addresses"`
	TLSPort   int       `json:"tls_port,omitempty"`
	FP        string    `json:"fp"`
	Version   string    `json:"version,omitempty"`
	Seen      time.Time `json:"-"`
}

// MeshHubItem is a hub of the group as the admin page lists it.
type MeshHubItem = meshHubItem

type meshHubItem struct {
	HubID  string `json:"hub_id"`
	Name   string `json:"name"`
	Role   string `json:"role"`
	Online bool   `json:"online"`
	Self   bool   `json:"self,omitempty"`
	Paired bool   `json:"paired,omitempty"` // paired with this hub directly
}

// RegisterAdminRoutes mounts the signed-in administrator peers/mesh/routes endpoints. The same registrar builds
// the loopback CLI mux below /api/v1/admin/cli/, which is why registration takes any mux.
func RegisterAdminRoutes(mux *http.ServeMux, d AdminDeps) {
	h := &adminRoutes{d: d}
	mux.HandleFunc("GET /api/v1/admin/peers", h.listPeers)
	mux.HandleFunc("POST /api/v1/admin/peers/code", h.newPeerCode)
	mux.HandleFunc("POST /api/v1/admin/peers", h.joinPeer)
	mux.HandleFunc("POST /api/v1/admin/peers/probe", h.probePeer)
	mux.HandleFunc("DELETE /api/v1/admin/peers/{hub_id}", h.unpairPeer)
	mux.HandleFunc("GET /api/v1/admin/routes", h.routes)
	mux.HandleFunc("GET /api/v1/admin/mesh", h.mesh)
	// Set as center (plan-hub-center.md 2): {"confirm": true} when the center now in place cannot be reached.
	mux.HandleFunc("POST /api/v1/admin/peers/{hub_id}/center", h.setCenter)
}

// RegisterCLIRoutes serves the peers API to `personad hub pair --peer` and `personad hub peer …` on the hub's
// machine, under /api/v1/admin/cli/: the master token, over loopback (like the admin UI's reload), no admin session.
func RegisterCLIRoutes(open *http.ServeMux, d AdminDeps) {
	peers := http.NewServeMux()
	RegisterAdminRoutes(peers, d)
	d.RegisterCLI(peers)
	jsonErrors := d.WrapCLI(peers)
	open.Handle("/api/v1/admin/cli/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !d.CLIAuthorized(r) {
			writeErrCode(w, http.StatusForbidden, "forbidden", errors.New("the peers command line needs the master token over loopback"))
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = strings.Replace(r.URL.Path, "/api/v1/admin/cli/", "/api/v1/admin/", 1)
		r2.URL.RawPath = ""
		jsonErrors.ServeHTTP(w, r2)
	}))
}

type adminRoutes struct{ d AdminDeps }

func (h *adminRoutes) listPeers(w http.ResponseWriter, r *http.Request) {
	// The root builds the peer rows before the discovered list, as the former map literal did.
	peers, discovered := h.d.Peers(), h.d.Discovered()
	// Field order follows the former map encoder, which sorted the envelope keys: discovered before peers.
	apierr.WriteJSON(w, struct {
		Discovered []discoveredHub `json:"discovered"`
		Peers      []peerItem      `json:"peers"`
	}{Discovered: discovered, Peers: peers})
}

func (h *adminRoutes) newPeerCode(w http.ResponseWriter, r *http.Request) {
	code, err := h.d.NewCode(r.Context())
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrNoTLS) {
			status = http.StatusConflict
		}
		writeErr(w, status, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, code)
}

func (h *adminRoutes) joinPeer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if err := decodeJSONBody(w, r, &req, 16<<10); err != nil || strings.TrimSpace(req.Code) == "" {
		writeBodyErr(w, err, errors.New("code is required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	p, err := h.d.Join(ctx, req.Code)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, ErrNoTLS) {
			status = http.StatusConflict
		}
		writeErr(w, status, err)
		return
	}
	// The link comes up within moments: answer with it when it does.
	deadline := time.Now().Add(5 * time.Second)
	for h.d.LinkTo(p.HubID) == nil && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
		case <-h.d.WaitMesh():
		case <-time.After(200 * time.Millisecond):
		}
	}
	for _, it := range h.d.Peers() {
		if it.HubID == p.HubID {
			writeJSON(w, it)
			return
		}
	}
	writeJSON(w, peerItem{HubID: p.HubID, Name: p.Name, State: "connecting"})
}

func (h *adminRoutes) probePeer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Address string `json:"address"`
	}
	if err := decodeJSONBody(w, r, &req, 4<<10); err != nil || strings.TrimSpace(req.Address) == "" {
		writeBodyErr(w, err, errors.New("address is required"))
		return
	}
	info, err := ProbeHub(r.Context(), req.Address)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, info)
}

func (h *adminRoutes) unpairPeer(w http.ResponseWriter, r *http.Request) {
	ok, err := h.d.Unpair(r.Context(), r.PathValue("hub_id"), true)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("not paired with that hub"))
		return
	}
	writeJSON(w, struct {
		OK bool `json:"ok"`
	}{OK: true})
}

func (h *adminRoutes) routes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, h.d.Routes())
}

func (h *adminRoutes) mesh(w http.ResponseWriter, r *http.Request) {
	h.d.WriteMeshSummary(w)
}

func (h *adminRoutes) setCenter(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Confirm bool `json:"confirm"`
	}
	// No body means confirm=false; a malformed or oversized one is refused rather than read as that.
	if err := decodeJSONBody(w, r, &req, 4<<10); err != nil && !errors.Is(err, io.EOF) {
		writeBodyErr(w, err, err)
		return
	}
	target := r.PathValue("hub_id")
	if target != h.d.HubID() && !h.d.InGroup(target) {
		writeErrCode(w, http.StatusNotFound, "not_in_group", i18n.Err("hub-peer_admin.not_in_group"))
		return
	}
	if _, err := h.d.SetCenter(r.Context(), target, req.Confirm); err != nil {
		if errors.Is(err, ErrMeshElection) {
			writeErrCode(w, http.StatusInternalServerError, "election_failed", err)
			return
		}
		code := "unreachable"
		if errors.Is(err, h.d.CenterOffline) {
			code = "confirm_required"
		}
		writeErrCode(w, http.StatusConflict, code, err)
		return
	}
	h.d.WriteMeshSummary(w)
}
