package durablehistory

import (
	"context"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type slicedHistoryStore struct {
	PageStore
	all []logwire.Item
}

func (s slicedHistoryStore) ConversationItems(_ context.Context, _, _, _ string, after, through, limit int, newest bool) ([]logwire.Item, error) {
	var filtered []logwire.Item
	for _, r := range s.all {
		if r.Item.Seq > after && r.Item.Seq <= through {
			filtered = append(filtered, r)
		}
	}
	if len(filtered) > limit {
		if newest {
			filtered = filtered[len(filtered)-limit:]
		} else {
			filtered = filtered[:limit]
		}
	}
	return filtered, nil
}

func TestHistoryPageResolvesTurnOriginAcrossLongSingleTurn(t *testing.T) {
	const total = 2250
	rows := make([]logwire.Item, 0, total)
	rows = append(rows, logwire.Item{
		Complete: true,
		Item:     proto.Item{ID: "u-open#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Ship completed PRs", ClientMsgID: "c1"},
	})
	for seq := 2; seq <= total; seq++ {
		if seq == 1200 {
			rows = append(rows, logwire.Item{
				Complete: true,
				Item:     proto.Item{ID: "q-mid#0", Seq: seq, Role: "user", Kind: proto.KindText, Text: "Check CI too", ClientMsgID: "c2", Queued: true},
			})
			continue
		}
		rows = append(rows, logwire.Item{
			Complete: true,
			Item:     proto.Item{ID: fmt.Sprintf("a-%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: "step"},
		})
	}
	tail := total
	h := &db.ConversationHistory{
		MachineID: "box",
		SessionID: "chat-1",
		History:   "gen-1",
		Coverage:  []logwire.Range{{From: 0, Through: total}},
		TailSeq:   &tail,
	}
	c := New(fakeHost{platformtest.NewBase(t)})
	page, covPartial, _, ok := c.historyPage(t.Context(), slicedHistoryStore{all: rows}, h, Params{SessionID: "chat-1", Turns: 1, LazyImages: true}, true, false)
	if !ok || covPartial {
		t.Fatalf("historyPage: ok=%v covPartial=%v", ok, covPartial)
	}
	if len(page.Items) != 2000 {
		t.Fatalf("len(page.Items) = %d, want 2000", len(page.Items))
	}
	if page.TurnOrigin == nil || !page.TurnOrigin.Complete || page.TurnOrigin.Opening == nil {
		t.Fatalf("TurnOrigin = %+v, want Complete", page.TurnOrigin)
	}
	if page.TurnOrigin.Opening.Text != "Ship completed PRs" || page.TurnOrigin.Opening.ClientMsgID != "c1" {
		t.Fatalf("Opening = %+v, want owner prompt c1", page.TurnOrigin.Opening)
	}
	if len(page.TurnOrigin.UserItems) != 2 || page.TurnOrigin.UserItems[1].ClientMsgID != "c2" {
		t.Fatalf("UserItems = %+v, want [c1, c2]", page.TurnOrigin.UserItems)
	}

	// Partial coverage fails closed (no TurnOrigin).
	partialHist := *h
	partialHist.Coverage = []logwire.Range{{From: 100, Through: total}}
	pPage, pPartial, _, ok := c.historyPage(t.Context(), slicedHistoryStore{all: rows}, &partialHist, Params{SessionID: "chat-1", Turns: 1, LazyImages: true}, true, true)
	if !ok || !pPartial || pPage.TurnOrigin != nil {
		t.Fatalf("partial coverage: ok=%v partial=%v origin=%+v, want nil origin", ok, pPartial, pPage.TurnOrigin)
	}
}
