package feed

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

// A clipped or clear-floor read restores send and filing facts from the inbox without writing them back. Repeating
// the read from the unchanged stored rows (the next request or a restart) yields the same response.
func TestMessageCardProjectionIsRepeatableAndNeverMutatesStoredRows(t *testing.T) {
	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	stored := []assistantwire.FeedItem{
		card("sent-card", feedMessage, "item-sent", at, map[string]string{"draft": "on its way"}),
		card("filed-card", feedMessage, "item-filed", at, map[string]string{"draft": "later"}),
	}
	rawBefore := [][]byte{append([]byte(nil), stored[0].Body...), append([]byte(nil), stored[1].Body...)}
	sentAt, filedAt := at.Add(time.Minute), at.Add(2*time.Minute)
	var lookups []bool
	done := func(_ context.Context, ids []string, sentOnly bool) map[string]time.Time {
		lookups = append(lookups, sentOnly)
		if sentOnly {
			if !reflect.DeepEqual(ids, []string{"item-sent", "item-filed"}) {
				t.Fatalf("sent lookup ids = %v", ids)
			}
			return map[string]time.Time{"item-sent": sentAt}
		}
		if !reflect.DeepEqual(ids, []string{"item-filed"}) {
			t.Fatalf("filed lookup ids = %v", ids)
		}
		return map[string]time.Time{"item-filed": filedAt}
	}

	read := func() []assistantwire.FeedItem {
		page := []assistantwire.FeedItem{
			{ID: stored[0].ID, Kind: feedMessage, Ref: stored[0].Ref, At: at, Body: append([]byte(nil), stored[0].Body...)},
			{ID: stored[1].ID, Kind: feedMessage, Ref: stored[1].Ref, At: at, Body: append([]byte(nil), stored[1].Body...)},
		}
		return PresentMessageCards(t.Context(), page, done)
	}
	first, second := read(), read()
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("two reads of unchanged rows differ:\n%+v\n%+v", first, second)
	}
	for i, want := range []struct{ sent, filed *time.Time }{{&sentAt, nil}, {nil, &filedAt}} {
		var body struct {
			SentAt  *time.Time `json:"sent_at"`
			FiledAt *time.Time `json:"filed_at"`
			Draft   string     `json:"draft"`
		}
		if err := json.Unmarshal(first[i].Body, &body); err != nil {
			t.Fatal(err)
		}
		if !equalTime(body.SentAt, want.sent) || !equalTime(body.FiledAt, want.filed) || body.Draft == "" {
			t.Fatalf("card %d projection = %+v, want sent %v filed %v and its draft kept", i, body, want.sent, want.filed)
		}
	}
	for i := range stored {
		if !bytes.Equal(stored[i].Body, rawBefore[i]) {
			t.Fatalf("stored row %d was mutated: %s -> %s", i, rawBefore[i], stored[i].Body)
		}
	}
	if !reflect.DeepEqual(lookups, []bool{true, false, true, false}) {
		t.Fatalf("read-only lookups = %v, want sent then filed for each read", lookups)
	}
}

func equalTime(got, want *time.Time) bool {
	return got == nil && want == nil || got != nil && want != nil && got.Equal(*want)
}

type fakeUnsentStore struct {
	rows    []db.FeedRow
	onQuery func(refs []string)
}

func (s *fakeUnsentStore) UnsentFeedByRefs(_ context.Context, kind string, refs []string) ([]db.FeedRow, error) {
	if s.onQuery != nil {
		s.onQuery(slices.Clone(refs))
	}
	var out []db.FeedRow
	for _, r := range s.rows {
		if r.Kind == kind && slices.Contains(refs, r.Ref) {
			out = append(out, r)
		}
	}
	return out, nil
}

func TestResolveCardDoneAtMergedAndEvicted(t *testing.T) {
	tDone := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	tEvicted := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	type rec struct {
		doneAt, sentAt *time.Time
		mergedInto     string
	}
	live := map[string]rec{
		"open-sv":           {},
		"member-open-sv":    {mergedInto: "open-sv"},
		"filed-sv":          {doneAt: &tDone, sentAt: &tDone},
		"member-filed-sv":   {mergedInto: "filed-sv"},
		"member-evicted-sv": {mergedInto: "evicted-sv"},
		"cycle-a":           {mergedInto: "cycle-b"},
		"cycle-b":           {mergedInto: "cycle-a"},
	}
	stored := map[string][]byte{
		"evicted-sv": []byte(`{"id":"evicted-sv","done_at":"2026-12-25T09:00:00Z"}`),
	}
	lookup := func(id string) (*time.Time, *time.Time, string, bool) {
		r, ok := live[id]
		return r.doneAt, r.sentAt, r.mergedInto, ok
	}
	fetch := func(missing []string) ([][]byte, error) {
		var out [][]byte
		for _, id := range missing {
			if raw, ok := stored[id]; ok {
				out = append(out, raw)
			}
		}
		return out, nil
	}
	decode := func(raw []byte) (string, *time.Time, *time.Time, bool) {
		var p struct {
			ID     string     `json:"id"`
			DoneAt *time.Time `json:"done_at"`
		}
		if json.Unmarshal(raw, &p) != nil || p.ID == "" {
			return "", nil, nil, false
		}
		return p.ID, p.DoneAt, nil, true
	}

	filed, err := ResolveCardDoneAt([]string{"member-open-sv", "member-filed-sv", "member-evicted-sv", "cycle-a"}, false, lookup, fetch, decode)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := filed["member-open-sv"]; ok {
		t.Fatalf("member of open survivor must not be filed: %v", filed)
	}
	if _, ok := filed["cycle-a"]; ok {
		t.Fatalf("cycle must terminate unfiled: %v", filed)
	}
	if !filed["member-filed-sv"].Equal(tDone) || !filed["member-evicted-sv"].Equal(tEvicted) {
		t.Fatalf("resolved merged filing times = %v", filed)
	}

	// sentOnly never inherits survivor's sent_at onto merged members.
	sent, err := ResolveCardDoneAt([]string{"filed-sv", "member-filed-sv"}, true, lookup, fetch, decode)
	if err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || !sent["filed-sv"].Equal(tDone) {
		t.Fatalf("sentOnly = %v, want only filed-sv", sent)
	}
}

func TestBroadcastFiledMessageCardsProjectsWithoutMutatingStore(t *testing.T) {
	at := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	filedAt := at.Add(5 * time.Minute)
	origBody := json.RawMessage(`{"draft":"Reply text","todo_id":"t1"}`)
	st := &fakeUnsentStore{rows: []db.FeedRow{
		{ID: "c1", Conversation: "conv1", At: at, Kind: feedMessage, Ref: "item-1", Body: append([]byte(nil), origBody...), CausalSeq: 7, CausalEpoch: 2},
		{ID: "c2", Conversation: "conv2", At: at, Kind: feedMessage, Ref: "item-2", Body: json.RawMessage(`{"draft":"Already sent","sent_at":"2026-12-26T10:02:00Z"}`)},
	}}
	var got []assistantwire.FeedItem
	updates := FilingUpdate{transitions: map[string]filingTransition{
		"item-1": {filedAt: &filedAt},
		"item-2": {filedAt: &filedAt},
	}}
	err := BroadcastFiledMessageCards(t.Context(), st, updates, nil,
		func(_ context.Context, _ string, it assistantwire.FeedItem) { got = append(got, it) })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "c1" || got[0].CausalSeq != 7 || got[0].CausalEpoch != 2 || !CardClosed(got[0]) {
		t.Fatalf("broadcast items = %+v, want only c1 with causal anchor and filed_at", got)
	}
	if !bytes.Equal(st.rows[0].Body, origBody) {
		t.Fatalf("stored row mutated: %s", st.rows[0].Body)
	}
	// Conflict body includes optional item when non-empty and omits it when empty.
	withItem := StaleDraftConflictBody("stale", got[0])
	if withItem["code"] != "task_draft_stale" || withItem["item"] == nil {
		t.Fatalf("conflict with item = %+v", withItem)
	}
	withoutItem := StaleDraftConflictBody("stale", assistantwire.FeedItem{})
	if _, has := withoutItem["item"]; has {
		t.Fatalf("conflict without item should omit item: %+v", withoutItem)
	}
}

func TestFilingTrackerTransitionsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var tracker FilingTracker
		model := map[string]*time.Time{}
		ids := []string{"item-a", "item-b", "item-c"}
		base := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)

		steps := rapid.IntRange(1, 30).Draw(rt, "steps")
		for step := range steps {
			id := rapid.SampledFrom(ids).Draw(rt, "id")
			op := rapid.SampledFrom([]string{"file", "file_same", "file_sent", "reopen", "forget"}).Draw(rt, "op")
			switch op {
			case "file":
				ts := base.Add(time.Duration(step+1) * time.Second)
				want := model[id] == nil || !model[id].Equal(ts)
				got := tracker.Transition(id, &ts, false)
				model[id] = &ts
				if got != want {
					rt.Fatalf("step %d file(%s): got %v want %v", step, id, got, want)
				}
			case "file_same":
				var ts *time.Time
				if model[id] != nil {
					cp := *model[id]
					ts = &cp
				}
				if got := tracker.Transition(id, ts, false); got {
					rt.Fatalf("step %d file_same(%s): unexpected broadcast", step, id)
				}
			case "file_sent":
				ts := base.Add(time.Duration(step+1) * time.Second)
				if got := tracker.Transition(id, &ts, true); got {
					rt.Fatalf("step %d file_sent(%s): persona-sent must skip filed_at broadcast", step, id)
				}
				model[id] = &ts
			case "reopen":
				want := model[id] != nil
				got := tracker.Transition(id, nil, false)
				model[id] = nil
				if got != want {
					rt.Fatalf("step %d reopen(%s): got %v want %v", step, id, got, want)
				}
			case "forget":
				tracker.Forget(id)
				model[id] = nil
			}
		}
	})
}

func TestFilingTrackerConcurrentBroadcastOrder(t *testing.T) {
	at := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	filedAt := at.Add(time.Minute)

	t.Run("superseded_transition_skipped_before_query_and_before_send", func(t *testing.T) {
		var tracker FilingTracker
		infoOf := func(done *time.Time, sent bool) func(string) (*time.Time, string, bool, []string, bool) {
			return func(id string) (*time.Time, string, bool, []string, bool) {
				if id != "item-1" {
					return nil, "", false, nil, false
				}
				return done, "", sent, nil, true
			}
		}
		doneUpd := tracker.CommitBatch([]string{"item-1"}, nil, infoOf(&filedAt, false))
		reopenUpd := tracker.CommitBatch([]string{"item-1"}, nil, infoOf(nil, false))

		queries := 0
		st := &fakeUnsentStore{
			rows: []db.FeedRow{{
				ID: "c1", Conversation: "conv1", At: at, Kind: feedMessage, Ref: "item-1",
				Body: json.RawMessage(`{"draft":"Reply"}`),
			}},
			onQuery: func([]string) { queries++ },
		}
		var got []assistantwire.FeedItem
		emit := func(_ context.Context, _ string, it assistantwire.FeedItem) { got = append(got, it) }

		// Superseded done update must not even query storage or broadcast.
		if err := BroadcastFiledMessageCards(t.Context(), st, doneUpd, nil, emit); err != nil {
			t.Fatal(err)
		}
		if queries != 0 || len(got) != 0 {
			t.Fatalf("superseded done queried=%d broadcast=%+v, want 0", queries, got)
		}

		// Reopen update is current and broadcasts open state; a subsequent Persona-sent transition
		// bumps version and fences any earlier in-flight reopen broadcast.
		reopenQueryEntered := make(chan struct{})
		releaseReopenQuery := make(chan struct{})
		st.onQuery = func([]string) {
			close(reopenQueryEntered)
			<-releaseReopenQuery
		}
		errCh := make(chan error, 1)
		go func() {
			errCh <- BroadcastFiledMessageCards(t.Context(), st, reopenUpd, nil, emit)
		}()
		<-reopenQueryEntered
		sentAt := filedAt.Add(time.Minute)
		sentUpd := tracker.CommitBatch([]string{"item-1"}, nil, infoOf(&sentAt, true))
		if !sentUpd.Empty() {
			t.Fatalf("persona-sent transition should skip filed_at broadcast, got %+v", sentUpd)
		}
		close(releaseReopenQuery)
		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Fatalf("reopen superseded by persona send still broadcast: %+v", got)
		}
	})

	t.Run("interleaved_broadcasts_preserve_final_state_rapid", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			var tracker FilingTracker
			st := &fakeUnsentStore{rows: []db.FeedRow{{
				ID: "c1", Conversation: "conv1", At: at, Kind: feedMessage, Ref: "item-1",
				Body: json.RawMessage(`{"draft":"Reply"}`),
			}}}
			n := rapid.IntRange(2, 16).Draw(rt, "steps")
			updates := make([]FilingUpdate, 0, n)
			var finalFiled *time.Time
			for i := range n {
				wantFiled := rapid.Bool().Draw(rt, "filed")
				var cur *time.Time
				if wantFiled {
					ts := at.Add(time.Duration(i+1) * time.Second)
					cur = &ts
				}
				upd := tracker.CommitBatch([]string{"item-1"}, nil, func(id string) (*time.Time, string, bool, []string, bool) {
					if id != "item-1" {
						return nil, "", false, nil, false
					}
					return cur, "", false, nil, true
				})
				if !upd.Empty() {
					updates = append(updates, upd)
					finalFiled = cur
				}
			}
			if len(updates) == 0 {
				return
			}
			// Shuffle emission order to simulate arbitrary concurrent scheduling delays across commits.
			order := rapid.Permutation(slices.Collect(func(yield func(int) bool) {
				for i := range updates {
					if !yield(i) {
						return
					}
				}
			})).Draw(rt, "order")

			var mu sync.Mutex
			var got []assistantwire.FeedItem
			var wg sync.WaitGroup
			for _, idx := range order {
				upd := updates[idx]
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := BroadcastFiledMessageCards(t.Context(), st, upd, nil, func(_ context.Context, _ string, it assistantwire.FeedItem) {
						mu.Lock()
						got = append(got, it)
						mu.Unlock()
					}); err != nil {
						rt.Errorf("broadcast error: %v", err)
					}
				}()
			}
			wg.Wait()
			if len(got) == 0 {
				rt.Fatalf("expected at least the final update to broadcast")
			}
			var body struct {
				FiledAt *time.Time `json:"filed_at"`
			}
			if err := json.Unmarshal(got[len(got)-1].Body, &body); err != nil {
				rt.Fatal(err)
			}
			if !equalTime(body.FiledAt, finalFiled) {
				rt.Fatalf("final broadcast filed_at = %v, want %v", body.FiledAt, finalFiled)
			}
		})
	})
}

func TestFilingTrackerPartialFailureAndRestoreMembers(t *testing.T) {
	tDone := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)

	t.Run("observe_item_seeds_merged_members_for_reopen", func(t *testing.T) {
		var tracker FilingTracker
		type row struct {
			doneAt     *time.Time
			mergedInto string
			members    []string
		}
		live := map[string]*row{
			"sv": {doneAt: &tDone, members: []string{"m1"}},
			"m1": {mergedInto: "sv"},
			"m2": {}, // unmerged item not pointing to sv
		}
		info := func(id string) (*time.Time, string, bool, []string, bool) {
			r := live[id]
			if r == nil {
				return nil, "", false, nil, false
			}
			return r.doneAt, r.mergedInto, false, r.members, true
		}

		// Restoring sv observes both sv and its live merged member m1.
		tracker.ObserveItem("sv", info)

		// Reopening sv emits clear transitions for both sv and m1.
		live["sv"].doneAt = nil
		upd := tracker.CommitBatch([]string{"sv"}, nil, info)
		if len(upd.transitions) != 2 {
			t.Fatalf("transitions = %+v, want clear for sv and m1", upd.transitions)
		}
		if tr, ok := upd.transitions["sv"]; !ok || tr.filedAt != nil {
			t.Fatalf("sv transition = %+v, want nil filedAt", tr)
		}
		if tr, ok := upd.transitions["m1"]; !ok || tr.filedAt != nil {
			t.Fatalf("m1 transition = %+v, want nil filedAt", tr)
		}
	})

	t.Run("partial_failure_uses_restored_survivor_state", func(t *testing.T) {
		var tracker FilingTracker
		type row struct {
			doneAt     *time.Time
			mergedInto string
			members    []string
		}
		// Forward case: open survivor write fails (restored open), member write succeeds.
		restored := map[string]*row{
			"sv": {doneAt: nil, members: []string{"m1"}},
			"m1": {mergedInto: "sv"},
		}
		staged := map[string]*row{
			"sv": {doneAt: &tDone, members: []string{"m1"}},
			"m1": {mergedInto: "sv"},
		}
		failed := map[string]bool{"sv": true}
		info := func(id string) (*time.Time, string, bool, []string, bool) {
			r := staged[id]
			if r == nil || failed[id] {
				r = restored[id]
			}
			if r == nil {
				return nil, "", false, nil, false
			}
			return r.doneAt, r.mergedInto, false, r.members, true
		}
		upd := tracker.CommitBatch([]string{"sv", "m1"}, failed, info)
		if !upd.Empty() {
			t.Fatalf("failed survivor filing unexpectedly emitted %+v", upd.transitions)
		}

		// Reverse case: filed survivor reopen fails (restored filed), member write succeeds.
		restored["sv"].doneAt = &tDone
		tracker.ObserveItem("sv", func(id string) (*time.Time, string, bool, []string, bool) {
			r := restored[id]
			return r.doneAt, r.mergedInto, false, r.members, true
		})
		staged["sv"].doneAt = nil
		upd = tracker.CommitBatch([]string{"sv", "m1"}, failed, info)
		if !upd.Empty() {
			t.Fatalf("failed survivor reopen unexpectedly emitted %+v", upd.transitions)
		}
	})
}
