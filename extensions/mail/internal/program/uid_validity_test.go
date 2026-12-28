package program

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/mailwire"
)

func rawAttachmentMessage(subject, filename, payload string) string {
	return "From: sender@example.com\r\n" +
		"To: me@example.com\r\n" +
		"Subject: " + subject + "\r\n" +
		"Date: Mon, 02 Jan 2006 15:04:05 -0700\r\n" +
		"Message-Id: <att-" + subject + "@example.com>\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=\"mix123\"\r\n" +
		"\r\n" +
		"--mix123\r\n" +
		"Content-Type: multipart/alternative; boundary=\"alt123\"\r\n" +
		"\r\n" +
		"--alt123\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		"see attached\r\n" +
		"--alt123\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n" +
		"\r\n" +
		"<p>html attached</p>\r\n" +
		"--alt123--\r\n" +
		"--mix123\r\n" +
		"Content-Type: text/plain; name=\"" + filename + "\"\r\n" +
		"Content-Disposition: attachment; filename=\"" + filename + "\"\r\n" +
		"\r\n" +
		payload + "\r\n" +
		"--mix123--\r\n"
}

func TestUIDValidityMismatchAndCompatibilityAcrossSurfaces(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	ctx := t.Context()

	uid := uint32(srv.appendMessage(t, "INBOX", rawAttachmentMessage("Invoice", "note.txt", "invoice-bytes")))
	status, err := srv.user.Status("INBOX", &imap.StatusOptions{UIDValidity: true})
	if err != nil {
		t.Fatal(err)
	}
	actualValidity := status.UIDValidity
	staleValidity := actualValidity + 1

	msg, err := s.GetMessage(ctx, "acc_test", uid, "INBOX")
	if err != nil {
		t.Fatalf("baseline GetMessage: %v", err)
	}
	if len(msg.Attachments) != 1 {
		t.Fatalf("attachments = %+v, want 1", msg.Attachments)
	}
	attID := msg.Attachments[0].ID.String()

	t.Run("mail_read", func(t *testing.T) {
		omitted, _ := json.Marshal(map[string]any{"account_id": "acc_test", "uid": uid})
		if res := s.Call(ctx, ToolRead, omitted, nil); res.IsError || !strings.Contains(resultText(t, res), "see attached") {
			t.Fatalf("mail_read omitted mailbox & uid_validity = %+v", res)
		}
		zero, _ := json.Marshal(map[string]any{"account_id": "acc_test", "uid": uid, "mailbox": "INBOX", "uid_validity": 0})
		if res := s.Call(ctx, ToolRead, zero, nil); res.IsError || !strings.Contains(resultText(t, res), "see attached") {
			t.Fatalf("mail_read zero uid_validity = %+v", res)
		}
		matchingHTML, _ := json.Marshal(map[string]any{"account_id": "acc_test", "uid": uid, "mailbox": "INBOX", "part": "html", "offset": 0, "uid_validity": actualValidity})
		if res := s.Call(ctx, ToolRead, matchingHTML, nil); res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "<p>html attached</p>") {
			t.Fatalf("mail_read matching html uid_validity = %+v", res)
		}
		staleHTML, _ := json.Marshal(map[string]any{"account_id": "acc_test", "uid": uid, "part": "html", "uid_validity": staleValidity})
		res := s.Call(ctx, ToolRead, staleHTML, nil)
		text := resultText(t, res)
		if !res.IsError || !strings.Contains(text, "mail_uid_validity_changed") || strings.Contains(text, "html attached") {
			t.Fatalf("mail_read stale html uid_validity = isErr:%v text:%q, want mail_uid_validity_changed", res.IsError, text)
		}
		staleTextOffset, _ := json.Marshal(map[string]any{"account_id": "acc_test", "uid": uid, "mailbox": "INBOX", "part": "text", "offset": 4, "uid_validity": staleValidity})
		res = s.Call(ctx, ToolRead, staleTextOffset, nil)
		text = resultText(t, res)
		if !res.IsError || !strings.Contains(text, "mail_uid_validity_changed") || strings.Contains(text, "attached") {
			t.Fatalf("mail_read stale text offset uid_validity = isErr:%v text:%q, want mail_uid_validity_changed", res.IsError, text)
		}
	})

	t.Run("http_read", func(t *testing.T) {
		base := fmt.Sprintf("/api/v1/mail/messages/acc_test/%d?mailbox=INBOX", uid)
		if code, body := doJSON(t, s, http.MethodGet, base, ""); code != http.StatusOK || body["message"] == nil {
			t.Fatalf("GET omitted uid_validity = %d %v", code, body)
		}
		if code, body := doJSON(t, s, http.MethodGet, base+"&uid_validity=", ""); code != http.StatusOK || body["message"] == nil {
			t.Fatalf("GET empty uid_validity = %d %v", code, body)
		}
		if code, body := doJSON(t, s, http.MethodGet, base+"&uid_validity=0", ""); code != http.StatusOK || body["message"] == nil {
			t.Fatalf("GET zero uid_validity = %d %v", code, body)
		}
		if code, body := doJSON(t, s, http.MethodGet, fmt.Sprintf("%s&uid_validity=%d", base, actualValidity), ""); code != http.StatusOK || body["message"] == nil {
			t.Fatalf("GET matching uid_validity = %d %v", code, body)
		}
		code, body := doJSON(t, s, http.MethodGet, fmt.Sprintf("%s&uid_validity=%d", base, staleValidity), "")
		if code != http.StatusConflict || string(body["code"]) != `"mail_uid_validity_changed"` {
			t.Fatalf("GET stale uid_validity = %d %v, want 409 mail_uid_validity_changed", code, body)
		}
		// Omitted mailbox defaults to INBOX and still enforces uid_validity.
		code, body = doJSON(t, s, http.MethodGet, fmt.Sprintf("/api/v1/mail/messages/acc_test/%d?uid_validity=%d", uid, staleValidity), "")
		if code != http.StatusConflict || string(body["code"]) != `"mail_uid_validity_changed"` {
			t.Fatalf("GET omitted mailbox stale uid_validity = %d %v, want 409 mail_uid_validity_changed", code, body)
		}
		for _, badQ := range []string{"uid_validity=abc", "uid_validity=4294967296", fmt.Sprintf("uid_validity=%d&uid_validity=%d", actualValidity, staleValidity)} {
			code, body = doJSON(t, s, http.MethodGet, base+"&"+badQ, "")
			if code != http.StatusBadRequest || !strings.Contains(string(body["error"]), "invalid uid_validity") {
				t.Fatalf("GET %s = %d %v, want 400 invalid uid_validity", badQ, code, body)
			}
		}
	})

	t.Run("rpc_mail_message_and_file", func(t *testing.T) {
		run := s.Methods(testManifest(t))

		omitted, _ := json.Marshal(mailwire.MessageRef{Account: "acc_test", Mailbox: "INBOX", UID: uid})
		v, err := run(ctx, "mail.message", omitted)
		if err != nil {
			t.Fatalf("mail.message omitted uid_validity err = %v", err)
		}
		if body, ok := v.(mailwire.Body); !ok || body.Message == nil || body.Message.UID != uid {
			t.Fatalf("mail.message omitted = %#v", v)
		}

		for _, field := range []string{"uid_validity", "UIDValidity"} {
			matching, _ := json.Marshal(map[string]any{"Account": "acc_test", "Mailbox": "INBOX", "UID": uid, field: actualValidity})
			if _, err := run(ctx, "mail.message", matching); err != nil {
				t.Fatalf("mail.message matching %s err = %v", field, err)
			}
		}

		conflicting, _ := json.Marshal(map[string]any{"Account": "acc_test", "Mailbox": "INBOX", "UID": uid, "uid_validity": actualValidity, "UIDValidity": staleValidity})
		_, err = run(ctx, "mail.message", conflicting)
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != "invalid_params" {
			t.Fatalf("mail.message conflicting fields err = %#v, want invalid_params", err)
		}

		stale, _ := json.Marshal(map[string]any{"Account": "acc_test", "Mailbox": "INBOX", "UID": uid, "uid_validity": staleValidity})
		_, err = run(ctx, "mail.message", stale)
		extErr = nil
		if !errors.As(err, &extErr) || extErr.Code != "mail_uid_validity_changed" {
			t.Fatalf("mail.message stale uid_validity err = %#v, want ext.Error code mail_uid_validity_changed", err)
		}

		// mail.file: omitted, zero, CamelCase matching, conflicting, and stale uid_validity.
		omittedFile, _ := json.Marshal(mailwire.MessageRef{Account: "acc_test", Mailbox: "INBOX", UID: uid, Attachment: MailAttachmentID(attID), Max: 1024})
		if fv, err := run(ctx, "mail.file", omittedFile); err != nil || string(fv.(mailwire.File).Data) != "invoice-bytes" {
			t.Fatalf("mail.file omitted uid_validity = %#v, %v", fv, err)
		}
		zeroFile, _ := json.Marshal(map[string]any{"Account": "acc_test", "Mailbox": "INBOX", "UID": uid, "Attachment": attID, "Max": 1024, "uid_validity": 0})
		if fv, err := run(ctx, "mail.file", zeroFile); err != nil || string(fv.(mailwire.File).Data) != "invoice-bytes" {
			t.Fatalf("mail.file zero uid_validity = %#v, %v", fv, err)
		}
		for _, field := range []string{"uid_validity", "UIDValidity"} {
			okFile, _ := json.Marshal(map[string]any{"Account": "acc_test", "Mailbox": "INBOX", "UID": uid, "Attachment": attID, "Max": 1024, field: actualValidity})
			fv, err := run(ctx, "mail.file", okFile)
			if err != nil || string(fv.(mailwire.File).Data) != "invoice-bytes" {
				t.Fatalf("mail.file matching %s = %#v, %v", field, fv, err)
			}
		}
		conflictFile, _ := json.Marshal(map[string]any{"Account": "acc_test", "Mailbox": "INBOX", "UID": uid, "Attachment": attID, "Max": 1024, "uid_validity": actualValidity, "UIDValidity": staleValidity})
		_, err = run(ctx, "mail.file", conflictFile)
		extErr = nil
		if !errors.As(err, &extErr) || extErr.Code != "invalid_params" {
			t.Fatalf("mail.file conflicting fields err = %#v, want invalid_params", err)
		}
		staleFile, _ := json.Marshal(map[string]any{"Account": "acc_test", "Mailbox": "INBOX", "UID": uid, "Attachment": attID, "Max": 1024, "uid_validity": staleValidity})
		_, err = run(ctx, "mail.file", staleFile)
		extErr = nil
		if !errors.As(err, &extErr) || extErr.Code != "mail_uid_validity_changed" {
			t.Fatalf("mail.file stale uid_validity err = %#v, want ext.Error code mail_uid_validity_changed", err)
		}
	})

	t.Run("set_flags_http_and_service", func(t *testing.T) {
		path := fmt.Sprintf("/api/v1/mail/messages/acc_test/%d/flags", uid)
		code, body := doJSON(t, s, http.MethodPost, path, fmt.Sprintf(`{"mailbox":"INBOX","uid_validity":%d,"seen":true,"flagged":true}`, staleValidity))
		if code != http.StatusConflict || string(body["code"]) != `"mail_uid_validity_changed"` {
			t.Fatalf("POST flags stale uid_validity = %d %v, want 409 mail_uid_validity_changed", code, body)
		}
		code, body = doJSON(t, s, http.MethodPost, fmt.Sprintf("%s?uid_validity=%d", path, staleValidity), `{"mailbox":"INBOX","seen":true}`)
		if code != http.StatusConflict || string(body["code"]) != `"mail_uid_validity_changed"` {
			t.Fatalf("POST flags query stale uid_validity = %d %v, want 409 mail_uid_validity_changed", code, body)
		}
		code, body = doJSON(t, s, http.MethodPost, fmt.Sprintf("%s?uid_validity=%d", path, actualValidity), fmt.Sprintf(`{"mailbox":"INBOX","uid_validity":%d,"seen":true}`, staleValidity))
		if code != http.StatusBadRequest || !strings.Contains(string(body["error"]), "body and query disagree") {
			t.Fatalf("POST flags disagreeing query/body uid_validity = %d %v, want 400 body and query disagree", code, body)
		}
		yes := true
		if err := s.SetFlags(ctx, "acc_test", uid, SetFlagsRequest{Mailbox: "INBOX", UIDValidity: staleValidity, Seen: &yes}); !errors.Is(err, ErrUIDValidityChanged) {
			t.Fatalf("Service.SetFlags stale = %v, want ErrUIDValidityChanged", err)
		}
		afterStale, err := s.GetMessage(ctx, "acc_test", uid, "INBOX")
		if err != nil {
			t.Fatal(err)
		}
		if afterStale.Seen || afterStale.Flagged {
			t.Fatalf("stale SetFlags mutated message flags: seen=%v flagged=%v", afterStale.Seen, afterStale.Flagged)
		}

		code, body = doJSON(t, s, http.MethodPost, path, fmt.Sprintf(`{"mailbox":"INBOX","uid_validity":%d,"seen":true}`, actualValidity))
		if code != http.StatusOK {
			t.Fatalf("POST flags matching uid_validity = %d %v, want 200", code, body)
		}
		afterMatch, err := s.GetMessage(ctx, "acc_test", uid, "INBOX")
		if err != nil || !afterMatch.Seen {
			t.Fatalf("matching SetFlags did not mark seen: msg=%+v err=%v", afterMatch, err)
		}

		code, body = doJSON(t, s, http.MethodPost, path, `{"mailbox":"INBOX","seen":false}`)
		if code != http.StatusOK {
			t.Fatalf("POST flags omitted uid_validity = %d %v, want 200", code, body)
		}
		afterUnseen, err := s.GetMessage(ctx, "acc_test", uid, "INBOX")
		if err != nil || afterUnseen.Seen {
			t.Fatalf("omitted SetFlags did not clear seen: msg=%+v err=%v", afterUnseen, err)
		}
	})

	t.Run("attachment_download_http_and_service", func(t *testing.T) {
		base := fmt.Sprintf("/api/v1/mail/messages/acc_test/%d/attachments/%s?mailbox=INBOX", uid, attID)

		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, base, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "invoice-bytes" {
			t.Fatalf("attachment omitted uid_validity = %d %q", rec.Code, rec.Body.String())
		}

		rec = httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s&uid_validity=%d", base, actualValidity), nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "invoice-bytes" {
			t.Fatalf("attachment matching uid_validity = %d %q", rec.Code, rec.Body.String())
		}

		// Stale uid_validity returns 409 JSON conflict on GET, Range GET, and HEAD without leaking bytes.
		for _, tc := range []struct {
			name   string
			method string
			rangeH string
		}{
			{"GET", http.MethodGet, ""},
			{"Range GET", http.MethodGet, "bytes=0-3"},
			{"HEAD", http.MethodHead, ""},
		} {
			req := httptest.NewRequest(tc.method, fmt.Sprintf("%s&uid_validity=%d", base, staleValidity), nil)
			if tc.rangeH != "" {
				req.Header.Set("Range", tc.rangeH)
			}
			rec = httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusConflict || bytes.Contains(rec.Body.Bytes(), []byte("invoice-bytes")) {
				t.Fatalf("attachment stale %s = %d %q, want 409 without payload", tc.name, rec.Code, rec.Body.String())
			}
			if tc.method != http.MethodHead {
				var errBody map[string]string
				if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil || errBody["code"] != "mail_uid_validity_changed" {
					t.Fatalf("attachment stale %s body = %q (%v), want mail_uid_validity_changed", tc.name, rec.Body.String(), err)
				}
			}
		}

		// Direct Service.FetchAttachment (omitted validity) and FetchAttachmentWithValidity (stale).
		if _, data, err := s.FetchAttachment(ctx, "acc_test", uid, "INBOX", attID, MaxSavedAttachment); err != nil || string(data) != "invoice-bytes" {
			t.Fatalf("Service.FetchAttachment omitted = %q, %v", data, err)
		}
		if _, data, err := s.FetchAttachmentWithValidity(ctx, "acc_test", uid, "INBOX", staleValidity, attID, MaxSavedAttachment); !errors.Is(err, ErrUIDValidityChanged) || data != nil {
			t.Fatalf("Service.FetchAttachmentWithValidity stale = data:%q err:%v", data, err)
		}

		rec = httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, base+"&uid_validity=-1", nil))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid uid_validity") {
			t.Fatalf("attachment invalid uid_validity = %d %q, want 400 invalid uid_validity", rec.Code, rec.Body.String())
		}
	})

	t.Run("mail_send_attachment_uid_validity", func(t *testing.T) {
		var sent int
		s.sendMail = func(context.Context, *MailAccount, string, []string, []byte) error {
			sent++
			return nil
		}
		approveAll := func(context.Context, string, json.RawMessage) bool { return true }
		staleSend, _ := json.Marshal(map[string]any{
			"account_id": "acc_test",
			"to":         []map[string]string{{"email": "bob@example.com"}},
			"subject":    "Fwd",
			"text":       "see file",
			"attachments": []map[string]any{{
				"account_id":    "acc_test",
				"mailbox":       "INBOX",
				"uid":           uid,
				"uid_validity":  staleValidity,
				"attachment_id": attID,
				"filename":      "note.txt",
			}},
		})
		res := s.Call(ctx, ToolSend, staleSend, approveAll)
		text := resultText(t, res)
		if !res.IsError || !strings.Contains(text, "mail_uid_validity_changed") || sent != 0 {
			t.Fatalf("mail_send stale attachment = isErr:%v text:%q sent:%d", res.IsError, text, sent)
		}

		okSend, _ := json.Marshal(map[string]any{
			"account_id": "acc_test",
			"to":         []map[string]string{{"email": "bob@example.com"}},
			"subject":    "Fwd",
			"text":       "see file",
			"attachments": []map[string]any{{
				"account_id":    "acc_test",
				"mailbox":       "INBOX",
				"uid":           uid,
				"uid_validity":  actualValidity,
				"attachment_id": attID,
				"filename":      "note.txt",
			}},
		})
		if res := s.Call(ctx, ToolSend, okSend, approveAll); res.IsError || sent != 1 {
			t.Fatalf("mail_send matching attachment = %+v sent:%d", res, sent)
		}
	})
}
