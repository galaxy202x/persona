package program

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/nwverse/persona-extensions/extensions/mail/internal/program/internal/i18n"
	"github.com/nwverse/persona/sdk/go/mailwire"
)

func TestOversizedErrorsLocalizedAcrossHTTPAndTools(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)

	const oversizedBytes = 60 << 20
	var wg sync.WaitGroup
	s.imapDial = func(a *MailAccount) (*imapclient.Client, error) {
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
					fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 51] ok\r\n")
				case "UID":
					if len(fields) >= 4 && fields[2] == "FETCH" {
						switch fields[3] {
						case "1":
							fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d)\r\n", oversizedBytes)
						case "2":
							part := strings.Repeat("p", 8<<10)
							_, _ = fmt.Fprintf(peer, "* 2 FETCH (UID 2 RFC822.SIZE 100 BODY[] {%d}\r\n%s)\r\n", len(part), part)
							return
						}
					}
				}
				if _, err := fmt.Fprintf(peer, "%s OK done\r\n", fields[0]); err != nil {
					return
				}
			}
		}()
		c := imapclient.New(client, nil)
		if err := c.WaitGreeting(); err != nil {
			client.Close()
			return nil, err
		}
		if err := c.Login(a.Username, a.Password).Wait(); err != nil {
			c.Close()
			return nil, err
		}
		return c, nil
	}
	t.Cleanup(func() {
		_ = s.Close()
		wg.Wait()
	})

	t.Run("HTTP message 413 localized in en, zh-Hans, ja", func(t *testing.T) {
		wantArgs := i18n.Args{"size": "60 MiB", "limit": "50 MiB"}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages/acc_test/1?mailbox=INBOX", nil)
			req.Header.Set("Accept-Language", lang)
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, req)
			if w.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("lang=%s status = %d, want 413 (body=%s)", lang, w.Code, w.Body.String())
			}
			var out map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("lang=%s invalid JSON: %v", lang, err)
			}
			wantMsg := i18n.T(lang, "mail-errors.message_too_large_sized", wantArgs)
			if out["code"] != "mail_message_too_large" || out["error"] != wantMsg || wantMsg == "" {
				t.Fatalf("lang=%s body = %v, want code=mail_message_too_large error=%q", lang, out, wantMsg)
			}
		}
	})

	t.Run("MCP mail_read oversized localized in en, zh-Hans, ja", func(t *testing.T) {
		wantArgs := i18n.Args{"size": "60 MiB", "limit": "50 MiB"}
		args, _ := json.Marshal(map[string]any{"account_id": "acc_test", "uid": 1, "mailbox": "INBOX"})
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			res := s.Call(i18n.With(context.Background(), lang), ToolRead, args, nil)
			wantMsg := i18n.T(lang, "mail-errors.message_too_large_sized", wantArgs)
			if !res.IsError || len(res.Content) == 0 || res.Content[0].Text != wantMsg || wantMsg == "" {
				t.Fatalf("lang=%s tool result = %+v, want error=%q", lang, res, wantMsg)
			}
		}
	})

	t.Run("HTTP small message with anomalous Phase 1 probe literal returns 502 not 413", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages/acc_test/2?mailbox=INBOX", nil)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusBadGateway {
			t.Fatalf("anomalous Phase 1 probe status = %d (body=%s), want 502 Bad Gateway", w.Code, w.Body.String())
		}
		var out map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("502 body invalid JSON: %v", err)
		}
		if out["code"] == "mail_message_too_large" {
			t.Fatalf("anomalous Phase 1 probe misclassified as mail_message_too_large: %v", out)
		}
	})

	t.Run("HTTP attachment 413 localized in en, zh-Hans, ja", func(t *testing.T) {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			w := httptest.NewRecorder()
			writeError(localWriter{w, lang}, http.StatusRequestEntityTooLarge, fmt.Errorf("%w: 30000000 bytes, the limit is 26214400", ErrAttachmentTooLarge))
			if w.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("lang=%s status = %d, want 413", lang, w.Code)
			}
			var out map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("lang=%s invalid JSON: %v", lang, err)
			}
			wantMsg := i18n.T(lang, "mail-errors.attachment_too_large")
			if out["code"] != "mail_attachment_too_large" || out["error"] != wantMsg || wantMsg == "" {
				t.Fatalf("lang=%s body = %v, want code=mail_attachment_too_large error=%q", lang, out, wantMsg)
			}
		}
	})

	t.Run("mail.http response overflow localized in en, zh-Hans, ja", func(t *testing.T) {
		run := s.Methods(testManifest(t))
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			rec := newBoundedResponseRecorder(16, false)
			rec.lang = lang
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.Write([]byte("0123456789abcdefg"))
			resp := rec.response()
			if resp.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("lang=%s code = %d, want 413", lang, resp.Code)
			}
			var out map[string]string
			if err := json.Unmarshal(resp.Body, &out); err != nil {
				t.Fatalf("lang=%s invalid JSON: %v", lang, err)
			}
			wantMsg := i18n.T(lang, "mail-errors.response_too_large")
			if out["code"] != "mail_response_too_large" || out["error"] != wantMsg || wantMsg == "" {
				t.Fatalf("lang=%s body = %v, want code=mail_response_too_large error=%q", lang, out, wantMsg)
			}

			reqRaw, _ := json.Marshal(mailwire.HTTPRequest{
				Method:   http.MethodGet,
				URI:      "/api/v1/mail/messages/acc_test/1?mailbox=INBOX",
				Language: lang,
			})
			v, err := run(context.Background(), "mail.http", reqRaw)
			if err != nil {
				t.Fatalf("lang=%s mail.http: %v", lang, err)
			}
			httpResp := v.(mailwire.HTTPResponse)
			var rpcOut map[string]string
			if err := json.Unmarshal(httpResp.Body, &rpcOut); err != nil {
				t.Fatalf("lang=%s mail.http invalid JSON: %v", lang, err)
			}
			wantMsg413 := i18n.T(lang, "mail-errors.message_too_large_sized", i18n.Args{"size": "60 MiB", "limit": "50 MiB"})
			if httpResp.Code != http.StatusRequestEntityTooLarge || rpcOut["error"] != wantMsg413 {
				t.Fatalf("lang=%s mail.http = %d %v, want 413 %q", lang, httpResp.Code, rpcOut, wantMsg413)
			}
		}
	})

	t.Run("unsized message too large and ceiling byte formatting", func(t *testing.T) {
		if got := formatByteSize((50 << 20) + 1); got != "50.1 MiB" {
			t.Fatalf("formatByteSize(50 MiB + 1) = %q, want 50.1 MiB", got)
		}
		if got := formatByteSize((8 << 10) + 1); got != "8.1 KiB" {
			t.Fatalf("formatByteSize(8 KiB + 1) = %q, want 8.1 KiB", got)
		}
		if got := formatByteSize(-1); got != "0 B" {
			t.Fatalf("formatByteSize(-1) = %q, want 0 B", got)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			w := httptest.NewRecorder()
			writeError(localWriter{w, lang}, http.StatusRequestEntityTooLarge, &MessageTooLargeError{Size: 0, Limit: 16 << 20})
			var out map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("lang=%s invalid JSON: %v", lang, err)
			}
			want := i18n.T(lang, "mail-errors.message_too_large", i18n.Args{"limit": "16 MiB"})
			if out["code"] != "mail_message_too_large" || out["error"] != want {
				t.Fatalf("lang=%s unsized 413 = %v, want code=mail_message_too_large error=%q", lang, out, want)
			}
		}
	})
}
