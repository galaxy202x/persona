package mail

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
)

func TestListOneSmallPageDoesNotPreallocateDoneUIDsForFullMailbox(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	const (
		totalUIDs = 200_000
		pageLimit = 5
	)

	a := &MailAccount{
		ID:           "list-page-alloc",
		Email:        "me@example.com",
		Username:     "me",
		Password:     "pw",
		IMAPHost:     "example.test",
		IMAPPort:     143,
		IMAPSecurity: "none",
	}

	var wg sync.WaitGroup
	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer peer.Close()
			fmt.Fprint(peer, "* OK [CAPABILITY IMAP4rev1 ESEARCH] ready\r\n")
			sc := bufio.NewScanner(peer)
			for sc.Scan() {
				line := sc.Text()
				fields := strings.Fields(line)
				if len(fields) < 2 {
					continue
				}
				switch fields[1] {
				case "CAPABILITY":
					fmt.Fprint(peer, "* CAPABILITY IMAP4rev1 ESEARCH\r\n")
				case "LOGIN":
				case "EXAMINE", "SELECT":
					fmt.Fprintf(peer, "* %d EXISTS\r\n* OK [UIDVALIDITY 41] ok\r\n", totalUIDs)
				case "UID":
					switch fields[2] {
					case "SEARCH":
						fmt.Fprintf(peer, "* ESEARCH (TAG %q) UID ALL 1:%d\r\n", fields[0], totalUIDs)
					case "FETCH":
						reqUIDs := parseTestUIDSet(fields[3])
						hdr := "Content-Type: text/plain\r\n\r\n"
						for _, u := range reqUIDs {
							snip := fmt.Sprintf("snip-%d", u)
							fmt.Fprintf(peer, `* %d FETCH (UID %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" "Msg %d" (("Bob" NIL "bob" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m%d@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s BODY[TEXT]<0> {%d}\r\n%s)\r\n", u, u, u, u, len(hdr), hdr, len(snip), snip)
						}
					}
				}
				if _, err := fmt.Fprintf(peer, "%s OK done\r\n", fields[0]); err != nil {
					return
				}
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

	// Warm up cached connection and any one-time MIME/snippet initializers, then
	// establish baseline allocation for searchUIDs alone (which includes go-imap's
	// UIDSet -> []imap.UID expansion) so the delta isolates listOne's own per-page
	// allocations across both normal and -race runs.
	if _, err := s.ListMessages(ctx, ListOptions{AccountID: a.ID, Mailbox: "INBOX", Limit: pageLimit}); err != nil {
		t.Fatalf("warmup ListMessages: %v", err)
	}
	c, err := s.GetConn(ctx, a)
	if err != nil {
		t.Fatalf("warmup GetConn: %v", err)
	}
	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatalf("warmup Select: %v", err)
	}
	runtime.GC()
	var searchBefore, searchAfter runtime.MemStats
	runtime.ReadMemStats(&searchBefore)
	found, err := s.searchUIDs(ctx, c, a, "INBOX", 0, "", pageLimit+1, time.Now())
	if err != nil || len(found.uids) != totalUIDs {
		t.Fatalf("baseline searchUIDs = len %d, err %v, want %d", len(found.uids), err, totalUIDs)
	}
	runtime.ReadMemStats(&searchAfter)
	searchAlloc := searchAfter.TotalAlloc - searchBefore.TotalAlloc

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	res, err := s.ListMessages(ctx, ListOptions{AccountID: a.ID, Mailbox: "INBOX", Limit: pageLimit})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}

	runtime.ReadMemStats(&after)
	listAlloc := after.TotalAlloc - before.TotalAlloc

	if len(res.Messages) != pageLimit || !res.HasMore || res.NextBeforeUID != totalUIDs-pageLimit+1 {
		t.Fatalf("ListMessages = len %d HasMore=%v NextBeforeUID=%d, want %d/true/%d",
			len(res.Messages), res.HasMore, res.NextBeforeUID, pageLimit, totalUIDs-pageLimit+1)
	}
	// Pre-allocating doneUIDs for all 200,000 search hits adds >2 MiB over
	// searchUIDs alone; sizing doneUIDs to the 5-UID page keeps overhead small.
	const maxExtraAlloc = 512 << 10
	if listAlloc > searchAlloc && listAlloc-searchAlloc > maxExtraAlloc {
		t.Fatalf("ListMessages(limit=%d on %d-UID mailbox) allocated %d extra bytes over searchUIDs (%d vs %d, cap %d); doneUIDs likely pre-allocated before pagination slicing",
			pageLimit, totalUIDs, listAlloc-searchAlloc, listAlloc, searchAlloc, maxExtraAlloc)
	}
}

func TestListOneStackedDisconnectBodyStructureAndPreviewOverflowsReachesSummaryOnly(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	a := &MailAccount{
		ID:           "stacked-fallbacks",
		Email:        "me@example.com",
		Username:     "me",
		Password:     "pw",
		IMAPHost:     "example.test",
		IMAPPort:     143,
		IMAPSecurity: "none",
	}

	var dials atomic.Int32
	var mu sync.Mutex
	var fetchLog []string
	var wg sync.WaitGroup
	chunk := make([]byte, 32<<10)

	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		n := dials.Add(1)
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
					fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 42] ok\r\n")
				case "UID":
					switch fields[2] {
					case "SEARCH":
						fmt.Fprint(peer, "* SEARCH 1 2\r\n")
					case "FETCH":
						reqUIDs := parseTestUIDSet(fields[3])
						hasBS := strings.Contains(line, "BODYSTRUCTURE")
						hasPeek := strings.Contains(line, "BODY.PEEK")
						mu.Lock()
						fetchLog = append(fetchLog, fmt.Sprintf("dial=%d uids=%v bs=%t peek=%t", n, reqUIDs, hasBS, hasPeek))
						mu.Unlock()
						switch n {
						case 1:
							// 1) Ordinary transport disconnect mid-fetch.
							return
						case 2:
							// 2) Malformed BODYSTRUCTURE triggers BodyStructure fallback.
							fmt.Fprint(peer, "* 2 FETCH (UID 2 BODYSTRUCTURE NIL)\r\n")
							return
						case 3:
							// 3) First preview section overflow isolates UID 2.
							fmt.Fprintf(peer, `* 2 FETCH (UID 2 FLAGS () BODY[TEXT]<0> {%d}`+"\r\n", 2<<20)
							_, _ = peer.Write(chunk)
							return
						case 4:
							// 4) UID 2 succeeds summary-only; UID 1 triggers second preview overflow -> page-wide summary-only.
							for _, u := range reqUIDs {
								if !hasPeek {
									fmt.Fprintf(peer, `* %d FETCH (UID %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:%02d -0700" "Msg %d" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<s%d@example.com>"))`+"\r\n", u, u, u, u, u)
									continue
								}
								fmt.Fprintf(peer, `* %d FETCH (UID %d FLAGS () BODY[TEXT]<0> {%d}`+"\r\n", u, u, 2<<20)
								_, _ = peer.Write(chunk)
								return
							}
						default:
							// 5) Final summary-only fallback request must execute and succeed.
							if hasBS || hasPeek {
								t.Errorf("final summary-only dial %d still requested stripped fields: %s", n, line)
							}
							for _, u := range reqUIDs {
								fmt.Fprintf(peer, `* %d FETCH (UID %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:%02d -0700" "Msg %d" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<s%d@example.com>"))`+"\r\n", u, u, u, u, u)
							}
						}
					}
				}
				if _, err := fmt.Fprintf(peer, "%s OK done\r\n", fields[0]); err != nil {
					return
				}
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

	res, err := s.ListMessages(ctx, ListOptions{AccountID: a.ID, Mailbox: "INBOX", Limit: 10})
	if err != nil {
		mu.Lock()
		logCopy := slices.Clone(fetchLog)
		mu.Unlock()
		t.Fatalf("ListMessages failed on stacked fallbacks: %v (dials=%d fetches=%v)", err, dials.Load(), logCopy)
	}
	if len(res.Messages) != 2 || res.Messages[0].UID != 2 || res.Messages[1].UID != 1 {
		t.Fatalf("messages = %+v, want [UID 2, UID 1]", res.Messages)
	}
	if got := dials.Load(); got != 5 {
		t.Fatalf("dials = %d, want 5", got)
	}
}

func TestListOneUIDValidityChangeRestoresPreviewFetchAfterPageWideDowngrade(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	a := &MailAccount{
		ID:           "uidvalidity-preview-reset",
		Email:        "me@example.com",
		Username:     "me",
		Password:     "pw",
		IMAPHost:     "example.test",
		IMAPPort:     143,
		IMAPSecurity: "none",
	}

	var dials atomic.Int32
	var dial3RequestedPeek atomic.Bool
	var wg sync.WaitGroup
	chunk := make([]byte, 32<<10)

	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		n := dials.Add(1)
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
					if n <= 2 {
						fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 100] ok\r\n")
					} else {
						fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 200] renumbered\r\n")
					}
				case "UID":
					switch fields[2] {
					case "SEARCH":
						if n <= 2 {
							fmt.Fprint(peer, "* SEARCH 1 2\r\n")
						} else {
							fmt.Fprint(peer, "* SEARCH 101 102\r\n")
						}
					case "FETCH":
						reqUIDs := parseTestUIDSet(fields[3])
						hasPeek := strings.Contains(line, "BODY.PEEK")
						if n <= 2 {
							for _, u := range reqUIDs {
								if !hasPeek {
									fmt.Fprintf(peer, `* %d FETCH (UID %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:%02d -0700" "Old %d" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<o%d@example.com>"))`+"\r\n", u, u, u, u, u)
									continue
								}
								fmt.Fprintf(peer, `* %d FETCH (UID %d FLAGS () BODY[TEXT]<0> {%d}`+"\r\n", u, u, 2<<20)
								_, _ = peer.Write(chunk)
								return
							}
						} else {
							if hasPeek {
								dial3RequestedPeek.Store(true)
							}
							hdr := "Content-Type: text/plain\r\n\r\n"
							for _, u := range reqUIDs {
								if hasPeek {
									snip := fmt.Sprintf("fresh-preview-%d", u)
									fmt.Fprintf(peer, `* %d FETCH (UID %d FLAGS () ENVELOPE ("Tue, 03 Jan 2006 15:04:%02d -0700" "Fresh %d" (("Bob" NIL "bob" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<f%d@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s BODY[TEXT]<0> {%d}\r\n%s)\r\n", u, u, u%60, u, u, len(hdr), hdr, len(snip), snip)
								} else {
									fmt.Fprintf(peer, `* %d FETCH (UID %d FLAGS () ENVELOPE ("Tue, 03 Jan 2006 15:04:%02d -0700" "Fresh %d" (("Bob" NIL "bob" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<f%d@example.com>"))`+"\r\n", u, u, u%60, u, u)
								}
							}
						}
					}
				}
				if _, err := fmt.Fprintf(peer, "%s OK done\r\n", fields[0]); err != nil {
					return
				}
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

	res, err := s.ListMessages(ctx, ListOptions{AccountID: a.ID, Mailbox: "INBOX", Limit: 10})
	if err != nil {
		t.Fatalf("ListMessages across UIDVALIDITY change: %v", err)
	}
	if res.UIDValidity != 200 {
		t.Fatalf("UIDValidity = %d, want 200", res.UIDValidity)
	}
	if !dial3RequestedPeek.Load() {
		t.Fatal("new UIDVALIDITY generation did not restore BODY.PEEK preview fetch after old-mailbox downgrade")
	}
	if len(res.Messages) != 2 || res.Messages[0].UID != 102 || res.Messages[1].UID != 101 {
		t.Fatalf("messages = %+v, want [102, 101]", res.Messages)
	}
	if res.Messages[0].Snippet != "fresh-preview-102" || res.Messages[1].Snippet != "fresh-preview-101" {
		t.Fatalf("snippets = [%q, %q], want fresh previews restored", res.Messages[0].Snippet, res.Messages[1].Snippet)
	}
}

func TestGetMessagePhase1UnexpectedLiteralDoesNotMisclassifySmallMailAsTooLarge(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	a := &MailAccount{
		ID:           "p1-probe-anomaly",
		Email:        "me@example.com",
		Username:     "me",
		Password:     "pw",
		IMAPHost:     "example.test",
		IMAPPort:     143,
		IMAPSecurity: "none",
	}

	var dials atomic.Int32
	var giantProbeBytes atomic.Int64
	var wg sync.WaitGroup
	chunk := make([]byte, 32<<10)
	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		n := dials.Add(1)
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
					fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 43] ok\r\n")
				case "UID":
					switch n {
					case 1:
						// Small 100-byte message with unexpected 8 KiB BODY[] literal (> 4 KiB probe cap, << 50 MiB).
						part := strings.Repeat("x", 8<<10)
						_, _ = fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE 100 BODY[] {%d}\r\n%s)\r\n", len(part), part)
						return
					case 2:
						// Genuinely oversized 60 MiB message whose probe ALSO includes an unexpected 8 KiB literal.
						part := strings.Repeat("y", 8<<10)
						_, _ = fmt.Fprintf(peer, "* 2 FETCH (UID 2 RFC822.SIZE %d BODY[] {%d}\r\n%s)\r\n", 60<<20, len(part), part)
						return
					case 3:
						// Omitted RFC822.SIZE with unexpected 8 KiB BINARY[] literal.
						part := strings.Repeat("b", 8<<10)
						_, _ = fmt.Fprintf(peer, "* 1 FETCH (UID 1 BINARY[] {%d}\r\n%s)\r\n", len(part), part)
						return
					default:
						// Small 100-byte message with unsolicited 60 MiB BODY[] literal in Phase 1 probe.
						_, _ = fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE 100 BODY[] {%d}\r\n", 60<<20)
						rem := 60 << 20
						for rem > 0 {
							w, werr := peer.Write(chunk[:min(len(chunk), rem)])
							giantProbeBytes.Add(int64(w))
							if werr != nil {
								return
							}
							rem -= w
						}
						return
					}
				}
				if _, err := fmt.Fprintf(peer, "%s OK done\r\n", fields[0]); err != nil {
					return
				}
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

	// 1) Small email with > 4 KiB unexpected BODY[] probe literal must return ErrUnexpectedFetchResponse, NOT ErrMessageTooLarge.
	_, err := s.GetMessage(ctx, a.ID.String(), 1, "INBOX", 0)
	if !errors.Is(err, ErrUnexpectedFetchResponse) {
		t.Fatalf("small email with 8 KiB unexpected Phase 1 literal err = %v, want ErrUnexpectedFetchResponse", err)
	}
	if errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("small email with 8 KiB unexpected Phase 1 literal misclassified as ErrMessageTooLarge: %v", err)
	}
	var unreachable *UnreachableError
	if errors.As(err, &unreachable) {
		t.Fatalf("unexpected Phase 1 literal masked as UnreachableError: %v", err)
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("dials after Phase 1 anomaly = %d, want 1", got)
	}

	// 2) Genuinely > 50 MiB email with unexpected Phase 1 literal MUST still report ErrMessageTooLarge.
	_, err = s.GetMessage(ctx, a.ID.String(), 2, "INBOX", 0)
	var tooLarge *MessageTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Size != 60<<20 || tooLarge.Limit != MaxMessageBytes {
		t.Fatalf("oversized email with unexpected Phase 1 literal err = %v (%#v), want MessageTooLargeError size=%d", err, tooLarge, 60<<20)
	}

	// 3) Omitted RFC822.SIZE with unexpected BINARY[] > 4 KiB returns ErrUnexpectedFetchResponse (not ErrMessageTooLarge).
	_, err = s.GetMessage(ctx, a.ID.String(), 1, "INBOX", 0)
	if !errors.Is(err, ErrUnexpectedFetchResponse) || errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("omitted size with unexpected BINARY[] err = %v, want ErrUnexpectedFetchResponse (not ErrMessageTooLarge)", err)
	}

	// 4) Small email with unsolicited 60 MiB BODY[] literal in Phase 1 aborts promptly as probe anomaly (not 413).
	_, err = s.GetMessage(ctx, a.ID.String(), 1, "INBOX", 0)
	if !errors.Is(err, ErrUnexpectedFetchResponse) || errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("small email with unsolicited 60 MiB probe literal err = %v, want ErrUnexpectedFetchResponse (not ErrMessageTooLarge)", err)
	}
	if got := giantProbeBytes.Load(); got > 512<<10 {
		t.Fatalf("giant unexpected Phase 1 literal transferred %d bytes, want <= 512 KiB", got)
	}
	if got := dials.Load(); got != 4 {
		t.Fatalf("dials = %d, want 4 (1 per call, no retries on probe anomaly or oversized mail)", got)
	}
	if host.cached.client != nil {
		t.Fatal("polluted connection remained cached after Phase 1 abort")
	}
}

func TestListOneRotatingUIDValidityAndOverflowsStopAtRetryCap(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	a := &MailAccount{
		ID:           "bounded-overflow-loop",
		Email:        "me@example.com",
		Username:     "me",
		Password:     "pw",
		IMAPHost:     "example.test",
		IMAPPort:     143,
		IMAPSecurity: "none",
	}

	var dials atomic.Int32
	var wg sync.WaitGroup
	chunk := make([]byte, 32<<10)

	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		n := dials.Add(1)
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
					// Misbehaving server rotates UIDVALIDITY on every reconnect.
					fmt.Fprintf(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY %d] rotated\r\n", 1000+n)
				case "UID":
					switch fields[2] {
					case "SEARCH":
						fmt.Fprint(peer, "* SEARCH 1\r\n")
					case "FETCH":
						fmt.Fprintf(peer, `* 1 FETCH (UID 1 FLAGS () BODY[TEXT]<0> {%d}`+"\r\n", 2<<20)
						_, _ = peer.Write(chunk)
						return
					}
				}
				if _, err := fmt.Fprintf(peer, "%s OK done\r\n", fields[0]); err != nil {
					return
				}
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

	_, err := s.ListMessages(ctx, ListOptions{AccountID: a.ID, Mailbox: "INBOX", Limit: 10})
	if !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("rotating UIDVALIDITY overflow loop err = %v, want ErrMessageTooLarge", err)
	}
	if got := dials.Load(); got != ConnTries+maxFallbackReconnects {
		t.Fatalf("dials = %d, want exact cap %d", got, ConnTries+maxFallbackReconnects)
	}
}

func TestGetMessagePhase1TruncatedUnexpectedLiteralRetriesCleanly(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	a := &MailAccount{
		ID:           "p1-trunc-retry",
		Email:        "me@example.com",
		Username:     "me",
		Password:     "pw",
		IMAPHost:     "example.test",
		IMAPPort:     143,
		IMAPSecurity: "none",
	}

	const smallRaw = "From: a@example.com\r\nTo: me@example.com\r\nSubject: Recovered\r\nDate: Mon, 02 Jan 2006 15:04:05 -0700\r\n\r\nrecovered body"
	var dials atomic.Int32
	var wg sync.WaitGroup
	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		n := dials.Add(1)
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
					fmt.Fprint(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 44] ok\r\n")
				case "UID":
					hasBody := strings.Contains(line, "BODY.PEEK")
					if n == 1 && !hasBody {
						// Small (<= 4 KiB) unexpected literal truncated mid-stream by a network drop.
						fmt.Fprint(peer, "* 1 FETCH (UID 1 RFC822.SIZE 100 BODY[] {512}\r\npartial")
						return
					}
					if !hasBody {
						fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d)\r\n", len(smallRaw))
					} else {
						fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d FLAGS () BODY[] {%d}\r\n%s)\r\n", len(smallRaw), len(smallRaw), smallRaw)
					}
				}
				if _, err := fmt.Fprintf(peer, "%s OK done\r\n", fields[0]); err != nil {
					return
				}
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

	msg, err := s.GetMessage(ctx, a.ID.String(), 1, "INBOX", 0)
	if err != nil || msg.Text != "recovered body" {
		t.Fatalf("GetMessage after Phase 1 truncated literal = %+v, %v", msg, err)
	}
	if got := dials.Load(); got != 2 {
		t.Fatalf("dials = %d, want 2", got)
	}
}
