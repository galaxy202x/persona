package extmgr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/integrationcatalog"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/subscriptions"
)

type integrationMail struct {
	Mail
	accounts []mailwire.MailAccount
	err      error
	onRead   func()
}

func (m integrationMail) ListAccounts() ([]mailwire.MailAccount, error) {
	if m.onRead != nil {
		m.onRead()
	}
	return m.accounts, m.err
}

func TestIntegrationServiceRegistrationsDoNotReadMailAccounts(t *testing.T) {
	h := newTestManagerWithModules(t, moduleswitch.Set{})
	reads := 0
	h.mail = integrationMail{accounts: []mailwire.MailAccount{{Status: "ok"}}, onRead: func() { reads++ }}
	registerMailFixture(t, h)
	services := h.IntegrationServiceRegistrations(t.Context())
	if reads != 0 {
		t.Fatalf("registration lookup read mail accounts %d times", reads)
	}
	for _, service := range services {
		if service.ID != "mail" {
			continue
		}
		if service.Connector != "mail" || service.Read(t.Context()).Availability != integrationAvailable() || reads != 1 {
			t.Fatalf("mail registration or probe failed, reads: %d", reads)
		}
		return
	}
	t.Fatal("mail registration is missing")
}

func TestIntegrationMailAccountErrorPreservesSources(t *testing.T) {
	h := New(Options{Dir: t.TempDir()})
	h.bots.loaded = true
	h.mail = integrationMail{accounts: []mailwire.MailAccount{{Status: "ok"}, {Status: "error"}}}
	registerMailFixture(t, h)
	close(h.started)
	for _, service := range h.IntegrationServices(t.Context()) {
		if service.ID == "mail" && service.ExternalSources && service.Availability == integrationUnavailable(assistantwire.IntegrationReasonRuntimeError) {
			return
		}
	}
	t.Fatal("expected a Mail error with the external-source settings still available")
}

func TestIntegrationServiceReadsFollowProviderSwitches(t *testing.T) {
	if !botport.InBuild() {
		t.Skip("Lark is outside this build")
	}
	for _, tt := range []struct {
		name     string
		off      []string
		failMail bool
		wantLark assistantwire.IntegrationState
		wantMail assistantwire.IntegrationState
	}{
		{"available providers need setup", nil, false, "needs_setup", "needs_setup"},
		{"mail read failed", nil, true, "needs_setup", "unavailable"},
		{"Lark switched off", []string{"lark"}, false, "module_off", "needs_setup"},
		{"mail switched off", []string{"mail"}, true, "needs_setup", "module_off"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := New(Options{Dir: t.TempDir(), Modules: moduleswitch.Off(tt.off...)})
			h.bots.loaded = true
			mail := integrationMail{}
			if tt.failMail {
				mail.err = errors.New("provider diagnostic")
			}
			h.mail = mail
			registerMailFixture(t, h)
			close(h.started)
			services := h.IntegrationServices(t.Context())
			if len(services) != 2 || services[0].ModuleFeature != "module.lark" || services[0].Availability.State != tt.wantLark ||
				services[1].ModuleFeature != "module.mail" || services[1].Availability.State != tt.wantMail {
				t.Fatalf("services %+v", services)
			}
			if tt.wantMail == assistantwire.IntegrationStateUnavailable &&
				services[1].Availability.Reason != assistantwire.IntegrationReasonReadFailed {
				t.Fatalf("mail failure %+v", services[1])
			}
		})
	}
}

func TestIntegrationFeishuFileCredentialsKeepBotControls(t *testing.T) {
	needsLarkModule(t)
	h := newTestManager(t)
	store := newBotStore()
	h.store = store
	api := newFakeOpenAPI(t)
	h.cfg.Bots.Feishu = FeishuBotConfig{AppID: "cli_fixture", AppSecret: "fixture-secret", Domain: api.srv.URL}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	h.startBots(ctx)
	mux := http.NewServeMux()
	h.botRoutes(mux)
	w := &botWorld{h: h, st: store, api: api, a: withAssistant(h), mux: mux, ctx: ctx}
	check := func(wantState assistantwire.IntegrationState) {
		t.Helper()
		bot := h.IntegrationServices(ctx)[0]
		if bot.ID != "feishu-bot" || bot.Availability.State != wantState || !bot.CredentialsReadOnly {
			t.Fatalf("expected file-managed credentials and bot state %s: %+v", wantState, bot)
		}
	}
	check(assistantwire.IntegrationStateNeedsSetup)
	const path = "/api/v1/bots/feishu"
	if status, out := w.do(t, http.MethodPut, path, `{"enabled":true}`); status != http.StatusOK ||
		out["enabled"] != true || out["from_config"] != true {
		t.Fatalf("enable file-configured bot: %d %v", status, out)
	}
	w.botStarted(t)
	w.pair(t)
	if status, out := w.do(t, http.MethodPut, path, `{"enabled":false}`); status != http.StatusOK ||
		out["enabled"] != false || out["owner"] == nil || out["from_config"] != true {
		t.Fatalf("disable paired bot: %d %v", status, out)
	}
	check(assistantwire.IntegrationStateDisabled)
	if status, out := w.do(t, http.MethodDelete, path+"/owner", ""); status != http.StatusOK ||
		out["owner"] != nil || out["from_config"] != true {
		t.Fatalf("unbind file-configured bot: %d %v", status, out)
	}
	check(assistantwire.IntegrationStateNeedsSetup)
}

func TestIntegrationSubscriptionsUseEffectiveAlertState(t *testing.T) {
	h := newTestManager(t)
	store := subscriptions.NewMemStore()
	h.subs = subscriptions.New(h.subscriptionOptions(store))
	cases := []struct {
		id, runState string
		on           bool
		want         assistantwire.IntegrationSubscriptionAlertState
	}{
		{"failing", subscriptions.StateFailing, true, assistantwire.IntegrationSubscriptionAlertStateFailing},
		{"recipe", subscriptions.StateNeedsRecipe, true, assistantwire.IntegrationSubscriptionAlertStateNeedsRecipe},
		{"limited", subscriptions.StateRateLimited, true, assistantwire.IntegrationSubscriptionAlertStateRateLimited},
		{"disconnected", subscriptions.StateNotConnected, true, assistantwire.IntegrationSubscriptionAlertStateNotConnected},
		{"off", subscriptions.StateFailing, false, ""},
		{"healthy", subscriptions.StateOK, true, ""},
		{"future", "future_state", true, ""},
	}
	for _, tc := range cases {
		sub := subscriptions.Subscription{ID: tc.id, RunState: tc.runState, ToInbox: tc.on,
			Label: "Example source", Error: &subscriptions.Problem{Message: "  The source could not be read.  "}}
		if err := store.CreateSubscription(t.Context(), sub); err != nil {
			t.Fatal(err)
		}
	}
	got, err := h.IntegrationSubscriptions(t.Context())
	if err != nil || len(got) != len(cases) {
		t.Fatalf("subscription reads %+v: %v", got, err)
	}
	byID := make(map[string]assistantwire.IntegrationSubscriptionRead, len(got))
	for _, sub := range got {
		byID[string(sub.ID)] = sub
	}
	for _, tc := range cases {
		wantMessage := ""
		if tc.want != "" {
			wantMessage = "The source could not be read."
		}
		sub, ok := byID[tc.id]
		if !ok || sub.AlertState != tc.want || sub.AlertMessage != wantMessage {
			t.Errorf("%s: got %q and %q, want %q and %q", tc.id, sub.AlertState, sub.AlertMessage, tc.want, wantMessage)
		}
	}
}

func TestConnectorIntegrationStateStarting(t *testing.T) {
	got := connectorIntegrationState(connector.Status{State: connector.StateStarting})
	want := integrationUnavailable(assistantwire.IntegrationReasonNotConnected)
	if got != want {
		t.Fatalf("connectorIntegrationState(StateStarting) = %+v, want %+v", got, want)
	}
	errGot := connectorIntegrationState(connector.Status{State: connector.StateError})
	errWant := integrationUnavailable(assistantwire.IntegrationReasonRuntimeError)
	if errGot != errWant {
		t.Fatalf("connectorIntegrationState(StateError) = %+v, want %+v", errGot, errWant)
	}
}

// TestConnectorIntegrationStateNeverConfiguredOnly checks that only a source the connector marks as never
// configured is neutral setup; every configured-but-broken GitHub condition stays an outage the Inbox banner shows.
func TestConnectorIntegrationStateNeverConfiguredOnly(t *testing.T) {
	setup := assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup, Reason: assistantwire.IntegrationReasonNotConfigured}
	cases := []struct {
		name string
		st   connector.Status
		want assistantwire.IntegrationAvailability
	}{
		{"never connected device flow", connector.Status{State: connector.StateNotSignedIn, Reason: connector.ReasonNeverConfigured}, setup},
		{"never configured state", connector.Status{State: connector.StateNotConfigured, Reason: connector.ReasonNeverConfigured}, setup},
		{"configured computer offline", connector.Status{State: connector.StateNotSignedIn, Reason: connector.ReasonOffline}, integrationUnavailable(assistantwire.IntegrationReasonNotConnected)},
		{"authorization revoked after setup", connector.Status{State: connector.StateNotSignedIn, Reason: connector.ReasonUnauthorized}, integrationUnavailable(assistantwire.IntegrationReasonSignedOut)},
		{"gh signed out after setup", connector.Status{State: connector.StateNotSignedIn, Reason: connector.ReasonSignedOut}, integrationUnavailable(assistantwire.IntegrationReasonNotConnected)},
		{"gh missing after setup", connector.Status{State: connector.StateNotSignedIn, Reason: connector.ReasonMissingDependency}, integrationUnavailable(assistantwire.IntegrationReasonNotConnected)},
		{"configured machine removed", connector.Status{State: connector.StateNotConfigured, Reason: connector.ReasonMissingMachine}, integrationUnavailable(assistantwire.IntegrationReasonNotConnected)},
		{"bad configuration", connector.Status{State: connector.StateNotConfigured, Reason: connector.ReasonBadConfiguration}, integrationUnavailable(assistantwire.IntegrationReasonNotConnected)},
		{"missing permission", connector.Status{State: connector.StateNoPermission, Reason: connector.ReasonNoPermission}, assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup, Reason: assistantwire.IntegrationReasonNoPermission}},
		// A connector that has not adopted a granular reason keeps the historic coarse setup state (no reason), so
		// clients that only suppress reason=not_configured do not hide it by accident.
		{"legacy coarse signed out", connector.Status{State: connector.StateNotSignedIn}, assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup}},
		{"legacy coarse not configured", connector.Status{State: connector.StateNotConfigured}, assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup}},
		{"legacy coarse no permission", connector.Status{State: connector.StateNoPermission}, assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := connectorIntegrationState(tc.st); got != tc.want {
				t.Fatalf("connectorIntegrationState(%+v) = %+v, want %+v", tc.st, got, tc.want)
			}
		})
	}
}

func capabilityExtensionAt(t *testing.T, h *Manager, id string) assistantwire.IntegrationExtensionRead {
	t.Helper()
	rows, err := h.CapabilityExtensions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if string(row.ID) == id {
			return row
		}
	}
	t.Fatalf("capability projection did not read extension %q", id)
	return assistantwire.IntegrationExtensionRead{}
}

// The catalog reads each built-in program's module from the composition root's ownership table.
func TestCapabilityCatalogBuiltinProgramModules(t *testing.T) {
	h, _ := extensionTestHub(t)
	for id, module := range map[string]assistantwire.CapabilityModuleID{
		cuaExtensionID: testComputerUseModule, egoExtensionID: testComputerUseModule, iphoneExtensionID: testPhoneExtraModule,
	} {
		row := capabilityExtensionAt(t, h, id)
		if row.Provider != (assistantwire.IntegrationModuleProvider{Module: module}) || row.Origin != assistantwire.IntegrationOriginBuiltinExtension ||
			row.Name == "" || row.ReadOnly || row.Dormant {
			t.Errorf("%s: %+v, want the built-in extension of %s", id, row, module)
		}
	}
}

func TestCapabilityCatalogRegistryFailure(t *testing.T) {
	h := newTestManager(t)
	h.store = newExtensionStore()
	startTestExtensions(t, h)
	h.extensions.loadFailed.Store(true)
	if rows, err := h.CapabilityExtensions(t.Context()); err == nil || len(rows) != 0 {
		t.Fatalf("partial registry returned as catalog truth: %+v, %v", rows, err)
	}
	if rows, err := h.IntegrationExtensions(t.Context()); err != nil || len(rows) == 0 {
		t.Fatalf("legacy read lost the existing registrations: %+v, %v", rows, err)
	}
}

func TestCapabilityCatalogExtensionFacts(t *testing.T) {
	manager, _ := extensionTestHub(t)
	manifest := &extension.Manifest{Permissions: extension.Permissions{Hub: []string{extension.ScopeInboxRead}}}
	installed := &extension.Extension{Record: extension.Record{Source: extension.SourceInstalled, Enabled: true}, Full: manifest}
	_, offline, _ := nodeStatus([]ExtensionNodeView{{State: "offline"}})
	if got := manager.extensions.capabilityBlocker(installed, &offline); got != "no_permission" || len(installed.Record.Granted.Hub) != 0 {
		t.Fatalf("a missing grant must be reported, not granted: %q", got)
	}
	installed.Record.Granted = manifest.Permissions
	if got := manager.extensions.capabilityBlocker(installed, &offline); got != "device_offline" {
		t.Fatalf("all nodes offline: %q", got)
	}
	_, mixed, _ := nodeStatus([]ExtensionNodeView{{State: "offline"}, {State: "running"}})
	for _, nodes := range []*ExtensionNodeStatusView{nil, &mixed} {
		if got := manager.extensions.capabilityBlocker(installed, nodes); got != "" {
			t.Fatalf("no node requirement or a running node: %q", got)
		}
	}
}

func TestCapabilityCatalogConnectorFacts(t *testing.T) {
	manager, _ := extensionTestHub(t)
	source := &toggleStatusConnector{}
	if err := manager.addConnector(source); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		status connector.Status
		want   assistantwire.CapabilityReasonCode
	}{
		{connector.Status{State: connector.StateNotSignedIn, Reason: connector.ReasonOffline}, "device_offline"},
		{connector.Status{State: connector.StateNotSignedIn, Reason: connector.ReasonSignedOut}, "signed_out"},
		{connector.Status{State: connector.StateNotSignedIn, Reason: connector.ReasonMissingDependency}, "missing_dependency"},
		{connector.Status{State: connector.StateNotConfigured, Reason: connector.ReasonMissingMachine}, "not_configured"},
		{connector.Status{State: connector.StateNoPermission}, "no_permission"},
		{connector.Status{State: connector.StateStarting}, ""},
	} {
		source.setStatus(test.status)
		rows, err := manager.CapabilityConnectors(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range rows {
			if row.ID == "sample" {
				found = true
				if row.Blocker != test.want || row.Availability != connectorIntegrationState(test.status) {
					t.Fatalf("status %+v: got %+v, want blocker %q and unchanged availability", test.status, row, test.want)
				}
			}
		}
		if !found {
			t.Fatal("missing registered connector")
		}
	}
}

type identifiedCatalogConnector struct{ toolConnector }

func (identifiedCatalogConnector) ExtensionIdentity() (connector.ExtensionIdentity, bool) {
	return connector.ExtensionIdentity{Extension: "example-provider", Source: extension.SourceHubJSON}, true
}

func TestCapabilityCatalogStandardModuleConnectors(t *testing.T) {
	h := newTestManagerWithModules(t, moduleswitch.Set{})
	h.store = newExtensionStore()
	startTestExtensions(t, h)
	installForTest(t, h, notesPackage(t, "1.0.0"))
	for _, id := range []string{"github", mailID} {
		if _, compiled := builtinext.LookupProgram(id); compiled {
			checkModuleConnectorCatalog(t, h, id, extension.SourceBuiltin)
		}
	}
	if row := capabilityExtensionAt(t, h, "example-notes"); row.Origin != assistantwire.IntegrationOriginInstalledExtension {
		t.Fatalf("ordinary connector extension lost its catalog entry: %+v", row)
	}
}

// The connector keeps its settings address. Only a built-in program shares
// that card. A separately installed package keeps its own extension entry.
func checkModuleConnectorCatalog(t *testing.T, h *Manager, id, source string) {
	t.Helper()
	connectors, err := h.CapabilityConnectors(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	extensions, err := h.CapabilityExtensions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var cards, packages int
	for _, row := range connectors {
		if row.ID.String() == id {
			cards++
			if !row.Builtin || row.Module.String() != id || row.OwnerExtension != "" {
				t.Fatalf("%s connector lost its module address: %+v", source, row)
			}
		}
	}
	for _, row := range extensions {
		if row.ID.String() == id {
			packages++
			if row.Origin != assistantwire.IntegrationOriginInstalledExtension || row.Dormant {
				t.Fatalf("unexpected %s extension projection: %+v", source, row)
			}
		}
	}
	wantPackages := 0
	if source == extension.SourceInstalled {
		wantPackages = 1
	}
	if cards != 1 || packages != wantPackages {
		t.Fatalf("%s (%s): got %d connector and %d extension entries, want 1 and %d", id, source, cards, packages, wantPackages)
	}
}

func TestCapabilityCatalogGitHubProvenance(t *testing.T) {
	h := newTestManagerWithModules(t, moduleswitch.Set{})
	startTestExtensions(t, h)
	readGitHub := func() assistantwire.IntegrationConnectorRead {
		t.Helper()
		rows, err := h.CapabilityConnectors(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ID == "github" {
				return row
			}
		}
		t.Fatal("GitHub connector is absent")
		return assistantwire.IntegrationConnectorRead{}
	}
	_, compiled := builtinext.LookupProgram("github")
	if compiled {
		if row := readGitHub(); !row.Builtin || row.OwnerExtension != "" || row.Module != "github" {
			t.Fatalf("built-in GitHub was not recognized: %+v", row)
		}
	}
	if err := h.replaceConnector(identifiedCatalogConnector{toolConnector{id: "github"}}); err != nil {
		t.Fatal(err)
	}
	if row := readGitHub(); row.OwnerExtension != "example-provider" || row.Module != "" || row.Builtin {
		t.Fatalf("the live extension registration was mistaken for the built-in: %+v", row)
	}
	if compiled {
		capabilityExtensionAt(t, h, "github")
	}
}

type larkAPITestExtension struct {
	hits     atomic.Int32
	upstream *httptest.Server
}

func registerLarkAPITestExtension(t *testing.T, h *Manager, id, apiItems string, respond http.HandlerFunc) *larkAPITestExtension {
	t.Helper()
	ext := &larkAPITestExtension{}
	ext.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ext.hits.Add(1)
		respond(w, r)
	}))
	t.Cleanup(ext.upstream.Close)

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "run"), []byte("#!/bin/sh\nexec "+exe+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{
		"manifest_version": 1, "id": %q, "name": %q, "version": "1.0.0",
		"engines": {"plugin_protocol": 1},
		"runtime": {"command": {%q: "bin/run"}, "http": true},
		"activation_events": ["on_startup"],
		"contributes": {"api": %s}
	}`, id, id, runtime.GOOS+"-"+runtime.GOARCH, apiItems)
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if h.extensions == nil {
		h.extensions = newExtensionsWith(h.cfg.dir, nil, h.logf, h)
		h.extensions.reg = extension.NewRegistry(t.TempDir(), nil, nil, 0)
	}
	p, err := h.extensions.reg.AddDev(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(ext.upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = roundTripFunc2(func(req *http.Request) (*http.Response, error) {
		out := req.Clone(req.Context())
		out.URL.Scheme = "http"
		out.URL.Host = strings.TrimPrefix(ext.upstream.URL, "http://")
		return http.DefaultTransport.RoundTrip(out)
	})
	h.extensions.byID[p.Record.ID] = &hubExtension{id: p.Record.ID, proc: &host.Proc{}, proxy: proxy}
	return ext
}

func findIntegrationService(services []assistantwire.IntegrationServiceRead, id assistantwire.IntegrationResourceID) *assistantwire.IntegrationServiceRead {
	for i := range services {
		if services[i].ID == id {
			return &services[i]
		}
	}
	return nil
}

func TestIntegrationServicesIgnorePartialLarkAPIProviders(t *testing.T) {
	for _, tc := range []struct {
		name     string
		apiItems string
	}{
		{
			// Published larkx 0.7.0-0.9.7 declares whole-prefix lark with only lark_docs and returns 404 on /status.
			name:     "whole-prefix docs-only feature",
			apiItems: `[{"id":"lark","prefix":"lark","features":["lark_docs"]}]`,
		},
		{
			name:     "narrowed docs-only routes with lark_docs feature",
			apiItems: `[{"id":"lark","prefix":"lark","routes":["GET /raw/documents/read","GET /raw/documents/reader/info","GET /raw/documents/media/{token}"],"features":["lark_docs"]}]`,
		},
		{
			name:     "narrowed media routes without features",
			apiItems: `[{"id":"lark-media","prefix":"lark","routes":["GET /media/{key}"]}]`,
		},
		{
			name:     "narrowed routes excluding status even with lark feature",
			apiItems: `[{"id":"lark","prefix":"lark","routes":["GET /raw/documents/read"],"features":["lark"]}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestManager(t)
			ext := registerLarkAPITestExtension(t, h, "larkx", tc.apiItems, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/lark/raw/documents/read" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"ok":true}`)
					return
				}
				http.NotFound(w, r)
			})

			for _, reg := range h.IntegrationServiceRegistrations(t.Context()) {
				if reg.ID == "lark" {
					t.Fatalf("unexpected legacy lark service registration: %+v", reg.IntegrationServiceRead)
				}
			}
			services := h.IntegrationServices(t.Context())
			if svc := findIntegrationService(services, "lark"); svc != nil {
				t.Fatalf("unexpected legacy lark service read: %+v", svc)
			}
			if got := ext.hits.Load(); got != 0 {
				t.Fatalf("partial lark provider was probed %d times, want 0", got)
			}

			// Verify both catalog projections omit a phantom unavailable service:lark item while keeping larkx healthy.
			exts, err := h.IntegrationExtensions(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			capExts, err := h.CapabilityExtensions(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			legacyCatalog := integrationcatalog.NewBook("assistant", integrationcatalog.NewInput(
				integrationcatalog.Read(exts, nil),
				integrationcatalog.Source[channel.View]{},
				integrationcatalog.Source[assistantwire.IntegrationConnectorRead]{},
				integrationcatalog.Source[assistantwire.IntegrationSubscriptionRead]{},
				services,
			)).LegacyCatalog()
			for _, item := range legacyCatalog.Items {
				if item.Ref.Kind == assistantwire.IntegrationKindService && item.Ref.ID == "lark" {
					t.Fatalf("legacy catalog projected phantom lark service: %+v", item)
				}
			}
			capCatalog := integrationcatalog.NewCapabilities("assistant", integrationcatalog.NewInput(
				integrationcatalog.Read(capExts, nil),
				integrationcatalog.Source[channel.View]{},
				integrationcatalog.Source[assistantwire.IntegrationConnectorRead]{},
				integrationcatalog.Source[assistantwire.IntegrationSubscriptionRead]{},
				services,
			), nil, nil, i18n.En).Catalog()
			for _, item := range capCatalog.Items {
				if item.Ref.Kind == assistantwire.CapabilityKindService && item.Ref.ID == "lark" {
					t.Fatalf("capabilities catalog projected phantom lark service: %+v", item)
				}
			}

			// The extension's own document route and declared features stay intact.
			if tc.name == "whole-prefix docs-only feature" {
				if features := h.features(); !slices.Contains(features, larkDocsFeature) || slices.Contains(features, "lark") {
					t.Fatalf("features = %v, want %q without %q", features, larkDocsFeature, "lark")
				}
			}
			if hp, _ := h.extensions.apiRoute(http.MethodGet, "/api/v1/lark/raw/documents/read"); tc.name != "narrowed media routes without features" && (hp == nil || hp.id != "larkx") {
				t.Fatalf("doc route owner = %+v, want larkx", hp)
			}
		})
	}
}

func TestIntegrationServicesProjectRealLarkGatewayAndSkipPartialSibling(t *testing.T) {
	for _, tc := range []struct {
		name     string
		apiItems string
		status   int
		body     string
		want     assistantwire.IntegrationAvailability
	}{
		{
			name:     "gateway with lark feature healthy",
			apiItems: `[{"id":"lark","prefix":"lark","features":["lark","lark_docs"]}]`,
			status:   http.StatusOK,
			body:     `{"configured":true,"connected":true}`,
			want:     integrationAvailable(),
		},
		{
			name:     "narrowed gateway declaring status route",
			apiItems: `[{"id":"lark","prefix":"lark","routes":["GET /status","GET /accounts"],"features":["lark"]}]`,
			status:   http.StatusOK,
			body:     `{"configured":true,"connected":false}`,
			want:     integrationUnavailable(assistantwire.IntegrationReasonNotConnected),
		},
		{
			name:     "legacy whole-prefix gateway without features reports real outage",
			apiItems: `[{"id":"lark","prefix":"lark"}]`,
			status:   http.StatusBadGateway,
			body:     `{"error":"upstream down"}`,
			want:     integrationReadFailed(),
		},
		{
			name:     "extension with both partial and gateway api items",
			apiItems: `[{"id":"docs","prefix":"lark","features":["lark_docs"]},{"id":"gw","prefix":"lark","features":["lark"]}]`,
			status:   http.StatusOK,
			body:     `{"configured":false,"connected":false}`,
			want:     assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup, Reason: assistantwire.IntegrationReasonNotConfigured},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestManager(t)
			// Register a partial docs-only sibling with an earlier ID so snapshot ordering visits it first.
			partial := registerLarkAPITestExtension(t, h, "a-larkx", `[{"id":"lark-docs","prefix":"lark","features":["lark_docs"]}]`, func(w http.ResponseWriter, r *http.Request) {
				http.NotFound(w, r)
			})
			gateway := registerLarkAPITestExtension(t, h, "z-lark-gateway", tc.apiItems, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/lark/status" || r.Header.Get("X-Persona-Role") != roleFull {
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})

			services := h.IntegrationServices(t.Context())
			svc := findIntegrationService(services, "lark")
			if svc == nil {
				t.Fatalf("missing legacy lark gateway service in %+v", services)
			}
			if !svc.LegacyConnectorAlias || svc.Connector != "lark" || svc.Availability != tc.want {
				t.Fatalf("lark gateway service = %+v, want availability %+v", svc, tc.want)
			}
			if partial.hits.Load() != 0 || gateway.hits.Load() != 1 {
				t.Fatalf("probe hits: partial=%d gateway=%d, want 0 and 1", partial.hits.Load(), gateway.hits.Load())
			}

			// Disabling the gateway removes the projected service without falling back to the partial sibling.
			if p := h.extensions.reg.GetExact("z-lark-gateway"); p != nil {
				p.Record.Enabled = false
			}
			if svc := findIntegrationService(h.IntegrationServices(t.Context()), "lark"); svc != nil {
				t.Fatalf("disabled gateway still projected: %+v", svc)
			}
			if partial.hits.Load() != 0 || gateway.hits.Load() != 1 {
				t.Fatalf("probe hits after disable: partial=%d gateway=%d, want 0 and 1", partial.hits.Load(), gateway.hits.Load())
			}
		})
	}
}
