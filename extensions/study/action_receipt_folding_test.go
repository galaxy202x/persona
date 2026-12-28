package main

import (
	"encoding/json"
	"strings"
	"testing"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

// Action receipts must treat key spellings that encoding/json accepts as the same arguments.
func TestActionReceiptsFoldJSONKeysLikeEncodingJSON(t *testing.T) {
	a := sheetLearner(t, "")
	card := reviewCard(t, a, "Private question", "Private answer", "Private topic")
	card.FSRS = fsrs.NewCard(t0)
	id := card.ID

	first, err := a.doAction(t.Context(), "grade-fold", "study_grade", json.RawMessage(`{"id":"`+id+`","rating":"good"}`))
	if err != nil || len(a.st.Reviews) != 1 {
		t.Fatal(first, err, len(a.st.Reviews))
	}
	second, err := a.doAction(t.Context(), "grade-fold", "study_grade", json.RawMessage(`{"ID":"`+id+`","Rating":"good"}`))
	if err != nil || second != first || len(a.st.Reviews) != 1 || len(a.done) != 1 {
		t.Fatalf("case-variant retry ran twice: %q %q err=%v reviews=%d done=%d", first, second, err, len(a.st.Reviews), len(a.done))
	}

	// Unicode simple case folding: long s folds to s in encoding/json keys.
	firstDraft, err := a.doAction(t.Context(), "cards-fold", "study_make_cards",
		json.RawMessage(`{"title":"Fold","cards":[{"front":"Fold question","back":"Fold answer"}]}`))
	if err != nil || len(a.st.Drafts) != 1 {
		t.Fatal(firstDraft, err, len(a.st.Drafts))
	}
	secondDraft, err := a.doAction(t.Context(), "cards-fold", "study_make_cards",
		json.RawMessage(`{"title":"Fold","card\u017f":[{"front":"Fold question","back":"Fold answer"}]}`))
	if err != nil || secondDraft != firstDraft || len(a.st.Drafts) != 1 || len(a.done) != 2 {
		t.Fatalf("folded-key retry ran twice: %q %q err=%v drafts=%d done=%d", firstDraft, secondDraft, err, len(a.st.Drafts), len(a.done))
	}
}

func TestActionReceiptsDoNotReplayDuplicateFoldedKeys(t *testing.T) {
	a := sheetLearner(t, "")
	for _, id := range []string{"card-1", "card-2"} {
		a.st.Cards[id] = &Card{ID: id, Front: "Question " + id, Back: "Answer " + id, Topic: "Topic",
			Source: Source{Kind: srcManual}, Created: t0, FSRS: fsrs.NewCard(t0)}
	}
	first, err := a.doAction(t.Context(), "dup-grade", "study_grade", json.RawMessage(`{"id":"card-1","rating":"good"}`))
	if err != nil || len(a.st.Reviews) != 1 || len(a.done) != 1 {
		t.Fatal(first, err, len(a.st.Reviews), len(a.done))
	}
	dup := json.RawMessage(`{"id":"card-2","ID":"card-1","rating":"good"}`)
	var decoded gradeArgs
	if err := json.Unmarshal(dup, &decoded); err != nil || decoded.ID == "" {
		t.Fatal("test arguments did not decode", err, decoded)
	}
	second, err := a.doAction(t.Context(), "dup-grade", "study_grade", dup)
	if err != nil || second == "" {
		t.Fatal("duplicate-key request failed", second, err)
	}
	if len(a.st.Reviews) != 2 || len(a.done) != 2 {
		t.Fatalf("duplicate folded keys replayed another receipt: text=%q reviews=%d done=%d", second, len(a.st.Reviews), len(a.done))
	}
	if card := a.st.Cards[decoded.ID]; card == nil || card.FSRS.Reps == 0 {
		t.Fatalf("decoded target %q was not graded", decoded.ID)
	}
}

func TestCanonicalJSONFoldsKeys(t *testing.T) {
	if got, want := canonicalJSON(json.RawMessage(`{"ID":1,"Name":"x"}`)), canonicalJSON(json.RawMessage(`{"id":1,"name":"x"}`)); got != want {
		t.Fatalf("case variants differ: %q vs %q", got, want)
	}
	if got, want := canonicalJSON(json.RawMessage(`{"card\u017f":[1]}`)), canonicalJSON(json.RawMessage(`{"cards":[1]}`)); got != want {
		t.Fatalf("folded variants differ: %q vs %q", got, want)
	}
	dup := `{"a":1,"A":2}`
	if got, single := canonicalJSON(json.RawMessage(dup)), canonicalJSON(json.RawMessage(`{"A":2}`)); got != dup || got == single {
		t.Fatalf("duplicate folded keys collided with a single-key payload: %q vs %q", got, single)
	}
	big := canonicalJSON(json.RawMessage(`{"n":9007199254740993}`))
	small := canonicalJSON(json.RawMessage(`{"n":9007199254740992}`))
	if big == small {
		t.Fatalf("large integers collapsed: %q", big)
	}
	deep := strings.Repeat(`{"a":`, 70) + "1" + strings.Repeat("}", 70)
	if got := canonicalJSON(json.RawMessage(deep)); got != deep {
		t.Fatalf("deep JSON was rewritten instead of kept: %q", got)
	}
}
