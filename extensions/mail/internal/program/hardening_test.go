package program

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	portable "github.com/nwverse/persona-extensions/extensions/mail/internal/mail"
)

func TestGrantFencingPreventsStaleRefusalFromKillingNewerGrant(t *testing.T) {
	t.Run("concurrent stale gmail 401 does not kill refreshed grant or live conn", func(t *testing.T) {
		srv := newTestIMAP(t)
		s := newServiceWithAccount(t, srv)
		a := srv.testAccount()
		a.Provider = ProviderGmail
		a.Auth = AuthOAuth2
		a.Password = ""
		a.Status = MailAccountStatusOK
		a.OAuth = &OAuthCreds{ClientID: "cid", RefreshToken: "rt-shared"}
		if _, err := s.upsertAccount(a); err != nil {
			t.Fatal(err)
		}

		var exchanges atomic.Int32
		bothInFlight := make(chan struct{})
		releaseStale := make(chan struct{})
		var bearer1Hits atomic.Int32

		s.googleHTTP = &http.Client{Transport: accountTokenTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() == googleTokenURL {
				n := exchanges.Add(1)
				return tokenReply(fmt.Sprintf(`{"access_token":"bearer-%d","expires_in":3600}`, n)), nil
			}
			auth := r.Header.Get("Authorization")
			if auth == "Bearer bearer-1" {
				hit := bearer1Hits.Add(1)
				if hit == 2 {
					close(bothInFlight)
					<-releaseStale
				} else {
					<-bothInFlight
				}
				res := tokenReply(`{"error":{"code":401}}`)
				res.StatusCode = http.StatusUnauthorized
				return res, nil
			}
			return tokenReply(`{"emailAddress":"me@example.com"}`), nil
		})}
		s.imapDial = func(acct *MailAccount) (*imapclient.Client, error) {
			// Verify the account can obtain a fresh token before connecting to local test IMAP.
			if _, err := s.oauthToken(t.Context(), acct); err != nil {
				return nil, err
			}
			plain := srv.testAccount()
			return dialAndLogin(plain, "", nil)
		}

		snap, err := s.account("acc_test")
		if err != nil {
			t.Fatal(err)
		}
		// Warm grant g1 so both concurrent operations share bearer-1 from g1.
		if tok, err := s.oauthToken(t.Context(), snap); err != nil || tok != "bearer-1" {
			t.Fatalf("warm token = %q, %v", tok, err)
		}
		doneCh := make(chan error, 2)
		go func() { doneCh <- s.gmailAPICheck(t.Context(), snap) }()
		go func() { doneCh <- s.gmailAPICheck(t.Context(), snap) }()
		select {
		case <-bothInFlight:
		case <-time.After(2 * time.Second):
			t.Fatal("both operations did not reach HTTP transport with bearer-1")
		}
		if err := <-doneCh; !errors.Is(err, portable.ErrGmailUnauthorized) {
			close(releaseStale)
			t.Fatalf("first op err = %v, want ErrGmailUnauthorized", err)
		}
		// Op3 now creates g2 (same refresh token "rt-shared", fresh bearer-2) and opens a healthy IMAP conn.
		if _, err := s.ListMessages(t.Context(), ListOptions{AccountID: "acc_test"}); err != nil {
			close(releaseStale)
			t.Fatalf("op3 ListMessages on g2: %v", err)
		}
		s.mu.Lock()
		g2 := s.access["acc_test"]
		c2 := s.conns["acc_test"]
		s.mu.Unlock()
		if g2 == nil || c2 == nil {
			close(releaseStale)
			t.Fatal("expected live grant g2 and cached connection c2")
		}
		if status, _ := accountStatus(t, s); status != "ok" {
			close(releaseStale)
			t.Fatalf("status before stale op = %q, want ok", status)
		}

		// Now let the second (stale) op finish with 401 from bearer-1 (g1).
		close(releaseStale)
		if err := <-doneCh; !errors.Is(err, portable.ErrGmailUnauthorized) {
			t.Fatalf("stale op err = %v, want ErrGmailUnauthorized", err)
		}

		// g2, c2, and healthy status must be completely untouched.
		if status, reason := accountStatus(t, s); status != "ok" || reason != "" {
			t.Fatalf("stale op contaminated healthy account: status=%q reason=%q", status, reason)
		}
		s.mu.Lock()
		gotG := s.access["acc_test"]
		gotC := s.conns["acc_test"]
		s.mu.Unlock()
		if gotG != g2 || g2.Check() != nil {
			t.Fatal("stale op retired newer grant g2")
		}
		if gotC != c2 || c2.c.Noop().Wait() != nil {
			t.Fatal("stale op evicted or closed newer connection c2")
		}
	})

	t.Run("stale TestAccount refusal does not clobber concurrent same-refresh reauth", func(t *testing.T) {
		s, _ := newOAuthService(t)
		a := commitTestAccount("reauth")
		a.Provider = ProviderGmail
		a.OAuth.RefreshToken = "rt-same"
		if _, err := s.upsertAccount(a); err != nil {
			t.Fatal(err)
		}

		started := make(chan struct{})
		release := make(chan struct{})
		s.verify = func(context.Context, *MailAccount) error {
			close(started)
			<-release
			return errGoogleRevoked
		}
		done := make(chan error, 1)
		go func() { done <- s.TestAccount("reauth") }()

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("TestAccount did not enter verify")
		}

		// Reauthorize with the exact same refresh token, installing a fresh grant g2.
		replacement := cloneAccount(a)
		newGrant := portable.NewGrant(replacement)
		if _, err := s.commitSignIn(replacement, newGrant, nil); err != nil {
			t.Fatal(err)
		}

		close(release)
		if err := <-done; !errors.Is(err, errGoogleRevoked) {
			t.Fatalf("TestAccount err = %v", err)
		}

		s.mu.Lock()
		gotG := s.access["reauth"]
		s.mu.Unlock()
		if gotG != newGrant || newGrant.Check() != nil {
			t.Fatal("stale TestAccount retired reauthorized grant")
		}
		accts, _ := s.ListAccounts()
		if len(accts) != 1 || accts[0].Status != MailAccountStatusOK || accts[0].Error != "" {
			t.Fatalf("stale TestAccount contaminated reauthorized account: %+v", accts)
		}
	})

	t.Run("stale IMAP dial NO refusal does not clobber newer grant with same refresh", func(t *testing.T) {
		srv := newTestIMAP(t)
		s := newServiceWithAccount(t, srv)
		a := srv.testAccount()
		a.Provider = ProviderGmail
		a.Auth = AuthOAuth2
		a.Password = ""
		a.Status = MailAccountStatusOK
		a.OAuth = &OAuthCreds{ClientID: "cid", RefreshToken: "rt-same"}
		if _, err := s.upsertAccount(a); err != nil {
			t.Fatal(err)
		}

		dialStarted := make(chan struct{})
		releaseDial := make(chan struct{})
		s.imapDial = func(*MailAccount) (*imapclient.Client, error) {
			close(dialStarted)
			<-releaseDial
			return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeAuthenticationFailed, Text: "expired"}
		}
		listErr := make(chan error, 1)
		go func() {
			_, err := s.ListMessages(t.Context(), ListOptions{AccountID: "acc_test"})
			listErr <- err
		}()
		select {
		case <-dialStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("stale dial did not start")
		}

		// Reauthorize with same refresh token while stale dial is in flight.
		replacement := cloneAccount(a)
		g2 := portable.NewGrant(replacement)
		if _, err := s.commitSignIn(replacement, g2, nil); err != nil {
			t.Fatal(err)
		}

		close(releaseDial)
		if err := <-listErr; err == nil {
			t.Fatal("stale dial unexpectedly succeeded")
		}
		if status, reason := accountStatus(t, s); status != "ok" || reason != "" {
			t.Fatalf("stale IMAP dial refusal contaminated new grant: status=%q reason=%q", status, reason)
		}
		s.mu.Lock()
		gotG := s.access["acc_test"]
		s.mu.Unlock()
		if gotG != g2 || g2.Check() != nil {
			t.Fatal("stale IMAP dial refusal retired new grant g2")
		}
	})

	t.Run("uncommitted verification candidate 401 does not touch committed grant", func(t *testing.T) {
		s, _ := newOAuthService(t)
		a := commitTestAccount("gmail-live")
		a.Provider = ProviderGmail
		a.OAuth.RefreshToken = "rt-live"
		g1 := portable.NewGrant(a)
		if _, err := s.commitSignIn(a, g1, nil); err != nil {
			t.Fatal(err)
		}
		s.googleHTTP = &http.Client{Transport: accountTokenTransport(func(r *http.Request) (*http.Response, error) {
			res := tokenReply(`{"error":{"code":401}}`)
			res.StatusCode = http.StatusUnauthorized
			return res, nil
		})}
		if err := s.gmailResult(a, nil, portable.ErrGmailUnauthorized); !errors.Is(err, portable.ErrGmailUnauthorized) {
			t.Fatalf("gmailResult = %v", err)
		}
		s.mu.Lock()
		gotG := s.access["gmail-live"]
		s.mu.Unlock()
		if gotG != g1 || g1.Check() != nil {
			t.Fatal("nil-grant gmailResult retired committed grant")
		}
	})
}

func TestHTTPAndServiceRejectZeroUID(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	ctx := t.Context()

	uid1 := uint32(srv.appendMessage(t, "INBOX", rawMessage("First", "a@example.com", "one")))
	uid2 := uint32(srv.appendMessage(t, "INBOX", rawMessage("Second", "b@example.com", "two")))

	if code, body := doJSON(t, s, http.MethodGet, "/api/v1/mail/messages/acc_test/0", ""); code != http.StatusBadRequest {
		t.Fatalf("GET uid 0 = %d %v, want 400", code, body)
	}
	if code, body := doJSON(t, s, http.MethodPost, "/api/v1/mail/messages/acc_test/0/flags", `{"mailbox":"INBOX","seen":true,"flagged":true}`); code != http.StatusBadRequest {
		t.Fatalf("POST uid 0 flags = %d %v, want 400", code, body)
	}
	if _, err := s.SeenFlags(ctx, "acc_test", "INBOX", []uint32{0}); err == nil {
		t.Fatal("SeenFlags([0]) succeeded, want invalid uid error")
	}
	if _, err := s.SeenFlags(ctx, "acc_test", "INBOX", []uint32{uid1, 0}); err == nil {
		t.Fatal("SeenFlags([1,0]) succeeded, want invalid uid error")
	}

	// Verify the newest message (uid2) was NOT mutated by uid=0 wildcard expansion.
	msg, err := s.GetMessage(ctx, "acc_test", uid2, "INBOX")
	if err != nil {
		t.Fatalf("GetMessage(uid2): %v", err)
	}
	if msg.Seen || msg.Flagged {
		t.Fatalf("uid=0 flags call mutated uid %d: seen=%v flagged=%v", uid2, msg.Seen, msg.Flagged)
	}
}

func TestProxyConnectRejectsTargetInjectionAndOversizedHeaders(t *testing.T) {
	t.Run("rejects target with control chars or whitespace before dialing", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		var accepted atomic.Int32
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				accepted.Add(1)
				c.Close()
			}
		}()
		proxyURL, _ := url.Parse("http://" + ln.Addr().String())
		for _, bad := range []string{
			"imap.gmail.com:993\r\nX-Injected: 1",
			"imap.gmail.com:993\nGET / HTTP/1.1",
			"imap.gmail.com:993 extra",
			"imap.gmail.com\x00:993",
		} {
			c, err := dialTCP(t.Context(), proxyURL, bad)
			if c != nil {
				c.Close()
			}
			if err == nil {
				t.Fatalf("dialTCP accepted malformed target %q", bad)
			}
		}
		if accepted.Load() != 0 {
			t.Fatalf("proxy received %d connections for invalid targets, want 0", accepted.Load())
		}
	})

	t.Run("rejects oversized proxy CONNECT headers", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			if _, err := http.ReadRequest(bufio.NewReader(c)); err != nil {
				return
			}
			_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n")
			hdr := "X-Pad: " + strings.Repeat("A", 1024) + "\r\n"
			for range (maxProxyConnectResponseBytes / len(hdr)) + 4 {
				if _, err := io.WriteString(c, hdr); err != nil {
					return
				}
			}
			_, _ = io.WriteString(c, "\r\n")
		}()
		proxyURL, _ := url.Parse("http://" + ln.Addr().String())
		c, err := dialTCP(t.Context(), proxyURL, "imap.gmail.com:993")
		if c != nil {
			c.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("dialTCP oversized proxy reply = %v, want too large error", err)
		}
	})

	t.Run("tunnel stream after CONNECT is not capped by header limit", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		payload := strings.Repeat("Z", maxProxyConnectResponseBytes+8192)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			if _, err := http.ReadRequest(bufio.NewReader(c)); err != nil {
				return
			}
			_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"+payload)
		}()
		proxyURL, _ := url.Parse("http://" + ln.Addr().String())
		c, err := dialTCP(t.Context(), proxyURL, "imap.gmail.com:993")
		if err != nil {
			t.Fatalf("dialTCP: %v", err)
		}
		defer c.Close()
		got, err := io.ReadAll(c)
		if err != nil {
			t.Fatalf("read tunnel payload: %v", err)
		}
		if string(got) != payload {
			t.Fatalf("tunnel read %d bytes, want %d", len(got), len(payload))
		}
	})
}

func TestServiceCloseClearsIntakeCacheAndRejectsPostCloseCalls(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	ctx := t.Context()

	boxes, err := s.IntakeMailboxes(ctx, "acc_test")
	if err != nil || len(boxes) == 0 {
		t.Fatalf("initial IntakeMailboxes = %v, %v", boxes, err)
	}
	s.noteLogin("acc_test", errGoogleRevoked)
	a, _ := s.account("acc_test")
	s.rotation.order([]MailAccount{*a})

	// Also exercise an in-flight discovery + waiter racing with Close().
	s.mu.Lock()
	delete(s.intake, "acc_test")
	s.mu.Unlock()
	started := make(chan struct{})
	release := make(chan struct{})
	leaderErr := make(chan error, 1)
	waiterErr := make(chan error, 1)
	go func() {
		_, err := s.cachedIntake(ctx, "acc_test", func() ([]string, error) {
			close(started)
			<-release
			return []string{"INBOX", "Stale"}, nil
		})
		leaderErr <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("leader discovery did not start")
	}
	go func() {
		_, err := s.cachedIntake(ctx, "acc_test", func() ([]string, error) {
			return []string{"INBOX", "Waiter"}, nil
		})
		waiterErr <- err
	}()

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	close(release)

	if err := <-leaderErr; !errors.Is(err, portable.ErrRetired) {
		t.Fatalf("in-flight leader after Close = %v, want ErrRetired", err)
	}
	if err := <-waiterErr; !errors.Is(err, portable.ErrRetired) {
		t.Fatalf("waiter after Close = %v, want ErrRetired", err)
	}
	if boxes, err := s.IntakeMailboxes(ctx, "acc_test"); !errors.Is(err, portable.ErrRetired) || len(boxes) != 0 {
		t.Fatalf("post-Close IntakeMailboxes = %v, %v; want ErrRetired", boxes, err)
	}

	s.mu.Lock()
	leftIntake := len(s.intake)
	leftLoginErr := len(s.loginErr)
	s.mu.Unlock()
	s.rotation.mu.Lock()
	leftRotation := len(s.rotation.accounts)
	s.rotation.mu.Unlock()
	if leftIntake != 0 || leftLoginErr != 0 || leftRotation != 0 {
		t.Fatalf("Close retained state: intake=%d loginErr=%d rotation=%d", leftIntake, leftLoginErr, leftRotation)
	}
}

// TestAccountGrantLifecycleSeededProperty is a bounded seeded property test with
// explicit anti-vacuity coverage gates (REVIEW.md New-FSM anti-rot [P1]) over
// multi-account grant-generation fencing, refresh rotation/revocation,
// same-refresh and new-refresh reauthorization, deletion, intake cache
// detachment, and service teardown.
func TestAccountGrantLifecycleSeededProperty(t *testing.T) {
	type modelAccount struct {
		exists     bool
		oauth      bool
		grantGen   int
		grantPtr   *portable.Grant
		disabled   bool
		refresh    string
		prevHash   string
		loginErr   string
		hasConn    bool
		intakeLive bool
	}
	type pendingOp struct {
		id       string
		snap     *MailAccount
		grant    *portable.Grant
		grantGen int
		refresh  string
	}
	type coverage struct {
		staleRefusalIgnored             int
		staleSameRefreshRefusalIgnored  int
		activeRefusalRetiredGrantAndCon int
		activeRecoveryClearedError      int
		oauthRecoveryClearedError       int
		passwordRecoveryClearedError    int
		transientLeftErrorUnchanged     int
		refreshRotationPreservedGrant   int
		reauthSameRefreshReplacedGrant  int
		reauthNewRefreshReplacedGrant   int
		deleteRetiredGrantAndIntake     int
		closeRejectedIntakeAndCleared   int
	}

	var cov coverage
	accountIDs := []string{"acc_a", "acc_b", "acc_pw"}
	const (
		numSeeds     = 32
		stepsPerSeed = 200
	)

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		s, err := newTestService(t.TempDir(), newMemRecords())
		if err != nil {
			t.Fatalf("seed %d: newTestService: %v", seed, err)
		}

		// Close any dummy IMAP pipes created for cached connection presence checks.
		var pipesMu sync.Mutex
		var pipes []net.Conn
		newDummyConn := func() *conn {
			client, peer := net.Pipe()
			pipesMu.Lock()
			pipes = append(pipes, client, peer)
			pipesMu.Unlock()
			return &conn{c: imapclient.New(client, nil), createdAt: s.now(), lastUsed: s.now()}
		}

		model := make(map[string]*modelAccount, len(accountIDs))
		for _, id := range accountIDs {
			model[id] = &modelAccount{oauth: id != "acc_pw"}
		}
		var pending []pendingOp
		tokenSeq := 0
		closed := false

		makeAcct := func(id, refresh string, oauth bool) *MailAccount {
			if !oauth {
				return &MailAccount{
					ID:       MailAccountID(id),
					Name:     "User " + id,
					Email:    id + "@example.com",
					Provider: ProviderIMAP,
					Auth:     AuthPassword,
					Password: "pw-" + refresh,
					Status:   MailAccountStatusOK,
				}
			}
			return &MailAccount{
				ID:       MailAccountID(id),
				Name:     "User " + id,
				Email:    id + "@example.com",
				Provider: ProviderGmail,
				Auth:     AuthOAuth2,
				Status:   MailAccountStatusOK,
				OAuth:    &OAuthCreds{ClientID: "cid", RefreshToken: refresh},
			}
		}

		// Seed all accounts initially so every run exercises rich multi-account interleavings.
		for _, id := range accountIDs {
			tokenSeq++
			rt := fmt.Sprintf("rt-%d", tokenSeq)
			m := model[id]
			a := makeAcct(id, rt, m.oauth)
			g := portable.NewGrant(a)
			if _, err := s.commitSignIn(a, g, nil); err != nil {
				t.Fatalf("seed %d init %s: %v", seed, id, err)
			}
			m.exists = true
			m.grantGen = 1
			m.grantPtr = g
			m.refresh = rt
		}

		checkInvariants := func(step int, action string) {
			t.Helper()
			listed, err := s.ListAccounts()
			if err != nil {
				t.Fatalf("seed %d step %d (%s): ListAccounts: %v", seed, step, action, err)
			}
			byID := make(map[string]MailAccount, len(listed))
			for _, a := range listed {
				byID[a.ID.String()] = a
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			for _, id := range accountIDs {
				m := model[id]
				if closed || !m.exists {
					if _, ok := byID[id]; ok {
						t.Fatalf("seed %d step %d (%s): deleted/closed %s still listed", seed, step, action, id)
					}
					if s.access[id] != nil || s.conns[id] != nil || s.intake[id] != nil || s.loginErr[id] != "" {
						t.Fatalf("seed %d step %d (%s): deleted/closed %s retained state (access=%v conn=%v intake=%v err=%q)",
							seed, step, action, id, s.access[id] != nil, s.conns[id] != nil, s.intake[id] != nil, s.loginErr[id])
					}
					continue
				}
				pub, ok := byID[id]
				if !ok {
					t.Fatalf("seed %d step %d (%s): live %s missing from ListAccounts", seed, step, action, id)
				}
				wantStatus := MailAccountStatusOK
				if m.loginErr != "" {
					wantStatus = MailAccountStatusError
				}
				if pub.Status != wantStatus || pub.Error != m.loginErr {
					t.Fatalf("seed %d step %d (%s): %s health=(%q,%q) want (%q,%q)",
						seed, step, action, id, pub.Status, pub.Error, wantStatus, m.loginErr)
				}
				if s.access[id] != m.grantPtr {
					t.Fatalf("seed %d step %d (%s): %s access grant mismatch", seed, step, action, id)
				}
				if m.grantPtr != nil && (m.grantPtr.Check() != nil) != m.disabled {
					t.Fatalf("seed %d step %d (%s): %s grant disabled=%v want %v",
						seed, step, action, id, m.grantPtr.Check() != nil, m.disabled)
				}
				if (s.conns[id] != nil) != m.hasConn {
					t.Fatalf("seed %d step %d (%s): %s hasConn=%v want %v",
						seed, step, action, id, s.conns[id] != nil, m.hasConn)
				}
				if (s.intake[id] != nil) != m.intakeLive {
					t.Fatalf("seed %d step %d (%s): %s intakeLive=%v want %v",
						seed, step, action, id, s.intake[id] != nil, m.intakeLive)
				}
			}
		}

		for step := range stepsPerSeed {
			id := accountIDs[rng.IntN(len(accountIDs))]
			m := model[id]
			opKind := rng.IntN(14)
			action := ""

			switch opKind {
			case 0, 1, 2: // start/capture pending op on live account
				action = "start_op:" + id
				if !m.exists {
					break
				}
				snap, err := s.account(id)
				if err != nil {
					t.Fatalf("seed %d step %d: account(%s): %v", seed, step, id, err)
				}
				g, err := s.currentGrant(snap)
				if err != nil {
					t.Fatalf("seed %d step %d: currentGrant(%s): %v", seed, step, id, err)
				}
				if m.grantPtr == nil {
					m.grantGen++
					m.grantPtr = g
					m.disabled = false
				}
				rt := m.refresh
				if snap.OAuth != nil {
					rt = snap.OAuth.RefreshToken
				}
				if len(pending) >= 8 {
					pending = pending[1:]
				}
				pending = append(pending, pendingOp{id: id, snap: snap, grant: g, grantGen: m.grantGen, refresh: rt})

			case 3: // install cached connection on live active grant
				action = "install_conn:" + id
				if !m.exists || m.grantPtr == nil || m.disabled || m.hasConn {
					break
				}
				s.mu.Lock()
				s.conns[id] = newDummyConn()
				s.mu.Unlock()
				m.hasConn = true

			case 4, 5: // finish a pending op with auth refusal (401 or IMAP NO)
				action = "op_refused"
				if len(pending) == 0 {
					break
				}
				idx := rng.IntN(len(pending))
				op := pending[idx]
				pending = append(pending[:idx], pending[idx+1:]...)
				om := model[op.id]
				refusedErr := portable.ErrGmailUnauthorized
				if rng.IntN(2) == 0 {
					refusedErr = &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeAuthenticationFailed, Text: "rejected"}
				}
				matches := op.refresh == om.refresh || (om.oauth && om.prevHash != "" && op.refresh == om.prevHash)
				stale := !om.exists || om.grantPtr != op.grant || om.disabled || !matches
				sameRefresh := om.exists && om.refresh == op.refresh && om.grantPtr != op.grant
				changed := s.recordLoginGrant(op.snap, op.grant, refusedErr)
				if stale {
					if changed {
						t.Fatalf("seed %d step %d: stale refusal changed health for %s", seed, step, op.id)
					}
					cov.staleRefusalIgnored++
					if sameRefresh {
						cov.staleSameRefreshRefusalIgnored++
					}
				} else {
					wantChanged := om.loginErr != refusedErr.Error()
					if changed != wantChanged {
						t.Fatalf("seed %d step %d: active refusal changed=%v want %v", seed, step, changed, wantChanged)
					}
					om.loginErr = refusedErr.Error()
					if om.oauth && om.grantPtr != nil {
						if om.hasConn {
							cov.activeRefusalRetiredGrantAndCon++
						}
						om.grantPtr = nil
						om.disabled = false
						om.hasConn = false
					}
					om.intakeLive = false
				}

			case 6: // finish a pending op with transient error
				action = "op_transient"
				if len(pending) == 0 {
					break
				}
				idx := rng.IntN(len(pending))
				op := pending[idx]
				pending = append(pending[:idx], pending[idx+1:]...)
				om := model[op.id]
				hadErr := om.exists && om.loginErr != ""
				changed := s.recordLoginGrant(op.snap, op.grant, context.DeadlineExceeded)
				if changed {
					t.Fatalf("seed %d step %d: transient error changed health for %s", seed, step, op.id)
				}
				if hadErr {
					cov.transientLeftErrorUnchanged++
				}

			case 7: // finish a pending op with success (nil)
				action = "op_ok"
				if len(pending) == 0 {
					break
				}
				idx := rng.IntN(len(pending))
				op := pending[idx]
				pending = append(pending[:idx], pending[idx+1:]...)
				om := model[op.id]
				matches := op.refresh == om.refresh || (om.oauth && om.prevHash != "" && op.refresh == om.prevHash)
				stale := !om.exists || om.grantPtr != op.grant || om.disabled || !matches
				changed := s.recordLoginGrant(op.snap, op.grant, nil)
				if stale {
					if changed {
						t.Fatalf("seed %d step %d: stale success changed health for %s", seed, step, op.id)
					}
				} else {
					wantChanged := om.loginErr != ""
					if changed != wantChanged {
						t.Fatalf("seed %d step %d: active success changed=%v want %v", seed, step, changed, wantChanged)
					}
					if om.loginErr != "" {
						cov.activeRecoveryClearedError++
						if om.oauth {
							cov.oauthRecoveryClearedError++
						} else {
							cov.passwordRecoveryClearedError++
						}
					}
					om.loginErr = ""
				}

			case 8: // rotate refresh token on active OAuth grant
				action = "rotate:" + id
				if !m.exists || !m.oauth || m.grantPtr == nil || m.disabled {
					break
				}
				tokenSeq++
				nextRT := fmt.Sprintf("rt-%d", tokenSeq)
				if err := s.rotateRefresh(id, m.grantPtr, nextRT); err != nil {
					t.Fatalf("seed %d step %d: rotateRefresh(%s): %v", seed, step, id, err)
				}
				m.prevHash = m.refresh
				m.refresh = nextRT
				m.intakeLive = false
				cov.refreshRotationPreservedGrant++

			case 9: // reauth reusing the SAME credentials
				action = "reauth_same:" + id
				if !m.exists {
					break
				}
				a := makeAcct(id, m.refresh, m.oauth)
				g := portable.NewGrant(a)
				if _, err := s.commitSignIn(a, g, nil); err != nil {
					t.Fatalf("seed %d step %d: reauth_same(%s): %v", seed, step, id, err)
				}
				m.grantGen++
				m.grantPtr = g
				m.disabled = false
				m.prevHash = ""
				m.loginErr = ""
				m.hasConn = false
				m.intakeLive = false
				cov.reauthSameRefreshReplacedGrant++

			case 10: // reauth with NEW credentials
				action = "reauth_new:" + id
				tokenSeq++
				nextRT := fmt.Sprintf("rt-%d", tokenSeq)
				a := makeAcct(id, nextRT, m.oauth)
				g := portable.NewGrant(a)
				if _, err := s.commitSignIn(a, g, nil); err != nil {
					t.Fatalf("seed %d step %d: reauth_new(%s): %v", seed, step, id, err)
				}
				if m.exists {
					cov.reauthNewRefreshReplacedGrant++
				}
				m.exists = true
				m.grantGen++
				m.grantPtr = g
				m.disabled = false
				m.refresh = nextRT
				m.prevHash = ""
				m.loginErr = ""
				m.hasConn = false
				m.intakeLive = false

			case 11: // populate intake cache on live account
				action = "intake:" + id
				if !m.exists {
					break
				}
				boxes, err := s.cachedIntake(t.Context(), id, func() ([]string, error) {
					return []string{"INBOX", "Work"}, nil
				})
				if err != nil || len(boxes) != 2 {
					t.Fatalf("seed %d step %d: cachedIntake(%s) = %v, %v", seed, step, id, boxes, err)
				}
				m.intakeLive = true

			case 12: // delete live account
				action = "delete:" + id
				if !m.exists {
					break
				}
				if m.intakeLive && m.grantPtr != nil {
					cov.deleteRetiredGrantAndIntake++
				}
				if err := s.DeleteAccount(id); err != nil {
					t.Fatalf("seed %d step %d: DeleteAccount(%s): %v", seed, step, id, err)
				}
				m.exists = false
				m.grantPtr = nil
				m.disabled = false
				m.loginErr = ""
				m.hasConn = false
				m.intakeLive = false

			case 13: // revoke active OAuth grant via refresh failure
				action = "revoke_grant:" + id
				if !m.exists || !m.oauth || m.grantPtr == nil || m.disabled {
					break
				}
				snap, _ := s.account(id)
				s.googleHTTP = &http.Client{Transport: accountTokenTransport(func(*http.Request) (*http.Response, error) {
					res := tokenReply(`{"error":"invalid_grant"}`)
					res.StatusCode = http.StatusBadRequest
					return res, nil
				})}
				if tok, err := s.oauthToken(t.Context(), snap); tok != "" || !errors.Is(err, errGoogleRevoked) {
					t.Fatalf("seed %d step %d: expected ErrGoogleRevoked, got %q %v", seed, step, tok, err)
				}
				m.disabled = true
				m.loginErr = errGoogleRevoked.Error()
				m.hasConn = false
				m.intakeLive = false
			}

			checkInvariants(step, action)
		}

		// Terminal Close check for every seed: clears all caches/grants/conns and fences late operations.
		if err := s.Close(); err != nil {
			t.Fatalf("seed %d: Close: %v", seed, err)
		}
		closed = true
		checkInvariants(stepsPerSeed, "close")
		for _, id := range accountIDs {
			if _, err := s.cachedIntake(t.Context(), id, func() ([]string, error) { return []string{"INBOX"}, nil }); !errors.Is(err, portable.ErrRetired) {
				t.Fatalf("seed %d: post-Close cachedIntake(%s) = %v, want ErrRetired", seed, id, err)
			}
		}
		for _, op := range pending {
			if s.recordLoginGrant(op.snap, op.grant, portable.ErrGmailUnauthorized) {
				t.Fatalf("seed %d: post-Close recordLoginGrant returned true", seed)
			}
		}
		cov.closeRejectedIntakeAndCleared++

		pipesMu.Lock()
		for _, p := range pipes {
			_ = p.Close()
		}
		pipesMu.Unlock()
	}

	// Anti-vacuity coverage gates: every modeled state/transition must have executed.
	for _, gate := range []struct {
		name string
		hits int
	}{
		{"staleRefusalIgnored", cov.staleRefusalIgnored},
		{"staleSameRefreshRefusalIgnored", cov.staleSameRefreshRefusalIgnored},
		{"activeRefusalRetiredGrantAndCon", cov.activeRefusalRetiredGrantAndCon},
		{"activeRecoveryClearedError", cov.activeRecoveryClearedError},
		{"oauthRecoveryClearedError", cov.oauthRecoveryClearedError},
		{"passwordRecoveryClearedError", cov.passwordRecoveryClearedError},
		{"transientLeftErrorUnchanged", cov.transientLeftErrorUnchanged},
		{"refreshRotationPreservedGrant", cov.refreshRotationPreservedGrant},
		{"reauthSameRefreshReplacedGrant", cov.reauthSameRefreshReplacedGrant},
		{"reauthNewRefreshReplacedGrant", cov.reauthNewRefreshReplacedGrant},
		{"deleteRetiredGrantAndIntake", cov.deleteRetiredGrantAndIntake},
		{"closeRejectedIntakeAndCleared", cov.closeRejectedIntakeAndCleared},
	} {
		if gate.hits == 0 {
			t.Fatalf("anti-vacuity gate failed: transition %q had 0 hits (coverage=%+v)", gate.name, cov)
		}
	}
}
