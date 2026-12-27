package mail

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
)

func TestDialIMAPAndRawDialFailClosedOnUnknownSecurity(t *testing.T) {
	for _, bad := range []string{"ssl", "imaps", "start_tls", "auto"} {
		t.Run(bad, func(t *testing.T) {
			var dials atomic.Int32
			a := &MailAccount{
				ID:           "sec-test",
				Email:        "me@example.com",
				Username:     "me@example.com",
				Password:     "secret-pass",
				IMAPHost:     "imap.example.test",
				IMAPPort:     993,
				IMAPSecurity: bad,
			}
			c, err := DialIMAP(t.Context(), a, func(context.Context, string) (net.Conn, error) {
				dials.Add(1)
				return nil, errors.New("should not dial")
			}, func() (string, error) { return "", nil }, nil)
			if c != nil || err == nil || !strings.Contains(err.Error(), "unknown imap security") {
				t.Fatalf("DialIMAP(%q) = %v, %v; want unknown imap security error", bad, c, err)
			}
			if dials.Load() != 0 {
				t.Fatalf("DialIMAP(%q) dialed TCP %d times before rejecting security", bad, dials.Load())
			}

			host := newReaderHost(t, a)
			host.dialTCP = func(context.Context, *MailAccount, string) (net.Conn, error) {
				dials.Add(1)
				return nil, errors.New("should not dial")
			}
			s := NewIMAP(host, IMAPLimits{})
			if _, err := s.GmailSearch(t.Context(), a, "INBOX", "test", 0); err == nil || !strings.Contains(err.Error(), "unknown imap security") {
				t.Fatalf("GmailSearch(%q) err = %v; want unknown imap security error", bad, err)
			}
			if dials.Load() != 0 {
				t.Fatalf("rawDial(%q) dialed TCP %d times before rejecting security", bad, dials.Load())
			}
		})
	}
}

func TestBuildAccountHardeningValidation(t *testing.T) {
	base := func() AddAccountRequest {
		return AddAccountRequest{
			Email:        "me@custom.example",
			Password:     "pw",
			IMAPHost:     "imap.custom.example",
			IMAPPort:     993,
			IMAPSecurity: "tls",
			SMTPHost:     "smtp.custom.example",
			SMTPPort:     465,
			SMTPSecurity: "tls",
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*AddAccountRequest)
		want   string
	}{
		{"bad imap security", func(r *AddAccountRequest) { r.IMAPSecurity = "ssl" }, "invalid imap_security"},
		{"bad smtp security", func(r *AddAccountRequest) { r.SMTPSecurity = "ssl" }, "invalid smtp_security"},
		{"negative imap port", func(r *AddAccountRequest) { r.IMAPPort = -1 }, "invalid imap_port"},
		{"overflow imap port", func(r *AddAccountRequest) { r.IMAPPort = 70000 }, "invalid imap_port"},
		{"negative smtp port", func(r *AddAccountRequest) { r.SMTPPort = -1 }, "invalid smtp_port"},
		{"overflow smtp port", func(r *AddAccountRequest) { r.SMTPPort = 65536 }, "invalid smtp_port"},
		{"crlf in imap host", func(r *AddAccountRequest) { r.IMAPHost = "imap.example.com\r\nX-Injected: 1" }, "invalid imap_host"},
		{"space in smtp host", func(r *AddAccountRequest) { r.SMTPHost = "smtp.example.com evil" }, "invalid smtp_host"},
		{"crlf in email", func(r *AddAccountRequest) { r.Email = "me\r\n@custom.example" }, "invalid email"},
		{"lf in name", func(r *AddAccountRequest) { r.Name = "Alice\nBob" }, "invalid name"},
		{"nul in username", func(r *AddAccountRequest) { r.Username = "user\x00name" }, "invalid username"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := base()
			tc.mutate(&req)
			if _, err := BuildAccount(req); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("BuildAccount(%s) err = %v, want %q", tc.name, err, tc.want)
			}
		})
	}

	// Feishu fixed servers must not allow caller-supplied plaintext IMAP downgrade.
	a, err := BuildAccount(AddAccountRequest{
		Email:        "me@example.com",
		Provider:     ProviderFeishu,
		Password:     "pw",
		IMAPSecurity: "none",
	})
	if err != nil {
		t.Fatalf("feishu BuildAccount: %v", err)
	}
	if got := IMAPSecurity(a); got != "tls" {
		t.Fatalf("feishu IMAPSecurity = %q, want tls", got)
	}
}

func TestUIDZeroRejectedAndUnsolicitedFetchFiltered(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &MailAccount{ID: "uid-test", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}

	var commands atomic.Int32
	var wg sync.WaitGroup
	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer peer.Close()
			fmt.Fprint(peer, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
			sc := bufio.NewScanner(peer)
			for sc.Scan() {
				line := sc.Text()
				fields := strings.Fields(line)
				if len(fields) < 2 {
					continue
				}
				switch fields[1] {
				case "CAPABILITY":
					fmt.Fprint(peer, "* CAPABILITY IMAP4rev1\r\n")
				case "LOGIN":
				case "EXAMINE", "SELECT":
					fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 7] current\r\n")
				case "UID":
					commands.Add(1)
					if strings.Contains(line, "*") {
						t.Errorf("wildcard UID command sent: %s", line)
					}
					switch fields[2] {
					case "FETCH":
						if strings.Contains(line, "BODY.PEEK") {
							const raw2 = "From: other@example.com\r\nSubject: Unsolicited\r\n\r\nwrong"
							const raw1 = "From: target@example.com\r\nSubject: Target\r\n\r\nright"
							fmt.Fprintf(peer, "* 2 FETCH (UID 2 FLAGS (\\Seen) BODY[] {%d}\r\n%s)\r\n", len(raw2), raw2)
							fmt.Fprintf(peer, "* 1 FETCH (UID 1 FLAGS () BODY[] {%d}\r\n%s)\r\n", len(raw1), raw1)
						} else {
							fmt.Fprint(peer, "* 2 FETCH (UID 2 FLAGS (\\Seen))\r\n")
							fmt.Fprint(peer, "* 1 FETCH (UID 1 FLAGS ())\r\n")
						}
					}
				default:
					t.Errorf("unexpected IMAP command %s", line)
					return
				}
				fmt.Fprintf(peer, "%s OK done\r\n", fields[0])
			}
		}()
		return client, nil
	}
	host := newReaderHost(t, a)
	host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
		return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil)
	}
	s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: 100 * time.Millisecond})
	defer func() {
		if host.cached.client != nil {
			host.cached.client.Close()
		}
		wg.Wait()
	}()

	yes := true
	if _, err := s.GetMessage(ctx, "uid-test", 0, "INBOX", 0); err == nil || !strings.Contains(err.Error(), "invalid uid") {
		t.Fatalf("GetMessage(0) = %v, want invalid uid", err)
	}
	if err := s.SetFlags(ctx, "uid-test", 0, SetFlagsRequest{Seen: &yes}); err == nil || !strings.Contains(err.Error(), "invalid uid") {
		t.Fatalf("SetFlags(0) = %v, want invalid uid", err)
	}
	for _, bad := range [][]uint32{{0}, {1, 0}} {
		if _, err := s.SeenFlags(ctx, "uid-test", "INBOX", bad); err == nil || !strings.Contains(err.Error(), "invalid uid") {
			t.Fatalf("SeenFlags(%v) = %v, want invalid uid", bad, err)
		}
	}
	if commands.Load() != 0 {
		t.Fatalf("zero-UID calls sent %d IMAP commands, want 0", commands.Load())
	}

	msg, err := s.GetMessage(ctx, "uid-test", 1, "INBOX", 0)
	if err != nil {
		t.Fatalf("GetMessage(1): %v", err)
	}
	if msg.UID != 1 || msg.Text != "right" {
		t.Fatalf("GetMessage(1) returned unsolicited message: UID=%d Text=%q", msg.UID, msg.Text)
	}

	seen, err := s.SeenFlags(ctx, "uid-test", "INBOX", []uint32{1})
	if err != nil {
		t.Fatalf("SeenFlags([1]): %v", err)
	}
	if len(seen) != 1 || seen[1] {
		t.Fatalf("SeenFlags([1]) = %v, want only UID 1=false", seen)
	}
}

func TestRawIMAPBoundsAndSTARTTLSSafety(t *testing.T) {
	t.Run("oversized line rejected", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		client, peer := net.Pipe()
		defer client.Close()
		go func() {
			defer peer.Close()
			buf := make([]byte, 32<<10)
			for i := range buf {
				buf[i] = 'A'
			}
			for range (maxRawIMAPLineBytes / len(buf)) + 2 {
				if _, err := peer.Write(buf); err != nil {
					return
				}
			}
		}()
		rc := &rawConn{conn: client, r: bufio.NewReader(client)}
		if _, err := rc.readLine(ctx); err == nil || !strings.Contains(err.Error(), "too long") {
			t.Fatalf("readLine = %v, want too long error", err)
		}
	})

	t.Run("oversized untagged response rejected", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		client, peer := net.Pipe()
		defer client.Close()
		go func() {
			defer peer.Close()
			br := bufio.NewReader(peer)
			if _, err := br.ReadString('\n'); err != nil {
				return
			}
			line := "* SEARCH " + strings.Repeat("1 ", 32<<10) + "\r\n"
			for range (maxRawIMAPResponseBytes / len(line)) + 2 {
				if _, err := io.WriteString(peer, line); err != nil {
					return
				}
			}
		}()
		rc := &rawConn{conn: client, r: bufio.NewReader(client)}
		if _, err := rc.command(ctx, "UID SEARCH ALL"); err == nil || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("command = %v, want too large error", err)
		}
	})

	t.Run("excessive unexpected continuations rejected", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		client, peer := net.Pipe()
		defer client.Close()
		go func() {
			defer peer.Close()
			br := bufio.NewReader(peer)
			if _, err := br.ReadString('\n'); err != nil {
				return
			}
			for range maxRawIMAPContinuations + 2 {
				if _, err := io.WriteString(peer, "+ keep going\r\n"); err != nil {
					return
				}
				if _, err := br.ReadString('\n'); err != nil {
					return
				}
			}
		}()
		rc := &rawConn{conn: client, r: bufio.NewReader(client)}
		if _, err := rc.command(ctx, "NOOP"); err == nil || !strings.Contains(err.Error(), "continuation") {
			t.Fatalf("command = %v, want continuation limit error", err)
		}
	})

	t.Run("starttls rejects buffered plaintext injection", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		a := &MailAccount{ID: "tls-inj", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "starttls"}
		host := newReaderHost(t, a)
		var wg sync.WaitGroup
		host.dialTCP = func(context.Context, *MailAccount, string) (net.Conn, error) {
			client, peer := net.Pipe()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer peer.Close()
				br := bufio.NewReader(peer)
				if _, err := br.ReadString('\n'); err != nil {
					return
				}
				// Send STARTTLS OK and injected plaintext in a single write so bufio buffers the tail.
				_, _ = io.WriteString(peer, "J1 OK Begin TLS\r\n* BYE injected plaintext\r\n")
				_, _ = io.Copy(io.Discard, br)
			}()
			return client, nil
		}
		s := NewIMAP(host, IMAPLimits{})
		_, err := s.rawDial(ctx, a)
		wg.Wait()
		if err == nil || !strings.Contains(err.Error(), "buffered data") {
			t.Fatalf("rawDial err = %v, want buffered data error", err)
		}
	})

	t.Run("starttls aborts immediately on cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		a := &MailAccount{ID: "tls-cancel", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "starttls"}
		host := newReaderHost(t, a)
		received := make(chan struct{})
		peerClosed := make(chan struct{})
		host.dialTCP = func(context.Context, *MailAccount, string) (net.Conn, error) {
			client, peer := net.Pipe()
			go func() {
				defer close(peerClosed)
				defer peer.Close()
				br := bufio.NewReader(peer)
				if _, err := br.ReadString('\n'); err != nil {
					return
				}
				close(received)
				_, _ = io.Copy(io.Discard, br)
			}()
			return client, nil
		}
		s := NewIMAP(host, IMAPLimits{})
		errCh := make(chan error, 1)
		go func() {
			rc, err := s.rawDial(ctx, a)
			if rc != nil {
				rc.conn.Close()
			}
			errCh <- err
		}()
		select {
		case <-received:
		case <-time.After(2 * time.Second):
			t.Fatal("STARTTLS was never sent")
		}
		cancel()
		select {
		case err := <-errCh:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("rawDial err = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("rawDial did not abort on context cancel")
		}
		select {
		case <-peerClosed:
		case <-time.After(2 * time.Second):
			t.Fatal("canceled rawDial left peer socket open")
		}
	})
}

func TestWithConnWaitsForCallbackExitBeforeReleaseAndCleanup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	a := &MailAccount{ID: "race-attach", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
	host := newReaderHost(t, a)
	streamStarted := make(chan struct{})
	var wg sync.WaitGroup
	host.dial = func(context.Context, *MailAccount) (*imapclient.Client, error) {
		client, peer := net.Pipe()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer peer.Close()
			fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
			sc := bufio.NewScanner(peer)
			for sc.Scan() {
				tag, cmd, _ := strings.Cut(sc.Text(), " ")
				switch {
				case strings.HasPrefix(cmd, "EXAMINE "):
					fmt.Fprint(peer, "* 1 EXISTS\r\n")
					fmt.Fprintf(peer, "%s OK done\r\n", tag)
				case strings.HasPrefix(cmd, "UID FETCH 1 "):
					prefix := "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=test.pdf\r\n\r\n"
					chunk := strings.Repeat("x", 16<<10)
					total := len(prefix) + len(chunk)*4
					fmt.Fprintf(peer, "* 1 FETCH (UID 1 BODY[] {%d}\r\n%s%s", total, prefix, chunk)
					close(streamStarted)
					_, _ = io.Copy(io.Discard, peer)
					return
				default:
					fmt.Fprintf(peer, "%s OK done\r\n", tag)
				}
			}
		}()
		c := imapclient.New(client, nil)
		return c, c.WaitGreeting()
	}

	s := NewIMAP(host, IMAPLimits{})
	const id = "1-3bd1aca0ade7ef3d43d756d7297b1c7e47490af7a19959ac72b4cd74b4689d4d"
	errCh := make(chan error, 1)
	go func() {
		_, _, err := s.FetchAttachment(ctx, "race-attach", 1, "INBOX", id, MaxAttachmentBytes)
		errCh <- err
	}()

	select {
	case <-streamStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("attachment fetch never started streaming")
	}
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("FetchAttachment err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("FetchAttachment did not unwind after cancel")
	}
	wg.Wait()
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("spool dir still has %d files (err=%v)", len(files), err)
	}
}

func TestListOneCancelsGmailSearchOnOperationDeadline(t *testing.T) {
	a := &MailAccount{
		ID:           "gmail-timeout",
		Email:        "me@gmail.com",
		Username:     "me@gmail.com",
		Password:     "pw",
		Provider:     ProviderGmail,
		Auth:         AuthPassword,
		IMAPHost:     "example.test",
		IMAPPort:     143,
		IMAPSecurity: "none",
	}
	host := newReaderHost(t, a)
	rawReceived := make(chan struct{})
	rawClosed := make(chan struct{})
	var rawOnce sync.Once
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		peer, err := ln.Accept()
		if err != nil {
			return
		}
		defer peer.Close()
		fmt.Fprint(peer, "* OK Gimap ready\r\n")
		br := bufio.NewReader(peer)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				rawOnce.Do(func() { close(rawClosed) })
				return
			}
			tag, cmd, ok := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
			if !ok {
				continue
			}
			if strings.HasPrefix(cmd, "UID SEARCH ") {
				close(rawReceived)
				_, _ = io.Copy(io.Discard, br)
				rawOnce.Do(func() { close(rawClosed) })
				return
			}
			fmt.Fprintf(peer, "%s OK done\r\n", tag)
		}
	}()
	host.dialTCP = func(ctx context.Context, _ *MailAccount, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	}
	var imapWG sync.WaitGroup
	host.dial = func(context.Context, *MailAccount) (*imapclient.Client, error) {
		client, peer := net.Pipe()
		imapWG.Add(1)
		go func() {
			defer imapWG.Done()
			defer peer.Close()
			fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
			sc := bufio.NewScanner(peer)
			for sc.Scan() {
				tag, cmd, _ := strings.Cut(sc.Text(), " ")
				if strings.HasPrefix(cmd, "EXAMINE ") {
					fmt.Fprint(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 1] ok\r\n")
				}
				fmt.Fprintf(peer, "%s OK done\r\n", tag)
			}
		}()
		c := imapclient.New(client, nil)
		return c, c.WaitGreeting()
	}

	s := NewIMAP(host, IMAPLimits{})
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	_, err = s.ListMessages(ctx, ListOptions{AccountID: a.ID, Mailbox: "INBOX", Query: "from:alice@example.com"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ListMessages err = %v, want context.DeadlineExceeded", err)
	}
	select {
	case <-rawReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("GmailSearch never issued UID SEARCH")
	}
	select {
	case <-rawClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("GmailSearch raw connection stayed open past operation deadline")
	}
	if host.cached.client != nil {
		host.cached.client.Close()
	}
	imapWG.Wait()
}

func TestPickFeishuServersCancelsLosingProbe(t *testing.T) {
	wantHost := FeishuServers()[1].IMAPHost
	a := &MailAccount{Email: "me@example.com", Provider: ProviderFeishu, Password: "pw"}
	loserCanceled := make(chan struct{})
	loserStarted := make(chan struct{})
	err := pickFeishuServers(t.Context(), a, func(ctx context.Context, cand *MailAccount) error {
		if cand.IMAPHost == wantHost {
			<-loserStarted
			return nil
		}
		close(loserStarted)
		<-ctx.Done()
		close(loserCanceled)
		return ctx.Err()
	})
	if err != nil {
		t.Fatalf("pickFeishuServers: %v", err)
	}
	if a.IMAPHost != wantHost {
		t.Fatalf("picked host = %q, want %q", a.IMAPHost, wantHost)
	}
	select {
	case <-loserCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("winning Feishu probe did not cancel the losing sibling probe")
	}
}

func TestCrossAccountListAndSnapshotDeterministicOrder(t *testing.T) {
	accts := Accounts{
		"acc_d": {ID: "acc_d", Email: "d@example.com", Provider: ProviderIMAP},
		"acc_b": {ID: "acc_b", Email: "b@example.com", Provider: ProviderIMAP},
		"acc_a": {ID: "acc_a", Email: "a@example.com", Provider: ProviderIMAP},
		"acc_c": {ID: "acc_c", Email: "c@example.com", Provider: ProviderIMAP},
	}
	wantIDs := []MailAccountID{"acc_a", "acc_b", "acc_c", "acc_d"}
	for range 30 {
		snap := accts.Snapshot()
		got := make([]MailAccountID, len(snap))
		for i, a := range snap {
			got[i] = a.ID
		}
		if !slices.Equal(got, wantIDs) {
			t.Fatalf("Snapshot order = %v, want %v", got, wantIDs)
		}
	}

	// Cross-account ListMessages with identical Date and UID across accounts must tie-break deterministically.
	host := &multiAccountOrderHost{accts: accts}
	s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: 100 * time.Millisecond})
	defer host.closeAll()

	for range 20 {
		res, err := s.ListMessages(t.Context(), ListOptions{Limit: 2})
		if err != nil {
			t.Fatalf("ListMessages: %v", err)
		}
		if len(res.Messages) != 2 || res.Messages[0].AccountID != "acc_a" || res.Messages[1].AccountID != "acc_b" || !res.HasMore {
			t.Fatalf("cross-account deterministic order failed: %+v", res.Messages)
		}
	}
}

type multiAccountOrderHost struct {
	accts  Accounts
	mu     sync.Mutex
	gates  map[string]AccountLock
	grants map[string]*Grant
	conns  map[string]Session
	wg     sync.WaitGroup
}

func (h *multiAccountOrderHost) Account(id string) (*MailAccount, error) {
	a, ok := h.accts[id]
	if !ok {
		return nil, errors.New("unknown")
	}
	return CloneAccount(a), nil
}
func (h *multiAccountOrderHost) Accounts() []*MailAccount { return h.accts.Snapshot() }
func (h *multiAccountOrderHost) Grant(a *MailAccount) (*Grant, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.grants == nil {
		h.grants = make(map[string]*Grant)
	}
	g := h.grants[a.ID.String()]
	if g == nil {
		g = NewGrant(a)
		h.grants[a.ID.String()] = g
	}
	return g, g.Check()
}
func (h *multiAccountOrderHost) RecordLogin(*MailAccount, *Grant, error) bool { return false }
func (h *multiAccountOrderHost) Dial(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
	client, peer := net.Pipe()
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		defer peer.Close()
		fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		sc := bufio.NewScanner(peer)
		for sc.Scan() {
			line := sc.Text()
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			switch fields[1] {
			case "EXAMINE":
				fmt.Fprint(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 1] ok\r\n")
			case "UID":
				switch fields[2] {
				case "SEARCH":
					fmt.Fprint(peer, "* SEARCH 1\r\n")
				case "FETCH":
					fmt.Fprint(peer, "* 1 FETCH (UID 1 FLAGS () INTERNALDATE \"02-Jan-2026 10:00:00 +0000\" ENVELOPE (\"02 Jan 2026 10:00:00 +0000\" \"Same\" ((\"Sender\" NIL \"s\" \"example.com\")) NIL NIL ((\"Me\" NIL \"m\" \"example.com\")) NIL NIL NIL \"<m@example.com>\"))\r\n")
				}
			}
			fmt.Fprintf(peer, "%s OK done\r\n", fields[0])
		}
	}()
	c := imapclient.New(client, nil)
	return c, c.WaitGreeting()
}
func (h *multiAccountOrderHost) DialTCP(context.Context, *MailAccount, string) (net.Conn, error) {
	return nil, errors.New("not implemented")
}
func (h *multiAccountOrderHost) Authorize(context.Context, *MailAccount) (string, error) {
	return "", nil
}
func (h *multiAccountOrderHost) Turn(id string) AccountLock {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.gates == nil {
		h.gates = make(map[string]AccountLock)
	}
	l := h.gates[id]
	if l == nil {
		l = make(AccountLock, 1)
		h.gates[id] = l
	}
	return l
}
func (h *multiAccountOrderHost) UpdateSession(id string, fn func(*Session)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns == nil {
		h.conns = make(map[string]Session)
	}
	s := h.conns[id]
	fn(&s)
	h.conns[id] = s
}
func (h *multiAccountOrderHost) Logf(string, ...any) {}
func (h *multiAccountOrderHost) Now() time.Time      { return time.Unix(1800000000, 0) }
func (h *multiAccountOrderHost) closeAll() {
	h.mu.Lock()
	conns := h.conns
	h.conns = nil
	h.mu.Unlock()
	for _, s := range conns {
		if s.client != nil {
			s.client.Close()
		}
	}
	h.wg.Wait()
}
