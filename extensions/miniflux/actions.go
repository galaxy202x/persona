package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type entryArgs struct {
	EntryID int64 `json:"entry_id"`
}

func (in entryArgs) validate() error { return entryIDValid(in.EntryID) }

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	if name != "miniflux_mark_read" && name != "miniflux_toggle_bookmark" {
		return nil, errors.New("unknown action " + name)
	}
	var in entryArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	var summary string
	if name == "miniflux_mark_read" {
		summary = fmt.Sprintf("Mark Miniflux entry #%d read", in.EntryID)
	} else {
		summary = fmt.Sprintf("Toggle the bookmark state of Miniflux entry #%d", in.EntryID)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	if name != "miniflux_mark_read" && name != "miniflux_toggle_bookmark" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in entryArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	cli, hub, receipts := a.snapshot()
	if cli == nil || cli.base == "" || cli.token == "" {
		return nil, errors.New("Miniflux API key is not configured")
	}
	if receipts == nil {
		return nil, errors.New("Miniflux write receipt store is unavailable")
	}
	// notify runs exactly once, inside the first successful remote write. It is
	// bound to that write rather than to the leader's wait, so a canceled leader
	// whose detached write finishes still records sync and invalidates the UI.
	// Replayed done receipts never run the write closure, so they do not repeat
	// the invalidation.
	notify := func() {
		a.recordFor(cli, nil)
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
	}
	var fn func() (string, error)
	if name == "miniflux_mark_read" {
		fn = func() (string, error) {
			// The write runs detached from the caller's cancellation so a
			// canceled leader only stops waiting; it must not abort the shared
			// write for coalesced waiters. The timer is created here, inside the
			// running write, so non-leader paths never allocate one.
			writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancelWrite()
			if err := cli.markRead(writeCtx, in.EntryID); err != nil {
				return "", err
			}
			notify()
			return fmt.Sprintf("Marked entry #%d read", in.EntryID), nil
		}
	} else {
		fn = func() (string, error) {
			writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancelWrite()
			if err := cli.toggleBookmark(writeCtx, in.EntryID); err != nil {
				return "", err
			}
			notify()
			return fmt.Sprintf("Toggled bookmark for entry #%d", in.EntryID), nil
		}
	}
	keyData, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	text, err := receipts.commitCtx(ctx, requestID, name+":"+string(keyData), fn)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}
