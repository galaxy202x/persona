package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

func editCardThroughPage(t *testing.T, a *app, id, action, topic string) {
	t.Helper()
	_, err := a.action(t.Context(), request(action, pageState{Mode: modeCard, Card: id}, map[string]string{"topic": topic, "id": id}))
	if err != nil {
		t.Fatal(action, err)
	}
}

func assertDeckRetired(t *testing.T, a *app, requestID string, selection json.RawMessage) {
	t.Helper()
	before := a.st.clone()
	if _, err := a.describeAction(deckChangeAction, selection); !errors.Is(err, errDeckStale) {
		t.Fatal("old selection reached approval", err)
	}
	if text, err := a.doAction(t.Context(), requestID, deckChangeAction, selection); !errors.Is(err, errDeckStale) || text != "" {
		t.Fatal("old selection reached execution", text, err)
	}
	if !reflect.DeepEqual(before, a.st) {
		t.Fatal("an expired selection changed the deck")
	}
}

func TestOriginalPageActionsCannotReviveASupersededDeckPreview(t *testing.T) {
	for _, which := range []string{"pause_copy", "pause_keeper", "move_copy", "move_keeper", "resume"} {
		t.Run(which, func(t *testing.T) {
			a := sheetLearner(t, "")
			keep, copy := deckPair(t, a)
			section := "copies"
			if which == "resume" {
				editCardThroughPage(t, a, copy.ID, "pause", "")
				section = "paused"
			}
			before := a.st.clone()
			preview := readDeck(t, a, map[string]any{"section": section})
			input := deckArgs(t, preview, copy.ID)
			if _, err := a.describeAction(deckChangeAction, input); err != nil {
				t.Fatal(err)
			}
			id := copy.ID
			if which == "pause_keeper" || which == "move_keeper" {
				id = keep.ID
			}
			switch which {
			case "pause_keeper", "pause_copy":
				editCardThroughPage(t, a, id, "pause", "")
				editCardThroughPage(t, a, id, "resume", "")
			case "move_keeper", "move_copy":
				editCardThroughPage(t, a, id, "set_topic", "Other")
				editCardThroughPage(t, a, id, "set_topic", "Topic")
			case "resume":
				editCardThroughPage(t, a, id, "resume", "")
				editCardThroughPage(t, a, id, "pause", "")
			}
			if !reflect.DeepEqual(a.st, before) {
				t.Fatal("fixture did not restore the same deck")
			}
			fresh := readDeck(t, a, map[string]any{"section": section})
			if preview.Revision != fresh.Revision || preview.Preview == fresh.Preview {
				t.Fatal("expected the same data with a fresh ticket")
			}
			assertDeckRetired(t, a, "superseded", input)
			if _, err := a.doAction(t.Context(), "fresh", deckChangeAction, deckArgs(t, fresh, copy.ID)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func topicPair(t *testing.T, a *app, topic string) (*Card, *Card) {
	t.Helper()
	key := topic + " question"
	first := reviewCard(t, a, key, "Answer", topic)
	first.FSRS.Reps = 4
	return first, reviewCard(t, a, key, "Answer", topic)
}

func scopedSelection(t *testing.T, a *app, topic string, card *Card) json.RawMessage {
	t.Helper()
	fields := map[string]any{"section": "copies"}
	if topic != "" {
		fields["topic"] = topic
	}
	report := readDeck(t, a, fields)
	if !slices.ContainsFunc(report.Rows, func(row deckRow) bool { return row.ID == card.ID }) {
		t.Fatal("missing selected copy", report)
	}
	return deckArgs(t, report, card.ID)
}

func TestTopicChangeRetiresWholeDeckAndBothEndsOnly(t *testing.T) {
	a := sheetLearner(t, "")
	_, one := topicPair(t, a, "First")
	_, two := topicPair(t, a, "Second")
	_, three := topicPair(t, a, "Third")
	global := scopedSelection(t, a, "", three)
	origin := scopedSelection(t, a, "First", one)
	destination := scopedSelection(t, a, "Second", two)
	separate := scopedSelection(t, a, "Third", three)
	editCardThroughPage(t, a, one.ID, "set_topic", "Second")
	if len(a.deckPreviews) != 1 || a.deckPreviews[0].query.topic != "Third" {
		t.Fatal("wrong scopes retained")
	}
	editCardThroughPage(t, a, one.ID, "set_topic", "First")
	for i, raw := range []json.RawMessage{global, origin, destination} {
		assertDeckRetired(t, a, fmt.Sprint(i), raw)
	}
	if _, err := a.describeAction(deckChangeAction, separate); err != nil {
		t.Fatal("unrelated review was discarded", err)
	}
	if _, err := a.doAction(t.Context(), "third", deckChangeAction, separate); err != nil || !a.st.Cards[three.ID].Suspended {
		t.Fatal(err)
	}
}

func saveDeckTest(t *testing.T, a *app, mutate func(*state) error) error {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.update(mutate)
}

func TestSuccessfulWritesAreTheInvalidationBoundary(t *testing.T) {
	a := sheetLearner(t, t.TempDir())
	_, copy := deckPair(t, a)
	choice := scopedSelection(t, a, "Topic", copy)
	same := func() {
		t.Helper()
		if _, err := a.describeAction(deckChangeAction, choice); err != nil {
			t.Fatal("retired a valid preview", err)
		}
	}
	before := a.st.clone()
	if err := saveDeckTest(t, a, func(s *state) error {
		s.Cards[copy.ID].Suspended = true
		return context.Canceled
	}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	same()
	original := a.path
	file := filepath.Join(t.TempDir(), "occupied")
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	a.path = filepath.Join(file, "study.json")
	if _, err := a.action(t.Context(), request("pause", pageState{Mode: modeCard, Card: copy.ID}, nil)); err == nil {
		t.Fatal("expected save error")
	}
	if !reflect.DeepEqual(a.st, before) {
		t.Fatal("failed commit changed the cards")
	}
	a.path = original
	same()
	editCardThroughPage(t, a, copy.ID, "set_topic", "  Topic  ")
	same()
	if err := saveDeckTest(t, a, func(s *state) error {
		s.LastRemind = "2028-02-29"
		s.Attempts = append(s.Attempts, Attempt{Card: copy.ID, Verdict: "wrong", At: t0})
		s.addDrafts([]cardText{{Front: "Unconfirmed", Back: "Example", Topic: "Topic"}}, Source{Kind: srcManual, Ref: "draft"}, t0)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	same()
	draft := a.st.Drafts[0].ID
	if _, err := a.action(t.Context(), request("keep", pageState{Mode: modeDrafts}, map[string]string{"id": draft})); err != nil {
		t.Fatal(err)
	}
	editCardThroughPage(t, a, draft, "delete", "")
	if !reflect.DeepEqual(before.Cards, a.st.Cards) {
		t.Fatal("the temporary card was not removed")
	}
	assertDeckRetired(t, a, "kept-and-removed", choice)
}

func TestDeletedAndRecreatedEquivalentCardCannotReuseApproval(t *testing.T) {
	a := sheetLearner(t, "")
	keep, copy := topicPair(t, a, "Languages")
	approval := scopedSelection(t, a, "Languages", copy)
	original := *copy
	editCardThroughPage(t, a, copy.ID, "delete", "")
	if n, err := a.addDirect([]cardText{{Front: original.Front, Back: original.Back, Topic: original.Topic}}, original.Source); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if restored := a.st.Cards[original.ID]; restored == nil || !reflect.DeepEqual(*restored, original) || a.st.Cards[keep.ID].Suspended {
		t.Fatal("fixture did not restore the original card", restored)
	}
	assertDeckRetired(t, a, "recreated", approval)
}

func TestGradeEvictionAffectsOnlyTheOldAndNewCards(t *testing.T) {
	a := sheetLearner(t, "")
	_, first := topicPair(t, a, "Early")
	_, second := topicPair(t, a, "Middle")
	_, third := topicPair(t, a, "Latest")
	a.st.Reviews = []Review{
		{Card: first.ID, Rating: fsrs.Again, At: t0.Add(-time.Hour)},
		{Card: second.ID, Rating: fsrs.Hard, At: t0.Add(-time.Minute)},
	}
	one := scopedSelection(t, a, "Early", first)
	two := scopedSelection(t, a, "Middle", second)
	three := scopedSelection(t, a, "Latest", third)
	old := slices.Clone(a.st.Reviews)
	// Simulate the log's oldest-entry eviction on a two-record fixture.
	if err := saveDeckTest(t, a, func(s *state) error {
		s.Reviews = []Review{s.Reviews[1], {Card: third.ID, Rating: fsrs.Again, At: t0}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(a.deckPreviews) != 1 || a.deckPreviews[0].query.topic != "Middle" {
		t.Fatal(a.deckPreviews)
	}
	if _, err := a.describeAction(deckChangeAction, two); err != nil {
		t.Fatal(err)
	}
	if err := saveDeckTest(t, a, func(s *state) error { s.Reviews = old; return nil }); err != nil {
		t.Fatal(err)
	}
	assertDeckRetired(t, a, "early", one)
	assertDeckRetired(t, a, "latest", three)
}

func TestGradeRetiresAPreviewWithoutLosingACompletedReceipt(t *testing.T) {
	a := sheetLearner(t, "")
	_, copy := topicPair(t, a, "Review")
	first := scopedSelection(t, a, "Review", copy)
	text, err := a.doAction(t.Context(), "pause-copy", deckChangeAction, first)
	if err != nil {
		t.Fatal(err)
	}
	editCardThroughPage(t, a, copy.ID, "resume", "")
	second := scopedSelection(t, a, "Review", copy)
	if _, err := a.doAction(t.Context(), "grade", "study_grade", sheetJSON(t, map[string]string{"id": copy.ID, "rating": "good"})); err != nil {
		t.Fatal(err)
	}
	if len(a.deckPreviews) != 0 {
		t.Fatal("grading did not retire a ticket")
	}
	assertDeckRetired(t, a, "old-grade", second)
	before := a.st.clone()
	if replay, err := a.doAction(t.Context(), "pause-copy", deckChangeAction, first); err != nil || replay != text ||
		!reflect.DeepEqual(before, a.st) || a.st.Cards[copy.ID].Suspended {
		t.Fatal(replay, err)
	}
}
