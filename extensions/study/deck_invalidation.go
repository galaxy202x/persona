package main

import "slices"

// retireDeckPreviews runs under the Study lock after a successful save.
// A content revision alone cannot tell that someone changed a card and
// then restored it. Drop affected tickets on the first committed edit.
//
// The pending topics, at most eight, are the only additional index.
// Most commits have no previews and need no comparison at all.
func (a *app) retireDeckPreviews(next state) {
	if len(a.deckPreviews) == 0 {
		return
	}
	watched := make(map[string]bool, len(a.deckPreviews))
	for _, p := range a.deckPreviews {
		watched[p.query.topic] = false
	}
	mark := func(topic string) {
		if _, ok := watched[topic]; ok {
			watched[topic] = true
		}
	}
	changed := func(id string) {
		old, newer := a.st.Cards[id], next.Cards[id]
		if old == nil && newer == nil {
			return
		}
		mark("") // An unfiltered preview depends on the entire deck.
		if old != nil {
			mark(topicOf(old))
		}
		if newer != nil {
			mark(topicOf(newer))
		}
	}
	// Cards are cloned before each write. Compare values, not pointer
	// identities. A move can affect both the old and new topic groups.
	for id, old := range a.st.Cards {
		if current := next.Cards[id]; current == nil || old == nil || *old != *current {
			changed(id)
		}
	}
	for id := range next.Cards {
		if a.st.Cards[id] == nil {
			changed(id)
		}
	}
	changedReviewIDs(a.st.Reviews, next.Reviews, changed)
	a.deckPreviews = slices.DeleteFunc(a.deckPreviews, func(p deckPreview) bool { return watched[p.query.topic] })
}

// A new grade can also remove the oldest grade for another card. The
// common bounded-log rollover is one removal and one append. Preserve
// previews for topics in the unchanged middle. For other history edits
// visit the differing region, including both sides of a replacement.
func changedReviewIDs(old, next []Review, changed func(string)) {
	if slices.Equal(old, next) {
		return
	}
	if len(old) > 0 && len(next) == len(old) && slices.Equal(old[1:], next[:len(next)-1]) {
		changed(old[0].Card)
		changed(next[len(next)-1].Card)
		return
	}
	for len(old) > 0 && len(next) > 0 && old[0] == next[0] {
		old, next = old[1:], next[1:]
	}
	for len(old) > 0 && len(next) > 0 && old[len(old)-1] == next[len(next)-1] {
		old, next = old[:len(old)-1], next[:len(next)-1]
	}
	for _, rows := range [][]Review{old, next} {
		for _, row := range rows {
			changed(row.Card)
		}
	}
}
