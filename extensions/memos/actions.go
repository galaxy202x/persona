package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const detachedWriteTimeout = 30 * time.Second

type createArgs struct {
	Content string `json:"content"`
}

type updateArgs struct {
	MemoID  string `json:"memo_id"`
	Content string `json:"content"`
}

type pinArgs struct {
	MemoID string `json:"memo_id"`
	Pinned *bool  `json:"pinned"`
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	var summary string
	switch name {
	case "memos_create":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := validContent(in.Content); err != nil {
			return nil, err
		}
		summary = "Create a private Memos note\n\n" + in.Content
	case "memos_update":
		var in updateArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := validMemoID(in.MemoID); err != nil {
			return nil, err
		}
		if err := validContent(in.Content); err != nil {
			return nil, err
		}
		summary = "Replace the content of Memos note " + in.MemoID + "\n\n" + in.Content
	case "memos_toggle_pin":
		var in pinArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := validMemoID(in.MemoID); err != nil {
			return nil, err
		}
		if in.Pinned == nil {
			return nil, inputError{msg: "pinned must be true or false"}
		}
		summary = fmt.Sprintf("Set pinned=%v for Memos note %s", *in.Pinned, in.MemoID)
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doActionText(ctx context.Context, requestID, name string, raw json.RawMessage) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := validRequestID(requestID); err != nil {
		return "", err
	}
	snap := a.snapshot()
	baseCtx := context.WithoutCancel(ctx)
	var keyArgs any
	var preflight func() error
	var fn func() (string, error)
	switch name {
	case "memos_create":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		if err := validContent(in.Content); err != nil {
			return "", err
		}
		keyArgs = in
		fn = func() (string, error) {
			writeCtx, cancelWrite := context.WithTimeout(baseCtx, detachedWriteTimeout)
			defer cancelWrite()
			item, err := snap.client.create(writeCtx, in.Content)
			a.recordFor(snap.gen, err)
			if err != nil {
				return "", err
			}
			if snap.hub != nil {
				_ = snap.hub.Invalidate(pageUI)
			}
			noteName := sanitizeSingleLine(clipText(item.Name, 160))
			if noteName == "" {
				return "Created private Memos note", nil
			}
			return "Created private Memos note " + noteName, nil
		}
	case "memos_update":
		var in updateArgs
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		if err := validMemoID(in.MemoID); err != nil {
			return "", err
		}
		if err := validContent(in.Content); err != nil {
			return "", err
		}
		keyArgs = in
		preflight = func() error {
			checkCtx, cancelCheck := context.WithTimeout(baseCtx, detachedWriteTimeout)
			defer cancelCheck()
			return a.checkOwnerFor(checkCtx, snap, in.MemoID)
		}
		fn = func() (string, error) {
			writeCtx, cancelWrite := context.WithTimeout(baseCtx, detachedWriteTimeout)
			defer cancelWrite()
			_, err := snap.client.updateContent(writeCtx, in.MemoID, in.Content)
			a.recordFor(snap.gen, err)
			if err != nil {
				return "", err
			}
			if snap.hub != nil {
				_ = snap.hub.Invalidate(pageUI)
			}
			return "Updated Memos note " + in.MemoID, nil
		}
	case "memos_toggle_pin":
		var in pinArgs
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		if err := validMemoID(in.MemoID); err != nil {
			return "", err
		}
		if in.Pinned == nil {
			return "", inputError{msg: "pinned must be true or false"}
		}
		pinned := *in.Pinned
		keyArgs = in
		preflight = func() error {
			checkCtx, cancelCheck := context.WithTimeout(baseCtx, detachedWriteTimeout)
			defer cancelCheck()
			return a.checkOwnerFor(checkCtx, snap, in.MemoID)
		}
		fn = func() (string, error) {
			writeCtx, cancelWrite := context.WithTimeout(baseCtx, detachedWriteTimeout)
			defer cancelWrite()
			_, err := snap.client.updatePinned(writeCtx, in.MemoID, pinned)
			a.recordFor(snap.gen, err)
			if err != nil {
				return "", err
			}
			if snap.hub != nil {
				_ = snap.hub.Invalidate(pageUI)
			}
			return fmt.Sprintf("Set pinned=%v for Memos note %s", pinned, in.MemoID), nil
		}
	default:
		return "", fmt.Errorf("unknown action %q", name)
	}
	keyData, err := json.Marshal(keyArgs)
	if err != nil {
		return "", err
	}
	text, _, err := snap.receipts.commit(ctx, requestID, name+":"+string(keyData), preflight, fn)
	if err != nil {
		return "", err
	}
	return text, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	text, err := a.doActionText(ctx, requestID, name, raw)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}

func (a *app) checkOwnerFor(ctx context.Context, snap appSnapshot, id string) error {
	item, err := snap.client.memo(ctx, id)
	a.recordFor(snap.gen, err)
	if err != nil {
		return err
	}
	if snap.creator == "" || item.Creator != snap.creator {
		return errors.New("this memo does not belong to the configured Memos user; no change was made")
	}
	return nil
}
