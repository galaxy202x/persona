package feed

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestProjectCardsKeepsLatestEvidenceScopedToTodo(t *testing.T) {
	at := time.Unix(42, 0)
	items := []assistantwire.FeedItem{
		{ID: "b", Kind: "receipt", Ref: "x", At: at},
		{ID: "a", Kind: "receipt", Ref: "x", At: at},
		{ID: "c", Kind: "report", Ref: "x", At: at},
		{ID: "d", Kind: "receipt", Ref: "y", At: at.Add(time.Hour)},
		{ID: "e", Kind: "report", At: at},
	}
	cards := ProjectCards(items, map[string]assistantwire.TaskCard{"a": {ID: "a", TodoID: "x"}, "b": {ID: "b"}})
	if len(cards) != 2 || cards[0].ID != "a" || cards[0].ReceiptID != "b" || cards[0].ReportID != "c" || !cards[0].UpdatedAt.Equal(at) || cards[1].ReportID != "" {
		t.Fatalf("cards: %+v", cards)
	}
}
