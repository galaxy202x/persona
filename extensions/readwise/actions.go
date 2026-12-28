package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	var summary string
	switch name {
	case "readwise_save":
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
		summary = "Save to Readwise Reader: " + u
	case "readwise_update":
		var in updateArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		patch, err := in.patch()
		if err != nil {
			return nil, err
		}
		data, _ := json.Marshal(patch)
		summary = "Update Readwise document " + in.ID + "\nOnly these fields: " + string(data)
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c, hub, receipts, gen := a.snapshot()
	if c == nil || receipts == nil {
		return nil, errors.New("Readwise is not initialized")
	}
	if c.token == "" {
		return nil, errors.New("Readwise access token is not configured")
	}

	var key string
	var fn func() (string, error)
	switch name {
	case "readwise_save":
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
		fn = func() (string, error) {
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			item, err := c.save(writeCtx, u)
			if err != nil {
				return "", err
			}
			if item.ID == "" {
				return "", errors.New("Readwise returned no document ID")
			}
			a.record(gen, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return "Saved to Readwise Reader: " + item.ID, nil
		}
	case "readwise_update":
		var in updateArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		patch, err := in.patch()
		if err != nil {
			return nil, err
		}
		keyData, _ := json.Marshal(map[string]any{"action": name, "id": in.ID, "patch": patch})
		key = string(keyData)
		fn = func() (string, error) {
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if err := c.update(writeCtx, in.ID, patch); err != nil {
				return "", err
			}
			a.record(gen, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return "Updated Readwise document " + in.ID, nil
		}
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}

	text, _, err := receipts.commitCtx(ctx, requestID, key, fn)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}
