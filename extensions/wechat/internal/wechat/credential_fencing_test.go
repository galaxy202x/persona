package wechat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona-extensions/extensions/wechat/internal/wechat/ilink"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Credential reloads that keep the same token but change the origin must still clear the old client and typing
// ticket, because the client belongs to the previous origin.
func TestSameTokenBaseChangeClearsClientAndTyping(t *testing.T) {
	f := newFakeILink(t)
	sec := &memSecrets{}
	bot := New(Options{
		Lang: langEn,
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: f}})
		},
	}, sec)
	credsA := ilink.Credentials{Token: "tok", BotID: "bot@im.bot", UserID: owner, BaseURL: ilink.AuthOrigin}
	credsB := ilink.Credentials{Token: "tok", BotID: "bot@im.bot", UserID: owner, BaseURL: "https://ilinkai.wechat.com/"}
	c, err := bot.opt.NewClient(credsA.BaseURL, credsA.Token)
	if err != nil {
		t.Fatal(err)
	}
	bot.mu.Lock()
	bot.loaded = true
	bot.client = c
	bot.st.Creds = &credsA
	bot.typing = &typing{ticket: "old-ticket", at: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	bot.mu.Unlock()

	bot.bound(context.Background(), credsB)
	bot.mu.Lock()
	client, tp, creds := bot.client, bot.typing, *bot.st.Creds
	bot.mu.Unlock()
	if client != nil {
		t.Fatal("same-token base change kept the previous client")
	}
	if tp != nil {
		t.Fatal("same-token base change kept the previous typing ticket")
	}
	if creds != credsB {
		t.Fatalf("bound credentials = %+v, want %+v", creds, credsB)
	}
}

// A stale serve for superseded credentials that share the same token must not poll the old origin, install its
// client, change the cursor, or unbind the newer binding.
func TestStaleServeSameTokenDoesNotUseOldBaseOrUnbindNewBinding(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_ = drainReqBody(req)
		mu.Lock()
		requests = append(requests, req.URL.Host+req.URL.Path)
		mu.Unlock()
		body := `{"ret":0}`
		if req.URL.Path == "/ilink/bot/getupdates" {
			body = `{"errcode":-14}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})
	sec := &memSecrets{}
	bot := New(Options{
		Lang: langEn,
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
		},
	}, sec)
	credsA := ilink.Credentials{Token: "tok", BotID: "bot@im.bot", UserID: owner, BaseURL: ilink.AuthOrigin}
	credsB := ilink.Credentials{Token: "tok", BotID: "bot@im.bot", UserID: owner, BaseURL: "https://ilinkai.wechat.com/"}
	bot.mu.Lock()
	bot.loaded = true
	bot.st.Creds = &credsA
	bot.mu.Unlock()

	bot.bound(context.Background(), credsB)
	bot.serve(context.Background(), credsA)

	mu.Lock()
	gotRequests := append([]string(nil), requests...)
	mu.Unlock()
	if len(gotRequests) != 0 {
		t.Fatalf("stale serve made requests %v after same-token base change", gotRequests)
	}
	if got := sec.state(t).Creds; got == nil || *got != credsB {
		t.Fatalf("stale serve changed persisted credentials: %+v", got)
	}
	bot.mu.Lock()
	client, cursor, creds := bot.client, bot.st.Cursor, *bot.st.Creds
	bot.mu.Unlock()
	if client != nil || cursor != "" || creds != credsB {
		t.Fatalf("stale serve state: client=%v cursor=%q creds=%+v", client != nil, cursor, creds)
	}
	if st := bot.Status(context.Background()); st.State != wire.ConnectorStateOk {
		t.Fatalf("stale serve clobbered status: %+v", st)
	}
}

// A stale serve whose NewClient fails for superseded credentials sharing the same token must not unbind the newer
// binding.
func TestStaleServeBadAddressSameTokenDoesNotUnbindNewBinding(t *testing.T) {
	sec := &memSecrets{}
	bot := New(Options{
		Lang: langEn,
		NewClient: func(base, token string) (*ilink.Client, error) {
			if base == "https://bad.example/" {
				return nil, errors.New("invalid base address")
			}
			return ilink.New(ilink.Options{BaseURL: base, Token: token})
		},
	}, sec)
	credsA := ilink.Credentials{Token: "tok", BotID: "bot@im.bot", UserID: owner, BaseURL: "https://bad.example/"}
	credsB := ilink.Credentials{Token: "tok", BotID: "bot@im.bot", UserID: owner, BaseURL: "https://ilinkai.wechat.com/"}
	bot.mu.Lock()
	bot.loaded = true
	bot.st.Creds = &credsA
	bot.mu.Unlock()

	bot.bound(context.Background(), credsB)
	bot.serve(context.Background(), credsA)

	if got := sec.state(t).Creds; got == nil || *got != credsB {
		t.Fatalf("stale bad-address serve unbound the newer same-token binding: %+v", got)
	}
	if st := bot.Status(context.Background()); st.State != wire.ConnectorStateOk {
		t.Fatalf("stale bad-address serve clobbered status: %+v", st)
	}
}

// An unreadable stored binding must leave the actionable bad-address error visible instead of replacing it with
// the generic not-bound status on the next polling loop iteration.
func TestBadAddressUnbindKeepsActionableStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		creds := ilink.Credentials{Token: "tok", BotID: "bot@im.bot", UserID: owner, BaseURL: "https://bad.example/"}
		data, err := json.Marshal(state{Creds: &creds})
		if err != nil {
			t.Fatal(err)
		}
		sec := &memSecrets{data: data}
		bot := New(Options{
			Lang: langEn,
			NewClient: func(base, token string) (*ilink.Client, error) {
				return nil, errors.New("invalid base address")
			},
		}, sec)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go bot.Run(ctx)
		synctest.Wait()

		st := bot.Status(ctx)
		wantErr := tr(langEn, "wechat.bad_address", "error", "invalid base address")
		if st.State != wire.ConnectorStateNotSignedIn || st.Error != wantErr {
			t.Fatalf("status after bad-address unbind = %+v, want state %q error %q", st, wire.ConnectorStateNotSignedIn, wantErr)
		}
		if got := sec.state(t).Creds; got != nil {
			t.Fatalf("bad-address binding kept credentials: %+v", got)
		}
	})
}
