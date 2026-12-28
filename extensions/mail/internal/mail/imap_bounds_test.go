package mail

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
)

func TestGetMessageRejectsOversizedRFC822SizeWithoutFetchingBody(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	a := &MailAccount{
		ID:           "size-precheck",
		Email:        "me@example.com",
		Username:     "me",
		Password:     "pw",
		IMAPHost:     "example.test",
		IMAPPort:     143,
		IMAPSecurity: "none",
	}

	const oversizedBytes = 60 << 20
	const smallRaw = "From: alice@example.com\r\nTo: me@example.com\r\nSubject: Small\r\nDate: Mon, 02 Jan 2006 15:04:05 -0700\r\n\r\nsmall body"

	var dials, bodyFetchesUID1 atomic.Int32
	var wg sync.WaitGroup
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
				case "LOGIN":
				case "EXAMINE", "SELECT":
					fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 9] ok\r\n")
				case "UID":
					if len(fields) >= 4 && fields[2] == "FETCH" {
						uid := fields[3]
						hasBody := strings.Contains(line, "BODY.PEEK")
						switch uid {
						case "1":
							if hasBody {
								bodyFetchesUID1.Add(1)
								fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d FLAGS () BODY[] {%d}\r\n%s)\r\n", oversizedBytes, len(smallRaw), smallRaw)
							} else {
								fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d)\r\n", oversizedBytes)
							}
						case "2":
							if hasBody {
								fmt.Fprintf(peer, "* 2 FETCH (UID 2 RFC822.SIZE %d FLAGS () BODY[] {%d}\r\n%s)\r\n", len(smallRaw), len(smallRaw), smallRaw)
							} else {
								fmt.Fprintf(peer, "* 2 FETCH (UID 2 RFC822.SIZE %d)\r\n", len(smallRaw))
							}
						}
					}
				default:
					t.Errorf("unexpected IMAP command %q", line)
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

	msg, err := s.GetMessage(ctx, "size-precheck", 1, "INBOX", 0)
	if err == nil {
		t.Fatalf("GetMessage(oversized uid 1) succeeded with %+v, want too-large error", msg)
	}
	if !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("GetMessage(oversized uid 1) err = %v, want ErrMessageTooLarge", err)
	}
	var tooLarge *MessageTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Size != oversizedBytes || tooLarge.Limit != MaxMessageBytes ||
		tooLarge.Code() != "mail_message_too_large" || tooLarge.HTTPStatus() != http.StatusRequestEntityTooLarge {
		t.Fatalf("structured error = %#v, want size=%d limit=%d 413", tooLarge, oversizedBytes, MaxMessageBytes)
	}
	var unreachable *UnreachableError
	if errors.As(err, &unreachable) {
		t.Fatalf("GetMessage(oversized uid 1) wrapped as UnreachableError: %v", err)
	}
	if got := bodyFetchesUID1.Load(); got != 0 {
		t.Fatalf("oversized UID 1 triggered %d BODY.PEEK fetches, want 0", got)
	}

	// Follow-up read of a normal message must reuse the same clean connection.
	small, err := s.GetMessage(ctx, "size-precheck", 2, "INBOX", 0)
	if err != nil {
		t.Fatalf("GetMessage(small uid 2) after oversized rejection: %v", err)
	}
	if small.UID != 2 || small.Text != "small body" {
		t.Fatalf("GetMessage(small uid 2) = %+v, want UID 2 small body", small)
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("dials = %d, want 1 (connection should stay reusable after RFC822.SIZE rejection)", got)
	}
}

func TestGetMessageAbortsLyingRFC822SizeStreamAndDiscardsConn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	a := &MailAccount{
		ID:           "lying-size",
		Email:        "me@example.com",
		Username:     "me",
		Password:     "pw",
		IMAPHost:     "example.test",
		IMAPPort:     143,
		IMAPSecurity: "none",
	}

	const literalBytes = 52 << 20
	const smallRaw = "From: bob@example.com\r\nTo: me@example.com\r\nSubject: Clean\r\nDate: Mon, 02 Jan 2006 15:04:05 -0700\r\n\r\nclean body"

	var dials atomic.Int32
	var bytesWritten atomic.Int64
	var wg sync.WaitGroup
	chunk := make([]byte, 32<<10)
	for i := range chunk {
		chunk[i] = 'x'
	}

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
				case "LOGIN":
				case "EXAMINE", "SELECT":
					fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 11] ok\r\n")
				case "UID":
					if len(fields) >= 4 && fields[2] == "FETCH" {
						uid := fields[3]
						hasBody := strings.Contains(line, "BODY.PEEK")
						switch uid {
						case "1":
							if !hasBody {
								// Server lies about RFC822.SIZE.
								fmt.Fprint(peer, "* 1 FETCH (UID 1 RFC822.SIZE 100)\r\n")
							} else {
								header := "From: liar@example.com\r\nSubject: Huge\r\nContent-Type: text/plain\r\n\r\n"
								fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE 100 FLAGS () BODY[] {%d}\r\n%s", literalBytes, header)
								rem := literalBytes - len(header)
								for rem > 0 {
									n := min(len(chunk), rem)
									w, err := peer.Write(chunk[:n])
									bytesWritten.Add(int64(w))
									if err != nil {
										return
									}
									rem -= w
								}
								if _, err := io.WriteString(peer, ")\r\n"); err != nil {
									return
								}
							}
						case "2":
							if !hasBody {
								fmt.Fprintf(peer, "* 2 FETCH (UID 2 RFC822.SIZE %d)\r\n", len(smallRaw))
							} else {
								fmt.Fprintf(peer, "* 2 FETCH (UID 2 RFC822.SIZE %d FLAGS () BODY[] {%d}\r\n%s)\r\n", len(smallRaw), len(smallRaw), smallRaw)
							}
						}
					}
				default:
					t.Errorf("unexpected IMAP command %q", line)
					return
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

	_, err := s.GetMessage(ctx, "lying-size", 1, "INBOX", 0)
	if !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("GetMessage(lying size uid 1) err = %v, want ErrMessageTooLarge", err)
	}
	var unreachable *UnreachableError
	if errors.As(err, &unreachable) {
		t.Fatalf("GetMessage(lying size uid 1) wrapped as UnreachableError: %v", err)
	}
	if got := bytesWritten.Load(); got > 512<<10 {
		t.Fatalf("streamed %d bytes before aborting oversized literal, want <= 512 KiB", got)
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("dials after oversized abort = %d, want 1 (must not retry oversized message)", got)
	}
	if host.cached.client != nil {
		t.Fatal("polluted connection remained cached after oversized abort")
	}

	// Subsequent read must open a clean replacement connection and succeed.
	small, err := s.GetMessage(ctx, "lying-size", 2, "INBOX", 0)
	if err != nil {
		t.Fatalf("GetMessage(uid 2) on fresh connection: %v", err)
	}
	if small.UID != 2 || small.Text != "clean body" {
		t.Fatalf("GetMessage(uid 2) = %+v, want UID 2 clean body", small)
	}
	if got := dials.Load(); got != 2 {
		t.Fatalf("dials after clean follow-up = %d, want 2", got)
	}
}

func TestGetMessageBoundaryMultiSectionAndTransportError(t *testing.T) {
	const limit = 8 << 10
	const header = "From: a@example.com\r\nSubject: Edge\r\n\r\n"
	exactRaw := header + strings.Repeat("a", limit-len(header))
	overByOneRaw := exactRaw + "b"
	halfPart := header + strings.Repeat("m", (5<<10)-len(header))
	smallRaw := header + "ok"

	t.Run("exact boundary succeeds and limit+1 aborts without retry", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		a := &MailAccount{ID: "bound", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
		var dials atomic.Int32
		var wg sync.WaitGroup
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
					case "LOGIN":
					case "EXAMINE", "SELECT":
						fmt.Fprint(peer, "* 3 EXISTS\r\n* OK [UIDVALIDITY 1] ok\r\n")
					case "UID":
						uid := fields[3]
						hasBody := strings.Contains(line, "BODY.PEEK")
						switch uid {
						case "1": // exact limit
							if !hasBody {
								fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d)\r\n", len(exactRaw))
							} else {
								fmt.Fprintf(peer, "* 1 FETCH (UID 1 FLAGS () BODY[] {%d}\r\n%s)\r\n", len(exactRaw), exactRaw)
							}
						case "2": // omitted RFC822.SIZE, literal is limit+1
							if !hasBody {
								fmt.Fprint(peer, "* 2 FETCH (UID 2)\r\n")
							} else {
								fmt.Fprintf(peer, "* 2 FETCH (UID 2 FLAGS () BODY[] {%d}\r\n%s)\r\n", len(overByOneRaw), overByOneRaw)
							}
						case "3": // omitted RFC822.SIZE, two 5 KiB sections sum > 8 KiB
							if !hasBody {
								fmt.Fprint(peer, "* 3 FETCH (UID 3)\r\n")
							} else {
								fmt.Fprintf(peer, "* 3 FETCH (UID 3 FLAGS () BODY[] {%d}\r\n%s BODY[TEXT] {%d}\r\n%s)\r\n",
									len(halfPart), halfPart, len(halfPart), halfPart)
							}
						case "4": // small follow-up
							if !hasBody {
								fmt.Fprintf(peer, "* 4 FETCH (UID 4 RFC822.SIZE %d)\r\n", len(smallRaw))
							} else {
								fmt.Fprintf(peer, "* 4 FETCH (UID 4 FLAGS () BODY[] {%d}\r\n%s)\r\n", len(smallRaw), smallRaw)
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
		s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second, MaxMessageBytes: limit})
		t.Cleanup(func() {
			if host.cached.client != nil {
				host.cached.client.Close()
			}
			wg.Wait()
		})

		msg, err := s.GetMessage(ctx, "bound", 1, "INBOX", 0)
		if err != nil || len(msg.Text) != limit-len(header) {
			t.Fatalf("exact boundary GetMessage(1) = %v, textLen=%d", err, len(msg.Text))
		}
		if _, err := s.GetMessage(ctx, "bound", 2, "INBOX", 0); !errors.Is(err, ErrMessageTooLarge) {
			t.Fatalf("limit+1 GetMessage(2) = %v, want ErrMessageTooLarge", err)
		}
		if _, err := s.GetMessage(ctx, "bound", 3, "INBOX", 0); !errors.Is(err, ErrMessageTooLarge) {
			t.Fatalf("multi-section GetMessage(3) = %v, want ErrMessageTooLarge", err)
		}
		okMsg, err := s.GetMessage(ctx, "bound", 4, "INBOX", 0)
		if err != nil || okMsg.Text != "ok" {
			t.Fatalf("follow-up GetMessage(4) = %+v, %v", okMsg, err)
		}
		// Dial 1: UID 1 + UID 2 (discarded); Dial 2: UID 3 (discarded); Dial 3: UID 4.
		if got := dials.Load(); got != 3 {
			t.Fatalf("dials = %d, want 3", got)
		}
	})

	t.Run("mid-literal disconnect waits for reader close and retries cleanly", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		a := &MailAccount{ID: "drop", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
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
						fmt.Fprint(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 1] ok\r\n")
					case "UID":
						hasBody := strings.Contains(line, "BODY.PEEK")
						if !hasBody {
							fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d)\r\n", len(smallRaw))
						} else if n == 1 {
							// Drop the connection halfway through a valid-sized literal.
							fmt.Fprintf(peer, "* 1 FETCH (UID 1 FLAGS () BODY[] {%d}\r\n%s", len(smallRaw)+50, header)
							return
						} else {
							fmt.Fprintf(peer, "* 1 FETCH (UID 1 FLAGS () BODY[] {%d}\r\n%s)\r\n", len(smallRaw), smallRaw)
						}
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

		msg, err := s.GetMessage(ctx, "drop", 1, "INBOX", 0)
		if err != nil || msg.Text != "ok" {
			t.Fatalf("GetMessage after mid-literal drop = %+v, %v", msg, err)
		}
		if got := dials.Load(); got != 2 {
			t.Fatalf("dials = %d, want 2", got)
		}
	})

	t.Run("phase 1 unexpected giant or cumulative literals abort cleanly", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		a := &MailAccount{ID: "p1-lit", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
		var bytesSent atomic.Int64
		var dials atomic.Int32
		var wg sync.WaitGroup
		chunk := make([]byte, 8<<10)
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
						fmt.Fprint(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 1] ok\r\n")
					case "UID":
						if n == 1 {
							fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE 100 BODY[] {%d}\r\n", 4<<20)
							rem := 4 << 20
							for rem > 0 {
								w, err := peer.Write(chunk[:min(len(chunk), rem)])
								bytesSent.Add(int64(w))
								if err != nil {
									return
								}
								rem -= w
							}
							return
						}
						// Two 3 KiB unexpected literals exceed the 4 KiB cumulative Phase 1 cap.
						part := strings.Repeat("u", 3<<10)
						_, _ = fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE 100 BODY[] {%d}\r\n%s BODY[TEXT] {%d}\r\n%s)\r\n", len(part), part, len(part), part)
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

		_, err := s.GetMessage(ctx, "p1-lit", 1, "INBOX", 0)
		if !errors.Is(err, ErrUnexpectedFetchResponse) {
			t.Fatalf("Phase 1 giant literal err = %v, want ErrUnexpectedFetchResponse", err)
		}
		if errors.Is(err, ErrMessageTooLarge) {
			t.Fatalf("Phase 1 giant literal on small email misclassified as ErrMessageTooLarge: %v", err)
		}
		var unreachable *UnreachableError
		if errors.As(err, &unreachable) {
			t.Fatalf("Phase 1 giant literal masked as UnreachableError: %v", err)
		}
		if got := dials.Load(); got != 1 {
			t.Fatalf("Phase 1 giant literal dials = %d, want 1", got)
		}
		if got := bytesSent.Load(); got > 512<<10 {
			t.Fatalf("Phase 1 transferred %d bytes, want <= 512 KiB", got)
		}
		// Second call exercises cumulative Phase 1 cap across two 3 KiB unexpected literals.
		_, err = s.GetMessage(ctx, "p1-lit", 1, "INBOX", 0)
		if !errors.Is(err, ErrUnexpectedFetchResponse) {
			t.Fatalf("Phase 1 cumulative unexpected literals err = %v, want ErrUnexpectedFetchResponse", err)
		}
		if errors.Is(err, ErrMessageTooLarge) {
			t.Fatalf("Phase 1 cumulative unexpected literals misclassified as ErrMessageTooLarge: %v", err)
		}
		if got := dials.Load(); got != 2 {
			t.Fatalf("Phase 1 cumulative dials = %d, want 2", got)
		}
		if host.cached.client != nil {
			t.Fatal("polluted connection remained cached after Phase 1 abort")
		}
	})
}

type fastCloseSpyConn struct {
	net.Conn
	streaming             *atomic.Bool
	writesDuringStream    *atomic.Int32
	deadlinesDuringStream *atomic.Int32
	closeOnce             sync.Once
	closed                chan struct{}
}

func (c *fastCloseSpyConn) Write(p []byte) (int, error) {
	if c.streaming.Load() {
		c.writesDuringStream.Add(1)
	}
	return c.Conn.Write(p)
}

func (c *fastCloseSpyConn) SetWriteDeadline(t time.Time) error {
	if c.streaming.Load() && !t.IsZero() {
		c.deadlinesDuringStream.Add(1)
	}
	return c.Conn.SetWriteDeadline(t)
}

func (c *fastCloseSpyConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func TestAbortFetchOverTLSClosesImmediatelyWithoutCloseNotifyStall(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "example.test"},
		DNSNames:     []string{"example.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	srvTLS := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	cliTLS := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: "example.test", RootCAs: roots}

	// Peer stops reading while streaming an oversized literal over TLS.
	// fastCloseTLSConn must close the raw transport directly without calling
	// tls.Conn.closeNotify() (which would set a write deadline and write an alert).
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	a := &MailAccount{ID: "tls-abort", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 993, IMAPSecurity: "tls"}
	var wg sync.WaitGroup
	var bytesWritten atomic.Int64
	var streaming atomic.Bool
	var writesDuringStream, deadlinesDuringStream atomic.Int32
	rawClosed := make(chan struct{})
	peerDone := make(chan struct{})
	chunk := make([]byte, 32<<10)
	host := newReaderHost(t, a)
	host.dial = func(ctx context.Context, _ *MailAccount) (*imapclient.Client, error) {
		rawClient, rawPeer := net.Pipe()
		spy := &fastCloseSpyConn{
			Conn:                  rawClient,
			streaming:             &streaming,
			writesDuringStream:    &writesDuringStream,
			deadlinesDuringStream: &deadlinesDuringStream,
			closed:                rawClosed,
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(peerDone)
			defer rawPeer.Close()
			tlsPeer := tls.Server(rawPeer, srvTLS)
			if err := tlsPeer.HandshakeContext(ctx); err != nil {
				return
			}
			fmt.Fprint(tlsPeer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
			sc := bufio.NewScanner(tlsPeer)
			for sc.Scan() {
				line := sc.Text()
				fields := strings.Fields(line)
				if len(fields) < 2 {
					continue
				}
				switch fields[1] {
				case "EXAMINE", "SELECT":
					fmt.Fprint(tlsPeer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 1] ok\r\n")
				case "UID":
					if !strings.Contains(line, "BODY.PEEK") {
						fmt.Fprint(tlsPeer, "* 1 FETCH (UID 1 RFC822.SIZE 100)\r\n")
					} else {
						// Stream 52 MiB without reading client writes; any closeNotify write
						// on the client side would register on fastCloseSpyConn and block.
						streaming.Store(true)
						fmt.Fprintf(tlsPeer, "* 1 FETCH (UID 1 FLAGS () BODY[] {%d}\r\n", 52<<20)
						rem := 52 << 20
						for rem > 0 {
							w, werr := tlsPeer.Write(chunk[:min(len(chunk), rem)])
							bytesWritten.Add(int64(w))
							if werr != nil {
								return
							}
							rem -= w
						}
						return
					}
				}
				if _, err := fmt.Fprintf(tlsPeer, "%s OK done\r\n", fields[0]); err != nil {
					return
				}
			}
		}()
		tc := tls.Client(spy, cliTLS)
		if err := tc.HandshakeContext(ctx); err != nil {
			spy.Close()
			return nil, err
		}
		c := imapclient.New(&fastCloseTLSConn{Conn: tc, raw: spy}, nil)
		return c, c.WaitGreeting()
	}
	s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
	t.Cleanup(func() {
		if host.cached.client != nil {
			host.cached.client.Close()
		}
		wg.Wait()
	})

	_, err = s.GetMessage(ctx, "tls-abort", 1, "INBOX", 0)
	if !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("TLS GetMessage err = %v, want ErrMessageTooLarge", err)
	}
	select {
	case <-rawClosed:
	default:
		t.Fatal("raw transport was not closed before GetMessage returned")
	}
	if got := writesDuringStream.Load(); got != 0 {
		t.Fatalf("raw transport saw %d Write calls during TLS abort (closeNotify should be bypassed)", got)
	}
	if got := deadlinesDuringStream.Load(); got != 0 {
		t.Fatalf("raw transport saw %d SetWriteDeadline calls during TLS abort (closeNotify should be bypassed)", got)
	}
	select {
	case <-peerDone:
	case <-ctx.Done():
		t.Fatal("TLS peer goroutine did not unblock after fast close")
	}
	if got := bytesWritten.Load(); got > 512<<10 {
		t.Fatalf("TLS abort streamed %d bytes, want <= 512 KiB", got)
	}
	if host.cached.client != nil {
		t.Fatal("aborted TLS connection remained cached")
	}
}

func TestListOneBoundsOversizedHeaderAndFallsBack(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	a := &MailAccount{
		ID:           "list-header-cap",
		Email:        "me@example.com",
		Username:     "me",
		Password:     "pw",
		IMAPHost:     "example.test",
		IMAPPort:     143,
		IMAPSecurity: "none",
	}

	const hugeHeaderBytes = 4 << 20
	var dials atomic.Int32
	var headerBytesSent atomic.Int64
	var fetchMu sync.Mutex
	var recordedFetches []string
	var wg sync.WaitGroup
	chunk := make([]byte, 32<<10)
	for i := range chunk {
		chunk[i] = 'H'
	}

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
				case "LOGIN":
				case "EXAMINE", "SELECT":
					fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 15] ok\r\n")
				case "UID":
					switch fields[2] {
					case "SEARCH":
						fmt.Fprint(peer, "* SEARCH 1 2\r\n")
					case "FETCH":
						reqUIDs := parseTestUIDSet(fields[3])
						hasPeek := strings.Contains(line, "BODY.PEEK")
						fetchMu.Lock()
						recordedFetches = append(recordedFetches, fmt.Sprintf("%v peek=%t", reqUIDs, hasPeek))
						fetchMu.Unlock()
						// Reply strictly for the requested UIDs in descending order so UID 2
						// completes before UID 1 overflows when both are fetched together.
						replyUIDs := slices.Clone(reqUIDs)
						slices.Reverse(replyUIDs)
						for _, u := range replyUIDs {
							switch u {
							case 2:
								if hasPeek {
									fmt.Fprint(peer, `* 2 FETCH (UID 2 FLAGS () ENVELOPE ("Tue, 03 Jan 2006 15:04:05 -0700" "Healthy" (("Bob" NIL "bob" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<h@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {26}`+"\r\nContent-Type: text/plain\r\n BODY[TEXT]<0> {2}\r\nok)\r\n")
								} else {
									fmt.Fprint(peer, `* 2 FETCH (UID 2 FLAGS () ENVELOPE ("Tue, 03 Jan 2006 15:04:05 -0700" "Healthy" (("Bob" NIL "bob" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<h@example.com>"))`+"\r\n")
								}
							case 1:
								if hasPeek {
									prefix := "Content-Type: text/plain; x="
									fmt.Fprintf(peer, `* 1 FETCH (UID 1 FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" "Poison Header" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<p@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s", hugeHeaderBytes, prefix)
									rem := hugeHeaderBytes - len(prefix)
									for rem > 0 {
										n := min(len(chunk), rem)
										w, err := peer.Write(chunk[:n])
										headerBytesSent.Add(int64(w))
										if err != nil {
											return
										}
										rem -= w
									}
									if _, err := io.WriteString(peer, " BODY[TEXT]<0> {4}\r\nhola)\r\n"); err != nil {
										return
									}
								} else {
									fmt.Fprint(peer, `* 1 FETCH (UID 1 FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" "Poison Header" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<p@example.com>"))`+"\r\n")
								}
							}
						}
					}
				default:
					t.Errorf("unexpected IMAP command %q", line)
					return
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
		t.Fatalf("ListMessages with oversized header: %v", err)
	}
	if len(res.Messages) != 2 || res.Messages[0].UID != 2 || res.Messages[1].UID != 1 || res.Messages[1].Subject != "Poison Header" {
		t.Fatalf("ListMessages = %+v, want exactly 2 unique summaries [UID 2, UID 1]", res.Messages)
	}
	if res.Messages[0].Snippet != "ok" {
		t.Fatalf("healthy UID 2 snippet = %q, want %q", res.Messages[0].Snippet, "ok")
	}
	if res.Messages[1].Snippet != "" {
		t.Fatalf("poison UID 1 snippet = %q, want empty", res.Messages[1].Snippet)
	}
	if got := headerBytesSent.Load(); got > 512<<10 {
		t.Fatalf("listOne read %d bytes of oversized header, want <= 512 KiB", got)
	}
	if got := dials.Load(); got != 2 {
		t.Fatalf("dials = %d, want 2 (abort polluted conn + isolated fallback for UID 1)", got)
	}
	fetchMu.Lock()
	gotFetches := slices.Clone(recordedFetches)
	fetchMu.Unlock()
	wantFetches := []string{"[1 2] peek=true", "[1] peek=false"}
	if !slices.Equal(gotFetches, wantFetches) {
		t.Fatalf("fetches = %v, want %v (only poison UID 1 should retry without BODY.PEEK)", gotFetches, wantFetches)
	}
}

func TestListOneTruncatesModeratelyLargeHeaderSafely(t *testing.T) {
	for _, tc := range []struct {
		name        string
		header      string
		body        string
		wantSnippet string
	}{
		{
			name:        "multiline header truncated cleanly at line boundary",
			header:      "Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\nX-Pad: " + strings.Repeat("p", 24<<10) + "\r\n\r\n",
			body:        "hello preview world",
			wantSnippet: "hello preview world",
		},
		{
			name:        "single overlong header line preserves Key Value body lines",
			header:      "Content-Type: " + strings.Repeat("x", 24<<10) + "\r\n\r\n",
			body:        "Order: #1234\r\nStatus: Shipped",
			wantSnippet: "Order: #1234 Status: Shipped",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			a := &MailAccount{
				ID:           "list-header-trunc",
				Email:        "me@example.com",
				Username:     "me",
				Password:     "pw",
				IMAPHost:     "example.test",
				IMAPPort:     143,
				IMAPSecurity: "none",
			}

			var dials atomic.Int32
			var wg sync.WaitGroup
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
						case "LOGIN":
						case "EXAMINE", "SELECT":
							fmt.Fprint(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 16] ok\r\n")
						case "UID":
							switch fields[2] {
							case "SEARCH":
								fmt.Fprint(peer, "* SEARCH 1\r\n")
							case "FETCH":
								fmt.Fprintf(peer, `* 1 FETCH (UID 1 FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" "Mod Header" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s BODY[TEXT]<0> {%d}\r\n%s)\r\n", len(tc.header), tc.header, len(tc.body), tc.body)
							}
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

			res, err := s.ListMessages(ctx, ListOptions{AccountID: a.ID, Mailbox: "INBOX", Limit: 10})
			if err != nil {
				t.Fatalf("ListMessages: %v", err)
			}
			if len(res.Messages) != 1 || res.Messages[0].Snippet != tc.wantSnippet {
				t.Fatalf("summary = %+v, want snippet %q", res.Messages, tc.wantSnippet)
			}
			if got := dials.Load(); got != 1 {
				t.Fatalf("dials = %d, want 1", got)
			}
		})
	}
}

func TestListOneBodyStructureAndBodySectionFallbacksCompose(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &MailAccount{ID: "dual-fallback", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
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
					fmt.Fprint(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 17] ok\r\n")
				case "UID":
					switch fields[2] {
					case "SEARCH":
						fmt.Fprint(peer, "* SEARCH 1\r\n")
					case "FETCH":
						switch n {
						case 1:
							// Malformed BODYSTRUCTURE triggers BodyStructure fallback.
							fmt.Fprint(peer, "* 1 FETCH (UID 1 BODYSTRUCTURE NIL)\r\n")
							return
						case 2:
							// Oversized BODY[TEXT]<0> triggers BodySection fallback.
							fmt.Fprintf(peer, `* 1 FETCH (UID 1 FLAGS () BODY[TEXT]<0> {%d}`+"\r\n", 2<<20)
							_, _ = peer.Write(make([]byte, 8<<10))
							return
						default:
							if strings.Contains(line, "BODYSTRUCTURE") || strings.Contains(line, "BODY.PEEK") {
								t.Errorf("dial %d still requested stripped fields: %s", n, line)
							}
							fmt.Fprint(peer, `* 1 FETCH (UID 1 FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" "Survived Both" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<b@example.com>"))`+"\r\n")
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
		t.Fatalf("ListMessages dual fallback: %v", err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Subject != "Survived Both" {
		t.Fatalf("messages = %+v, want Survived Both", res.Messages)
	}
	if got := dials.Load(); got != 3 {
		t.Fatalf("dials = %d, want 3", got)
	}
}

func parseTestUIDSet(spec string) []uint32 {
	var out []uint32
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if loStr, hiStr, ok := strings.Cut(part, ":"); ok {
			var lo, hi uint32
			_, _ = fmt.Sscanf(loStr, "%d", &lo)
			_, _ = fmt.Sscanf(hiStr, "%d", &hi)
			if lo > hi {
				lo, hi = hi, lo
			}
			for u := lo; u <= hi; u++ {
				out = append(out, u)
			}
		} else {
			var u uint32
			_, _ = fmt.Sscanf(part, "%d", &u)
			if u > 0 {
				out = append(out, u)
			}
		}
	}
	return out
}

func TestListOneIsolatesPoisonUIDAcrossBatchesAndCapsGlobalOverflow(t *testing.T) {
	t.Run("single poison UID preserves snippets before, after, and in subsequent batches", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		a := &MailAccount{
			ID:           "list-isolate",
			Email:        "me@example.com",
			Username:     "me",
			Password:     "pw",
			IMAPHost:     "example.test",
			IMAPPort:     143,
			IMAPSecurity: "none",
		}
		const hugeHeaderBytes = 4 << 20
		var dials atomic.Int32
		var headerBytesSent atomic.Int64
		var fetchMu sync.Mutex
		var recordedFetches []string
		var wg sync.WaitGroup
		chunk := make([]byte, 32<<10)
		for i := range chunk {
			chunk[i] = 'Z'
		}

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
					case "LOGIN":
					case "EXAMINE", "SELECT":
						fmt.Fprint(peer, "* 6 EXISTS\r\n* OK [UIDVALIDITY 18] ok\r\n")
					case "UID":
						switch fields[2] {
						case "SEARCH":
							fmt.Fprint(peer, "* SEARCH 1 2 3 4 5 6\r\n")
						case "FETCH":
							reqUIDs := parseTestUIDSet(fields[3])
							hasPeek := strings.Contains(line, "BODY.PEEK")
							fetchMu.Lock()
							recordedFetches = append(recordedFetches, fmt.Sprintf("%v peek=%t", reqUIDs, hasPeek))
							fetchMu.Unlock()
							hdr := "Content-Type: text/plain\r\n\r\n"
							for _, u := range reqUIDs {
								if hasPeek && u == 5 {
									prefix := "Content-Type: text/plain; x="
									fmt.Fprintf(peer, `* 5 FETCH (UID 5 FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" "Poison 5" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m5@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s", hugeHeaderBytes, prefix)
									rem := hugeHeaderBytes - len(prefix)
									for rem > 0 {
										w, err := peer.Write(chunk[:min(len(chunk), rem)])
										headerBytesSent.Add(int64(w))
										if err != nil {
											return
										}
										rem -= w
									}
									if _, err := io.WriteString(peer, " BODY[TEXT]<0> {4}\r\nnoop)\r\n"); err != nil {
										return
									}
									continue
								}
								if hasPeek {
									snip := fmt.Sprintf("preview-%d", u)
									fmt.Fprintf(peer, `* %d FETCH (UID %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:%02d -0700" "Msg %d" (("Bob" NIL "bob" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m%d@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s BODY[TEXT]<0> {%d}\r\n%s)\r\n", u, u, u, u, u, len(hdr), hdr, len(snip), snip)
								} else {
									fmt.Fprintf(peer, `* %d FETCH (UID %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:%02d -0700" "Poison %d" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m%d@example.com>"))`+"\r\n", u, u, u, u, u)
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
		s := NewIMAP(host, IMAPLimits{
			MaxAge:      time.Hour,
			IdleTimeout: 10 * time.Minute,
			ProbeAfter:  time.Minute,
			ProbeWait:   time.Second,
			Fetch:       PageFetch{Batch: 3, Reserve: time.Second},
		})
		t.Cleanup(func() {
			if host.cached.client != nil {
				host.cached.client.Close()
			}
			wg.Wait()
		})

		res, err := s.ListMessages(ctx, ListOptions{AccountID: a.ID, Mailbox: "INBOX", Limit: 10})
		if err != nil {
			t.Fatalf("ListMessages: %v", err)
		}
		if len(res.Messages) != 6 {
			t.Fatalf("len(messages) = %d, want 6 (%+v)", len(res.Messages), res.Messages)
		}
		for i, wantUID := range []uint32{6, 5, 4, 3, 2, 1} {
			m := res.Messages[i]
			if m.UID != wantUID {
				t.Fatalf("messages[%d].UID = %d, want %d", i, m.UID, wantUID)
			}
			if wantUID == 5 {
				if m.Snippet != "" {
					t.Fatalf("poison UID 5 snippet = %q, want empty", m.Snippet)
				}
			} else if want := fmt.Sprintf("preview-%d", wantUID); m.Snippet != want {
				t.Fatalf("healthy UID %d snippet = %q, want %q", wantUID, m.Snippet, want)
			}
		}
		if got := dials.Load(); got != 2 {
			t.Fatalf("dials = %d, want 2", got)
		}
		if got := headerBytesSent.Load(); got > 512<<10 {
			t.Fatalf("transferred %d bytes for poison header, want <= 512 KiB", got)
		}
		fetchMu.Lock()
		gotFetches := slices.Clone(recordedFetches)
		fetchMu.Unlock()
		wantFetches := []string{"[4 5 6] peek=true", "[5] peek=false", "[6] peek=true", "[1 2 3] peek=true"}
		if !slices.Equal(gotFetches, wantFetches) {
			t.Fatalf("fetches = %v, want %v", gotFetches, wantFetches)
		}
	})

	t.Run("server ignoring Partial on every message falls back page-wide within retry budget", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		a := &MailAccount{
			ID:           "list-global-overflow",
			Email:        "me@example.com",
			Username:     "me",
			Password:     "pw",
			IMAPHost:     "example.test",
			IMAPPort:     143,
			IMAPSecurity: "none",
		}
		const hugeBodyBytes = 2 << 20
		var dials atomic.Int32
		var wg sync.WaitGroup
		chunk := make([]byte, 32<<10)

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
					case "LOGIN":
					case "EXAMINE", "SELECT":
						fmt.Fprint(peer, "* 4 EXISTS\r\n* OK [UIDVALIDITY 19] ok\r\n")
					case "UID":
						switch fields[2] {
						case "SEARCH":
							fmt.Fprint(peer, "* SEARCH 1 2 3 4\r\n")
						case "FETCH":
							reqUIDs := parseTestUIDSet(fields[3])
							hasPeek := strings.Contains(line, "BODY.PEEK")
							for _, u := range reqUIDs {
								if hasPeek {
									fmt.Fprintf(peer, `* %d FETCH (UID %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:%02d -0700" "Msg %d" (("Bob" NIL "bob" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<g%d@example.com>") BODY[TEXT]<0> {%d}`+"\r\n", u, u, u, u, u, hugeBodyBytes)
									rem := hugeBodyBytes
									for rem > 0 {
										w, err := peer.Write(chunk[:min(len(chunk), rem)])
										if err != nil {
											return
										}
										rem -= w
									}
									if _, err := io.WriteString(peer, ")\r\n"); err != nil {
										return
									}
								} else {
									fmt.Fprintf(peer, `* %d FETCH (UID %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:%02d -0700" "Msg %d" (("Bob" NIL "bob" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<g%d@example.com>"))`+"\r\n", u, u, u, u, u)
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
			t.Fatalf("ListMessages with global Partial overflow: %v", err)
		}
		if len(res.Messages) != 4 {
			t.Fatalf("len(messages) = %d, want 4 (%+v)", len(res.Messages), res.Messages)
		}
		if got := dials.Load(); got > ConnTries+2 {
			t.Fatalf("dials = %d, exceeded fixed budget %d", got, ConnTries+2)
		}
	})
}

func TestListOneMidLiteralTruncationReconnectAndExhaustion(t *testing.T) {
	t.Run("mid-literal disconnect on first dial reconnects cleanly without duplicates", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		a := &MailAccount{
			ID:           "list-trunc-retry",
			Email:        "me@example.com",
			Username:     "me",
			Password:     "pw",
			IMAPHost:     "example.test",
			IMAPPort:     143,
			IMAPSecurity: "none",
		}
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
						fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 20] ok\r\n")
					case "UID":
						switch fields[2] {
						case "SEARCH":
							fmt.Fprint(peer, "* SEARCH 1 2\r\n")
						case "FETCH":
							reqUIDs := parseTestUIDSet(fields[3])
							hdr := "Content-Type: text/plain\r\n\r\n"
							if n == 1 {
								fmt.Fprintf(peer, `* 2 FETCH (UID 2 FLAGS () ENVELOPE ("Tue, 03 Jan 2006 15:04:05 -0700" "Second" (("Bob" NIL "bob" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<t2@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s BODY[TEXT]<0> {6}\r\nsnip-2)\r\n", len(hdr), hdr)
								// Truncate UID 1's valid-sized literal mid-stream and drop the connection.
								fmt.Fprint(peer, `* 1 FETCH (UID 1 FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" "First" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<t1@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {4096}`+"\r\nContent-Type: text/plain")
								return
							}
							for _, u := range reqUIDs {
								switch u {
								case 2:
									fmt.Fprintf(peer, `* 2 FETCH (UID 2 FLAGS () ENVELOPE ("Tue, 03 Jan 2006 15:04:05 -0700" "Second" (("Bob" NIL "bob" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<t2@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s BODY[TEXT]<0> {6}\r\nsnip-2)\r\n", len(hdr), hdr)
								case 1:
									fmt.Fprintf(peer, `* 1 FETCH (UID 1 FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" "First" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<t1@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s BODY[TEXT]<0> {6}\r\nsnip-1)\r\n", len(hdr), hdr)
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
			t.Fatalf("ListMessages after mid-literal truncation: %v", err)
		}
		if len(res.Messages) != 2 || res.Messages[0].UID != 2 || res.Messages[1].UID != 1 ||
			res.Messages[0].Snippet != "snip-2" || res.Messages[1].Snippet != "snip-1" {
			t.Fatalf("messages = %+v, want unique UIDs [2, 1] with snippets", res.Messages)
		}
		if got := dials.Load(); got != 2 {
			t.Fatalf("dials = %d, want 2", got)
		}
	})

	t.Run("repeated mid-literal disconnect exhausts retry budget as UnreachableError", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		a := &MailAccount{
			ID:           "list-trunc-fail",
			Email:        "me@example.com",
			Username:     "me",
			Password:     "pw",
			IMAPHost:     "example.test",
			IMAPPort:     143,
			IMAPSecurity: "none",
		}
		var dials atomic.Int32
		var wg sync.WaitGroup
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
					case "LOGIN":
					case "EXAMINE", "SELECT":
						fmt.Fprint(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 21] ok\r\n")
					case "UID":
						switch fields[2] {
						case "SEARCH":
							fmt.Fprint(peer, "* SEARCH 1\r\n")
						case "FETCH":
							// Truncate literal on every dial.
							fmt.Fprint(peer, `* 1 FETCH (UID 1 FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" "Cut" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<c1@example.com>") BODY[TEXT]<0> {512}`+"\r\npartial preview")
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
		var unreachable *UnreachableError
		if !errors.As(err, &unreachable) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("ListMessages repeated truncation err = %v, want UnreachableError wrapping io.ErrUnexpectedEOF", err)
		}
		if errors.Is(err, ErrMessageTooLarge) {
			t.Fatalf("ListMessages repeated truncation misclassified as ErrMessageTooLarge: %v", err)
		}
		if got := dials.Load(); got != ConnTries {
			t.Fatalf("dials = %d, want %d", got, ConnTries)
		}
		if host.cached.client != nil {
			t.Fatal("dead connection remained cached after repeated list literal truncation")
		}
	})
}
