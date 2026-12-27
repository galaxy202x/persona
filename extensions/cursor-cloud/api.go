package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// apiBase is the only origin the API key is ever sent to.
const apiBase = "https://api.cursor.com"

// maxBody bounds every response read from the API.
const maxBody = 4 << 20

const maxProxyLen = 1024

var (
	errNoKey       = errors.New("the Cursor API key is not configured; add it in Settings › Extensions › Cursor Cloud Agents")
	errBadKey      = errors.New("the Cursor API key contains whitespace or control characters; re-copy it in Settings › Extensions › Cursor Cloud Agents")
	errToken       = errors.New("Cursor rejected the API key (401): it is invalid or revoked; replace it in the extension settings")
	errForbidden   = errors.New("Cursor refused the request (403): the API key lacks permission (a fine-grained key needs Cloud Agents API access), or the plan or feature is not available")
	errNotFound    = errors.New("Cursor could not find that agent or run")
	errRateLimited = errors.New("Cursor rate limit reached; try again later")
	errUnavailable = errors.New("Cursor could not be reached; try again later")
	errRedirect    = errors.New("Cursor answered with a redirect, which is refused so the API key stays on api.cursor.com")
	errForeignHost = errors.New("refusing to send the API key to a host other than api.cursor.com")
)

// client talks to the Cursor Cloud Agents API v1 with Authorization: Bearer <key>. It sends the key only to base's
// exact scheme and host, follows no redirect, and scrubs the key, its Bearer and Basic forms and proxy credentials from
// every error it returns.
type client struct {
	base    *url.URL
	key     string
	http    *http.Client
	err     error // set when the configuration (a bad proxy) makes every request fail
	secrets []string
}

func newClient(base, key, proxy string) *client {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		panic("invalid Cursor API base")
	}
	c := &client{base: u, key: strings.TrimSpace(key)}
	t := cloneDefaultTransport()
	t.Proxy = http.ProxyFromEnvironment
	if c.key != "" {
		appendSecrets(&c.secrets, "Bearer "+c.key, c.key, basicToken(c.key))
		if err := validAPIKey(c.key); err != nil {
			c.err = err
		}
	}
	if p, perr := parseProxy(proxy); perr != nil {
		if c.err == nil {
			c.err = perr
		}
		if raw := strings.TrimSpace(proxy); raw != "" {
			if parsed, err := url.Parse(raw); err == nil && parsed != nil {
				addProxySecrets(&c.secrets, parsed)
			}
		}
	} else if p != nil {
		t.Proxy = http.ProxyURL(p)
		addProxySecrets(&c.secrets, p)
	} else if envProxy, err := http.ProxyFromEnvironment(&http.Request{URL: u}); err == nil && envProxy != nil {
		addProxySecrets(&c.secrets, envProxy)
	}
	// Redact longer forms (Bearer <key>, user:pass) before shorter substrings.
	slices.SortFunc(c.secrets, func(a, b string) int { return len(b) - len(a) })
	c.http = &http.Client{Timeout: 60 * time.Second, Transport: t,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect }}
	return c
}

func cloneDefaultTransport() *http.Transport {
	if t, ok := http.DefaultTransport.(*http.Transport); ok && t != nil {
		return t.Clone()
	}
	return &http.Transport{}
}

func (c *client) close() {
	if c == nil || c.http == nil {
		return
	}
	if t, ok := c.http.Transport.(*http.Transport); ok && t != nil {
		t.CloseIdleConnections()
	}
}

func validAPIKey(key string) error {
	if strings.IndexFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return errBadKey
	}
	return nil
}

func appendSecrets(dst *[]string, values ...string) {
	for _, v := range values {
		if v == "" || slices.Contains(*dst, v) {
			continue
		}
		*dst = append(*dst, v)
	}
}

func addProxySecrets(dst *[]string, p *url.URL) {
	if p == nil || p.User == nil {
		return
	}
	user := p.User.Username()
	pw, hasPW := p.User.Password()
	appendSecrets(dst, p.User.String())
	if hasPW && pw != "" {
		appendSecrets(dst,
			pw,
			url.PathEscape(pw),
			url.QueryEscape(pw),
			user+":"+pw,
			base64.StdEncoding.EncodeToString([]byte(user+":"+pw)),
		)
		if user != "" {
			appendSecrets(dst, user+":", url.PathEscape(user)+":")
		}
		return
	}
	// Token-as-username proxy credentials (no password): scrub the username itself.
	if user != "" {
		appendSecrets(dst,
			user,
			url.PathEscape(user),
			url.QueryEscape(user),
			base64.StdEncoding.EncodeToString([]byte(user+":")),
		)
	}
}

// basicToken is the key's HTTP Basic form. v1 accepts Basic too; it is never sent, only redacted wherever it appears.
func basicToken(key string) string { return base64.StdEncoding.EncodeToString([]byte(key + ":")) }

// parseProxy reads an http:// or https:// proxy with optional user:pass@; blank is none. Errors never echo the
// input URL or its username/password.
func parseProxy(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	const want = "proxy must be http://[user:pass@]host:port or https://[user:pass@]host:port"
	if len(raw) > maxProxyLen || strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return nil, errors.New(want)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New(want)
	}
	if (u.Scheme != "http" && u.Scheme != "https") ||
		u.Hostname() == "" ||
		strings.HasSuffix(u.Host, ":") ||
		(u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" ||
		u.ForceQuery ||
		u.Fragment != "" ||
		strings.Contains(raw, "#") {
		return nil, errors.New(want)
	}
	if port := u.Port(); port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return nil, errors.New(want)
		}
	}
	return u, nil
}

// redact removes the key (also as a Bearer header), its Basic token and proxy credentials from text.
func (c *client) redact(text string) string {
	for _, s := range c.secrets {
		if s != "" {
			text = strings.ReplaceAll(text, s, "[redacted]")
		}
	}
	return text
}

type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	msg := "Cursor returned HTTP " + strconv.Itoa(e.Status)
	if e.Code != "" {
		msg += " (" + e.Code + ")"
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

// send builds one request to path (with query) under the API base, refusing any other host, and returns the answer.
// The caller closes the body. Redirects are refused; transport errors are scrubbed of every secret.
func (c *client) send(ctx context.Context, method, path string, query url.Values, body any, accept string) (*http.Response, error) {
	if c.err != nil {
		return nil, c.err
	}
	if c.key == "" {
		return nil, errNoKey
	}
	u := *c.base
	u.Path = strings.TrimRight(c.base.Path, "/") + path
	u.RawPath = ""
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	target, err := url.Parse(u.String())
	if err != nil || target.Scheme != c.base.Scheme || target.Host != c.base.Host || target.User != nil {
		return nil, errForeignHost
	}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return nil, errors.New("invalid Cursor request")
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", accept)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, errRedirect) {
			return nil, errRedirect
		}
		if cerr := ctx.Err(); cerr != nil {
			return nil, fmt.Errorf("%w: %w", errUnavailable, cerr)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return nil, fmt.Errorf("%w: %s", errUnavailable, clipText(c.redact(err.Error()), 300))
	}
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		res.Body.Close()
		return nil, errRedirect
	}
	return res, nil
}

// do sends one request and decodes a JSON answer into out.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	res, err := c.send(ctx, method, path, query, body, "application/json")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("%w: %w", errUnavailable, cerr)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return errUnavailable
	}
	if len(data) > maxBody {
		return errors.New("Cursor returned an oversized response")
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return c.statusError(res.StatusCode, data)
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errors.New("Cursor returned an unexpected response")
	}
	return nil
}

// statusError turns a non-2xx answer into an error. v1 answers {"error":{"code","message"}}; a 401 from a failed key
// answers a top-level {"code","message"} instead. Code and message are redacted, one line and clipped.
func (c *client) statusError(status int, data []byte) error {
	var envelope struct {
		Error   json.RawMessage `json:"error"`
		Code    string          `json:"code"`
		Message string          `json:"message"`
	}
	e := &apiError{Status: status}
	if json.Unmarshal(data, &envelope) == nil {
		e.Code, e.Message = envelope.Code, envelope.Message
		if len(envelope.Error) > 0 {
			var detail struct{ Code, Message string }
			if json.Unmarshal(envelope.Error, &detail) == nil {
				e.Code, e.Message = detail.Code, detail.Message
			} else {
				var s string
				if json.Unmarshal(envelope.Error, &s) == nil {
					e.Message = s
				}
			}
		}
	}
	e.Code = clipText(oneLine(c.redact(e.Code)), 80)
	e.Message = clipText(oneLine(c.redact(e.Message)), 300)
	switch status {
	case http.StatusUnauthorized:
		return errToken
	case http.StatusForbidden:
		if e.Code != "" {
			return fmt.Errorf("%w (%s)", errForbidden, e.Code)
		}
		return errForbidden
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	}
	return e
}

func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func agentPath(id string, rest ...string) string {
	return "/v1/agents/" + url.PathEscape(id) + strings.Join(rest, "")
}

func runPath(id, runID string, rest ...string) string {
	return agentPath(id, "/runs/"+url.PathEscape(runID)) + strings.Join(rest, "")
}

func (c *client) me(ctx context.Context) (meInfo, error) {
	var out meInfo
	return out, c.do(ctx, http.MethodGet, "/v1/me", nil, nil, &out)
}

func (c *client) models(ctx context.Context) ([]modelItem, error) {
	var out struct {
		Items []modelItem `json:"items"`
	}
	return out.Items, c.do(ctx, http.MethodGet, "/v1/models", nil, nil, &out)
}

func (c *client) repositories(ctx context.Context) ([]repository, error) {
	var out struct {
		Items []repository `json:"items"`
	}
	return out.Items, c.do(ctx, http.MethodGet, "/v1/repositories", nil, nil, &out)
}

func (c *client) list(ctx context.Context, limit int, cursor, prURL string) (agentPage, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if prURL != "" {
		q.Set("prUrl", prURL)
	}
	var out agentPage
	return out, c.do(ctx, http.MethodGet, "/v1/agents", q, nil, &out)
}

func (c *client) agent(ctx context.Context, id string) (agent, error) {
	var out agent
	return out, c.do(ctx, http.MethodGet, agentPath(id), nil, nil, &out)
}

func (c *client) run(ctx context.Context, id, runID string) (run, error) {
	var out run
	return out, c.do(ctx, http.MethodGet, runPath(id, runID), nil, nil, &out)
}

func (c *client) artifacts(ctx context.Context, id string) ([]artifact, error) {
	var out struct {
		Items []artifact `json:"items"`
	}
	return out.Items, c.do(ctx, http.MethodGet, agentPath(id, "/artifacts"), nil, nil, &out)
}

func (c *client) artifactURL(ctx context.Context, id, path string) (artifactLink, error) {
	var out artifactLink
	return out, c.do(ctx, http.MethodGet, agentPath(id, "/artifacts/download"), url.Values{"path": {path}}, nil, &out)
}

func (c *client) launch(ctx context.Context, body launchBody) (launched, error) {
	var out launched
	return out, c.do(ctx, http.MethodPost, "/v1/agents", nil, body, &out)
}

// followup starts a new run on the agent (FollowupRunRequest: prompt only).
func (c *client) followup(ctx context.Context, id, text string) (run, error) {
	var out struct {
		Run run `json:"run"`
	}
	body := map[string]any{"prompt": promptBody{Text: text}}
	return out.Run, c.do(ctx, http.MethodPost, agentPath(id, "/runs"), nil, body, &out)
}

func (c *client) cancel(ctx context.Context, id, runID string) error {
	return c.do(ctx, http.MethodPost, runPath(id, runID, "/cancel"), nil, nil, nil)
}

func (c *client) remove(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, agentPath(id), nil, nil, nil)
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
