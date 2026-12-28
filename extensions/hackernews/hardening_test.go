package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestConcurrentInitAndReadsNoRace(t *testing.T) {
	f := newFakeSite(t)
	sample(f)
	a := testApp(t, f, Config{})

	initReq := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config: json.RawMessage(`{"list":"ask","min_score":10}`),
		},
	}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = a.init(context.Background(), initReq, nil)
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = a.render(context.Background(), req("en", 3, nil, "", nil))
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = a.callTool(context.Background(), "hn_stories", json.RawMessage(`{"list":"top"}`))
		}
	}()
	wg.Wait()
}

func TestEmptyTitleAndUnsafeOrOversizedLinkPassCheckView(t *testing.T) {
	f := newFakeSite(t)
	f.set("/topstories.json", "[101,102,103]")
	f.item(map[string]any{
		"id": 101, "type": "story", "by": "alice", "time": testNow - 60,
		"title": "   ", "url": "https://example.com/" + strings.Repeat("a", 2100), "score": 10,
	})
	f.item(map[string]any{
		"id": 102, "type": "story", "by": "bob", "time": testNow - 60,
		"title": "Creds URL", "url": "https://user:pass@example.com/secret", "score": 12,
	})
	f.item(map[string]any{
		"id": 103, "type": "comment", "by": "carol", "time": testNow - 60,
		"title": "", "text": "Direct comment view",
	})
	a := testApp(t, f, Config{})

	listView, err := a.render(context.Background(), req("en", 3, nil, "", nil))
	if err != nil {
		t.Fatalf("list render failed: %v", err)
	}
	checkView(t, listView)

	for _, id := range []int64{101, 102, 103} {
		sv, err := a.render(context.Background(), req("en", 3, pageState{List: "top", Story: id}, "", nil))
		if err != nil {
			t.Fatalf("story %d render failed: %v", id, err)
		}
		checkView(t, sv)
		if strings.TrimSpace(sv.Title) == "" {
			t.Fatalf("story %d produced empty view title", id)
		}
	}
}

func TestDuplicateAndNonPositiveIDsFilteredInStoriesAndThread(t *testing.T) {
	f := newFakeSite(t)
	f.set("/topstories.json", "[1,1,2,0,-5]")
	f.item(map[string]any{"id": 1, "type": "story", "by": "alice", "time": testNow - 60, "title": "One", "score": 10, "kids": []int{11, 11, 0, -1, 13}})
	f.item(map[string]any{"id": 2, "type": "story", "by": "bob", "time": testNow - 60, "title": "Two", "score": 5})
	f.item(map[string]any{"id": 11, "type": "comment", "by": "c1", "time": testNow - 30, "text": "first"})
	f.item(map[string]any{"id": 13, "type": "comment", "by": "c2", "time": testNow - 10, "text": "second"})
	a := testApp(t, f, Config{})

	l, err := a.stories(context.Background(), "top", listMost, false)
	if err != nil {
		t.Fatalf("stories failed: %v", err)
	}
	if len(l.stories) != 2 {
		t.Fatalf("expected 2 deduplicated stories, got %d: %+v", len(l.stories), l.stories)
	}
	if f.hit("/item/0.json") != 0 || f.hit("/item/-5.json") != 0 {
		t.Fatalf("non-positive IDs should not be requested: hit0=%d hitNeg=%d", f.hit("/item/0.json"), f.hit("/item/-5.json"))
	}

	th, err := a.thread(context.Background(), 1, commentsShow, false)
	if err != nil {
		t.Fatalf("thread failed: %v", err)
	}
	if len(th.comments) != 2 {
		t.Fatalf("expected 2 deduplicated comments, got %d: %+v", len(th.comments), th.comments)
	}
}

func TestWhitespaceNullAndBadShapeDoNotPoisonCache(t *testing.T) {
	var itemHits, listHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/item/99.json":
			_, _ = w.Write([]byte("  null\n"))
		case "/item/77.json":
			if itemHits.Add(1) == 1 {
				_, _ = w.Write([]byte(`{"error":"temporary"}`))
			} else {
				_, _ = w.Write([]byte(`{"id":77,"type":"story","by":"ann","title":"Recovered"}`))
			}
		case "/topstories.json":
			if listHits.Add(1) == 1 {
				_, _ = w.Write([]byte(`{"error":"temporary"}`))
			} else {
				_, _ = w.Write([]byte(`[77]`))
			}
		default:
			_, _ = w.Write([]byte("null"))
		}
	}))
	t.Cleanup(srv.Close)

	a := newApp()
	a.logf = t.Logf
	a.site = newSite(srv.URL)

	// Whitespace-padded null must be classified as errNotFound, not errBadAnswer / status error.
	if _, err := a.item(context.Background(), 99, false); !errors.Is(err, errNotFound) {
		t.Fatalf("whitespace null err = %v, want errNotFound", err)
	}
	if st := a.status(); st.State != "ok" {
		t.Fatalf("whitespace null poisoned connector status: %+v", st)
	}

	// Wrong-shape JSON must not be cached and must recover on the next call.
	if _, err := a.item(context.Background(), 77, false); !errors.Is(err, errBadAnswer) {
		t.Fatalf("first bad-shape item err = %v, want errBadAnswer", err)
	}
	it, err := a.item(context.Background(), 77, false)
	if err != nil || it.Title != "Recovered" {
		t.Fatalf("second item call failed due to poisoned cache: it=%+v err=%v", it, err)
	}

	if _, err := a.stories(context.Background(), "top", 5, false); !errors.Is(err, errBadAnswer) {
		t.Fatalf("first bad-shape list err = %v, want errBadAnswer", err)
	}
	l, err := a.stories(context.Background(), "top", 5, false)
	if err != nil || len(l.stories) != 1 || l.stories[0].ID != 77 {
		t.Fatalf("second stories call failed due to poisoned cache: l=%+v err=%v", l, err)
	}
}

type staticErrTransport struct{ err error }

func (tr staticErrTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, tr.err
}

func TestTransportErrorRedactsProxyCredentialsAcrossLogsStatusAndUI(t *testing.T) {
	const proxyPass = "hn_proxy_secret_98765"
	var logged []string
	a := newApp()
	a.logf = func(format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	}
	a.site = newSite("https://hacker-news.firebaseio.com/v0")
	a.site.http.Transport = staticErrTransport{
		err: fmt.Errorf(`proxyconnect tcp: dial tcp: proxy http://proxyuser:%s@proxy.example.com:8080: connection refused`, proxyPass),
	}

	_, toolErr := a.callTool(t.Context(), "hn_stories", json.RawMessage(`{"list":"top"}`))
	if toolErr == nil {
		t.Fatal("expected tool error on proxy failure")
	}
	v, renderErr := a.render(t.Context(), req("en", 3, nil, "", nil))
	if renderErr != nil {
		t.Fatalf("render failed: %v", renderErr)
	}
	st := a.status()

	surfaces := []string{
		toolErr.Error(),
		st.Error,
		joined(v),
		strings.Join(logged, "\n"),
	}
	for _, s := range surfaces {
		for _, leaked := range []string{proxyPass, "proxyuser:"} {
			if strings.Contains(s, leaked) {
				t.Fatalf("leaked proxy credential %q in %q", leaked, s)
			}
		}
	}
}

func TestTransportErrorRedactsProxyPasswordsWithUserinfoPunctuation(t *testing.T) {
	cases := []struct {
		name     string
		user     string
		pass     string
		rawErr   string
		wantHost string
	}{
		{
			name:     "closing_paren_in_password",
			user:     "proxyuser",
			pass:     "sec)ret_1234",
			rawErr:   "proxyconnect tcp: dial tcp: proxy http://proxyuser:sec)ret_1234@proxy.example.com:8080: connection refused",
			wantHost: "proxy.example.com:8080",
		},
		{
			name:     "opening_paren_and_single_quote",
			user:     "proxyuser",
			pass:     "p(a's)s_5678",
			rawErr:   "Get \"https://hacker-news.firebaseio.com/v0/topstories.json\": proxyconnect tcp: http://proxyuser:p(a's)s_5678@proxy.example.com:8080/connect",
			wantHost: "proxy.example.com:8080",
		},
		{
			name:     "brackets_and_ipv6_host",
			user:     "proxyuser",
			pass:     "br[a]ck_9012",
			rawErr:   "proxyconnect tcp: http://proxyuser:br[a]ck_9012@[::1]:8080: refused",
			wantHost: "[::1]:8080",
		},
		{
			name:     "adjacent_url_before_proxy_url",
			user:     "proxyuser",
			pass:     "adj)pass_3456",
			rawErr:   "upstream=https://hn.example.com,proxy=http://proxyuser:adj)pass_3456@proxy.example.com:8080",
			wantHost: "proxy.example.com:8080",
		},
		{
			name:     "two_adjacent_credentialed_urls",
			user:     "proxyuser",
			pass:     "two)pass_7890",
			rawErr:   "first=https://u1:p1@a.example.com,proxy=http://proxyuser:two)pass_7890@proxy.example.com:8080",
			wantHost: "proxy.example.com:8080",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logged []string
			a := newApp()
			a.logf = func(format string, args ...any) {
				logged = append(logged, fmt.Sprintf(format, args...))
			}
			a.site = newSite("https://hacker-news.firebaseio.com/v0")
			a.site.http.Transport = staticErrTransport{err: errors.New(tc.rawErr)}

			_, toolErr := a.callTool(t.Context(), "hn_stories", json.RawMessage(`{"list":"top"}`))
			if toolErr == nil {
				t.Fatal("expected tool error")
			}
			v, renderErr := a.render(t.Context(), req("en", 3, nil, "", nil))
			if renderErr != nil {
				t.Fatalf("render failed: %v", renderErr)
			}
			st := a.status()

			surfaces := []string{
				toolErr.Error(),
				st.Error,
				joined(v),
				strings.Join(logged, "\n"),
			}
			for _, s := range surfaces {
				for _, leaked := range []string{tc.pass, tc.user + ":"} {
					if strings.Contains(s, leaked) {
						t.Fatalf("leaked proxy credential %q in %q", leaked, s)
					}
				}
			}
			if !strings.Contains(toolErr.Error(), "[redacted]@"+tc.wantHost) {
				t.Fatalf("expected redacted host %q in %q", tc.wantHost, toolErr.Error())
			}
		})
	}
}

func TestScrubTransportTextProxyPunctuation_RapidProperty(t *testing.T) {
	// RFC 3986 userinfo sub-delims plus colon and brackets that may appear in proxy passwords.
	punct := []rune{'\'', '(', ')', '!', '$', '&', '*', '+', ',', ';', '=', ':', '[', ']', '@'}
	rapid.Check(t, func(rt *rapid.T) {
		user := rapid.StringMatching(`[a-z]{4,10}`).Draw(rt, "user")
		prefix := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "prefix")
		mid := punct[rapid.IntRange(0, len(punct)-1).Draw(rt, "punct1")]
		mid2 := punct[rapid.IntRange(0, len(punct)-1).Draw(rt, "punct2")]
		suffix := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "suffix")
		pass := prefix + string(mid) + string(mid2) + suffix

		scheme := rapid.SampledFrom([]string{"http", "https", "socks5"}).Draw(rt, "scheme")
		host := rapid.SampledFrom([]string{"proxy.example.com:8080", "127.0.0.1:3128", "[::1]:8080"}).Draw(rt, "host")
		wrap := rapid.IntRange(0, 3).Draw(rt, "wrap")

		rawURL := fmt.Sprintf("%s://%s:%s@%s", scheme, user, pass, host)
		var rawErr string
		switch wrap {
		case 0:
			rawErr = "proxyconnect tcp: dial tcp: proxy " + rawURL + ": connection refused"
		case 1:
			rawErr = `Get "https://hacker-news.firebaseio.com/v0/topstories.json": proxy "` + rawURL + `/tunnel": eof`
		case 2:
			rawErr = "failed via (" + rawURL + "): timeout"
		default:
			rawErr = "origin=https://hacker-news.firebaseio.com,proxy=" + rawURL + "?x=1"
		}

		got := requestError(errors.New(rawErr)).Error()
		for _, secret := range []string{pass, prefix, suffix, user + ":"} {
			if strings.Contains(got, secret) {
				rt.Fatalf("leaked secret fragment %q from raw=%q in scrubbed=%q", secret, rawErr, got)
			}
		}
		if !strings.Contains(got, scheme+"://[redacted]@"+host) {
			rt.Fatalf("missing redacted proxy URL for host=%q in scrubbed=%q (raw=%q)", host, got, rawErr)
		}
	})
}
