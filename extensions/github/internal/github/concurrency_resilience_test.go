package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

type blockingSecrets struct {
	mu      sync.Mutex
	data    []byte
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingSecrets) Load(context.Context) ([]byte, error) {
	b.once.Do(func() {
		close(b.entered)
		<-b.release
	})
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data, nil
}

func (b *blockingSecrets) Save(_ context.Context, d []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = d
	return nil
}

func (b *blockingSecrets) Delete(context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = nil
	return nil
}

func TestDeviceTokenLoadDoesNotResurrectAfterLogoutOrSwitch(t *testing.T) {
	for _, action := range []string{"logout", "switch_machine"} {
		t.Run(action, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/user" {
					if r.Header.Get("Authorization") == "Bearer gho_machine_token" {
						_, _ = w.Write([]byte(`{"login":"bob","id":2}`))
						return
					}
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			t.Cleanup(srv.Close)

			sec := &blockingSecrets{
				data:    []byte(`{"token":"gho_stale_device"}`),
				entered: make(chan struct{}),
				release: make(chan struct{}),
			}
			c := New(Config{}, "", nil)
			c.api, c.web = srv.URL, srv.URL
			c.UseSecrets(sec)

			type res struct {
				tok string
				err error
			}
			done := make(chan res, 1)
			go func() {
				tok, err := c.currentToken(context.Background(), false)
				done <- res{tok: tok, err: err}
			}()

			<-sec.entered
			if action == "logout" {
				// Simulate an account transition / logout bumping authGen while Load is in flight.
				c.resetAuthState()
			} else {
				// Directly switch auth source under c.mu without blocking on sec.Load inside forgetDevice.
				c.mu.Lock()
				c.source, c.machineID, c.machine = SourceMachine, "mac-2", "Mac 2"
				c.fetch = func(context.Context, string) (string, error) { return "gho_machine_token", nil }
				c.token = ""
				c.invalidateAccountLocked()
				c.mu.Unlock()
				c.clearAccountCaches()
			}
			close(sec.release)

			got := <-done
			if !errors.Is(got.err, ErrAccountChanged) {
				t.Fatalf("%s: stale currentToken returned (%q, %v), want ErrAccountChanged", action, got.tok, got.err)
			}
			c.mu.Lock()
			cachedTok := c.token
			c.mu.Unlock()
			if cachedTok == "gho_stale_device" {
				t.Fatalf("%s: stale device token was resurrected into c.token", action)
			}
			if action == "switch_machine" {
				tok, err := c.currentToken(context.Background(), false)
				if err != nil || tok != "gho_machine_token" {
					t.Fatalf("after switch_machine: currentToken = (%q, %v), want gho_machine_token", tok, err)
				}
			}
		})
	}
}

func TestCheckWithoutDataDirClearsCachesAndRateStateOnAccountChange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") == "Bearer "+newToken {
			_, _ = w.Write([]byte(`{"login":"bob","id":2}`))
			return
		}
		_, _ = w.Write([]byte(`{"login":"alice","id":1}`))
	}))
	t.Cleanup(srv.Close)

	m := &machine{tokens: []string{oldToken}}
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", m.fetch)
	c.api = srv.URL
	// Explicitly leave c.dataDir empty.
	ctx := context.Background()
	c.check(ctx)
	if st := c.Status(ctx); st.Account != "alice" || st.State != connector.StateOK {
		t.Fatalf("first check: %+v", st)
	}

	c.lists.mu.Lock()
	c.lists.tabs = map[string]pageList{TabMine: {at: time.Now(), entries: []Entry{{Title: "Alice secret PR"}}}}
	c.lists.mu.Unlock()
	c.etags.mu.Lock()
	c.etags.m = map[string]*etagEntry{"/repos/org/priv/issues/1": {body: []byte(`{}`)}}
	c.etags.logs = map[int64]string{99: "alice-secret-log"}
	c.etags.mu.Unlock()
	c.inbox.mu.Lock()
	c.inbox.things = map[string]*connector.InboxThing{"org/priv#1": {Thread: "org/priv#1", Title: "Alice secret"}}
	c.inbox.mu.Unlock()
	c.mu.Lock()
	c.rateLow, c.rateReset = true, time.Now().Add(time.Hour)
	c.pausedUntil = time.Now().Add(10 * time.Minute)
	c.token = newToken
	c.mu.Unlock()

	beforeEpoch := c.AuthEpoch()
	c.check(ctx)

	st := c.Status(ctx)
	if st.Account != "bob" || st.State != connector.StateOK {
		t.Fatalf("second check status = %+v, want StateOK for bob", st)
	}
	if c.AuthEpoch() == beforeEpoch {
		t.Fatalf("auth epoch did not advance on account change without dataDir")
	}
	if c.ratesLow() || c.pauseLeft() > 0 {
		t.Fatalf("previous account rate state survived account change")
	}
	c.lists.mu.Lock()
	listLen := len(c.lists.tabs)
	c.lists.mu.Unlock()
	c.etags.mu.Lock()
	etagLen, logLen := len(c.etags.m), len(c.etags.logs)
	c.etags.mu.Unlock()
	c.inbox.mu.Lock()
	inboxLen := len(c.inbox.things)
	c.inbox.mu.Unlock()
	if listLen != 0 || etagLen != 0 || logLen != 0 || inboxLen != 0 {
		t.Fatalf("caches survived account change without dataDir: lists=%d etags=%d logs=%d inbox=%d", listLen, etagLen, logLen, inboxLen)
	}
}

func TestCheckRecordsNewAccountAfter401Refresh(t *testing.T) {
	var rejectOld atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer " + oldToken:
			if rejectOld.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("X-OAuth-Scopes", "notifications")
			_, _ = w.Write([]byte(`{"login":"alice","id":1}`))
		case "Bearer " + newToken:
			w.Header().Set("X-OAuth-Scopes", "repo")
			_, _ = w.Write([]byte(`{"login":"bob","id":2}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)

	m := &machine{tokens: []string{oldToken, newToken}}
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", m.fetch)
	c.api = srv.URL
	ctx := context.Background()
	c.check(ctx)
	if st := c.Status(ctx); st.State != connector.StateOK || st.Account != "alice" {
		t.Fatalf("initial check: %+v", st)
	}
	c.lists.mu.Lock()
	c.lists.tabs = map[string]pageList{TabReview: {at: time.Now(), entries: []Entry{{Title: "Alice PR"}}}}
	c.lists.mu.Unlock()

	rejectOld.Store(true)
	c.check(ctx)

	st := c.Status(ctx)
	if st.State != connector.StateOK || st.Account != "bob" {
		t.Fatalf("check after 401 token refresh dropped verified account: %+v", st)
	}
	scopes, known := c.Scopes()
	if !known || !slices.Equal(scopes, []string{"repo"}) {
		t.Fatalf("scopes after 401 refresh = (%v, %v), want ([repo], true)", scopes, known)
	}
	c.lists.mu.Lock()
	listLen := len(c.lists.tabs)
	c.lists.mu.Unlock()
	if listLen != 0 {
		t.Fatalf("previous account lists survived 401 refresh: %d", listLen)
	}
}

func TestPollDeviceRollbackDoesNotWipeNewerDeviceToken(t *testing.T) {
	var codeSeq, tokenSeq atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/device/code":
			n := codeSeq.Add(1)
			if n == 1 {
				_, _ = w.Write([]byte(`{"device_code":"dc1","user_code":"AAAA-1111","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
				return
			}
			_, _ = w.Write([]byte(`{"device_code":"dc2","user_code":"BBBB-2222","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
		case "/login/oauth/access_token":
			if tokenSeq.Add(1) == 1 {
				_, _ = w.Write([]byte(`{"access_token":"gho_old_attempt","token_type":"bearer"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"gho_newer_login","token_type":"bearer"}`))
		case "/user":
			_, _ = w.Write([]byte(`{"login":"alice"}`))
		}
	}))
	t.Cleanup(srv.Close)

	sec := &memSecrets{}
	c := New(Config{}, "", nil)
	c.web, c.api = srv.URL, srv.URL
	c.UseSecrets(sec)
	if _, err := c.LoginStep(context.Background(), "", nil); err != nil {
		t.Fatal(err)
	}

	var triggered atomic.Bool
	secondDone := make(chan struct{})
	oldHook := pollDeviceAfterSave
	pollDeviceAfterSave = func() {
		if !triggered.CompareAndSwap(false, true) {
			return
		}
		// A newer device login supersedes c.pending while the older attempt still holds saving
		// after persisting gho_old_attempt; the newer poll completes after rollback releases saving.
		if _, err := c.LoginStep(context.Background(), "", nil); err != nil {
			t.Errorf("second startDevice: %v", err)
			close(secondDone)
			return
		}
		go func() {
			defer close(secondDone)
			p2, err := c.LoginStep(context.Background(), "device", nil)
			if err != nil || !p2.Done {
				t.Errorf("second pollDevice: (%+v, %v)", p2, err)
			}
		}()
	}
	t.Cleanup(func() { pollDeviceAfterSave = oldHook })

	p, err := c.LoginStep(context.Background(), "device", nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Done {
		t.Fatalf("superseded pollDevice unexpectedly completed: %+v", p)
	}
	<-secondDone
	raw, _ := sec.Load(context.Background())
	var kept deviceLogin
	_ = json.Unmarshal(raw, &kept)
	if kept.Token != "gho_newer_login" {
		t.Fatalf("superseded pollDevice rollback wiped newer token: got %q, want gho_newer_login", kept.Token)
	}
}

func TestListInFlightAccountSwitchDoesNotPoisonOrBlockNewAccount(t *testing.T) {
	aliceStarted := make(chan struct{})
	releaseAlice := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/user":
			if auth == "Bearer "+oldToken {
				_, _ = w.Write([]byte(`{"login":"alice","id":1}`))
				return
			}
			_, _ = w.Write([]byte(`{"login":"bob","id":2}`))
		case "/graphql":
			if auth == "Bearer "+oldToken {
				close(aliceStarted)
				<-releaseAlice
				_, _ = w.Write([]byte(`{"data":{"search":{"nodes":[{"number":1,"title":"Alice Private PR","url":"https://github.com/org/priv/pull/1","updatedAt":"2026-11-27T10:00:00Z","repository":{"nameWithOwner":"org/priv"},"author":{"login":"alice"}}]}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"search":{"nodes":[{"number":2,"title":"Bob Public PR","url":"https://github.com/org/pub/pull/2","updatedAt":"2026-11-27T11:00:00Z","repository":{"nameWithOwner":"org/pub"},"author":{"login":"bob"}}]}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	ctx := context.Background()
	c := New(Config{Auth: AuthConfig{FromMachine: "m1"}}, "Mac 1", func(context.Context, string) (string, error) {
		return oldToken, nil
	})
	c.api = srv.URL
	c.check(ctx)

	aliceErr := make(chan error, 1)
	go func() {
		_, _, err := c.List(ctx, TabReview, true)
		aliceErr <- err
	}()
	<-aliceStarted

	// Switch to Bob while Alice's List request is still in flight.
	c.UseMachine(ctx, "m2", "Mac 2", func(context.Context, string) (string, error) {
		return newToken, nil
	})
	c.check(ctx)

	// Bob must not block on or fail because of Alice's in-flight reading entry.
	bobEntries, _, err := c.List(ctx, TabReview, false)
	if err != nil || len(bobEntries) != 1 || bobEntries[0].Title != "Bob Public PR" {
		close(releaseAlice)
		t.Fatalf("Bob List while Alice in-flight = (%+v, %v), want Bob Public PR", bobEntries, err)
	}

	close(releaseAlice)
	if err := <-aliceErr; !errors.Is(err, ErrAccountChanged) {
		t.Fatalf("stale Alice List error = %v, want ErrAccountChanged", err)
	}

	// Bob's cached list must remain intact and never be overwritten by Alice's stale response.
	cachedBob, _, err := c.List(ctx, TabReview, false)
	if err != nil || len(cachedBob) != 1 || cachedBob[0].Title != "Bob Public PR" {
		t.Fatalf("cached List after Alice finished = (%+v, %v), want Bob Public PR", cachedBob, err)
	}
}

func TestJobLogAccountSwitchDoesNotPoisonNewAccountCache(t *testing.T) {
	aliceStarted := make(chan struct{})
	releaseAlice := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/user":
			if auth == "Bearer "+oldToken {
				_, _ = w.Write([]byte(`{"login":"alice","id":1}`))
				return
			}
			_, _ = w.Write([]byte(`{"login":"bob","id":2}`))
		case "/repos/org/priv/actions/jobs/99/logs":
			if auth == "Bearer "+oldToken {
				close(aliceStarted)
				<-releaseAlice
				_, _ = w.Write([]byte("alice-secret-ci-log"))
				return
			}
			_, _ = w.Write([]byte("bob-ci-log"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	ctx := context.Background()
	c := New(Config{Auth: AuthConfig{FromMachine: "m1"}}, "Mac 1", func(context.Context, string) (string, error) {
		return oldToken, nil
	})
	c.api = srv.URL
	c.check(ctx)

	var doneCalled atomic.Bool
	bgDone := make(chan struct{})
	go func() {
		defer close(bgDone)
		logText, pending := c.JobLog("org/priv", 99, time.Second, func() { doneCalled.Store(true) })
		if pending || logText != "" {
			t.Errorf("stale JobLog returned (%q, pending=%v), want empty non-pending after switch", logText, pending)
		}
	}()
	<-aliceStarted

	c.UseMachine(ctx, "m2", "Mac 2", func(context.Context, string) (string, error) {
		return newToken, nil
	})
	c.check(ctx)

	close(releaseAlice)
	<-bgDone
	if doneCalled.Load() {
		t.Fatal("stale JobLog triggered done callback after account switch")
	}
	c.etags.mu.Lock()
	leaked, present := c.etags.logs[99]
	c.etags.mu.Unlock()
	if present {
		t.Fatalf("stale job log leaked into new account cache: %q", leaked)
	}

	bobLog, pending := c.JobLog("org/priv", 99, time.Second, nil)
	if pending || bobLog != "bob-ci-log" {
		t.Fatalf("Bob JobLog = (%q, pending=%v), want bob-ci-log", bobLog, pending)
	}
}

func TestFullPollDetailBudgetDrainsWithoutWaitingForNextFullWindow(t *testing.T) {
	f := pagedPR()
	start, _ := time.Parse(time.RFC3339, t1)
	now := start
	f.prs[api7] = `{"title":"Second issue","state":"open"}`
	f.notifications = "[" + note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1) + "," +
		note("2", "assign", "Issue", "https://api.github.com"+api7, t1) + "]"
	c := f.server(t)
	c.now = func() time.Time { return now }

	oldBudget := maxDetails
	maxDetails = 1
	t.Cleanup(func() { maxDetails = oldBudget })

	// First (full) poll processes only one notification because of maxDetails=1.
	pollInbox(t, c)
	if got := things(t, c); len(got) != 1 {
		t.Fatalf("first full poll published %d items, want 1", len(got))
	}

	// Next poll 1 minute later (well before fullEvery) must not send If-Modified-Since or skip the deferred item.
	f.mu.Lock()
	f.notModified = true
	f.mu.Unlock()
	now = now.Add(time.Minute)
	pollInbox(t, c)
	if got := things(t, c); len(got) != 2 {
		t.Fatalf("second poll after full-poll detail budget truncation got %d items, want 2: %+v", len(got), got)
	}
}

func TestIncrementalPollRetriesTransientDetailFailureAndSkipsPermanent404(t *testing.T) {
	var failCode atomic.Int32
	var notModified atomic.Bool
	var notifications atomic.Value
	notifications.Store("[]")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			_, _ = w.Write([]byte(`{"login":"me","id":1}`))
		case "/notifications":
			w.Header().Set("Last-Modified", "Wed, 01 Nov 2026 10:00:00 GMT")
			if notModified.Load() && r.Header.Get("If-Modified-Since") != "" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = w.Write([]byte(notifications.Load().(string)))
		case api12:
			if code := failCode.Load(); code != 0 {
				w.WriteHeader(int(code))
				_, _ = w.Write([]byte(`{"message":"upstream failure"}`))
				return
			}
			_, _ = w.Write([]byte(`{"title":"Recovered PR","state":"open","user":{"login":"alice"},"html_url":"https://github.com/example-org/example-repo/pull/12","requested_reviewers":[{"login":"me"}]}`))
		case "/repos/example-org/example-repo/issues/12":
			_, _ = w.Write([]byte(`{"comments":0}`))
		case "/repos/example-org/example-repo/issues/12/comments", api12 + "/reviews":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	now, _ := time.Parse(time.RFC3339, t1)
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", (&machine{tokens: []string{oldToken}}).fetch)
	c.api = srv.URL
	c.now = func() time.Time { return now }
	c.check(context.Background())

	// Initial empty full poll sets lastPoll and lastModified.
	pollInbox(t, c)

	// Transient 502 on detail read during incremental poll must preserve watermark for retry on next poll.
	notifications.Store("[" + note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1) + "]")
	failCode.Store(http.StatusBadGateway)
	now = now.Add(time.Minute)
	pollInbox(t, c)
	if len(things(t, c)) != 0 {
		t.Fatal("502 detail failure unexpectedly published an item")
	}

	failCode.Store(0)
	notModified.Store(true)
	now = now.Add(time.Minute)
	pollInbox(t, c)
	if got, ok := things(t, c)["example-org/example-repo#12"]; !ok || got.Title != "Recovered PR" {
		t.Fatalf("transient 502 detail failure was not retried on the next poll: ok=%v %+v", ok, got)
	}

	// Permanent 404 on a new notification must not clear lastModified and stall incremental polling.
	notifications.Store("[" + note("2", "review_requested", "PullRequest", "https://api.github.com"+api12, t2) + "]")
	failCode.Store(http.StatusNotFound)
	notModified.Store(false)
	now = now.Add(time.Minute)
	pollInbox(t, c)
	c.inbox.mu.Lock()
	lm := c.inbox.lastModified
	c.inbox.mu.Unlock()
	if lm == "" {
		t.Fatal("permanent 404 detail failure cleared lastModified and stalled incremental polling")
	}
}

func TestIsBinaryHandlesMultiByteUTF8AcrossSampleBoundary(t *testing.T) {
	// Pure 3-byte Chinese UTF-8 > 8 KiB splits at byte 8192 (8192 % 3 == 2); old len-3 logic also landed at 8189 % 3 == 2.
	for _, prefix := range []string{"", "a", "ab"} {
		chinese := prefix + strings.Repeat("中", 3000)
		if isBinary([]byte(chinese)) {
			t.Fatalf("valid >8 KiB Chinese UTF-8 (prefix=%q, len=%d) was misclassified as binary", prefix, len(chinese))
		}
	}
	// 4-byte emoji UTF-8 across every offset modulo 4.
	for _, prefix := range []string{"", "a", "ab", "abc"} {
		emoji := prefix + strings.Repeat("🚀", 2100)
		if isBinary([]byte(emoji)) {
			t.Fatalf("valid >8 KiB 4-byte UTF-8 (prefix=%q, len=%d) was misclassified as binary", prefix, len(emoji))
		}
	}
	// Short file with invalid trailing bytes must be rejected as binary.
	if !isBinary([]byte("hello\xff")) {
		t.Fatal("short file with invalid trailing UTF-8 byte was misclassified as text")
	}
	// Truncated sample with invalid bytes at its boundary must still be rejected as binary.
	for _, bad := range [][]byte{
		append([]byte(strings.Repeat("a", 8190)), 0xff, 0xff, 'x'),
		append([]byte(strings.Repeat("a", 8191)), 0x80, 'x'),
		append([]byte(strings.Repeat("a", 8190)), 0xc0, 0x80, 'x'),
	} {
		if !isBinary(bad) {
			t.Fatalf("invalid UTF-8 at 8 KiB boundary was misclassified as text")
		}
	}

	// End-to-end check through FileAt.
	longDoc := strings.Repeat("中文文档内容。\n", 500)
	encoded := base64.StdEncoding.EncodeToString([]byte(longDoc))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/example-org/example-repo/contents/README.md" {
			_, _ = w.Write([]byte(`{"type":"file","path":"README.md","size":` + jsonNumber(len(longDoc)) + `,"encoding":"base64","content":"` + encoded + `"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", (&machine{tokens: []string{oldToken}}).fetch)
	c.api = srv.URL
	f, err := c.FileAt(context.Background(), "example-org/example-repo", "main", "README.md")
	if err != nil || f.Binary || f.Text != longDoc {
		t.Fatalf("FileAt Chinese doc: err=%v binary=%v len=%d want=%d", err, f.Binary, len(f.Text), len(longDoc))
	}
}

func jsonNumber(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestReviewUXRejectsInvalidRepoAndNumber(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", (&machine{tokens: []string{oldToken}}).fetch)
	c.api = srv.URL
	ctx := context.Background()

	badCases := []struct {
		repo   string
		number int
	}{
		{"../evil", 1},
		{"a/b?x=1", 1},
		{"example-org/example-repo", 0},
		{"example-org/example-repo", -5},
	}
	for _, tc := range badCases {
		if _, err := c.HeadSHA(ctx, tc.repo, tc.number); err == nil {
			t.Errorf("HeadSHA(%q, %d) succeeded", tc.repo, tc.number)
		}
		if _, err := c.HeadFile(ctx, tc.repo, tc.number, "a.go"); err == nil {
			t.Errorf("HeadFile(%q, %d) succeeded", tc.repo, tc.number)
		}
		if got := c.Viewed(ctx, tc.repo, tc.number); got != nil {
			t.Errorf("Viewed(%q, %d) = %v, want nil", tc.repo, tc.number, got)
		}
		if err := c.MarkViewed(ctx, tc.repo, tc.number, "a.go", true); err == nil {
			t.Errorf("MarkViewed(%q, %d) succeeded", tc.repo, tc.number)
		}
		if _, err := c.PendingReview(ctx, tc.repo, tc.number); err == nil {
			t.Errorf("PendingReview(%q, %d) succeeded", tc.repo, tc.number)
		}
		if _, err := c.SubmitPending(ctx, tc.repo, tc.number, "COMMENT", "hi"); err == nil {
			t.Errorf("SubmitPending(%q, %d) succeeded", tc.repo, tc.number)
		}
		if err := c.DiscardPending(ctx, tc.repo, tc.number); err == nil {
			t.Errorf("DiscardPending(%q, %d) succeeded", tc.repo, tc.number)
		}
		if err := c.Resolve(ctx, tc.repo, tc.number, 1, true); err == nil {
			t.Errorf("Resolve(%q, %d) succeeded", tc.repo, tc.number)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("invalid reviewux calls sent %d HTTP requests, want 0", n)
	}
}
