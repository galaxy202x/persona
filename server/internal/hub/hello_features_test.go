package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/extterminal/socketflow"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestHelloAndHealthCarryTheHubsFeatures holds the real feature list, which the shared wire samples no longer carry
// (#11022): the hello and a trusted /health list exactly features(), proto.Features first and in their order, each
// flag once. Every flag the samples carry, but their unknown one, is one the hub lists.
func TestHelloAndHealthCarryTheHubsFeatures(t *testing.T) {
	h := &Hub{version: "test-version", cfg: &Config{Name: "home"}}
	want := h.features()
	if len(want) < len(proto.Features) || !slices.Equal(want[:len(proto.Features)], proto.Features) {
		t.Fatalf("features() does not start with proto.Features in order:\n%v\n%v", want, proto.Features)
	}
	seen := map[string]bool{}
	for _, f := range want {
		if seen[f] {
			t.Errorf("features() lists %q twice", f)
		}
		seen[f] = true
	}
	if got := h.hello().Features; !slices.Equal(got, want) {
		t.Fatalf("hello features:\n%v\nwant\n%v", got, want)
	}
	for _, from := range []source{sourceLoopback, sourceLAN} {
		w := httptest.NewRecorder()
		h.healthWithSource(w, httptest.NewRequest("GET", "/api/v1/health", nil), func(*http.Request) source { return from })
		var health struct {
			Features []string `json:"features"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &health); err != nil || !slices.Equal(health.Features, want) {
			t.Fatalf("health features from source %v (%v):\n%v\nwant\n%v", from, err, health.Features, want)
		}
	}
	for _, f := range wireFeatures {
		if listed := slices.Contains(want, f); listed != (f != wireUnknownFeature) {
			t.Errorf("wire samples' flag %q listed by the hub: %v", f, listed)
		}
	}
}

// The updater goes back to the version before when health does not answer: neither a database that hangs nor the updater
// waiting for it holds it up, and the features are the last good ones.
func TestHealthAnswersWhileTheDatabaseHangs(t *testing.T) {
	h, store := newProfileTestHub(t)
	answer := make(chan string, 3)
	ask := func() {
		w := httptest.NewRecorder()
		h.healthWithSource(w, httptest.NewRequest("GET", "/api/v1/health", nil), func(*http.Request) source { return sourceLAN })
		answer <- w.Result().Status + w.Body.String()
	}
	ask()
	store.settings.mu.Lock() // no setting is read while it is held
	defer store.settings.mu.Unlock()
	h.upd.Mu.Lock()
	defer h.upd.Mu.Unlock()
	h.ownersChanged()
	time.AfterFunc(time.Second, func() { answer <- "nothing within a second" })
	go ask()
	before, after := <-answer, <-answer
	requireThat(t, strings.Contains(before, proto.Features[0]) && after == before, "health: %q, want %q", after, before)
}

func TestSidebarVisibilityFollowsDefaultManagerCapability(t *testing.T) {
	for _, feature := range []string{"navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"} {
		hub := newTestHub(t)
		hub.keepExtReport("extension", &extwire.Report{Features: []string{feature}})
		primary := &busConn{presence: busPresence{ID: assistantwire.AssistantID, Features: []string{feature}}}
		hub.bus.current = map[string]*busConn{
			assistantwire.AssistantID: primary,
			"other":                   {presence: busPresence{ID: "other", Capabilities: []string{feature}}},
		}
		if slices.Contains(hub.hello().Features, feature) {
			t.Fatalf("a report, unnegotiated feature or non-default Manager enabled %s", feature)
		}
		primary.presence.Capabilities = []string{feature}
		if !slices.Contains(hub.hello().Features, feature) {
			t.Fatalf("the default Manager's %s capability is missing from hello", feature)
		}
		primary.presence.Capabilities = nil
		if slices.Contains(hub.hello().Features, feature) {
			t.Fatalf("a Manager downgrade retained %s", feature)
		}
	}
}

func TestSidebarVisibilityManagerRelay(t *testing.T) {
	hub := newTestHub(t)
	connectAssistant(t, hub, &platformtest.MemStore{})
	if !slices.Contains(hub.hello().Features, "navigation_sidebar_visibility_v1") ||
		!slices.Contains(hub.hello().Features, "navigation_sidebar_visibility_v2") {
		t.Fatal("the connected Manager did not offer sidebar visibility v1 & v2")
	}
	mux := hub.routes()
	const path = "/api/v1/navigation"
	for _, step := range []struct{ method, body string }{
		{"PATCH", `{"op":"omit_page","page":"inbox"}`},
		{"PUT", `{"pages":{"shown":["inbox"],"hidden":["tasks"],"order":["inbox","tasks"]}}`},
		{"GET", ""},
	} {
		code, out := call(t, mux, step.method, path, hub.cfg.Token, step.body)
		if keys, _ := out["sidebar_omitted"].([]any); code != http.StatusOK || len(keys) != 1 || keys[0] != "inbox" {
			t.Fatalf("relayed %s: %d %v", step.method, code, out)
		}
	}
	code, out := call(t, mux, "PATCH", path, hub.cfg.Token, `{"op":"enable_page","page":"settings"}`)
	if keys, _ := out["sidebar_enabled"].([]any); code != http.StatusOK || len(keys) != 1 || keys[0] != "settings" {
		t.Fatalf("relayed enable_page settings: %d %v", code, out)
	}
	code, out = call(t, mux, "GET", path, hub.cfg.Token, "")
	if keys, _ := out["sidebar_enabled"].([]any); code != http.StatusOK || len(keys) != 1 || keys[0] != "settings" {
		t.Fatalf("relayed GET after enable_page: %d %v", code, out)
	}
}

func TestOptionalPlacementCapabilitiesFollowPublicOwner(t *testing.T) {
	for _, tc := range []struct{ feature, query string }{
		{assistantwire.CapabilityUIPlacementsEntryPresentationV1, "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1},
		{assistantwire.CapabilityUIPlacementsTimelineV1, "?timeline=1"},
		{assistantwire.CapabilityUIPlacementsComposerSlotsV1, "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"},
		{assistantwire.CapabilityUIPlacementsResolvedV1, "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=web"},
	} {
		hub := newTestHub(t)
		hub.cfg.UIPlacementsOwner = "layouts"
		hub.keepExtReport("extension", &extwire.Report{Features: []string{tc.feature}})
		owner := &busConn{presence: busPresence{ID: "layouts"}}
		owner.ident.Role = bus.RoleManager
		hub.bus.current = map[string]*busConn{"layouts": owner, assistantwire.AssistantID: {presence: busPresence{ID: assistantwire.AssistantID, Capabilities: []string{assistantwire.CapabilityUIPlacementsV1, tc.feature}, Features: []string{tc.feature}}}}
		owner.presence.Capabilities = []string{assistantwire.CapabilityUIPlacementsV1, tc.feature}
		requireThat(t, slices.Contains(hub.hello().Features, tc.feature), "public owner did not advertise %s", tc.feature)
		owner.presence.Capabilities = []string{assistantwire.CapabilityUIPlacementsV1}
		requireThat(t, !slices.Contains(hub.hello().Features, tc.feature), "downgraded public owner retained %s", tc.feature)
		for _, method := range []string{http.MethodGet, http.MethodPatch} {
			code, body := call(t, hub.routes(), method, assistantwire.UIPlacementsPath+tc.query, hub.cfg.Token, "{}")
			requireThat(t, code == http.StatusServiceUnavailable && body["code"] == assistantwire.CodeUIPlacementsUnavailable, "%s %s silently fell back to a downgraded Manager: %d %v", tc.feature, method, code, body)
		}
		for _, q := range []string{"?timeline=0", "?composer_slots=0", "?resolved=desktop"} {
			code, body := call(t, hub.routes(), http.MethodGet, assistantwire.UIPlacementsPath+q, hub.cfg.Token, "")
			requireThat(t, code == http.StatusBadRequest && body["code"] == string(assistantwire.UIPlacementRejectCodeInvalidOperation), "malformed %s reached capability gating: %d %v", q, code, body)
		}
	}
}

func TestComposerSlotsRequireEntryPresentationViewAtHub(t *testing.T) {
	hub := newTestHub(t)
	connectAssistant(t, hub, &platformtest.MemStore{})
	requireThat(t, slices.Contains(hub.hello().Features, assistantwire.CapabilityUIPlacementsComposerSlotsV1), "connected placement owner did not offer composer slots")
	for _, query := range []string{"?composer_slots=1", "?composer_slots=0", "?resolved=web"} {
		code, body := call(t, hub.routes(), http.MethodGet, assistantwire.UIPlacementsPath+query, hub.cfg.Token, "")
		requireThat(t, code == http.StatusBadRequest && body["code"] == string(assistantwire.UIPlacementRejectCodeInvalidOperation), "%s was not rejected: %d %v", query, code, body)
	}
}

func TestOptionalPlacementManagerRelay(t *testing.T) {
	for _, tc := range []struct{ feature, query, member string }{
		{assistantwire.CapabilityUIPlacementsEntryPresentationV1, "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1, "entry_choices"},
		{assistantwire.CapabilityUIPlacementsTimelineV1, "?timeline=1", "timeline"},
		{assistantwire.CapabilityUIPlacementsComposerSlotsV1, "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1", "entry_choices"},
		{assistantwire.CapabilityUIPlacementsResolvedV1, "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=web", "resolved"},
	} {
		hub := newTestHub(t)
		connectAssistant(t, hub, &platformtest.MemStore{})
		requireThat(t, slices.Contains(hub.hello().Features, tc.feature), "connected placement owner did not offer %s", tc.feature)
		for _, query := range []string{"", tc.query} {
			code, out := call(t, hub.routes(), http.MethodGet, assistantwire.UIPlacementsPath+query, hub.cfg.Token, "")
			rec, _ := out["recommendation"].(map[string]any)
			present := rec[tc.member] != nil || (tc.member == "resolved" && out[tc.member] != nil)
			requireThat(t, code == http.StatusOK && present == (query != ""), "GET %q: status %d, %s present %t", query, code, tc.member, present)
		}
	}
}

func TestExtensionReportsCannotPublishModuleFeatures(t *testing.T) {
	h := newTestHub(t)
	h.keepExtReport("extension", &extwire.Report{Features: []string{"modules", "module.briefing", "extension.feature"}})
	got := h.features()
	if slices.Contains(got, "modules") || slices.Contains(got, "module.briefing") {
		t.Fatalf("extension report published reserved module features: %v", got)
	}
	if !slices.Contains(got, "extension.feature") {
		t.Fatalf("ordinary extension feature was filtered: %v", got)
	}
}

func TestModuleFeaturesFollowDefaultManagerHello(t *testing.T) {
	h := newTestHub(t)
	var p busPresence
	requireNoError(t, json.Unmarshal([]byte(`{"id":"assistant","features":["modules","module.briefing"]}`), &p))
	h.bus.current = map[string]*busConn{"assistant": {presence: p}}
	if got := h.features(); !slices.Contains(got, "modules") || !slices.Contains(got, "module.briefing") {
		t.Fatalf("module features missing after manager hello: %v", got)
	}
	h.bus.mu.Lock()
	delete(h.bus.current, "assistant")
	h.bus.mu.Unlock()
	if got := h.features(); slices.Contains(got, "modules") || slices.Contains(got, "module.briefing") {
		t.Fatalf("module features remain after their manager disconnected: %v", got)
	}
}

// nextFeatures is what c hears of the features next.
func nextFeatures(t *testing.T, c *client, has, hasNot []string) (out wsHello) {
	t.Helper()
	for out.Type != taskcaps.FeaturesChanged {
		requireNoError(t, json.Unmarshal(receiveWithin(t, c.out, 5*time.Second, "no features_changed"), &out))
	}
	wantFeatures(t, c.role, out.Features, has, hasNot)
	return out
}

// joinHub registers an app that was written hello and asks for features in its URL, its client_hello or neither.
func joinHub(t *testing.T, h *Hub, hello wsHello, role string, inURL bool, declared string) *client {
	t.Helper()
	c := &client{role: role, urlFeatures: map[string]bool{taskcaps.FeaturesChanged: inURL}, out: make(chan []byte, 64), done: t.Context().Done(), expiresAt: time.Now().Add(time.Hour), bootstrap: socketflow.NewBootstrap(nil)}
	requireThat(t, h.registerAndReplay(httptest.NewRequest("GET", "/api/v1/ws", nil), c, hello), "not registered")
	if declared != "" {
		h.onClientMessage(t.Context(), c, []byte(`{"type":"client_hello","features":["`+declared+`"]}`))
	}
	return c
}

// Connected apps hear of what a new hello would say (over real sockets: taskcaps/livefeaturestest).
func TestFeaturesChangedReachesConnectedApps(t *testing.T) {
	h := newTestHub(t)
	h.cfg.Security.AllowReadOnlySessions = true
	h.bus.features.SetDelay(time.Millisecond)
	h.bus.moduleHold.SetWindow(300 * time.Millisecond)
	hello, viewHello := h.helloFor(principal{Role: roleFull}), h.helloFor(principal{Role: roleReadOnly})
	page, view, old := joinHub(t, h, hello, roleFull, false, "features_changed"), joinHub(t, h, viewHello, roleReadOnly, false, "features_changed"), joinHub(t, h, hello, roleFull, false, "managers")
	m := helloManager(t, h, assistantwire.AssistantID, "modules", "module.recording", "test-flag")
	h.tellManagers()
	online := []string{"module.recording", "test-flag"}
	requireEqual(t, nextFeatures(t, page, append(online, featureDevicePrefs), nil).UIPlacementsOwner, h.publicUIPlacementOwner(), "a full app's owner")
	requireThat(t, nextFeatures(t, view, online, []string{featureDevicePrefs}).UIPlacementsOwner == assistantwire.UIPlacementOwnerRef{}, "a read-only app was told the owner")
	late := joinHub(t, h, hello, roleFull, false, "")                      // it asks only once the manager is there
	nextFeatures(t, joinHub(t, h, hello, roleFull, true, ""), online, nil) // it asked, but its hello was written before the manager came
	h.onClientMessage(t.Context(), late, []byte(`{"type":"client_hello","features":["features_changed"]}`))
	nextFeatures(t, late, online, nil)
	h.busEnded(m)
	nextFeatures(t, page, []string{"module.recording"}, []string{"test-flag"})
	nextFeatures(t, page, nil, []string{"modules", "module.recording"}) // no longer held, which no bus event says
	for len(old.out) > 0 {
		requireThat(t, !strings.Contains(string(<-old.out), "features_changed"), "an app that did not ask was told")
	}
}

// The features every manager must have go with a machine to a manager that is away, and return with it or without it.
func TestFeaturesFollowAMachineToItsNewManager(t *testing.T) {
	h, _ := newProfileTestHub(t, "away")
	h.bus.features.SetDelay(time.Millisecond)
	h.cfg.Machines = []MachineConfig{{ID: "m1"}}
	registerMachine(h, newMachine(h, h.cfg.Machines[0]))
	helloManager(t, h, assistantwire.AssistantID).presence.Capabilities = []string{assistantwire.CapabilityAgentSessionArchives, assistantwire.CapabilityAgentAutoname}
	move := func(to string) {
		h.devices.mu.Lock()
		h.devices.assign = map[string]string{"m1": to} // moveMachineMoving commits it first too
		h.devices.mu.Unlock()
		h.machineHandedOver("m1", to)
	}
	move("away")
	page, shared := joinHub(t, h, h.helloFor(principal{Role: roleFull}), roleFull, true, ""), []string{featureAgentSessionArchives, featureAgentAutoname}
	move(assistantwire.AssistantID)
	nextFeatures(t, page, shared, nil)
	move("away")
	nextFeatures(t, page, nil, shared)
	h.machineGone("m1")
	nextFeatures(t, page, shared, nil)
}

// While the default manager cannot be read, apps keep its features. They hear of the change once it can, by itself.
func TestFeaturesChangedWaitsForTheDefaultManager(t *testing.T) {
	h, store := newProfileTestHub(t, "work")
	h.bus.features.SetDelay(time.Millisecond)
	requireNoError(t, store.PutSetting(t.Context(), managerDefaultKey, 1)) // no id: reading it fails
	requireThat(t, h.pushFeatures(), "it tries again with nobody to tell")
	requireNoError(t, store.PutSetting(t.Context(), managerDefaultKey, "work"))
	helloManager(t, h, "work", "test-flag")
	page := joinHub(t, h, h.helloFor(principal{Role: roleFull}), roleFull, true, "")
	requireNoError(t, store.PutSetting(t.Context(), managerDefaultKey, 1))
	helloManager(t, h, "work", "test-flag", "test-new")
	h.managersChanged()
	<-time.After(200 * time.Millisecond) // many tries: a list without test-flag would be the next one read
	requireNoError(t, store.PutSetting(t.Context(), managerDefaultKey, "work"))
	nextFeatures(t, page, []string{"test-flag", "test-new"}, nil)
}

// ownerStallStore never answers who the default manager is: it holds the read until the caller gives up.
type ownerStallStore struct{ *memManagerStore }

func (s ownerStallStore) Setting(ctx context.Context, _ string, _ any) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

// A stalled store holds neither an app's hello nor a phone call for good: once the kept owner expires, each read ends
// after 3 seconds with the default manager offline. Without that deadline the bubble deadlocks.
func TestDefaultManagerReadEndsWhenTheStoreStalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestHub(t)
		setDefaultManagerFeatures(h, []string{"modules"}, "phone_health", assistantwire.CapabilityHealthIntake)
		requireThat(t, slices.Contains(h.features(), assistantwire.CapabilityHealthIntake), "a live manager's feature is missing")
		h.bus.idents = ownerStallStore{newMemManagerStore()}
		h.owners.mu.Lock()
		h.owners.until = time.Time{} // the kept owner has expired
		h.owners.mu.Unlock()
		start := time.Now()
		res := h.callPhone(t.Context(), "phone_health_summary", nil)
		requireThat(t, res.IsError && strings.Contains(textOf(res), "disabled"), "the health tool was not refused")
		requireEqual(t, time.Since(start), 3*time.Second, "the phone gate's wait")
		requireThat(t, !slices.Contains(h.features(), assistantwire.CapabilityHealthIntake), "an unread manager's feature is listed")
	})
}
