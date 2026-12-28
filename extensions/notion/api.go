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
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const apiBase = "https://api.notion.com/v1"
const notionVersion = "2022-06-28"
const maxResponseBytes = 4 << 20

var (
	errToken       = errors.New("Notion rejected the integration secret or it cannot access that page")
	errUnavailable = errors.New("Notion could not be reached; try again later")
	errNotFound    = errors.New("Notion could not find that shared page")
	errRateLimited = errors.New("Notion rate limit reached; try again later")

	bearerSecretRe   = regexp.MustCompile(`(?i)\bBearer\s+\S+`)
	notionSecretRe   = regexp.MustCompile(`\b(?:ntn|secret)_[A-Za-z0-9_-]{4,}`)
	urlCredentialsRe = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^\s/@"']+(@)`)
)

type client struct {
	base, token string
	http        *http.Client
}

func newClient(base, token string) *client {
	return &client{
		base:  strings.TrimRight(base, "/"),
		token: strings.TrimSpace(token),
		http:  ext.NewSafeHTTPClient(20 * time.Second),
	}
}

func validToken(token string) bool {
	if token == "" || !utf8.ValidString(token) {
		return false
	}
	for _, r := range token {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return false
		}
	}
	return true
}

func redactSecrets(text, token string) string {
	if token != "" {
		text = strings.ReplaceAll(text, token, "[REDACTED]")
	}
	text = bearerSecretRe.ReplaceAllString(text, "Bearer [REDACTED]")
	text = notionSecretRe.ReplaceAllString(text, "[REDACTED]")
	text = urlCredentialsRe.ReplaceAllString(text, "${1}[REDACTED]${2}")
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
	if c == nil || c.token == "" {
		return errors.New("Notion integration secret is not configured")
	}
	if !validToken(c.token) {
		return errToken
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
	req.Header.Set("Notion-Version", notionVersion)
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
			res.Body.Close()
		}
		return sanitizeTransportError(ctx, err, c.token)
	}
	defer res.Body.Close()
	data, err := ext.ReadBounded(res.Body, maxResponseBytes)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return errors.New("Notion returned an oversized response")
	}
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil || len(data) == 0 {
			return nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Notion returned invalid JSON")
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
		return errors.New("Notion rejected the page or block fields")
	default:
		return fmt.Errorf("Notion returned HTTP %d", res.StatusCode)
	}
}

func (c *client) search(ctx context.Context, query, cursor string) (notionList[notionPage], error) {
	if err := validQuery(query); err != nil {
		return notionList[notionPage]{}, err
	}
	if cursor != "" {
		if err := validCursor(cursor); err != nil {
			return notionList[notionPage]{}, err
		}
	}
	in := map[string]any{"filter": map[string]string{"property": "object", "value": "page"}, "page_size": 50, "sort": map[string]string{"direction": "descending", "timestamp": "last_edited_time"}}
	if query != "" {
		in["query"] = query
	}
	if cursor != "" {
		in["start_cursor"] = cursor
	}
	var out notionList[notionPage]
	err := c.do(ctx, http.MethodPost, "/search", nil, in, &out)
	return out, err
}

func (c *client) children(ctx context.Context, id, cursor string) (notionList[block], error) {
	if err := validNotionID(id); err != nil {
		return notionList[block]{}, err
	}
	q := url.Values{"page_size": {"100"}}
	if cursor != "" {
		if err := validCursor(cursor); err != nil {
			return notionList[block]{}, err
		}
		q.Set("start_cursor", cursor)
	}
	var out notionList[block]
	err := c.do(ctx, http.MethodGet, "/blocks/"+url.PathEscape(id)+"/children", q, nil, &out)
	return out, err
}

func (c *client) page(ctx context.Context, id string) (notionPage, error) {
	if err := validNotionID(id); err != nil {
		return notionPage{}, err
	}
	var out notionPage
	err := c.do(ctx, http.MethodGet, "/pages/"+url.PathEscape(id), nil, nil, &out)
	return out, err
}

type appendChildrenRequest struct {
	Children []blockRequest `json:"children"`
}

type createPageParentRequest struct {
	Type   string `json:"type"`
	PageID string `json:"page_id"`
}

type createPageTitleProp struct {
	Title []richTextRequest `json:"title"`
}

type createPageProperties struct {
	Title createPageTitleProp `json:"title"`
}

type createPageRequest struct {
	Parent     createPageParentRequest `json:"parent"`
	Properties createPageProperties    `json:"properties"`
	Children   []blockRequest          `json:"children,omitempty"`
}

func (c *client) append(ctx context.Context, id string, children []blockRequest) error {
	if err := validNotionID(id); err != nil {
		return err
	}
	return c.do(ctx, http.MethodPatch, "/blocks/"+url.PathEscape(id)+"/children", nil, appendChildrenRequest{Children: children}, nil)
}

func (c *client) create(ctx context.Context, parentID, title, content string) (notionPage, error) {
	if err := validNotionID(parentID); err != nil {
		return notionPage{}, err
	}
	in := createPageRequest{
		Parent:     createPageParentRequest{Type: "page_id", PageID: parentID},
		Properties: createPageProperties{Title: createPageTitleProp{Title: textItems(title)}},
	}
	if content != "" {
		in.Children = []blockRequest{paragraphRequest(content)}
	}
	var out notionPage
	err := c.do(ctx, http.MethodPost, "/pages", nil, in, &out)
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
