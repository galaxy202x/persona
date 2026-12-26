package hubapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A node that folds forward pages itself leaves a run cut by the page cap in pieces: a call on one page, its result
// and the rest on the next, or two folds side by side. Read back they are the folds an older node's raw pages give.
func TestHTTPItemsPagedJoinsNodeFoldsAcrossPages(t *testing.T) {
	const calls, cut = 300, 249 // the cut call is item 500, its result item 501
	base := time.Date(2026, 8, 15, 9, 0, 0, 0, time.UTC)
	ts := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }
	row := func(seq int, role, kind string) hubItem {
		return hubItem{ID: fmt.Sprintf("i%d", seq), Seq: seq, TS: ts(seq), Role: role, Kind: kind}
	}
	text := func(seq int, role, words string) hubItem {
		it := row(seq, role, "text")
		it.Text = words
		return it
	}
	fold := func(seq, through, items, tools, errs int, names ...string) hubItem {
		it := row(seq, "assistant", "fold")
		it.ID = "fold:" + it.ID
		it.Fold = &hubFold{Items: items, Tools: tools, Through: through, Errors: &errs, ToolNames: names}
		return it
	}

	raw := []hubItem{text(1, "user", "Prune the orchard rows")}
	for i := range calls {
		use, result := row(2*i+2, "assistant", "tool_use"), row(2*i+3, "user", "tool_result")
		use.ToolUse, result.ToolUse = fmt.Sprintf("c%d", i), fmt.Sprintf("c%d", i)
		use.ToolName, use.Input = "Bash", json.RawMessage(`{"command":"prune"}`)
		if i == cut {
			use.ToolName, use.Input = "Edit", json.RawMessage(`{"file_path":"/orchard/rows.go"}`)
		}
		result.IsError = i%3 == 0
		raw = append(raw, use, result)
	}
	raw = append(raw, text(602, "assistant", "Rows pruned, checking the ladder."))
	for seq := 603; seq <= 608; seq++ {
		raw = append(raw, row(seq, "assistant", "thinking"))
	}
	raw = append(raw, text(609, "assistant", "Ladder stored."))

	want := []Item{
		{ID: "i1", Seq: 1, At: ts(1), Kind: KindUser, Text: "Prune the orchard rows"},
		{ID: "fold:i2", Seq: 2, At: ts(2), Kind: KindFold, Fold: &Fold{
			From: 2, To: 601, Calls: 300, Errors: 100, Known: true,
			Files: []string{"/orchard/rows.go"},
			Tools: []string{"Bash", "Edit"},
		}},
		{ID: "i602", Seq: 602, At: ts(602), Kind: KindAgent, Text: "Rows pruned, checking the ladder."},
		{ID: "fold:i603", Seq: 603, At: ts(603), Kind: KindFold, Fold: &Fold{From: 603, To: 608, Known: true}},
		{ID: "i609", Seq: 609, At: ts(609), Kind: KindAgent, Text: "Ladder stored."},
	}
	for _, tc := range []struct {
		name  string
		pages map[string][]hubItem // by the after_seq that must ask for them
		asked string
	}{
		{"a node that folds", map[string][]hubItem{
			"0":   {raw[0], fold(2, 499, 498, 249, 83, "Bash"), raw[499]},
			"500": {raw[500], fold(502, 601, 100, 50, 16, "Bash"), raw[601], fold(603, 605, 3, 0, 0)},
			"605": {fold(606, 608, 3, 0, 0), raw[608]},
		}, "0 500 605"},
		{"an older node", map[string][]hubItem{"0": raw[:500], "500": raw[500:]}, "0 500"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &itemQueryRecorder{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				after := q.Get("after_seq")
				page, ok := tc.pages[after]
				if !ok || q.Get("fold_work") != "1" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				rec.add(after)
				_ = json.NewEncoder(w).Encode(map[string]any{"items": toWireHubItems(page), "more_after": len(rec.snapshot()) < len(tc.pages)})
			}))
			defer srv.Close()
			h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
			got, err := h.ItemsPaged(context.Background(), "m1", "s-cut", ItemsQuery{Fold: true})
			if err != nil || got.Truncated {
				t.Fatalf("ItemsPaged: truncated=%v err=%v", got.Truncated, err)
			}
			if asked := strings.Join(rec.snapshot(), " "); asked != tc.asked {
				t.Fatalf("asked after %s, want %s", asked, tc.asked)
			}
			assertItemsExact(t, tc.name, got.Items, want)
		})
	}
}

// A fold of a hub that gives no error count stays apart from counted work next to it, and joining folds leaves the
// ones passed in as they were.
func TestFoldWorkJoinsOnlyFoldsKnownAlike(t *testing.T) {
	at := time.Date(2026, 8, 15, 9, 0, 0, 0, time.UTC)
	item := func(seq int, f *Fold) Item {
		return Item{ID: fmt.Sprintf("fold:i%d", seq), Seq: seq, At: at, Kind: KindFold, Fold: f}
	}
	unknown := &Fold{From: 1, To: 3, Calls: 2, Files: []string{"/orchard/a.go"}}
	first := &Fold{From: 4, To: 6, Calls: 2, Errors: 1, Known: true, Files: []string{"/orchard/a.go"}, Tools: []string{"Edit"}}
	second := &Fold{From: 7, To: 9, Calls: 1, Errors: 1, Known: true, Files: []string{"/orchard/a.go", "/orchard/b.go"}, Tools: []string{"Edit", "Write"}}
	got := FoldWork([]Item{item(1, unknown), item(4, first), item(7, second)}, true)
	assertItemsExact(t, "joined", got, []Item{
		item(1, &Fold{From: 1, To: 3, Calls: 2, Files: []string{"/orchard/a.go"}}),
		item(4, &Fold{From: 4, To: 9, Calls: 3, Errors: 2, Known: true,
			Files: []string{"/orchard/a.go", "/orchard/b.go"}, Tools: []string{"Edit", "Write"}}),
	})
	if first.To != 6 || first.Calls != 2 || first.Errors != 1 || len(first.Files) != 1 || len(first.Tools) != 1 {
		t.Fatalf("the fold passed in changed: %+v", first)
	}
}
