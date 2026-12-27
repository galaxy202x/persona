package kb

import (
	"bytes"
	"context"
	"encoding/json"
)

// entryCountsYieldEvery is how many chats EntryCountsWithYield scans between cooperative yields. Each chat is one
// stamp-validated facts lookup, so this keeps cancellation and background-pressure waits prompt without yielding
// once per chat.
const entryCountsYieldEvery = 256

func entityUpdateAffectsCounts(kind string, current, incoming map[string]json.RawMessage) bool {
	switch kind {
	case KindChat:
		return false
	case KindProject, KindPerson:
		return !bytes.Equal(current["status"], incoming["status"])
	case KindDoc, KindEvent:
		return jsonStringNonEmpty(current["title"]) != jsonStringNonEmpty(incoming["title"])
	case KindTopic:
		return jsonIntPositive(current["points"]) != jsonIntPositive(incoming["points"]) ||
			!bytes.Equal(current["status"], incoming["status"])
	default:
		return true
	}
}

func jsonStringNonEmpty(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var s string
	return json.Unmarshal(raw, &s) == nil && s != ""
}

func jsonIntPositive(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var n int
	return json.Unmarshal(raw, &n) == nil && n > 0
}

// EntryCounts is len(List(kind, "")) for every kind the knowledge-base overview counts, without building, copying or
// ranking the entries: chats through the scalar facts index (one stat each), people and projects through the entry
// index, documents, meetings and events through the item metadata cache with List's own filters (titled, and a
// meeting folded into its recording's once). Topics and recordings keep List's path; they are few.
func (e *Engine) EntryCounts(ctx context.Context) (map[string]int, error) {
	return e.EntryCountsWithYield(ctx, nil)
}

// EntryCountsWithYield is EntryCounts with a cooperative wait every 256 chats. The background stats snapshot passes
// a yield function that gives way to foreground searches and host pressure; ordinary callers pass nil.
func (e *Engine) EntryCountsWithYield(ctx context.Context, waitYield func(context.Context) error) (map[string]int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	out := map[string]int{}
	for _, kind := range []string{KindProject, KindPerson} {
		rows, err := e.indexedEntries(ctx, kind)
		if err != nil {
			return nil, err
		}
		out[kind] = len(rows)
	}
	ids, err := e.Store.entityIDs(KindChat)
	if err != nil {
		return nil, err
	}
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if i > 0 && i%entryCountsYieldEvery == 0 && waitYield != nil {
			if err := waitYield(ctx); err != nil {
				return nil, err
			}
		}
		if _, ok := e.Store.chatFacts(id); ok {
			out[KindChat]++
		}
	}
	for _, kind := range []string{KindDoc, KindMeeting, KindEvent} {
		items, err := e.Store.ItemsContext(ctx, kind)
		if err != nil {
			return nil, err
		}
		var fold meetingFold
		if kind == KindMeeting {
			fold = e.meetingFold(items)
		}
		n := 0
		for _, it := range items {
			if it.Title != "" && !fold.folds(it.ID) {
				n++
			}
		}
		out[kind] = n
	}
	for _, kind := range []string{KindTopic, KindRecording} {
		rows, err := e.ListContext(ctx, kind, "")
		if err != nil {
			return nil, err
		}
		out[kind] = len(rows)
	}
	return out, ctx.Err()
}
