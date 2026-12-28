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
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	maxResponseBytes = 4 << 20
	maxAPIKeyBytes   = 4096
	maxObjectIDBytes = 256
	maxOffset        = 100000
	// maxQueryChars is the longest search query: the client, the page clip, the tool schema and the page state check use it.
	maxQueryChars = 200
)

var (
	errToken             = errors.New("Anytype rejected the API key; replace it in extension settings")
	errUnavailable       = errors.New("Anytype local API could not be reached; check the configured instance")
	errNotFound          = errors.New("Anytype could not find that space, object or type")
	errRateLimited       = errors.New("Anytype rate limit reached; try again later")
	errServer            = errors.New("Anytype returned an unexpected response")
	errOversizedResponse = errors.New("Anytype returned an oversized response")

	bearerSecretRe = regexp.MustCompile(`(?i)\bBearer\s+\S+`)
	basicSecretRe  = regexp.MustCompile(`(?i)\bBasic\s+\S+`)
)

type searchRequest struct {
	Query string `json:"query"`
}

type createObjectRequest struct {
	Name    string `json:"name"`
	Body    string `json:"body"`
	TypeKey string `json:"type_key"`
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

func redactURLUserinfo(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		idx := strings.Index(text[i:], "://")
		if idx < 0 {
			out.WriteString(text[i:])
			break
		}
		authStart := i + idx + 3
		out.WriteString(text[i:authStart])
		rest := text[authStart:]
		end := 0
		for end < len(rest) {
			b := rest[end]
			if b == '/' || b == '?' || b == '#' || b == ' ' || b == '\t' || b == '\r' || b == '\n' ||
				b == '"' || b == '\'' || b == ')' || b == ']' || b == '>' || b == ',' || b == ';' {
				break
			}
			if b == ':' && strings.HasPrefix(rest[end:], "://") {
				for end > 0 {
					p := rest[end-1]
					if (p >= 'a' && p <= 'z') || (p >= 'A' && p <= 'Z') || (p >= '0' && p <= '9') || p == '+' || p == '-' || p == '.' {
						end--
					} else {
						break
					}
				}
				break
			}
			end++
		}
		authority := rest[:end]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			out.WriteString("[REDACTED]@")
			out.WriteString(authority[at+1:])
			i = authStart + end
		} else {
			i = authStart
		}
	}
	return out.String()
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
		return errors.New("Anytype API key is not configured")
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
	req.Header.Set("Anytype-Version", "2025-11-08")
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
		if len(bytes.TrimSpace(data)) == 0 {
			return fmt.Errorf("%w: Anytype returned an empty response", errServer)
		}
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%w: Anytype returned invalid JSON", errServer)
		}
		return nil
	case res.StatusCode == http.StatusNoContent:
		if out != nil {
			return fmt.Errorf("%w: Anytype returned an empty response", errServer)
		}
		return nil
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return fmt.Errorf("%w: Anytype unexpectedly redirected the request (HTTP %d)", errServer, res.StatusCode)
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return errToken
	case res.StatusCode == http.StatusNotFound:
		return errNotFound
	case res.StatusCode == http.StatusTooManyRequests:
		return errRateLimited
	case res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusUnprocessableEntity:
		return errors.New("Anytype rejected the operation; check the fields and object type")
	default:
		return fmt.Errorf("%w: Anytype returned HTTP %d", errServer, res.StatusCode)
	}
}

func validObjectID(value string) error {
	if len(value) == 0 || len(value) > maxObjectIDBytes || !utf8.ValidString(value) || strings.TrimSpace(value) != value || value == "." || value == ".." || strings.ContainsAny(value, `\/?#%`) {
		return errors.New("space, object or type ID must be a single path segment")
	}
	for _, r := range value {
		if hasUnsafeInlineChar(r) {
			return errors.New("space, object or type ID must be a single path segment")
		}
	}
	lower := strings.ToLower(value)
	if strings.Contains(lower, "%2e") || strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return errors.New("space, object or type ID must be a single path segment")
	}
	return nil
}

func validOffset(offset int) error {
	if offset < 0 || offset > maxOffset {
		return errors.New("offset must be between 0 and 100000")
	}
	return nil
}

func validSearchQuery(query string) error {
	if !utf8.ValidString(query) || strings.TrimSpace(query) == "" || len([]rune(query)) > maxQueryChars {
		return errors.New("search text must be nonempty and at most 200 characters")
	}
	for _, r := range query {
		if hasUnsafeInlineChar(r) {
			return errors.New("search text contains unsupported control characters")
		}
	}
	return nil
}

func (c *client) spaces(ctx context.Context, offset int) (page[space], error) {
	if err := validOffset(offset); err != nil {
		return page[space]{}, err
	}
	q := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {"50"}}
	var out page[space]
	err := c.do(ctx, http.MethodGet, "/v1/spaces", q, nil, &out)
	return out, err
}

func (c *client) objects(ctx context.Context, spaceID string, offset int) (page[knowledgeObject], error) {
	if err := validObjectID(spaceID); err != nil {
		return page[knowledgeObject]{}, err
	}
	if err := validOffset(offset); err != nil {
		return page[knowledgeObject]{}, err
	}
	q := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {"50"}}
	var out page[knowledgeObject]
	err := c.do(ctx, http.MethodGet, "/v1/spaces/"+url.PathEscape(spaceID)+"/objects", q, nil, &out)
	return out, err
}

func (c *client) search(ctx context.Context, query string, offset int) (page[knowledgeObject], error) {
	if err := validSearchQuery(query); err != nil {
		return page[knowledgeObject]{}, err
	}
	if err := validOffset(offset); err != nil {
		return page[knowledgeObject]{}, err
	}
	q := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {"50"}}
	var out page[knowledgeObject]
	err := c.do(ctx, http.MethodPost, "/v1/search", q, searchRequest{Query: query}, &out)
	return out, err
}

func (c *client) object(ctx context.Context, spaceID, objectID string) (knowledgeObject, error) {
	var out knowledgeObject
	if err := validObjectID(spaceID); err != nil {
		return out, err
	}
	if err := validObjectID(objectID); err != nil {
		return out, err
	}
	var answer objectAnswer
	err := c.do(ctx, http.MethodGet, "/v1/spaces/"+url.PathEscape(spaceID)+"/objects/"+url.PathEscape(objectID), nil, nil, &answer)
	return answer.Object, err
}

func (c *client) types(ctx context.Context, spaceID string, offset int) (page[objectType], error) {
	if err := validObjectID(spaceID); err != nil {
		return page[objectType]{}, err
	}
	if err := validOffset(offset); err != nil {
		return page[objectType]{}, err
	}
	q := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {"50"}}
	var out page[objectType]
	err := c.do(ctx, http.MethodGet, "/v1/spaces/"+url.PathEscape(spaceID)+"/types", q, nil, &out)
	return out, err
}

func (c *client) createObject(ctx context.Context, spaceID, name, markdown, typeKey string) (knowledgeObject, error) {
	if err := validObjectID(spaceID); err != nil {
		return knowledgeObject{}, err
	}
	body := createObjectRequest{Name: name, Body: markdown, TypeKey: typeKey}
	var answer objectAnswer
	err := c.do(ctx, http.MethodPost, "/v1/spaces/"+url.PathEscape(spaceID)+"/objects", nil, body, &answer)
	return answer.Object, err
}

func objectText(item knowledgeObject) string {
	if item.Markdown != "" {
		return item.Markdown
	}
	if item.Body != "" {
		return item.Body
	}
	var lines []string
	for _, block := range item.Blocks {
		if block.Text != nil && block.Text.Text != "" {
			lines = append(lines, block.Text.Text)
		}
	}
	return strings.Join(lines, "\n\n")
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
