package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type favoriteArgs struct {
	AssetID  string `json:"asset_id"`
	Favorite *bool  `json:"favorite"`
}

func (in favoriteArgs) validate() error {
	if !validAssetID(in.AssetID) {
		return errors.New("asset ID must be a UUID returned by Immich")
	}
	if in.Favorite == nil {
		return errors.New("favorite is required")
	}
	return nil
}

func decodeFavoriteArgs(raw json.RawMessage) (favoriteArgs, error) {
	var in favoriteArgs
	if err := decodeStrictObject(raw, maxArgsBytes, &in, true, "asset_id", "favorite"); err != nil {
		return favoriteArgs{}, fmt.Errorf("invalid arguments: %w", err)
	}
	if err := in.validate(); err != nil {
		return favoriteArgs{}, err
	}
	return in, nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	if name != "immich_set_favorite" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	in, err := decodeFavoriteArgs(raw)
	if err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": fmt.Sprintf("Update Immich asset %s\nFavorite: %v\nOnly isFavorite is changed", in.AssetID, *in.Favorite)}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	// Refuse a canceled entry before touching the receipt state machine.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	if name != "immich_set_favorite" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	in, err := decodeFavoriteArgs(raw)
	if err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	c, hub, receipts := a.snapshot()
	if c == nil || !c.configured() {
		return nil, errNotConfigured
	}
	if receipts == nil {
		// Never substitute a throwaway store: it would silently break per-request-id
		// idempotency and singleflight.
		return nil, errStoreUnavailable
	}
	fav := *in.Favorite
	keyData, _ := json.Marshal(in)
	key := name + ":" + string(keyData)
	text, _, err := receipts.commitCtx(ctx, requestID, key, func() (string, error) {
		// Detach the leader's cancellation so it cannot abort the in-flight write
		// and kill merged waiters; bound the write itself instead. The timer is
		// created only inside the leader's function, never on non-leader paths.
		writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancelWrite()
		if err := c.favorite(writeCtx, in.AssetID, fav); err != nil {
			return "", err
		}
		// Bind success side effects to the single remote write itself so a
		// canceled leader never drops status sync or UI invalidation; merged
		// waiters and done-cache replays never execute this closure.
		a.record(c, nil)
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
		return fmt.Sprintf("Updated Immich asset %s; favorite: %v", in.AssetID, fav), nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}
