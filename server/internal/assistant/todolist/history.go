package todolist

import (
	"context"
	"errors"
	"slices"
	"sort"
	"time"
)

// Filter before reading heavy history. The values that decide membership
// come from the same ordered projection used for global counts.
func Filter[T any](rows []T, conversation, related, waiting string, refs func(T) (string, string, string, string, string, string, string), state func(T) string) []T {
	if conversation == "" && related == "" && waiting == "" {
		return rows
	}
	var kin map[string]bool
	if related != "" {
		kin = RelatedConversationIDs(rows, related, refs)
	}
	out := make([]T, 0, len(rows))
	for _, r := range rows {
		id, _, chat, _, _, _, _ := refs(r)
		if conversation != "" && chat != conversation || related != "" && !kin[id] || waiting != "" && state(r) != waiting {
			continue
		}
		out = append(out, r)
	}
	return out
}

// FillPage fetches only historical candidates for this cursor. Leave the
// original slice intact for the byte-budget and continuation calculation.
func FillPage[T, V any](ctx context.Context, rows []T, limit int, after *Cursor,
	key func(T) (time.Time, string, bool), load func(context.Context, []string, bool) (map[string]*V, error), apply func(*T, *V) bool) error {
	if after != nil {
		start := sort.Search(len(rows), func(i int) bool { at, id, _ := key(rows[i]); return AfterCursor(at, id, *after) })
		rows = rows[start:]
	}
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	var ids []string
	byID := map[string]*T{}
	for i, r := range rows {
		if _, id, cold := key(r); cold {
			ids = append(ids, id)
			byID[id] = &rows[i]
		}
	}
	for page := range slices.Chunk(ids, 128) {
		full, err := load(ctx, page, true)
		if err != nil {
			return err
		}
		for _, id := range page {
			if full[id] == nil || !apply(byID[id], full[id]) {
				return errors.New("historical task changed during pagination")
			}
		}
	}
	return nil
}
