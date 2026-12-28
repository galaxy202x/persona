package nodebrowser

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestLinuxCDPClearCookiesDoesNotWipeSiblingSubdomainsOrPublicSuffixes(t *testing.T) {
	withLinuxBrowser(t)
	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()

	future := float64(time.Now().Add(2 * time.Hour).Unix())
	fake.mu.Lock()
	fake.cookies = []cdpFullCookie{
		{Name: "a_host", Value: "1", Domain: "a.example.com", Path: "/", Expires: future},
		{Name: "a_sub", Value: "2", Domain: ".sub.a.example.com", Path: "/", Expires: future},
		{Name: "b_sib", Value: "3", Domain: "b.example.com", Path: "/", Expires: future},
		{Name: "apex", Value: "4", Domain: ".example.com", Path: "/", Expires: future},
		{Name: "other", Value: "5", Domain: "shop.other.com", Path: "/", Expires: future},
	}
	fake.mu.Unlock()

	// Clearing a public suffix must be rejected without deleting any cookies.
	for _, bad := range []string{`{"sites":["com"]}`, `{"sites":[".co.uk"]}`, `{"sites":["..example.com"]}`} {
		if _, err := Cookies(ctx, "browser.cookies.clear", json.RawMessage(bad)); err == nil {
			t.Fatalf("Linux clear must reject %s", bad)
		}
	}
	fake.mu.Lock()
	afterBad := len(fake.cookies)
	fake.mu.Unlock()
	if afterBad != 5 {
		t.Fatalf("rejected clear deleted cookies: remaining=%d, want 5", afterBad)
	}

	// Clearing a.example.com must ONLY remove a.example.com and sub.a.example.com,
	// leaving sibling b.example.com, apex .example.com, and shop.other.com intact.
	res, err := Cookies(ctx, "browser.cookies.clear", json.RawMessage(`{"sites":["a.example.com"]}`))
	if err != nil {
		t.Fatalf("clear a.example.com: %v", err)
	}
	if res.Removed != 2 {
		t.Fatalf("removed = %d, want 2 (only a.example.com and sub.a.example.com)", res.Removed)
	}
	fake.mu.Lock()
	remaining := make(map[string]bool, len(fake.cookies))
	for _, c := range fake.cookies {
		remaining[c.Name] = true
	}
	fake.mu.Unlock()
	for _, wantKept := range []string{"b_sib", "apex", "other"} {
		if !remaining[wantKept] {
			t.Fatalf("sibling/unrelated cookie %q was wiped when clearing a.example.com; remaining=%v", wantKept, remaining)
		}
	}
	for _, wantGone := range []string{"a_host", "a_sub"} {
		if remaining[wantGone] {
			t.Fatalf("target cookie %q survived clearing a.example.com", wantGone)
		}
	}
}

func TestMacOSClearCookiesRejectsAllInvalidAndPublicSuffixSites(t *testing.T) {
	withDarwinBrowser(t)
	called := 0
	defer func(f func(context.Context, string, string) (map[string]json.RawMessage, error)) { runEgo = f }(runEgo)
	runEgo = func(context.Context, string, string) (map[string]json.RawMessage, error) {
		called++
		return map[string]json.RawMessage{"removed": json.RawMessage("0"), "cookies": json.RawMessage("[]")}, nil
	}

	for _, bad := range []string{
		`{"sites":["bad site"]}`,
		`{"sites":["com"]}`,
		`{"sites":[".co.uk"]}`,
		`{"sites":["..example.com"]}`,
		`{"sites":["example.com."]}`,
	} {
		if _, err := browserCookies(context.Background(), "browser.cookies.clear", json.RawMessage(bad)); err == nil {
			t.Fatalf("macOS clear must reject %s", bad)
		}
	}
	if called != 0 {
		t.Fatalf("runEgo was called %d times for invalid clear inputs, want 0", called)
	}
}

func TestClearCookiesScopeIsolationProperty(t *testing.T) {
	withLinuxBrowser(t)
	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))

	rapid.Check(t, func(rt *rapid.T) {
		baseDomain := rapid.SampledFrom([]string{"example.com", "example.org", "demo.co.uk"}).Draw(rt, "base")
		subA := rapid.SampledFrom([]string{"a", "app", "mail"}).Draw(rt, "subA")
		subB := rapid.SampledFrom([]string{"b", "admin", "docs"}).Draw(rt, "subB")
		dotPrefix := rapid.Bool().Draw(rt, "dot_prefix")

		target := subA + "." + baseDomain
		sibling := subB + "." + baseDomain
		nested := "v1." + target
		reqSite := target
		if dotPrefix {
			reqSite = "." + target
		}

		future := float64(time.Now().Add(time.Hour).Unix())
		fake.mu.Lock()
		fake.cookies = []cdpFullCookie{
			{Name: "target", Value: "1", Domain: target, Path: "/", Expires: future},
			{Name: "nested", Value: "2", Domain: "." + nested, Path: "/", Expires: future},
			{Name: "sibling", Value: "3", Domain: sibling, Path: "/", Expires: future},
			{Name: "apex", Value: "4", Domain: "." + baseDomain, Path: "/", Expires: future},
			{Name: "suffix_trap", Value: "5", Domain: "x" + target, Path: "/", Expires: future},
		}
		fake.mu.Unlock()

		raw, _ := json.Marshal(map[string]any{"sites": []string{reqSite}})
		res, err := Cookies(context.Background(), "browser.cookies.clear", raw)
		if err != nil {
			rt.Fatalf("clear %q failed: %v", reqSite, err)
		}
		if res.Removed != 2 {
			rt.Fatalf("clear %q removed %d cookies, want 2", reqSite, res.Removed)
		}
		fake.mu.Lock()
		names := make([]string, 0, len(fake.cookies))
		for _, c := range fake.cookies {
			names = append(names, c.Name)
		}
		fake.mu.Unlock()
		joined := strings.Join(names, ",")
		if !strings.Contains(joined, "sibling") || !strings.Contains(joined, "apex") || !strings.Contains(joined, "suffix_trap") {
			rt.Fatalf("clear %q over-deleted cookies: remaining=%v", reqSite, names)
		}
	})
}
