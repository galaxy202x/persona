package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const maxResponseBytes = 4 << 20

var (
	errToken         = errors.New("Immich rejected the API key; replace it in extension settings")
	errUnavailable   = errors.New("Immich could not be reached; try again later")
	errNotFound      = errors.New("Immich could not find that asset or album")
	errRateLimited   = errors.New("Immich rate limit reached; try again later")
	errNotConfigured = errors.New("Immich instance URL and API key are not configured")
)

type client struct {
	base    string
	baseURL *url.URL
	token   string
	http    *http.Client
}

func newClient(base, token string) *client {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base != "" && !strings.HasSuffix(base, "/api") {
		base += "/api"
	}
	var baseURL *url.URL
	if base != "" {
		if u, err := url.Parse(base); err == nil && u != nil && u.Scheme != "" && u.Host != "" {
			baseURL = u
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSHandshakeTimeout = 10 * time.Second
	return &client{
		base:    base,
		baseURL: baseURL,
		token:   strings.TrimSpace(token),
		http:    ext.NewSafeHTTPClient(20*time.Second, ext.WithTransport(transport)),
	}
}

func (c *client) configured() bool {
	return c != nil && c.base != "" && c.baseURL != nil && c.token != ""
}

func (c *client) do(ctx context.Context, method, path string, in, out any) error {
	return c.doRequest(ctx, method, path, in, out, false)
}

// doWrite accepts an empty 200 body and 204, which write endpoints may return.
func (c *client) doWrite(ctx context.Context, method, path string, in any) error {
	return c.doRequest(ctx, method, path, in, nil, true)
}

func (c *client) doRequest(ctx context.Context, method, path string, in, out any, acceptEmpty bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil {
		return errNotConfigured
	}
	if !c.configured() {
		return errNotConfigured
	}
	if err := ctx.Err(); err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\") {
		return errors.New("refusing to send the API key to an invalid request path")
	}
	target, err := url.Parse(c.base + path)
	if err != nil || target == nil || !ext.SameOrigin(target, c.baseURL) || target.User != nil || target.Fragment != "" {
		return errors.New("refusing to send the API key outside the configured instance")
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
	req.Header.Set("x-api-key", c.token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		return sanitizeTransportError(ctx, err, c.token)
	}
	defer res.Body.Close()
	data, readErr := ext.ReadBounded(res.Body, maxResponseBytes)
	if errors.Is(readErr, ext.ErrResponseTooLarge) {
		return errors.New("Immich returned an oversized response")
	}
	if readErr != nil {
		return sanitizeTransportError(ctx, readErr, c.token)
	}
	// Drain any remainder so the connection can be reused.
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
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
			return errors.New("Immich returned invalid JSON")
		}
		if err := json.Unmarshal(trimmed, out); err != nil {
			return errors.New("Immich returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		if out != nil && !acceptEmpty {
			return errors.New("Immich returned invalid JSON")
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errors.New("Immich rejected the operation; check the fields and API-key permissions")
	default:
		return fmt.Errorf("Immich returned HTTP %d", res.StatusCode)
	}
}

const maxQueryChars = 200

func (c *client) search(ctx context.Context, query string, favoritesOnly bool, cursor string) (searchResponse, error) {
	if cursor != "" && len(cursor) > 4096 {
		return searchResponse{}, errors.New("invalid search cursor")
	}
	body := map[string]any{"size": 40, "withExif": true, "orderBy": map[string]string{"field": "fileCreatedAt", "direction": "desc"}}
	if favoritesOnly {
		body["filter"] = map[string]any{"isFavorite": map[string]bool{"eq": true}}
	} else {
		query = strings.TrimSpace(query)
		if query == "" || len([]rune(query)) > maxQueryChars {
			return searchResponse{}, errors.New("search requires at most 200 characters")
		}
		body["filter"] = map[string]any{"originalFileName": map[string]string{"like": query}}
	}
	if cursor != "" {
		body["cursor"] = cursor
	}
	var out searchResponse
	err := c.do(ctx, http.MethodPost, "/search/metadata", body, &out)
	return out, err
}

func (c *client) smartSearch(ctx context.Context, query string) (searchResponse, error) {
	query = strings.TrimSpace(query)
	if query == "" || len([]rune(query)) > maxQueryChars {
		return searchResponse{}, errors.New("smart search requires at most 200 characters")
	}
	var out searchResponse
	err := c.do(ctx, http.MethodPost, "/search/smart", map[string]any{"query": query, "size": 40, "withExif": true}, &out)
	return out, err
}

func (c *client) asset(ctx context.Context, id string) (asset, error) {
	if !validAssetID(id) {
		return asset{}, errors.New("invalid Immich asset ID")
	}
	var out asset
	err := c.do(ctx, http.MethodGet, "/assets/"+id, nil, &out)
	return out, err
}

func (c *client) albums(ctx context.Context) ([]album, error) {
	var out []album
	err := c.do(ctx, http.MethodGet, "/albums", nil, &out)
	return out, err
}

func (c *client) album(ctx context.Context, id string) (album, error) {
	if !validAssetID(id) {
		return album{}, errors.New("invalid Immich album ID")
	}
	var out album
	err := c.do(ctx, http.MethodGet, "/albums/"+id, nil, &out)
	return out, err
}

// albumAssetsMost is how many of an album's assets immich_album reads.
const albumAssetsMost = 100

// albumAssets reads the first assets of an album. Immich 3 does not send them with the album (GET /albums/{id}); they
// are found by searching with the album's ID.
func (c *client) albumAssets(ctx context.Context, id string) ([]asset, error) {
	if !validAssetID(id) {
		return nil, errors.New("invalid Immich album ID")
	}
	body := map[string]any{
		"size": albumAssetsMost, "withExif": true, "withPeople": true,
		"orderBy": map[string]string{"field": "fileCreatedAt", "direction": "desc"},
		"filter":  map[string]any{"albumIds": map[string][]string{"any": {id}}},
	}
	var out searchResponse
	err := c.do(ctx, http.MethodPost, "/search/metadata", body, &out)
	return out.Assets.Items, err
}

func (c *client) favorite(ctx context.Context, id string, favorite bool) error {
	if !validAssetID(id) {
		return errors.New("invalid Immich asset ID")
	}
	return c.doWrite(ctx, http.MethodPut, "/assets/"+id, map[string]bool{"isFavorite": favorite})
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}

// cleanURL validates a self-hosted instance address: clean absolute URL, no
// userinfo/query/fragment/control characters, no path traversal, and no
// unspecified or link-local target. Loopback HTTP stays allowed for local use.
func cleanURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || !utf8.ValidString(trimmed) {
		return nil, errors.New("invalid Immich instance URL")
	}
	if strings.ContainsAny(trimmed, "?#\\") {
		return nil, errors.New("Immich instance URL must be a clean absolute address")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return nil, errors.New("Immich instance URL contains unsupported characters")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u == nil || u.Opaque != "" || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("Immich instance URL must be a clean absolute address")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return nil, errors.New("invalid Immich instance URL")
	}
	if port := u.Port(); port != "" {
		p, perr := strconv.Atoi(port)
		if perr != nil || p < 1 || p > 65535 {
			return nil, errors.New("invalid Immich instance URL port")
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
			return nil, errors.New("disallowed network address")
		}
	}
	isLoopback := host == "127.0.0.1" || host == "localhost" || host == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopback) {
		return nil, errors.New("Immich requires HTTPS except on the local machine")
	}
	escapedLower := strings.ToLower(u.EscapedPath())
	if strings.Contains(escapedLower, "%2f") || strings.Contains(escapedLower, "%5c") || strings.Contains(escapedLower, "%2e") {
		return nil, errors.New("invalid Immich instance URL path")
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return nil, errors.New("invalid Immich instance URL path")
		}
	}
	return u, nil
}

func instanceURL(raw string) (string, error) {
	u, err := cleanURL(raw)
	if err != nil {
		return "", err
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/"), nil
}

// asciiFoldByte lowercases only ASCII A-Z bytes; multi-byte runes are never
// rewritten, so offsets stay valid in the original string.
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

func isSecretStop(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '"' || b == '\'' || b == ')' || b == ']'
}

// redactHeaderValue scans the original bytes for an ASCII case-insensitive
// credential keyword and replaces only the secret span, never lowercasing the
// whole string (a Unicode rune such as U+023A changes byte length on fold).
func redactHeaderValue(text, keyword string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isWordByte(text[i-1])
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

// redactURLUserInfo replaces the userinfo span between scheme:// and the final
// '@' before the path, so a password containing '@' stays hidden.
func redactURLUserInfo(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiWordAt(text, i, "://") {
			start := i + 3
			sep := start
			for sep < len(text) && text[sep] != '/' && text[sep] != '?' && text[sep] != '#' &&
				text[sep] != ' ' && text[sep] != '\t' && text[sep] != '"' && text[sep] != '\'' {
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

func redactSecrets(text, token string) string {
	if token != "" {
		text = strings.ReplaceAll(text, token, "[REDACTED]")
		if escaped := url.QueryEscape(token); escaped != token {
			text = strings.ReplaceAll(text, escaped, "[REDACTED]")
		}
	}
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(envKey))
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				text = strings.ReplaceAll(text, pass, "[REDACTED]")
				if escaped := url.QueryEscape(pass); escaped != pass {
					text = strings.ReplaceAll(text, escaped, "[REDACTED]")
				}
			}
		}
	}
	text = redactHeaderValue(text, "x-api-key")
	text = redactHeaderValue(text, "bearer")
	text = redactHeaderValue(text, "basic")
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
