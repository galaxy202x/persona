package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

func historyTime(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func historyLearner(t *testing.T, now, zone string) *app {
	t.Helper()
	a := sheetLearner(t, "")
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	at := historyTime(t, now)
	a.now = func() time.Time { return at }
	a.loc = loc
	return a
}

func readHistory(t *testing.T, a *app, args map[string]any) (historyReport, string) {
	t.Helper()
	raw, err := a.callTool(t.Context(), historyTool, sheetJSON(t, args))
	if err != nil {
		t.Fatal(err)
	}
	var out historyReport
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out, raw
}

func TestHistorySeparatesFirstRecallFromLearningAgain(t *testing.T) {
	a := historyLearner(t, "2028-03-04T14:00:00Z", "UTC")
	first := reviewCard(t, a, "Private question one", "Private answer", "Private subject")
	other := reviewCard(t, a, "Private question two", "Private answer", "Private subject")
	first.Suspended = true
	start := historyTime(t, "2028-03-03T10:00:00Z")
	a.st.Reviews = []Review{
		{Card: first.ID, At: start.Add(10 * time.Minute), Rating: fsrs.Hard},
		{Card: first.ID, At: start.AddDate(0, 0, -1), Rating: fsrs.Good, Due: start.AddDate(0, 0, -1)},
		{Card: first.ID, At: start, Rating: fsrs.Again},
		{Card: other.ID, At: start, Rating: fsrs.Again, WasNew: true},
		{Card: other.ID, At: start.Add(5 * time.Minute), Rating: fsrs.Good},
		{Card: other.ID, At: start.Add(12 * time.Minute), Rating: fsrs.Again},
	}
	a.st.Attempts = []Attempt{
		{Card: first.ID, At: start, Verdict: verdictWrong, Rated: true},
		{Card: first.ID, At: start, Verdict: verdictCorrect},
		{Card: first.ID, At: start, Verdict: verdictPartial},
	}
	before := a.st.clone()
	out, text := readHistory(t, a, map[string]any{"days": 1})
	curr, prior := out.Current, out.Previous
	if curr.From != "2028-03-03" || prior.Through != "2028-03-02" || curr.Cards != 2 || curr.ActiveDays != 1 ||
		curr.Grades != 5 || curr.First.Total != 2 || curr.First.Success != 0 || curr.Retries.Total != 3 || curr.Retries.Success != 2 ||
		curr.MissedThenRetried != 2 || curr.Recovered != 1 || curr.New != 1 || curr.Practice.Total != 2 ||
		curr.Practice.Success != 1 || curr.PartialAnswers != 1 || curr.AlsoGraded != 1 || prior.Grades != 1 ||
		*curr.First.Percent != 0 || *curr.Practice.Percent != 50 || *out.Change.FirstPoints != -100 {
		t.Fatal(text)
	}
	if !reflect.DeepEqual(before, a.st) || len(out.Rows) != 0 || len(a.deckPreviews) != 0 || len(a.sheets) != 0 {
		t.Fatal("history had side effects")
	}
	for _, secret := range []string{"Private", first.ID, other.ID, "private-note", "example.com"} {
		if strings.Contains(text, secret) {
			t.Fatal("private data in the default report", secret)
		}
	}
}

func TestHistoryTimingReadsThePrecedingDueDateEvenOutsideBothWindows(t *testing.T) {
	a := historyLearner(t, "2028-03-24T02:00:00Z", "America/New_York")
	at := historyTime(t, "2028-03-22T22:00:00-04:00")
	prior := at.AddDate(0, 0, -18)
	for i, days := range []int{1, 0, -1, -3, -4, -7, -8} {
		id := string(rune('a' + i))
		a.st.Reviews = append(a.st.Reviews,
			Review{Card: id, At: prior, Due: at.AddDate(0, 0, days), Rating: fsrs.Again},
			Review{Card: id, At: at, Due: at.AddDate(0, 0, 12), Rating: fsrs.Good},
		)
	}
	a.st.Reviews = append(a.st.Reviews,
		Review{Card: "missing", At: at, Rating: fsrs.Good},
		Review{Card: "old", At: prior, Due: prior.Add(-time.Hour), Rating: fsrs.Easy},
		Review{Card: "old", At: at, Rating: fsrs.Again},
		Review{Card: "new", At: at, Rating: fsrs.Again, WasNew: true},
		Review{Card: "new", At: at, Rating: fsrs.Good},
	)
	out, text := readHistory(t, a, map[string]any{"days": 1})
	expected := []int{1, 2, 1, 1, 2, 2, 1}
	if out.Current.From != "2028-03-22" || len(out.Timing) != len(expected) || out.Previous.Grades != 0 ||
		out.Previous.First.Percent != nil || out.Change.FirstPoints != nil || out.Current.Recovered != 1 {
		t.Fatal(text)
	}
	for i, n := range expected {
		if out.Timing[i].Current.Total != n || out.Timing[i].Previous.Total != 0 {
			t.Fatal(text)
		}
	}
	if out.Timing[timingNew].Current.Success != 0 || out.Timing[timingUnknown].Current.Success != 1 ||
		out.Current.First.Total != 10 || out.Current.First.Success != 8 || out.Current.Retries.Total != 1 {
		t.Fatal(text)
	}
}

func TestHistoryRepeatedHourMidnightAndIncompleteToday(t *testing.T) {
	a := historyLearner(t, "2028-11-06T09:00:00-05:00", "America/New_York")
	for _, s := range []string{
		"2028-11-04T23:59:00-04:00",
		"2028-11-05T01:45:00-04:00",
		"2028-11-05T01:15:00-05:00",
		"2028-11-06T00:00:00-05:00",
		"2028-11-06T09:01:00-05:00",
	} {
		a.st.Reviews = append(a.st.Reviews, Review{Card: "card", At: historyTime(t, s), Rating: fsrs.Hard})
	}
	full, text := readHistory(t, a, map[string]any{"days": 2, "section": "days"})
	if full.Current.Grades != 3 || full.Current.First.Total != 2 || full.Current.Cards != 1 || full.Current.ActiveDays != 2 ||
		full.Current.Retries.Success != 1 || full.InProgress || full.Rows[0].Date != "2028-11-04" ||
		full.Rows[1].Date != "2028-11-05" || full.Rows[1].Current.Grades != 2 || full.Rows[0].PreviousDate != "2028-11-02" ||
		full.Rows[1].Previous.First.Percent != nil {
		t.Fatal(text)
	}
	today, text := readHistory(t, a, map[string]any{"days": 1, "through": "2028-11-06", "language": "ja"})
	if !today.InProgress || today.Current.Grades != 1 || today.Previous.Grades != 2 || today.Change.Grades != -1 ||
		!slices.Contains(today.Notes, historyMessages["ja"].Today) {
		t.Fatal(text)
	}
}

func TestHistoryUsesCivilDatesOverLeapDayAndMissingLocalDay(t *testing.T) {
	a := historyLearner(t, "2028-03-01T00:30:00+09:00", "Asia/Tokyo")
	out, text := readHistory(t, a, map[string]any{})
	if out.Days != 14 || out.Current.From != "2028-02-16" || out.Current.Through != "2028-02-29" ||
		out.Previous.From != "2028-02-02" || out.Previous.Through != "2028-02-15" || out.Current.First.Percent != nil {
		t.Fatal(text)
	}
	a = historyLearner(t, "2012-01-01T12:30:00+14:00", "Pacific/Apia")
	a.st.Reviews = []Review{
		{Card: "one", At: historyTime(t, "2011-12-29T23:55:00-10:00"), Rating: fsrs.Good},
		{Card: "one", At: historyTime(t, "2011-12-31T00:05:00+14:00"), Rating: fsrs.Good},
	}
	out, text = readHistory(t, a, map[string]any{"section": "days", "days": 3})
	if out.Current.ActiveDays != 2 || out.Current.Cards != 1 || out.Current.First.Total != 2 ||
		out.Rows[1].Date != "2011-12-30" || !out.Rows[1].Skipped || !slices.Equal(out.Skipped, []string{"2011-12-30"}) || out.Rows[1].Current.Grades != 0 || out.Rows[1].Current.First.Percent != nil {
		t.Fatal(text)
	}
}

func TestHistoryHandlesRetainedLogBoundariesAndNoRates(t *testing.T) {
	a := historyLearner(t, "2028-04-01T00:00:00Z", "UTC")
	log := historyLog{dates: historyRange{zone: time.UTC, days: 1, first: 1, last: 2}}
	// Inject slice lengths only into the metadata step. No deck or
	// grade processing is required to check the cap indicators.
	totals := historyAggregate{}
	q := historyQuery{days: 1, section: "summary", language: "en"}
	r := totals.summary(q, log)
	if r.LimitedReviews || r.LimitedPractice || len(r.Notes) != 1 || r.Change.FirstPoints != nil || r.Current.Practice.Percent != nil {
		t.Fatal(r)
	}
	log.reviews = make([]Review, maxReviews)
	log.attempts = make([]historyAttempt, maxAttempts)
	r = totals.summary(q, log)
	if !r.LimitedReviews || !r.LimitedPractice || !slices.Contains(r.Notes, historyMessages["en"].Limited) {
		t.Fatal(r)
	}
	a.st.Attempts = []Attempt{{Rated: true, At: a.now().Add(-time.Hour), Verdict: verdictCorrect}}
	out, text := readHistory(t, a, map[string]any{})
	if out.Current.Practice.Total != 0 || out.Current.Grades != 0 || out.Current.AlsoGraded != 1 || out.Current.ActiveDays != 1 {
		t.Fatal(text)
	}
}

func TestHistoryInputValidationCancellationAndBadGrades(t *testing.T) {
	a := historyLearner(t, "2028-04-01T12:00:00Z", "UTC")
	for _, raw := range []string{
		`null`, `[]`, `{"through":""}`, `{"through":"2028-04-02"}`, `{"through":"2028-02-30"}`,
		`{"through":"0001-01-01"}`, `{"days":0}`, `{"days":91}`, `{"days":null}`, `{"days":2,"days":3}`,
		`{"Days":1}`, `{"section":"cards"}`, `{"section":"days","offset":1}`, `{"revision":"bad"}`,
		`{"offset":0}`, `{"topic":"  " }`, `{"topic":"A\nB"}`, `{"language":"unknown"}`, `{}{}`,
		`{"topic":"` + strings.Repeat("a", maxTopic+1) + `"}`, strings.Repeat(" ", 4097),
	} {
		text, err := a.callTool(t.Context(), historyTool, json.RawMessage(raw))
		if !errors.Is(err, errHistoryArgs) || text != "" {
			t.Fatal(raw, text, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(ctx, historyTool, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	a.st.Reviews = []Review{{Card: "one", At: a.now().Add(-24 * time.Hour), Rating: fsrs.Rating(9)}}
	if text, err := a.callTool(t.Context(), historyTool, nil); !errors.Is(err, errHistoryData) || text != "" {
		t.Fatal(text, err)
	}
	a.st.Reviews = nil
	a.st.Attempts = []Attempt{{At: a.now().Add(-24 * time.Hour), Verdict: "unknown"}}
	if text, err := a.callTool(t.Context(), historyTool, nil); !errors.Is(err, errHistoryData) || text != "" {
		t.Fatal(text, err)
	}
}
