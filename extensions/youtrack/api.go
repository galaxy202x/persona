package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const maxResponseBytes = 4 << 20

var (
	errToken         = errors.New("YouTrack rejected the permanent token; replace it in extension settings")
	errInvalidToken  = errors.New("YouTrack permanent token contains unsupported whitespace or control characters")
	errUnavailable   = errors.New("YouTrack could not be reached; try again later")
	errNotFound      = errors.New("YouTrack could not find that issue or project")
	errRateLimited   = errors.New("YouTrack rate limit reached; try again later")
	errNotConfigured = errors.New("YouTrack instance URL and permanent token are not configured")
)

type client struct {
	base         string
	baseURL      *url.URL
	token        string
	tokenInvalid bool
	http         *http.Client
}

func newClient(base, token string) *client {
	cleanBase := strings.TrimRight(strings.TrimSpace(base), "/")
	var parsedBase *url.URL
	if cleanBase != "" {
		if u, err := url.Parse(cleanBase); err == nil && u != nil && u.Scheme != "" && u.Host != "" && u.User == nil {
			parsedBase = u
		}
	}
	parsedToken, err := parseToken(token)
	return &client{
		base:         cleanBase,
		baseURL:      parsedBase,
		token:        parsedToken,
		tokenInvalid: err != nil,
		http:         ext.NewSafeHTTPClient(20 * time.Second),
	}
}

func (c *client) configured() bool {
	return c != nil && c.base != "" && c.baseURL != nil && c.token != "" && !c.tokenInvalid
}

// asciiFoldByte lowercases only ASCII A-Z bytes; multi-byte Unicode runes are
// never rewritten, so byte offsets stay valid in the original string.
func asciiFoldByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func asciiWordAt(s string, i int, word string) bool {
	if i < 0 || i+len(word) > len(s) {
		return false
	}
	for k := 0; k < len(word); k++ {
		if asciiFoldByte(s[i+k]) != word[k] {
			return false
		}
	}
	return true
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isSecretStop(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '"' || b == '\'' || b == ')' || b == ']' || b == ';' || b == ','
}

// redactHeaderValue scans the original error bytes for an ASCII case-insensitive
// authorization header keyword and replaces only the secret value span, including
// quoted credential values and optional scheme prefixes. It never lowercases the
// whole string and reuses offsets into the original bytes, which keeps multi-byte
// runes such as U+023A (whose lowercase form changes byte length) from shifting
// slices or leaking.
func redactHeaderValue(text, keyword string, header bool) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isWordByte(text[i-1])
		if !prevWord && asciiWordAt(text, i, keyword) {
			j := i + len(keyword)
			k := j
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			sawColon := false
			if k < len(text) && text[k] == ':' {
				sawColon = true
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
			}
			if k > j && (!header || sawColon) {
				if header && (keyword == "authorization" || keyword == "proxy-authorization") {
					// Skip optional scheme token (e.g. Bearer, Basic, Digest) followed by whitespace.
					sEnd := k
					for sEnd < len(text) && isASCIIAlpha(text[sEnd]) {
						sEnd++
					}
					if sEnd > k && sEnd < len(text) && (text[sEnd] == ' ' || text[sEnd] == '\t') {
						afterWS := sEnd
						for afterWS < len(text) && (text[afterWS] == ' ' || text[afterWS] == '\t') {
							afterWS++
						}
						if afterWS < len(text) && text[afterWS] != '\r' && text[afterWS] != '\n' && text[afterWS] != ';' && text[afterWS] != ',' {
							k = afterWS
						}
					}
				}
				if k < len(text) && (text[k] == '"' || text[k] == '\'') {
					quote := text[k]
					end := k + 1
					for end < len(text) && text[end] != quote && text[end] != '\r' && text[end] != '\n' {
						end++
					}
					if end < len(text) && text[end] == quote {
						end++
					}
					b.WriteString(text[i:k])
					b.WriteString("[REDACTED]")
					i = end
					continue
				}
				end := k
				for end < len(text) && !isSecretStop(text[end]) {
					end++
				}
				if end > k {
					b.WriteString(text[i:k])
					b.WriteString("[REDACTED]")
					i = end
					continue
				}
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// redactURLUserInfo replaces the userinfo span between scheme:// and the final
// '@' before the path, so passwords containing '@' stay hidden.
func redactURLUserInfo(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiWordAt(text, i, "://") {
			start := i + 3
			sep := start
			for sep < len(text) && text[sep] != '/' && text[sep] != '?' && text[sep] != '#' &&
				text[sep] != ' ' && text[sep] != '\t' && text[sep] != '"' && text[sep] != '\'' {
				// Keep scanning past every '@' so an '@' inside a password is covered.
				sep++
			}
			if at := strings.LastIndex(text[start:sep], "@"); at >= 0 {
				b.WriteString(text[i : i+3])
				b.WriteString("[REDACTED]@")
				i = start + at + 1
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

func addSecretVariants(dst map[string]struct{}, s string) {
	if s == "" {
		return
	}
	dst[s] = struct{}{}
	if q := url.QueryEscape(s); q != "" {
		dst[q] = struct{}{}
	}
	if p := url.PathEscape(s); p != "" {
		dst[p] = struct{}{}
	}
}

func collectProxyURLSecrets(dst map[string]struct{}, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.User == nil {
		return
	}
	if idx := strings.Index(raw, "://"); idx >= 0 {
		rest := raw[idx+3:]
		if end := strings.IndexAny(rest, "/?#"); end >= 0 {
			rest = rest[:end]
		}
		if at := strings.LastIndexByte(rest, '@'); at >= 0 {
			if rawAuthUI := rest[:at]; rawAuthUI != "" {
				dst[rawAuthUI] = struct{}{}
				if uPart, pPart, ok := strings.Cut(rawAuthUI, ":"); ok {
					if uPart != "" {
						dst[uPart] = struct{}{}
					}
					if pPart != "" {
						dst[pPart] = struct{}{}
					}
				}
			}
		}
	}
	if rawUI := u.User.String(); rawUI != "" {
		dst[rawUI] = struct{}{}
		if uPart, pPart, ok := strings.Cut(rawUI, ":"); ok {
			if uPart != "" {
				dst[uPart] = struct{}{}
			}
			if pPart != "" {
				dst[pPart] = struct{}{}
			}
		}
	}
	addSecretVariants(dst, u.User.Username())
	if pass, ok := u.User.Password(); ok {
		addSecretVariants(dst, pass)
	}
}

func redactSecrets(text, token string) string {
	secretSet := map[string]struct{}{}
	addSecretVariants(secretSet, token)
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		collectProxyURLSecrets(secretSet, os.Getenv(envKey))
	}
	if len(secretSet) > 0 {
		secrets := make([]string, 0, len(secretSet))
		for s := range secretSet {
			secrets = append(secrets, s)
		}
		sort.Slice(secrets, func(i, j int) bool {
			if len(secrets[i]) != len(secrets[j]) {
				return len(secrets[i]) > len(secrets[j])
			}
			return secrets[i] < secrets[j]
		})
		for _, s := range secrets {
			text = strings.ReplaceAll(text, s, "[REDACTED]")
		}
	}
	text = redactHeaderValue(text, "proxy-authorization", true)
	text = redactHeaderValue(text, "authorization", true)
	text = redactHeaderValue(text, "x-api-key", true)
	text = redactHeaderValue(text, "bearer", false)
	text = redactHeaderValue(text, "basic", false)
	text = redactURLUserInfo(text)
	return text
}

func sanitizeTransportError(ctx context.Context, err error, token string) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
	}
	return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), token))
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	return c.doRequest(ctx, method, path, query, in, out, false)
}

// doList accepts an empty body or JSON null, which YouTrack returns for an
// empty collection, while object endpoints fail closed on them.
func (c *client) doList(ctx context.Context, method, path string, query url.Values, in, out any) error {
	return c.doRequest(ctx, method, path, query, in, out, true)
}

func (c *client) doRequest(ctx context.Context, method, path string, query url.Values, in, out any, acceptEmpty bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil {
		return errNotConfigured
	}
	if c.tokenInvalid {
		return errInvalidToken
	}
	if !c.configured() {
		return errNotConfigured
	}
	if err := ctx.Err(); err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\") {
		return errors.New("refusing to send YouTrack credentials to an invalid request path")
	}
	target, err := url.Parse(c.base + path)
	if err != nil || target == nil || !ext.SameOrigin(target, c.baseURL) || target.User != nil || target.Fragment != "" {
		return errors.New("refusing to send YouTrack credentials outside the configured instance")
	}
	if query != nil {
		target.RawQuery = query.Encode()
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	httpClient := c.http
	if httpClient == nil {
		httpClient = ext.NewSafeHTTPClient(20 * time.Second)
	} else {
		httpClient = ext.CloneNoRedirectClient(httpClient)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		return sanitizeTransportError(ctx, err, c.token)
	}
	defer res.Body.Close()
	data, err := ext.ReadBounded(res.Body, maxResponseBytes)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return errors.New("YouTrack returned an oversized response")
	}
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil {
			return nil
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			if acceptEmpty {
				return nil
			}
			return errors.New("YouTrack returned invalid JSON")
		}
		if err := json.Unmarshal(trimmed, out); err != nil {
			return errors.New("YouTrack returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errors.New("YouTrack rejected the operation; check the fields and permissions")
	default:
		return fmt.Errorf("YouTrack returned HTTP %d", res.StatusCode)
	}
}

const issueFields = "id,idReadable,summary,description,resolved,updated,commentsCount,project(id,name,shortName),reporter(id,login,name)"

func validResourceID(value string) error {
	if len(value) == 0 || len(value) > 100 || !utf8.ValidString(value) || value == "." || value == ".." ||
		strings.TrimSpace(value) != value || strings.ContainsAny(value, "/\\?#%") {
		return errors.New("issue or project ID must be a single path segment")
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return errors.New("issue or project ID must be a single path segment")
		}
	}
	return nil
}

func (c *client) issues(ctx context.Context, skip int) ([]issue, error) {
	if skip < 0 {
		return nil, errors.New("skip must not be negative")
	}
	q := url.Values{"query": {"for: me #Unresolved"}, "$top": {"50"}, "$skip": {strconv.Itoa(skip)}, "fields": {issueFields}}
	var out []issue
	err := c.doList(ctx, http.MethodGet, "/api/issues", q, nil, &out)
	return out, err
}

func (c *client) issue(ctx context.Context, id string) (issue, error) {
	var out issue
	if err := validResourceID(id); err != nil {
		return out, err
	}
	q := url.Values{"fields": {issueFields}}
	err := c.do(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(id), q, nil, &out)
	return out, err
}

func (c *client) comments(ctx context.Context, id string) ([]comment, error) {
	if err := validResourceID(id); err != nil {
		return nil, err
	}
	q := url.Values{"$top": {"100"}, "$skip": {"0"}, "fields": {"id,text,created,deleted,author(id,login,name)"}}
	var out []comment
	err := c.doList(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(id)+"/comments", q, nil, &out)
	return out, err
}

func (c *client) projects(ctx context.Context, skip int) ([]project, error) {
	if skip < 0 {
		return nil, errors.New("skip must not be negative")
	}
	q := url.Values{"$top": {"100"}, "$skip": {strconv.Itoa(skip)}, "fields": {"id,name,shortName,archived"}}
	var out []project
	err := c.doList(ctx, http.MethodGet, "/api/admin/projects", q, nil, &out)
	return out, err
}

func (c *client) project(ctx context.Context, id string) (project, error) {
	var out project
	if err := validResourceID(id); err != nil {
		return out, err
	}
	q := url.Values{"fields": {"id,name,shortName,archived"}}
	err := c.do(ctx, http.MethodGet, "/api/admin/projects/"+url.PathEscape(id), q, nil, &out)
	return out, err
}

func (c *client) createIssue(ctx context.Context, projectID, summary, description string) (issue, error) {
	if err := validResourceID(projectID); err != nil {
		return issue{}, err
	}
	var out issue
	q := url.Values{"fields": {issueFields}}
	err := c.do(ctx, http.MethodPost, "/api/admin/projects/"+url.PathEscape(projectID)+"/issues", q,
		map[string]string{"summary": summary, "description": description}, &out)
	return out, err
}

func clipText(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
