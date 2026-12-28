package federation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

type boundaryDRHost struct {
	stateOwnerHost
	selfInst        string
	fenced          atomic.Bool
	fenceCalls      atomic.Int32
	rememberedMu    sync.Mutex
	remembered      map[string]string
	rememberHistory []string

	// Voice fallback Host knobs (the Host methods are generic; tests script them).
	voiceAdmit        func(http.ResponseWriter, *http.Request, *PeerIdentity, bool, func()) (*http.Request, bool, bool)
	voiceList         []json.RawMessage
	voiceLocal        func(http.ResponseWriter, *http.Request)
	voiceManagerKnown func(*http.Request) bool
}

func (h *boundaryDRHost) AdmitFallback(w http.ResponseWriter, r *http.Request, verified *PeerIdentity, unreachable bool, replay func()) (*http.Request, bool, bool) {
	if h.voiceAdmit != nil {
		return h.voiceAdmit(w, r, verified, unreachable, replay)
	}
	return r, true, false
}

func (h *boundaryDRHost) ServeLocalRequest(w http.ResponseWriter, r *http.Request, next http.Handler, local, _ bool) {
	if r.URL.Path == "/api/v1/extensions" || r.URL.Path == "/api/v1/plugins" {
		if h.voiceLocal != nil {
			h.voiceLocal(w, r)
			return
		}
		key := "extensions"
		if r.URL.Path == "/api/v1/plugins" {
			key = "plugins"
		}
		b, _ := json.Marshal(map[string][]json.RawMessage{key: h.voiceList})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(b)
		return
	}
	if local && next != nil {
		next.ServeHTTP(w, r)
		return
	}
	if h.voiceLocal != nil {
		h.voiceLocal(w, r)
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
}

func (h *boundaryDRHost) ServeLocalAPI(w http.ResponseWriter, r *http.Request) {
	if h.voiceLocal != nil {
		h.voiceLocal(w, r)
		return
	}
	key := "extensions"
	if r.URL.Path == "/api/v1/plugins" {
		key = "plugins"
	}
	b, _ := json.Marshal(map[string][]json.RawMessage{key: h.voiceList})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}

func (h *boundaryDRHost) ManagerKnownForRequest(r *http.Request) bool {
	if h.voiceManagerKnown != nil {
		return h.voiceManagerKnown(r)
	}
	return true
}

func newBoundaryDRHost(id, inst string, st *recordingElectionStore, rs RecordStore) *boundaryDRHost {
	return &boundaryDRHost{
		stateOwnerHost: stateOwnerHost{
			electionWriteHost: electionWriteHost{
				id:        id,
				store:     st,
				peerStore: &electionMemPeerStore{testPeerMemStore: newTestPeerMemStore(), rec: st},
			},
			recStore: rs,
		},
		selfInst:   inst,
		remembered: map[string]string{},
	}
}

func (h *boundaryDRHost) DRSelfFenced() bool            { return h.fenced.Load() }
func (h *boundaryDRHost) DRInstance() string            { return h.selfInst }
func (h *boundaryDRHost) FleetRegroup()                 {}
func (h *boundaryDRHost) UserLang() i18n.Lang           { return i18n.En }
func (h *boundaryDRHost) HubNameOf(string) string       { return "" }
func (h *boundaryDRHost) RouteMachines() []RouteMachine { return nil }
func (h *boundaryDRHost) EnterDRSelfFence(_ context.Context, _, _ int64, _, _ string) {
	h.fenceCalls.Add(1)
	h.fenced.Store(true)
}
func (h *boundaryDRHost) RememberDRCenterInstance(id, inst string) {
	if id == "" || inst == "" {
		return
	}
	h.rememberedMu.Lock()
	h.remembered[id] = inst
	h.rememberHistory = append(h.rememberHistory, id+"="+inst)
	h.rememberedMu.Unlock()
}

func TestInactivePeerCannotSelfFenceOrOverwriteDRInstance(t *testing.T) {
	st := newRecordingElectionStore()
	host := newBoundaryDRHost("hub-a", "inst-a-1", st, newStateOwnerRecordStore())
	p := NewPeer(host, &TunnelState{}, nil)
	p.StartState(t.Context())
	p.SetGroupState(Group{Center: "hub-a", Term: 5})

	// Install an active link for hub-b, then also construct an inactive (unpaired/revoked) link for hub-stale.
	activeCtx, activeCancel := context.WithCancelCause(t.Context())
	defer activeCancel(nil)
	activeLink := &Link{H: p, HubID: "hub-b", Credential: "cred-b", Ctx: activeCtx, Cancel: activeCancel, Out: make(chan peerOut, 16)}
	p.SetPeerAndLink(db.Peer{HubID: "hub-b", Name: "B", CredentialID: "cred-b"}, activeLink)
	p.SetCommittedPeers(map[string]string{"hub-b": "cred-b"})

	staleCtx, staleCancel := context.WithCancelCause(t.Context())
	defer staleCancel(nil)
	staleLink := &Link{H: p, HubID: "hub-stale", Credential: "cred-old", Ctx: staleCtx, Cancel: staleCancel, Out: make(chan peerOut, 16)}

	// 1. Inactive peer relaying a self-hub record with another incarnation must not self-fence.
	p.MeshRecord(staleLink, &Record{
		HubID:    "hub-a",
		Center:   "hub-a",
		Term:     105,
		Instance: "inst-a-2",
		Epoch:    1,
		Rev:      1,
	})
	if host.fenceCalls.Load() != 0 || host.fenced.Load() {
		t.Fatalf("inactive peer triggered EnterDRSelfFence via MeshRecord (calls=%d)", host.fenceCalls.Load())
	}

	// 2. Inactive peer sending a remote record must not pollute RememberDRCenterInstance.
	p.MeshRecord(staleLink, &Record{
		HubID:          "hub-b",
		Center:         "hub-b",
		Term:           2,
		Instance:       "inst-forged",
		CenterInstance: "inst-forged",
		Epoch:          1,
		Rev:            1,
	})
	host.rememberedMu.Lock()
	gotForged := host.remembered["hub-b"]
	host.rememberedMu.Unlock()
	if gotForged != "" {
		t.Fatalf("inactive peer polluted RememberDRCenterInstance with %q", gotForged)
	}

	// 3. Inactive peer calling AdoptPeerGroupInstance must not self-fence.
	if adopted := p.AdoptPeerGroupInstance(staleLink, Group{Center: "hub-a", Term: 105}, "inst-a-2", "late hello"); adopted {
		t.Fatal("inactive peer unexpectedly adopted group")
	}
	if host.fenceCalls.Load() != 0 || host.fenced.Load() {
		t.Fatalf("inactive peer triggered EnterDRSelfFence via AdoptPeerGroupInstance (calls=%d)", host.fenceCalls.Load())
	}

	// 4. Active peer delivering a newer record remembers its instance; a subsequent older record must not overwrite it.
	p.MeshRecord(activeLink, &Record{
		HubID:          "hub-b",
		Name:           "B",
		Center:         "hub-a",
		Term:           5,
		Instance:       "inst-b-new",
		CenterInstance: "inst-a-1",
		Epoch:          2,
		Rev:            5,
	})
	p.MeshRecord(activeLink, &Record{
		HubID:          "hub-b",
		Name:           "B",
		Center:         "hub-a",
		Term:           4,
		Instance:       "inst-b-stale",
		CenterInstance: "inst-a-old",
		Epoch:          2,
		Rev:            1,
	})
	host.rememberedMu.Lock()
	gotB := host.remembered["hub-b"]
	gotA := host.remembered["hub-a"]
	host.rememberedMu.Unlock()
	if gotB != "inst-b-new" || gotA != "inst-a-1" {
		t.Fatalf("stale record overwrote DR instances: hub-b=%q hub-a=%q, want inst-b-new/inst-a-1", gotB, gotA)
	}
}

func TestStalePendingGroupFromUnpairedPeerDoesNotBlockValidElectionsOrInflateTerm(t *testing.T) {
	st := newRecordingElectionStore()
	st.group = Group{Center: "hub-a", Term: 1}
	st.saveGroupErr = errors.New("db outage")

	host := newBoundaryDRHost("hub-a", "inst-a", st, newStateOwnerRecordStore())
	p := NewPeer(host, &TunnelState{}, nil)
	p.StartState(t.Context())
	p.SetGroupState(Group{Center: "hub-a", Term: 1})

	bCtx, bCancel := context.WithCancelCause(t.Context())
	defer bCancel(nil)
	cCtx, cCancel := context.WithCancelCause(t.Context())
	defer cCancel(nil)
	linkB := &Link{H: p, HubID: "hub-b", Credential: "cred-b", Ctx: bCtx, Cancel: bCancel}
	linkC := &Link{H: p, HubID: "hub-c", Credential: "cred-c", Ctx: cCtx, Cancel: cCancel}

	p.SetPeerAndLink(db.Peer{HubID: "hub-b", Name: "B", CredentialID: "cred-b"}, linkB)
	p.SetPeerAndLink(db.Peer{HubID: "hub-c", Name: "C", CredentialID: "cred-c"}, linkC)
	p.SetCommittedPeers(map[string]string{"hub-b": "cred-b", "hub-c": "cred-c"})

	// While DB is down, peer B records a huge pendingGroup term, then peer B is unpaired while C stays paired.
	p.AdoptPeerGroup(linkB, Group{Center: "hub-x", Term: math.MaxInt64}, "peer b gossip")
	p.DeletePeer("hub-b")
	p.SetLink("hub-b", nil)

	// Valid peer C proposes a newer election while DB is still down; unpaired B's stale pendingGroup must not block it.
	p.AdoptPeerGroup(linkC, Group{Center: "hub-c", Term: 10}, "peer c gossip")

	// DB recovers; retryGroup must install peer C's pending election rather than dropping it.
	st.mu.Lock()
	st.saveGroupErr = nil
	st.mu.Unlock()
	p.RetryGroup()
	if got := p.Group(); got != (Group{Center: "hub-c", Term: 10}) {
		t.Fatalf("group after retry = %+v, want {hub-c 10}", got)
	}

	// Now repeat with credential rotation: B proposes MaxInt64 during outage, B rotates to cred-b2, SetGroup must succeed.
	st.mu.Lock()
	st.saveGroupErr = errors.New("db outage 2")
	st.mu.Unlock()
	p.SetPeerAndLink(db.Peer{HubID: "hub-b", Name: "B", CredentialID: "cred-b"}, linkB)
	p.SetCommittedPeers(map[string]string{"hub-b": "cred-b", "hub-c": "cred-c"})
	p.AdoptPeerGroup(linkB, Group{Center: "hub-x", Term: math.MaxInt64}, "stale cred proposal")

	// Rotate B's credential and recover DB.
	p.SetPeer(db.Peer{HubID: "hub-b", Name: "B", CredentialID: "cred-b2"})
	p.SetCommittedPeers(map[string]string{"hub-b": "cred-b2", "hub-c": "cred-c"})
	st.mu.Lock()
	st.saveGroupErr = nil
	st.mu.Unlock()

	next, err := p.SetGroup("hub-a", 10, "admin promote")
	if err != nil {
		t.Fatalf("SetGroup failed due to stale rotated peer pendingGroup: %v", err)
	}
	if next.Center != "hub-a" || next.Term != 11 {
		t.Fatalf("SetGroup = %+v, want {hub-a 11}", next)
	}
}

func TestDRFenceNMinus1EpochBumpNoOverflow(t *testing.T) {
	cur := Group{Center: "hub-a", Term: math.MaxInt64 - 10}
	got := EvaluateDRFence("hub-a", "inst-a", cur, false, "hub-b", "hub-a", 1, "")
	if got.Action() != DRFenceIgnore {
		t.Fatalf("EvaluateDRFence near MaxInt64 returned %s (%s), want ignore", got.Action(), got.Reason())
	}
}

func TestSetCenterUnreadGroupReturnsElectionError(t *testing.T) {
	st := newRecordingElectionStore()
	host := newBoundaryDRHost("hub-a", "inst-a", st, newStateOwnerRecordStore())
	p := NewPeer(host, &TunnelState{}, nil)
	p.StartState(t.Context())
	p.mu.Lock()
	p.groupUnread = true
	p.mu.Unlock()

	_, err := p.SetCenter(t.Context(), "hub-a", false)
	if !errors.Is(err, ErrMeshElection) {
		t.Fatalf("SetCenter with unread group returned %v, want ErrMeshElection", err)
	}
	if errors.Is(err, ErrCenterOffline) {
		t.Fatalf("SetCenter with unread group misclassified error as ErrCenterOffline: %v", err)
	}
}

type hookDeletePeerStore struct {
	*testPeerMemStore
	onDelete func(hubID string)
}

func (s *hookDeletePeerStore) DeletePeer(ctx context.Context, hubID string) (bool, error) {
	ok, err := s.testPeerMemStore.DeletePeer(ctx, hubID)
	if s.onDelete != nil {
		s.onDelete(hubID)
	}
	return ok, err
}

func TestUnpairPeerAtomicallyCleansStateAndRevokesRotatedCredential(t *testing.T) {
	st := newRecordingElectionStore()
	memPS := newTestPeerMemStore()
	hookPS := &hookDeletePeerStore{testPeerMemStore: memPS}

	var p *peer
	var linkPresentDuringRevoke bool
	revoked := map[string]bool{}
	var revMu sync.Mutex

	// Wrap store to inspect state when RevokeDeviceToken runs.
	st.onEvent = func(event string) {
		if id, ok := strings.CutPrefix(event, "revoke:"); ok {
			p.mu.Lock()
			_, hasLink := p.links["hub-b"]
			p.mu.Unlock()
			if hasLink {
				linkPresentDuringRevoke = true
			}
			revMu.Lock()
			revoked[id] = true
			revMu.Unlock()
		}
	}

	host := newBoundaryDRHost("hub-a", "inst-a", st, newStateOwnerRecordStore())
	host.peerStore = hookPS
	host.view.Store(NewTopologyView("hub-a", map[string]*ViewHub{"hub-a": {Reachable: true}}))

	p = NewPeer(host, &TunnelState{}, nil)
	p.StartState(t.Context())
	p.SetGroupState(Group{Center: "hub-a", Term: 1})

	lctx, lcancel := context.WithCancelCause(t.Context())
	defer lcancel(nil)
	l := &Link{H: p, HubID: "hub-b", Credential: "cred-1", Ctx: lctx, Cancel: lcancel}
	p.SetPeerAndLink(db.Peer{HubID: "hub-b", Name: "B", CredentialID: "cred-1", Token: "tok-1"}, l)
	p.SetCommittedPeers(map[string]string{"hub-b": "cred-1"})
	p.QueueSeenPending(db.Peer{HubID: "hub-b", Name: "B-pending", CredentialID: "cred-1", Token: "tok-1"})
	p.SetRecord("hub-b", &Record{HubID: "hub-b", Name: "B", Epoch: 1, Rev: 1}, time.Now())
	p.mu.Lock()
	meshPut(&p.peerReadRetry, "hub-b", struct{}{})
	p.mu.Unlock()

	ctx, cancel := context.WithCancel(t.Context())
	hookPS.onDelete = func(hubID string) {
		// Simulate a concurrent re-pair replacing the in-memory credential before unpairPeer cleans memory,
		// and caller cancellation right after DeletePeer succeeds.
		p.mu.Lock()
		p.peers[hubID] = db.Peer{HubID: hubID, Name: "B", CredentialID: "cred-2", Token: "tok-2"}
		p.mu.Unlock()
		cancel()
	}

	ok, err := p.UnpairPeer(ctx, "hub-b", false)
	if err != nil || !ok {
		t.Fatalf("UnpairPeer = (%v, %v), want (true, nil)", ok, err)
	}
	if linkPresentDuringRevoke {
		t.Fatal("h.links[hub-b] was still installed when RevokeDeviceToken ran")
	}
	revMu.Lock()
	got1, got2 := revoked["cred-1"], revoked["cred-2"]
	revMu.Unlock()
	if !got1 || !got2 {
		t.Fatalf("revoked credentials = (cred-1:%t, cred-2:%t), want both true", got1, got2)
	}
	p.mu.Lock()
	_, hasSeenPending := p.seenPending["hub-b"]
	_, hasRetry := p.peerReadRetry["hub-b"]
	_, hasCommitted := p.committedPeers["hub-b"]
	_, hasRecord := p.records["hub-b"]
	_, hasSeenAt := p.seenAt["hub-b"]
	p.mu.Unlock()
	if hasSeenPending || hasRetry || hasCommitted || hasRecord || hasSeenAt {
		t.Fatalf("unpairPeer leaked state: seenPending=%t retry=%t committed=%t record=%t seenAt=%t",
			hasSeenPending, hasRetry, hasCommitted, hasRecord, hasSeenAt)
	}

	// ConfirmPeer when store reports !paired must also clear dialErr and seenPending.
	p.SetPeer(db.Peer{HubID: "hub-gone", Name: "Gone", CredentialID: "cred-g", Token: "tok-g"})
	p.QueueSeenPending(db.Peer{HubID: "hub-gone", Name: "Gone", CredentialID: "cred-g", Token: "tok-g"})
	p.mu.Lock()
	p.dialErr["hub-gone"] = DialState{Error: "offline"}
	p.mu.Unlock()
	p.ConfirmPeer(t.Context(), "hub-gone")
	p.mu.Lock()
	_, hasDialErr := p.dialErr["hub-gone"]
	_, hasGoneSeen := p.seenPending["hub-gone"]
	p.mu.Unlock()
	if hasDialErr || hasGoneSeen {
		t.Fatalf("confirmPeer !paired leaked state: dialErr=%t seenPending=%t", hasDialErr, hasGoneSeen)
	}
}

func TestAdminJoinPeerExitsImmediatelyOnContextCancel(t *testing.T) {
	var linkCalls atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	mux := http.NewServeMux()
	RegisterAdminRoutes(mux, AdminDeps{
		Join: func(_ context.Context, _ string) (*db.Peer, error) {
			cancel() // simulate client disconnecting right as Join finishes
			return &db.Peer{HubID: "hub-b", Name: "Peer B"}, nil
		},
		LinkTo: func(string) *Link {
			if linkCalls.Add(1) > 10 {
				// Break out deterministically if the loop is spinning without checking ctx.Done().
				return &Link{HubID: "hub-b"}
			}
			return nil
		},
		WaitMesh: func() <-chan struct{} {
			return make(chan struct{})
		},
		Peers: func() []PeerItem {
			return []PeerItem{{HubID: "hub-b", Name: "Peer B", State: "connecting"}}
		},
	})

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/admin/peers", strings.NewReader(`{"code":"persona://peer?hub=hub-b"}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if calls := linkCalls.Load(); calls > 1 {
		t.Fatalf("LinkTo polled %d times after context cancellation (hot-spin loop), want <= 1", calls)
	}
}

func TestPatchManagerRejectsInvalidDefaultBeforeMutatingName(t *testing.T) {
	renameCalls := 0
	markCustomCalls := 0

	mux := http.NewServeMux()
	RegisterManagerRoutes(mux, ManagerDeps{
		ErrNoManager:   errors.New("no manager"),
		RestartManager: func(http.ResponseWriter, *http.Request) {},
		ManagerByID: func(context.Context, string) (ManagerInfo, error) {
			return ManagerInfo{ID: "assistant", Name: "Default", Builtin: true, Default: true}, nil
		},
		RenameIdentity: func(context.Context, string, string) error {
			renameCalls++
			return nil
		},
		MarkBuiltinCustom: func(context.Context) error {
			markCustomCalls++
			return nil
		},
		DefaultOwner:    func(context.Context) string { return "assistant" },
		ManagersChanged: func() {},
		ManagerUpdated:  func(string) {},
	})

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/managers/assistant", strings.NewReader(`{"name":"Renamed","default":false}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	if renameCalls != 0 || markCustomCalls != 0 {
		t.Fatalf("invalid PATCH mutated store before failing: rename=%d markCustom=%d", renameCalls, markCustomCalls)
	}
}

// voiceMember is member hub-a of center hub-center. Its link carries HTTP streams to center as a paired hub's does;
// without a center there is no link.
func voiceMember(t *testing.T, center *httptest.Server) *Peer {
	t.Helper()
	host := newBoundaryDRHost("hub-a", "", newRecordingElectionStore(), newStateOwnerRecordStore())
	host.view.Store(NewTopologyView("hub-a", map[string]*ViewHub{"hub-center": {Reachable: true, Next: "hub-center"}}))
	p := NewPeer(host, &TunnelState{}, nil)
	p.running, p.group = true, Group{Center: "hub-center", Term: 1}
	if center == nil {
		return p
	}
	a, b := net.Pipe()
	member, remote := rpc.New("m", a), rpc.New("c", b)
	memberMux, remoteMux := streams.New(member.Notify), streams.New(remote.Notify)
	member.OnEvent = func(e string, params json.RawMessage) { memberMux.Event(e, params) }
	remote.OnEvent = func(e string, params json.RawMessage) { remoteMux.Event(e, params) }
	remote.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var open peerStreamOpen
		if err := json.Unmarshal(params, &open); err != nil || method != peerMethodStream {
			return nil, fmt.Errorf("unexpected %s: %v", method, err)
		}
		conn, err := net.Dial("tcp", center.Listener.Addr().String())
		if err != nil {
			return nil, err
		}
		if err := remoteMux.Open(open.ID); err != nil {
			_ = conn.Close()
			return nil, err
		}
		remoteMux.Start(open.ID, conn)
		return struct{}{}, nil
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	var served sync.WaitGroup
	served.Go(func() { _ = member.Serve(ctx, a) })
	served.Go(func() { _ = remote.Serve(ctx, b) })
	t.Cleanup(func() {
		cancel(nil)
		memberMux.CloseAll()
		remoteMux.CloseAll()
		_, _ = a.Close(), b.Close()
		served.Wait()
	})
	p.SetLink("hub-center", &Link{H: p, HubID: "hub-center", RPC: member, Mux: memberMux, Proxy: &httputil.ReverseProxy{}, Ctx: ctx, Cancel: cancel})
	return p
}

func TestVoiceFallbackBodyHandlingAndCloserLifecycle(t *testing.T) {
	t.Run("info_read_error_triggers_local_fallback", func(t *testing.T) {
		localCalled := false
		// Use a real local httptest server over loopback so *http.Transport serves a mid-body truncated stream.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				return
			}
			conn, buf, err := hj.Hijack()
			if err != nil {
				return
			}
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 200\r\n\r\n{\"partial\":")
			_ = buf.Flush()
			_ = conn.Close()
		}))
		defer srv.Close()

		member := voiceMember(t, srv)
		host := member.Host.(*boundaryDRHost)
		host.voiceList = []json.RawMessage{json.RawMessage(`{"id":"voice","kind":"voice","status":"running"}`)}

		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			localCalled = true
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"origin":"local"}`))
		})

		req := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/voice/info", nil)
		req.Header.Set("Authorization", "Bearer tok-1")
		rec := httptest.NewRecorder()
		member.ServeMemberVoiceRoute(rec, req, req.Clone(req.Context()), next, "voice", "info")

		if !localCalled || rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"local"`) {
			t.Fatalf("truncated primary /info did not fall back locally: localCalled=%t status=%d body=%q", localCalled, rec.Code, rec.Body.String())
		}
	})

	t.Run("503_read_error_triggers_unreachable_not_empty_replay", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				return
			}
			conn, buf, err := hj.Hijack()
			if err != nil {
				return
			}
			_, _ = buf.WriteString("HTTP/1.1 503 Service Unavailable\r\nContent-Type: application/json\r\nContent-Length: 200\r\n\r\n{\"code\":\"token_store")
			_ = buf.Flush()
			_ = conn.Close()
		}))
		defer srv.Close()

		sawUnreachable := false
		member := voiceMember(t, srv)
		member.Host.(*boundaryDRHost).voiceAdmit = func(_ http.ResponseWriter, _ *http.Request, _ *PeerIdentity, unreachable bool, replay func()) (*http.Request, bool, bool) {
			sawUnreachable = unreachable
			replay()
			return nil, false, false
		}

		req := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/voice/models", nil)
		rec := httptest.NewRecorder()
		member.ServeMemberVoiceRoute(rec, req, req.Clone(req.Context()), http.NotFoundHandler(), "voice", "models")

		if !sawUnreachable {
			t.Fatalf("truncated 503 stream was not treated as transport error (unreachable=%t, status=%d body=%q)", sawUnreachable, rec.Code, rec.Body.String())
		}
	})

	t.Run("oversized_speak_does_not_replay_consumed_body_as_400", func(t *testing.T) {
		oversized := `{"text":"` + strings.Repeat("a", VoiceSpeakBodyLimit+512) + `"}`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"no_upstream"}`))
		}))
		defer srv.Close()

		localCalls := 0
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			localCalls++
			b, _ := io.ReadAll(r.Body)
			if len(b) == 0 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"empty_body"}`))
				return
			}
			w.WriteHeader(http.StatusOK)
		})

		member := voiceMember(t, srv)
		member.Host.(*boundaryDRHost).voiceList = []json.RawMessage{json.RawMessage(`{"id":"voice","kind":"voice","status":"running"}`)}

		req := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/voice/speak", strings.NewReader(oversized))
		req.Header.Set("Authorization", "Bearer tok-1")
		rec := httptest.NewRecorder()
		member.ServeMemberVoiceRoute(rec, req, req.Clone(req.Context()), next, "voice", "speak")

		if rec.Code != http.StatusServiceUnavailable || localCalls != 0 {
			t.Fatalf("oversized consumed /speak produced status=%d localCalls=%d body=%q, want 503 replay with 0 local calls",
				rec.Code, localCalls, rec.Body.String())
		}
	})

	t.Run("oversized_chunked_speak_unreachable_center_preserves_full_body", func(t *testing.T) {
		oversized := `{"text":"` + strings.Repeat("b", VoiceSpeakBodyLimit+256) + `"}`
		var gotLocalBody string
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			gotLocalBody = string(b)
			w.WriteHeader(http.StatusOK)
		})

		member := voiceMember(t, nil)
		member.Host.(*boundaryDRHost).voiceList = []json.RawMessage{json.RawMessage(`{"id":"voice","kind":"voice","status":"running"}`)}

		req := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/voice/speak", io.NopCloser(strings.NewReader(oversized)))
		req.ContentLength = -1 // chunked request body
		req.Header.Set("Authorization", "Bearer tok-1")
		rec := httptest.NewRecorder()
		member.ServeMemberVoiceRoute(rec, req, req.Clone(req.Context()), next, "voice", "speak")

		if rec.Code != http.StatusOK || gotLocalBody != oversized {
			t.Fatalf("chunked oversized /speak with unreachable center lost body bytes: status=%d gotLen=%d wantLen=%d",
				rec.Code, len(gotLocalBody), len(oversized))
		}
	})

	t.Run("fallback_writer_hijack_error_does_not_commit", func(t *testing.T) {
		fw := newFallbackWriter(httptest.NewRecorder())
		if _, _, err := fw.Hijack(); err == nil {
			t.Fatal("expected Hijack error on httptest.ResponseRecorder")
		}
		if fw.committed || fw.decided {
			t.Fatalf("failed Hijack marked writer committed=%t decided=%t, want false/false", fw.committed, fw.decided)
		}
	})

	t.Run("merge_local_voice_mismatched_and_duplicate_ids", func(t *testing.T) {
		primary := []json.RawMessage{json.RawMessage(`{"id":"other","kind":"tool","status":"running"}`)}
		localVoice := []json.RawMessage{
			json.RawMessage(`{"id":"voice","kind":"voice","status":"running"}`),
			json.RawMessage(`{"id":"voice","kind":"voice","status":"running"}`),
		}
		// Mismatched lengths (more IDs than voice items) must not panic, and duplicate IDs must not emit twice.
		got := MergeLocalVoiceExtensions(primary, localVoice, []string{"voice", "voice", "extra"})
		if len(got) != 2 {
			t.Fatalf("MergeLocalVoiceExtensions len = %d, want 2 (%v)", len(got), got)
		}
	})
}

func TestSpliceWSNilWhyCallbackDoesNotPanic(t *testing.T) {
	makePair := func(t *testing.T) (*websocket.Conn, *websocket.Conn) {
		t.Helper()
		serverConnCh := make(chan *websocket.Conn, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err == nil {
				serverConnCh <- c
			}
		}))
		t.Cleanup(srv.Close)
		clientConn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		serverConn := <-serverConnCh
		t.Cleanup(func() {
			_ = clientConn.CloseNow()
			_ = serverConn.CloseNow()
		})
		return clientConn, serverConn
	}

	aClient, aServer := makePair(t)
	bClient, bServer := makePair(t)

	done := make(chan struct{})
	go func() {
		defer close(done)
		SpliceWS(aServer, bClient, "moved", nil, nil)
	}()

	// Trigger abnormal closure on a so SpliceWS enters the nil why() branch.
	_ = aClient.CloseNow()
	_, _, _ = bServer.Read(t.Context())
	<-done
}

func TestMeshRecordBoundsClockRollbackAndDeterministicProjections(t *testing.T) {
	recStore := newStateOwnerRecordStore()
	future := time.Now().Add(30 * 24 * time.Hour).UTC()
	if err := recStore.PutSetting(t.Context(), "mesh.records", map[string]KeptRecord{
		"hub-future": {
			Record: &Record{HubID: "hub-future", Name: "Future", Epoch: 1, Rev: 1},
			Seen:   future,
		},
	}); err != nil {
		t.Fatal(err)
	}

	st := newRecordingElectionStore()
	host := newBoundaryDRHost("hub-self", "inst-self", st, recStore)
	p := NewPeer(host, &TunnelState{}, nil)
	p.StartState(t.Context())
	p.Bootstrap(t.Context())

	// 1. Bootstrap must clamp future persisted seenAt timestamps to <= now and mark dirty.
	seen := p.SeenAt("hub-future")
	if seen.IsZero() || seen.After(time.Now().Add(5*time.Second)) {
		t.Fatalf("Bootstrap did not clamp future seenAt: got %v (future was %v)", seen, future)
	}
	if !p.Dirty() {
		t.Fatal("Bootstrap did not mark dirty after clamping future seenAt")
	}

	// 2. Flooding distinct unknown hub IDs via MeshRecord must stay bounded while preserving paired peers.
	p.SetPeer(db.Peer{HubID: "hub-paired", Name: "Paired", CredentialID: "cred-p"})
	for i := range 600 {
		id := fmt.Sprintf("hub-ghost-%04d", i)
		p.MeshRecord(nil, &Record{HubID: id, Name: id, Epoch: 1, Rev: 1})
	}
	p.mu.Lock()
	recordCount := len(p.records)
	p.mu.Unlock()
	if recordCount > 512 {
		t.Fatalf("unbounded records map grew to %d entries, want <= 512", recordCount)
	}
	// Paired peer record must still be admitted even when the table is at capacity.
	p.MeshRecord(nil, &Record{HubID: "hub-paired", Name: "Paired", Center: "hub-self", Epoch: 1, Rev: 2})
	if p.RecordOf("hub-paired") == nil {
		t.Fatal("paired peer record was rejected at record table capacity")
	}

	// 3. Empty TopologyView in MeshRoutes must keep non-nil Hubs slice; RouteHubs must ignore nil entries.
	host.view.Store(NewTopologyView("hub-self", map[string]*ViewHub{"hub-nil": nil}))
	if got := host.view.Load().RouteHubs(); len(got) != 0 {
		t.Fatalf("RouteHubs with nil entry = %+v, want empty", got)
	}
	routes := p.MeshRoutes()
	if routes.Hubs == nil {
		t.Fatal("MeshRoutes returned nil Hubs slice for empty TopologyView")
	}

	// 4. RecordsForCenter and MemberAndPeerHubIDs must return deterministic sorted order.
	p2 := NewPeer(host, &TunnelState{}, nil)
	p2.StartState(t.Context())
	for _, id := range []string{"hub-z", "hub-a", "hub-m", "hub-c", "hub-k"} {
		p2.SetRecord(id, &Record{HubID: id, Center: "hub-self"}, time.Now())
	}
	p2.SetPeer(db.Peer{HubID: "hub-b"})
	for range 10 {
		recs := p2.RecordsForCenter("hub-self")
		var gotRecIDs []string
		for _, r := range recs {
			gotRecIDs = append(gotRecIDs, r.HubID)
		}
		if !slices.IsSorted(gotRecIDs) {
			t.Fatalf("RecordsForCenter not sorted: %v", gotRecIDs)
		}
		ids := p2.MemberAndPeerHubIDs("hub-self")
		if !slices.IsSorted(ids) {
			t.Fatalf("MemberAndPeerHubIDs not sorted: %v", ids)
		}
	}
}

type cancelCheckingCenterStore struct {
	*recordingElectionStore
	entered  chan struct{}
	ctxErrCh chan error
	calls    atomic.Int32
}

func (s *cancelCheckingCenterStore) RevokedAppTokens(ctx context.Context) ([]db.ExportedToken, error) {
	s.calls.Add(1)
	if s.entered != nil {
		close(s.entered)
		<-ctx.Done()
	}
	s.ctxErrCh <- ctx.Err()
	return nil, ctx.Err()
}

func TestSendRevocationsRespectsPeerContextCancellation(t *testing.T) {
	base := newRecordingElectionStore()
	host := newBoundaryDRHost("hub-a", "inst-a", base, newStateOwnerRecordStore())
	host.store = base

	// 1. In-flight RevokedAppTokens observes peer context cancellation immediately.
	cs := &cancelCheckingCenterStore{
		recordingElectionStore: base,
		entered:                make(chan struct{}),
		ctxErrCh:               make(chan error, 1),
	}
	p := NewPeer(&customCenterStoreHost{Host: host, cs: cs}, &TunnelState{}, nil)
	ctx, cancel := context.WithCancel(t.Context())
	p.StartState(ctx)

	p.SendRevocations([]string{"hub-b"})
	<-cs.entered
	cancel()

	select {
	case gotErr := <-cs.ctxErrCh:
		if !errors.Is(gotErr, context.Canceled) {
			t.Fatalf("SendRevocations passed non-canceled context after peer shutdown: err=%v", gotErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SendRevocations did not propagate peer context cancellation to RevokedAppTokens")
	}

	// 2. Pre-canceled peer context skips launching a store query altogether.
	cs2 := &cancelCheckingCenterStore{
		recordingElectionStore: base,
		ctxErrCh:               make(chan error, 1),
	}
	p2 := NewPeer(&customCenterStoreHost{Host: host, cs: cs2}, &TunnelState{}, nil)
	preCtx, preCancel := context.WithCancel(t.Context())
	p2.StartState(preCtx)
	preCancel()
	p2.SendRevocations([]string{"hub-b"})
	if cs2.calls.Load() != 0 {
		t.Fatalf("SendRevocations queried store %d times on pre-canceled context, want 0", cs2.calls.Load())
	}
}

type customCenterStoreHost struct {
	Host
	cs CenterStore
}

func (h *customCenterStoreHost) CenterStore() CenterStore { return h.cs }

type tunnelConnectTestHost struct {
	*boundaryDRHost
}

func (h *tunnelConnectTestHost) AllowPublicPlaintext() bool        { return true }
func (h *tunnelConnectTestHost) SourceIsPublic(*http.Request) bool { return false }
func (h *tunnelConnectTestHost) AuthSourceKey(*http.Request) string {
	return "client-source-1"
}

type dropOnReadConn struct {
	net.Conn
	once   sync.Once
	onRead func()
}

func (c *dropOnReadConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.once.Do(c.onRead)
	}
	return n, err
}

func TestLinkTunnelConnectDropProxiedBeforeHijackDoesNotSend200(t *testing.T) {
	st := newRecordingElectionStore()
	host := &tunnelConnectTestHost{boundaryDRHost: newBoundaryDRHost("hub-member", "inst-m", st, newStateOwnerRecordStore())}
	p := NewPeer(host, &TunnelState{}, nil)
	p.StartState(t.Context())
	p.SetGroupState(Group{Center: "hub-center", Term: 2})
	p.SetRecord("hub-center", &Record{HubID: "hub-center", Name: "Center", TLSPort: 18662, FP: "fp-center", Epoch: 1, Rev: 1}, time.Now())
	host.view.Store(NewTopologyView("hub-member", map[string]*ViewHub{
		"hub-member": {Reachable: true},
		"hub-center": {Reachable: true, Hops: 1, Next: "hub-center"},
	}))

	// Fake upstream peer HTTP server that replies 101 Switching Protocols cleanly.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + linkTunnelUpgrade + "\r\n\r\n")
		_ = buf.Flush()
		_, _ = io.Copy(io.Discard, conn)
	}))
	defer upstream.Close()

	lctx, lcancel := context.WithCancelCause(t.Context())
	defer lcancel(nil)
	centerLink := &Link{
		H:          p,
		HubID:      "hub-center",
		Credential: "cred-c",
		Ctx:        lctx,
		Cancel:     lcancel,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				c, err := (&net.Dialer{}).DialContext(ctx, "tcp", upstream.Listener.Addr().String())
				if err != nil {
					return nil, err
				}
				return &dropOnReadConn{Conn: c, onRead: p.DropProxied}, nil
			},
			DisableKeepAlives: true,
		},
	}
	p.SetPeerAndLink(db.Peer{HubID: "hub-center", Name: "Center", CredentialID: "cred-c"}, centerLink)
	p.SetCommittedPeers(map[string]string{"hub-center": "cred-c"})

	// Run serveLinkTunnelConnect through a real httptest server so Hijack works.
	entry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.ServeLinkTunnelConnect(w, r)
	}))
	defer entry.Close()

	raw, err := net.DialTimeout("tcp", entry.Listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	target := linkTunnelAuthority("hub-center", 18662)
	_, err = fmt.Fprintf(raw, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	if err != nil {
		t.Fatal(err)
	}
	_ = raw.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 512)
	n, _ := raw.Read(buf)
	line := string(buf[:n])
	if strings.HasPrefix(line, "HTTP/1.1 200") {
		t.Fatalf("entry hub sent 200 Connection Established after DropProxied canceled tunnel: %q", line)
	}
}
