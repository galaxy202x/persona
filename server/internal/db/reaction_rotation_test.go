package db

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestReactionPhysicalRotation(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	p := ConversationPage{MachineID: "m", SessionID: "s", History: "before", ThroughSeq: 4, Tail: true}
	for i, id := range []string{"floor", "keep", "edited", "gone"} {
		p.Items = append(p.Items, historyItem(id, i+1, id))
	}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	w := ReactionWrite{ReactionChange: ReactionChange{History: p.History, Key: "ok", Expected: new(int64)}}
	for _, it := range p.Items {
		w.ItemID, w.OpID = it.ID, it.ID
		mustReact(t, d, w)
	}
	reactionSQL(t, d, `UPDATE assistant_message_reaction_deliveries SET not_before=now() WHERE item_id='keep'`)
	l, err := d.ClaimReaction(ctx, "auto", "", "", false)
	if err != nil || l.Item != "keep" {
		t.Fatal(l, err)
	}
	if err = d.StartReaction(ctx, l, "sent", "body", ""); err != nil {
		t.Fatal(err)
	}
	w.ItemID, w.OpID, w.Assistant, w.Key = "keep", "reply", true, "kiss"
	mustReact(t, d, w)
	p.History, p.ExpectedHistory, p.ClearFloorSeq = "after", p.History, new(int(1))
	p.Items = p.Items[:3]
	p.Items[2].Text = "changed"
	if err = d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	checkReactionRows(t, d, 2, 0, 0, 1)
	page, err := d.Reactions(ctx, "m", "s", "", nil)
	if err != nil || page.History != p.History || page.Revision != 6 || len(page.Items) != 2 || page.Items[0].ItemID != "keep" || page.Items[0].Revision != 5 || page.Items[1].Revision != 2 {
		t.Fatal(page, err)
	}
	if _, err = d.WriteReaction(ctx, "m", "s", w); !errors.Is(err, ErrReactionConflict) {
		t.Fatal(err)
	}
	w.History, w.Expected = p.History, new(int64(5))
	if r := mustReact(t, d, w); r.Replayed || r.Changed || r.History != p.History {
		t.Fatal(r)
	}
	if err = d.ReactionNotSent(ctx, "m", "s", "sent", ""); err != nil {
		t.Fatal(err)
	}
	checkReactionRows(t, d, 2, 1, 1, 0)
	notices, err := d.ReactionInvalidations(ctx)
	if err != nil || len(notices) != 1 || notices[0].History != p.History || notices[0].Revision != page.Revision {
		t.Fatal(notices, err)
	}
}

func TestReactionRotationAcrossCoverageGap(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	p := ConversationPage{MachineID: "m", SessionID: "s", History: "old", Tail: true, ThroughSeq: 4, Items: []proto.Item{historyItem("gone", 2, "a"), historyItem("late", 4, "b")}}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	for _, it := range p.Items {
		mustReact(t, d, ReactionWrite{ReactionChange: ReactionChange{History: p.History, ItemID: it.ID, OpID: it.ID, Key: "ok", Expected: new(int64)}})
	}
	late := p.Items[1:]
	p.History, p.ExpectedHistory, p.Items, p.Tail, p.ThroughSeq = "new", p.History, nil, false, 1
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	checkReactionRows(t, d, 2, 0, 2, 0)
	if page, err := d.Reactions(ctx, "m", "s", "", nil); err != nil || len(page.Items) != 0 {
		t.Fatal(page, err)
	}
	p.ExpectedHistory, p.FromSeq, p.ThroughSeq, p.Tail, p.Items = p.History, 3, 4, true, late
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	checkReactionRows(t, d, 2, 0, 2, 0)
	if page, err := d.Reactions(ctx, "m", "s", "", nil); err != nil || len(page.Items) != 1 || page.Items[0].ItemID != "late" {
		t.Fatal(page, err)
	}
	// Even an empty non-tail page can close the last gap.
	p.FromSeq, p.ThroughSeq, p.Tail, p.Items = 1, 3, false, nil
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	checkReactionRows(t, d, 1, 0, 1, 0)
}

func TestReactionLogicalRotation(t *testing.T) {
	for _, observeFirst := range []bool{true, false} {
		t.Run(fmt.Sprint("observeFirst=", observeFirst), func(t *testing.T) {
			d, _ := historyDB(t)
			ctx := t.Context()
			op := prepareLogicalSwitch(t, d)
			const m, s = "root-machine", "root-chat"
			p := ConversationPage{MachineID: m, SessionID: s, History: "source-one", ThroughSeq: 1, Tail: true, Items: []proto.Item{historyItem("keep", 1, "one")}}
			if err := d.PutConversationPage(ctx, p); err != nil {
				t.Fatal(err)
			}
			w := ReactionWrite{ReactionChange: ReactionChange{History: p.History, ItemID: "keep", OpID: "first", Key: "ok", Expected: new(int64)}}
			if _, err := d.WriteReaction(ctx, m, s, w); err != nil {
				t.Fatal(err)
			}
			if err := d.ActivateConversationSegment(ctx, m, s, op.OperationID, 1); err != nil {
				t.Fatal(err)
			}
			p.MachineID, p.SessionID, p.History, p.ThroughSeq = "target-machine", "target-chat", "source-two", 3
			p.Items = append(p.Items, historyItem("edit", 2, "two"), historyItem("gone", 3, "three"))
			if err := d.PutConversationPage(ctx, p); err != nil {
				t.Fatal(err)
			}
			for _, it := range p.Items {
				w.ItemID, w.OpID = proto.SegmentItemID("second", it.ID), it.ID
				if _, err := d.WriteReaction(ctx, m, s, w); err != nil {
					t.Fatal(err)
				}
			}
			p.ExpectedHistory, p.History, p.Items = p.History, "source-two:projected:new", p.Items[:2]
			p.Items[1].Text = "changed"
			observe := func() {
				if err := d.ObserveConversationSource(ctx, p.MachineID, p.SessionID, p.History); err != nil {
					t.Fatal(err)
				}
			}
			if observeFirst {
				observe()
				if page, err := d.Reactions(ctx, m, s, "", nil); err != nil || page.History == w.History || len(page.Items) != 1 || page.Items[0].ItemID != "keep" {
					t.Fatal(page, err)
				}
			}
			if err := d.PutConversationPage(ctx, p); err != nil {
				t.Fatal(err)
			}
			if !observeFirst {
				observe()
			}
			page, err := d.Reactions(ctx, m, s, "", nil)
			if err != nil || page.History == w.History || len(page.Items) != 2 {
				t.Fatal(page, err)
			}
			want := map[string]int64{"keep": 1, proto.SegmentItemID("second", "keep"): 2}
			for _, r := range page.Items {
				if want[r.ItemID] != r.Revision {
					t.Fatal(r)
				}
			}
			checkReactionRows(t, d, 2, 0, 2, 0)
			w.ItemID, w.OpID = proto.SegmentItemID("second", "keep"), "keep"
			if _, err = d.WriteReaction(ctx, m, s, w); !errors.Is(err, ErrReactionConflict) {
				t.Fatal(err)
			}
			notices, err := d.ReactionInvalidations(ctx)
			if err != nil || len(notices) != 1 || notices[0].History != page.History || notices[0].Revision != page.Revision || page.Revision <= 4 {
				t.Fatal(notices, err)
			}
		})
	}
}

func TestReactionRotationBeforeFirstActivePage(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	op := prepareLogicalSwitch(t, d)
	const m, s = "root-machine", "root-chat"
	p := ConversationPage{MachineID: m, SessionID: s, History: "source-one", ThroughSeq: 1, Tail: true, Items: []proto.Item{historyItem("one", 1, "first")}}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	w := ReactionWrite{ReactionChange: ReactionChange{History: p.History, ItemID: "one", OpID: "first", Key: "ok", Expected: new(int64)}}
	if _, err := d.WriteReaction(ctx, m, s, w); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateConversationSegment(ctx, m, s, op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	if err := d.ObserveConversationSource(ctx, "target-machine", "target-chat", "next"); err != nil {
		t.Fatal(err)
	}
	if page, err := d.Reactions(ctx, m, s, "", nil); err != nil || page.History == w.History || len(page.Items) != 1 || page.Items[0].ItemID != "one" {
		t.Fatal(page, err)
	}
}
