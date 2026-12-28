package federation

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/peercount"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Store is the device-token subset of the root hub.Store the peer core uses.
type TokenStore interface {
	CreateDeviceToken(ctx context.Context, t db.DeviceToken, hash string) error
	RevokeDeviceToken(ctx context.Context, id string) (bool, error)
}

// PeerStore is the pairing-code/peer persistence surface.
type PeerStore interface {
	Peers(ctx context.Context) ([]db.Peer, error)
	SavePeer(ctx context.Context, p db.Peer) error
	UpdatePeerSeen(ctx context.Context, hubID, name string, endpoints []string) error
	DeletePeer(ctx context.Context, hubID string) (bool, error)
	CreatePeerCode(ctx context.Context, hash string, expiresAt time.Time) error
	PeerCodeValid(ctx context.Context, hash string) (bool, error)
	RedeemPeerCode(ctx context.Context, codeHash string, p db.Peer, cred db.DeviceToken, credHash string) (bool, error)
}

// CenterStore is the center credential/election surface.
type CenterStore interface {
	MeshGroup(ctx context.Context, self string) (center string, term int64, ok bool, err error)
	SaveMeshGroup(ctx context.Context, self, center string, term int64) error
	AppTokens(ctx context.Context) ([]db.ExportedToken, error)
	ImportDeviceTokens(ctx context.Context, list []db.ExportedToken) (int, error)
	RevokedAppTokens(ctx context.Context) ([]db.ExportedToken, error)
	ApplyRevokedTokens(ctx context.Context, list []db.ExportedToken) ([]string, error)
}

// RecordStore persists mesh topology epochs and records in the hub settings store.
type RecordStore interface {
	Setting(ctx context.Context, key string, dst any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// Host is the root Hub as the peer subsystem sees it. The root federationPort
// adapter implements it; every method is a leaf collaboration that stays in
// the root because it owns lifecycle, stores, secrets, TLS, election,
// artifacts, voice or HTTP framing.
type Host interface {
	HubID() string
	HubName() string
	HubNameOf(id string) string
	HubLabel(id string) string
	PrincipalOf(ctx context.Context) Principal
	Version() string
	Logf(format string, args ...any)
	UserLang() i18n.Lang
	ContextLang(ctx context.Context) i18n.Lang

	TLSPin() (port int, fp string)
	TLSPins() (port int, fp, fpNext string)
	SealKey(plain string) (string, error)
	OpenKey(sealed string) (string, error)
	PublicCertificate() *tls.Certificate

	AllowPublicPlaintext() bool
	PlainEndpoints() []string
	PlainPeersOn() bool
	PlainPeerRequest(r *http.Request) bool
	PlainPeerDial(ctx context.Context, d *net.Dialer, network, addr string) (net.Conn, error)
	PeerDialable(eps []string) []string
	EndpointList() []EndpointInfo
	SourceIsPublic(r *http.Request) bool
	WithPublicProxy(ctx context.Context) context.Context
	AuthSourceKey(r *http.Request) string

	Store() TokenStore
	StoreDB() *db.DB
	PeerStore() PeerStore
	CenterStore() CenterStore
	RecordStore() RecordStore

	IsDeviceRevoked(id string) bool
	ForgetToken(id string)
	ForgetUnknownTokens(hashes []string)
	Revoked(id string)

	FleetRegroup()
	GroupChanged(oldCenter, newCenter string)
	DRSelfFenced() bool
	DRInstance() string
	DRCenterInstance() string
	EnterDRSelfFence(ctx context.Context, localTerm, observedTerm int64, observedFrom, reason string)
	RememberDRCenterInstance(hubID, instance string)
	CheckDRPeerHello(peerHubID string, hello Hello) error
	ApplyDRPeerHello(l *Link) error

	BuildRecord() *Record
	MeshRebuild()
	BeginMeshPersist(onDefer func()) (end func(), ok bool)
	MaybeSyncCenterRevocations(from *Link, rec *Record)
	View() *TopologyView
	// IndexPeerMachines records this hub's current machines in the peer-count index for the admin peer list.
	IndexPeerMachines(idx *peercount.Index)
	// RouteMachines is the local-computer rows of the admin routing picture, with their reported paths.
	RouteMachines() []RouteMachine

	SecurityError(w http.ResponseWriter, r *http.Request, status int, code string, failures int)
	EnterWS() bool
	WSDone()
	AcceptPeerStream(l *Link, id string) error
	SetupPeerHTTP(l *Link)
	NewPairCode(ctx context.Context, machine string) (any, error)
	MachineRemove(ctx context.Context, from string, params json.RawMessage) (any, error)
	MachineRevoke(ctx context.Context, from string, params json.RawMessage) (any, error)
	MachineUnrevoke(ctx context.Context, from string, params json.RawMessage) (any, error)

	MeshHandleArtifactsBus(ctx context.Context, from string, params json.RawMessage) (any, error)
	MeshHandleArtifactsCardRaise(ctx context.Context, from string, params json.RawMessage) (any, error)
	MeshHandleArtifactsCardResolve(ctx context.Context, from string, params json.RawMessage) (any, error)
	MeshHandleArtifactsDraftSettled(ctx context.Context, from string, params json.RawMessage) (any, error)
	MeshHandleArtifactsStateSettled(ctx context.Context, from string, params json.RawMessage) (any, error)

	// AdmitFallback authenticates a request this member may answer in the center's stead and returns the
	// admitted request, whether the credential was local and whether it was signed. A nil request means the
	// fallback replay already answered.
	AdmitFallback(w http.ResponseWriter, r *http.Request, verified *PeerIdentity, unreachable bool, replay func()) (admitted *http.Request, local, signed bool)
	// ServeLocalRequest handles an already-admitted request on this hub's local API. It drops a manager
	// this hub does not know unless the credential was signed; when local is true it runs through next,
	// otherwise through the local authed API with request traffic observation.
	ServeLocalRequest(w http.ResponseWriter, r *http.Request, next http.Handler, local, signed bool)
	// ServeLocalAPI serves an internal, server-originated read against the local authed API without
	// recording client request traffic. The fallback uses it to read the local extension list.
	ServeLocalAPI(w http.ResponseWriter, r *http.Request)
	// ManagerKnownForRequest reports whether r names no manager or one this hub knows locally.
	ManagerKnownForRequest(r *http.Request) bool

	StopHandoverRetry()
}
