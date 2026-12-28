package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

func validHTTPURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("url must be an absolute http(s) URL without embedded credentials")
	}
	u.Fragment = ""
	if len(u.String()) > 8192 {
		return "", errors.New("url is too long")
	}
	return u.String(), nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	var summary string
	switch name {
	case "linkwarden_save":
		var in struct {
			URL string `json:"url"`
		}
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		u, err := validHTTPURL(in.URL)
		if err != nil {
			return nil, err
		}
		summary = "Save to Linkwarden: " + u
	case "linkwarden_archive":
		var in struct {
			ID int64 `json:"id"`
		}
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if in.ID <= 0 {
			return nil, errors.New("link ID must be positive")
		}
		summary = fmt.Sprintf("Archive Linkwarden link %d", in.ID)
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	c, hub, receipts := a.snapshot()
	if c == nil || c.base == "" || c.token == "" {
		return nil, errors.New("Linkwarden is not configured")
	}
	// syncAfterWrite runs inside the detached write leader, after the remote
	// write succeeds and without holding the receipt lock. A leader whose
	// caller was cancelled still updates the last-sync time and invalidates the
	// UI; a done replay never runs the write closure, so these fire exactly once.
	syncAfterWrite := func() {
		a.record(c, nil)
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
	}
	var key string
	var fn func(context.Context) (string, error)
	switch name {
	case "linkwarden_save":
		var in struct {
			URL string `json:"url"`
		}
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		u, err := validHTTPURL(in.URL)
		if err != nil {
			return nil, err
		}
		keyData, _ := json.Marshal(map[string]any{"action": name, "url": u})
		key = string(keyData)
		fn = func(writeCtx context.Context) (string, error) {
			item, err := c.save(writeCtx, u)
			if err != nil {
				return "", err
			}
			if item.ID <= 0 {
				return "", errors.New("Linkwarden returned no link ID")
			}
			syncAfterWrite()
			return fmt.Sprintf("Saved to Linkwarden: %d", item.ID), nil
		}
	case "linkwarden_archive":
		var in struct {
			ID int64 `json:"id"`
		}
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if in.ID <= 0 {
			return nil, errors.New("link ID must be positive")
		}
		keyData, _ := json.Marshal(map[string]any{"action": name, "id": in.ID})
		key = string(keyData)
		fn = func(writeCtx context.Context) (string, error) {
			if err := c.archive(writeCtx, in.ID); err != nil {
				return "", err
			}
			syncAfterWrite()
			return fmt.Sprintf("Archived Linkwarden link %d", in.ID), nil
		}
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	text, err := receipts.commitCtx(ctx, requestID, key, fn)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}
