package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestOpenLoginStartUsesRuntimeSnapshotDataDir(t *testing.T) {
	oldTransport := http.DefaultTransport
	http.DefaultTransport = redirectRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/oauth/authorize/qrcode" {
			return nil, fmt.Errorf("unexpected open platform path %s", req.URL.Path)
		}
		body := `{"sid":"sid-snapshot","qrCodeUrl":"https://example.invalid/qr"}`
		return &http.Response{
			StatusCode:    http.StatusOK,
			Status:        "200 OK",
			Header:        make(http.Header),
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
			Request:       req,
		}, nil
	})
	defer func() { http.DefaultTransport = oldTransport }()

	dirs := []string{t.TempDir(), t.TempDir()}
	a := newApp()
	if _, err := a.init(context.Background(), initParamsWithAppID(dirs[0]), nil); err != nil {
		t.Fatal(err)
	}
	checkStart := func(out any) {
		m, ok := out.(map[string]any)
		if !ok {
			t.Errorf("openLoginStart returned %T", out)
			return
		}
		if m["status"] != loginWaiting {
			t.Errorf("openLoginStart status=%v message=%v want waiting", m["status"], m["message"])
			return
		}
		p, _ := m["qr_image_path"].(string)
		if p == "" {
			t.Errorf("openLoginStart missing qr_image_path: %v", m)
			return
		}
		inside := false
		for _, d := range dirs {
			clean := filepath.Clean(d) + string(filepath.Separator)
			if strings.HasPrefix(p, clean) {
				inside = true
				break
			}
		}
		if !inside {
			t.Errorf("qr_image_path=%q outside configured data dirs %v", p, dirs)
			return
		}
		if _, err := os.Stat(p); err != nil {
			t.Errorf("qr_image_path=%q not written: %v", p, err)
		}
	}
	initial, err := a.openLoginStart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	checkStart(initial)

	start := make(chan struct{})
	firstStart := make(chan struct{})
	var firstStartOnce sync.Once
	var wg sync.WaitGroup
	var completed atomic.Int32
	var initCompleted atomic.Int32
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 100; i++ {
			out, err := a.openLoginStart(context.Background())
			if i == 0 {
				firstStartOnce.Do(func() { close(firstStart) })
			}
			if err != nil {
				t.Errorf("openLoginStart: %v", err)
				return
			}
			m, _ := out.(map[string]any)
			if m != nil && m["status"] == loginWaiting {
				checkStart(out)
				completed.Add(1)
			}
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		<-firstStart
		for i := 0; i < 100; i++ {
			if _, err := a.init(context.Background(), initParamsWithAppID(dirs[i%2]), nil); err != nil {
				t.Errorf("init: %v", err)
				return
			}
			initCompleted.Add(1)
		}
	}()
	close(start)
	wg.Wait()
	if completed.Load() == 0 {
		t.Fatal("no concurrent openLoginStart completed in the current generation")
	}
	if initCompleted.Load() != 100 {
		t.Fatalf("concurrent init completed=%d want 100", initCompleted.Load())
	}
}

func TestOpenLoginStartInterleavesWithInitAtSnapshotBoundary(t *testing.T) {
	fixedNow := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name            string
		initBeforeWrite bool
	}{
		{name: "current_start_writes_captured_dir"},
		{name: "init_before_write_fences_and_removes_qr", initBeforeWrite: true},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/oauth/authorize/qrcode" {
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"sid":       "sid-interleave",
					"qrCodeUrl": "https://example.invalid/qr",
				})
			}))
			defer srv.Close()

			oldDir, newDir := t.TempDir(), t.TempDir()
			a := newApp()
			if _, err := a.init(context.Background(), initParamsWithAppID(oldDir), nil); err != nil {
				t.Fatal(err)
			}
			rt := a.snapshot()
			rt.open.base = srv.URL

			entered := make(chan struct{})
			release := make(chan struct{})
			var enteredOnce, releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			rt.open.now = func() time.Time {
				enteredOnce.Do(func() { close(entered) })
				<-release
				return fixedNow
			}

			type startResult struct {
				out any
				err error
			}
			resultCh := make(chan startResult, 1)
			go func() {
				out, err := a.openLoginStart(context.Background())
				resultCh <- startResult{out: out, err: err}
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("openLoginStart did not reach the QR write boundary")
			}
			awaitResult := func() startResult {
				t.Helper()
				select {
				case res := <-resultCh:
					return res
				case <-time.After(5 * time.Second):
					t.Fatal("openLoginStart did not finish")
					return startResult{}
				}
			}

			if !tc.initBeforeWrite {
				// Hold init before its generation advance, so start remains
				// current and writes into the data directory captured by its
				// snapshot.
				a.gate.initMu.Lock()
				var unlockOnce sync.Once
				unlockInit := func() { unlockOnce.Do(a.gate.initMu.Unlock) }
				t.Cleanup(unlockInit)
				initStarted := make(chan struct{})
				initDone := make(chan error, 1)
				go func() {
					close(initStarted)
					_, err := a.init(context.Background(), initParamsWithAppID(newDir), nil)
					initDone <- err
				}()
				<-initStarted
				waitUntil(t, 5*time.Second, "concurrent init waiting on initMu", func() bool {
					return countBlockedGoroutines("(*app).init") > 0
				})
				unblock()

				res := awaitResult()
				if res.err != nil {
					t.Fatal(res.err)
				}
				m, ok := res.out.(map[string]any)
				if !ok {
					t.Fatalf("openLoginStart returned %T", res.out)
				}
				if m["status"] != loginWaiting {
					t.Fatalf("openLoginStart status=%v message=%v want waiting", m["status"], m["message"])
				}
				qrPath, _ := m["qr_image_path"].(string)
				if !pathInsideDataDir(qrPath, oldDir) {
					t.Fatalf("qr_image_path=%q outside captured data dir %q", qrPath, oldDir)
				}
				if pathInsideDataDir(qrPath, newDir) {
					t.Fatalf("qr_image_path=%q escaped into new data dir %q", qrPath, newDir)
				}
				if _, err := os.Stat(qrPath); err != nil {
					t.Fatalf("qr_image_path=%q was not written: %v", qrPath, err)
				}

				unlockInit()
				if err := <-initDone; err != nil {
					t.Fatal(err)
				}
				if got := a.snapshot().dataDir; got != newDir {
					t.Fatalf("init switched dataDir=%q want %q", got, newDir)
				}
				if files := filesUnder(t, newDir); len(files) != 0 {
					t.Fatalf("current start wrote into new data dir: %v", files)
				}
				if _, err := os.Stat(qrPath); err != nil {
					t.Fatalf("current start QR disappeared after init switch: %v", err)
				}
				return
			}

			// Switch the data directory while start is paused after the
			// snapshot and before writing the QR image.
			if _, err := a.init(context.Background(), initParamsWithAppID(newDir), nil); err != nil {
				t.Fatal(err)
			}
			if got := a.snapshot().dataDir; got != newDir {
				t.Fatalf("init switched dataDir=%q want %q", got, newDir)
			}
			// Hold the generation commit lock so the stale start writes its
			// QR image and blocks before publish, letting the test observe the
			// written file before the fence rejects it and cleanup removes it.
			a.gate.genMu.Lock()
			var unlockGenOnce sync.Once
			unlockGen := func() { unlockGenOnce.Do(a.gate.genMu.Unlock) }
			t.Cleanup(unlockGen)
			unblock()

			waitUntil(t, 5*time.Second, "fenced start QR written before publish", func() bool {
				for _, path := range filesUnder(t, oldDir) {
					if strings.HasSuffix(path, ".png") {
						return true
					}
				}
				return false
			})
			written := filesUnder(t, oldDir)
			if len(written) != 1 || !strings.HasSuffix(written[0], ".png") || !pathInsideDataDir(written[0], oldDir) {
				t.Fatalf("fenced start wrote unexpected files before publish: %v", written)
			}
			if files := filesUnder(t, newDir); len(files) != 0 {
				t.Fatalf("fenced start wrote into new data dir before publish: %v", files)
			}
			unlockGen()

			res := awaitResult()
			if res.err != nil {
				t.Fatal(res.err)
			}
			m, ok := res.out.(map[string]any)
			if !ok {
				t.Fatalf("openLoginStart returned %T", res.out)
			}
			if m["status"] != loginFailed {
				t.Fatalf("openLoginStart status=%v message=%v want failed", m["status"], m["message"])
			}
			if _, exists := m["qr_image_path"]; exists {
				t.Fatalf("fenced openLoginStart published qr_image_path: %v", m)
			}
			if files := filesUnder(t, oldDir); len(files) != 0 {
				t.Fatalf("fenced openLoginStart left residual files in old data dir: %v", files)
			}
			if files := filesUnder(t, newDir); len(files) != 0 {
				t.Fatalf("fenced openLoginStart escaped into new data dir: %v", files)
			}
		})
	}
}

func pathInsideDataDir(path, dir string) bool {
	if path == "" || dir == "" {
		return false
	}
	cleanDir := filepath.Clean(dir) + string(filepath.Separator)
	return strings.HasPrefix(filepath.Clean(path), cleanDir)
}

func filesUnder(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !info.IsDir() {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOpenTokenRefreshSingleFlight(t *testing.T) {
	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	if err := store.saveOpen(&openTokenRecord{
		AccessToken: "at-old", RefreshToken: "rt-old",
		ExpireAt: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	entered := make(chan struct{}, 16)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var wg sync.WaitGroup
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/access_token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		hits.Add(1)
		entered <- struct{}{}
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "at-new", "refresh_token": "rt-new", "expires_in": 3600,
		})
	}))
	defer func() {
		unblock()
		srv.Close()
		wg.Wait()
	}()

	c := newOpenClient(openCredentials{AppID: "app"}, store)
	c.base = srv.URL

	const callers = 8
	results := make(chan *openTokenRecord, callers)
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runOpenTokenCaller(c, results, errs)
		}()
	}
	waitUntil(t, 5*time.Second, "single-flight open refresh", func() bool {
		return hits.Load() > 1 || countBlockedGoroutines("runOpenTokenCaller") >= callers-1
	})
	if hits.Load() > 1 {
		unblock()
		wg.Wait()
		t.Fatalf("concurrent open token refresh started: HTTP hits=%d want 1", hits.Load())
	}
	unblock()
	wg.Wait()
	close(results)
	close(errs)

	for err := range errs {
		t.Fatalf("token() error: %v", err)
	}
	got := 0
	for rec := range results {
		got++
		if rec.AccessToken != "at-new" {
			t.Fatalf("token() returned access_token=%q want at-new", rec.AccessToken)
		}
	}
	if got != callers {
		t.Fatalf("token() results=%d want %d", got, callers)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("refresh HTTP hits=%d want 1", n)
	}
	persisted, err := store.loadOpen()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.AccessToken != "at-new" || persisted.RefreshToken != "rt-new" {
		t.Fatalf("persisted token=%+v want at-new/rt-new", persisted)
	}
}

func TestOpenTokenRefreshSerializesWithNewLoginSave(t *testing.T) {
	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	if err := store.saveOpen(&openTokenRecord{
		AccessToken: "at-old", RefreshToken: "rt-old",
		ExpireAt: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/access_token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "at-refreshed", "refresh_token": "rt-refreshed", "expires_in": 3600,
		})
	}))
	defer func() {
		unblock()
		srv.Close()
	}()

	c := newOpenClient(openCredentials{AppID: "app"}, store)
	c.base = srv.URL

	refreshDone := make(chan error, 1)
	go func() {
		_, err := c.token(context.Background())
		refreshDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("open token refresh never entered")
	}

	saveDone := make(chan error, 1)
	go runOpenTokenSave(c, &openTokenRecord{
		AccessToken: "at-login", RefreshToken: "rt-login",
		ExpireAt: time.Now().Add(time.Hour),
	}, saveDone)
	waitUntil(t, 5*time.Second, "login save serialized with refresh", func() bool {
		if countBlockedGoroutines("runOpenTokenSave") >= 1 {
			return true
		}
		select {
		case err := <-saveDone:
			unblock()
			<-refreshDone
			t.Fatalf("login save completed while refresh was in flight (err=%v)", err)
			return false
		default:
			return false
		}
	})
	unblock()
	if err := <-saveDone; err != nil {
		t.Fatalf("saveToken: %v", err)
	}
	if err := <-refreshDone; err != nil {
		t.Fatalf("token: %v", err)
	}
	rec, err := store.loadOpen()
	if err != nil {
		t.Fatal(err)
	}
	if rec.AccessToken != "at-login" || rec.RefreshToken != "rt-login" {
		t.Fatalf("persisted token=%+v want newest login token", rec)
	}
}

func TestOpenLoginPollStaleGenerationDoesNotSaveToken(t *testing.T) {
	exchangeEntered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/qrcode/sid-1/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "LoginSuccess", "authCode": "code-1",
		})
	})
	mux.HandleFunc("/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		select {
		case exchangeEntered <- struct{}{}:
		default:
		}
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

	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	c := newOpenClient(openCredentials{AppID: "app", AppSecret: "secret"}, store)
	c.base = srv.URL
	var epoch atomic.Uint64
	epoch.Store(1)
	sess := newOpenAuthSession(c, dir, time.Now, &epoch, 1)
	sess.mu.Lock()
	sess.status = loginWaiting
	sess.qr = &openQRChallenge{SID: "sid-1", QRCodeURL: "https://example.invalid/qr", CodeVerifier: "verifier-1"}
	sess.mu.Unlock()

	type pollResult struct {
		out map[string]any
		err error
	}
	done := make(chan pollResult, 1)
	go func() {
		out, err := sess.poll(context.Background())
		done <- pollResult{out: out, err: err}
	}()
	select {
	case <-exchangeEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("open token exchange never entered")
	}
	epoch.Store(2)
	unblock()
	var res pollResult
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("open login poll did not return")
	}
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.out["status"] != loginFailed {
		t.Fatalf("stale session status=%v want failed", res.out["status"])
	}
	if _, err := os.Stat(openTokenPath(store.path)); !os.IsNotExist(err) {
		t.Fatalf("stale generation wrote open token file (err=%v)", err)
	}
}

func TestOpenLoginPollStopsAfterTerminalStatus(t *testing.T) {
	var statusCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/qrcode/sid-expired/status" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		statusCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "QRCodeExpired"})
	}))
	defer srv.Close()

	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	c := newOpenClient(openCredentials{AppID: "app"}, store)
	c.base = srv.URL
	sess := newOpenAuthSession(c, dir, time.Now, nil, 0)
	sess.mu.Lock()
	sess.status = loginWaiting
	sess.qr = &openQRChallenge{SID: "sid-expired", QRCodeURL: "https://example.invalid/qr", CodeVerifier: "verifier-1"}
	sess.mu.Unlock()

	out, err := sess.poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if out["status"] != loginExpired {
		t.Fatalf("first poll status=%v want expired", out["status"])
	}
	out, err = sess.poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if out["status"] != loginExpired {
		t.Fatalf("second poll status=%v want expired", out["status"])
	}
	if got := statusCalls.Load(); got != 1 {
		t.Fatalf("status endpoint called %d times after terminal expired; want 1", got)
	}
}

func TestOpenLoginStartUsesPortableDataDirPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/authorize/qrcode" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sid": "sid-portable", "qrCodeUrl": "https://example.invalid/open-qr",
		})
	}))
	defer srv.Close()

	dir := t.TempDir() + string(filepath.Separator)
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	c := newOpenClient(openCredentials{AppID: "app"}, store)
	c.base = srv.URL
	sess := newOpenAuthSession(c, dir, time.Now, nil, 0)
	out, err := sess.start(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if out["status"] != loginWaiting {
		t.Fatalf("start status=%v want waiting", out["status"])
	}
	qrPath, _ := out["qr_image_path"].(string)
	if qrPath == "" {
		t.Fatalf("start returned no qr_image_path: %v", out)
	}
	want := filepath.Join(dir, "qrcode", filepath.Base(qrPath))
	if qrPath != want {
		t.Fatalf("qr_image_path=%q want portable path %q", qrPath, want)
	}
	if strings.Contains(qrPath, "//") {
		t.Fatalf("qr_image_path=%q contains doubled separators", qrPath)
	}
	if _, err := os.Stat(qrPath); err != nil {
		t.Fatalf("qr image missing at %q: %v", qrPath, err)
	}
}
