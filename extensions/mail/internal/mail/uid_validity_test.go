package mail

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/nwverse/persona-extensions/extensions/mail/internal/mail/internal/wire"
)

func TestIMAPUIDValidityGuardsAndCompatibility(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	a := &MailAccount{
		ID:           "validity-guard",
		Email:        "me@example.com",
		Username:     "me",
		Password:     "pw",
		IMAPHost:     "example.test",
		IMAPPort:     143,
		IMAPSecurity: "none",
	}

	const rawWithAttach = "From: alice@example.com\r\n" +
		"To: me@example.com\r\n" +
		"Subject: Generation Check\r\n" +
		"Date: Mon, 02 Jan 2006 15:04:05 -0700\r\n" +
		"Message-Id: <gen@example.com>\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=\"b42\"\r\n" +
		"\r\n" +
		"--b42\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		"hello body\r\n" +
		"--b42\r\n" +
		"Content-Type: text/plain; name=\"doc.txt\"\r\n" +
		"Content-Disposition: attachment; filename=\"doc.txt\"\r\n" +
		"\r\n" +
		"doc-payload\r\n" +
		"--b42--\r\n"

	var (
		currentValidity     atomic.Uint32
		dropAfterSelectOnce atomic.Bool
		dials               atomic.Int32
		fetchCount          atomic.Int32
		storeCount          atomic.Int32
		wg                  sync.WaitGroup
	)
	currentValidity.Store(77)

	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		dials.Add(1)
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
				case "LOGIN", "LIST":
				case "EXAMINE", "SELECT":
					v := currentValidity.Load()
					fmt.Fprintf(peer, "* 1 EXISTS\r\n")
					if v != 0 {
						fmt.Fprintf(peer, "* OK [UIDVALIDITY %d] ok\r\n", v)
					}
					if dropAfterSelectOnce.CompareAndSwap(true, false) {
						fmt.Fprintf(peer, "%s OK done\r\n* BYE closing\r\n", fields[0])
						return
					}
				case "UID":
					if len(fields) >= 3 && fields[2] == "FETCH" {
						fetchCount.Add(1)
						if strings.Contains(line, "BODY.PEEK") {
							fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d FLAGS () BODY[] {%d}\r\n%s)\r\n",
								len(rawWithAttach), len(rawWithAttach), rawWithAttach)
						} else {
							fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d)\r\n", len(rawWithAttach))
						}
					} else if len(fields) >= 3 && fields[2] == "STORE" {
						storeCount.Add(1)
					} else {
						t.Errorf("unexpected UID command: %q", line)
						return
					}
				default:
					t.Errorf("unexpected IMAP command: %q", line)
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
	s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
	t.Cleanup(func() {
		if host.cached.client != nil {
			host.cached.client.Close()
		}
		wg.Wait()
	})

	// Discover the deterministic attachment ID via an omitted (0) uid_validity read.
	msg, err := s.GetMessage(ctx, "validity-guard", 1, "INBOX", 0)
	if err != nil {
		t.Fatalf("GetMessage(validity=0): %v", err)
	}
	if len(msg.Attachments) != 1 {
		t.Fatalf("attachments = %+v, want 1", msg.Attachments)
	}
	attID := msg.Attachments[0].ID.String()

	assertConflict := func(t *testing.T, op string, err error, wantExpected, wantActual uint32) {
		t.Helper()
		if !errors.Is(err, ErrUIDValidityChanged) {
			t.Fatalf("%s err = %v, want ErrUIDValidityChanged", op, err)
		}
		var ve *UIDValidityError
		if !errors.As(err, &ve) || ve.Code() != "mail_uid_validity_changed" || ve.HTTPStatus() != http.StatusConflict ||
			ve.Expected != wantExpected || ve.Actual != wantActual {
			t.Fatalf("%s structured error = %#v, want expected=%d actual=%d 409", op, ve, wantExpected, wantActual)
		}
		var unreachable *UnreachableError
		if errors.As(err, &unreachable) {
			t.Fatalf("%s wrapped as UnreachableError: %v", op, err)
		}
	}

	// 1. Mismatched GetMessage must fail right after SELECT without issuing any FETCH.
	fetchesBefore := fetchCount.Load()
	if _, err := s.GetMessage(ctx, "validity-guard", 1, "INBOX", 76); err == nil {
		t.Fatal("GetMessage(stale validity) unexpectedly succeeded")
	} else {
		assertConflict(t, "GetMessage", err, 76, 77)
	}
	if fetchCount.Load() != fetchesBefore {
		t.Fatalf("GetMessage(stale) sent %d FETCH commands, want 0", fetchCount.Load()-fetchesBefore)
	}

	// 2. Mismatched SetFlags must fail right after SELECT without issuing any UID STORE.
	yes := true
	storesBefore := storeCount.Load()
	if err := s.SetFlags(ctx, "validity-guard", 1, SetFlagsRequest{Mailbox: "INBOX", UIDValidity: 76, Seen: &yes}); err == nil {
		t.Fatal("SetFlags(stale validity) unexpectedly succeeded")
	} else {
		assertConflict(t, "SetFlags", err, 76, 77)
	}
	if storeCount.Load() != storesBefore {
		t.Fatalf("SetFlags(stale) sent %d STORE commands, want 0", storeCount.Load()-storesBefore)
	}

	// 3. Mismatched FetchAttachmentWithValidity must fail right after SELECT without fetching body.
	fetchesBefore = fetchCount.Load()
	if _, data, err := s.FetchAttachmentWithValidity(ctx, "validity-guard", 1, "INBOX", 76, attID, MaxAttachmentBytes); err == nil || data != nil {
		t.Fatalf("FetchAttachmentWithValidity(stale) = data:%q err:%v, want conflict", data, err)
	} else {
		assertConflict(t, "FetchAttachmentWithValidity", err, 76, 77)
	}
	if fetchCount.Load() != fetchesBefore {
		t.Fatalf("FetchAttachmentWithValidity(stale) sent %d FETCH commands, want 0", fetchCount.Load()-fetchesBefore)
	}

	// 4. Matching uid_validity succeeds (including MaxUint32 boundary) across all operations.
	currentValidity.Store(math.MaxUint32)
	if got, err := s.GetMessage(ctx, "validity-guard", 1, "INBOX", math.MaxUint32); err != nil || got.Text != "hello body" {
		t.Fatalf("GetMessage(MaxUint32) = %+v, %v", got, err)
	}
	if err := s.SetFlags(ctx, "validity-guard", 1, SetFlagsRequest{Mailbox: "INBOX", UIDValidity: math.MaxUint32, Seen: &yes}); err != nil {
		t.Fatalf("SetFlags(MaxUint32): %v", err)
	}
	if storeCount.Load() != storesBefore+1 {
		t.Fatalf("SetFlags(MaxUint32) sent %d STORE commands, want 1", storeCount.Load()-storesBefore)
	}
	if _, data, err := s.FetchAttachmentWithValidity(ctx, "validity-guard", 1, "INBOX", math.MaxUint32, attID, MaxAttachmentBytes); err != nil || string(data) != "doc-payload" {
		t.Fatalf("FetchAttachmentWithValidity(MaxUint32) = %q, %v", data, err)
	}

	// 5. Omitted (0) uid_validity remains backward compatible for SetFlags and FetchAttachment.
	if err := s.SetFlags(ctx, "validity-guard", 1, SetFlagsRequest{Mailbox: "INBOX", Seen: &yes}); err != nil {
		t.Fatalf("SetFlags(omitted): %v", err)
	}
	if _, data, err := s.FetchAttachment(ctx, "validity-guard", 1, "INBOX", attID, MaxAttachmentBytes); err != nil || string(data) != "doc-payload" {
		t.Fatalf("FetchAttachment(omitted) = %q, %v", data, err)
	}

	// 6. Server omitting UIDVALIDITY (0) must fail when caller pins non-zero validity across
	// GetMessage, SetFlags, and FetchAttachmentWithValidity, while succeeding when caller passes 0.
	currentValidity.Store(0)
	fetchesBefore = fetchCount.Load()
	storesBefore = storeCount.Load()
	if _, err := s.GetMessage(ctx, "validity-guard", 1, "INBOX", 77); err == nil {
		t.Fatal("GetMessage(pinned validity against server 0) succeeded")
	} else {
		assertConflict(t, "GetMessage(server=0)", err, 77, 0)
	}
	if err := s.SetFlags(ctx, "validity-guard", 1, SetFlagsRequest{Mailbox: "INBOX", UIDValidity: 77, Seen: &yes}); err == nil {
		t.Fatal("SetFlags(pinned validity against server 0) succeeded")
	} else {
		assertConflict(t, "SetFlags(server=0)", err, 77, 0)
	}
	if _, _, err := s.FetchAttachmentWithValidity(ctx, "validity-guard", 1, "INBOX", 77, attID, MaxAttachmentBytes); err == nil {
		t.Fatal("FetchAttachmentWithValidity(pinned validity against server 0) succeeded")
	} else {
		assertConflict(t, "FetchAttachment(server=0)", err, 77, 0)
	}
	if fetchCount.Load() != fetchesBefore || storeCount.Load() != storesBefore {
		t.Fatalf("server=0 conflicts issued unexpected fetches=%d stores=%d", fetchCount.Load()-fetchesBefore, storeCount.Load()-storesBefore)
	}
	if got, err := s.GetMessage(ctx, "validity-guard", 1, "INBOX", 0); err != nil || got.Text != "hello body" {
		t.Fatalf("GetMessage(validity=0, server=0) = %+v, %v", got, err)
	}

	// 7. Deliver with stale attachment uid_validity aborts before SMTP; matching & omitted succeed.
	currentValidity.Store(88)
	var smtpCalls atomic.Int32
	makeDraft := func(validity uint32) Draft {
		return Draft{
			SendRequest: SendRequest{
				AccountID: "validity-guard",
				To:        []Address{{Email: "bob@example.com"}},
				Subject:   "Fwd",
				Text:      "attached",
			},
			Attachments: []wire.AttachmentRef{{
				AccountID:   "validity-guard",
				Mailbox:     "INBOX",
				UID:         1,
				UIDValidity: validity,
				ID:          MailAttachmentID(attID),
				Filename:    "doc.txt",
			}},
		}
	}
	fetchesBefore = fetchCount.Load()
	_, err = s.Deliver(ctx, makeDraft(77), func(context.Context, *MailAccount, []string, []byte) error {
		smtpCalls.Add(1)
		return nil
	})
	assertConflict(t, "Deliver(stale attachment)", err, 77, 88)
	if smtpCalls.Load() != 0 || fetchCount.Load() != fetchesBefore {
		t.Fatalf("Deliver(stale) smtpCalls=%d extraFetches=%d, want 0, 0", smtpCalls.Load(), fetchCount.Load()-fetchesBefore)
	}
	if _, err := s.Deliver(ctx, makeDraft(88), func(context.Context, *MailAccount, []string, []byte) error {
		smtpCalls.Add(1)
		return nil
	}); err != nil || smtpCalls.Load() != 1 {
		t.Fatalf("Deliver(matching attachment) err=%v smtpCalls=%d", err, smtpCalls.Load())
	}
	if _, err := s.Deliver(ctx, makeDraft(0), func(context.Context, *MailAccount, []string, []byte) error {
		smtpCalls.Add(1)
		return nil
	}); err != nil || smtpCalls.Load() != 2 {
		t.Fatalf("Deliver(omitted attachment) err=%v smtpCalls=%d", err, smtpCalls.Load())
	}

	// All operations so far must have reused the single healthy IMAP connection without reconnect churn.
	if got := dials.Load(); got != 1 {
		t.Fatalf("dials = %d, want 1 (UIDVALIDITY mismatches must leave cached connection healthy)", got)
	}

	// 8. Peer closing the connection right after returning a stale UIDVALIDITY must NOT retry
	// and must NOT mask the 409 conflict as UnreachableError; subsequent read reconnects cleanly.
	dropAfterSelectOnce.Store(true)
	if _, err := s.GetMessage(ctx, "validity-guard", 1, "INBOX", 77); err == nil {
		t.Fatal("GetMessage(stale + peer BYE) unexpectedly succeeded")
	} else {
		assertConflict(t, "GetMessage(stale + peer BYE)", err, 77, 88)
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("dials after stale+BYE = %d, want 1 (must not retry deterministic UIDVALIDITY conflict)", got)
	}
	if got, err := s.GetMessage(ctx, "validity-guard", 1, "INBOX", 88); err != nil || got.Text != "hello body" {
		t.Fatalf("follow-up GetMessage after dead-conn eviction = %+v, %v", got, err)
	}
}
