//persona:layer application
package bulkretry

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/i18n"
)

type skip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type result struct {
	Action    string             `json:"action"`
	Changed   []record.InboxItem `json:"changed"`
	IDs       []string           `json:"ids"`
	Unchanged []string           `json:"unchanged"`
	Skipped   []skip             `json:"skipped"`
	Failed    []string           `json:"failed"`
}

type candidate struct {
	id, version string
	item        *record.InboxItem
	mark        uint64
	link        *record.InboxChainLink
	blocked     bool
}

func eligible(item *record.InboxItem) bool {
	return item.RetryableFailure() && !item.ExternallyRouted() &&
		(item.Agent == nil || item.Agent.State != record.AgentRunning && item.Agent.State != record.AgentQueued)
}

func snapshot(book *ledger.Book, targets []inboxreconcile.BulkTarget, filter *inboxreconcile.BulkFilter,
	limit int, visible func(*record.InboxItem) bool) []candidate {
	var batch []candidate
	seen := map[string]bool{}
	book.Hold()
	add := func(id, version string) {
		if seen[id] {
			return
		}
		seen[id] = true
		entry := candidate{id: id, version: version}
		item := book.Held().Items()[id]
		if item != nil && visible(item) {
			entry.item, entry.mark, entry.link = item, book.MarkOf(id), item.LatestAgentLink()
		} else if filter != nil {
			return
		}
		batch = append(batch, entry)
	}
	if filter != nil {
		for id, item := range book.Held().Items() {
			if item != nil && eligible(item) && filter.MatchItem(item.Open(), item.Connector != nil, item.Source, item.Account, item.Tier, item.Kind) {
				add(id, record.VersionOf(item))
				if len(batch) > limit {
					break
				}
			}
		}
	} else {
		for _, target := range targets {
			add(target.ID(), target.Version())
			if len(batch) > limit {
				break
			}
		}
	}
	book.Release()
	return batch
}

func Serve(writer http.ResponseWriter, ctx context.Context, book *ledger.Book, targets []inboxreconcile.BulkTarget,
	filter *inboxreconcile.BulkFilter, asOf time.Time, limit int, visible func(*record.InboxItem) bool,
	private func(string) bool, allowed func(*record.InboxItem) bool, blocked func(context.Context, string, string) bool,
	prepare func(*record.InboxItem, time.Time) *ledger.Write, schedule func(context.Context)) {
	batch := snapshot(book, targets, filter, limit, visible)
	if len(batch) > limit {
		apierr.Write(writer, http.StatusRequestEntityTooLarge, i18n.ErrEnglish("inbox-errors.bulk_limit"))
		return
	}
	if filter != nil {
		slices.SortFunc(batch, func(left, right candidate) int { return strings.Compare(left.id, right.id) })
	}
	for index := range batch {
		entry := &batch[index]
		if entry.item != nil {
			link := entry.link
			entry.blocked = private(entry.id) || link != nil && blocked(ctx, link.MachineID, link.SessionID)
		}
	}
	out := result{Action: "retry", Changed: []record.InboxItem{}, IDs: []string{}, Unchanged: []string{}, Skipped: []skip{}, Failed: []string{}}
	var writes []*ledger.Write
	var agents []*record.InboxAgent
	book.Hold()
	now := time.Now().UTC()
	for _, entry := range batch {
		id, item := entry.id, entry.item
		switch {
		case item == nil || entry.blocked || !book.IsCurrent(item) || !visible(item):
			if filter == nil {
				out.Skipped = append(out.Skipped, skip{id, "missing"})
			}
		case book.Held().FilingHolds(id) || ctx.Err() != nil:
			out.Failed = append(out.Failed, id)
		case !eligible(item):
			out.Unchanged = append(out.Unchanged, id)
		case !book.SameMark(item, entry.mark) || entry.version != "" && entry.version != record.VersionOf(item) || filter != nil && item.ArrivedAfter(asOf):
			out.Skipped = append(out.Skipped, skip{id, "changed"})
		case !allowed(item):
			out.Skipped = append(out.Skipped, skip{id, "disabled"})
		default:
			write := prepare(item, now)
			agent := item.Agent
			if agent.SessionID != "" {
				agent.DeferRetry(now, item.Handling.State == record.HandlingLooking)
			}
			book.Settle(write)
			writes = append(writes, write)
			agents = append(agents, agent)
		}
	}
	book.Release()
	failed := book.SaveWrites(ctx, writes, "bulk handling retry")
	book.Hold()
	for index, write := range writes {
		agents[index].RetrySettled()
		item := write.Item()
		if failed[item.ID] || !book.IsCurrent(item) || !visible(item) {
			out.Failed = append(out.Failed, item.ID)
			continue
		}
		out.Changed = append(out.Changed, item.Listed())
		out.IDs = append(out.IDs, item.ID)
	}
	book.Release()
	if len(out.IDs) != 0 {
		schedule(ctx)
	}
	apierr.WriteJSON(writer, out)
}
