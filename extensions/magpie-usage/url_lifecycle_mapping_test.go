package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

var personaProviderContractRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func TestFetchQuotasRejectsLinkLocalMulticastBadPortsAndControlKeys(t *testing.T) {
	var hits atomic.Int32
	client := &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
		hits.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
	})}

	blockedRemote := []string{
		"https://169.254.169.254",
		"https://169.254.169.254:443",
		"https://[fe80::1]:443",
		"https://[fe80::1%25en0]",
		"https://[fe80::1%25en0]:443",
		"https://[ff02::1%25eth0]:443",
		"https://[2001:db8::1%25eth0]:443",
		"https://[::ffff:169.254.169.254]:443",
		"https://224.0.0.1:443",
		"https://[ff02::1]:443",
		"https://magpie.example.com:0",
		"https://magpie.example.com:99999",
		"https://magpie.example.com:",
		"https://[::1]:",
		"https://magpie.example.com\\evil",
		"https://magpie.example.com/a/../b",
	}
	for _, addr := range blockedRemote {
		if _, _, err := fetchQuotas(context.Background(), client, addr, true, "valid-key"); err == nil {
			t.Errorf("remote fetchQuotas(%q) succeeded, want error", addr)
		}
	}

	blockedLocal := []string{
		"http://127.0.0.1:0",
		"http://127.0.0.1:99999",
		"http://127.0.0.1:",
		"http://[::1%25lo0]:3425",
		"http://localhost\\evil",
		"http://127.0.0.1:3425/a/../b",
	}
	for _, addr := range blockedLocal {
		if _, _, err := fetchQuotas(context.Background(), client, addr, false, ""); err == nil {
			t.Errorf("local fetchQuotas(%q) succeeded, want error", addr)
		}
	}

	badKeys := []string{
		"key\x00null",
		"key\x7fdel",
		"key\twith-tab",
		"key with space",
		"key\x0bvt",
	}
	for _, key := range badKeys {
		if _, _, err := fetchQuotas(context.Background(), client, "https://magpie.example.com", true, key); err == nil {
			t.Errorf("remote fetchQuotas accepted bad key %q, want error", key)
		}
	}

	if hits.Load() != 0 {
		t.Fatalf("unexpected outbound HTTP requests: %d", hits.Load())
	}
}

func TestFetchQuotasPreservesContextCancelAndAllowsNilContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()

	// Nil context must not fail with net/http: nil Context.
	body, _, err := fetchQuotas(nil, srv.Client(), srv.URL, false, "")
	if err != nil || body != `{"data":[]}` {
		t.Fatalf("fetchQuotas(nil ctx) = (%q, %v), want empty data with nil err", body, err)
	}

	// Already-canceled context must preserve context.Canceled.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = fetchQuotas(ctx, srv.Client(), srv.URL, false, "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("fetchQuotas(canceled) err = %v, want context.Canceled", err)
	}
}

func TestInitRejectsNilParams(t *testing.T) {
	prog := program()
	if _, err := prog.Init(context.Background(), nil, nil); err == nil {
		t.Fatal("Init(nil) succeeded, want error")
	}
}

func TestProviderMappingsEnforcePersonaProviderContract(t *testing.T) {
	secret := make([]byte, 32)
	body := `{"data":[
		{"kind":"subscription","provider":"remote/claude","user":"u1@example.invalid","readAt":"2026-12-20T10:00:00Z","windows":[{"name":"5 hours","used":10}]},
		{"kind":"subscription","provider":"remote/codex","user":"u2@example.invalid","readAt":"2026-12-20T10:00:00Z","windows":[{"name":"5 hours","used":20}]},
		{"kind":"subscription","provider":"remote/zhipu","user":"u3@example.invalid","readAt":"2026-12-20T10:00:00Z","windows":[{"name":"5 hours","used":30}]}
	]}`
	opts := buildMapOptions(nil, nil, []providerMapping{
		{Magpie: "remote/claude", Persona: "   "},
		{Magpie: "remote/codex", Persona: "  Codex Pro  "},
		{Magpie: "remote/zhipu", Persona: "!!!"},
	}, false)

	accounts, err := mapQuotas(body, secret, "scope", "en", opts)
	if err != nil {
		t.Fatalf("mapQuotas failed: %v", err)
	}
	if len(accounts) != 3 {
		t.Fatalf("got %d accounts, want 3", len(accounts))
	}
	byName := map[string]string{}
	for _, a := range accounts {
		if !personaProviderContractRE.MatchString(a.Provider) {
			t.Errorf("account %q emitted invalid provider %q", a.Name, a.Provider)
		}
		byName[a.Name] = a.Provider
	}
	if byName["u1@example.invalid"] != "remote-claude" {
		t.Errorf("blank mapping provider = %q, want remote-claude fallback", byName["u1@example.invalid"])
	}
	if byName["u2@example.invalid"] != "codex-pro" {
		t.Errorf("normalized mapping provider = %q, want codex-pro", byName["u2@example.invalid"])
	}
	if byName["u3@example.invalid"] != "remote-zhipu" {
		t.Errorf("symbol-only mapping provider = %q, want remote-zhipu fallback", byName["u3@example.invalid"])
	}
}

func TestProviderMappingsPreserveValidPersonaIdentifiers(t *testing.T) {
	secret := make([]byte, 32)
	body := `{"data":[
		{"kind":"subscription","provider":"remote/a","user":"u1@example.invalid","readAt":"2026-12-20T10:00:00Z","windows":[{"name":"5 hours","used":10}]},
		{"kind":"subscription","provider":"remote/b","user":"u2@example.invalid","readAt":"2026-12-20T10:00:00Z","windows":[{"name":"5 hours","used":20}]},
		{"kind":"subscription","provider":"remote/c","user":"u3@example.invalid","readAt":"2026-12-20T10:00:00Z","windows":[{"name":"5 hours","used":30}]}
	]}`
	opts := buildMapOptions(nil, nil, []providerMapping{
		{Magpie: "remote/a", Persona: "my--provider"},
		{Magpie: "remote/b", Persona: "custom_"},
		{Magpie: "remote/c", Persona: "  a__b-1_  "},
	}, false)

	accounts, err := mapQuotas(body, secret, "scope", "en", opts)
	if err != nil {
		t.Fatalf("mapQuotas failed: %v", err)
	}
	byName := map[string]string{}
	for _, a := range accounts {
		byName[a.Name] = a.Provider
	}
	if byName["u1@example.invalid"] != "my--provider" {
		t.Errorf("valid mapping provider = %q, want my--provider", byName["u1@example.invalid"])
	}
	if byName["u2@example.invalid"] != "custom_" {
		t.Errorf("valid mapping provider = %q, want custom_", byName["u2@example.invalid"])
	}
	if byName["u3@example.invalid"] != "a__b-1_" {
		t.Errorf("trimmed valid mapping provider = %q, want a__b-1_", byName["u3@example.invalid"])
	}
}

func TestRapidValidPersonaProvidersPreservedExact(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		validPersona := rapid.StringMatching(`^[a-z0-9][a-z0-9_-]{0,31}$`).Draw(rt, "validPersona")
		opts := buildMapOptions(nil, nil, []providerMapping{{Magpie: "remote/x", Persona: validPersona}}, false)
		if got := opts.personaProviders["remote/x"]; got != validPersona {
			rt.Fatalf("valid persona_provider %q was rewritten to %q", validPersona, got)
		}
	})
}

func TestWhitespaceNotReadSinceDoesNotDropValidWindow(t *testing.T) {
	body := `{"data":[{"kind":"subscription","provider":"claude","user":"alice","readAt":"2026-12-20T10:00:00Z","windows":[{"name":"5 hours","used":35,"notReadSince":"   \t "}]}]}`
	accounts, err := mapQuotas(body, make([]byte, 32), "scope", "en", mapOptions{})
	if err != nil {
		t.Fatalf("mapQuotas failed: %v", err)
	}
	if len(accounts) != 1 || len(accounts[0].Windows) != 1 || accounts[0].Windows[0].Used != 35 {
		t.Fatalf("whitespace-only notReadSince dropped window: %+v", accounts)
	}
}

func TestRapidMappedProvidersAlwaysSatisfyContract(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		rawProvider := rapid.StringMatching(`[A-Za-z0-9/ _-]{1,24}`).Draw(rt, "rawProvider")
		mappedPersona := rapid.StringOfN(rapid.Rune(), 0, 48, 48).Draw(rt, "mappedPersona")
		if normalizeProvider(rawProvider) == "" {
			return
		}
		payload, err := json.Marshal(map[string]any{
			"data": []map[string]any{{
				"kind":     "subscription",
				"provider": rawProvider,
				"user":     "alice@example.invalid",
				"readAt":   "2026-12-20T10:00:00Z",
				"windows":  []map[string]any{{"name": "5 hours", "used": 25}},
			}},
		})
		if err != nil {
			rt.Fatal(err)
		}
		opts := buildMapOptions(nil, nil, []providerMapping{{Magpie: rawProvider, Persona: mappedPersona}}, false)
		accounts, err := mapQuotas(string(payload), make([]byte, 32), "scope", "en", opts)
		if err != nil {
			rt.Fatalf("mapQuotas failed: %v", err)
		}
		if len(accounts) != 1 {
			rt.Fatalf("expected 1 account, got %d", len(accounts))
		}
		if !personaProviderContractRE.MatchString(accounts[0].Provider) {
			rt.Fatalf("provider %q violated contract for mapping %q -> %q", accounts[0].Provider, rawProvider, mappedPersona)
		}
	})
}

func TestRapidRemoteFetchNeverDialsDisallowedIPsOrBadKeys(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var dialed atomic.Int32
		client := &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
			dialed.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
		})}

		kind := rapid.IntRange(0, 4).Draw(rt, "kind")
		var addr, key string
		key = "good-quota-key"
		switch kind {
		case 0: // link-local IPv4 169.254.x.y
			b3 := rapid.IntRange(0, 255).Draw(rt, "b3")
			b4 := rapid.IntRange(0, 255).Draw(rt, "b4")
			addr = fmt.Sprintf("https://169.254.%d.%d", b3, b4)
		case 1: // multicast IPv4 224-239
			b1 := rapid.IntRange(224, 239).Draw(rt, "b1")
			addr = fmt.Sprintf("https://%d.0.0.1:443", b1)
		case 2: // invalid port > 65535 or 0
			p := rapid.SampledFrom([]string{"0", "65536", "99999", ""}).Draw(rt, "port")
			addr = "https://magpie.example.com:" + p
		case 3: // control char or whitespace in key
			bad := rapid.SampledFrom([]string{"\x00", "\r", "\n", "\t", " ", "\x1f", "\x7f"}).Draw(rt, "badChar")
			addr = "https://magpie.example.com"
			key = "prefix" + bad + "suffix"
		case 4: // IPv6 link-local / multicast / zoned IPv6
			zone := rapid.StringMatching(`[a-z][a-z0-9]{0,5}`).Draw(rt, "zone")
			addr = rapid.SampledFrom([]string{
				"https://[fe80::1]",
				"https://[fe80::1%25" + zone + "]",
				"https://[ff02::1]",
				"https://[ff02::1%25" + zone + "]",
				"https://[2001:db8::1%25" + zone + "]",
				"https://[::ffff:169.254.169.254]",
			}).Draw(rt, "v6")
		}

		if _, _, err := fetchQuotas(context.Background(), client, addr, true, key); err == nil {
			rt.Fatalf("fetchQuotas(%q, key=%q) unexpectedly succeeded", addr, key)
		}
		if dialed.Load() != 0 {
			rt.Fatalf("fetchQuotas dialed disallowed target %q (key=%q)", addr, key)
		}
	})
}
