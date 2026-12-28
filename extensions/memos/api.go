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
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const maxResponseBytes = 4 << 20

var (
	errToken       = errors.New("Memos rejected the access token; replace it in extension settings")
	errUnavailable = errors.New("Memos could not be reached; try again later")
	errNotFound    = errors.New("Memos could not find that note or user")
	errRateLimited = errors.New("Memos rate limit reached; try again later")
)

type client struct {
	base, token, locale string
	http                *http.Client
}

type createMemoBody struct {
	Content    string `json:"content"`
	Visibility string `json:"visibility"`
	State      string `json:"state"`
}

type updateContentBody struct {
	Content string `json:"content"`
}

type updatePinnedBody struct {
	Pinned bool `json:"pinned"`
}

func newClient(base, token string) *client {
	return &client{
		base:  strings.TrimRight(strings.TrimSpace(base), "/"),
		token: token,
		http:  ext.NewSafeHTTPClient(20 * time.Second),
	}
}

func (c *client) closeIdleConnections() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if c == nil || c.base == "" || c.token == "" {
		return inputError{msg: "Memos access token is not configured"}
	}
	if err := validAccessToken(c.token); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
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
		return inputError{msg: "invalid Memos request URL"}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	httpClient := c.http
	if httpClient == nil {
		httpClient = ext.NewSafeHTTPClient(20 * time.Second)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return errUnavailable
	}
	defer res.Body.Close()
	data, err := ext.ReadBounded(res.Body, maxResponseBytes)
	if err != nil {
		if errors.Is(err, ext.ErrResponseTooLarge) {
			return errors.New("Memos returned an oversized response")
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return errUnavailable
	}
	switch {
	case res.StatusCode == http.StatusOK || res.StatusCode == http.StatusCreated:
		if out == nil || len(data) == 0 {
			return nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Memos returned invalid JSON")
		}
		return nil
	case res.StatusCode == http.StatusNoContent:
		return nil
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return fmt.Errorf("Memos returned an unexpected redirect (HTTP %d)", res.StatusCode)
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return errToken
	case res.StatusCode == http.StatusNotFound:
		return errNotFound
	case res.StatusCode == http.StatusTooManyRequests:
		return errRateLimited
	case res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusUnprocessableEntity:
		return errors.New("Memos rejected the operation; check the content and permissions")
	default:
		return fmt.Errorf("Memos returned HTTP %d", res.StatusCode)
	}
}

func quoteCEL(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}

const maxQueryChars = 200

func (c *client) memos(ctx context.Context, creator, view, query, token string) (memoPage, error) {
	if creator == "" || !strings.HasPrefix(creator, "users/") || validUsername(strings.TrimPrefix(creator, "users/")) != nil {
		return memoPage{}, inputError{msg: "invalid creator"}
	}
	if view != "recent" && view != "pinned" && view != "search" {
		return memoPage{}, inputError{msg: "view must be recent, pinned or search"}
	}
	if err := validPageToken(token); err != nil {
		return memoPage{}, err
	}
	if err := validQuery(query); err != nil {
		return memoPage{}, err
	}
	filter := "creator == " + quoteCEL(creator)
	switch view {
	case "pinned":
		filter += " && pinned == true"
	case "search":
		if strings.TrimSpace(query) == "" {
			return memoPage{}, inputError{msg: "search text is required"}
		}
		filter += " && content.contains(" + quoteCEL(query) + ")"
	}
	q := url.Values{"pageSize": {"50"}, "state": {"NORMAL"}, "orderBy": {"pinned desc, create_time desc"}, "filter": {filter}}
	if token != "" {
		q.Set("pageToken", token)
	}
	var out memoPage
	err := c.do(ctx, http.MethodGet, "/api/memos", q, nil, &out)
	return out, err
}

func memoPath(id string) string { return "/api/memos/" + url.PathEscape(id) }

func (c *client) memo(ctx context.Context, id string) (memo, error) {
	var out memo
	if err := validMemoID(id); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodGet, memoPath(id), nil, nil, &out)
	return out, err
}

func (c *client) currentUser(ctx context.Context, username string) (user, error) {
	var out user
	if err := validUsername(username); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodGet, "/api/users/"+url.PathEscape(username), nil, nil, &out)
	return out, err
}

func (c *client) create(ctx context.Context, content string) (memo, error) {
	var out memo
	err := c.do(ctx, http.MethodPost, "/api/memos", nil, createMemoBody{
		Content:    content,
		Visibility: "PRIVATE",
		State:      "NORMAL",
	}, &out)
	return out, err
}

func (c *client) updateContent(ctx context.Context, id, content string) (memo, error) {
	var out memo
	if err := validMemoID(id); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodPatch, memoPath(id), url.Values{"updateMask": {"content"}}, updateContentBody{
		Content: content,
	}, &out)
	return out, err
}

func (c *client) updatePinned(ctx context.Context, id string, pinned bool) (memo, error) {
	var out memo
	if err := validMemoID(id); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodPatch, memoPath(id), url.Values{"updateMask": {"pinned"}}, updatePinnedBody{
		Pinned: pinned,
	}, &out)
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

func pageCount(value int) string { return strconv.Itoa(value) }
