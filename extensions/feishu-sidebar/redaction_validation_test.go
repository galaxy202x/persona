package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestBadBaseURLErrorRedactsSecretsAcrossAllSurfaces(t *testing.T) {
	cases := []struct {
		name    string
		hubURL  string
		secrets []string
	}{
		{
			name:    "userinfo basic creds",
			hubURL:  "https://alice:SuperSecret99@hub.example.com",
			secrets: []string{"alice", "SuperSecret99"},
		},
		{
			name:    "password containing at sign",
			hubURL:  "https://alice:p@ssword42@hub.example.com/app",
			secrets: []string{"alice", "p@ssword42", "ssword42"},
		},
		{
			name:    "token-only userinfo",
			hubURL:  "https://tok_live_98765@hub.example.com",
			secrets: []string{"tok_live_98765"},
		},
		{
			name:    "query and fragment tokens",
			hubURL:  "https://hub.example.com/?token=qsecret123#access_token=fsecret456",
			secrets: []string{"qsecret123", "fsecret456"},
		},
		{
			name:    "control char with credentials",
			hubURL:  "https://alice:lineSecret1@hub.example.com\nhttps://bob:lineSecret2@evil.example.com",
			secrets: []string{"alice", "lineSecret1", "bob", "lineSecret2"},
		},
		{
			name:    "schemeless credentials",
			hubURL:  "alice:NoSchemeSecret@hub.example.com/prefix",
			secrets: []string{"alice", "NoSchemeSecret"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := normalizeBase(tc.hubURL)
			if err == nil {
				t.Fatalf("normalizeBase(%q) succeeded, want error", tc.hubURL)
			}
			for _, locale := range []string{"zh-Hans", "en-US"} {
				cfg, _ := json.Marshal(Config{HubURL: tc.hubURL, Path: "/"})
				a := newApp()
				if _, initErr := a.init(context.Background(), &ext.Init{
					InitializeParams: wire.InitializeParams{
						Config: cfg,
						Hub:    wire.HubInfo{Locale: locale},
					},
				}, nil); initErr != nil {
					t.Fatalf("init(%s): %v", locale, initErr)
				}

				st := a.status()
				if st["state"] != "error" {
					t.Fatalf("status(%s) state = %v, want error", locale, st["state"])
				}
				statusErr, _ := st["error"].(string)

				view, renderErr := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale}})
				if renderErr != nil {
					t.Fatalf("render(%s): %v", locale, renderErr)
				}
				if checkErr := wire.CheckView(view); checkErr != nil {
					t.Fatalf("CheckView(%s): %v", locale, checkErr)
				}
				viewText := flattenView(view)

				_, toolErr := a.callTool(context.Background(), "feishu_sidebar_link", json.RawMessage(`{}`))
				if toolErr == nil {
					t.Fatalf("callTool(%s) succeeded, want error", locale)
				}
				if hasControlChar(err.Error()) || hasControlChar(statusErr) || hasControlChar(toolErr.Error()) {
					t.Errorf("control char leaked in error surfaces: norm=%q status=%q tool=%q", err.Error(), statusErr, toolErr.Error())
				}
				for _, sec := range view.Sections {
					for _, it := range sec.Items {
						if hasControlChar(it.Text) || hasControlChar(it.Title) {
							t.Errorf("control char leaked in view item: %+v", it)
						}
					}
				}

				for _, secret := range tc.secrets {
					if strings.Contains(err.Error(), secret) {
						t.Errorf("normalizeBase error leaked %q in %q", secret, err.Error())
					}
					if strings.Contains(statusErr, secret) {
						t.Errorf("status(%s) error leaked %q in %q", locale, secret, statusErr)
					}
					if strings.Contains(viewText, secret) {
						t.Errorf("page(%s) leaked %q in %q", locale, secret, viewText)
					}
					if strings.Contains(toolErr.Error(), secret) {
						t.Errorf("tool(%s) error leaked %q in %q", locale, secret, toolErr.Error())
					}
				}
			}
		})
	}
}

func TestNormalizeBaseRejectsMalformedPortsPathsAndNormalizesScheme(t *testing.T) {
	bad := []string{
		"https://persona.example.com:0",
		"https://persona.example.com:99999",
		"https://persona.example.com:",
		"https://[::1]:",
		"https://[::1]:70000",
		"https://persona.example.com\\evil.com",
		"https://persona.example.com/a/../b",
		"https://persona.example.com/a/%2e%2e/b",
		"https://persona.example.com/a/%2f/b",
		"https://persona.example.com/a/%00/b",
		"https://persona.example.com/hello world",
		"https://persona.example.com/\xff",
	}
	for _, raw := range bad {
		if got, err := normalizeBase(raw); err == nil {
			t.Errorf("normalizeBase(%q) = %q, want error", raw, got)
		}
	}

	got, err := normalizeBase("HTTPS://persona.example.com/base/")
	if err != nil {
		t.Fatalf("normalizeBase uppercase scheme failed: %v", err)
	}
	if got != "https://persona.example.com/base" {
		t.Fatalf("normalizeBase uppercase scheme = %q, want https://persona.example.com/base", got)
	}
}

func TestValidPathRejectsEncodedControlCharsAndInvalidUTF8(t *testing.T) {
	for _, p := range []string{
		"/j/abc%00def",
		"/j/abc%0d%0a",
		"/j/abc%7f",
		"/j/\xff",
	} {
		if validPath(p) {
			t.Errorf("validPath(%q) = true, want false", p)
		}
	}
}

func TestStatusReportsErrorForInvalidDefaultPath(t *testing.T) {
	for _, locale := range []string{"zh-Hans", "en-US"} {
		cfg, _ := json.Marshal(Config{HubURL: "https://persona.example.com", Path: "//evil.com"})
		a := newApp()
		if _, err := a.init(context.Background(), &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config: cfg,
				Hub:    wire.HubInfo{Locale: locale},
			},
		}, nil); err != nil {
			t.Fatalf("init(%s): %v", locale, err)
		}
		st := a.status()
		if st["state"] != "error" {
			t.Fatalf("status(%s) with invalid default path = %#v, want state=error", locale, st)
		}
		if errStr, _ := st["error"].(string); errStr == "" {
			t.Fatalf("status(%s) missing error message: %#v", locale, st)
		}
	}
}

func TestInitNilAndWhitespaceJSONParams(t *testing.T) {
	a := newApp()
	if _, err := a.init(context.Background(), nil, nil); err == nil {
		t.Fatal("init(nil) succeeded, want error")
	}

	a = testApp(t, `{"hub_url":"https://persona.example.com","path":"/j/default"}`)
	if _, err := a.connector(context.Background(), "status", json.RawMessage("   ")); err != nil {
		t.Fatalf("connector status with whitespace params failed: %v", err)
	}
	if _, err := a.connector(context.Background(), "status", json.RawMessage(" null ")); err != nil {
		t.Fatalf("connector status with padded null failed: %v", err)
	}
	text, err := a.callTool(context.Background(), "feishu_sidebar_link", json.RawMessage(" null "))
	if err != nil || !strings.Contains(text, "persona.example.com%2Fj%2Fdefault") {
		t.Fatalf("callTool with padded null = (%q, %v)", text, err)
	}
	text, err = a.callTool(context.Background(), "feishu_sidebar_link", json.RawMessage("   "))
	if err != nil || !strings.Contains(text, "persona.example.com%2Fj%2Fdefault") {
		t.Fatalf("callTool with whitespace args = (%q, %v)", text, err)
	}
}

func TestRapidBadBaseErrorNeverLeaksCredentialsOrControlChars(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https", "ftp", ""}).Draw(rt, "scheme")
		user := rapid.StringMatching(`[A-Za-z][A-Za-z0-9]{6,14}`).Draw(rt, "user")
		pass := rapid.StringMatching(`[A-Za-z0-9@]{8,16}`).Draw(rt, "pass")
		qSecret := rapid.StringMatching(`[A-Za-z0-9]{8,16}`).Draw(rt, "qSecret")
		fSecret := rapid.StringMatching(`[A-Za-z0-9]{8,16}`).Draw(rt, "fSecret")
		withCtrl := rapid.Bool().Draw(rt, "withCtrl")
		withQuery := rapid.Bool().Draw(rt, "withQuery")
		withFrag := rapid.Bool().Draw(rt, "withFrag")

		var raw string
		if scheme != "" {
			raw = scheme + "://" + user + ":" + pass + "@hub.example.com/prefix"
		} else {
			raw = user + ":" + pass + "@hub.example.com/prefix"
		}
		if withQuery {
			raw += "?token=" + qSecret
		}
		if withFrag {
			raw += "#access=" + fSecret
		}
		if withCtrl {
			raw += "\nhttps://" + user + "2:" + pass + "2@evil.example.com"
		}

		_, err := normalizeBase(raw)
		if err == nil {
			rt.Fatalf("normalizeBase(%q) unexpectedly succeeded", raw)
		}
		msg := err.Error()
		if !utf8.ValidString(msg) {
			rt.Fatalf("error message is not valid UTF-8: %q", msg)
		}
		if hasControlChar(msg) {
			rt.Fatalf("error message contains control char: %q", msg)
		}
		for _, secret := range []string{user, pass} {
			if strings.Contains(msg, secret) {
				rt.Fatalf("error message %q leaked secret %q", msg, secret)
			}
		}
		if withQuery && strings.Contains(msg, qSecret) {
			rt.Fatalf("error message %q leaked query secret %q", msg, qSecret)
		}
		if withFrag && strings.Contains(msg, fSecret) {
			rt.Fatalf("error message %q leaked fragment secret %q", msg, fSecret)
		}
	})
}

func TestRapidStatusMatchesBuildLinkValidity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hubURL := rapid.SampledFrom([]string{
			"",
			"https://persona.example.com",
			"HTTPS://persona.example.com/sub/",
			"https://persona.example.com:0",
			"https://persona.example.com:99999",
			"https://user:secret@persona.example.com",
		}).Draw(rt, "hubURL")
		path := rapid.SampledFrom([]string{
			"",
			"/",
			"/j/abc",
			"//evil.com",
			"relative",
			"/j/../secret",
			"/j/abc%00",
		}).Draw(rt, "path")
		locale := rapid.SampledFrom([]string{"zh-Hans", "en-US"}).Draw(rt, "locale")

		cfg, _ := json.Marshal(Config{HubURL: hubURL, Path: path})
		a := newApp()
		if _, err := a.init(context.Background(), &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config: cfg,
				Hub:    wire.HubInfo{Locale: locale},
			},
		}, nil); err != nil {
			rt.Fatalf("init failed: %v", err)
		}

		st := a.status()
		defPath := strings.TrimSpace(path)
		if defPath == "" {
			defPath = "/"
		}
		_, _, buildErr := buildLinkFor(strings.TrimSpace(hubURL), defPath)
		switch {
		case strings.TrimSpace(hubURL) == "":
			if st["state"] != "not_configured" {
				rt.Fatalf("state = %v, want not_configured", st["state"])
			}
		case buildErr != nil:
			if st["state"] != "error" {
				rt.Fatalf("buildLinkFor failed (%v) but status reported %#v", buildErr, st)
			}
		default:
			if st["state"] != "ok" {
				rt.Fatalf("buildLinkFor succeeded but status reported %#v", st)
			}
		}
	})
}
