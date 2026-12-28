package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

func TestHistoryIncludesPriorOnlyTopicsAndUnattributedGrades(t *testing.T) {
	a := historyLearner(t, "2028-04-05T11:00:00Z", "UTC")
	at := historyTime(t, "2028-04-04T11:00:00Z")
	card := reviewCard(t, a, "Private question", "Private answer", "Language")
	other := reviewCard(t, a, "Another", "Private answer", "")
	a.st.Reviews = []Review{
		{Card: card.ID, At: at, Rating: fsrs.Good},
		{Card: other.ID, At: at.AddDate(0, 0, -1), Rating: fsrs.Easy},
		{Card: "unlinked", At: at, Rating: fsrs.Again},
	}
	a.st.Attempts = []Attempt{
		{Card: card.ID, Topic: "Former topic", At: at, Verdict: verdictWrong},
		{Topic: "Practice", At: at, Verdict: verdictCorrect},
		{Card: "missing", Topic: "Practice", At: at, Verdict: verdictPartial},
	}
	out, text := readHistory(t, a, map[string]any{"section": "topics", "days": 1})
	if out.Matches != 4 || out.Current.Grades != 2 || out.Current.Practice.Total != 3 ||
		out.Rows[0].Topic != "Language" || out.Rows[0].Current.Practice.Total != 1 || out.Rows[0].Current.Cards != 1 ||
		out.Rows[1].Topic != "Practice" || out.Rows[1].Current.PartialAnswers != 1 ||
		!out.Rows[2].Unattributed || out.Rows[2].Current.Again != 1 ||
		out.Rows[3].Topic != "Private collection" || out.Rows[3].Previous.Easy != 1 ||
		strings.Contains(text, "Former topic") || strings.Contains(text, card.ID) || strings.Contains(text, "Private answer") {
		t.Fatal(text)
	}
	filtered, text := readHistory(t, a, map[string]any{"topic": "Language", "days": 1, "section": "days"})
	if filtered.Previous.Grades != 0 || filtered.Current.Grades != 1 || filtered.Current.Practice.Total != 1 ||
		!filtered.Filtered || strings.Contains(text, "Language") || strings.Contains(text, "Private collection") {
		t.Fatal(text)
	}
	empty, text := readHistory(t, a, map[string]any{"topic": "language", "days": 1, "section": "topics"})
	if empty.Matches != 0 || empty.Current.Grades != 0 || empty.Current.Practice.Total != 0 || empty.Next != 0 || empty.Rows == nil {
		t.Fatal(text)
	}
}

func TestHistoryPinsOffPageTopicsEvenWhenHeadlineCountsStayEqual(t *testing.T) {
	a := historyLearner(t, "2028-04-15T12:00:00Z", "UTC")
	start := historyTime(t, "2028-04-14T10:00:00Z")
	var last *Card
	for i := 0; i < historyPage+2; i++ {
		label := fmt.Sprintf("Topic %02d", i)
		last = reviewCard(t, a, "Question "+label, "Private answer", label)
		a.st.Reviews = append(a.st.Reviews, Review{Card: last.ID, At: start, Rating: fsrs.Good})
	}
	args := map[string]any{"section": "topics"}
	first, text := readHistory(t, a, args)
	if first.Next != historyPage || len(first.Rows) != historyPage || first.Matches != historyPage+2 ||
		first.Rows[0].Topic != "Topic 00" || len(first.Revision) != 64 {
		t.Fatal(text)
	}
	args["offset"], args["revision"] = first.Next, first.Revision
	more, text := readHistory(t, a, args)
	if more.Revision != first.Revision || more.Next != 0 || len(more.Rows) != 2 || more.Rows[0].Topic != "Topic 10" ||
		!reflect.DeepEqual(more.Current, first.Current) {
		t.Fatal(text)
	}
	for _, change := range []map[string]any{
		{"section": "topics", "revision": first.Revision, "offset": first.Matches},
		{"section": "days", "revision": first.Revision, "offset": first.Next},
		{"section": "topics", "days": 15, "revision": first.Revision, "offset": first.Next},
		{"section": "topics", "language": "ja", "revision": first.Revision, "offset": first.Next},
	} {
		if text, err := a.callTool(t.Context(), historyTool, sheetJSON(t, change)); !errors.Is(err, errHistoryPage) || text != "" {
			t.Fatal(change, err, text)
		}
	}
	last.Topic = "Topic Z"
	if text, err := a.callTool(t.Context(), historyTool, sheetJSON(t, args)); !errors.Is(err, errHistoryPage) || text != "" {
		t.Fatal(err, text)
	}
	changed, _ := readHistory(t, a, map[string]any{"section": "topics"})
	if changed.Revision == first.Revision || !reflect.DeepEqual(changed.Current, first.Current) ||
		!reflect.DeepEqual(first.Rows, changed.Rows) {
		t.Fatal("off-page rename was not isolated")
	}
}

func TestHistoryDayPagesPreserveActivityBeyondSixtyFourDates(t *testing.T) {
	a := historyLearner(t, "2028-07-01T00:00:00Z", "UTC")
	for i := range 90 {
		at := a.now().AddDate(0, 0, -i-1)
		a.st.Reviews = append(a.st.Reviews, Review{Card: "same", At: at, Rating: fsrs.Good})
		a.st.Attempts = append(a.st.Attempts, Attempt{At: at.Add(10 * time.Minute), Verdict: verdictCorrect})
	}
	args := map[string]any{"section": "days", "days": 90}
	out, text := readHistory(t, a, args)
	if out.Current.ActiveDays != 90 || out.Current.Cards != 1 || out.Current.Grades != 90 || out.Current.First.Total != 90 ||
		out.Current.Practice.Total != 90 || out.Matches != 90 || out.Rows[0].Date != "2028-04-02" {
		t.Fatal(text)
	}
	last, text := readHistory(t, a, map[string]any{"section": "days", "days": 90, "offset": 89, "revision": out.Revision})
	if last.Next != 0 || len(last.Rows) != 1 || last.Rows[0].Date != "2028-06-30" || last.Rows[0].Current.ActiveDays != 1 {
		t.Fatal(text)
	}
}

func TestHistoryToolAtHostLeavesTheSavedDeckUnchanged(t *testing.T) {
	dir := t.TempDir()
	a := sheetLearner(t, dir)
	card := reviewCard(t, a, "Private front", "Private answer", "Private topic")
	at := historyTime(t, "2018-10-11T09:00:00Z")
	a.st.Reviews = []Review{{Card: card.ID, At: at, Rating: fsrs.Easy, WasNew: true}}
	if err := saveState(a.path, a.st); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(a.path)
	if err != nil {
		t.Fatal(err)
	}
	h := newSheetHost(t, dir)
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		labels := historyMessages[lang]
		if labels.Basis == "" || labels.Today == "" || labels.Limited == "" || labels.Topics == "" {
			t.Fatal(lang)
		}
		args := map[string]any{"through": "2018-10-11", "language": lang}
		var result wire.ConnectorCallResult
		if err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: connectorID, Name: historyTool, Args: sheetJSON(t, args)}, &result); err != nil {
			t.Fatal(err)
		}
		var out historyReport
		if err := json.Unmarshal([]byte(result.Text), &out); err != nil || out.Current.Easy != 1 || out.Current.New != 1 ||
			!slices.Contains(out.Notes, labels.Basis) || strings.Contains(result.Text, "Private") || strings.Contains(result.Text, card.ID) {
			t.Fatal(err, result)
		}
	}
	current, err := os.ReadFile(a.path)
	if err != nil || !bytes.Equal(current, saved) {
		t.Fatal("history wrote the deck", err)
	}
	if !slices.ContainsFunc(readTools, func(item tool) bool { return item.Name == historyTool }) ||
		slices.ContainsFunc(actionTools, func(item tool) bool { return item.Name == historyTool }) {
		t.Fatal("incorrect tool discovery")
	}
}
