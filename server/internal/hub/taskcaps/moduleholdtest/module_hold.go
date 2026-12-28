// Package moduleholdtest provides test assertions and end-to-end Hub scenarios for
// manager module feature retention across transient bus disconnects.
//
//persona:layer testkit
package moduleholdtest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/rpc"
)

// WantFeatures fails unless got contains every flag in has, none in hasNot, and no duplicates.
func WantFeatures(t *testing.T, step string, got, has, hasNot []string) {
	t.Helper()
	for _, f := range has {
		if !slices.Contains(got, f) {
			t.Errorf("%s: %q missing from %v", step, f, got)
		}
	}
	for _, f := range hasNot {
		if slices.Contains(got, f) {
			t.Errorf("%s: %q in %v", step, f, got)
		}
	}
	seen := map[string]bool{}
	for _, f := range got {
		if seen[f] {
			t.Errorf("%s: %q listed twice", step, f)
		}
		seen[f] = true
	}
}

// CheckReportedModule verifies that an approved installed provider overrides a built-in module flag
// and uninstalling restores the manager's original module flags.
func CheckReportedModule(
	t *testing.T,
	id extwire.ModuleID,
	hello func(features ...string),
	report func(extwire.Report),
	features func() []string,
) {
	t.Helper()
	flag := "module." + string(id)
	provider := func(on bool) extwire.Report {
		return extwire.Report{Modules: []extwire.ModuleProvider{{ID: id, On: on}}}
	}
	hello("modules", flag, "module.volc")
	report(provider(false))
	WantFeatures(t, "installed off", features(), []string{"modules", "module.volc"}, []string{flag})
	report(provider(true))
	WantFeatures(t, "installed on", features(), []string{flag, "module.volc"}, nil)
	report(extwire.Report{})
	WantFeatures(t, "uninstalled", features(), []string{flag, "module.volc"}, nil)

	hello("modules")
	report(provider(true))
	WantFeatures(t, "without the built-in", features(), []string{"modules", flag}, []string{"module.volc"})
	report(provider(false))
	WantFeatures(t, "without the built-in, off", features(), []string{"modules"}, []string{flag})
	report(extwire.Report{})
	WantFeatures(t, "without the built-in, uninstalled", features(), []string{"modules"}, []string{flag})
}

// HubHarness binds the scenario runner to a real Hub HTTP/WebSocket server and bus.
type HubHarness struct {
	BaseURL             string
	Client              *http.Client
	Token               string
	BusTokens           map[string]string
	WaitOffline         func(t *testing.T, id string)
	AdvanceClock        func(d time.Duration)
	SeedUntrustedReport func(id string, features []string)
	HealthModuleState   func() taskcaps.ModuleState
	RevokeManager       func(ctx context.Context, id string) (bool, error)
	ForgetManager       func(id string)
}

// healthDisabled evaluates the declared Health phone-tool gate through the hub's live module state.
func (h HubHarness) healthDisabled() bool {
	policy, _ := taskcaps.PhoneToolPolicyFor("phone_health_summary")
	return !h.HealthModuleState().Allowed(policy)
}

type busManagerConn struct {
	id   string
	ws   *websocket.Conn
	peer *rpc.Peer
	done chan struct{}
}

func dialManager(t *testing.T, h HubHarness, id string, features []string) *busManagerConn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ws, err := bus.Dial(ctx, h.BaseURL, h.BusTokens[id], h.Client)
	if err != nil {
		t.Fatalf("dial bus for %s: %v", id, err)
	}
	conn := bus.NewConn(t.Context(), ws)
	peer := rpc.New("m", conn)
	peer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{}, nil }
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = peer.Serve(t.Context(), conn)
	}()
	t.Cleanup(func() {
		_ = ws.CloseNow()
		<-done
	})
	hello := map[string]any{
		"id":           id,
		"capabilities": []string{assistantwire.CapabilityConfigOwn},
		"features":     features,
	}
	if err := peer.Call(ctx, assistantwire.MethodHello, hello, nil); err != nil {
		t.Fatalf("manager.hello %s: %v", id, err)
	}
	return &busManagerConn{id: id, ws: ws, peer: peer, done: done}
}

func (m *busManagerConn) sendStatus(t *testing.T, status assistantwire.ManagerStatus) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := m.peer.Notify(assistantwire.EventManagerStatus, status); err != nil {
		t.Fatalf("notify manager.status: %v", err)
	}
	if err := m.peer.Call(ctx, bus.MethodPing, map[string]any{}, nil); err != nil {
		t.Fatalf("ping after manager.status: %v", err)
	}
}

func (m *busManagerConn) sendReport(t *testing.T, r extwire.Report) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := m.peer.Notify(extwire.EventReport, r); err != nil {
		t.Fatalf("notify extensions.report: %v", err)
	}
	if err := m.peer.Call(ctx, bus.MethodPing, map[string]any{}, nil); err != nil {
		t.Fatalf("ping after extensions.report: %v", err)
	}
}

func (m *busManagerConn) disconnect(t *testing.T, waitOffline func(*testing.T, string)) {
	t.Helper()
	_ = m.ws.CloseNow()
	<-m.done
	waitOffline(t, m.id)
}

func hubAPIJSON(t *testing.T, h HubHarness, method, path string, body, out any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), method, h.BaseURL+path, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.Token)
	req.Header.Set("X-Persona-Client-Protocol", "2")
	req.Header.Set("X-Persona-Min-Hub-Protocol", "1")
	client := h.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("decode %s %s: %v", method, path, err)
		}
	}
}

// ReadWSHello dials a real client WebSocket and returns the features array from wsHello.
func ReadWSHello(t *testing.T, baseURL, token string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + "/api/v1/ws?token=" + token
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}},
	})
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer conn.CloseNow()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read wsHello: %v", err)
	}
	var hello struct {
		Type     string   `json:"type"`
		Features []string `json:"features"`
	}
	if err := json.Unmarshal(data, &hello); err != nil || hello.Type != "hello" {
		t.Fatalf("unexpected first ws frame: %s (%v)", data, err)
	}
	return hello.Features
}

func rosterEntry(t *testing.T, h HubHarness, id string) (bool, []string) {
	t.Helper()
	var roster struct {
		Managers []struct {
			ID             string   `json:"id"`
			Online         bool     `json:"online"`
			ModuleFeatures []string `json:"module_features"`
		} `json:"managers"`
	}
	hubAPIJSON(t, h, http.MethodGet, "/api/v1/managers", nil, &roster)
	for _, m := range roster.Managers {
		if m.ID == id {
			return m.Online, m.ModuleFeatures
		}
	}
	return false, nil
}

// RunHubScenarios exercises cold start, live recording enablement, brief offline hold,
// long disconnect expiry, explicit disablement (hello and status), legacy downgrade,
// default manager switch, forgotten state, and token revocation over real Hub WebSocket and bus connections.
func RunHubScenarios(t *testing.T, h HubHarness) {
	t.Helper()
	wsFeatures := func() []string { return ReadWSHello(t, h.BaseURL, h.Token) }

	// 1. Cold start: never connected to manager; untrusted report cannot forge module flags.
	h.SeedUntrustedReport("extension", []string{"modules", "module.recording", "example_ext"})
	WantFeatures(t, "cold start", wsFeatures(), []string{"example_ext"}, []string{"modules", "module.recording"})

	// 2. Default manager connects with recording and health enabled + approved provider override.
	primary := dialManager(t, h, assistantwire.AssistantID, []string{"modules", "module.recording", "module.health", "example_mgr_flag"})
	primary.sendReport(t, extwire.Report{Modules: []extwire.ModuleProvider{{ID: "volc", On: true}}})
	WantFeatures(t, "manager online", wsFeatures(), []string{"modules", "module.recording", "module.health", "module.volc", "example_mgr_flag"}, nil)
	if h.healthDisabled() {
		t.Fatal("online manager with module.health reported health disabled")
	}

	// 3. Manager briefly disconnects: wsHello and /api/v1/health retain last confirmed module flags (plus kept
	// provider override) within the grace window, while live roster and server-side health guard stay offline/closed.
	primary.disconnect(t, h.WaitOffline)
	h.AdvanceClock(5 * time.Second)
	WantFeatures(t, "brief disconnect +5s", wsFeatures(),
		[]string{"modules", "module.recording", "module.health", "module.volc"},
		[]string{"example_mgr_flag"})
	var health struct {
		Features []string `json:"features"`
	}
	hubAPIJSON(t, h, http.MethodGet, "/api/v1/health", nil, &health)
	WantFeatures(t, "brief disconnect health +5s", health.Features,
		[]string{"modules", "module.recording", "module.health", "module.volc"},
		[]string{"example_mgr_flag"})
	if !h.healthDisabled() {
		t.Fatal("server-side health guard must remain fail-closed while manager is offline")
	}
	if online, mods := rosterEntry(t, h, assistantwire.AssistantID); online || len(mods) != 0 {
		t.Fatalf("live roster during disconnect = online:%t mods:%v, want offline/empty", online, mods)
	}

	// Still held just before the 2-minute window expires.
	h.AdvanceClock(taskcaps.DefaultModuleHoldWindow - 10*time.Second)
	WantFeatures(t, "brief disconnect before expiry", wsFeatures(), []string{"modules", "module.recording", "module.volc"}, nil)

	// 4. Long disconnect past the grace window expires the hold (fail-closed).
	h.AdvanceClock(10 * time.Second)
	WantFeatures(t, "long disconnect expired", wsFeatures(), nil, []string{"modules", "module.recording", "module.health", "module.volc"})

	// 5. Manager reconnects with recording genuinely disabled: wsHello immediately reflects disabled state,
	// and a subsequent brief restart keeps it disabled rather than resurrecting recording.
	primary = dialManager(t, h, assistantwire.AssistantID, []string{"modules", "module.voice"})
	WantFeatures(t, "reconnected recording off", wsFeatures(), []string{"modules", "module.voice", "module.volc"}, []string{"module.recording"})
	primary.disconnect(t, h.WaitOffline)
	h.AdvanceClock(5 * time.Second)
	WantFeatures(t, "brief disconnect with recording off", wsFeatures(), []string{"modules", "module.voice", "module.volc"}, []string{"module.recording"})

	// 6. Manager reconnects with recording on, then disables recording live via manager.status;
	// both online and during a subsequent brief disconnect, recording stays off.
	primary = dialManager(t, h, assistantwire.AssistantID, []string{"modules", "module.recording", "module.voice"})
	WantFeatures(t, "reconnected recording on", wsFeatures(), []string{"modules", "module.recording", "module.voice"}, nil)
	primary.sendStatus(t, assistantwire.ManagerStatus{ModuleFeatures: []string{"modules", "module.voice"}})
	WantFeatures(t, "live status disables recording", wsFeatures(), []string{"modules", "module.voice"}, []string{"module.recording"})

	// The owner's Health switch turns on and off while no extension has claimed Health: the phone's health tools follow
	// it at once, and clients hear neither module.health (a Health page that cannot open) nor the hub's own capability.
	for _, on := range []bool{true, false} {
		caps := []string{assistantwire.CapabilityConfigOwn}
		if on {
			caps = append(caps, assistantwire.CapabilityPhoneHealth)
		}
		primary.sendStatus(t, assistantwire.ManagerStatus{ModuleFeatures: []string{"modules", "module.voice"}, Capabilities: caps})
		if h.healthDisabled() == on {
			t.Fatalf("unclaimed Health with its switch on=%t: phone tools disabled=%t", on, on)
		}
		WantFeatures(t, "unclaimed Health", wsFeatures(), []string{"modules"}, []string{"module.health", assistantwire.CapabilityPhoneHealth})
	}
	primary.disconnect(t, h.WaitOffline)
	h.AdvanceClock(5 * time.Second)
	WantFeatures(t, "disconnect after status disable", wsFeatures(), []string{"modules", "module.voice"}, []string{"module.recording"})

	// 7. Legacy manager without the modules marker clears any prior hold and stores none on disconnect.
	primary = dialManager(t, h, assistantwire.AssistantID, []string{"legacy_flag"})
	WantFeatures(t, "legacy manager online", wsFeatures(), []string{"legacy_flag"}, []string{"modules", "module.recording", "module.voice"})
	primary.disconnect(t, h.WaitOffline)
	h.AdvanceClock(5 * time.Second)
	WantFeatures(t, "legacy manager offline", wsFeatures(), nil, []string{"modules", "module.recording", "module.voice", "legacy_flag"})

	// 8. Default manager isolation, forgotten state, and token revocation.
	primary = dialManager(t, h, assistantwire.AssistantID, []string{"modules", "module.recording"})
	primary.disconnect(t, h.WaitOffline)
	h.AdvanceClock(5 * time.Second)
	WantFeatures(t, "primary held before default switch", wsFeatures(), []string{"modules", "module.recording"}, nil)

	const other = "m-other"
	hubAPIJSON(t, h, http.MethodPatch, "/api/v1/managers/"+other, map[string]bool{"default": true}, nil)
	WantFeatures(t, "unconnected new default manager", wsFeatures(), nil, []string{"modules", "module.recording"})

	secondary := dialManager(t, h, other, []string{"modules", "module.recording"})
	secondary.disconnect(t, h.WaitOffline)
	h.AdvanceClock(5 * time.Second)
	WantFeatures(t, "secondary held during brief disconnect", wsFeatures(), []string{"modules", "module.recording"}, nil)
	h.ForgetManager(other)
	WantFeatures(t, "forgotten manager clears hold", wsFeatures(), nil, []string{"modules", "module.recording"})

	// Expire primary's earlier hold before testing revocation, because revoking the non-builtin default
	// manager falls back to the built-in default manager.
	h.AdvanceClock(taskcaps.DefaultModuleHoldWindow)
	secondary = dialManager(t, h, other, []string{"modules", "module.recording"})
	WantFeatures(t, "secondary default online before revoke", wsFeatures(), []string{"modules", "module.recording"}, nil)
	if _, err := h.RevokeManager(t.Context(), other); err != nil {
		t.Fatalf("revoke %s: %v", other, err)
	}
	secondary.disconnect(t, h.WaitOffline)
	h.AdvanceClock(5 * time.Second)
	WantFeatures(t, "revoked secondary manager retains no hold", wsFeatures(), nil, []string{"modules", "module.recording"})

	// With secondary deleted, default ownership falls back to primary; revoking primary itself must also retain no hold.
	primary = dialManager(t, h, assistantwire.AssistantID, []string{"modules", "module.recording"})
	WantFeatures(t, "primary default online before revoke", wsFeatures(), []string{"modules", "module.recording"}, nil)
	if _, err := h.RevokeManager(t.Context(), assistantwire.AssistantID); err != nil {
		t.Fatalf("revoke %s: %v", assistantwire.AssistantID, err)
	}
	primary.disconnect(t, h.WaitOffline)
	h.AdvanceClock(5 * time.Second)
	WantFeatures(t, "revoked primary manager retains no hold", wsFeatures(), nil, []string{"modules", "module.recording"})
}
