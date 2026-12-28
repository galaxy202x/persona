package program

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/nwverse/persona/sdk/go/mailwire"
)

// streamingSpyWriter observes Header/WriteHeader/Write synchronously as they occur.
type streamingSpyWriter struct {
	header      http.Header
	code        int
	wroteHeader bool
	flushed     bool
	buf         bytes.Buffer
}

func newStreamingSpyWriter() *streamingSpyWriter {
	return &streamingSpyWriter{header: make(http.Header)}
}

func (w *streamingSpyWriter) Header() http.Header { return w.header }
func (w *streamingSpyWriter) WriteHeader(code int) {
	if code >= 100 && code <= 199 && code != http.StatusSwitchingProtocols {
		return
	}
	if !w.wroteHeader {
		w.wroteHeader = true
		w.code = code
	}
}
func (w *streamingSpyWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.buf.Write(p)
}
func (w *streamingSpyWriter) Flush() { w.flushed = true }

func TestJSONErrorsStreamsSuccessAndJSONErrorsWithoutBuffering(t *testing.T) {
	t.Run("200 JSON streams directly before inner handler returns", func(t *testing.T) {
		spy := newStreamingSpyWriter()
		var observedWrittenBeforeReturn int
		var observedHeaderBeforeReturn bool

		h := jsonErrors{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, map[string]string{"ok": "yes"})
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			observedHeaderBeforeReturn = spy.wroteHeader
			observedWrittenBeforeReturn = spy.buf.Len()
		})}
		h.ServeHTTP(spy, httptest.NewRequest(http.MethodGet, "/api/v1/mail/accounts", nil))

		if !observedHeaderBeforeReturn || observedWrittenBeforeReturn == 0 || !spy.flushed {
			t.Fatalf("200 JSON was buffered until ServeHTTP returned (wroteHeader=%v bytes=%d flushed=%v)", observedHeaderBeforeReturn, observedWrittenBeforeReturn, spy.flushed)
		}
		if spy.code != http.StatusOK {
			t.Fatalf("status = %d, want 200", spy.code)
		}
		var out map[string]string
		if err := json.Unmarshal(spy.buf.Bytes(), &out); err != nil || out["ok"] != "yes" {
			t.Fatalf("body = %q, err = %v", spy.buf.String(), err)
		}
	})

	t.Run("implicit 200 Write and case-insensitive JSON errors stream directly", func(t *testing.T) {
		spy := newStreamingSpyWriter()
		var writtenBeforeReturn int
		h := jsonErrors{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("raw"))
			writtenBeforeReturn = spy.buf.Len()
		})}
		h.ServeHTTP(spy, httptest.NewRequest(http.MethodGet, "/ok", nil))
		if writtenBeforeReturn != 3 || spy.code != http.StatusOK {
			t.Fatalf("implicit 200 buffered: written=%d code=%d", writtenBeforeReturn, spy.code)
		}

		for _, ct := range []string{"application/json; charset=utf-8", "Application/JSON", "application/problem+json"} {
			spyErr := newStreamingSpyWriter()
			var errBytesBefore int
			hErr := jsonErrors{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", ct)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"bad"}`))
				errBytesBefore = spyErr.buf.Len()
			})}
			hErr.ServeHTTP(spyErr, httptest.NewRequest(http.MethodPost, "/api/v1/mail/send", nil))
			if errBytesBefore == 0 || spyErr.code != http.StatusBadRequest {
				t.Fatalf("Content-Type %q was buffered (bytes=%d code=%d)", ct, errBytesBefore, spyErr.code)
			}
		}
	})

	t.Run("empty-body error and oversized plain-text error rewrite safely", func(t *testing.T) {
		spyEmpty := newStreamingSpyWriter()
		jsonErrors{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
		})}.ServeHTTP(spyEmpty, httptest.NewRequest(http.MethodGet, "/empty", nil))
		if spyEmpty.code != http.StatusBadRequest || spyEmpty.buf.Len() != 0 {
			t.Fatalf("empty 400 = code %d len %d, want 400 len 0", spyEmpty.code, spyEmpty.buf.Len())
		}

		spyHuge := newStreamingSpyWriter()
		jsonErrors{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Content-Length", "65536")
			w.WriteHeader(http.StatusInternalServerError)
			n, err := w.Write(bytes.Repeat([]byte("E"), 64<<10))
			if err != nil || n != 64<<10 {
				t.Errorf("Write returned (%d, %v), want (%d, nil)", n, err, 64<<10)
			}
		})}.ServeHTTP(spyHuge, httptest.NewRequest(http.MethodGet, "/huge-err", nil))
		if spyHuge.code != http.StatusInternalServerError {
			t.Fatalf("huge plain error status = %d, want 500", spyHuge.code)
		}
		if spyHuge.header.Get("Content-Length") != "" {
			t.Fatalf("stale Content-Length remained: %q", spyHuge.header.Get("Content-Length"))
		}
		var out map[string]string
		if err := json.Unmarshal(spyHuge.buf.Bytes(), &out); err != nil {
			t.Fatalf("rewritten error not valid JSON: %v", err)
		}
		if len(out["error"]) != maxErrorRewriteBytes {
			t.Fatalf("rewritten error length = %d, want capped %d", len(out["error"]), maxErrorRewriteBytes)
		}
	})

	t.Run("404 and 405 plain-text ServeMux replies rewrite to JSON preserving Allow and encoded-path safety", func(t *testing.T) {
		s := newServiceWithAccount(t, newTestIMAP(t))

		w404 := httptest.NewRecorder()
		s.Handler().ServeHTTP(w404, httptest.NewRequest(http.MethodGet, "/api/v1/mail/does-not-exist", nil))
		if w404.Code != http.StatusNotFound {
			t.Fatalf("404 status = %d", w404.Code)
		}
		if !strings.Contains(w404.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("404 Content-Type = %q", w404.Header().Get("Content-Type"))
		}
		var body404 map[string]string
		if err := json.Unmarshal(w404.Body.Bytes(), &body404); err != nil || body404["error"] == "" {
			t.Fatalf("404 body = %q, err = %v", w404.Body.String(), err)
		}

		w405 := httptest.NewRecorder()
		s.Handler().ServeHTTP(w405, httptest.NewRequest(http.MethodPut, "/api/v1/mail/accounts", nil))
		if w405.Code != http.StatusMethodNotAllowed {
			t.Fatalf("405 status = %d", w405.Code)
		}
		if allow := w405.Header().Get("Allow"); !strings.Contains(allow, "GET") || !strings.Contains(allow, "POST") {
			t.Fatalf("405 Allow = %q, want GET and POST", allow)
		}
		var body405 map[string]string
		if err := json.Unmarshal(w405.Body.Bytes(), &body405); err != nil || body405["error"] == "" {
			t.Fatalf("405 body = %q, err = %v", w405.Body.String(), err)
		}

		// HEAD on 404 must not emit a response body.
		wHead := httptest.NewRecorder()
		s.Handler().ServeHTTP(wHead, httptest.NewRequest(http.MethodHead, "/api/v1/mail/does-not-exist", nil))
		if wHead.Code != http.StatusNotFound || wHead.Body.Len() != 0 {
			t.Fatalf("HEAD 404 = %d len=%d, want 404 len=0", wHead.Code, wHead.Body.Len())
		}

		// Encoded /attachments/ inside an account segment, standalone %2F wildcard,
		// and dot segments must NOT bypass jsonErrors; percent-encoded literal segments
		// that ServeMux matches (such as %61ttachments) MUST match isAttachmentRequest.
		for _, tc := range []struct {
			path string
			want bool
		}{
			{"/api/v1/mail/messages/acc_test/1/attachments/att1", true},
			{"/api/v1/mail/messages/acc_test/1/%61ttachments/att1", true},
			{"/api/v1/mail/messages/acc%2Fattachments%2Fx/1/extra", false},
			{"/api/v1/mail/messages/%2F/1/attachments/att1", false},
			{"/api/v1/mail/messages/./1/attachments/att1", false},
			{"/api/v1/mail/messages/../1/attachments/att1", false},
			{"/api/v1/mail/messages/acc_test/1/attachments/att1/", false},
		} {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if got := isAttachmentRequest(req); got != tc.want {
				t.Errorf("isAttachmentRequest(%q) = %v, want %v", tc.path, got, tc.want)
			}
		}

		for _, path := range []string{
			"/api/v1/mail/messages/acc%2Fattachments%2Fx/1/extra",
			"/api/v1/mail/messages/%2F/1/attachments/att1",
		} {
			wEnc := httptest.NewRecorder()
			s.Handler().ServeHTTP(wEnc, httptest.NewRequest(http.MethodGet, path, nil))
			if wEnc.Code != http.StatusNotFound {
				t.Fatalf("path %q status = %d, want 404", path, wEnc.Code)
			}
			var encBody map[string]string
			if err := json.Unmarshal(wEnc.Body.Bytes(), &encBody); err != nil || encBody["error"] == "" {
				t.Fatalf("path %q 404 was not rewritten to JSON: %q", path, wEnc.Body.String())
			}
		}
	})
}

func TestEncodedMessageResponseLenExactParityAndStructCoverage(t *testing.T) {
	// Guard against future struct fields being added without updating encodedMessageResponseLen.
	if got := reflect.TypeOf(MailMessage{}).NumField(); got != 9 {
		t.Fatalf("MailMessage field count = %d, want 9 (update encodedMessageResponseLen if fields changed)", got)
	}
	if got := reflect.TypeOf(MailSummary{}).NumField(); got != 13 {
		t.Fatalf("MailSummary field count = %d, want 13 (update encodedMessageResponseLen if fields changed)", got)
	}
	if got := reflect.TypeOf(Address{}).NumField(); got != 2 {
		t.Fatalf("Address field count = %d, want 2", got)
	}
	if got := reflect.TypeOf(Attachment{}).NumField(); got != 4 {
		t.Fatalf("Attachment field count = %d, want 4", got)
	}

	cases := []*MailMessage{
		nil,
		{},
		{
			MailSummary: MailSummary{
				AccountID: "acc_test",
				Mailbox:   "INBOX",
				UID:       0,
				To:        []Address{},
			},
			Cc:          []Address{},
			Attachments: []Attachment{},
			References:  []string{},
		},
		{
			MailSummary: MailSummary{
				AccountID: "acc_123456",
				Mailbox:   "Work/2026",
				UID:       math.MaxUint32,
				MessageID: "<id&1@example.com>",
				Subject:   "Re: <tag> \"quote\" \\slash\\ \b\f\n\r\t \x00\x01\x1f \u2028\u2029 \ufffd \xff\xfe 中文 🚀",
				From:      Address{Name: "A<B>&\"C\"", Email: "a@example.com"},
				To:        []Address{{Name: "One", Email: "1@example.com"}, {Name: "", Email: "2@example.com"}},
				Date:      "2026-12-28T04:00:00Z",
				Snippet:   "preview\r\nline2",
				Seen:      true,
				Answered:  true,
				Flagged:   true,
				HasAttach: true,
			},
			Cc:           []Address{{Name: "CC", Email: "cc@example.com"}},
			Text:         "plain\x00\x07\x1f\u2028\u2029\xff",
			HTML:         "<div class=\"x\">&amp;<b>hi</b></div>",
			Attachments:  []Attachment{{ID: "1-abc", Filename: "a\"b.pdf", Mime: "application/pdf", Size: math.MaxInt64}, {ID: "2-def", Filename: "neg", Mime: "", Size: -1}},
			InReplyTo:    "<parent@example.com>",
			References:   []string{"<r1@example.com>", "<r2@example.com>"},
			OpenURL:      "https://mail.example.com/view?a=1&b=2",
			BodyDegraded: true,
		},
	}

	for i, msg := range cases {
		for _, escapeHTML := range []bool{false, true} {
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(escapeHTML)
			if err := enc.Encode(map[string]any{"message": msg}); err != nil {
				t.Fatalf("case %d escapeHTML=%v encode: %v", i, escapeHTML, err)
			}
			got := encodedMessageResponseLen(msg, escapeHTML)
			want := int64(buf.Len())
			if got != want {
				t.Fatalf("case %d escapeHTML=%v: encodedMessageResponseLen=%d, actual=%d\njson=%s", i, escapeHTML, got, want, buf.String())
			}
		}
	}
}

func TestHTTPGetMessageBoundsJSONSizeAndAvoidsHTMLAmplification(t *testing.T) {
	t.Run("HTML angle brackets do not 6x amplify JSON payload", func(t *testing.T) {
		srv := newTestIMAP(t)
		s := newServiceWithAccount(t, srv)
		// 1 MiB of '<' characters: under SetEscapeHTML(true) this inflates to 6 MiB.
		payload := strings.Repeat("<", 1<<20)
		raw := "From: a@example.com\r\nTo: me@example.com\r\nSubject: Angles\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + payload
		uid := uint32(srv.appendMessage(t, "INBOX", raw))

		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages/acc_test/"+itoa(uid)+"?mailbox=INBOX", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		if w.Body.Len() > 2<<20 {
			t.Fatalf("JSON response inflated to %d bytes for 1 MiB HTML payload, want <= 2 MiB", w.Body.Len())
		}
		var resp struct {
			Message MailMessage `json:"message"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if resp.Message.HTML != payload {
			t.Fatalf("HTML length = %d, want %d", len(resp.Message.HTML), len(payload))
		}
	})

	t.Run("control-character JSON amplification over cap returns valid 413 JSON", func(t *testing.T) {
		srv := newTestIMAP(t)
		s := newServiceWithAccount(t, srv)
		// 4 MiB of 0x01 expands 6x to 24 MiB in JSON (> 16 MiB response cap),
		// even with SetEscapeHTML(false).
		payload := strings.Repeat("\x01", 4<<20)
		raw := "From: a@example.com\r\nTo: me@example.com\r\nSubject: Ctrl\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + payload
		uid := uint32(srv.appendMessage(t, "INBOX", raw))

		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages/acc_test/"+itoa(uid)+"?mailbox=INBOX", nil))
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d (body len=%d), want 413", w.Code, w.Body.Len())
		}
		var out map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("413 body is not valid JSON: %v", err)
		}
		if out["code"] != "mail_message_too_large" || out["error"] == "" {
			t.Fatalf("413 body = %v, want code=mail_message_too_large", out)
		}
	})
}

func TestBoundedResponseRecorderAndMailHTTP(t *testing.T) {
	t.Run("declared oversized Content-Length fails early with clean 413 headers", func(t *testing.T) {
		rec := newBoundedResponseRecorder(100, false)
		rec.Header().Set("Content-Disposition", `attachment; filename="x.bin"`)
		rec.Header().Set("ETag", `"abc"`)
		rec.Header().Set("Content-Length", "101")
		rec.WriteHeader(http.StatusOK)
		if _, err := rec.Write([]byte("x")); !errors.Is(err, errHTTPResponseTooLarge) {
			t.Fatalf("Write err = %v, want errHTTPResponseTooLarge", err)
		}
		resp := rec.response()
		if resp.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("Code = %d, want 413", resp.Code)
		}
		if resp.Header.Get("Content-Disposition") != "" || resp.Header.Get("ETag") != "" || resp.Header.Get("Content-Length") != "" {
			t.Fatalf("stale headers leaked on 413: %v", resp.Header)
		}
		var out map[string]string
		if err := json.Unmarshal(resp.Body, &out); err != nil || out["code"] != "mail_response_too_large" {
			t.Fatalf("413 body = %q, err = %v", string(resp.Body), err)
		}
	})

	t.Run("streaming write past limit aborts with clean 413 JSON", func(t *testing.T) {
		rec := newBoundedResponseRecorder(16, false)
		rec.Header().Set("Content-Type", "application/json; charset=utf-8")
		rec.WriteHeader(http.StatusOK)
		if _, err := rec.Write([]byte("0123456789")); err != nil {
			t.Fatalf("first write: %v", err)
		}
		if _, err := rec.Write([]byte("abcdefg")); !errors.Is(err, errHTTPResponseTooLarge) {
			t.Fatalf("overflow write = %v, want errHTTPResponseTooLarge", err)
		}
		resp := rec.response()
		if resp.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("Code = %d, want 413", resp.Code)
		}
		var out map[string]string
		if err := json.Unmarshal(resp.Body, &out); err != nil || out["code"] != "mail_response_too_large" {
			t.Fatalf("body = %q, err = %v", string(resp.Body), err)
		}
	})

	t.Run("no-op handler defaults to 200 and HEAD omits body", func(t *testing.T) {
		noop := newBoundedResponseRecorder(100, false)
		if got := noop.response().Code; got != http.StatusOK {
			t.Fatalf("noop Code = %d, want 200", got)
		}
		head := newBoundedResponseRecorder(100, true)
		head.Header().Set("Content-Length", "500")
		head.WriteHeader(http.StatusOK)
		resp := head.response()
		if resp.Code != http.StatusOK || len(resp.Body) != 0 || resp.Header.Get("Content-Length") != "500" {
			t.Fatalf("HEAD response = code %d len %d cl=%q", resp.Code, len(resp.Body), resp.Header.Get("Content-Length"))
		}
	})

	t.Run("mail.http preserves 405 Allow and single-range attachment downloads", func(t *testing.T) {
		srv := newTestIMAP(t)
		s := newServiceWithAccount(t, srv)
		raw := "From: a@example.com\r\nTo: me@example.com\r\nSubject: Att\r\nMIME-Version: 1.0\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=data.bin\r\n\r\n0123456789abcdef"
		uid := uint32(srv.appendMessage(t, "INBOX", raw))
		msg, err := s.GetMessage(t.Context(), "acc_test", uid, "INBOX")
		if err != nil || len(msg.Attachments) != 1 {
			t.Fatalf("GetMessage: %+v, %v", msg, err)
		}
		attID := msg.Attachments[0].ID.String()
		run := s.Methods(testManifest(t))

		// 405 preserves Allow header and JSON error body.
		req405, _ := json.Marshal(mailwire.HTTPRequest{Method: http.MethodPut, URI: "/api/v1/mail/accounts"})
		v, err := run(t.Context(), "mail.http", req405)
		if err != nil {
			t.Fatalf("mail.http 405: %v", err)
		}
		r405 := v.(mailwire.HTTPResponse)
		if r405.Code != http.StatusMethodNotAllowed || !strings.Contains(r405.Header.Get("Allow"), "GET") {
			t.Fatalf("mail.http 405 = %d Allow=%q", r405.Code, r405.Header.Get("Allow"))
		}

		// Single-range attachment download succeeds via mail.http under default GODEBUG.
		reqRange, _ := json.Marshal(mailwire.HTTPRequest{
			Method: http.MethodGet,
			URI:    "/api/v1/mail/messages/acc_test/" + itoa(uid) + "/attachments/" + attID,
			Header: http.Header{"Range": []string{"bytes=0-3"}},
		})
		v, err = run(t.Context(), "mail.http", reqRange)
		if err != nil {
			t.Fatalf("mail.http single-range: %v", err)
		}
		rRange := v.(mailwire.HTTPResponse)
		if rRange.Code != http.StatusPartialContent ||
			rRange.Header.Get("Content-Range") != "bytes 0-3/16" ||
			string(rRange.Body) != "0123" {
			t.Fatalf("mail.http single-range = %d Content-Range=%q body=%q", rRange.Code, rRange.Header.Get("Content-Range"), string(rRange.Body))
		}
	})

	t.Run("multipart/byteranges framing fits within attachment cap and overflows cleanly to 413", func(t *testing.T) {
		if want := int64(MaxSavedAttachment + (64 << 10)); maxAttachmentHTTPResponseBytes != want {
			t.Fatalf("maxAttachmentHTTPResponseBytes = %d, want %d", maxAttachmentHTTPResponseBytes, want)
		}
		// Synthetic multipart/byteranges response verifies recorder framing headroom
		// independently of http.ServeContent's GODEBUG httpservecontentmaxranges setting.
		multipartBody := "--partsep\r\nContent-Range: bytes 0-3/16\r\nContent-Type: application/octet-stream\r\n\r\n0123\r\n--partsep\r\nContent-Range: bytes 12-15/16\r\nContent-Type: application/octet-stream\r\n\r\ncdef\r\n--partsep--\r\n"
		rec := newBoundedResponseRecorder(maxAttachmentHTTPResponseBytes, false)
		rec.Header().Set("Content-Type", "multipart/byteranges; boundary=partsep")
		rec.WriteHeader(http.StatusPartialContent)
		if _, err := rec.Write([]byte(multipartBody)); err != nil {
			t.Fatalf("multipart write: %v", err)
		}
		resp := rec.response()
		if resp.Code != http.StatusPartialContent ||
			!strings.HasPrefix(resp.Header.Get("Content-Type"), "multipart/byteranges;") ||
			!strings.Contains(string(resp.Body), "0123") ||
			!strings.Contains(string(resp.Body), "cdef") {
			t.Fatalf("multipart response = %d ct=%q body=%q", resp.Code, resp.Header.Get("Content-Type"), string(resp.Body))
		}

		// Exceeding maxAttachmentHTTPResponseBytes fails cleanly with 413 JSON.
		recOver := newBoundedResponseRecorder(maxAttachmentHTTPResponseBytes, false)
		recOver.Header().Set("Content-Type", "multipart/byteranges; boundary=partsep")
		recOver.Header().Set("Content-Length", fmt.Sprintf("%d", maxAttachmentHTTPResponseBytes+1))
		recOver.WriteHeader(http.StatusPartialContent)
		if _, err := recOver.Write([]byte("--partsep")); !errors.Is(err, errHTTPResponseTooLarge) {
			t.Fatalf("multipart overflow write err = %v, want errHTTPResponseTooLarge", err)
		}
		overResp := recOver.response()
		if overResp.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("multipart overflow code = %d, want 413", overResp.Code)
		}
		var out map[string]string
		if err := json.Unmarshal(overResp.Body, &out); err != nil || out["code"] != "mail_response_too_large" {
			t.Fatalf("multipart overflow body = %q, err = %v", string(overResp.Body), err)
		}
	})
}

func TestArchiveDegradesOversizedMessageToSnippetAndContinues(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lyingSize bool
	}{
		{name: "honest oversized RFC822Size rejected before body download", lyingSize: false},
		{name: "lying RFC822Size aborted mid-stream and reconnects for next message", lyingSize: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestIMAP(t)
			s := newServiceWithAccount(t, srv)

			const oversizedBytes = 60 << 20
			const smallRaw = "From: bob@example.com\r\nTo: me@example.com\r\nSubject: Second\r\nDate: Tue, 03 Jan 2006 10:00:00 +0000\r\nMessage-Id: <m2@example.com>\r\n\r\nfull body of uid 2"

			var sizeFetchesUID1, bodyFetchesUID1 atomic.Int32
			var bytesSentUID1 atomic.Int64
			var wg sync.WaitGroup
			chunk := make([]byte, 32<<10)
			for i := range chunk {
				chunk[i] = 'z'
			}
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
						case "LIST":
							fmt.Fprint(peer, "* LIST () \"/\" \"INBOX\"\r\n")
						case "STATUS":
							fmt.Fprint(peer, "* STATUS \"INBOX\" (MESSAGES 2 UNSEEN 2)\r\n")
						case "EXAMINE", "SELECT":
							fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 21] ok\r\n* OK [UIDNEXT 3] ok\r\n")
						case "UID":
							switch fields[2] {
							case "SEARCH":
								fmt.Fprint(peer, "* SEARCH 1 2\r\n")
							case "FETCH":
								set := fields[3]
								if strings.Contains(line, "HEADER.FIELDS") {
									hdr := "Content-Type: text/plain; charset=utf-8\r\n\r\n"
									snip1 := "oversized summary snippet"
									snip2 := "second snippet"
									fmt.Fprintf(peer, `* 1 FETCH (UID 1 RFC822.SIZE %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 10:00:00 +0000" "Huge Mail" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m1@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s BODY[TEXT]<0> {%d}\r\n%s)\r\n", oversizedBytes, len(hdr), hdr, len(snip1), snip1)
									fmt.Fprintf(peer, `* 2 FETCH (UID 2 RFC822.SIZE %d FLAGS () ENVELOPE ("Tue, 03 Jan 2006 10:00:00 +0000" "Second" (("Bob" NIL "bob" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m2@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s BODY[TEXT]<0> {%d}\r\n%s)\r\n", len(smallRaw), len(hdr), hdr, len(snip2), snip2)
								} else if set == "1" {
									if strings.Contains(line, "BODY.PEEK") {
										bodyFetchesUID1.Add(1)
										if tc.lyingSize {
											fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE 100 FLAGS () BODY[] {%d}\r\n", oversizedBytes)
											rem := oversizedBytes
											for rem > 0 {
												w, err := peer.Write(chunk[:min(len(chunk), rem)])
												bytesSentUID1.Add(int64(w))
												if err != nil {
													return
												}
												rem -= w
											}
											if _, err := io.WriteString(peer, ")\r\n"); err != nil {
												return
											}
										} else {
											fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d FLAGS () BODY[] {%d}\r\n%s)\r\n", oversizedBytes, len(smallRaw), smallRaw)
										}
									} else if tc.lyingSize {
										sizeFetchesUID1.Add(1)
										fmt.Fprint(peer, "* 1 FETCH (UID 1 RFC822.SIZE 100)\r\n")
									} else {
										sizeFetchesUID1.Add(1)
										fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d)\r\n", oversizedBytes)
									}
								} else if set == "2" {
									if strings.Contains(line, "BODY.PEEK") {
										fmt.Fprintf(peer, "* 2 FETCH (UID 2 RFC822.SIZE %d FLAGS () BODY[] {%d}\r\n%s)\r\n", len(smallRaw), len(smallRaw), smallRaw)
									} else {
										fmt.Fprintf(peer, "* 2 FETCH (UID 2 RFC822.SIZE %d)\r\n", len(smallRaw))
									}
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

			out, err := CollectArchive(t.Context(), s, "")
			if err != nil {
				t.Fatalf("CollectArchive: %v", err)
			}
			if out.Failure != "" {
				t.Fatalf("out.Failure = %q, want empty", out.Failure)
			}
			if got := sizeFetchesUID1.Load(); got != 1 {
				t.Fatalf("archive checked UID 1 size %d times, want 1", got)
			}
			if !tc.lyingSize && bodyFetchesUID1.Load() != 0 {
				t.Fatalf("archive downloaded oversized UID 1 body %d times, want 0", bodyFetchesUID1.Load())
			}
			if tc.lyingSize {
				if got := bodyFetchesUID1.Load(); got != 1 {
					t.Fatalf("lying-size archive attempted %d bounded body fetches for UID 1, want 1", got)
				}
				if bytesSentUID1.Load() > 512<<10 {
					t.Fatalf("archive streamed %d bytes for lying oversized UID 1, want <= 512 KiB", bytesSentUID1.Load())
				}
			}
			if len(out.Batches) != 2 {
				t.Fatalf("batches = %d, want 2 (%+v)", len(out.Batches), out.Batches)
			}
			if !strings.Contains(out.Batches[0].Messages[0].Text, "oversized summary snippet") {
				t.Fatalf("batch 0 text = %q, want snippet fallback", out.Batches[0].Messages[0].Text)
			}
			if !strings.Contains(out.Batches[1].Messages[0].Text, "full body of uid 2") {
				t.Fatalf("batch 1 text = %q, want full body of uid 2", out.Batches[1].Messages[0].Text)
			}
			if !slices.Contains(out.Notes, mailwire.SyncNote{Stage: "archive_body", Account: "acc_test", Code: "body_unavailable"}) {
				t.Fatalf("notes = %+v, want archive_body body_unavailable", out.Notes)
			}
			var cursor map[string]uint32
			if err := json.Unmarshal([]byte(out.Next), &cursor); err != nil || cursor["acc_test"] != 2 {
				t.Fatalf("cursor = %q, want acc_test=2", out.Next)
			}

			// Polling again with the advanced cursor must not re-fetch UID 1 or emit duplicates.
			sizeBeforeRepoll := sizeFetchesUID1.Load()
			bodyBeforeRepoll := bodyFetchesUID1.Load()
			out2, err := CollectArchive(t.Context(), s, out.Next)
			if err != nil {
				t.Fatalf("second CollectArchive: %v", err)
			}
			if out2.Failure != "" || len(out2.Batches) != 0 || out2.Next != out.Next {
				t.Fatalf("second CollectArchive = failure=%q batches=%d next=%q, want empty/%q", out2.Failure, len(out2.Batches), out2.Next, out.Next)
			}
			if sizeFetchesUID1.Load() != sizeBeforeRepoll || bodyFetchesUID1.Load() != bodyBeforeRepoll {
				t.Fatalf("second CollectArchive re-fetched oversized UID 1 (size %d->%d, body %d->%d)",
					sizeBeforeRepoll, sizeFetchesUID1.Load(), bodyBeforeRepoll, bodyFetchesUID1.Load())
			}

			// Verify HTTP endpoint and mail.http return 413 JSON for UID 1.
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages/acc_test/1?mailbox=INBOX", nil))
			if w.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("HTTP GetMessage oversized status = %d, body = %s, want 413", w.Code, w.Body.String())
			}
			var errBody map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &errBody); err != nil || errBody["code"] != "mail_message_too_large" {
				t.Fatalf("HTTP 413 body = %s, want code=mail_message_too_large", w.Body.String())
			}

			run := s.Methods(testManifest(t))
			reqRaw, err := json.Marshal(mailwire.HTTPRequest{Method: http.MethodGet, URI: "/api/v1/mail/messages/acc_test/1?mailbox=INBOX"})
			if err != nil {
				t.Fatal(err)
			}
			v, err := run(context.Background(), "mail.http", reqRaw)
			if err != nil {
				t.Fatalf("mail.http: %v", err)
			}
			httpResp := v.(mailwire.HTTPResponse)
			if httpResp.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("mail.http oversized status = %d, body = %s, want 413", httpResp.Code, string(httpResp.Body))
			}
		})
	}
}

func parseUIDSetForTest(spec string) []uint32 {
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

func TestArchiveOversizedListPreviewPreservesSamePageHealthySnippets(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	// Two list batches on a 12-message page: [12..7] and [6..1].
	// Archive fetches full bodies for at most 10 messages (UID 1..10), so UID 11 and
	// UID 12 rely entirely on list snippets and would permanently lose previews if
	// poison UID 10 stripped BodySection for the whole batch/page.
	s.fetch.batch = 6

	const (
		totalMsgs       = 12
		poisonUID       = 10
		hugeHeaderBytes = 4 << 20
		oversizedBody   = 60 << 20
	)
	var sizeFetches [totalMsgs + 1]atomic.Int32
	var bodyFetches [totalMsgs + 1]atomic.Int32
	var wg sync.WaitGroup
	chunk := make([]byte, 32<<10)
	for i := range chunk {
		chunk[i] = 'H'
	}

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
				case "LIST":
					fmt.Fprint(peer, "* LIST () \"/\" \"INBOX\"\r\n")
				case "STATUS":
					fmt.Fprintf(peer, "* STATUS \"INBOX\" (MESSAGES %d UNSEEN %d)\r\n", totalMsgs, totalMsgs)
				case "EXAMINE", "SELECT":
					fmt.Fprintf(peer, "* %d EXISTS\r\n* OK [UIDVALIDITY 31] ok\r\n* OK [UIDNEXT %d] ok\r\n", totalMsgs, totalMsgs+1)
				case "UID":
					switch fields[2] {
					case "SEARCH":
						var ids []string
						for u := 1; u <= totalMsgs; u++ {
							ids = append(ids, fmt.Sprintf("%d", u))
						}
						fmt.Fprintf(peer, "* SEARCH %s\r\n", strings.Join(ids, " "))
					case "FETCH":
						reqUIDs := parseUIDSetForTest(fields[3])
						isList := strings.Contains(line, "BODYSTRUCTURE")
						hasPeek := strings.Contains(line, "BODY.PEEK")
						if isList {
							hdr := "Content-Type: text/plain; charset=utf-8\r\n\r\n"
							for _, u := range reqUIDs {
								subj := fmt.Sprintf("Mail %d", u)
								size := 120
								if u == poisonUID {
									subj = "Poison 10"
									size = oversizedBody
								}
								if hasPeek && u == poisonUID {
									prefix := "Content-Type: text/plain; x="
									fmt.Fprintf(peer, `* %d FETCH (UID %d RFC822.SIZE %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 10:00:%02d +0000" %q (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m%d@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s", u, u, size, u, subj, u, hugeHeaderBytes, prefix)
									rem := hugeHeaderBytes - len(prefix)
									for rem > 0 {
										w, err := peer.Write(chunk[:min(len(chunk), rem)])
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
									snip := fmt.Sprintf("snippet %d preserved", u)
									fmt.Fprintf(peer, `* %d FETCH (UID %d RFC822.SIZE %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 10:00:%02d +0000" %q (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m%d@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s BODY[TEXT]<0> {%d}\r\n%s)\r\n", u, u, size, u, subj, u, len(hdr), hdr, len(snip), snip)
								} else {
									fmt.Fprintf(peer, `* %d FETCH (UID %d RFC822.SIZE %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 10:00:%02d +0000" %q (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m%d@example.com>"))`+"\r\n", u, u, size, u, subj, u)
								}
							}
						} else if len(reqUIDs) == 1 {
							u := reqUIDs[0]
							if hasPeek {
								bodyFetches[u].Add(1)
								raw := fmt.Sprintf("From: alice@example.com\r\nTo: me@example.com\r\nSubject: Mail %d\r\nDate: Mon, 02 Jan 2006 10:00:%02d +0000\r\nMessage-Id: <m%d@example.com>\r\n\r\nfull body %d", u, u, u, u)
								fmt.Fprintf(peer, "* %d FETCH (UID %d RFC822.SIZE %d FLAGS () BODY[] {%d}\r\n%s)\r\n", u, u, len(raw), len(raw), raw)
							} else {
								sizeFetches[u].Add(1)
								if u == poisonUID {
									fmt.Fprintf(peer, "* %d FETCH (UID %d RFC822.SIZE %d)\r\n", u, u, oversizedBody)
								} else {
									fmt.Fprintf(peer, "* %d FETCH (UID %d RFC822.SIZE 120)\r\n", u, u)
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

	out, err := CollectArchive(t.Context(), s, "")
	if err != nil {
		t.Fatalf("CollectArchive: %v", err)
	}
	if out.Failure != "" {
		t.Fatalf("out.Failure = %q, want empty", out.Failure)
	}
	if len(out.Batches) != totalMsgs {
		t.Fatalf("batches = %d, want %d", len(out.Batches), totalMsgs)
	}
	// UID 1..9 got full bodies; UID 10 degraded safely; UID 11 and 12 (beyond the
	// 10-message full-body cap, in the same batch after UID 10) kept their snippets.
	for u := 1; u <= 9; u++ {
		if got := out.Batches[u-1].Messages[0].Text; !strings.Contains(got, fmt.Sprintf("full body %d", u)) {
			t.Fatalf("UID %d text = %q, want full body %d", u, got, u)
		}
	}
	if got := out.Batches[poisonUID-1].Messages[0].Text; !strings.Contains(got, "Poison 10") {
		t.Fatalf("poison UID %d text = %q, want subject preserved", poisonUID, got)
	}
	if bodyFetches[poisonUID].Load() != 0 || sizeFetches[poisonUID].Load() != 1 {
		t.Fatalf("poison UID %d fetches: size=%d body=%d, want 1 and 0", poisonUID, sizeFetches[poisonUID].Load(), bodyFetches[poisonUID].Load())
	}
	for _, u := range []int{11, 12} {
		if sizeFetches[u].Load() != 0 || bodyFetches[u].Load() != 0 {
			t.Fatalf("UID %d unexpectedly called GetMessage (size=%d body=%d)", u, sizeFetches[u].Load(), bodyFetches[u].Load())
		}
		want := fmt.Sprintf("snippet %d preserved", u)
		if got := out.Batches[u-1].Messages[0].Text; !strings.Contains(got, want) {
			t.Fatalf("same-page healthy UID %d lost snippet: got %q, want %q", u, got, want)
		}
	}
	if !slices.Contains(out.Notes, mailwire.SyncNote{Stage: "archive_body", Account: "acc_test", Code: "body_unavailable"}) {
		t.Fatalf("notes = %+v, want archive_body body_unavailable", out.Notes)
	}
	var cursor map[string]uint32
	if err := json.Unmarshal([]byte(out.Next), &cursor); err != nil || cursor["acc_test"] != totalMsgs {
		t.Fatalf("cursor = %q, want acc_test=%d", out.Next, totalMsgs)
	}

	// Second poll with advanced cursor must emit nothing and not re-fetch poison UID 10.
	out2, err := CollectArchive(t.Context(), s, out.Next)
	if err != nil {
		t.Fatalf("second CollectArchive: %v", err)
	}
	if out2.Failure != "" || len(out2.Batches) != 0 || out2.Next != out.Next {
		t.Fatalf("second CollectArchive = failure=%q batches=%d next=%q", out2.Failure, len(out2.Batches), out2.Next)
	}
	if sizeFetches[poisonUID].Load() != 1 || bodyFetches[poisonUID].Load() != 0 {
		t.Fatalf("second poll re-fetched poison UID %d (size=%d body=%d)", poisonUID, sizeFetches[poisonUID].Load(), bodyFetches[poisonUID].Load())
	}
}
