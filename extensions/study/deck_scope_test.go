package main

import (
	"slices"
	"testing"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

// Compare the commit-time invalidation boundary to freshly computed
// review revisions on small real collections. The observer never needs
// to build these reference reports on the production write path.
func TestTicketScopeTracksBothSidesOfEveryCardEdit(t *testing.T) {
	cases := []struct {
		name   string
		change func(s *state, id string)
	}{
		{"no change", func(s *state, id string) {}},
		{"move", func(s *state, id string) { s.Cards[id].Topic = "Other" }},
		{"use source fallback", func(s *state, id string) { s.Cards[id].Topic = "" }},
		{"different answer", func(s *state, id string) { s.Cards[id].Back += " revised" }},
		{"different question", func(s *state, id string) { s.Cards[id].Front += " revised" }},
		{"different source", func(s *state, id string) { s.Cards[id].Source.Ref = "new-source" }},
		{"schedule", func(s *state, id string) { s.Cards[id].FSRS.Due = t0.AddDate(0, 0, 2) }},
		{"pause", func(s *state, id string) { s.Cards[id].Suspended = true }},
		{"review", func(s *state, id string) { s.logReview(Review{Card: id, Rating: fsrs.Again, At: t0}) }},
		{"delete", func(s *state, id string) { delete(s.Cards, id) }},
		{"new card", func(s *state, id string) {
			s.addCard("Fresh", "Example", "Other", Source{Kind: srcManual, Ref: "added"}, t0)
		}},
		{"draft", func(s *state, id string) {
			s.addDrafts([]cardText{{Front: "Fresh", Back: "Example", Topic: "Main"}}, Source{Kind: srcManual, Ref: "added"}, t0)
		}},
		{"ungraded practice", func(s *state, id string) {
			s.Attempts = append(s.Attempts, Attempt{Card: id, Verdict: "wrong", At: t0})
		}},
		{"unrelated grade", func(s *state, id string) { s.logReview(Review{Card: "deleted-card", Rating: fsrs.Good, At: t0}) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := sheetLearner(t, "")
			for _, topic := range []string{"Main", "Other", "Private collection", "Untouched"} {
				topicPair(t, a, topic)
			}
			item := reviewCard(t, a, "Temporary", "Example", "Main")
			var previews []deckPreview
			for _, topic := range []string{"", "Main", "Other", "Private collection", "Untouched"} {
				args := map[string]any{"section": "copies"}
				if topic != "" {
					args["topic"] = topic
				}
				review := readDeck(t, a, args)
				if review.Preview == "" {
					t.Fatal("missing preview", topic)
				}
				previews = append(previews, a.deckPreviews[len(a.deckPreviews)-1])
			}
			if err := saveDeckTest(t, a, func(s *state) error { tc.change(s, item.ID); return nil }); err != nil {
				t.Fatal(err)
			}
			for _, prior := range previews {
				q := prior.query
				q.revision = ""
				fresh, err := reviewDeck(t.Context(), a.st, q)
				if err != nil {
					t.Fatal(err)
				}
				same := prior.query.revision == fresh.Revision
				found := slices.ContainsFunc(a.deckPreviews, func(ticket deckPreview) bool { return ticket.token == prior.token })
				if same != found {
					t.Errorf("scope %q: revision unchanged %v, preview retained %v", q.topic, same, found)
				}
			}
		})
	}
}

func TestImplicitTopicRenameAndReversalCannotResurrectTickets(t *testing.T) {
	a := sheetLearner(t, "")
	_, first := topicPair(t, a, "Private collection")
	_, other := topicPair(t, a, "New collection")
	moved := reviewCard(t, a, "Fallback", "Example", "")
	from := scopedSelection(t, a, "Private collection", first)
	to := scopedSelection(t, a, "New collection", other)
	for _, title := range []string{"New collection", "Private collection"} {
		if err := saveDeckTest(t, a, func(s *state) error {
			s.Cards[moved.ID].Source.Title = title
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	assertDeckRetired(t, a, "old-source", from)
	assertDeckRetired(t, a, "new-source", to)
}
