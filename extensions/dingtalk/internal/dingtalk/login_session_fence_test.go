package dingtalk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/dingtalk/internal/dingtalk/api"
	"github.com/nwverse/persona/sdk/go/wire"
)

// A login step that finishes its credential check after Logout must not save credentials or pair again.
func TestLogoutDuringCredentialCheckDoesNotResurrectBinding(t *testing.T) {
	tokenEntered := make(chan struct{})
	releaseToken := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.0/oauth2/accessToken" {
			http.NotFound(w, r)
			return
		}
		close(tokenEntered)
		<-releaseToken
		_, _ = w.Write([]byte(`{"accessToken":"tok","expireIn":7200}`))
	}))
	defer srv.Close()

	store := &memSecrets{}
	b := New(Options{
		Hub: &memHub{},
		NewClient: func(id, secret string) (*api.Client, error) {
			return api.New(api.Options{ClientID: id, ClientSecret: secret, BaseURL: srv.URL, HTTP: srv.Client()})
		},
		Code: func() string { return code },
	}, store)

	loginDone := make(chan error, 1)
	go func() {
		_, err := b.LoginStep(context.Background(), stepCreds, map[string]string{
			"client_id":     "app-login",
			"client_secret": "secret-login",
		})
		loginDone <- err
	}()

	<-tokenEntered
	if err := b.Logout(context.Background()); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	close(releaseToken)
	if err := <-loginDone; err != nil {
		t.Fatalf("LoginStep: %v", err)
	}

	store.mu.Lock()
	saved := len(store.data)
	store.mu.Unlock()
	if saved != 0 {
		t.Fatalf("credentials were saved after Logout: %d bytes", saved)
	}
	if st := b.Status(context.Background()); st.State != wire.ConnectorStateNotSignedIn || st.Account != "" {
		t.Fatalf("binding resurrected after Logout: %+v", st)
	}
}

// A newer binding committed while an older credential check is still in flight must not be overwritten when that
// older check returns.
func TestNewerLoginDuringCredentialCheckWinsOverStaleLogin(t *testing.T) {
	tokenEntered := make(chan struct{})
	releaseToken := make(chan struct{})
	var mu sync.Mutex
	blockFirst := true
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.0/oauth2/accessToken" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		block := blockFirst
		blockFirst = false
		mu.Unlock()
		if block {
			close(tokenEntered)
			<-releaseToken
		}
		_, _ = w.Write([]byte(`{"accessToken":"tok","expireIn":7200}`))
	}))
	defer srv.Close()

	store := &memSecrets{}
	b := New(Options{
		Hub: &memHub{},
		NewClient: func(id, secret string) (*api.Client, error) {
			return api.New(api.Options{ClientID: id, ClientSecret: secret, BaseURL: srv.URL, HTTP: srv.Client()})
		},
		Code: func() string { return code },
	}, store)

	oldDone := make(chan wire.ConnectorPrompt, 1)
	oldErr := make(chan error, 1)
	go func() {
		p, err := b.LoginStep(context.Background(), stepCreds, map[string]string{
			"client_id":     "app-old",
			"client_secret": "secret-old",
		})
		oldDone <- p
		oldErr <- err
	}()

	<-tokenEntered
	if p, err := b.LoginStep(context.Background(), stepCreds, map[string]string{
		"client_id":     "app-new",
		"client_secret": "secret-new",
	}); err != nil || p.UserCode != code {
		t.Fatalf("newer login: %+v, %v", p, err)
	}
	close(releaseToken)
	p := <-oldDone
	if err := <-oldErr; err != nil {
		t.Fatalf("older login: %v", err)
	}
	if p.Step != stepCreds || p.Error != msg("login.changed") {
		t.Fatalf("older login prompt = %+v, want changed-credentials error", p)
	}

	b.mu.Lock()
	clientID, secret := b.st.ClientID, b.st.ClientSecret
	b.mu.Unlock()
	if clientID != "app-new" || secret != "secret-new" {
		t.Fatalf("stale login overwrote binding: %q/%q", clientID, secret)
	}
	store.mu.Lock()
	raw := append([]byte(nil), store.data...)
	store.mu.Unlock()
	var saved state
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("saved state: %v", err)
	}
	if saved.ClientID != "app-new" || saved.ClientSecret != "secret-new" {
		t.Fatalf("stale login overwrote stored binding: %q/%q", saved.ClientID, saved.ClientSecret)
	}
}
