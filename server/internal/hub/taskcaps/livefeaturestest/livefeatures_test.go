// Package livefeaturestest checks features_changed against a whole Hub on a disposable database: app WebSockets on
// one side, the public layout owner on the bus on the other.
//
//persona:layer testkit
package livefeaturestest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/hub/updateprogram/upgradetest"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
)

const (
	placements  = assistantwire.CapabilityUIPlacementsV1
	usage       = assistantwire.CapabilityUIPlacementsUsageV1
	limit       = 15 * time.Second
	ownerToken  = "live-features-owner-token-0123456789abcdef"
	layoutsBus  = "jb_live_features_layouts"
	scopedToken = "jd_live_features_scoped"
)

func hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// startHub runs a Hub whose public layout owner is "layouts", which is not the default manager.
func startHub(t *testing.T) string {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	dsn, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	store, err := db.Open(t.Context(), dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveBusIdentity(t.Context(), db.BusIdentity{ID: "layouts", Role: bus.RoleManager, Name: "layouts"}, hash(layoutsBus)); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateDeviceToken(t.Context(), db.DeviceToken{ID: "dev_scoped", Name: "Bot", Kind: "other", Role: "scoped", Scopes: []string{"agents.read"}}, hash(scopedToken)); err != nil {
		t.Fatal(err)
	}
	store.Close()
	home, addr := t.TempDir(), upgradetest.Address(t)
	config, _ := json.Marshal(map[string]any{
		"listen": addr, "database_url": dsn, "token": ownerToken, "ui_placements_owner": "layouts",
		"assistant": map[string]any{"external": true}, "security": map[string]any{"allow_readonly_sessions": true},
	})
	if err := os.WriteFile(filepath.Join(home, "hub.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_DATABASE_URL", "")
	t.Setenv("PERSONA_LISTEN", "")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- hub.Run(ctx, update.Build{Version: "v0.0.0-test"}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("the hub did not stop")
		}
	})
	eventually(t, "the hub is up", func() bool {
		resp, err := http.Get("http://" + addr + "/api/v1/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	return "http://" + addr
}

func readOnlyToken(t *testing.T, baseURL string) string {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/api/v1/auth/readonly-sessions", strings.NewReader("{}"))
	req.Header = http.Header{"Authorization": {"Bearer " + ownerToken}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Token == "" {
		t.Fatalf("read-only session: HTTP %d %v", resp.StatusCode, err)
	}
	return out.Token
}

// manager is the public layout owner's connection to the bus.
type manager struct {
	ws   *websocket.Conn
	peer *rpc.Peer
}

func connect(t *testing.T, baseURL string, capabilities ...string) *manager {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ws, err := bus.Dial(ctx, baseURL, layoutsBus, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	conn := bus.NewConn(ctx, ws)
	m := &manager{ws: ws, peer: rpc.New("m", conn)}
	m.peer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{}, nil }
	go func() { _ = m.peer.Serve(ctx, conn) }()
	if err := m.peer.Call(ctx, assistantwire.MethodHello, map[string]any{"id": "layouts", "capabilities": capabilities}, nil); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *manager) notify(t *testing.T, event string, v any) {
	t.Helper()
	if err := m.peer.Notify(event, v); err != nil {
		t.Error(err)
	}
}

func (m *manager) offer(t *testing.T, capabilities ...string) {
	t.Helper()
	m.notify(t, assistantwire.EventManagerStatus, assistantwire.ManagerStatus{Capabilities: append([]string{}, capabilities...)})
}

func (m *manager) report(t *testing.T, features ...string) {
	t.Helper()
	m.notify(t, extwire.EventReport, extwire.Report{Features: features})
}

type frame struct {
	Type              string          `json:"type"`
	Features          []string        `json:"features"`
	UIPlacementsOwner json.RawMessage `json:"ui_placements_owner"`
}

type app struct {
	conn    *websocket.Conn
	hello   frame
	mu      sync.Mutex
	updates []frame
	read    int
	types   []string
}

// dial opens an app's socket. query and declared are what it asks for in ?features= and in client_hello.
func dial(t *testing.T, baseURL, token, query string, declared ...string) *app {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(baseURL, "http")+"/api/v1/ws?features="+query, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}},
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	conn.SetReadLimit(16 << 20)
	a := &app{conn: conn}
	_, data, err := conn.Read(ctx)
	if err != nil || json.Unmarshal(data, &a.hello) != nil || a.hello.Type != "hello" {
		t.Fatalf("first frame %s (%v), want the hello", data, err)
	}
	if len(declared) > 0 {
		a.declare(t, declared...)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			var f frame
			if json.Unmarshal(data, &f) != nil {
				continue
			}
			a.mu.Lock()
			a.types = append(a.types, f.Type)
			if f.Type == taskcaps.FeaturesChanged {
				a.updates = append(a.updates, f)
			}
			a.mu.Unlock()
		}
	}()
	t.Cleanup(func() { _ = conn.CloseNow(); <-done })
	return a
}

func (a *app) declare(t *testing.T, features ...string) {
	t.Helper()
	said, _ := json.Marshal(map[string]any{"type": "client_hello", "client_protocol": 2, "features": features})
	if err := a.conn.Write(t.Context(), websocket.MessageText, said); err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick, end := time.NewTicker(5*time.Millisecond), time.After(limit)
	defer tick.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-end:
			t.Fatalf("timed out: %s", what)
		}
	}
}

// next is the app's next update, which has to be the very next one: an extra update before it fails the caller's check.
func (a *app) next(t *testing.T, step string) frame {
	t.Helper()
	eventually(t, step+": no features_changed", func() bool { a.mu.Lock(); defer a.mu.Unlock(); return len(a.updates) > a.read })
	a.mu.Lock()
	defer a.mu.Unlock()
	a.read++
	return a.updates[a.read-1]
}

// told is the list the app goes by now.
func (a *app) told() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if n := len(a.updates); n > 0 {
		return a.updates[n-1].Features
	}
	return a.hello.Features
}

func (a *app) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.updates)
}

func want(t *testing.T, step string, features []string, flag string, has bool) {
	t.Helper()
	if slices.Contains(features, flag) != has {
		t.Fatalf("%s: %q listed is %v, want %v", step, flag, !has, has)
	}
}

// TestFeaturesChangedFollowsTheManager covers apps that are there before the manager, its changes, clients that did not
// ask, the restricted roles and connections racing the changes.
func TestFeaturesChangedFollowsTheManager(t *testing.T) {
	url := startHub(t)
	page := dial(t, url, ownerToken, "", taskcaps.FeaturesChanged) // as the web declares it
	byURL := dial(t, url, ownerToken, taskcaps.FeaturesChanged)    // as an app that sends no client_hello
	silent := dial(t, url, ownerToken, "")                         // it asks only after the manager is there
	old := dial(t, url, ownerToken, "managers", "managers")        // before features_changed
	view := dial(t, url, readOnlyToken(t, url), taskcaps.FeaturesChanged)
	scoped := dial(t, url, scopedToken, taskcaps.FeaturesChanged)
	want(t, "hello before the manager", page.hello.Features, placements, false)
	if len(page.hello.UIPlacementsOwner) == 0 {
		t.Fatal("a full hello names no layout owner")
	}

	// both checks the two full apps' next update, and that it is what a new connection's hello says.
	both := func(step string, flags map[string]bool) {
		t.Helper()
		for _, a := range []*app{page, byURL} {
			got := a.next(t, step)
			for flag, has := range flags {
				want(t, step, got.Features, flag, has)
			}
			fresh := dial(t, url, ownerToken, "").hello
			if !slices.Equal(got.Features, fresh.Features) || string(got.UIPlacementsOwner) != string(fresh.UIPlacementsOwner) {
				t.Fatalf("%s: the update is not what a hello says now:\n%v %s\n%v %s", step, got.Features, got.UIPlacementsOwner, fresh.Features, fresh.UIPlacementsOwner)
			}
		}
	}

	m := connect(t, url, placements)
	both("the manager connects after the apps", map[string]bool{placements: true, usage: false})
	silent.declare(t, taskcaps.FeaturesChanged)
	want(t, "asked after the change", silent.next(t, "asked after the change").Features, placements, true)
	m.offer(t, placements, usage)
	both("an upgrade adds a capability", map[string]bool{placements: true, usage: true})
	m.report(t, "test-marker")
	both("an extension reports a feature", map[string]bool{placements: true, "test-marker": true})
	m.offer(t)
	both("a rollback takes the capabilities away", map[string]bool{placements: false, usage: false})
	m.offer(t, placements)
	both("they come back", map[string]bool{placements: true})
	_ = m.ws.CloseNow()
	both("the manager leaves", map[string]bool{placements: false})
	m = connect(t, url, placements)
	both("the manager is back", map[string]bool{placements: true})

	before := page.count()
	for range 10 {
		m.offer(t)
		m.offer(t, placements, usage)
	}
	m.report(t, "test-last")
	for _, a := range []*app{page, byURL, view} {
		eventually(t, "the state after a burst", func() bool {
			told := a.told()
			return slices.Contains(told, "test-last") && slices.Contains(told, usage)
		})
	}
	if n := page.count() - before; n > 5 {
		t.Errorf("a burst of 21 changes was %d updates", n)
	}
	view.mu.Lock()
	for _, f := range view.updates {
		if len(f.UIPlacementsOwner) != 0 || slices.Contains(f.Features, "device_prefs_v1") {
			t.Errorf("a read-only connection was told more than its hello: %+v", f)
		}
	}
	view.mu.Unlock()
	// An older app does hear {"type":"managers"} for all of this, and nothing else new.
	eventually(t, "the older app's roster notice", func() bool { old.mu.Lock(); defer old.mu.Unlock(); return slices.Contains(old.types, "managers") })
	for name, a := range map[string]*app{"older": old, "scoped": scoped} {
		if a.count() != 0 {
			t.Errorf("the %s connection got features_changed", name)
		}
	}

	// Apps that connect while the capability comes and goes end up with the last state, whichever is first.
	for i := range 8 {
		on := i%2 != 0
		offered := make(chan struct{})
		go func() {
			defer close(offered)
			if on {
				m.offer(t, placements)
			} else {
				m.offer(t)
			}
		}()
		apps := []*app{dial(t, url, ownerToken, taskcaps.FeaturesChanged), dial(t, url, ownerToken, "", taskcaps.FeaturesChanged)}
		<-offered
		for _, a := range apps {
			eventually(t, fmt.Sprintf("round %d: the last state", i), func() bool { return slices.Contains(a.told(), placements) == on })
		}
	}
}
