package proto

import "testing"

func TestTurnOriginMapItems(t *testing.T) {
	open := Item{ID: "u1#0", Seq: 1, Role: "user", Kind: KindText, Text: "ship it"}
	queued := Item{ID: "q1#0", Seq: 2, Role: "user", Kind: KindText, Text: "and ci", Queued: true}
	orig := &TurnOrigin{
		Complete:   true,
		Opening:    &open,
		UserItems:  []Item{open, queued},
		BriefItems: []Item{open},
	}

	tag := func(items []Item) []Item {
		out := make([]Item, len(items))
		copy(out, items)
		for i := range out {
			out[i].ClientMsgID = "tagged-" + out[i].ID
		}
		return out
	}

	mapped := orig.MapItems(tag)
	if mapped == nil || mapped.Opening == nil || mapped.Opening.ClientMsgID != "tagged-u1#0" {
		t.Fatalf("mapped.Opening = %+v", mapped)
	}
	if len(mapped.UserItems) != 2 || mapped.UserItems[0].ClientMsgID != "tagged-u1#0" || mapped.UserItems[1].ClientMsgID != "tagged-q1#0" {
		t.Fatalf("mapped.UserItems = %+v", mapped.UserItems)
	}
	if len(mapped.BriefItems) != 1 || mapped.BriefItems[0].ClientMsgID != "tagged-u1#0" {
		t.Fatalf("mapped.BriefItems = %+v", mapped.BriefItems)
	}
	// Original must remain unmutated.
	if orig.Opening.ClientMsgID != "" || orig.UserItems[0].ClientMsgID != "" {
		t.Fatalf("MapItems mutated receiver: %+v", orig)
	}

	// Nil or incomplete origins pass through unchanged without invoking fn.
	called := false
	failFn := func(items []Item) []Item { called = true; return items }
	if (*TurnOrigin)(nil).MapItems(failFn) != nil || called {
		t.Fatalf("nil MapItems called=%v", called)
	}
	incomplete := &TurnOrigin{Complete: false, Opening: &open}
	if got := incomplete.MapItems(failFn); got != incomplete || called {
		t.Fatalf("incomplete MapItems = %+v called=%v", got, called)
	}
}
