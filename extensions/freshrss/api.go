package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const maxResponseBody = 4 << 20

var (
	errToken       = errors.New("FreshRSS rejected the API username or password; check the dedicated API credentials")
	errUnavailable = errors.New("FreshRSS could not be reached; try again later")
	errNotFound    = errors.New("FreshRSS could not find that article or feed")
	errRateLimited = errors.New("FreshRSS rate limit reached; try again later")
	errRedirect    = errors.New("FreshRSS redirected the request; redirects are not allowed")
)

type client struct {
	base, username, password string
	http                     *http.Client
	mu                       sync.Mutex
	auth                     string
}

func newClient(base, username, password string) *client {
	return &client{base: strings.TrimRight(base, "/"), username: strings.TrimSpace(username), password: strings.TrimSpace(password), http: ext.NewSafeHTTPClient(20 * time.Second)}
}

func (c *client) invalidateAuth(stale string) {
	c.mu.Lock()
	if c.auth == stale {
		c.auth = ""
	}
	c.mu.Unlock()
}

func (c *client) login(ctx context.Context) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.auth != "" {
		return c.auth, true, nil
	}
	if c.username == "" || c.password == "" {
		return "", false, errors.New("FreshRSS API username and dedicated API password are required")
	}
	form := url.Values{"Email": {c.username}, "Passwd": {c.password}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/accounts/ClientLogin", strings.NewReader(form.Encode()))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "text/plain")
	res, err := c.http.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		return "", false, c.transportErr(ctx, err, "")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 8192))
	if err != nil {
		return "", false, c.transportErr(ctx, err, "")
	}
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		return "", false, errToken
	}
	if res.StatusCode == http.StatusTooManyRequests {
		return "", false, errRateLimited
	}
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return "", false, errRedirect
	}
	if res.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("FreshRSS login returned HTTP %d", res.StatusCode)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "Auth=") {
			auth := strings.TrimSpace(strings.TrimPrefix(line, "Auth="))
			parts := strings.Split(auth, "/")
			if len(parts) == 2 && parts[0] == c.username && len(parts[1]) >= 20 && len(parts[1]) <= 256 {
				c.auth = auth
				return c.auth, false, nil
			}
		}
	}
	return "", false, errors.New("FreshRSS returned an invalid login response")
}

func (c *client) do(ctx context.Context, method, path string, query, form url.Values, out any) error {
	data, err := c.doBytes(ctx, method, path, query, form)
	if err != nil {
		return err
	}
	if out != nil {
		if len(data) == 0 {
			return errors.New("FreshRSS returned an empty response")
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("FreshRSS returned invalid JSON")
		}
	} else if strings.TrimSpace(string(data)) != "OK" {
		// The edit-tag write answers plain "OK"; a JSON error body or any other
		// payload on a 200 is an unexpected outcome, not a confirmed write.
		return errors.New("FreshRSS returned an unsuccessful operation")
	}
	return nil
}

// doBytes performs an authenticated request and returns a successful response body without assuming its format.
func (c *client) doBytes(ctx context.Context, method, path string, query, form url.Values) ([]byte, error) {
	auth, cached, err := c.login(ctx)
	if err != nil {
		return nil, err
	}
	data, status, err := c.doBytesWithAuth(ctx, auth, method, path, query, form)
	if err != nil {
		return nil, err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		c.invalidateAuth(auth)
		if cached && method == http.MethodGet {
			auth, _, err = c.login(ctx)
			if err != nil {
				return nil, err
			}
			data, status, err = c.doBytesWithAuth(ctx, auth, method, path, query, form)
			if err != nil {
				return nil, err
			}
			if status == http.StatusUnauthorized || status == http.StatusForbidden {
				c.invalidateAuth(auth)
			}
		}
	}
	switch status {
	case http.StatusOK:
		return data, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errToken
	case http.StatusNotFound:
		return nil, errNotFound
	case http.StatusTooManyRequests:
		return nil, errRateLimited
	default:
		if status >= 300 && status < 400 {
			return nil, errRedirect
		}
		return nil, fmt.Errorf("FreshRSS returned HTTP %d", status)
	}
}

func (c *client) doBytesWithAuth(ctx context.Context, auth, method, path string, query, form url.Values) ([]byte, int, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "GoogleLogin auth="+auth)
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	res, err := c.http.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		return nil, 0, c.transportErr(ctx, err, auth)
	}
	defer res.Body.Close()
	data, err := ext.ReadBounded(res.Body, maxResponseBody)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return nil, 0, errors.New("FreshRSS returned an oversized response")
	}
	if err != nil {
		return nil, 0, c.transportErr(ctx, err, auth)
	}
	return data, res.StatusCode, nil
}

func (c *client) articles(ctx context.Context, view, continuation string) (articlePage, error) {
	if continuation != "" {
		if _, err := strconv.ParseUint(continuation, 10, 64); err != nil || continuation == "0" {
			return articlePage{}, errors.New("invalid article continuation")
		}
	}
	path := "/reader/api/0/stream/contents/reading-list"
	if view == "starred" {
		path = "/reader/api/0/stream/contents/user/-/state/com.google/starred"
	} else if view != "unread" {
		return articlePage{}, errors.New("invalid reading view")
	}
	q := url.Values{"output": {"json"}, "n": {"30"}, "r": {"n"}}
	if view == "unread" {
		q.Set("xt", "user/-/state/com.google/read")
	}
	if continuation != "" {
		q.Set("c", continuation)
	}
	var out articlePage
	err := c.do(ctx, http.MethodGet, path, q, nil, &out)
	return out, err
}

func (c *client) subscriptions(ctx context.Context) ([]subscription, error) {
	var out struct {
		Subscriptions []subscription `json:"subscriptions"`
	}
	err := c.do(ctx, http.MethodGet, "/reader/api/0/subscription/list", url.Values{"output": {"json"}}, nil, &out)
	return out.Subscriptions, err
}

func (c *client) actionToken(ctx context.Context) (string, error) {
	data, err := c.doBytes(ctx, http.MethodGet, "/reader/api/0/token", nil, nil)
	if err != nil {
		return "", err
	}
	// FreshRSS returns the token as plain text followed by one newline, not as a JSON string.
	token := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if len(token) < 20 || len(token) > 128 || strings.ContainsAny(token, "\r\n") {
		return "", errors.New("FreshRSS returned an invalid action token")
	}
	return token, nil
}

func (c *client) markRead(ctx context.Context, id string) error {
	if !validItemID(id) {
		return errors.New("invalid FreshRSS article ID")
	}
	token, err := c.actionToken(ctx)
	if err != nil {
		return err
	}
	form := url.Values{"T": {token}, "i": {id}, "a": {"user/-/state/com.google/read"}}
	return c.do(ctx, http.MethodPost, "/reader/api/0/edit-tag", nil, form, nil)
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}

// redact removes proxy or URL userinfo and the configured password from an
// error string. It takes the auth token under the client lock; callers already
// holding c.mu (login) must use redactWithAuth with an explicit value to avoid
// re-entering the lock.
func (c *client) redact(text string) string {
	c.mu.Lock()
	auth := c.auth
	c.mu.Unlock()
	return c.redactWithAuth(text, auth)
}

func (c *client) transportErr(ctx context.Context, err error, auth string) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
	}
	return fmt.Errorf("%w: %s", errUnavailable, c.redactWithAuth(err.Error(), auth))
}

func (c *client) redactWithAuth(text, auth string) string {
	text = redactURLUserinfo(text)
	if c != nil && c.password != "" {
		text = strings.ReplaceAll(text, c.password, "[redacted]")
	}
	if auth != "" {
		text = strings.ReplaceAll(text, auth, "[redacted]")
	}
	return text
}

func redactURLUserinfo(text string) string {
	if !strings.Contains(text, "://") || !strings.Contains(text, "@") {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	for i := 0; i < len(text); {
		idx := strings.Index(text[i:], "://")
		if idx < 0 {
			out.WriteString(text[i:])
			break
		}
		authStart := i + idx + 3
		out.WriteString(text[i:authStart])
		rest := text[authStart:]
		end := strings.IndexAny(rest, "/?# \t\r\n\"'<>()")
		if end < 0 {
			end = len(rest)
		}
		authority := rest[:end]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			out.WriteString("[redacted]@")
			out.WriteString(authority[at+1:])
		} else {
			out.WriteString(authority)
		}
		i = authStart + end
	}
	return out.String()
}
