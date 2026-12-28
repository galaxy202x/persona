package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

type readArgs struct {
	LinkID string `json:"link_id"`
}

type starArgs struct {
	LinkID  string `json:"link_id"`
	Starred *bool  `json:"starred"`
}

var errNotConfigured = errors.New("GoodLinks API token is not configured")

func decodeReadArgs(raw json.RawMessage) (readArgs, error) {
	var in readArgs
	if err := decodeStrictObject(raw, maxArgsBytes, &in, true, "link_id"); err != nil {
		return readArgs{}, fmt.Errorf("invalid arguments: %w", err)
	}
	if err := validLinkID(in.LinkID); err != nil {
		return readArgs{}, err
	}
	return in, nil
}

func decodeStarArgs(raw json.RawMessage) (starArgs, error) {
	var in starArgs
	if err := decodeStrictObject(raw, maxArgsBytes, &in, true, "link_id", "starred"); err != nil {
		return starArgs{}, fmt.Errorf("invalid arguments: %w", err)
	}
	if err := validLinkID(in.LinkID); err != nil {
		return starArgs{}, err
	}
	if in.Starred == nil {
		return starArgs{}, errors.New("starred is required")
	}
	return in, nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	var summary string
	switch name {
	case "goodlinks_mark_read":
		in, err := decodeReadArgs(raw)
		if err != nil {
			return nil, err
		}
		summary = "Mark GoodLinks link " + in.LinkID + " read"
	case "goodlinks_toggle_star":
		in, err := decodeStarArgs(raw)
		if err != nil {
			return nil, err
		}
		summary = fmt.Sprintf("Set starred=%v for GoodLinks link %s", *in.Starred, in.LinkID)
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	c, hub, receipts := a.snapshot()
	if c == nil || c.base == "" || c.token == "" {
		return nil, errNotConfigured
	}
	if receipts == nil {
		return nil, errStoreUnavailable
	}

	var keyData []byte
	var fn func(context.Context) (string, error)
	switch name {
	case "goodlinks_mark_read":
		in, err := decodeReadArgs(raw)
		if err != nil {
			return nil, err
		}
		keyData, _ = json.Marshal(in)
		fn = func(bg context.Context) (string, error) {
			if _, err := c.update(bg, in.LinkID, map[string]any{"read": true}); err != nil {
				return "", err
			}
			// The remote write succeeded exactly once on the leader. Record and
			// invalidate here so a canceled leader wait cannot drop them;
			// waiters and done-cache replays never run this closure.
			a.record(c, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return "Marked GoodLinks link read: " + in.LinkID, nil
		}
	case "goodlinks_toggle_star":
		in, err := decodeStarArgs(raw)
		if err != nil {
			return nil, err
		}
		starred := *in.Starred
		keyData, _ = json.Marshal(in)
		fn = func(bg context.Context) (string, error) {
			if _, err := c.update(bg, in.LinkID, map[string]any{"starred": starred}); err != nil {
				return "", err
			}
			a.record(c, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return fmt.Sprintf("Set starred=%v for GoodLinks link %s", starred, in.LinkID), nil
		}
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}

	key := name + ":" + string(keyData)
	text, _, err := receipts.commitCtx(ctx, requestID, key, fn)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}

func requirePositiveOffset(offset int) error {
	if offset < 0 {
		return errors.New("offset must not be negative")
	}
	return nil
}
