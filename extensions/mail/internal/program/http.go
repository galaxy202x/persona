package program

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	portable "github.com/nwverse/persona-extensions/extensions/mail/internal/mail"
	"github.com/nwverse/persona-extensions/extensions/mail/internal/program/internal/i18n"
)

const (
	// maxErrorRewriteBytes bounds the plain-text error body buffered by jsonErrors
	// when rewriting non-JSON >=400 replies (such as ServeMux 404/405) to JSON.
	maxErrorRewriteBytes = 4 << 10
	// maxMessageResponseBytes caps the serialized JSON size of a single message
	// HTTP response so pathological escaping or metadata cannot exhaust memory
	// or exceed the mail.http RPC frame budget.
	maxMessageResponseBytes = 16 << 20
)

// Handler returns the HTTP handler for /api/v1/mail/... . Authentication is
// done by the hub before requests reach this handler.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/mail/accounts", s.handleListAccounts)
	mux.HandleFunc("POST /api/v1/mail/accounts", s.handleAddAccount)
	mux.HandleFunc("GET /api/v1/mail/oauth/google/config", s.handleGoogleConfig)
	mux.HandleFunc("POST /api/v1/mail/oauth/google/start", s.handleGoogleStart)
	mux.HandleFunc("POST /api/v1/mail/oauth/google/finish", s.handleGoogleFinish)
	mux.HandleFunc("GET /api/v1/mail/oauth/microsoft/config", s.handleMicrosoftConfig)
	mux.HandleFunc("PUT /api/v1/mail/oauth/microsoft/config", s.handleSetMicrosoftConfig)
	mux.HandleFunc("POST /api/v1/mail/oauth/microsoft/start", s.handleMicrosoftStart)
	mux.HandleFunc("POST /api/v1/mail/oauth/microsoft/finish", s.handleMicrosoftFinish)
	mux.HandleFunc("DELETE /api/v1/mail/accounts/{aid}", s.handleDeleteAccount)
	mux.HandleFunc("POST /api/v1/mail/accounts/{aid}/test", s.handleTestAccount)
	mux.HandleFunc("GET /api/v1/mail/accounts/{aid}/mailboxes", s.handleMailboxes)
	mux.HandleFunc("GET /api/v1/mail/messages", s.handleListMessages)
	mux.HandleFunc("GET /api/v1/mail/messages/{aid}/{uid}", s.handleGetMessage)
	mux.HandleFunc("GET /api/v1/mail/messages/{aid}/{uid}/attachments/{attachment}", s.handleAttachment)
	mux.HandleFunc("POST /api/v1/mail/messages/{aid}/{uid}/flags", s.handleSetFlags)
	mux.HandleFunc("POST /api/v1/mail/messages/{aid}/move", s.handleBatchMove)
	mux.HandleFunc("POST /api/v1/mail/messages/{aid}/{uid}/move", s.handleMove)
	mux.HandleFunc("POST /api/v1/mail/send", s.handleSend)
	// ServeMux answers 404/405 in plain text; the API contract is JSON errors.
	// Binary downloads stream directly, retaining ServeContent's Range response headers.
	json := jsonErrors{mux}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if i18n.OfWriter(w) == "" {
			w = localWriter{w, i18n.FromRequest(r)}
		}
		if isAttachmentRequest(r) {
			mux.ServeHTTP(w, r)
			return
		}
		json.ServeHTTP(w, r)
	})
}

// isAttachmentRequest matches GET/HEAD requests to the exact attachment download
// path using Go ServeMux's segment-unescaping and wildcard rules so encoded
// paths cannot falsely bypass jsonErrors or miss the attachment response cap.
func isAttachmentRequest(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), "/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 8 {
		return false
	}
	var segs [8]string
	for i, raw := range parts {
		if raw == "" || raw == "." || raw == ".." {
			return false
		}
		unescaped, err := url.PathUnescape(raw)
		if err != nil {
			unescaped = raw
		}
		segs[i] = unescaped
	}
	return segs[0] == "api" && segs[1] == "v1" && segs[2] == "mail" && segs[3] == "messages" &&
		segs[4] != "/" && segs[5] != "/" && segs[6] == "attachments" && segs[7] != "/"
}

// jsonErrors rewrites ServeMux's plain-text 404/405 responses as
// {"error":"..."} so every failure looks the same to the app, while streaming
// all 2xx/3xx and JSON responses straight through without buffering.
type jsonErrors struct {
	h http.Handler
}

func (j jsonErrors) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec := &statusRecorder{ResponseWriter: w}
	j.h.ServeHTTP(rec, r)
	if rec.passThrough || !rec.headerWritten {
		return
	}
	if rec.body.Len() == 0 {
		w.WriteHeader(rec.status)
		return
	}
	msg := strings.TrimSpace(strings.ToValidUTF8(rec.body.String(), ""))
	if msg == "" {
		msg = http.StatusText(rec.status)
	}
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(rec.status)
	if r.Method == http.MethodHead {
		return
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]string{"error": msg})
}

// statusRecorder passes <400 and JSON responses straight through to w and only
// buffers non-JSON >=400 responses (capped at maxErrorRewriteBytes) for rewriting.
type statusRecorder struct {
	http.ResponseWriter
	status        int
	headerWritten bool
	passThrough   bool
	body          bytes.Buffer
}

// Lang passes on the request's language (i18n.Carrier) without exposing the real writer: Unwrap would let
// http.ResponseController flush past the error-rewrite buffer.
func (r *statusRecorder) Lang() i18n.Lang { return i18n.OfWriter(r.ResponseWriter) }

func (r *statusRecorder) Flush() {
	if r.passThrough {
		if f, ok := r.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
	}
}

func isJSONContentType(ct string) bool {
	if ct == "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && (mt == "application/json" || strings.HasSuffix(mt, "+json"))
}

func (r *statusRecorder) WriteHeader(status int) {
	if status >= 100 && status <= 199 && status != http.StatusSwitchingProtocols {
		r.ResponseWriter.WriteHeader(status)
		return
	}
	if r.headerWritten {
		return
	}
	r.headerWritten = true
	r.status = status
	if status < 400 || isJSONContentType(r.Header().Get("Content-Type")) {
		r.passThrough = true
		r.ResponseWriter.WriteHeader(status)
	}
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if !r.headerWritten {
		r.headerWritten = true
		r.status = http.StatusOK
		r.passThrough = true
		return r.ResponseWriter.Write(b)
	}
	if r.passThrough {
		return r.ResponseWriter.Write(b)
	}
	if rem := maxErrorRewriteBytes - r.body.Len(); rem > 0 {
		take := min(len(b), rem)
		_, _ = r.body.Write(b[:take])
	}
	return len(b), nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, err error) {
	var unknown *UnknownAccountError
	var incomplete *IncompleteSearchError
	var unreachable *UnreachableError
	var tooLarge *MessageTooLargeError
	var validity *UIDValidityError
	switch {
	case errors.As(err, &unknown):
		writeCode(w, status, unknown.Code(), unknown)
		return
	case errors.As(err, &incomplete):
		writeCode(w, status, incomplete.Code(), incomplete)
		return
	case errors.As(err, &unreachable):
		writeCode(w, status, unreachable.Code(), unreachable)
		return
	case errors.As(err, &tooLarge):
		writeCode(w, status, tooLarge.Code(), localizedMessageTooLarge{tooLarge})
		return
	case errors.Is(err, ErrMessageTooLarge):
		writeCode(w, status, "mail_message_too_large", localizedMessageTooLarge{&MessageTooLargeError{Limit: portable.MaxMessageBytes}})
		return
	case errors.Is(err, ErrAttachmentTooLarge):
		writeCode(w, status, "mail_attachment_too_large", localizedAttachmentTooLarge{err})
		return
	case errors.As(err, &validity):
		writeCode(w, status, validity.Code(), validity)
		return
	case errors.Is(err, ErrUIDValidityChanged):
		writeCode(w, status, "mail_uid_validity_changed", err)
		return
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// statusFor maps service errors onto HTTP status codes.
func statusFor(err error) int {
	msg := err.Error()
	var ue userError
	var unknown *UnknownAccountError
	var incomplete *IncompleteSearchError
	var unreachable *UnreachableError
	var tooLarge *MessageTooLargeError
	var validity *UIDValidityError
	switch {
	case errors.As(err, &unknown):
		return unknown.HTTPStatus()
	case errors.As(err, &incomplete):
		return incomplete.HTTPStatus()
	case errors.As(err, &unreachable):
		return unreachable.HTTPStatus()
	case errors.As(err, &tooLarge):
		return tooLarge.HTTPStatus()
	case errors.As(err, &validity):
		return validity.HTTPStatus()
	case errors.Is(err, ErrUIDValidityChanged):
		return http.StatusConflict
	case errors.Is(err, ErrMessageTooLarge), errors.Is(err, ErrAttachmentTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.As(err, &ue):
		return http.StatusBadRequest
	case strings.Contains(msg, "not found"),
		strings.Contains(msg, "unknown mailbox"):
		return http.StatusNotFound
	case errors.Is(err, ErrAccountExists):
		return http.StatusConflict
	case strings.Contains(msg, "is required"),
		strings.Contains(msg, "invalid"),
		strings.Contains(msg, "unknown mail provider"),
		strings.Contains(msg, "not configured"),
		strings.Contains(msg, "start again"),
		strings.Contains(msg, "not granted"),
		strings.Contains(msg, "no recipients"):
		return http.StatusBadRequest
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout
	default:
		return http.StatusBadGateway
	}
}

func (s *Service) fail(w http.ResponseWriter, err error) {
	writeError(w, statusFor(err), err)
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeBodyOptions(w, r, v, false)
}

func decodeOptionalBody(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeBodyOptions(w, r, v, true)
}

func decodeBodyOptions(w http.ResponseWriter, r *http.Request, v any, allowEmpty bool) bool {
	if r.Body == nil {
		if allowEmpty {
			return true
		}
		writeError(w, http.StatusBadRequest, errors.New("invalid JSON body: empty body"))
		return false
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid JSON body: "+err.Error()))
		return false
	}
	if allowEmpty && len(bytes.TrimSpace(raw)) == 0 {
		return true
	}
	if err := portable.DecodeStrictJSON(raw, v, true); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid JSON body: "+err.Error()))
		return false
	}
	return true
}

func parseOptionalUIDValidity(q url.Values) (uint32, error) {
	vals := q["uid_validity"]
	if len(vals) == 0 {
		return 0, nil
	}
	if len(vals) > 1 {
		return 0, errors.New("invalid uid_validity")
	}
	raw := strings.TrimSpace(vals[0])
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		return 0, errors.New("invalid uid_validity")
	}
	return uint32(v), nil
}

func (s *Service) handleListAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := s.ListAccounts()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": accounts})
}

func (s *Service) handleAddAccount(w http.ResponseWriter, r *http.Request) {
	var req AddAccountRequest
	if !decodeBody(w, r, &req) {
		return
	}
	account, err := s.AddAccount(req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": account})
}

func (s *Service) handleGoogleStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LoginHint string `json:"login_hint"`
	}
	if !decodeOptionalBody(w, r, &req) {
		return
	}
	start, err := s.StartGoogleOAuth(req.LoginHint)
	if errors.Is(err, errGoogleNotConfigured) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": googleNotConfiguredText(r), "code": "google_not_configured"})
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, start)
}

func (s *Service) handleGoogleFinish(w http.ResponseWriter, r *http.Request) {
	var req OAuthFinishRequest
	if !decodeBody(w, r, &req) {
		return
	}
	account, err := s.FinishGoogleOAuth(r.Context(), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": account})
}

func (s *Service) handleGoogleConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.GoogleConfig())
}

func (s *Service) handleMicrosoftConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.MicrosoftConfig(r.Context()))
}

// handleSetMicrosoftConfig keeps the client ID the user registered in Entra ({"client_id": ""} forgets it).
func (s *Service) handleSetMicrosoftConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClientID string `json:"client_id"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := s.SetMicrosoftClientID(r.Context(), req.ClientID); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.MicrosoftConfig(r.Context()))
}

func (s *Service) handleMicrosoftStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LoginHint string `json:"login_hint"`
	}
	if !decodeOptionalBody(w, r, &req) {
		return
	}
	start, err := s.StartMicrosoftOAuth(r.Context(), req.LoginHint)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, start)
}

func (s *Service) handleMicrosoftFinish(w http.ResponseWriter, r *http.Request) {
	var req OAuthFinishRequest
	if !decodeBody(w, r, &req) {
		return
	}
	account, err := s.FinishMicrosoftOAuth(r.Context(), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": account})
}

func (s *Service) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	if err := s.DeleteAccount(r.PathValue("aid")); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleTestAccount(w http.ResponseWriter, r *http.Request) {
	if err := s.TestAccount(r.PathValue("aid")); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleMailboxes(w http.ResponseWriter, r *http.Request) {
	boxes, err := s.Mailboxes(r.Context(), r.PathValue("aid"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if boxes == nil {
		boxes = []Mailbox{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"mailboxes": boxes})
}

func (s *Service) handleListMessages(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	before, _ := strconv.ParseUint(q.Get("before_uid"), 10, 32)
	res, err := s.ListMessages(r.Context(), ListOptions{
		AccountID: MailAccountID(q.Get("account_id")),
		Mailbox:   q.Get("mailbox"),
		Limit:     limit,
		BeforeUID: uint32(before),
		Query:     q.Get("q"),
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	if res.Messages == nil {
		res.Messages = []MailSummary{}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleGetMessage(w http.ResponseWriter, r *http.Request) {
	uid, err := strconv.ParseUint(r.PathValue("uid"), 10, 32)
	if err != nil || uid == 0 {
		writeError(w, http.StatusBadRequest, errors.New("invalid uid"))
		return
	}
	validity, err := parseOptionalUIDValidity(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	msg, err := s.GetMessageWithValidity(r.Context(), r.PathValue("aid"), uint32(uid), r.URL.Query().Get("mailbox"), validity)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n := encodedMessageResponseLen(msg, false); n > maxMessageResponseBytes {
		writeError(w, http.StatusRequestEntityTooLarge, &MessageTooLargeError{Size: n, Limit: maxMessageResponseBytes})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": msg})
}

// encodedMessageResponseLen returns the exact byte length that json.NewEncoder
// (with SetEscapeHTML(escapeHTML)) writes for map[string]any{"message": msg},
// without allocating an intermediate JSON buffer.
func encodedMessageResponseLen(msg *MailMessage, escapeHTML bool) int64 {
	const wrapperLen = int64(len(`{"message":}`) + 1) // includes trailing '\n'
	if msg == nil {
		return wrapperLen + 4 // null
	}
	n := wrapperLen + 2 // '{' and '}'
	n += int64(len(`"account_id":`)) + jsonStringLen(msg.AccountID.String(), escapeHTML)
	n += int64(len(`,"mailbox":`)) + jsonStringLen(msg.Mailbox, escapeHTML)
	n += int64(len(`,"uid":`)) + jsonUintLen(uint64(msg.UID))
	n += int64(len(`,"message_id":`)) + jsonStringLen(msg.MessageID.String(), escapeHTML)
	n += int64(len(`,"subject":`)) + jsonStringLen(msg.Subject, escapeHTML)
	n += int64(len(`,"from":`)) + jsonAddressLen(msg.From, escapeHTML)
	n += int64(len(`,"to":`)) + jsonAddressesLen(msg.To, escapeHTML)
	n += int64(len(`,"date":`)) + jsonStringLen(msg.Date, escapeHTML)
	n += int64(len(`,"snippet":`)) + jsonStringLen(msg.Snippet, escapeHTML)
	n += int64(len(`,"seen":`)) + jsonBoolLen(msg.Seen)
	n += int64(len(`,"answered":`)) + jsonBoolLen(msg.Answered)
	n += int64(len(`,"flagged":`)) + jsonBoolLen(msg.Flagged)
	n += int64(len(`,"has_attachments":`)) + jsonBoolLen(msg.HasAttach)
	n += int64(len(`,"cc":`)) + jsonAddressesLen(msg.Cc, escapeHTML)
	n += int64(len(`,"text":`)) + jsonStringLen(msg.Text, escapeHTML)
	n += int64(len(`,"html":`)) + jsonStringLen(msg.HTML, escapeHTML)
	n += int64(len(`,"attachments":`)) + jsonAttachmentsLen(msg.Attachments, escapeHTML)
	n += int64(len(`,"in_reply_to":`)) + jsonStringLen(msg.InReplyTo, escapeHTML)
	n += int64(len(`,"references":`)) + jsonStringsLen(msg.References, escapeHTML)
	if msg.OpenURL != "" {
		n += int64(len(`,"open_url":`)) + jsonStringLen(msg.OpenURL, escapeHTML)
	}
	return n
}

func jsonBoolLen(b bool) int64 {
	if b {
		return 4
	}
	return 5
}

func jsonIntLen(v int64) int64 {
	var buf [24]byte
	return int64(len(strconv.AppendInt(buf[:0], v, 10)))
}

func jsonUintLen(v uint64) int64 {
	var buf [24]byte
	return int64(len(strconv.AppendUint(buf[:0], v, 10)))
}

var (
	asciiJSONLen         [utf8.RuneSelf]int64
	asciiJSONLenHTML     [utf8.RuneSelf]int64
	invalidUTF8JSONBytes int64
	lineSepJSONBytes     int64
)

func init() {
	measure := func(s string, escapeHTML bool) int64 {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(escapeHTML)
		_ = enc.Encode(s)
		// Subtract surrounding quotes and trailing '\n'.
		return int64(buf.Len() - 3)
	}
	for b := range utf8.RuneSelf {
		s := string([]byte{byte(b)})
		asciiJSONLen[b] = measure(s, false)
		asciiJSONLenHTML[b] = measure(s, true)
	}
	invalidUTF8JSONBytes = measure("\xff", false)
	lineSepJSONBytes = measure("\u2028", false)
}

func jsonStringLen(s string, escapeHTML bool) int64 {
	table := &asciiJSONLen
	if escapeHTML {
		table = &asciiJSONLenHTML
	}
	n := int64(2)
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			n += table[b]
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			n += invalidUTF8JSONBytes
		} else if r == '\u2028' || r == '\u2029' {
			n += lineSepJSONBytes
		} else {
			n += int64(size)
		}
		i += size
	}
	return n
}

func jsonAddressLen(a Address, escapeHTML bool) int64 {
	return int64(len(`{"name":,"email":}`)) + jsonStringLen(a.Name, escapeHTML) + jsonStringLen(a.Email, escapeHTML)
}

func jsonAddressesLen(list []Address, escapeHTML bool) int64 {
	if list == nil {
		return 4
	}
	n := int64(2)
	for i, a := range list {
		if i > 0 {
			n++
		}
		n += jsonAddressLen(a, escapeHTML)
	}
	return n
}

func jsonAttachmentsLen(list []Attachment, escapeHTML bool) int64 {
	if list == nil {
		return 4
	}
	n := int64(2)
	for i, a := range list {
		if i > 0 {
			n++
		}
		n += int64(len(`{"id":,"filename":,"mime":,"size":}`)) +
			jsonStringLen(a.ID.String(), escapeHTML) +
			jsonStringLen(a.Filename, escapeHTML) +
			jsonStringLen(a.Mime, escapeHTML) +
			jsonIntLen(a.Size)
	}
	return n
}

func jsonStringsLen(list []string, escapeHTML bool) int64 {
	if list == nil {
		return 4
	}
	n := int64(2)
	for i, s := range list {
		if i > 0 {
			n++
		}
		n += jsonStringLen(s, escapeHTML)
	}
	return n
}

func (s *Service) handleSetFlags(w http.ResponseWriter, r *http.Request) {
	uid, err := strconv.ParseUint(r.PathValue("uid"), 10, 32)
	if err != nil || uid == 0 {
		writeError(w, http.StatusBadRequest, errors.New("invalid uid"))
		return
	}
	qValidity, err := parseOptionalUIDValidity(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	var req SetFlagsRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if qValidity != 0 {
		if req.UIDValidity != 0 && req.UIDValidity != qValidity {
			writeError(w, http.StatusBadRequest, errors.New("invalid uid_validity: body and query disagree"))
			return
		}
		if req.UIDValidity == 0 {
			req.UIDValidity = qValidity
		}
	}
	if err := s.SetFlags(r.Context(), r.PathValue("aid"), uint32(uid), req); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleMove(w http.ResponseWriter, r *http.Request) {
	uid, err := strconv.ParseUint(r.PathValue("uid"), 10, 32)
	if err != nil || uid == 0 {
		writeCode(w, http.StatusBadRequest, "invalid_params", invalidMove)
		return
	}
	var req MoveRequest
	if !decodeBody(w, r, &req) {
		return
	}
	result, err := s.moveMessage(r.Context(), r.PathValue("aid"), uint32(uid), req)
	if err != nil {
		failure := moveResponseError(err)
		writeCode(w, failure.HTTPStatus(), failure.Code(), failure)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Service) handleBatchMove(w http.ResponseWriter, r *http.Request) {
	var req BatchMoveRequest
	if !decodeBody(w, r, &req) {
		return
	}
	result, err := s.moveMessages(r.Context(), r.PathValue("aid"), req)
	if err != nil {
		failure := moveResponseError(err)
		writeCode(w, failure.HTTPStatus(), failure.Code(), failure)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Service) handleSend(w http.ResponseWriter, r *http.Request) {
	var req SendRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if err := s.Send(r.Context(), req); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func writeCode(w http.ResponseWriter, status int, code string, err error) {
	writeJSON(w, status, map[string]string{"error": i18n.Localize(err, i18n.OfWriter(w)), "code": code})
}
