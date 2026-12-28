package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
	"github.com/nwverse/persona/server/internal/wireids"
)

func newPeerLinkTestHub(remoteID, credID string) *Hub {
	h := &Hub{
		cfg:           &Config{Name: "Local"},
		logger:        log.New(io.Discard, "", 0),
		wsConnections: map[*client]struct{}{},
		clients:       map[*client]struct{}{},
	}
	h.public.id = "hub-local"
	h.peerComponent().SetEpoch(1)
	initPeerLinkFixture(h, remoteID, credID)
	return h
}

func initPeerLinkFixture(h *Hub, remoteID, credID string) {
	h.peerComponent().ResetFixture(
		true,
		federation.Group{},
		map[string]db.Peer{remoteID: {HubID: remoteID, Name: "Remote", CredentialID: credID}},
		map[string]*federation.Record{"hub-other": {HubID: "hub-other", Name: "Other", Epoch: 1, Rev: 1}},
		map[string]time.Time{"hub-other": time.Now()},
	)
	h.mesh.mu.Lock()
	if h.mesh.kick == nil {
		h.mesh.kick = make(chan struct{}, 1)
	}
	h.mesh.mu.Unlock()
}

// wsFrameRW adapts a *websocket.Conn to io.ReadWriter without swallowing 1001 GoingAway into io.EOF
// (unlike websocket.NetConn), so tests can assert the exact wire close status code.
type wsFrameRW struct {
	ctx  context.Context
	conn *websocket.Conn
	buf  []byte
}

func (w *wsFrameRW) Read(p []byte) (int, error) {
	if len(w.buf) == 0 {
		_, data, err := w.conn.Read(w.ctx)
		if err != nil {
			return 0, err
		}
		w.buf = data
	}
	n := copy(p, w.buf)
	w.buf = w.buf[n:]
	return n, nil
}

func (w *wsFrameRW) Write(p []byte) (int, error) {
	if err := w.conn.Write(w.ctx, websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func TestPeerLinkReplacesAConnectionWithAPongPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const remoteID = "hub-remote"
		const credID = "tok-peer-1"
		const every, timeout = time.Second, 500 * time.Millisecond
		h := newPeerLinkTestHub(remoteID, credID)
		h.peerComponent().SetPing(every, timeout)
		ctx := t.Context()
		connect := func(onPing func(context.Context, []byte) bool) (*websocket.Conn, <-chan struct{}, <-chan error) {
			ended := make(chan struct{})
			transport := relayPipeTransport{ended: ended, handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, nil)
				if err == nil {
					_ = h.peerComponent().RunPeerLink(r.Context(), c, remoteID, remoteID, "127.0.0.1", credID)
				}
			})}
			c, _, err := websocket.Dial(ctx, "ws://hub.example.com"+federation.PeerPath, &websocket.DialOptions{
				HTTPClient:     &http.Client{Transport: transport},
				OnPingReceived: onPing,
			})
			meshNoError(t, err)
			t.Cleanup(func() { _ = c.CloseNow() })
			rw := &wsFrameRW{ctx: ctx, conn: c}
			p := rpc.New("r", rw)
			p.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
				return federation.Hello{HubID: wireids.HubID(remoteID), Name: "Remote", Epoch: 1}, nil
			}
			readDone := make(chan error, 1)
			go func() { readDone <- p.Serve(ctx, rw) }()
			synctest.Wait()
			return c, ended, readDone
		}

		pings := 0
		current, ended, readDone := connect(func(context.Context, []byte) bool {
			pings++
			return pings == 2
		})
		original := h.peerComponent().PeerLinkTo(remoteID)
		if original == nil {
			t.Fatal("peer did not register")
		}
		synctest.Sleep(2*every + time.Millisecond)
		synctest.Wait()
		if pings != 3 || h.peerComponent().PeerLinkTo(remoteID) != original {
			t.Fatalf("peer did not survive the first timeout: got %d pings", pings)
		}

		for range 3 {
			previous := h.peerComponent().PeerLinkTo(remoteID)
			newConn, newEnded, newReadDone := connect(nil)
			select {
			case <-ended:
			default:
				t.Fatal("replaced peer handler is still running")
			}
			if err := <-readDone; websocket.CloseStatus(err) != federation.PeerCloseDuplicate {
				t.Fatalf("replaced peer received %v, want duplicate-link close", err)
			}
			if active := h.peerComponent().PeerLinkTo(remoteID); active == nil || active == previous {
				t.Fatal("old peer cleanup removed its replacement")
			}
			current, ended, readDone = newConn, newEnded, newReadDone
		}
		_ = current.CloseNow()
		synctest.Wait()
		if h.peerComponent().PeerLinkTo(remoteID) != nil {
			t.Fatal("closed peer is still registered")
		}
	})
}

func runPeerLinkHelloScenario(t *testing.T, dialerID, tokenID string, onHello func(h *Hub)) (closeStatus websocket.StatusCode, runErr error, linkRegistered bool, recEvents int32) {
	t.Helper()
	const (
		remoteID = "hub-remote"
		credID   = "tok-peer-1"
	)
	h := newPeerLinkTestHub(remoteID, credID)
	runDone := make(chan error, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			runDone <- err
			return
		}
		runDone <- h.peerComponent().RunPeerLink(r.Context(), conn, remoteID, dialerID, "127.0.0.1", tokenID)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	clientConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
	if err != nil {
		t.Fatalf("dial peer: %v", err)
	}
	defer clientConn.CloseNow()

	var recs atomic.Int32
	rw := &wsFrameRW{ctx: ctx, conn: clientConn}
	p := rpc.New("r", rw)
	p.OnEvent = func(event string, _ json.RawMessage) {
		if event == "rec" {
			recs.Add(1)
		}
	}
	p.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "hello" {
			onHello(h)
			return federation.Hello{HubID: wireids.HubID(remoteID), Name: "Remote", Epoch: 1}, nil
		}
		return map[string]any{}, nil
	}
	served := make(chan error, 1)
	go func() { served <- p.Serve(ctx, rw) }()

	// Wait for the hub's runPeerLink to finish or detect that it stayed registered and sent records.
	select {
	case runErr = <-runDone:
	case <-time.After(2 * time.Second):
		// Unpatched code stayed connected instead of rejecting; tear down so the test finishes cleanly.
		linkRegistered = h.peerComponent().PeerLinkTo(remoteID) != nil
		_ = clientConn.CloseNow()
		select {
		case runErr = <-runDone:
		case <-ctx.Done():
			t.Fatal("runPeerLink did not exit after client close")
		}
	}

	var serveErr error
	select {
	case serveErr = <-served:
	case <-ctx.Done():
		t.Fatal("remote rpc.Serve did not exit")
	}
	if !linkRegistered {
		linkRegistered = h.peerComponent().PeerLinkTo(remoteID) != nil
	}
	return websocket.CloseStatus(serveErr), runErr, linkRegistered, recs.Load()
}

func TestRunPeerLinkRejectsRevokedUnpairedAndStoppingDuringHello(t *testing.T) {
	const remote, credential = "hub-remote", "tok-peer-1"
	revoke := func(h *Hub) { h.revoked(credential) }
	for _, tc := range []struct {
		name, dialer, token string
		change              func(*Hub)
		closeCode           websocket.StatusCode
	}{
		{"revoked_during_hello", remote, credential, revoke, federation.PeerCloseUnpaired},
		{"outbound_revoked_during_async_unpair", "hub-local", "", revoke, federation.PeerCloseUnpaired},
		{"unpaired_during_hello", remote, credential, func(h *Hub) {
			h.peerComponent().DeletePeer(remote)
		}, federation.PeerCloseUnpaired},
		{"credential_rotated_during_hello", remote, credential, func(h *Hub) {
			row, _ := h.peerComponent().PairedWith(remote)
			row.CredentialID = "tok-peer-2"
			h.peerComponent().SetPeer(row)
		}, federation.PeerCloseUnpaired},
		{"stopping_during_hello", remote, credential, func(h *Hub) { h.peerComponent().StopPeerLinks() }, websocket.StatusGoingAway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, err, registered, records := runPeerLinkHelloScenario(t, tc.dialer, tc.token, tc.change)
			if registered || records != 0 || code != tc.closeCode {
				t.Fatalf("registered=%t records=%d close=%v (want %v), err=%v", registered, records, code, tc.closeCode, err)
			}
		})
	}

	t.Run("concurrent_revoke_and_stop_race", func(t *testing.T) {
		for range 8 {
			const (
				remoteID = "hub-remote"
				credID   = "tok-peer-race"
			)
			h := newPeerLinkTestHub(remoteID, credID)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
				if err != nil {
					return
				}
				_ = h.peerComponent().RunPeerLink(r.Context(), conn, remoteID, remoteID, "127.0.0.1", credID)
			}))

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
			entered := make(chan struct{}, 4)

			var wg sync.WaitGroup
			for range 3 {
				wg.Go(func() {
					c, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
					if err != nil {
						return
					}
					defer c.CloseNow()
					nc := websocket.NetConn(ctx, c, websocket.MessageBinary)
					p := rpc.New("r", nc)
					p.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
						if method == "hello" {
							meshWake(entered)
							return federation.Hello{HubID: wireids.HubID(remoteID), Name: "Remote", Epoch: 1}, nil
						}
						return map[string]any{}, nil
					}
					_ = p.Serve(ctx, nc)
				})
			}

			select {
			case <-entered:
			case <-ctx.Done():
				cancel()
				wg.Wait()
				srv.Close()
				t.Fatal("timed out waiting for peer hello")
			}

			// Race revocation and shutdown concurrently against in-flight runPeerLink registration.
			var stopWG sync.WaitGroup
			stopWG.Go(func() { h.revoked(credID) })
			stopWG.Go(h.peerComponent().StopPeerLinks)
			stopWG.Wait()
			wg.Wait()
			cancel()
			srv.Close()

			if l := h.peerComponent().PeerLinkTo(remoteID); l != nil {
				t.Fatal("revoked/stopped peer link remained registered in mesh.links")
			}
		}
	})
}

// Concurrent registerLink (h.mesh.mu -> h.devtok.mu), lookupToken touch (h.devtok.mu, then
// lock-free h.quiesce.begin), and meshPersist while paused (h.quiesce.mu -> h.mesh.mu) must not
// form a 3-lock deadlock cycle.
func TestRegisterLinkLookupTokenMeshPersistNoDeadlock(t *testing.T) {
	h := newTestHub(t)
	h.public.id = "hub-local"
	tok := "jd_fixture_peer_lock_order_test"
	const (
		remoteID = "hub-remote"
		credID   = "tok-peer-lock"
	)
	store := &tokenTouchStore{
		meshStore: newMeshStore(),
		token:     &db.DeviceToken{ID: "dev_lock_order", Name: "Phone", Kind: "phone", Role: roleFull},
		hash:      hashToken(tok),
	}
	h.store = store
	initPeerLinkFixture(h, remoteID, credID)

	meshNoError(t, h.quiesce.pause(context.Background()))
	t.Cleanup(func() { h.quiesce.resume() })
	h.quiesce.mu.Lock()
	h.quiesce.testOnPauseDefer = runtime.Gosched
	h.quiesce.mu.Unlock()

	const iters = 200
	ctx := context.Background()
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		wg.Go(func() {
			for range iters {
				h.peerComponent().MeshPersist(true)
			}
		})
		wg.Go(func() {
			for range iters {
				lctx, cancel := context.WithCancelCause(ctx)
				l := &federation.Link{HubID: remoteID, Dialer: remoteID, TokenID: credID, Ctx: lctx, Cancel: cancel}
				_ = h.peerComponent().RegisterLink(l)
				h.peerComponent().UnregisterLink(l)
			}
		})
		wg.Go(func() {
			for range iters {
				_, ok, err := h.lookupToken(ctx, tok)
				if err != nil || !ok {
					t.Errorf("lookupToken failed: ok=%v err=%v", ok, err)
					return
				}
			}
		})
		wg.Wait()
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock across registerLink, lookupToken, and paused meshPersist")
	}
}

type peerReadGate struct {
	*meshStore
	entered, release chan struct{}
}

func (s *peerReadGate) Peers(ctx context.Context) ([]db.Peer, error) {
	close(s.entered)
	select {
	case <-ctx.Done():
	case <-s.release:
	}
	return nil, errors.New("read unavailable")
}

func TestPeerRotationRetiresOutboundBeforeReadback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		defer synctest.Sleep(time.Second) // Finish the election's deferred manager update.
		s := &peerReadGate{newMeshStore(), make(chan struct{}), make(chan struct{})}
		h := historyHub("self", s)
		h.peerComponent().EnableSeenWake()
		h.peerComponent().SetCommittedPeers(map[string]string{"other": "current"})
		l := historyLink(h, "other", "self", "current")
		l.TokenID = "" // outbound links present the remote credential
		l.Mux = streams.New(nil)
		requireNoError(t, l.Mux.Open("existing-stream"))
		requireNoError(t, h.peerComponent().RegisterLink(l))
		go h.peerComponent().RunPeerSeenLoop(t.Context())
		next := db.Peer{HubID: "other", CredentialID: "next", Token: "replacement"}
		requireNoError(t, h.peerComponent().SavePeer(t.Context(), next, h.peerComponent().Group()))
		<-s.entered
		requireThat(t, l.Ctx.Err() != nil && l.Mux.Len() == 0 && h.peerComponent().PeerLinkTo("other") == nil, "retired outbound link remained selectable")
		close(s.release)
		synctest.Wait()
		requireThat(t, !h.peerComponent().ActivePeer(l), "failed readback restored the old link")
	})
}

func TestPeerUnpairAcknowledgesDurableGeneration(t *testing.T) {
	s := &historyUnpairGate{meshStore: newMeshStore(), entered: make(chan struct{}), proceed: make(chan struct{})}
	h := historyHub("self", s)
	p, _ := h.peerComponent().PairedWith("other")
	requireNoError(t, s.SavePeer(t.Context(), p))
	requireNoError(t, s.CreateDeviceToken(t.Context(), db.DeviceToken{ID: p.CredentialID, Kind: federation.RolePeer}, "fixture-hash"))
	old := historyLink(h, p.HubID, "self", p.CredentialID)
	requireNoError(t, h.peerComponent().RegisterLink(old))
	done := make(chan error, 1)
	go func() {
		_, err := h.peerComponent().PeerRequest(t.Context(), old, federation.PeerMethodUnpair, nil)
		done <- err
	}()
	<-s.entered
	select {
	case <-done:
		t.Fatal("unpair acknowledged before durable deletion")
	default:
	}
	next := historyLink(h, p.HubID, "self", p.CredentialID)
	requireNoError(t, h.peerComponent().RegisterLink(next))
	close(s.proceed)
	requireNoError(t, <-done)
	rows, err := s.Peers(t.Context())
	requireNoError(t, err)
	if _, paired := h.peerComponent().PairedWith(p.HubID); paired || len(rows) != 0 || !s.revoked[p.CredentialID] || next.Ctx.Err() == nil {
		t.Fatal("reconnect kept the removed generation")
	}
}

func TestPeerEarlyRequestWhileHelloIsPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := historyHub("self", newMeshStore())
		ended, hello := make(chan struct{}), make(chan struct{})
		tr := relayPipeTransport{ended: ended, handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err == nil {
				_ = h.peerComponent().RunPeerLink(r.Context(), c, "other", "other", "pipe", "current")
			}
		})}
		ws, _, err := websocket.Dial(t.Context(), "ws://hub.example.test"+federation.PeerPath, &websocket.DialOptions{HTTPClient: &http.Client{Transport: tr}})
		requireNoError(t, err)
		rw := &wsFrameRW{ctx: t.Context(), conn: ws}
		peer := rpc.New("m", rw)
		peer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
			<-hello
			return federation.Hello{HubID: "other"}, nil
		}
		go peer.Serve(t.Context(), rw)
		var coded *rpc.Error
		err = peer.Call(t.Context(), federation.PeerMethodRelay, struct{}{}, nil)
		requireThat(t, errors.As(err, &coded) && coded.Code == "handshake_pending", "before hello: %v", err)

		local := historyHub("other", newMeshStore())
		row := db.Peer{HubID: "self", CredentialID: "outbound"}
		local.peerComponent().SetPeer(row)
		requireNoError(t, local.peerStore().SavePeer(t.Context(), row))
		otherPeer, _ := h.peerComponent().PairedWith("other")
		requireNoError(t, h.peerStore().SavePeer(t.Context(), otherPeer))
		l := historyLink(local, "self", "other", row.CredentialID)
		l.RPC = peer
		requireNoError(t, local.peerComponent().RegisterLink(l))
		removed, err := local.peerComponent().UnpairPeer(t.Context(), "self", true)
		requireThat(t, !removed && errors.As(err, &coded) && coded.Code == "handshake_pending", "early unpair: %v, %v", removed, err)
		_, paired, err := local.peerComponent().StoredPeer(t.Context(), "self")
		requireThat(t, paired && err == nil, "early unpair lost the local pairing")
		close(hello)
		synctest.Wait()
		requireThat(t, h.peerComponent().PeerLinkTo("other") != nil, "early request prevented hello")
		removed, err = local.peerComponent().UnpairPeer(t.Context(), "self", true)
		requireThat(t, removed && err == nil, "retry after hello: %v, %v", removed, err)
		_, paired, err = h.peerComponent().StoredPeer(t.Context(), "other")
		requireThat(t, !paired && err == nil, "acknowledged unpair retained the remote pairing")
		ws.CloseNow()
		<-ended
	})
}

func TestPeerGenerationStorageAtomicity(t *testing.T) {
	dsn := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires Postgres")
	}
	ctx := t.Context()
	pg, err := db.Open(ctx, dsn, db.HubSet)
	requireNoError(t, err)
	defer pg.Close()
	h := historyHub("self", pg)
	p := db.Peer{HubID: "test-" + randomHex(8), Name: "current", CredentialID: "cred-" + randomHex(8), Token: "generation"}
	hash := hashToken(randomHex(16))
	requireNoError(t, pg.CreateDeviceToken(ctx, db.DeviceToken{ID: p.CredentialID, Kind: federation.RolePeer, Role: federation.RolePeer, MachineID: p.HubID}, hash))
	requireNoError(t, pg.SavePeer(ctx, p))
	defer pg.DeletePeer(ctx, p.HubID)
	defer pg.RevokeDeviceToken(ctx, p.CredentialID)
	// A delayed metadata write from a retired generation must miss the replacement.
	old := p
	old.CredentialID, old.Name = "retired", "stale"
	h.peerComponent().SetPeer(old)
	h.peerComponent().QueueSeenPending(old)
	h.peerComponent().FlushPeerSeen(ctx)
	row, _, err := h.peerComponent().StoredPeer(ctx, p.HubID)
	requireNoError(t, err)
	meshEqual(t, "replacement metadata", row.Name, p.Name)
	// Hold the pairing row on an independent connection. A timed-out delete
	// must leave the credential available for a later retry.
	err = pg.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT 1 FROM peers WHERE hub_id=$1 FOR UPDATE", p.HubID); err != nil {
			return err
		}
		wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if removed, err := h.peerComponent().DropPeerGeneration(wait, p); removed || err == nil {
			return errors.New("locked pairing was removed")
		}
		return nil
	})
	requireNoError(t, err)
	token, err := pg.DeviceTokenByHash(ctx, hash)
	requireNoError(t, err)
	requireThat(t, token != nil, "failed deletion revoked the credential")
	removed, err := h.peerComponent().DropPeerGeneration(ctx, p)
	requireNoError(t, err)
	requireThat(t, removed, "released pairing survived deletion")
	token, err = pg.DeviceTokenByHash(ctx, hash)
	requireNoError(t, err)
	requireThat(t, token == nil, "successful deletion retained the credential")
}
