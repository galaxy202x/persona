package extmgr

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/denohost"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

var killedProbe = sandbox.Support{OS: "linux", Transient: true, Why: i18n.T(i18n.Default, "extension-status.sandbox_bwrap_start", i18n.Args{"err": "signal: killed"})}

// workingSandbox is this machine's sandbox, or where it has none one whose programs cannot run: real says which.
func workingSandbox() (sup sandbox.Support, real bool) {
	if sup = sandbox.Probe(); sup.Available() {
		return sup, true
	}
	return sandbox.Support{OS: "linux", Bwrap: "/usr/bin/bwrap"}, false
}

// useSandboxProbe makes every probe of this test answer probe().
func useSandboxProbe(t *testing.T, probe func() sandbox.Support) {
	old := sandboxProbe
	sandboxProbe = probe
	t.Cleanup(func() { sandboxProbe = old })
}

// sandboxThatMayWork has the probes cut short until works is set, and workingSandbox's answer from then on.
func sandboxThatMayWork(t *testing.T) (works *atomic.Bool, real bool) {
	works = new(atomic.Bool)
	sup, real := workingSandbox()
	useSandboxProbe(t, func() sandbox.Support {
		if works.Load() {
			return sup
		}
		return killedProbe
	})
	return works, real
}

// installBoxed installs the boxed package from its directory with the sandbox's default on.
func installBoxed(t *testing.T, h *Manager) http.Handler {
	t.Helper()
	return installBoxedFrom(t, h, boxedPackage(t))
}

func installBoxedFrom(t *testing.T, h *Manager, dir string) http.Handler {
	t.Helper()
	h.extensions.sandboxes.noDefault = false
	mux := h.routes()
	code, pv := call(t, mux, "POST", "/api/v1/extensions/-/preview", h.cfg.Token, `{"source": "dir:`+dir+`"}`)
	if code != 200 {
		t.Fatalf("preview: %d %v", code, pv)
	}
	code, d := call(t, mux, "POST", "/api/v1/extensions/-/install", h.cfg.Token,
		fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"]))
	if code != 200 {
		t.Fatalf("install: %d %v", code, d)
	}
	return mux
}

// checkWaiting fails unless the boxed extension is stopped and says its sandbox check is being retried.
func checkWaiting(t *testing.T, h *Manager, mux http.Handler) {
	t.Helper()
	if hp := h.extensions.get("boxed"); hp == nil || hp.proc != nil {
		t.Fatalf("it has a process without a sandbox: %+v", hp)
	}
	if h.extensions.sandboxes.proxyIfStarted() != nil {
		t.Fatal("the egress proxy started without a sandbox")
	}
	code, d := call(t, mux, "GET", "/api/v1/extensions/boxed/-/", h.cfg.Token, "")
	sb, _ := d["sandbox"].(map[string]any)
	before, _, _ := strings.Cut(i18n.T(i18n.Default, "hub-extension_sandbox.start_retrying", i18n.Args{"why": "|"}), "|")
	if code != 200 || d["status"] != host.StateStarting || !strings.HasPrefix(fmt.Sprint(d["error"]), before) ||
		sb["enabled"] != true || sb["active"] != false || !strings.HasPrefix(fmt.Sprint(sb["why"]), before) {
		t.Fatalf("waiting for the sandbox: %d status %v, error %v, sandbox %v", code, d["status"], d["error"], sb)
	}
}

// checkStarted waits for the boxed extension to start by itself, in the sandbox.
func checkStarted(t *testing.T, h *Manager, real bool) {
	t.Helper()
	waitLong(t, "the extension starting by itself", func() bool {
		hp := h.extensions.get("boxed")
		return hp != nil && hp.proc != nil && (!real || hp.proc.Ready())
	})
	if h.extensions.get("boxed").proc.Spec().Wrap == nil {
		t.Fatal("it started outside the sandbox")
	}
}

// A probe cut short by a busy machine leaves the extension waiting, and it starts by itself once a probe answers; the
// hub is told, or it would not relay the extension's API.
func TestSandboxedExtensionStartsAfterCutShortProbe(t *testing.T) {
	works, real := sandboxThatMayWork(t)
	h, _ := extensionTestHub(t)
	mux := installBoxed(t, h)
	checkWaiting(t, h, mux)
	works.Store(true)
	checkStarted(t, h, real)
	waitLong(t, "the hub hearing of its API", func() bool {
		th := hubOf(h)
		th.mu.Lock()
		defer th.mu.Unlock()
		return len(th.reports) > 0 && slices.ContainsFunc(th.reports[len(th.reports)-1].APIs, func(a extwire.APIPrefix) bool { return a.Prefix == "boxedx" })
	})
}

// The clients are told once the pages of an extension that waited are there: the places they read meanwhile lack them.
func TestSandboxRetryTellsClientsOfPages(t *testing.T) {
	works, real := sandboxThatMayWork(t)
	dir := boxedPackage(t)
	file := filepath.Join(dir, extension.ManifestFile)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.Replace(string(raw), `"contributes": {`, `"contributes": {"ui": [{"id": "home", "title": "Boxed Home", "placement": "nav_page"}], `, 1))
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	h, _ := extensionTestHub(t)
	mux := installBoxedFrom(t, h, dir)
	places := func() int {
		code, d := call(t, mux, "GET", "/api/v1/extensions/-/ui", h.cfg.Token, "")
		ui, ok := d["ui"].([]any)
		if code != 200 || !ok {
			t.Fatalf("places: %d %v", code, d)
		}
		return len(ui)
	}
	told := func() int { return len(hubOf(h).broadcastsOf(string(assistantwire.AssistantPagesChanged))) }
	before := told()
	if n := places(); n != 0 {
		t.Fatalf("%d places while it waits", n)
	}
	works.Store(true)
	checkStarted(t, h, real)
	waitLong(t, "the clients hearing of its pages", func() bool { return told() == before+1 })
	if n := places(); n != 1 {
		t.Fatalf("%d places once the clients were told", n)
	}
}

// A restart, a sandbox switched off or an upgrade that comes as the retry ends keeps the runtime it started.
func TestSandboxRetryLeavesNewerRuntime(t *testing.T) {
	works, _ := sandboxThatMayWork(t)
	h, _ := extensionTestHub(t)
	installBoxed(t, h)
	ps := h.extensions
	works.Store(true)

	// The retry's probe has answered and it waits for the lock another change holds, which has not replaced hp yet.
	asked, ended := make(chan struct{}), make(chan struct{})
	hp := &hubExtension{id: "boxed", status: host.StateStarting}
	hp.sandboxRetry = func() bool { close(asked); return false }
	unlock := ps.lockRuntime("boxed")
	ps.mu.Lock()
	ps.byID["boxed"] = hp
	ps.mu.Unlock()
	go func() { defer close(ended); ps.retrySandboxed(t.Context(), "boxed", hp) }()
	select {
	case <-asked:
	case <-time.After(15 * time.Second):
		unlock()
		t.Fatal("the retry never probed")
	}
	waitLong(t, "the retry reaching the runtime lock", func() bool {
		ps.mu.Lock()
		defer ps.mu.Unlock()
		return ps.runtimeLocks["boxed"].refs > 1
	})
	_, newer := ps.applyRuntime(t.Context(), "boxed", nil)
	unlock()
	<-ended
	if newer == nil || newer.proc == nil || ps.get("boxed") != newer {
		t.Fatalf("the retry replaced the runtime started meanwhile: %p, now %p", newer, ps.get("boxed"))
	}
}

// Extensions waiting for the sandbox share one probe at a time, and none is tried again at once.
func TestSandboxRetriesShareOneProbe(t *testing.T) {
	for _, source := range []bool{false, true} {
		t.Run(fmt.Sprintf("source %v", source), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls, running, most atomic.Int32
				probe := func() {
					calls.Add(1)
					most.Store(max(most.Load(), running.Add(1)))
					<-time.After(sandboxProbeWait / 2)
					running.Add(-1)
				}
				useSandboxProbe(t, func() sandbox.Support { probe(); return killedProbe })
				old := sourceResources
				t.Cleanup(func() { sourceResources = old })
				sourceResources = func(string) (bool, error) {
					probe()
					return false, sandbox.Transient(i18n.Err("extension-status.sandbox_unavailable"))
				}
				ps := &extensions{byID: map[string]*hubExtension{}}
				_, retry := ps.sandboxSupportSoon()
				if source {
					calls.Store(0)
					_, retry = ps.sourceSupportSoon()
				}
				ctx, cancel := context.WithCancel(t.Context())
				var wg sync.WaitGroup
				defer wg.Wait()
				defer cancel()
				for i := range 5 {
					id := fmt.Sprintf("waiting-%d", i)
					hp := &hubExtension{id: id, status: host.StateStarting, sandboxRetry: retry}
					ps.mu.Lock()
					ps.byID[id] = hp
					ps.mu.Unlock()
					wg.Go(func() { ps.retrySandboxed(ctx, id, hp) })
				}
				<-time.After(sandboxRetryFirst - time.Millisecond)
				if n := calls.Load(); n != 1 {
					t.Fatalf("%d probes before the first retry is due, want the first one alone", n)
				}
				<-time.After(sandboxRetryFirst)
				if n := calls.Load(); n != 2 || most.Load() != 1 {
					t.Fatalf("%d probes, %d at once; want one retry for all", n, most.Load())
				}
			})
		})
	}
}

// A retry that finds the machine has no sandbox ends there: stopped, with that reason.
func TestSandboxRetryEndsAtDefiniteFailure(t *testing.T) {
	var definite atomic.Bool
	refused := sandbox.Support{OS: "linux", Why: i18n.T(i18n.Default, "extension-status.sandbox_no_bwrap")}
	useSandboxProbe(t, func() sandbox.Support {
		if definite.Load() {
			return refused
		}
		return killedProbe
	})
	h, _ := extensionTestHub(t)
	mux := installBoxed(t, h)
	checkWaiting(t, h, mux)
	definite.Store(true)
	want := i18n.T(i18n.Default, "hub-extension_sandbox.start_blocked", i18n.Args{"why": refused.Why})
	waitLong(t, "the definite failure", func() bool {
		hp := h.extensions.get("boxed")
		return hp != nil && hp.status == host.StateError && hp.err == want
	})
	if hp := h.extensions.get("boxed"); hp.proc != nil || hp.sandboxRetry != nil {
		t.Fatalf("a machine without a sandbox: %+v", hp)
	}
}

// A package that took over what its built-in left and cannot be started, at once or once its sandbox check settled, has
// failed: nobody is told it was upgraded, and the installation and its data stay.
func TestAdoptedPackageCannotStart(t *testing.T) {
	refused := sandbox.Support{OS: "linux", Why: i18n.T(i18n.Default, "extension-status.sandbox_no_bwrap")}
	for _, first := range []sandbox.Support{refused, killedProbe} {
		var settled atomic.Bool
		useSandboxProbe(t, func() sandbox.Support {
			if settled.Load() {
				return refused
			}
			return first
		})
		ctx := t.Context()
		h, phone, reg, _ := autoHandoffHub(t, true)
		kept := filepath.Join(reg.DataDir(standardID), "kept")
		if err := errors.Join(os.MkdirAll(filepath.Dir(kept), 0o755), os.WriteFile(kept, []byte("x"), 0o600)); err != nil {
			t.Fatal(err)
		}
		reg = restartWithBuiltin(t, h, standardID, builtinext.StandardExtension{})
		h.extensions.sandboxes.settings.On = map[string]bool{standardID: true}
		publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
		h.extensionUpgrades().upgrade(ctx)
		settled.Store(true)
		h.extensions.ops.mu.Lock()
		ids := slices.Collect(maps.Keys(h.extensions.ops.byID))
		h.extensions.ops.mu.Unlock()
		if len(ids) != 1 {
			t.Fatalf("operations = %v, want the one that took it over", ids)
		}
		if v := waitOp(t, h, ids[0], opFailed, opSucceeded); v.ErrorCode != "start_failed" || !strings.Contains(v.Error, refused.Why) {
			t.Errorf("transient %v: operation %+v", first.Transient, v)
		}
		s, err := h.extensionUpgrades().settingsForTest(ctx)
		if n := s.Last[standardID]; err != nil || n.Kind != upgradeFailed || !strings.Contains(n.Detail, refused.Why) {
			t.Errorf("transient %v: note %+v, %v", first.Transient, n, err)
		}
		u := h.extensionUpgrades()
		// The installed build is exactly the failed one: later looks must not mistake it for an upgrade and drop the note.
		for range 2 {
			u.upgrade(ctx)
			s, err = u.settingsForTest(ctx)
			if n := s.Last[standardID]; err != nil || n.Kind != upgradeFailed || !strings.Contains(n.Detail, refused.Why) {
				t.Fatalf("transient %v: note dropped after another look: %+v, %v", first.Transient, n, err)
			}
		}
		th := hubOf(h)
		th.mu.Lock()
		if told := fmt.Sprint(th.pushes); strings.Contains(told, "kind:upgraded") {
			t.Errorf("transient %v: told %s", first.Transient, told)
		}
		th.mu.Unlock()
		if got := reg.SnapshotExact(standardID).Record; got.Version != "9.9.9" || !got.Enabled || !got.VerifiedLegacyDataOwner() {
			t.Errorf("transient %v: record %+v", first.Transient, got)
		}
		if _, err := os.Stat(kept); err != nil {
			t.Error(err)
		}
		// The cut-short probe branch retries in the background; let it settle before replacing the runtime, as
		// watchUpgrade does, so its applyOver cannot race the injected process.
		if hp := h.extensions.get(standardID); hp != nil {
			h.extensions.afterSandboxRetry(ctx, reg.SnapshotExact(standardID), hp)
		}
		// Once that same build is observed running, the failure note is stale.
		proc := host.Start(ctx, host.Spec{
			ID: standardID, Name: standardID, Command: selfExecutable(),
			Args: []string{"run-fixture", "9.9.9"}, RPC: true, Startup: true, CleanEnv: true,
		})
		t.Cleanup(proc.Stop)
		h.extensions.mu.Lock()
		h.extensions.byID[standardID] = &hubExtension{id: standardID, proc: proc}
		h.extensions.mu.Unlock()
		waitLong(t, "the adopted build to run", func() bool {
			state, _ := proc.Status()
			return state == host.StateRunning
		})
		u.upgrade(ctx)
		if s, err = u.settingsForTest(ctx); err != nil || s.Last[standardID].Kind != "" {
			t.Fatalf("transient %v: a running version kept the failure note: %+v, %v", first.Transient, s.Last[standardID], err)
		}
		// A note naming a version the owner no longer has installed is stale as well.
		_ = u.change(ctx, func(st *extensionUpgradeSettings) {
			st.note(standardID, ExtensionUpgradeNote{Kind: upgradeFailed, To: "9.9.9", Detail: refused.Why})
		})
		h.extensions.reg.GetExact(standardID).Record.Version = "10.0.0"
		u.upgrade(ctx)
		if s, err = u.settingsForTest(ctx); err != nil || s.Last[standardID].Kind != "" {
			t.Fatalf("transient %v: another installed version kept the failure note: %+v, %v", first.Transient, s.Last[standardID], err)
		}
	}
}

// While a probe hangs, the manager still starts and serves, lists, details and settings answer, and the extension
// starts once the probe does.
func TestSlowSandboxProbeHoldsNothing(t *testing.T) {
	sup, real := workingSandbox()
	answer := make(chan struct{})
	useSandboxProbe(t, func() sandbox.Support { <-answer; return sup })
	release := func() {
		select {
		case <-answer:
		default:
			close(answer)
		}
	}

	h := newRunOrderTestManager(t)
	store := newExtensionStore()
	h.store = store
	reg := extension.NewRegistry(extensionsRoot(h.cfg.dir, h.logf), store, hubSealer{h}, 0)
	if err := reg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	pv, err := reg.Preview(t.Context(), "dir:"+boxedPackage(t), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Install(t.Context(), pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), extensionSandboxKey, sandboxSettings{Seeded: true}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	t.Cleanup(func() { release(); cancel(); <-done })

	select {
	case <-h.Started():
	case <-time.After(20 * time.Second):
		t.Fatal("the manager waits for the sandbox probe before it serves anything")
	}
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/v1/extensions/-/prompts", ""},
		{"GET", "/api/v1/extensions", ""},
		{"GET", "/api/v1/extensions/boxed/-/", ""},
		{"PUT", "/api/v1/extensions/boxed/-/sandbox", `{"enabled": true}`},
	} {
		r := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		r.Header.Set(extwire.HeaderRole, roleFull)
		r.Header.Set(extwire.HeaderOwner, "1")
		w, served := httptest.NewRecorder(), make(chan struct{})
		go func() { defer close(served); h.ServeHTTP(w, r) }()
		select {
		case <-served:
			if w.Code != 200 {
				t.Fatalf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s %s waits for the sandbox probe", c.method, c.path)
		}
	}
	if hp := h.extensions.get("boxed"); hp == nil || hp.proc != nil || hp.status != host.StateStarting {
		t.Fatalf("waiting for the probe: %+v", hp)
	}
	release()
	checkStarted(t, h, real)
}

// An automatic upgrade is judged by the start its sandbox let it make, not rolled back because the machine was busy.
func TestUpgradeWatchWaitsForSandboxRetry(t *testing.T) {
	sup, real := workingSandbox()
	if !real {
		t.Skip("no sandbox here to start the new version in")
	}
	var works atomic.Bool
	useSandboxProbe(t, func() sandbox.Support {
		if works.Load() {
			return sup
		}
		return killedProbe
	})
	h, _ := extensionTestHub(t)
	installBoxed(t, h)
	ps := h.extensions
	works.Store(true)
	if verdict, why := ps.watchUpgrade(t.Context(), ps.reg.SnapshotExact("boxed"), ps.get("boxed"), nil, true); verdict != watchConfirmed {
		t.Fatalf("verdict %d: %s", verdict, why)
	}
}

// A source runtime's own probe is retried and never waited for in the same way.
func TestSourceRuntimeSandboxRetry(t *testing.T) {
	old := sourceResources
	t.Cleanup(func() { sourceResources = old })
	h, _ := extensionTestHub(t)
	h.cfg.ExtensionRuntime = &denohost.Config{Path: "/opt/deno/bin/deno", Version: "2.9.6", SHA256: strings.Repeat("a", 64)}
	p := &extension.Extension{Manifest: &extension.Manifest{Runtime: &extension.Runtime{Mode: extension.RuntimeDeno}},
		Record: extension.Record{ID: "example", Source: extension.SourceInstalled}}
	refused := i18n.Err("extension-status.sandbox_unavailable")
	for _, c := range []struct {
		name  string
		err   error
		retry bool
	}{
		{"cut short", sandbox.Transient(refused), true},
		{"refused", refused, false},
	} {
		sourceResources = func(string) (bool, error) { return false, c.err }
		hp := &hubExtension{}
		err := h.extensions.confine(t.Context(), p, hp, &host.Spec{})
		if err == nil || (hp.sandboxRetry != nil) != c.retry {
			t.Fatalf("%s: err %v, retried %v", c.name, err, hp.sandboxRetry != nil)
		}
		if st := h.extensions.sandboxOf(t.Context(), p); st.Active || (st.retry != nil) != c.retry {
			t.Fatalf("%s: %+v", c.name, st)
		}
	}
	answer := make(chan struct{})
	defer close(answer)
	sourceResources = func(string) (bool, error) { <-answer; return false, nil }
	if st := h.extensions.sandboxOf(t.Context(), p); st.Active || st.retry == nil {
		t.Fatalf("still running: %+v", st)
	}
}
