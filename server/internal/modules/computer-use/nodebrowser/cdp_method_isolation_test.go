package nodebrowser

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestLinuxCDPBlocksNetworkLoadResourceFileChooserAndRestrictedDomains(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()

	blockedMethods := []string{
		"Network.loadNetworkResource",
		"network.loadnetworkresource",
		"IO.read",
		"IO.resolveBlob",
		"Page.setInterceptFileChooserDialog",
		"Page.handleFileChooser",
		"Extensions.loadUnpacked",
		"Extensions.getStorageItems",
		"FileSystem.getDirectory",
		"WebAuthn.enable",
		"FedCm.enable",
		"DeviceAccess.enable",
	}

	const session = "sess-cdp-method-isolation"
	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		for i, method := range blockedMethods {
			r, err := fc.callHostBinding(rctx, runnerSID, int64(i+1), "cdp", "p1", method, map[string]any{})
			if err != nil {
				return nil, err
			}
			if r.ok {
				return nil, fmt.Errorf("page.cdp(%q) unexpectedly succeeded", method)
			}
		}
		// Benign Page.* queries remain allowed.
		okRes, err := fc.callHostBinding(rctx, runnerSID, 100, "cdp", "p1", "Page.getLayoutMetrics", map[string]any{})
		if err != nil || !okRes.ok {
			return nil, fmt.Errorf("Page.getLayoutMetrics failed: res=%+v err=%v", okRes, err)
		}
		return json.RawMessage(`{"value":"isolation_ok"}`), nil
	}
	fake.mu.Unlock()

	res, err := Call(ctx, json.RawMessage(`{
		"session":"`+session+`",
		"script":"return 1",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	if err != nil || res == nil || !strings.Contains(string(res.Output), "isolation_ok") {
		t.Fatalf("allowlist method isolation call = (%+v, %v)", res, err)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, seen := range fake.methodsSeen {
		for _, blocked := range blockedMethods {
			if strings.EqualFold(seen.Method, blocked) {
				t.Fatalf("blocked CDP method %q reached Chromium on session %q", seen.Method, seen.SessionID)
			}
		}
	}
}

func TestLinuxCDPPageReloadChecksSiteAllowlist(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()

	const session = "sess-cdp-reload-guard"
	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		// Simulate the tab sitting on a disallowed origin before page.cdp("Page.reload", {}) runs.
		st := cdpSessions.get(session)
		st.mu.Lock()
		p1TID := st.pages["p1"]
		st.mu.Unlock()
		fake.mu.Lock()
		if tgt := fake.targets[p1TID]; tgt != nil {
			tgt.url = "https://evil.example/private"
		}
		fake.mu.Unlock()

		r, err := fc.callHostBinding(rctx, runnerSID, 1, "cdp", "p1", "Page.reload", map[string]any{})
		if err != nil {
			return nil, err
		}
		if r.ok {
			return nil, fmt.Errorf("page.cdp(\"Page.reload\") unexpectedly succeeded on disallowed origin")
		}
		return json.RawMessage(`{"value":"reload_blocked"}`), nil
	}
	fake.mu.Unlock()

	_, err := Call(ctx, json.RawMessage(`{
		"session":"`+session+`",
		"script":"return 1",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	if err == nil {
		t.Fatal("expected site_denied error after page.cdp(Page.reload) on disallowed origin")
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, seen := range fake.methodsSeen {
		if strings.EqualFold(seen.Method, "Page.reload") {
			t.Fatalf("Page.reload reached Chromium for disallowed origin on session %q", seen.SessionID)
		}
	}
}

func TestLinuxCDPPageNavigateNullParamsDoesNotPanic(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()

	const session = "sess-cdp-nav-null-params"
	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		// Passing JSON null as the second arg must not panic inside dispatchCDPHostOp.
		_, err := fc.callHostBinding(rctx, runnerSID, 1, "cdp", "p1", "Page.navigate", nil)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(`{"value":"no_panic"}`), nil
	}
	fake.mu.Unlock()

	res, err := Call(ctx, json.RawMessage(`{
		"session":"`+session+`",
		"script":"return 1",
		"site_policy":"legacy"
	}`))
	if err != nil || res == nil || !strings.Contains(string(res.Output), "no_panic") {
		t.Fatalf("Page.navigate with null params = (%+v, %v)", res, err)
	}
}

func TestRapidCDPBlockedMethodsCaseAndWhitespaceInvariant(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		restrictedPrefixes := []string{
			"browser.", "target.", "storage.", "domstorage.", "indexeddb.",
			"cachestorage.", "security.", "io.", "extensions.", "filesystem.",
			"webauthn.", "fedcm.", "deviceaccess.",
		}
		restrictedMethods := []string{
			"network.loadnetworkresource",
			"page.setinterceptfilechooserdialog",
			"page.handlefilechooser",
			"dom.setfileinputfiles",
			"page.setdownloadbehavior",
		}
		var base string
		if rapid.Bool().Draw(rt, "byPrefix") {
			pfx := rapid.SampledFrom(restrictedPrefixes).Draw(rt, "prefix")
			suffix := rapid.StringMatching(`[a-zA-Z]{1,12}`).Draw(rt, "suffix")
			base = pfx + suffix
		} else {
			base = rapid.SampledFrom(restrictedMethods).Draw(rt, "method")
		}
		// Randomize ASCII casing and surrounding whitespace.
		var b strings.Builder
		for i := 0; i < len(base); i++ {
			ch := base[i]
			if ch >= 'a' && ch <= 'z' && rapid.Bool().Draw(rt, fmt.Sprintf("up%d", i)) {
				ch -= 'a' - 'A'
			}
			b.WriteByte(ch)
		}
		lead := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "lead")
		trail := rapid.SampledFrom([]string{"", " ", "\n"}).Draw(rt, "trail")
		allowlist := rapid.Bool().Draw(rt, "allowlist")

		blocked, reason := isCDPMethodBlocked(lead+b.String()+trail, allowlist)
		if !blocked || reason == "" {
			rt.Fatalf("isCDPMethodBlocked(%q, allowlist=%v) = (%v, %q), want blocked", lead+b.String()+trail, allowlist, blocked, reason)
		}
	})
}
