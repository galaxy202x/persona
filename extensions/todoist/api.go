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

	"github.com/nwverse/persona/sdk/go/ext"
)

// A projected read can consume a successful response incrementally.
// Authentication, timeout, redirect and error handling stay in do.
type responseReader interface {
	readResponse(context.Context, io.Reader) error
}

const (
	apiBase         = "https://api.todoist.com/api/v1"
	maxResponseBody = 4 << 20
	apiPageSize     = 50
)

var (
	errNoToken     = errors.New("Todoist API token is not configured")
	errBadToken    = errors.New("Todoist API token contains whitespace or control characters; replace it in extension settings")
	errToken       = errors.New("Todoist rejected the access token; replace it in extension settings")
	errNotFound    = errors.New("Todoist could not find that task or project")
	errUnavailable = errors.New("Todoist could not be reached; try again later")
	errRateLimited = errors.New("Todoist rate limit reached; try again shortly")
	errRedirect    = errors.New("Todoist answered with a redirect, which is refused so the access token stays on api.todoist.com")
	errForeignHost = errors.New("refusing to send the Todoist access token to an unexpected host")
	errBadRequest  = errors.New("Todoist rejected the task fields")
)

type client struct {
	base    *url.URL
	token   string
	http    *http.Client
	err     error
	secrets []string
}

func newClient(base, token string) *client {
	c := &client{
		token: strings.TrimSpace(token),
		http:  ext.NewSafeHTTPClient(15 * time.Second),
	}
	if c.token != "" {
		appendSecrets(&c.secrets, "Bearer "+c.token, c.token, basicToken(c.token))
		if err := validAPIToken(c.token); err != nil {
			c.err = err
		}
	}
	u, err := parseBaseURL(base)
	if err != nil {
		if c.err == nil {
			c.err = err
		}
	} else {
		c.base = u
		if envProxy, perr := http.ProxyFromEnvironment(&http.Request{URL: u}); perr == nil && envProxy != nil {
			addProxySecrets(&c.secrets, envProxy)
		}
	}
	slices.SortFunc(c.secrets, func(a, b string) int { return len(b) - len(a) })
	return c
}

func parseBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u == nil || u.Host == "" || u.Hostname() == "" ||
		(u.Scheme != "https" && u.Scheme != "http") ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errForeignHost
	}
	return u, nil
}

func validAPIToken(token string) error {
	if strings.IndexFunc(token, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isUnsafeDisplayRune(r)
	}) >= 0 {
		return errBadToken
	}
	return nil
}

func basicToken(token string) string {
	return base64.StdEncoding.EncodeToString([]byte(token + ":"))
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
	if user != "" {
		appendSecrets(dst,
			user,
			url.PathEscape(user),
			url.QueryEscape(user),
			base64.StdEncoding.EncodeToString([]byte(user+":")),
		)
	}
}

// redact removes the API token, its Bearer/Basic encodings, and any proxy or
// URL userinfo credentials from error strings before returning or storing them.
func (c *client) redact(text string) string {
	text = redactURLUserinfo(text)
	if c == nil {
		return text
	}
	for _, s := range c.secrets {
		if s != "" {
			text = strings.ReplaceAll(text, s, "[redacted]")
		}
	}
	return text
}

// redactURLUserinfo scrubs scheme://userinfo@ segments (including token-only
// usernames that (*url.URL).Redacted leaves exposed) from arbitrary error text.
func redactURLUserinfo(text string) string {
	if !strings.Contains(text, "://") || !strings.Contains(text, "@") {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	i := 0
	for i < len(text) {
		idx := strings.Index(text[i:], "://")
		if idx < 0 {
			out.WriteString(text[i:])
			break
		}
		authStart := i + idx + 3
		out.WriteString(text[i:authStart])
		rest := text[authStart:]
		end := strings.IndexAny(rest, "/?#\\ \t\r\n\v\f\"<>")
		if end < 0 {
			end = len(rest)
		}
		if end > 0 && end < len(rest) && rest[end-1] == ':' && strings.HasPrefix(rest[end:], "//") {
			end--
		}
		authority := rest[:end]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			out.WriteString("[redacted]@")
			out.WriteString(authority[at+1:])
			i = authStart + end
		} else {
			i = authStart
		}
	}
	return out.String()
}

func validAPIPath(path string) bool {
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\\?#") {
		return false
	}
	if strings.IndexFunc(path, func(r rune) bool {
		return unicode.IsControl(r) || isUnsafeDisplayRune(r)
	}) >= 0 {
		return false
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if c == nil {
		return errNoToken
	}
	if c.err != nil {
		return c.err
	}
	if c.token == "" {
		return errNoToken
	}
	if c.base == nil || !validAPIPath(path) {
		return errForeignHost
	}
	if c.http == nil {
		return errUnavailable
	}
	basePrefix := strings.TrimRight(c.base.Path, "/")
	target, err := url.Parse(strings.TrimRight(c.base.String(), "/") + path)
	if err != nil || target == nil || !ext.SameOrigin(target, c.base) || target.User != nil ||
		target.Fragment != "" || !strings.HasPrefix(target.Path, basePrefix+"/") {
		return errForeignHost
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
		return errors.New("invalid Todoist request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("%w: %w", errUnavailable, cerr)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return fmt.Errorf("%w: %s", errUnavailable, clipText(c.redact(err.Error()), 300))
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return errRedirect
	}
	if stream, ok := out.(responseReader); ok && method == http.MethodGet &&
		(res.StatusCode == http.StatusOK || res.StatusCode == http.StatusCreated) {
		return stream.readResponse(ctx, res.Body)
	}
	data, err := ext.ReadBounded(res.Body, maxResponseBody)
	if err != nil {
		if errors.Is(err, ext.ErrResponseTooLarge) {
			return errors.New("Todoist returned an oversized response")
		}
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("%w: %w", errUnavailable, cerr)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return errUnavailable
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil || len(bytes.TrimSpace(data)) == 0 {
			return nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Todoist returned invalid JSON")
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
		return fmt.Errorf("%w (HTTP %d)", errBadRequest, res.StatusCode)
	default:
		return fmt.Errorf("Todoist returned HTTP %d", res.StatusCode)
	}
}

// requestPage keeps the page size, opaque cursor and endpoint handling
// identical for simple lists and complete project reads.
func (c *client) requestPage(ctx context.Context, path, cursor string, query url.Values, out any) error {
	q := url.Values{}
	for k, values := range query {
		q[k] = values
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	q.Set("limit", strconv.Itoa(apiPageSize))
	return c.do(ctx, http.MethodGet, path, q, nil, out)
}

// page decodes one current REST API response: results plus next_cursor. No second request per page.
func (c *client) page(ctx context.Context, path, cursor string, query url.Values, out any) (string, error) {
	var envelope struct {
		Results    json.RawMessage `json:"results"`
		NextCursor string          `json:"next_cursor"`
	}
	if err := c.requestPage(ctx, path, cursor, query, &envelope); err != nil {
		return "", err
	}
	if len(envelope.Results) == 0 {
		return "", errors.New("Todoist response has no results collection")
	}
	if err := json.Unmarshal(envelope.Results, out); err != nil {
		return "", errors.New("Todoist returned an invalid results collection")
	}
	return envelope.NextCursor, nil
}

const maxTaskPages = 6

// tasks reports whether another cursor remains after the requested pages.
func (c *client) tasks(ctx context.Context, projectID string, pages int) ([]task, bool, error) {
	q := url.Values{}
	if projectID != "" {
		if err := validID(projectID); err != nil {
			return nil, false, err
		}
		q.Set("project_id", projectID)
	}
	var out []task
	cursor, seen := "", map[string]bool{}
	for n := 0; n < max(1, min(pages, maxTaskPages)); n++ {
		var batch []task
		var err error
		cursor, err = c.page(ctx, "/tasks", cursor, q, &batch)
		if err != nil {
			return nil, false, err
		}
		out = append(out, batch...)
		if cursor == "" {
			return out, false, nil
		}
		if seen[cursor] {
			return nil, false, errors.New("Todoist repeated its pagination cursor")
		}
		seen[cursor] = true
	}
	return out, true, nil
}

func (c *client) context(ctx context.Context) (contextData, error) {
	var out = contextData{Projects: map[string]project{}, Sections: map[string]section{}, Labels: map[string]label{}}
	var projects []project
	if err := c.pages(ctx, "/projects", &projects); err != nil {
		return out, err
	}
	for _, p := range projects {
		out.Projects[p.ID] = p
	}
	var sections []section
	if err := c.pages(ctx, "/sections", &sections); err != nil {
		return out, err
	}
	for _, s := range sections {
		out.Sections[s.ID] = s
	}
	var labels []label
	if err := c.pages(ctx, "/labels", &labels); err != nil {
		return out, err
	}
	for _, l := range labels {
		out.Labels[l.Name] = l
	}
	return out, nil
}

func (c *client) pages[T any](ctx context.Context, path string, out *[]T) error {
	cursor, seen := "", map[string]bool{}
	for range 6 {
		var batch []T
		var err error
		cursor, err = c.page(ctx, path, cursor, nil, &batch)
		if err != nil {
			return err
		}
		*out = append(*out, batch...)
		if cursor == "" {
			return nil
		}
		if seen[cursor] {
			return errors.New("Todoist repeated its pagination cursor")
		}
		seen[cursor] = true
	}
	return nil
}

func (c *client) task(ctx context.Context, id string) (task, error) {
	if err := validID(id); err != nil {
		return task{}, err
	}
	var out task
	err := c.do(ctx, http.MethodGet, "/tasks/"+url.PathEscape(id), nil, nil, &out)
	return out, err
}

func (c *client) create(ctx context.Context, in map[string]any) (task, error) {
	var out task
	err := c.do(ctx, http.MethodPost, "/tasks", nil, in, &out)
	return out, err
}

func (c *client) update(ctx context.Context, id string, patch taskPatch) (task, error) {
	if err := validID(id); err != nil {
		return task{}, err
	}
	var out task
	err := c.do(ctx, http.MethodPost, "/tasks/"+url.PathEscape(id), nil, patch, &out)
	return out, err
}

func (c *client) complete(ctx context.Context, id string) error {
	if err := validID(id); err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, "/tasks/"+url.PathEscape(id)+"/close", nil, nil, nil)
}
