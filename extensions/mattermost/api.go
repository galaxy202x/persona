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

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	maxResponseBytes = 4 << 20
	maxPageNumber    = 100000
)

var (
	errNotConfigured = errors.New("Mattermost API token is not configured")
	errInvalidToken  = errors.New("Mattermost API token contains unsupported whitespace or control characters")
	errToken         = errors.New("Mattermost rejected the API token; replace it in extension settings")
	errUnavailable   = errors.New("Mattermost could not be reached; try again later")
	errNotFound      = errors.New("Mattermost could not find that channel or user")
	errRateLimited   = errors.New("Mattermost rate limit reached; try again later")
)

type client struct {
	base, token  string
	tokenInvalid bool
	http         *http.Client
}

func newClient(base, token string) *client {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base != "" && !strings.HasSuffix(base, "/api/v4") {
		base += "/api/v4"
	}
	parsedToken, err := parseToken(token)
	return &client{
		base:         base,
		token:        parsedToken,
		tokenInvalid: err != nil,
		http:         ext.NewSafeHTTPClient(20 * time.Second),
	}
}

func (c *client) configured() bool {
	return c != nil && c.base != "" && c.token != "" && !c.tokenInvalid
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

func asciiWordAt(s string, i int, word string) bool {
	if i < 0 || i+len(word) > len(s) {
		return false
	}
	for j := range len(word) {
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

func isAuthorityStop(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ')', ']', '>':
		return true
	}
	return false
}

// redactURLUserInfo strips the userinfo span up to the final '@' in each URL
// authority so passwords containing '@' never leak suffixes.
func redactURLUserInfo(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		rel := strings.Index(text[i:], "://")
		if rel < 0 {
			b.WriteString(text[i:])
			break
		}
		authStart := i + rel + 3
		end := authStart
		for end < len(text) && !isAuthorityStop(text[end]) {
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

func isHeaderStop(b byte) bool {
	switch b {
	case '\r', '\n', '"', '\'', ')', ']', '}', ',', ';':
		return true
	}
	return false
}

func isSchemeStop(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', ')', ']', '}', ',', ';':
		return true
	}
	return false
}

func redactHeaderValue(text, keyword string, header bool) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		prevWord := i > 0 && isASCIIWordByte(text[i-1])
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
			if k > j && (!header || sawColon) && k < len(text) {
				var end int
				if header {
					end = k
					atValueStart := true
					for end < len(text) {
						c := text[end]
						if atValueStart && (c == '"' || c == '\'') {
							quote := c
							end++
							for end < len(text) && text[end] != quote && text[end] != '\r' && text[end] != '\n' {
								end++
							}
							if end < len(text) && text[end] == quote {
								end++
							}
							atValueStart = false
							continue
						}
						if isHeaderStop(c) {
							break
						}
						atValueStart = c == ' ' || c == '\t' || c == '='
						end++
					}
				} else if text[k] == '"' || text[k] == '\'' {
					quote := text[k]
					end = k + 1
					for end < len(text) && text[end] != quote && text[end] != '\r' && text[end] != '\n' {
						end++
					}
					if end < len(text) && text[end] == quote {
						end++
					}
				} else {
					end = k
					for end < len(text) && !isSchemeStop(text[end]) {
						end++
					}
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
	if text == "" {
		return ""
	}
	text = redactURLUserInfo(text)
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
	for _, kw := range []string{"proxy-authorization", "authorization", "x-api-key", "api-key"} {
		text = redactHeaderValue(text, kw, true)
	}
	for _, kw := range []string{"bearer", "basic"} {
		text = redactHeaderValue(text, kw, false)
	}
	return sanitizeSingleLine(text)
}

func classifyTransportError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
	}
	return errUnavailable
}

func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	if c == nil {
		return errNotConfigured
	}
	if c.tokenInvalid {
		return errInvalidToken
	}
	if !c.configured() {
		return errNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return classifyTransportError(ctx, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return classifyTransportError(ctx, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if query != nil {
		req.URL.RawQuery = query.Encode()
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
		return classifyTransportError(ctx, err)
	}
	defer res.Body.Close()
	data, err := ext.ReadBounded(res.Body, maxResponseBytes)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return errors.New("Mattermost returned an oversized response")
	}
	if err != nil {
		return classifyTransportError(ctx, err)
	}
	switch res.StatusCode {
	case http.StatusOK:
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return errors.New("Mattermost returned invalid JSON")
		}
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		if err := dec.Decode(out); err != nil {
			return errors.New("Mattermost returned invalid JSON")
		}
		if _, err := dec.Token(); err != io.EOF {
			return errors.New("Mattermost returned invalid JSON")
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	default:
		return fmt.Errorf("Mattermost returned HTTP %d", res.StatusCode)
	}
}

func (c *client) currentUser(ctx context.Context) (user, error) {
	var out user
	err := c.get(ctx, "/users/me", nil, &out)
	return out, err
}

func (c *client) user(ctx context.Context, id string) (user, error) {
	if !validID(id) {
		return user{}, errors.New("invalid Mattermost user ID")
	}
	var out user
	err := c.get(ctx, "/users/"+id, nil, &out)
	return out, err
}

func (c *client) teams(ctx context.Context) ([]team, error) {
	var out []team
	err := c.get(ctx, "/users/me/teams", nil, &out)
	return out, err
}

func (c *client) channels(ctx context.Context, teamID string) ([]channel, error) {
	if !validID(teamID) {
		return nil, errors.New("invalid Mattermost team ID")
	}
	var out []channel
	err := c.get(ctx, "/users/me/teams/"+teamID+"/channels", nil, &out)
	return out, err
}

func (c *client) unread(ctx context.Context, channelID string) (unread, error) {
	if !validID(channelID) {
		return unread{}, errors.New("invalid Mattermost channel ID")
	}
	var out unread
	err := c.get(ctx, "/users/me/channels/"+channelID+"/unread", nil, &out)
	return out, err
}

func validatePostsParams(channelID, before string, page int) error {
	if !validID(channelID) {
		return errors.New("invalid Mattermost channel ID")
	}
	if page < 0 || page > maxPageNumber {
		return errors.New("invalid page number")
	}
	if before != "" {
		if !validID(before) {
			return errors.New("invalid before post ID")
		}
		if page != 0 {
			return errors.New("cannot combine before cursor with non-zero page")
		}
	}
	return nil
}

func (c *client) posts(ctx context.Context, channelID, before string, page int) (postList, error) {
	if err := validatePostsParams(channelID, before, page); err != nil {
		return postList{}, err
	}
	q := url.Values{"per_page": {"30"}}
	if before != "" {
		q.Set("before", before)
	} else {
		q.Set("page", strconv.Itoa(page))
	}
	var out postList
	err := c.get(ctx, "/channels/"+channelID+"/posts", q, &out)
	return out, err
}

// olderCursor is the post to read the older messages before: the oldest post of the list. The list's prev_post_id is the
// post right before it, and `before` selects the posts strictly older than the one it names, so reading before
// prev_post_id would skip that post.
func olderCursor(list postList) string {
	if !validID(list.PrevPostID) || len(list.Order) == 0 {
		return ""
	}
	cursor := list.Order[len(list.Order)-1]
	if !validID(cursor) {
		return ""
	}
	return cursor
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
