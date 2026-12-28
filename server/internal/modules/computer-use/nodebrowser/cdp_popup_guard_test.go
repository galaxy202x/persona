package nodebrowser

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/browsersite"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func TestCDPSiteGuardResolvesRelativeAndProtocolRelativeNoopenerPopups(t *testing.T) {
	withLinuxBrowser(t)
	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPURL, "")
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()

	findSessionPage := func(session string) (string, string) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		st := cdpSessions.get(session)
		st.mu.Lock()
		tid := st.pages["p1"]
		st.mu.Unlock()
		for sid, mapped := range fake.sessions {
			if mapped == tid {
				return tid, sid
			}
		}
		return tid, ""
	}

	// 1. Disallowed protocol-relative noopener popup (<a target="_blank" href="//evil-rel.example/phish">)
	// on https://allowed.example/app/index.html must match Target.attachedToTarget when Chromium delivers
	// the resolved URL https://evil-rel.example/phish with empty openerId, and close it via Target.closeTarget
	// rather than calling Runtime.runIfWaitingForDebugger.
	fake.mu.Lock()
	fake.closedTargets = nil
	fake.methodsSeen = nil
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		_, _ = fc.callHostBinding(rctx, runnerSID, 1, "goto", "p1", "https://allowed.example/app/index.html")
		p1TID, p1SID := findSessionPage("sess-popup-proto-rel")
		fake.mu.Lock()
		mainFrame := fake.targets[p1TID].mainFrame
		fake.mu.Unlock()
		_ = fc.emitEvent(rctx, p1SID, "Page.frameNavigated", map[string]any{
			"frame": map[string]any{"id": mainFrame, "url": "https://allowed.example/app/index.html"},
		})
		_ = fc.emitEvent(rctx, p1SID, "Page.windowOpen", map[string]any{
			"url":            "//evil-rel.example/phish",
			"windowName":     "_blank",
			"windowFeatures": []string{"noopener"},
		})
		_ = fc.emitEvent(rctx, "", "Target.attachedToTarget", map[string]any{
			"sessionId":          "popup-proto-rel-sid",
			"waitingForDebugger": true,
			"targetInfo": map[string]any{
				"targetId": "popup-proto-rel-1",
				"type":     "page",
				"url":      "https://evil-rel.example/phish",
			},
		})
		_, _ = fc.callHostBinding(rctx, runnerSID, 2, "url", "p1")
		return json.RawMessage(`{"value":"ok"}`), nil
	}
	fake.mu.Unlock()

	_, err := Call(ctx, json.RawMessage(`{
		"session":"sess-popup-proto-rel",
		"script":"await page.goto('https://allowed.example/app/index.html')",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied || !strings.Contains(string(coded.Data), "https://evil-rel.example") {
		t.Fatalf("protocol-relative noopener popup err = %v, want browser_site_denied(https://evil-rel.example)", err)
	}
	fake.mu.Lock()
	protoRelClosed := false
	for _, tid := range fake.closedTargets {
		if tid == "popup-proto-rel-1" {
			protoRelClosed = true
		}
	}
	protoRelResumed := false
	for _, c := range fake.methodsSeen {
		if c.SessionID == "popup-proto-rel-sid" && c.Method == "Runtime.runIfWaitingForDebugger" {
			protoRelResumed = true
		}
	}
	fake.mu.Unlock()
	if !protoRelClosed || protoRelResumed {
		t.Fatalf("disallowed protocol-relative noopener popup: closed=%v resumed=%v, want closed=true resumed=false", protoRelClosed, protoRelResumed)
	}

	// 2. Allowed relative noopener popup (<a target="_blank" href="/redirect">) on https://allowed.example/app/index.html
	// must match Target.attachedToTarget when Chromium delivers https://allowed.example/redirect with empty openerId,
	// attach Fetch interception before resuming, and block a subsequent redirect to https://evil-redir.example/.
	fake.mu.Lock()
	fake.closedTargets = nil
	fake.methodsSeen = nil
	fake.targets["popup-rel-redir-1"] = &fakeCDPTarget{
		id:        "popup-rel-redir-1",
		url:       "https://allowed.example/redirect",
		mainFrame: "frame-popup-rel-redir-1",
	}
	fake.sessions["popup-rel-redir-sid"] = "popup-rel-redir-1"
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		_, _ = fc.callHostBinding(rctx, runnerSID, 1, "goto", "p1", "https://allowed.example/app/index.html")
		p1TID, p1SID := findSessionPage("sess-popup-rel-redir")
		fake.mu.Lock()
		mainFrame := fake.targets[p1TID].mainFrame
		fake.mu.Unlock()
		_ = fc.emitEvent(rctx, p1SID, "Page.frameNavigated", map[string]any{
			"frame": map[string]any{"id": mainFrame, "url": "https://allowed.example/app/index.html"},
		})
		_ = fc.emitEvent(rctx, p1SID, "Page.windowOpen", map[string]any{
			"url":            "/redirect",
			"windowName":     "_blank",
			"windowFeatures": []string{"noopener"},
		})
		_ = fc.emitEvent(rctx, "", "Target.attachedToTarget", map[string]any{
			"sessionId":          "popup-rel-redir-sid",
			"waitingForDebugger": true,
			"targetInfo": map[string]any{
				"targetId": "popup-rel-redir-1",
				"type":     "page",
				"url":      "https://allowed.example/redirect",
			},
		})
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			fake.mu.Lock()
			done := false
			for _, c := range fake.methodsSeen {
				if c.SessionID == "popup-rel-redir-sid" && c.Method == "Runtime.runIfWaitingForDebugger" {
					done = true
					break
				}
			}
			fake.mu.Unlock()
			if done {
				break
			}
			runtime.Gosched()
		}
		_ = fc.emitEvent(rctx, "popup-rel-redir-sid", "Fetch.requestPaused", map[string]any{
			"requestId":    "req-redir-evil",
			"frameId":      "frame-popup-rel-redir-1",
			"resourceType": "Document",
			"request":      map[string]any{"url": "https://evil-redir.example/steal"},
		})
		_, _ = fc.callHostBinding(rctx, runnerSID, 2, "url", "p1")
		return json.RawMessage(`{"value":"ok"}`), nil
	}
	fake.mu.Unlock()

	_, err = Call(ctx, json.RawMessage(`{
		"session":"sess-popup-rel-redir",
		"script":"await page.goto('https://allowed.example/app/index.html')",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied || !strings.Contains(string(coded.Data), "https://evil-redir.example") {
		t.Fatalf("relative noopener popup redirect err = %v, want browser_site_denied(https://evil-redir.example)", err)
	}
	fake.mu.Lock()
	sawFetchEnable := false
	for _, c := range fake.methodsSeen {
		if c.SessionID == "popup-rel-redir-sid" && c.Method == "Fetch.enable" {
			sawFetchEnable = true
		}
	}
	fake.mu.Unlock()
	if !sawFetchEnable {
		t.Fatal("relative noopener popup was resumed without attaching Fetch.enable")
	}
}

func TestRapidPendingPopupMatchesResolvedRelativeURLs(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		host := rapid.StringMatching(`[a-z]{3,8}\.example`).Draw(rt, "host")
		basePath := rapid.StringMatching(`/[a-z]{2,6}/index\.html`).Draw(rt, "basePath")
		baseURL := "https://" + host + basePath
		relPath := rapid.StringMatching(`[a-z]{2,8}/[a-z]{2,8}`).Draw(rt, "relPath")

		mode := rapid.IntRange(0, 2).Draw(rt, "mode")
		var windowOpenURL, attachedURL string
		var wantDenied bool
		switch mode {
		case 0: // root-relative same-origin allowed
			windowOpenURL = "/" + relPath
			attachedURL = "https://" + host + "/" + relPath
			wantDenied = false
		case 1: // path-relative same-origin allowed
			windowOpenURL = relPath
			attachedURL = "https://" + host + basePath[:strings.LastIndex(basePath, "/")+1] + relPath
			wantDenied = false
		default: // protocol-relative cross-origin denied
			evilHost := rapid.StringMatching(`evil-[a-z]{2,6}\.example`).Draw(rt, "evilHost")
			windowOpenURL = "//" + evilHost + "/" + relPath
			attachedURL = "https://" + evilHost + "/" + relPath
			wantDenied = true
		}

		g := &cdpSiteGuard{
			enabled:       true,
			allowed:       []string{"https://" + host},
			tabs:          map[string]*cdpGuardedTab{"sid-1": {mainFrameID: "f1", lastURL: baseURL}},
			knownTargets:  map[string]bool{},
			ownedSessions: map[string]bool{},
		}
		rawParams, _ := json.Marshal(map[string]any{"url": windowOpenURL})
		g.onEvent(cdpEvent{SessionID: "sid-1", Method: "Page.windowOpen", Params: rawParams})

		g.mu.Lock()
		pp, ok := g.consumePendingPopupLocked(attachedURL)
		g.mu.Unlock()
		if !ok {
			rt.Fatalf("pending popup from Page.windowOpen(%q) on %q did not match Target.attachedToTarget(%q)",
				windowOpenURL, baseURL, attachedURL)
		}
		if pp.denied != wantDenied {
			rt.Fatalf("pending popup denied=%v want %v for %q -> %q", pp.denied, wantDenied, windowOpenURL, attachedURL)
		}
	})
}
