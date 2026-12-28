package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

type loginPollResult struct {
	out map[string]any
	err error
}

func waitUntil(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		goruntime.Gosched()
	}
}

func stackGoroutines() []string {
	buf := make([]byte, 4<<20)
	n := goruntime.Stack(buf, true)
	return strings.Split(string(buf[:n]), "\n\n")
}

func countBlockedGoroutines(marker string) int {
	n := 0
	for _, g := range stackGoroutines() {
		if strings.Contains(g, marker) && strings.Contains(g, "sync.(*Mutex).Lock") {
			n++
		}
	}
	return n
}

func stackContains(marker string) bool {
	for _, g := range stackGoroutines() {
		if strings.Contains(g, marker) {
			return true
		}
	}
	return false
}

func runInitWorker(fn func() error, out chan<- error) {
	out <- fn()
}

func runOpenTokenCaller(c *openClient, results chan<- *openTokenRecord, errs chan<- error) {
	rec, err := c.token(context.Background())
	if err != nil {
		errs <- err
		return
	}
	results <- rec
}

func runOpenTokenSave(c *openClient, rec *openTokenRecord, done chan<- error) {
	done <- c.saveToken(rec)
}

func initParamsWithAppID(dir string) *ext.Init {
	p := initParams(dir, `{}`)
	p.InitializeParams.Secrets = map[string]string{"alipan_app_id": "app"}
	return p
}

func TestInitWaitsForInFlightOfficialTokenSave(t *testing.T) {
	dir1, dir2 := t.TempDir(), t.TempDir()
	a := newApp()
	if _, err := a.init(context.Background(), initParams(dir1, `{}`), nil); err != nil {
		t.Fatal(err)
	}
	gen1 := a.epoch.Load()
	rt := a.snapshot()

	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)

	rt.login.mu.Lock()
	rt.login.client = &fakeOfficialClient{
		status: "CONFIRMED",
		tok:    &officialToken{AccessToken: "old-at", RefreshToken: "old-rt"},
	}
	rt.login.status = loginWaiting
	rt.login.qr = &officialQR{T: "t", CK: "ck"}
	rt.login.now = func() time.Time {
		enteredOnce.Do(func() { close(entered) })
		<-release
		return time.Now()
	}
	rt.login.mu.Unlock()

	pollDone := make(chan error, 1)
	go func() {
		_, err := rt.login.poll(context.Background())
		pollDone <- err
	}()
	waitUntil(t, 5*time.Second, "official token save blocked in now hook", func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})

	initDone := make(chan error, 1)
	go runInitWorker(func() error {
		_, err := a.init(context.Background(), initParams(dir2, `{}`), nil)
		return err
	}, initDone)

	waitUntil(t, 5*time.Second, "init serialized behind credential commit", func() bool {
		if a.epoch.Load() != gen1 {
			return true
		}
		return stackContains("(*credentialGate).next")
	})
	if got := a.epoch.Load(); got != gen1 {
		unblock()
		<-initDone
		<-pollDone
		t.Fatalf("init advanced generation %d -> %d while an old token write was in flight", gen1, got)
	}

	unblock()
	if err := <-initDone; err != nil {
		t.Fatal(err)
	}
	if err := <-pollDone; err != nil {
		t.Fatal(err)
	}
	if got := a.snapshot().dataDir; got != dir2 {
		t.Fatalf("installed dataDir=%q want %q", got, dir2)
	}
	if _, err := os.Stat(filepath.Join(dir2, "official-token.json")); !os.IsNotExist(err) {
		t.Fatalf("new data dir received old generation token (err=%v)", err)
	}
}

func TestOpenSessionTokenSaveSerializesWithInit(t *testing.T) {
	dir1, dir2 := t.TempDir(), t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/qrcode/sid-atomic/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "LoginSuccess", "authCode": "code-atomic",
		})
	})
	mux.HandleFunc("/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		enteredOnce.Do(func() { close(entered) })
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "stale-at", "refresh_token": "stale-rt", "expires_in": 3600,
		})
	})
	srv := httptest.NewServer(mux)
	defer func() {
		unblock()
		srv.Close()
	}()

	a := newApp()
	if _, err := a.init(context.Background(), initParams(dir1, `{}`), nil); err != nil {
		t.Fatal(err)
	}
	rt := a.snapshot()
	rt.open.base = srv.URL
	sess := rt.openLogin
	sess.mu.Lock()
	sess.status = loginWaiting
	sess.qr = &openQRChallenge{SID: "sid-atomic", QRCodeURL: "https://example.invalid/qr", CodeVerifier: "verifier-atomic"}
	sess.mu.Unlock()

	pollDone := make(chan loginPollResult, 1)
	go func() {
		out, err := sess.poll(context.Background())
		pollDone <- loginPollResult{out: out, err: err}
	}()
	waitUntil(t, 5*time.Second, "open token exchange entered", func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})

	initDone := make(chan error, 1)
	go runInitWorker(func() error {
		_, err := a.init(context.Background(), initParams(dir2, `{}`), nil)
		return err
	}, initDone)
	select {
	case err := <-initDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("init did not complete while old session was in flight")
	}

	unblock()
	res := <-pollDone
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.out["status"] != loginFailed {
		t.Fatalf("stale session status=%v want failed", res.out["status"])
	}
	if _, err := os.Stat(openTokenPath(filepath.Join(dir1, "official-token.json"))); !os.IsNotExist(err) {
		t.Fatalf("stale generation wrote open token after init (err=%v)", err)
	}
}

func TestConcurrentInitSerializesGenerationAdvance(t *testing.T) {
	a := newApp()
	if _, err := a.init(context.Background(), initParams(t.TempDir(), `{}`), nil); err != nil {
		t.Fatal(err)
	}
	gen1 := a.epoch.Load()
	dirs := []string{t.TempDir(), t.TempDir()}

	a.mu.Lock()
	unlocked := false
	unlockApp := func() {
		if !unlocked {
			a.mu.Unlock()
			unlocked = true
		}
	}
	defer unlockApp()

	done := make(chan error, 2)
	for _, dir := range dirs {
		dir := dir
		go runInitWorker(func() error {
			_, err := a.init(context.Background(), initParams(dir, `{}`), nil)
			return err
		}, done)
	}
	waitUntil(t, 5*time.Second, "both init workers blocked", func() bool {
		return countBlockedGoroutines("runInitWorker") >= 2
	})
	during := a.epoch.Load()
	unlockApp()
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if during != gen1+1 {
		t.Fatalf("two inits advanced generation to %d before either installed; want %d", during, gen1+1)
	}
	if got := a.epoch.Load(); got != gen1+2 {
		t.Fatalf("final generation=%d want %d", got, gen1+2)
	}
	if snap := a.snapshot(); snap.gen != gen1+2 {
		t.Fatalf("installed generation=%d want %d", snap.gen, gen1+2)
	}
}

func TestStaleWebRefreshDoesNotOverwriteNewLoginToken(t *testing.T) {
	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	if err := store.saveWeb(&webTokenRecord{
		AccessToken: "old-at", RefreshToken: "old-rt",
		ExpireAt: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token/refresh" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		enteredOnce.Do(func() { close(entered) })
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "old-refreshed", "refresh_token": "old-rt-2", "expires_in": 3600,
		})
	}))
	defer func() {
		unblock()
		srv.Close()
	}()

	a := newApp()
	if _, err := a.init(context.Background(), initParams(dir, `{}`), nil); err != nil {
		t.Fatal(err)
	}
	rt1 := a.snapshot()
	rt1.web.refreshURL = srv.URL + "/token/refresh"
	oldDone := make(chan error, 1)
	go func() {
		_, err := rt1.web.token(context.Background())
		oldDone <- err
	}()
	waitUntil(t, 5*time.Second, "old web refresh entered", func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})

	if _, err := a.init(context.Background(), initParams(dir, `{}`), nil); err != nil {
		t.Fatal(err)
	}
	rt2 := a.snapshot()
	rt2.login.mu.Lock()
	rt2.login.client = &fakeOfficialClient{
		status: "CONFIRMED",
		tok:    &officialToken{AccessToken: "new-at", RefreshToken: "new-rt"},
	}
	rt2.login.status = loginWaiting
	rt2.login.qr = &officialQR{T: "t2", CK: "ck2"}
	rt2.login.mu.Unlock()

	newDone := make(chan loginPollResult, 1)
	go func() {
		out, err := rt2.login.poll(context.Background())
		newDone <- loginPollResult{out: out, err: err}
	}()
	newFinished := false
	var newRes loginPollResult
	waitUntil(t, 5*time.Second, "new login serialized with old refresh", func() bool {
		select {
		case newRes = <-newDone:
			newFinished = true
			return true
		default:
		}
		return countBlockedGoroutines("(*officialLoginSession).saveToken") >= 1
	})

	unblock()
	oldErr := <-oldDone
	if !newFinished {
		newRes = <-newDone
	}
	if newRes.err != nil {
		t.Fatal(newRes.err)
	}
	if newRes.out["status"] != loginSuccess {
		t.Fatalf("new login status=%v want success", newRes.out["status"])
	}
	if !errors.Is(oldErr, errCredentialGeneration) {
		t.Fatalf("stale refresh error=%v want errCredentialGeneration", oldErr)
	}
	rec, err := store.loadWeb()
	if err != nil {
		t.Fatal(err)
	}
	if rec.AccessToken != "new-at" || rec.RefreshToken != "new-rt" {
		t.Fatalf("persisted token=%+v want new login token", rec)
	}
}

func TestStaleOpenRefreshDoesNotOverwriteNewLoginToken(t *testing.T) {
	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	if err := store.saveOpen(&openTokenRecord{
		AccessToken: "old-at", RefreshToken: "old-rt",
		ExpireAt: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	refreshEntered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/qrcode/sid-new/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "LoginSuccess", "authCode": "code-new",
		})
	})
	mux.HandleFunc("/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "authorization_code") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "new-at", "refresh_token": "new-rt", "expires_in": 3600,
			})
			return
		}
		enteredOnce.Do(func() { close(refreshEntered) })
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "old-refreshed", "refresh_token": "old-rt-2", "expires_in": 3600,
		})
	})
	srv := httptest.NewServer(mux)
	defer func() {
		unblock()
		srv.Close()
	}()

	initOpen := func() *ext.Init {
		p := initParams(dir, `{}`)
		p.InitializeParams.Secrets = map[string]string{"alipan_app_id": "app"}
		return p
	}
	a := newApp()
	if _, err := a.init(context.Background(), initOpen(), nil); err != nil {
		t.Fatal(err)
	}
	rt1 := a.snapshot()
	rt1.open.base = srv.URL
	oldDone := make(chan error, 1)
	go func() {
		_, err := rt1.open.token(context.Background())
		oldDone <- err
	}()
	waitUntil(t, 5*time.Second, "old open refresh entered", func() bool {
		select {
		case <-refreshEntered:
			return true
		default:
			return false
		}
	})

	if _, err := a.init(context.Background(), initOpen(), nil); err != nil {
		t.Fatal(err)
	}
	rt2 := a.snapshot()
	rt2.open.base = srv.URL
	sess := rt2.openLogin
	sess.mu.Lock()
	sess.status = loginWaiting
	sess.qr = &openQRChallenge{SID: "sid-new", QRCodeURL: "https://example.invalid/qr", CodeVerifier: "verifier-new"}
	sess.mu.Unlock()

	newDone := make(chan loginPollResult, 1)
	go func() {
		out, err := sess.poll(context.Background())
		newDone <- loginPollResult{out: out, err: err}
	}()
	newFinished := false
	var newRes loginPollResult
	waitUntil(t, 5*time.Second, "new open login serialized with old refresh", func() bool {
		select {
		case newRes = <-newDone:
			newFinished = true
			return true
		default:
		}
		return countBlockedGoroutines("(*openAuthSession).saveToken") >= 1
	})

	unblock()
	oldErr := <-oldDone
	if !newFinished {
		newRes = <-newDone
	}
	if newRes.err != nil {
		t.Fatal(newRes.err)
	}
	if newRes.out["status"] != loginSuccess {
		t.Fatalf("new open login status=%v want success", newRes.out["status"])
	}
	if !errors.Is(oldErr, errCredentialGeneration) {
		t.Fatalf("stale open refresh error=%v want errCredentialGeneration", oldErr)
	}
	rec, err := store.loadOpen()
	if err != nil {
		t.Fatal(err)
	}
	if rec.AccessToken != "new-at" || rec.RefreshToken != "new-rt" {
		t.Fatalf("persisted open token=%+v want new login token", rec)
	}
}

func TestOpenAuthStartStaleGenerationDoesNotPublishOrOverwriteQR(t *testing.T) {
	dir := t.TempDir()
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/authorize/qrcode" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if calls.Add(1) == 1 {
			enteredOnce.Do(func() { close(entered) })
			<-release
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sid": "sid-old", "qrCodeUrl": "https://example.invalid/qr-old",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sid": "sid-new", "qrCodeUrl": "https://example.invalid/qr-new",
		})
	}))
	defer func() {
		unblock()
		srv.Close()
	}()

	initOpen := func() *ext.Init {
		p := initParams(dir, `{}`)
		p.InitializeParams.Secrets = map[string]string{"alipan_app_id": "app"}
		return p
	}
	a := newApp()
	if _, err := a.init(context.Background(), initOpen(), nil); err != nil {
		t.Fatal(err)
	}
	rt1 := a.snapshot()
	rt1.open.base = srv.URL
	rt1.open.now = func() time.Time { return fixed }
	oldDone := make(chan loginPollResult, 1)
	go func() {
		out, err := rt1.openLogin.start(context.Background(), rt1.dataDir)
		oldDone <- loginPollResult{out: out, err: err}
	}()
	waitUntil(t, 5*time.Second, "old open QR request entered", func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})

	if _, err := a.init(context.Background(), initOpen(), nil); err != nil {
		t.Fatal(err)
	}
	rt2 := a.snapshot()
	rt2.open.base = srv.URL
	rt2.open.now = func() time.Time { return fixed }
	out2, err := rt2.openLogin.start(context.Background(), rt2.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if out2["status"] != loginWaiting {
		t.Fatalf("new open start status=%v want waiting", out2["status"])
	}
	qrPath2, _ := out2["qr_image_path"].(string)
	if qrPath2 == "" {
		t.Fatalf("new open start missing qr_image_path: %v", out2)
	}
	before, err := os.ReadFile(qrPath2)
	if err != nil {
		t.Fatal(err)
	}

	unblock()
	oldRes := <-oldDone
	if oldRes.err != nil {
		t.Fatal(oldRes.err)
	}
	if oldRes.out["status"] != loginFailed {
		t.Fatalf("stale open start status=%v want failed", oldRes.out["status"])
	}
	after, err := os.ReadFile(qrPath2)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("stale open start overwrote newer QR image")
	}
}

type blockingGenerateClient struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingGenerateClient) Generate(context.Context) (*officialQR, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return &officialQR{T: "t", CK: "ck", CodeContent: "https://example.invalid/qr"}, nil
}

func (b *blockingGenerateClient) Query(context.Context, string, string) (string, *officialToken, error) {
	return "NEW", nil, nil
}

func TestOfficialAuthStartStaleGenerationDoesNotPublishQR(t *testing.T) {
	dir := t.TempDir()
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	a := newApp()
	if _, err := a.init(context.Background(), initParams(dir, `{}`), nil); err != nil {
		t.Fatal(err)
	}
	rt := a.snapshot()
	client := &blockingGenerateClient{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(client.release) }) }
	t.Cleanup(unblock)
	rt.login.mu.Lock()
	rt.login.client = client
	rt.login.status = loginIdle
	rt.login.now = func() time.Time { return fixed }
	rt.login.mu.Unlock()

	startDone := make(chan loginPollResult, 1)
	go func() {
		out, err := rt.login.start(context.Background())
		startDone <- loginPollResult{out: out, err: err}
	}()
	waitUntil(t, 5*time.Second, "official QR request entered", func() bool {
		select {
		case <-client.entered:
			return true
		default:
			return false
		}
	})

	if _, err := a.init(context.Background(), initParams(dir, `{}`), nil); err != nil {
		t.Fatal(err)
	}
	unblock()
	res := <-startDone
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.out["status"] != loginFailed {
		t.Fatalf("stale official start status=%v want failed", res.out["status"])
	}
	entries, err := os.ReadDir(filepath.Join(dir, "qrcode"))
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".png") {
			t.Fatalf("stale official start wrote QR image %s", e.Name())
		}
	}
}
