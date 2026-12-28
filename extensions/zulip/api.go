package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	errToken       = errors.New("Zulip rejected the API email or key; replace them in extension settings")
	errUnavailable = errors.New("Zulip could not be reached; try again later")
	errNotFound    = errors.New("Zulip could not find that stream or topic")
	errRateLimited = errors.New("Zulip rate limit reached; try again later")
)

type client struct {
	base, email, token string
	http               *http.Client
}

func newClient(base, email, token string) *client {
	base = strings.TrimRight(base, "/")
	if base != "" && !strings.HasSuffix(base, "/api/v1") {
		base += "/api/v1"
	}
	return &client{base: base, email: strings.TrimSpace(email), token: strings.TrimSpace(token), http: &http.Client{
		Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *client) get(ctx context.Context, path string, query url.Values, out any, required ...string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil || c.base == "" || c.email == "" || c.token == "" {
		return errors.New("Zulip API email and key are required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.email, c.token)
	req.Header.Set("Accept", "application/json")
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
		return fmt.Errorf("%w: %s", errUnavailable, redactNetworkError(err.Error(), c.token))
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return errUnavailable
	}
	if len(data) > maxResponseBytes {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxResponseBytes))
		return errors.New("Zulip returned an oversized response")
	}
	switch res.StatusCode {
	case http.StatusOK:
		if err := validateAPIReceipt(data, required...); err != nil {
			return err
		}
		if out != nil {
			if err := json.Unmarshal(data, out); err != nil {
				return errors.New("Zulip returned an invalid response schema")
			}
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errors.New("Zulip rejected the query; check stream/topic and pagination")
	default:
		return fmt.Errorf("Zulip returned HTTP %d", res.StatusCode)
	}
}

func (c *client) streams(ctx context.Context) ([]stream, error) {
	var out struct {
		Subscriptions []stream `json:"subscriptions"`
	}
	err := c.get(ctx, "/users/me/subscriptions", nil, &out, "subscriptions")
	return out.Subscriptions, err
}

func (c *client) topics(ctx context.Context, streamID int64) ([]topic, error) {
	if streamID <= 0 {
		return nil, errors.New("stream ID must be positive")
	}
	var out struct {
		Topics []topic `json:"topics"`
	}
	err := c.get(ctx, "/users/me/"+fmt.Sprint(streamID)+"/topics", nil, &out, "topics")
	return out.Topics, err
}

const maxTopicChars = 500

func (c *client) messages(ctx context.Context, streamID int64, topicName string, anchor int64, firstUnread bool) (messagePage, error) {
	if anchor < 0 {
		return messagePage{}, errors.New("invalid message anchor")
	}
	type narrowCondition struct {
		Operator string `json:"operator"`
		Operand  any    `json:"operand"`
	}
	narrow := []narrowCondition{}
	if streamID > 0 {
		narrow = append(narrow, narrowCondition{Operator: "stream", Operand: streamID})
	}
	if topicName != "" {
		if len([]rune(topicName)) > maxTopicChars || strings.ContainsAny(topicName, "\x00\r\n") {
			return messagePage{}, errors.New("invalid topic name")
		}
		narrow = append(narrow, narrowCondition{Operator: "topic", Operand: topicName})
	}
	encoded, _ := json.Marshal(narrow)
	q := url.Values{"narrow": {string(encoded)}, "num_before": {"15"}, "num_after": {"15"}, "apply_markdown": {"false"}, "allow_empty_topic_name": {"true"}}
	switch {
	case firstUnread:
		q.Set("use_first_unread_anchor", "true")
	case anchor == 0:
		q.Set("anchor", "newest")
		q.Set("num_before", "30")
		q.Set("num_after", "0")
	default:
		q.Set("anchor", fmt.Sprint(anchor))
	}
	var out messagePage
	err := c.get(ctx, "/messages", q, &out, "messages")
	return out, err
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
