package feed

import (
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ProjectCards attaches the latest visible evidence to each card. Index the
// page once so unrelated messages aren't revisited for every active task.
func ProjectCards(items []assistantwire.FeedItem, cards map[string]assistantwire.TaskCard) []assistantwire.TaskCard {
	byRef := make(map[string][]int)
	if len(cards) > 0 {
		for i, it := range items {
			if it.Ref != "" {
				byRef[it.Ref] = append(byRef[it.Ref], i)
			}
		}
	}
	out := make([]assistantwire.TaskCard, 0, len(cards))
	for _, card := range cards {
		var receiptAt, reportAt time.Time
		for _, i := range byRef[card.TodoID] {
			it := &items[i]
			switch it.Kind {
			case "receipt":
				if card.ReceiptID == "" || it.At.After(receiptAt) || it.At.Equal(receiptAt) && it.ID > card.ReceiptID {
					card.ReceiptID, receiptAt = it.ID, it.At
				}
			case "report":
				if card.ReportID == "" || it.At.After(reportAt) || it.At.Equal(reportAt) && it.ID > card.ReportID {
					card.ReportID, reportAt = it.ID, it.At
				}
			}
			if it.At.After(card.UpdatedAt) {
				card.UpdatedAt = it.At
			}
		}
		out = append(out, card)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].At.Equal(out[j].At) {
			return out[i].ID < out[j].ID
		}
		return out[i].At.Before(out[j].At)
	})
	return out
}
