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
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const apiBase = "https://readwise.io/api/v3"

var (
	errToken       = errors.New("Readwise rejected the access token; replace it in extension settings")
	errUnavailable = errors.New("Readwise could not be reached; try again later")
	errNotFound    = errors.New("Readwise could not find that document")
	errRateLimited = errors.New("Readwise rate limit reached; try again later")
)

type client struct {
	base, token string
	http        *http.Client
}

func validToken(token string) error {
	if token == "" || len(token) > 256 || !utf8.ValidString(token) ||
		strings.ContainsFunc(token, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r)
		}) {
		return errors.New("Readwise access token is invalid; enter it again in extension settings")
	}
	return nil
}

func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061C || r == 0x200E || r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

func asciiWordAt(s string, i int, word string) bool {
	if i+len(word) > len(s) {
		return false
	}
	for j := range word {
		a, b := s[i+j], word[j]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

func isSecretStop(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '"' || b == '\'' || b == ')' || b == ']'
}

// redactHeaderValue scans the original error bytes for an authorization
// keyword and replaces only the credential span. It never lowercases the
// whole string and reuses original byte offsets, which keeps multibyte runs
// whose lowercase form changes length from shifting slices.
func redactHeaderValue(text, keyword string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && (isWordByte(text[i-1]))
		if !prevWord && asciiWordAt(text, i, keyword) {
			j := i + len(keyword)
			k := j
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k < len(text) && text[k] == ':' {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
			}
			if k > j {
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

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

func isURLAuthorityEnd(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ')', ']':
		return true
	default:
		return false
	}
}

func redactURLUserInfo(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiWordAt(text, i, "://") {
			start := i + 3
			stop := start
			for stop < len(text) && !isURLAuthorityEnd(text[stop]) {
				stop++
			}
			if at := strings.LastIndexByte(text[start:stop], '@'); at >= 0 {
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

func redactSecrets(message, token string) string {
	message = redactURLUserInfo(message)
	if token != "" {
		message = strings.ReplaceAll(message, token, "[REDACTED]")
		if escaped := url.QueryEscape(token); escaped != token {
			message = strings.ReplaceAll(message, escaped, "[REDACTED]")
		}
	}
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(envKey))
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
			pass, hasPass := u.User.Password()
			if userInfo := u.User.String(); userInfo != "" && (hasPass || len(userInfo) >= 4) {
				message = strings.ReplaceAll(message, userInfo, "[REDACTED]")
			}
			if hasPass && pass != "" {
				message = strings.ReplaceAll(message, pass, "[REDACTED]")
				if escaped := url.QueryEscape(pass); escaped != pass {
					message = strings.ReplaceAll(message, escaped, "[REDACTED]")
				}
			}
		}
	}
	for _, keyword := range []string{"token", "authorization", "proxy-authorization", "x-api-key", "bearer", "basic"} {
		message = redactHeaderValue(message, keyword)
	}
	return message
}

func newClient(base, token string) *client {
	return &client{base: strings.TrimRight(base, "/"), token: strings.TrimSpace(token), http: &http.Client{
		Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if c.token == "" {
		return errors.New("Readwise access token is not configured")
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), c.token))
	}
	req.Header.Set("Authorization", "Token "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	res, err := c.http.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), c.token))
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 8<<20+1))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return errUnavailable
	}
	if len(data) > 8<<20 {
		return errors.New("Readwise returned an oversized response")
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil {
			return nil
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return errors.New("Readwise returned an empty JSON response")
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Readwise returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		if out != nil {
			return errors.New("Readwise returned no content for a JSON request")
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest:
		return errors.New("Readwise rejected the document fields")
	default:
		return fmt.Errorf("Readwise returned HTTP %d", res.StatusCode)
	}
}

func listQuery(params listParams) url.Values {
	q := url.Values{}
	if params.ID != "" {
		q.Set("id", params.ID)
	}
	if params.Location != "" {
		q.Set("location", params.Location)
	}
	if params.Category != "" {
		q.Set("category", params.Category)
	}
	if params.HTML {
		q.Set("withHtmlContent", "true")
	}
	if params.Cursor != "" {
		q.Set("pageCursor", params.Cursor)
	}
	return q
}

func (c *client) list(ctx context.Context, params listParams) (listPage, error) {
	var page listPage
	err := c.do(ctx, http.MethodGet, "/list/", listQuery(params), nil, &page)
	return page, err
}

func (c *client) highlights(ctx context.Context, parentID string) ([]document, error) {
	var out []document
	cursor, seen := "", map[string]bool{}
	for range 4 {
		page, err := c.list(ctx, listParams{Category: "highlight", Cursor: cursor})
		if err != nil {
			return nil, err
		}
		for _, item := range page.Results {
			if item.ParentID == parentID {
				out = append(out, item)
			}
		}
		if page.Cursor == "" {
			break
		}
		if seen[page.Cursor] {
			return nil, errors.New("Readwise repeated its pagination cursor")
		}
		seen[page.Cursor], cursor = true, page.Cursor
	}
	return out, nil
}

func (c *client) save(ctx context.Context, rawURL string) (document, error) {
	var out document
	err := c.do(ctx, http.MethodPost, "/save/", nil, map[string]string{"url": rawURL}, &out)
	return out, err
}

func (c *client) update(ctx context.Context, id string, patch updatePatch) error {
	return c.do(ctx, http.MethodPatch, "/update/"+url.PathEscape(id)+"/", nil, patch, nil)
}
