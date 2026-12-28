package program

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	portable "github.com/nwverse/persona-extensions/extensions/mail/internal/mail"
	"github.com/nwverse/persona-extensions/extensions/mail/internal/program/internal/i18n"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Methods exposes the connector protocol and the existing authenticated Mail routes.
func (s *Service) Methods(rawManifest []byte) ext.Handler {
	var manifest wire.ConnectorManifest
	var m wire.Manifest
	if err := json.Unmarshal(rawManifest, &m); err != nil {
		panic(err)
	}
	b, _ := json.Marshal(m.Contributes.Connectors[0])
	if err := json.Unmarshal(b, &manifest); err != nil {
		panic(err)
	}
	manifest.Protocol = 2
	var actions, reads wire.ConnectorTools
	for _, tool := range s.Tools() {
		if tool.Name == ToolMove || tool.Name == ToolSend {
			actions.Tools = append(actions.Tools, tool)
		} else {
			reads.Tools = append(reads.Tools, tool)
		}
	}
	handler := s.Handler()
	var pending moves
	var applied writes[mailwire.Result]
	methods := ext.Methods{
		"manifest": strictMethod(false, true, func(context.Context, wire.ConnectorParams) (wire.ConnectorManifest, error) { return manifest, nil }),
		"status": strictMethod(false, true, func(context.Context, wire.ConnectorParams) (wire.ConnectorStatus, error) {
			return wire.ConnectorStatus{State: wire.ConnectorStateOk}, nil
		}),
		"tools.list":   strictMethod(false, true, func(context.Context, wire.ConnectorParams) (wire.ConnectorTools, error) { return reads, nil }),
		"actions.list": strictMethod(false, true, func(context.Context, wire.ConnectorParams) (wire.ConnectorTools, error) { return actions, nil }),
		"tools.call": strictMethod(false, true, func(ctx context.Context, p mailwire.Call) (wire.ConnectorCallResult, error) {
			if p.Name == ToolSend || p.Name == ToolMove {
				return wire.ConnectorCallResult{}, ext.Unsupported(p.Name)
			}
			result := s.Call(i18n.With(ctx, i18n.Lang(p.Language)), p.Name, p.Args, nil)
			if result.IsError {
				return wire.ConnectorCallResult{}, errors.New(result.Content[0].Text)
			}
			return wire.ConnectorCallResult{Text: result.Content[0].Text}, nil
		}),
		"tools.json": strictMethod(false, true, func(ctx context.Context, p mailwire.Call) (mailwire.JSONResult, error) {
			raw, ok, err := s.CallJSON(ctx, p.Name, p.Args)
			return mailwire.JSONResult{Data: raw, Available: ok}, err
		}),
		"actions.describe": strictMethod(false, true, func(ctx context.Context, p mailwire.Call) (mailwire.Approval, error) {
			ctx = i18n.With(ctx, i18n.Lang(p.Language))
			out := mailwire.Approval{Action: wire.ConnectorAction{Name: p.Name}}
			switch p.Name {
			case ToolMove:
				summary, apply, err := s.PrepareMove(ctx, p.Args)
				if err != nil {
					return out, moveRPCError(ctx, err)
				}
				out.Summary, out.Token = summary, pending.add(p.Args, apply)
			case ToolSend:
				d, err := portable.ParseSend(p.Args)
				if err != nil {
					return out, err
				}
				out.Summary = portable.SendSummary(d)
				if len(d.Attachments) > 0 {
					out.Files = attachmentSummary(ctx, d)
				}
			default:
				return out, ext.Unsupported(p.Name)
			}
			return out, nil
		}),
		"actions.do": strictMethod(false, true, func(ctx context.Context, p mailwire.Apply) (mailwire.Result, error) {
			ctx = i18n.With(ctx, i18n.Lang(p.Language))
			if strings.TrimSpace(p.RequestID) == "" {
				return mailwire.Result{}, ext.Unsupported("request_id required")
			}
			fp, err := actionFingerprint(p)
			if err != nil {
				return mailwire.Result{}, &ext.Error{Code: "invalid_params", Message: "invalid action arguments: " + err.Error()}
			}
			return applied.do(p.RequestID, p.Name, fp, func() (mailwire.Result, error) {
				var out mailwire.Result
				switch p.Name {
				case ToolMove:
					apply := pending.take(p.Token, p.Args)
					if apply == nil {
						return out, moveRPCError(ctx, moveApprovalRequired)
					}
					result, err := apply(ctx)
					if err != nil {
						return out, moveRPCError(ctx, err)
					}
					raw, err := json.Marshal(result)
					out.Text = string(raw)
					return out, err
				case ToolSend:
					result, ref := s.CallApprovedSend(ctx, p.Args, func(context.Context, string, json.RawMessage) bool { return p.FilesApproved })
					out.Text, out.Failed, out.MessageRef = result.Content[0].Text, result.IsError, ref
					return out, nil
				}
				return out, ext.Unsupported(p.Name)
			})
		}),
		"archive.changes": strictMethod(false, true, s.changes),
		"mail.http": strictMethod(false, false, func(ctx context.Context, p mailwire.HTTPRequest) (mailwire.HTTPResponse, error) {
			lang := i18n.Lang(p.Language)
			r, err := http.NewRequestWithContext(i18n.With(ctx, lang), p.Method, p.URI, bytes.NewReader(p.Body))
			if err != nil {
				return mailwire.HTTPResponse{}, err
			}
			if p.Header != nil {
				r.Header = p.Header
			}
			limit := int64(maxMessageResponseBytes)
			if isAttachmentRequest(r) {
				limit = maxAttachmentHTTPResponseBytes
			}
			recLang := lang
			if recLang == "" {
				recLang = i18n.FromRequest(r)
			}
			w := newBoundedResponseRecorder(limit, r.Method == http.MethodHead)
			w.lang = recLang
			handler.ServeHTTP(localWriter{w, lang}, r)
			return w.response(), nil
		}),
		"mail.accounts": strictMethod(false, true, func(context.Context, wire.Empty) ([]MailAccount, error) { return s.ListAccounts() }),
		"mail.add":      strictMethod(false, true, func(_ context.Context, p AddAccountRequest) (*MailAccount, error) { return s.AddAccount(p) }),
		"mail.delete": strictMethod(false, true, func(_ context.Context, p mailwire.MessageRef) (wire.Empty, error) {
			return wire.Empty{}, s.DeleteAccount(p.Account.String())
		}),
		"mail.export": strictMethod(false, true, func(_ context.Context, p mailwire.MessageRef) ([]byte, error) {
			return s.ExportAccount(p.Account.String())
		}),
		"mail.import": strictMethod(false, true, func(_ context.Context, data []byte) (*MailAccount, error) { return s.ImportAccount(data) }),
		"mail.folders": strictMethod(false, true, func(ctx context.Context, p mailwire.MessageRef) ([]string, error) {
			return s.IntakeMailboxes(ctx, p.Account.String())
		}),
		"mail.list": strictMethod(false, true, s.ListMessages),
		"mail.message": strictMethod(false, true, func(ctx context.Context, p messageRefParams) (mailwire.Body, error) {
			validity, err := p.validity()
			if err != nil {
				return mailwire.Body{}, err
			}
			m, err := s.GetMessageWithValidity(ctx, p.Account.String(), p.UID, p.Mailbox, validity)
			return mailwire.Body{Message: m, Degraded: m != nil && m.BodyDegraded}, err
		}),
		"mail.flags": strictMethod(false, true, func(ctx context.Context, p mailwire.MessageRef) (map[uint32]bool, error) {
			return s.SeenFlags(ctx, p.Account.String(), p.Mailbox, p.UIDs)
		}),
		"mail.file": strictMethod(false, true, func(ctx context.Context, p messageRefParams) (mailwire.File, error) {
			validity, err := p.validity()
			if err != nil {
				return mailwire.File{}, err
			}
			a, data, err := s.FetchAttachmentWithValidity(ctx, p.Account.String(), p.UID, p.Mailbox, validity, p.Attachment.String(), min(p.Max, MaxSavedAttachment))
			return mailwire.File{Metadata: a, Data: data}, err
		}),
		"mail.reply":    strictMethod(false, true, func(ctx context.Context, p SendRequest) (wire.Empty, error) { return wire.Empty{}, s.Send(ctx, p) }),
		"mail.guide":    strictMethod(false, true, func(_ context.Context, p [2]string) (string, error) { return s.PasswordGuide(p[0], p[1]), nil }),
		"mail.readable": strictMethod(false, true, func(_ context.Context, html string) (string, error) { return ReadableText(html), nil }),
		"mail.plain":    strictMethod(false, true, func(_ context.Context, html string) (string, error) { return PlainText(html), nil }),
	}.For(id)
	return func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		out, err := methods(ctx, method, raw)
		if err == nil {
			return out, nil
		}
		if code := mailwire.ErrorCode(err); code != "" {
			return nil, &ext.Error{Code: code, Message: err.Error()}
		}
		var coded interface{ Code() string }
		if errors.As(err, &coded) {
			return nil, &ext.Error{Code: coded.Code(), Message: err.Error()}
		}
		return out, err
	}
}

type localWriter struct {
	http.ResponseWriter
	lang i18n.Lang
}

func (w localWriter) Lang() i18n.Lang { return w.lang }

// maxAttachmentHTTPResponseBytes allows a full MaxSavedAttachment download plus
// modest multipart/byteranges framing while staying safely under the RPC frame limit.
const maxAttachmentHTTPResponseBytes = MaxSavedAttachment + (64 << 10)

var errHTTPResponseTooLarge = errors.New("response too large")

// boundedResponseRecorder captures one mail.http response up to limit bytes.
// If a handler declares or writes past limit, it stops buffering immediately
// and returns a clean 413 JSON response with fresh headers.
type boundedResponseRecorder struct {
	limit       int64
	isHead      bool
	lang        i18n.Lang
	code        int
	header      http.Header
	snapHeader  http.Header
	wroteHeader bool
	overflowed  bool
	body        bytes.Buffer
}

func newBoundedResponseRecorder(limit int64, isHead bool) *boundedResponseRecorder {
	return &boundedResponseRecorder{
		limit:  limit,
		isHead: isHead,
		code:   http.StatusOK,
		header: make(http.Header),
	}
}

func (r *boundedResponseRecorder) Header() http.Header { return r.header }

func (r *boundedResponseRecorder) WriteHeader(code int) {
	if code >= 100 && code <= 199 && code != http.StatusSwitchingProtocols {
		return
	}
	if r.wroteHeader {
		return
	}
	r.wroteHeader = true
	r.code = code
	r.snapHeader = r.header.Clone()
	if !r.isHead {
		if cl := r.snapHeader.Get("Content-Length"); cl != "" {
			if n, err := strconv.ParseInt(strings.TrimSpace(cl), 10, 64); err == nil && n > r.limit {
				r.overflowed = true
			}
		}
	}
}

func (r *boundedResponseRecorder) Write(p []byte) (int, error) {
	if r.overflowed {
		return 0, errHTTPResponseTooLarge
	}
	if !r.wroteHeader {
		if r.header.Get("Content-Type") == "" {
			r.header.Set("Content-Type", http.DetectContentType(p))
		}
		r.WriteHeader(http.StatusOK)
		if r.overflowed {
			return 0, errHTTPResponseTooLarge
		}
	}
	if r.isHead {
		return len(p), nil
	}
	if int64(len(p)) > r.limit-int64(r.body.Len()) {
		r.overflowed = true
		r.body = bytes.Buffer{}
		return 0, errHTTPResponseTooLarge
	}
	return r.body.Write(p)
}

func (r *boundedResponseRecorder) response() mailwire.HTTPResponse {
	if r.overflowed {
		h := make(http.Header)
		h.Set("Content-Type", "application/json; charset=utf-8")
		h.Set("X-Content-Type-Options", "nosniff")
		var body []byte
		if !r.isHead {
			lang := r.lang
			if lang == "" {
				lang = i18n.En
			}
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			_ = enc.Encode(map[string]string{
				"code":  "mail_response_too_large",
				"error": i18n.T(lang, "mail-errors.response_too_large"),
			})
			body = buf.Bytes()
		}
		return mailwire.HTTPResponse{
			Code:   http.StatusRequestEntityTooLarge,
			Header: h,
			Body:   body,
		}
	}
	hdr := r.snapHeader
	if hdr == nil {
		hdr = r.header.Clone()
	}
	var body []byte
	if !r.isHead {
		body = r.body.Bytes()
	}
	return mailwire.HTTPResponse{
		Code:   r.code,
		Header: hdr,
		Body:   body,
	}
}

func moveRPCError(ctx context.Context, err error) error {
	failure := moveResponseError(err)
	return &ext.Error{Code: failure.Code(), Message: i18n.Localize(failure, i18n.From(ctx))}
}

// A token names the exact resolved destination and UID set, including the
// folder generation. Never re-resolve a move after the user has approved it.
type moves struct {
	mu      sync.Mutex
	pending map[string]pendingMove
}
type pendingMove struct {
	args    string
	expires time.Time
	apply   mailwire.PreparedMove
}

func canonicalPendingArgs(args json.RawMessage) string {
	if canon, err := portable.CanonicalJSON(args); err == nil {
		return string(canon)
	}
	return string(args)
}

func (m *moves) add(args json.RawMessage, apply mailwire.PreparedMove) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil {
		m.pending = make(map[string]pendingMove)
	}
	now := time.Now()
	for token, p := range m.pending {
		if !now.Before(p.expires) {
			delete(m.pending, token)
		}
	}
	token := rand.Text()
	m.pending[token] = pendingMove{canonicalPendingArgs(args), now.Add(15 * time.Minute), apply}
	return token
}

func (m *moves) take(token string, args json.RawMessage) mailwire.PreparedMove {
	m.mu.Lock()
	defer m.mu.Unlock()
	move := m.pending[token]
	delete(m.pending, token)
	if move.args != canonicalPendingArgs(args) || !time.Now().Before(move.expires) {
		return nil
	}
	return move.apply
}

func WithLanguage(ctx context.Context, lang string) context.Context {
	return i18n.With(ctx, i18n.Lang(lang))
}

// strictMethod decodes RPC params with the shared strict JSON helper.
// Outer connector envelopes keep disallowUnknown=false so hub-injected fields
// (contribution, call_from, approval_protocol, approval_mode, approval_token)
// remain backward compatible, while rejecting trailing tokens, top-level null,
// and duplicate object keys (including SimpleFold case-colliding keys on
// struct-based RPC envelopes).
func strictMethod[P, R any](disallowUnknown, foldKeys bool, f func(context.Context, P) (R, error)) ext.MethodFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if f == nil {
			return nil, ext.UnknownMethod("")
		}
		var p P
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := portable.DecodeStrictJSONFold(raw, &p, disallowUnknown, foldKeys); err != nil {
				return nil, &ext.Error{Code: "invalid_params", Message: "params: " + err.Error()}
			}
		}
		return f(ctx, p)
	}
}

type messageRefParams struct {
	mailwire.MessageRef
	UIDValidity      uint32 `json:"uid_validity,omitempty"`
	UIDValidityCamel uint32 `json:"UIDValidity,omitempty"`
}

func (p messageRefParams) validity() (uint32, error) {
	if p.UIDValidity != 0 && p.UIDValidityCamel != 0 && p.UIDValidity != p.UIDValidityCamel {
		return 0, &ext.Error{Code: "invalid_params", Message: "conflicting uid_validity fields"}
	}
	if p.UIDValidity != 0 {
		return p.UIDValidity, nil
	}
	return p.UIDValidityCamel, nil
}

func actionFingerprint(p mailwire.Apply) (string, error) {
	var canonArgs []byte
	if len(bytes.TrimSpace(p.Args)) == 0 && p.Name != ToolMove && p.Name != ToolSend {
		canonArgs = nil
	} else {
		var err error
		canonArgs, err = portable.CanonicalJSON(p.Args)
		if err != nil {
			return "", err
		}
	}
	h := sha256.New()
	writeLenPrefixed(h, p.Name)
	writeLenPrefixed(h, p.Token)
	if p.FilesApproved {
		writeLenPrefixed(h, "1")
	} else {
		writeLenPrefixed(h, "0")
	}
	writeLenPrefixed(h, string(canonArgs))
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeLenPrefixed(w io.Writer, s string) {
	_, _ = fmt.Fprintf(w, "%d:%s|", len(s), s)
}
