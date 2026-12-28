package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const credentialGatePropertySeeds = 16

type credentialGateCoverage struct {
	mu     sync.Mutex
	counts map[string]int
}

func newCredentialGateCoverage() *credentialGateCoverage {
	return &credentialGateCoverage{counts: map[string]int{}}
}

func (c *credentialGateCoverage) add(name string) {
	c.mu.Lock()
	c.counts[name]++
	c.mu.Unlock()
}

func (c *credentialGateCoverage) addN(name string, n int) {
	c.mu.Lock()
	c.counts[name] += n
	c.mu.Unlock()
}

func (c *credentialGateCoverage) requireFloors(t *testing.T, floors map[string]int) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, floor := range floors {
		if c.counts[name] < floor {
			t.Fatalf("anti-vacuity coverage %s=%d want >=%d (all=%v)", name, c.counts[name], floor, c.counts)
		}
	}
}

type credentialGateChannel struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newCredentialGateChannel() *credentialGateChannel {
	return &credentialGateChannel{entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *credentialGateChannel) wait() {
	if g == nil {
		return
	}
	g.once.Do(func() { close(g.entered) })
	<-g.release
}

type credentialGateTransport struct {
	mu sync.Mutex
	webAccess,
	webRefresh,
	openLoginAccess,
	openLoginRefresh,
	openRefreshAccess,
	openRefreshRefresh,
	userID,
	defaultDrive,
	resourceDrive string
	userInfoGate *credentialGateChannel
}

func (tr *credentialGateTransport) setGeneration(gen uint64) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.webAccess = fmt.Sprintf("web-refreshed-at-g%d", gen)
	tr.webRefresh = fmt.Sprintf("web-refreshed-rt-g%d", gen)
	tr.openLoginAccess = fmt.Sprintf("open-login-at-g%d", gen)
	tr.openLoginRefresh = fmt.Sprintf("open-login-rt-g%d", gen)
	tr.openRefreshAccess = fmt.Sprintf("open-refreshed-at-g%d", gen)
	tr.openRefreshRefresh = fmt.Sprintf("open-refreshed-rt-g%d", gen)
	tr.userID = fmt.Sprintf("user-g%d", gen)
	tr.defaultDrive = fmt.Sprintf("drive-g%d", gen)
	tr.resourceDrive = fmt.Sprintf("resource-g%d", gen)
}

func (tr *credentialGateTransport) setUserInfo(userID, resourceDrive string, gate *credentialGateChannel) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.userID = userID
	tr.resourceDrive = resourceDrive
	tr.userInfoGate = gate
}

func jsonHTTPResponse(req *http.Request, body string) *http.Response {
	return &http.Response{
		StatusCode:    http.StatusOK,
		Status:        "200 OK",
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

func (tr *credentialGateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	path := req.URL.Path
	switch {
	case path == "/token/refresh":
		tr.mu.Lock()
		body := fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"token_type":"Bearer","user_id":%q,"default_drive_id":%q,"expires_in":7200}`,
			tr.webAccess, tr.webRefresh, tr.userID, tr.defaultDrive)
		tr.mu.Unlock()
		return jsonHTTPResponse(req, body), nil
	case path == "/oauth/authorize/qrcode":
		return jsonHTTPResponse(req, `{"sid":"sid-property","qrCodeUrl":"https://example.invalid/qr"}`), nil
	case strings.HasPrefix(path, "/oauth/qrcode/") && strings.HasSuffix(path, "/status"):
		return jsonHTTPResponse(req, `{"status":"LoginSuccess","authCode":"auth-code-property"}`), nil
	case path == "/oauth/access_token":
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		tr.mu.Lock()
		body := ""
		if strings.Contains(string(raw), `"grant_type":"authorization_code"`) {
			body = fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"token_type":"Bearer","expires_in":7200,"user_id":%q,"default_drive_id":%q}`,
				tr.openLoginAccess, tr.openLoginRefresh, tr.userID, tr.defaultDrive)
		} else {
			body = fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"token_type":"Bearer","expires_in":7200,"user_id":%q,"default_drive_id":%q}`,
				tr.openRefreshAccess, tr.openRefreshRefresh, tr.userID, tr.defaultDrive)
		}
		tr.mu.Unlock()
		return jsonHTTPResponse(req, body), nil
	case path == "/v2/user/get":
		tr.mu.Lock()
		gate := tr.userInfoGate
		body := fmt.Sprintf(`{"user_id":%q,"resource_drive_id":%q}`, tr.userID, tr.resourceDrive)
		tr.mu.Unlock()
		if gate != nil {
			gate.wait()
		}
		return jsonHTTPResponse(req, body), nil
	default:
		return nil, fmt.Errorf("unexpected credential property request %s %s", req.Method, path)
	}
}

type credentialNamedOp struct {
	name string
	fn   func() error
}

func runCredentialOps(t *testing.T, rng *rand.Rand, ops []credentialNamedOp) {
	t.Helper()
	rng.Shuffle(len(ops), func(i, j int) { ops[i], ops[j] = ops[j], ops[i] })
	barrier := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, len(ops))
	for _, op := range ops {
		op := op
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-barrier
			if err := op.fn(); err != nil {
				errs <- fmt.Errorf("%s: %w", op.name, err)
			}
		}()
	}
	close(barrier)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func configureCredentialRuntime(t *testing.T, rt runtime, tr http.RoundTripper) {
	t.Helper()
	httpClient := func() *http.Client {
		return &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	rt.web.http = httpClient()
	rt.open.http = httpClient()
	rt.login.mu.Lock()
	rt.login.client = &fakeOfficialClient{
		status: "CONFIRMED",
		tok: &officialToken{
			AccessToken:  fmt.Sprintf("official-login-at-g%d", rt.gen),
			RefreshToken: fmt.Sprintf("official-login-rt-g%d", rt.gen),
			UserID:       fmt.Sprintf("user-g%d", rt.gen),
			DefaultDrive: fmt.Sprintf("drive-g%d", rt.gen),
		},
	}
	rt.login.mu.Unlock()
}

func propertyInitValid(t *testing.T, a *app, dir string, tr http.RoundTripper, cov *credentialGateCoverage) runtime {
	t.Helper()
	if _, err := a.init(context.Background(), initParams(dir, `{}`), nil); err != nil {
		t.Fatalf("init(%s): %v", dir, err)
	}
	rt := a.snapshot()
	if rt.dataDir != dir || rt.gen == 0 || rt.web == nil || rt.open == nil || rt.login == nil || rt.openLogin == nil {
		t.Fatalf("init(%s) produced incomplete runtime: dataDir=%q gen=%d", dir, rt.dataDir, rt.gen)
	}
	if got := a.gate.current(); got != rt.gen {
		t.Fatalf("init(%s) gate current=%d runtime gen=%d", dir, got, rt.gen)
	}
	configureCredentialRuntime(t, rt, tr)
	cov.add("init_valid")
	return rt
}

func propertyInitInvalid(t *testing.T, a *app, dir string, cov *credentialGateCoverage) runtime {
	t.Helper()
	before := a.snapshot()
	if _, err := a.init(context.Background(), initParams(dir, `{not-json`), nil); err == nil {
		t.Fatal("init accepted malformed config")
	}
	after := a.snapshot()
	if after.gen <= before.gen {
		t.Fatalf("invalid init did not advance generation: before=%d after=%d", before.gen, after.gen)
	}
	if after.dataDir != "" || after.web != nil || after.open != nil || after.login != nil || after.openLogin != nil {
		t.Fatalf("invalid init did not clear runtime: %+v", after)
	}
	if got := a.gate.current(); got != after.gen {
		t.Fatalf("invalid init gate current=%d runtime gen=%d", got, after.gen)
	}
	cov.add("init_invalid")
	return before
}

func propertySnapshotTokenFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, name := range []string{"official-token.json", "open-token.json"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			out[name] = b
			continue
		}
		if !os.IsNotExist(err) {
			t.Fatalf("read %s: %v", name, err)
		}
	}
	return out
}

func propertyAssertTokenFilesUnchanged(t *testing.T, dir string, before map[string][]byte) {
	t.Helper()
	after := propertySnapshotTokenFiles(t, dir)
	if len(after) != len(before) {
		t.Fatalf("token file set changed in %s: before=%d after=%d", dir, len(before), len(after))
	}
	for name, want := range before {
		got, ok := after[name]
		if !ok {
			t.Fatalf("token file %s disappeared from %s", name, dir)
		}
		if string(got) != string(want) {
			t.Fatalf("token file %s changed in %s: before=%s after=%s", name, dir, want, got)
		}
	}
}

func propertyInitialSuccessBatch(t *testing.T, rng *rand.Rand, rt runtime, tr *credentialGateTransport, store *tokenStore, cov *credentialGateCoverage) {
	t.Helper()
	gen := rt.gen
	tr.setGeneration(gen)

	// Expired records force the two refresh clients to exchange tokens and
	// commit under the same generation.
	if err := store.saveWeb(&webTokenRecord{
		AccessToken:  fmt.Sprintf("expired-web-at-g%d", gen),
		RefreshToken: fmt.Sprintf("expired-web-rt-g%d", gen),
		UserID:       fmt.Sprintf("user-g%d", gen),
		DefaultDrive: fmt.Sprintf("drive-g%d", gen),
		ExpireAt:     time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.saveOpen(&openTokenRecord{
		AccessToken:  fmt.Sprintf("expired-open-at-g%d", gen),
		RefreshToken: fmt.Sprintf("expired-open-rt-g%d", gen),
		ExpireAt:     time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	runCredentialOps(t, rng, []credentialNamedOp{
		{"web-refresh", func() error {
			rec, err := rt.web.token(context.Background())
			if err != nil {
				return err
			}
			if want := fmt.Sprintf("web-refreshed-at-g%d", gen); rec.AccessToken != want {
				return fmt.Errorf("access=%q want %q", rec.AccessToken, want)
			}
			return nil
		}},
		{"open-refresh", func() error {
			rec, err := rt.open.token(context.Background())
			if err != nil {
				return err
			}
			if want := fmt.Sprintf("open-refreshed-at-g%d", gen); rec.AccessToken != want {
				return fmt.Errorf("access=%q want %q", rec.AccessToken, want)
			}
			return nil
		}},
	})
	cov.add("web_refresh")
	cov.add("open_refresh")
	cov.addN("successful_commit", 2)

	wrec, err := store.loadWeb()
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("web-refreshed-at-g%d", gen); wrec.AccessToken != want {
		t.Fatalf("persisted web access=%q want %q", wrec.AccessToken, want)
	}
	orec, err := store.loadOpen()
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("open-refreshed-at-g%d", gen); orec.AccessToken != want {
		t.Fatalf("persisted open access=%q want %q", orec.AccessToken, want)
	}

	rt.login.mu.Lock()
	rt.login.status = loginWaiting
	rt.login.qr = &officialQR{T: "t-property", CK: "ck-property"}
	rt.login.mu.Unlock()
	rt.openLogin.mu.Lock()
	rt.openLogin.status = loginWaiting
	rt.openLogin.qr = &openQRChallenge{SID: "sid-property", QRCodeURL: "https://example.invalid/qr", CodeVerifier: "verifier-property"}
	rt.openLogin.mu.Unlock()

	runCredentialOps(t, rng, []credentialNamedOp{
		{"official-login-poll", func() error {
			out, err := rt.login.poll(context.Background())
			if err != nil {
				return err
			}
			if out["status"] != loginSuccess {
				return fmt.Errorf("status=%v message=%v", out["status"], out["message"])
			}
			return nil
		}},
		{"open-login-poll", func() error {
			out, err := rt.openLogin.poll(context.Background())
			if err != nil {
				return err
			}
			if out["status"] != loginSuccess {
				return fmt.Errorf("status=%v message=%v", out["status"], out["message"])
			}
			return nil
		}},
		{"official-save", func() error {
			return rt.login.saveToken(&officialToken{
				AccessToken:  fmt.Sprintf("official-save-at-g%d", gen),
				RefreshToken: fmt.Sprintf("official-save-rt-g%d", gen),
				UserID:       fmt.Sprintf("user-g%d", gen),
				DefaultDrive: fmt.Sprintf("drive-g%d", gen),
			})
		}},
		{"open-client-save", func() error {
			return rt.open.saveToken(&openTokenRecord{
				AccessToken:  fmt.Sprintf("open-save-at-g%d", gen),
				RefreshToken: fmt.Sprintf("open-save-rt-g%d", gen),
				ExpireAt:     time.Now().Add(time.Hour),
				UserID:       fmt.Sprintf("user-g%d", gen),
				DriveID:      fmt.Sprintf("drive-g%d", gen),
			})
		}},
	})
	cov.add("official_login")
	cov.add("open_login")
	cov.addN("save_token", 2)
	cov.addN("successful_commit", 4)

	wrec, err = store.loadWeb()
	if err != nil {
		t.Fatal(err)
	}
	allowedWeb := map[string]bool{
		fmt.Sprintf("official-login-at-g%d", gen): true,
		fmt.Sprintf("official-save-at-g%d", gen):  true,
	}
	if !allowedWeb[wrec.AccessToken] || wrec.UserID != fmt.Sprintf("user-g%d", gen) || wrec.ResourceDrive != "" {
		t.Fatalf("persisted web token is not current generation: %+v", wrec)
	}
	orec, err = store.loadOpen()
	if err != nil {
		t.Fatal(err)
	}
	allowedOpen := map[string]bool{
		fmt.Sprintf("open-login-at-g%d", gen): true,
		fmt.Sprintf("open-save-at-g%d", gen):  true,
	}
	if !allowedOpen[orec.AccessToken] {
		t.Fatalf("persisted open token is not current generation: %+v", orec)
	}

	tr.setUserInfo(fmt.Sprintf("user-g%d", gen), fmt.Sprintf("resource-g%d", gen), nil)
	drive, rec, err := rt.web.resolveWorkDrive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantDrive := fmt.Sprintf("resource-g%d", gen)
	if drive != wantDrive || rec == nil || rec.ResourceDrive != wantDrive {
		t.Fatalf("resolveWorkDrive drive=%q rec=%+v want %q", drive, rec, wantDrive)
	}
	persisted, err := store.loadWeb()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.ResourceDrive != wantDrive {
		t.Fatalf("persisted resource drive=%q want %q", persisted.ResourceDrive, wantDrive)
	}
	cov.add("resolve_work_drive")
	cov.add("successful_commit")
}

func propertyCurrentWrites(t *testing.T, rng *rand.Rand, rt runtime, tr *credentialGateTransport, store *tokenStore, cov *credentialGateCoverage) {
	t.Helper()
	gen := rt.gen
	tr.setGeneration(gen)
	runCredentialOps(t, rng, []credentialNamedOp{
		{"official-save", func() error {
			return rt.login.saveToken(&officialToken{
				AccessToken:  fmt.Sprintf("official-save-at-g%d", gen),
				RefreshToken: fmt.Sprintf("official-save-rt-g%d", gen),
				UserID:       fmt.Sprintf("user-g%d", gen),
				DefaultDrive: fmt.Sprintf("drive-g%d", gen),
			})
		}},
		{"open-save", func() error {
			return rt.openLogin.saveToken(&openTokenRecord{
				AccessToken:  fmt.Sprintf("open-save-at-g%d", gen),
				RefreshToken: fmt.Sprintf("open-save-rt-g%d", gen),
				ExpireAt:     time.Now().Add(time.Hour),
				UserID:       fmt.Sprintf("user-g%d", gen),
				DriveID:      fmt.Sprintf("drive-g%d", gen),
			})
		}},
	})
	cov.addN("save_token", 2)
	cov.addN("successful_commit", 2)

	wrec, err := store.loadWeb()
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("official-save-at-g%d", gen); wrec.AccessToken != want {
		t.Fatalf("persisted web access=%q want %q", wrec.AccessToken, want)
	}
	orec, err := store.loadOpen()
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("open-save-at-g%d", gen); orec.AccessToken != want {
		t.Fatalf("persisted open access=%q want %q", orec.AccessToken, want)
	}

	tr.setUserInfo(fmt.Sprintf("user-g%d", gen), fmt.Sprintf("resource-g%d", gen), nil)
	drive, rec, err := rt.web.resolveWorkDrive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantDrive := fmt.Sprintf("resource-g%d", gen)
	if drive != wantDrive || rec == nil || rec.ResourceDrive != wantDrive {
		t.Fatalf("resolveWorkDrive drive=%q rec=%+v want %q", drive, rec, wantDrive)
	}
	persisted, err := store.loadWeb()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.AccessToken != fmt.Sprintf("official-save-at-g%d", gen) || persisted.ResourceDrive != wantDrive {
		t.Fatalf("persisted resolve record=%+v want access official-save-at-g%d resource %q", persisted, gen, wantDrive)
	}
	cov.add("resolve_work_drive")
	cov.add("successful_commit")
}

func propertyCrossAccountResolve(t *testing.T, rt runtime, tr *credentialGateTransport, store *tokenStore, cov *credentialGateCoverage) {
	t.Helper()
	gen := rt.gen
	if err := store.saveWeb(&webTokenRecord{
		AccessToken:  fmt.Sprintf("account-a-at-g%d", gen),
		RefreshToken: fmt.Sprintf("account-a-rt-g%d", gen),
		UserID:       "user-a",
		DefaultDrive: "drive-a",
		ExpireAt:     time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	gate := newCredentialGateChannel()
	var releaseGateOnce sync.Once
	releaseGate := func() { releaseGateOnce.Do(func() { close(gate.release) }) }
	t.Cleanup(releaseGate)
	tr.setUserInfo("user-a", "drive-a-resource", gate)

	type resolveResult struct {
		drive string
		rec   *webTokenRecord
		err   error
	}
	done := make(chan resolveResult, 1)
	go func() {
		drive, rec, err := rt.web.resolveWorkDrive(context.Background())
		done <- resolveResult{drive: drive, rec: rec, err: err}
	}()
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("resolveWorkDrive did not reach user info lookup")
	}

	if err := rt.login.saveToken(&officialToken{
		AccessToken:  fmt.Sprintf("account-b-at-g%d", gen),
		RefreshToken: fmt.Sprintf("account-b-rt-g%d", gen),
		UserID:       "user-b",
		DefaultDrive: "drive-b",
	}); err != nil {
		t.Fatal(err)
	}
	cov.add("save_token")
	cov.add("successful_commit")

	releaseGate()
	var res resolveResult
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("resolveWorkDrive did not finish after account switch")
	}
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.drive != "drive-b" {
		t.Fatalf("resolveWorkDrive drive=%q want drive-b", res.drive)
	}
	if res.rec == nil || res.rec.UserID != "user-b" {
		t.Fatalf("resolveWorkDrive returned stale account record: %+v", res.rec)
	}
	persisted, err := store.loadWeb()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.AccessToken != fmt.Sprintf("account-b-at-g%d", gen) || persisted.UserID != "user-b" || persisted.ResourceDrive != "" {
		t.Fatalf("old account resource drive leaked into new token: %+v", persisted)
	}
	rawToken, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawToken), "drive-a-resource") {
		t.Fatalf("old account resource drive persisted in token file: %s", rawToken)
	}
	cov.add("cross_account_rejected")

	tr.setUserInfo("user-b", fmt.Sprintf("resource-b-g%d", gen), nil)
	drive, rec, err := rt.web.resolveWorkDrive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantDrive := fmt.Sprintf("resource-b-g%d", gen)
	if drive != wantDrive || rec == nil || rec.ResourceDrive != wantDrive {
		t.Fatalf("resolveWorkDrive drive=%q rec=%+v want %q", drive, rec, wantDrive)
	}
	persisted, err = store.loadWeb()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.AccessToken != fmt.Sprintf("account-b-at-g%d", gen) || persisted.ResourceDrive != wantDrive {
		t.Fatalf("persisted resolve record=%+v want access account-b-at-g%d resource %q", persisted, gen, wantDrive)
	}
	cov.add("resolve_work_drive")
	cov.add("successful_commit")
}

func propertyStaleOps(t *testing.T, rng *rand.Rand, old runtime, tr *credentialGateTransport, cov *credentialGateCoverage) {
	t.Helper()
	gen := old.gen
	old.login.mu.Lock()
	old.login.status = loginWaiting
	old.login.qr = &officialQR{T: "t-stale", CK: "ck-stale"}
	old.login.mu.Unlock()
	old.openLogin.mu.Lock()
	old.openLogin.status = loginWaiting
	old.openLogin.qr = &openQRChallenge{SID: fmt.Sprintf("sid-stale-g%d", gen), QRCodeURL: "https://example.invalid/qr", CodeVerifier: "verifier-stale"}
	old.openLogin.mu.Unlock()
	tr.setGeneration(gen)

	runCredentialOps(t, rng, []credentialNamedOp{
		{"stale-official-login", func() error {
			out, err := old.login.poll(context.Background())
			if err != nil {
				return err
			}
			if out["status"] != loginFailed {
				return fmt.Errorf("status=%v want %s", out["status"], loginFailed)
			}
			return nil
		}},
		{"stale-open-login", func() error {
			out, err := old.openLogin.poll(context.Background())
			if err != nil {
				return err
			}
			if out["status"] != loginFailed {
				return fmt.Errorf("status=%v want %s", out["status"], loginFailed)
			}
			return nil
		}},
		{"stale-web-refresh", func() error {
			_, err := old.web.token(context.Background())
			if !errors.Is(err, errCredentialGeneration) {
				return fmt.Errorf("err=%v want errCredentialGeneration", err)
			}
			return nil
		}},
		{"stale-open-refresh", func() error {
			_, err := old.open.token(context.Background())
			if !errors.Is(err, errCredentialGeneration) {
				return fmt.Errorf("err=%v want errCredentialGeneration", err)
			}
			return nil
		}},
		{"stale-resolve-work-drive", func() error {
			_, _, err := old.web.resolveWorkDrive(context.Background())
			if !errors.Is(err, errCredentialGeneration) {
				return fmt.Errorf("err=%v want errCredentialGeneration", err)
			}
			return nil
		}},
		{"stale-official-save", func() error {
			err := old.login.saveToken(&officialToken{
				AccessToken:  fmt.Sprintf("stale-official-save-at-g%d", gen),
				RefreshToken: fmt.Sprintf("stale-official-save-rt-g%d", gen),
				UserID:       "stale-user",
				DefaultDrive: "stale-drive",
			})
			if !errors.Is(err, errCredentialGeneration) {
				return fmt.Errorf("err=%v want errCredentialGeneration", err)
			}
			return nil
		}},
		{"stale-open-save", func() error {
			err := old.openLogin.saveToken(&openTokenRecord{
				AccessToken:  fmt.Sprintf("stale-open-save-at-g%d", gen),
				RefreshToken: fmt.Sprintf("stale-open-save-rt-g%d", gen),
				ExpireAt:     time.Now().Add(time.Hour),
			})
			if !errors.Is(err, errCredentialGeneration) {
				return fmt.Errorf("err=%v want errCredentialGeneration", err)
			}
			return nil
		}},
		{"stale-open-client-save", func() error {
			err := old.open.saveToken(&openTokenRecord{
				AccessToken:  fmt.Sprintf("stale-open-client-save-at-g%d", gen),
				RefreshToken: fmt.Sprintf("stale-open-client-save-rt-g%d", gen),
				ExpireAt:     time.Now().Add(time.Hour),
			})
			if !errors.Is(err, errCredentialGeneration) {
				return fmt.Errorf("err=%v want errCredentialGeneration", err)
			}
			return nil
		}},
	})
	cov.add("stale_official")
	cov.add("stale_open")
	cov.add("stale_web")
	cov.add("stale_open_refresh")
	cov.add("stale_resolve")
	cov.addN("stale_save", 3)
	cov.addN("stale_rejected", 8)
}

func exerciseCredentialGatePathLock(t *testing.T, rng *rand.Rand, gate *credentialGate, cov *credentialGateCoverage) {
	t.Helper()
	dir := t.TempDir()
	paths := []string{
		filepath.Join(dir, "a", "official-token.json"),
		filepath.Join(dir, "b", "official-token.json"),
		filepath.Join(dir, "c", "official-token.json"),
	}
	active := make([]atomic.Int32, len(paths))
	ops := make([]credentialNamedOp, 0, 12)
	for i := 0; i < 12; i++ {
		pathIndex := rng.Intn(len(paths))
		ops = append(ops, credentialNamedOp{
			name: fmt.Sprintf("path-lock-%d", i),
			fn: func() error {
				unlock := gate.lockToken(paths[pathIndex])
				if n := active[pathIndex].Add(1); n != 1 {
					active[pathIndex].Add(-1)
					unlock()
					return fmt.Errorf("path %s entered %d times concurrently", paths[pathIndex], n)
				}
				goruntime.Gosched()
				active[pathIndex].Add(-1)
				unlock()
				return nil
			},
		})
	}
	runCredentialOps(t, rng, ops)
	cov.addN("path_lock", len(ops))
}

func TestCredentialGateConcurrentInterleavingProperty(t *testing.T) {
	floors := map[string]int{
		"init_valid":             5,
		"init_invalid":           1,
		"official_login":         1,
		"open_login":             1,
		"web_refresh":            1,
		"open_refresh":           1,
		"resolve_work_drive":     5,
		"save_token":             11,
		"stale_rejected":         21,
		"stale_official":         3,
		"stale_open":             3,
		"stale_web":              3,
		"stale_open_refresh":     3,
		"stale_resolve":          3,
		"stale_save":             6,
		"cross_account_rejected": 1,
		"successful_commit":      20,
		"path_lock":              12,
	}

	for seed := 0; seed < credentialGatePropertySeeds; seed++ {
		seed := seed
		t.Run(fmt.Sprintf("seed-%02d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(int64(seed)*7919 + 17))
			dirs := []string{t.TempDir(), t.TempDir(), t.TempDir()}
			rng.Shuffle(len(dirs), func(i, j int) { dirs[i], dirs[j] = dirs[j], dirs[i] })
			dirA, dirB, dirC := dirs[0], dirs[1], dirs[2]
			tr := &credentialGateTransport{}
			cov := newCredentialGateCoverage()
			a := newApp()

			current := propertyInitValid(t, a, dirA, tr, cov)
			store := &tokenStore{path: filepath.Join(dirA, "official-token.json")}
			propertyInitialSuccessBatch(t, rng, current, tr, store, cov)
			exerciseCredentialGatePathLock(t, rng, &a.gate, cov)

			// The account-switch and same-directory generation-fence phases
			// are independent, so their order varies by seed.
			phases := []credentialNamedOp{
				{"cross-account", func() error {
					propertyCrossAccountResolve(t, current, tr, &tokenStore{path: filepath.Join(current.dataDir, "official-token.json")}, cov)
					return nil
				}},
				{"stale-same-dir", func() error {
					old := current
					next := propertyInitValid(t, a, dirA, tr, cov)
					store := &tokenStore{path: filepath.Join(dirA, "official-token.json")}
					if err := next.login.saveToken(&officialToken{
						AccessToken:  fmt.Sprintf("current-marker-at-g%d", next.gen),
						RefreshToken: fmt.Sprintf("current-marker-rt-g%d", next.gen),
						UserID:       fmt.Sprintf("user-g%d", next.gen),
						DefaultDrive: fmt.Sprintf("drive-g%d", next.gen),
					}); err != nil {
						return err
					}
					if err := next.openLogin.saveToken(&openTokenRecord{
						AccessToken:  fmt.Sprintf("open-current-marker-at-g%d", next.gen),
						RefreshToken: fmt.Sprintf("open-current-marker-rt-g%d", next.gen),
						ExpireAt:     time.Now().Add(time.Hour),
						UserID:       fmt.Sprintf("user-g%d", next.gen),
						DriveID:      fmt.Sprintf("drive-g%d", next.gen),
					}); err != nil {
						return err
					}
					cov.addN("save_token", 2)
					cov.addN("successful_commit", 2)
					before := propertySnapshotTokenFiles(t, dirA)
					propertyStaleOps(t, rng, old, tr, cov)
					propertyAssertTokenFilesUnchanged(t, dirA, before)
					wrec, err := store.loadWeb()
					if err != nil {
						return err
					}
					if wrec.AccessToken != fmt.Sprintf("current-marker-at-g%d", next.gen) {
						return fmt.Errorf("persisted web access=%q want current marker g%d", wrec.AccessToken, next.gen)
					}
					orec, err := store.loadOpen()
					if err != nil {
						return err
					}
					if orec.AccessToken != fmt.Sprintf("open-current-marker-at-g%d", next.gen) {
						return fmt.Errorf("persisted open access=%q want current marker g%d", orec.AccessToken, next.gen)
					}
					current = next
					return nil
				}},
			}
			rng.Shuffle(len(phases), func(i, j int) { phases[i], phases[j] = phases[j], phases[i] })
			for _, phase := range phases {
				if err := phase.fn(); err != nil {
					t.Fatalf("%s: %v", phase.name, err)
				}
			}

			// Switching to a new data directory must fence the old runtime's
			// writes and keep each directory's persisted token current.
			old := current
			bytesA := propertySnapshotTokenFiles(t, dirA)

			current = propertyInitValid(t, a, dirB, tr, cov)
			propertyCurrentWrites(t, rng, current, tr, &tokenStore{path: filepath.Join(dirB, "official-token.json")}, cov)
			bytesB := propertySnapshotTokenFiles(t, dirB)

			current = propertyInitValid(t, a, dirC, tr, cov)
			propertyCurrentWrites(t, rng, current, tr, &tokenStore{path: filepath.Join(dirC, "official-token.json")}, cov)
			bytesC := propertySnapshotTokenFiles(t, dirC)

			propertyStaleOps(t, rng, old, tr, cov)
			propertyAssertTokenFilesUnchanged(t, dirA, bytesA)
			propertyAssertTokenFilesUnchanged(t, dirB, bytesB)
			propertyAssertTokenFilesUnchanged(t, dirC, bytesC)

			// Invalid config clears the runtime; the just-superseded runtime
			// must not write anywhere, and a later valid init must recover.
			bytesC = propertySnapshotTokenFiles(t, dirC)
			old = propertyInitInvalid(t, a, dirC, cov)
			propertyStaleOps(t, rng, old, tr, cov)
			propertyAssertTokenFilesUnchanged(t, dirC, bytesC)

			current = propertyInitValid(t, a, dirA, tr, cov)
			propertyCurrentWrites(t, rng, current, tr, &tokenStore{path: filepath.Join(dirA, "official-token.json")}, cov)

			cov.requireFloors(t, floors)
		})
	}
}
