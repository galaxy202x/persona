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
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	maxResponseBytes   = 4 << 20
	maxAPIKeyBytes     = 4096
	maxBookmarkIDBytes = 128
	maxCursorBytes     = 256
	maxBookmarkLimit   = 50
)

var (
	errToken             = errors.New("Karakeep rejected the API key; replace it in extension settings")
	errUnavailable       = errors.New("Karakeep could not be reached; try again later")
	errNotFound          = errors.New("Karakeep could not find that bookmark")
	errRateLimited       = errors.New("Karakeep rate limit reached; try again later")
	errServer            = errors.New("Karakeep returned an unexpected response")
	errOversizedResponse = errors.New("Karakeep returned an oversized response")

	bearerSecretRe = regexp.MustCompile(`(?i)\bBearer\s+(?:"[^"\r\n]*"?|'[^'\r\n]*'?|[^\s;,)"'\]]+)`)
	basicSecretRe  = regexp.MustCompile(`(?i)\bBasic\s+(?:"[^"\r\n]*"?|'[^'\r\n]*'?|[^\s;,)"'\]]+)`)
	authHeaderRe   = regexp.MustCompile(`(?i)\b(Proxy-Authorization|Authorization|X-API-Key)\s*:\s*(?:(?:Bearer|Basic|Token|Digest)\s+)?(?:"[^"\r\n]*"?|'[^'\r\n]*'?|[^\s;,)"'\]]+)`)
	proxyEnvVars   = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}
)

type saveBookmarkRequest struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

type client struct {
	base, token string
	http        *http.Client
}

func newClient(base, token string) *client {
	return &client{
		base:  strings.TrimRight(strings.TrimSpace(base), "/"),
		token: strings.TrimSpace(token),
		http:  ext.NewSafeHTTPClient(20 * time.Second),
	}
}

func parseAPIKey(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if !validAPIKey(trimmed) {
		return "", errToken
	}
	return trimmed, nil
}

func validAPIKey(token string) bool {
	if token == "" || len(token) > maxAPIKeyBytes || !utf8.ValidString(token) {
		return false
	}
	for _, r := range token {
		if hasUnsafeInlineChar(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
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
		end := strings.IndexAny(rest, "/?#")
		if end >= 0 {
			rest = rest[:end]
		}
		if at := strings.LastIndexByte(rest, '@'); at >= 0 {
			rawAuthUI := rest[:at]
			if rawAuthUI != "" {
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
	if pw, ok := u.User.Password(); ok {
		addSecretVariants(dst, pw)
	}
}

func redactURLUserinfo(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	i := 0
	for i < len(text) {
		idx := strings.Index(text[i:], "://")
		if idx < 0 {
			b.WriteString(text[i:])
			break
		}
		authStart := i + idx + 3
		end := authStart
		for end < len(text) {
			c := text[end]
			if c <= 0x20 || c == '/' || c == '?' || c == '#' || c == '"' || c == '\'' || c == ')' || c == ']' || c == '>' {
				break
			}
			end++
		}
		authority := text[authStart:end]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			b.WriteString(text[i:authStart])
			b.WriteString("[REDACTED]@")
			b.WriteString(authority[at+1:])
		} else {
			b.WriteString(text[i:end])
		}
		i = end
	}
	return b.String()
}

func redactSecrets(text, token string) string {
	secretSet := map[string]struct{}{}
	addSecretVariants(secretSet, token)
	for _, key := range proxyEnvVars {
		collectProxyURLSecrets(secretSet, os.Getenv(key))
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
	text = authHeaderRe.ReplaceAllString(text, "${1}: [REDACTED]")
	text = bearerSecretRe.ReplaceAllString(text, "Bearer [REDACTED]")
	text = basicSecretRe.ReplaceAllString(text, "Basic [REDACTED]")
	text = redactURLUserinfo(text)
	return sanitizeSingleLine(text)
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
	if c == nil || c.base == "" || c.token == "" {
		return errors.New("Karakeep API key is not configured")
	}
	if !validAPIKey(c.token) {
		return errToken
	}
	if ctx == nil {
		ctx = context.Background()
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
		return sanitizeTransportError(ctx, err, c.token)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	httpClient := ext.CloneNoRedirectClient(c.http)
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
		return errOversizedResponse
	}
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	switch {
	case res.StatusCode == http.StatusOK || res.StatusCode == http.StatusCreated:
		if out == nil {
			return nil
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return fmt.Errorf("%w: Karakeep returned an empty response", errServer)
		}
		if err := json.Unmarshal(trimmed, out); err != nil {
			return fmt.Errorf("%w: Karakeep returned invalid JSON", errServer)
		}
		return nil
	case res.StatusCode == http.StatusNoContent:
		if out != nil {
			return fmt.Errorf("%w: Karakeep returned an empty response", errServer)
		}
		return nil
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return fmt.Errorf("%w: Karakeep unexpectedly redirected the request (HTTP %d)", errServer, res.StatusCode)
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return errToken
	case res.StatusCode == http.StatusNotFound:
		return errNotFound
	case res.StatusCode == http.StatusTooManyRequests:
		return errRateLimited
	case res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusUnprocessableEntity:
		return errors.New("Karakeep rejected the bookmark fields")
	default:
		return fmt.Errorf("%w: Karakeep returned HTTP %d", errServer, res.StatusCode)
	}
}

// bookmarks requests exactly limit items so nextCursor continues right after
// the last one shown.
func (c *client) bookmarks(ctx context.Context, query, cursor string, limit int) (bookmarkPage, error) {
	if limit < 1 || limit > maxBookmarkLimit || validQuery(query) != nil || (cursor != "" && validCursor(cursor) != nil) {
		return bookmarkPage{}, errors.New("invalid query, cursor or limit")
	}
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if query != "" {
		q.Set("q", query)
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var out bookmarkPage
	path := "/bookmarks"
	if query != "" {
		path = "/bookmarks/search"
	}
	err := c.do(ctx, http.MethodGet, path, q, nil, &out)
	return out, err
}

func (c *client) bookmark(ctx context.Context, id string) (bookmark, error) {
	if err := validID(id); err != nil {
		return bookmark{}, err
	}
	var out bookmark
	err := c.do(ctx, http.MethodGet, "/bookmarks/"+url.PathEscape(id), nil, nil, &out)
	return out, err
}

func (c *client) lists(ctx context.Context) ([]bookmarkList, error) {
	var out struct {
		Lists []bookmarkList `json:"lists"`
	}
	err := c.do(ctx, http.MethodGet, "/lists", nil, nil, &out)
	return out.Lists, err
}

func (c *client) bookmarkHighlights(ctx context.Context, id string) ([]highlight, error) {
	if err := validID(id); err != nil {
		return nil, err
	}
	var out struct {
		Highlights []highlight `json:"highlights"`
	}
	err := c.do(ctx, http.MethodGet, "/bookmarks/"+url.PathEscape(id)+"/highlights", nil, nil, &out)
	return out.Highlights, err
}

func (c *client) save(ctx context.Context, rawURL string) (bookmark, error) {
	u, err := validHTTPURL(rawURL)
	if err != nil {
		return bookmark{}, err
	}
	var out bookmark
	err = c.do(ctx, http.MethodPost, "/bookmarks", nil, saveBookmarkRequest{Type: "link", URL: u}, &out)
	return out, err
}

func (c *client) update(ctx context.Context, id string, patch updatePatch) error {
	if err := validID(id); err != nil {
		return err
	}
	if patch.empty() {
		return errors.New("supply at least one field to update; omitted fields remain unchanged")
	}
	return c.do(ctx, http.MethodPatch, "/bookmarks/"+url.PathEscape(id), nil, patch, nil)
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
