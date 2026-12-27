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
)

var (
	errToken       = errors.New("Graft rejected the access token; replace it in extension settings")
	errReadOnly    = errors.New("this Graft repository is in shadow_read_only mode; write actions are disabled")
	errForbidden   = errors.New("Graft denied permission for this operation")
	errUnavailable = errors.New("Graft could not be reached; try again later")
	errNotFound    = errors.New("Graft could not find that pull request or repository")
	errRateLimited = errors.New("Graft rate limit reached; try again later")
	errRejected    = errors.New("Graft rejected the operation; check the fields and permissions")
)

const userAgent = "persona-extension-graft/0.1"

type client struct {
	base, token string
	http        *http.Client
}

func newClient(base, token string) *client {
	return &client{
		base:  strings.TrimRight(base, "/"),
		token: strings.TrimSpace(token),
		http: &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if c.token == "" {
		return errors.New("Graft access token is not configured")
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
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", errUnavailable, err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
	if err != nil {
		return errUnavailable
	}
	if len(data) > 4<<20 {
		return errors.New("Graft returned an oversized response")
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil || len(data) == 0 {
			return nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Graft returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		return nil
	case http.StatusUnauthorized:
		return errToken
	case http.StatusForbidden:
		if strings.Contains(strings.ToLower(string(data)), "shadow_read_only") {
			return errReadOnly
		}
		return errForbidden
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errRejected
	default:
		return fmt.Errorf("Graft returned HTTP %d", res.StatusCode)
	}
}

func validRepo(owner, repo string) error {
	for _, value := range []string{owner, repo} {
		if len(value) == 0 || len(value) > 128 || value == "." || value == ".." ||
			strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n/?#\\") {
			return errors.New("owner and repository must be single path segments")
		}
	}
	return nil
}

func personaRepoPath(owner, repo string) string {
	return "/api/v1/persona/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

func repoPath(owner, repo string) string {
	return "/api/v1/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

func (c *client) pullRequests(ctx context.Context, owner, repo, state string) ([]pullRequest, error) {
	if err := validRepo(owner, repo); err != nil {
		return nil, err
	}
	if state == "" {
		state = "open"
	}
	switch state {
	case "open", "closed", "merged", "all":
	default:
		return nil, errors.New("state must be open, closed, merged, or all")
	}
	q := url.Values{"state": {state}}
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, personaRepoPath(owner, repo)+"/pulls", q, nil, &raw); err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	var list []pullRequest
	if err := json.Unmarshal(raw, &list); err == nil {
		return list, nil
	}
	var env struct {
		Pulls []pullRequest `json:"pulls"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, errors.New("Graft returned invalid pull request list JSON")
	}
	return env.Pulls, nil
}

func (c *client) pullRequest(ctx context.Context, owner, repo string, id int64) (pullRequest, error) {
	var out pullRequest
	if id <= 0 {
		return out, errors.New("pull request number must be positive")
	}
	if err := validRepo(owner, repo); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodGet, personaRepoPath(owner, repo)+"/pulls/"+strconv.FormatInt(id, 10), nil, nil, &out)
	return out, err
}

func (c *client) comments(ctx context.Context, owner, repo string, id int64) ([]comment, error) {
	if id <= 0 {
		return nil, errors.New("pull request number must be positive")
	}
	if err := validRepo(owner, repo); err != nil {
		return nil, err
	}
	var out []comment
	err := c.do(ctx, http.MethodGet, personaRepoPath(owner, repo)+"/pulls/"+strconv.FormatInt(id, 10)+"/comments", nil, nil, &out)
	return out, err
}

func (c *client) comment(ctx context.Context, owner, repo string, id int64, body string) (comment, error) {
	if id <= 0 {
		return comment{}, errors.New("pull request number must be positive")
	}
	if err := validRepo(owner, repo); err != nil {
		return comment{}, err
	}
	var out comment
	err := c.do(ctx, http.MethodPost, personaRepoPath(owner, repo)+"/pulls/"+strconv.FormatInt(id, 10)+"/comments", nil, map[string]string{"body": body}, &out)
	return out, err
}

func (c *client) radar(ctx context.Context, owner, repo string) (radarReport, error) {
	var out radarReport
	if err := validRepo(owner, repo); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodGet, repoPath(owner, repo)+"/radar", nil, nil, &out)
	return out, err
}

func (c *client) shadowReport(ctx context.Context, owner, repo string) (shadowReport, error) {
	var out shadowReport
	if err := validRepo(owner, repo); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodGet, repoPath(owner, repo)+"/shadow/report", nil, nil, &out)
	return out, err
}

func safePRLink(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return raw
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}

func shortOID(oid string) string {
	if len(oid) > 12 {
		return oid[:12]
	}
	return oid
}
