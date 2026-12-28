package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	historyTool      = "study_review_history"
	maxHistoryDays   = 90
	historyPage      = 10
	maxHistoryOutput = 32 << 10
)

var (
	errHistoryArgs = errors.New("choose 1 to 90 days through a past or current local date and a valid history section")
	errHistoryData = errors.New("the saved review or practice records could not be compared")
	errHistoryPage = errors.New("the history or selected dates changed, start again from the first page")
)

type historyQuery struct {
	section, topic, through, revision, language string
	offset, days                                int
}

func readHistoryQuery(raw json.RawMessage) (historyQuery, error) {
	q := historyQuery{section: "summary", days: 14, language: "en"}
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	fields, err := studyFields(raw, 4096, errHistoryArgs, "days", "through", "section", "topic", "offset", "revision", "language")
	if err != nil {
		return historyQuery{}, err
	}
	for name, dest := range map[string]any{"days": &q.days, "through": &q.through, "section": &q.section,
		"topic": &q.topic, "offset": &q.offset, "revision": &q.revision, "language": &q.language} {
		if fields[name] != nil && json.Unmarshal(fields[name], dest) != nil {
			return historyQuery{}, errHistoryArgs
		}
	}
	if q.days < 1 || q.days > maxHistoryDays || q.offset < 0 || q.offset >= maxReviews+maxAttempts ||
		q.offset > 0 && q.revision == "" || fields["revision"] != nil && !reviewToken(q.revision, 64) {
		return historyQuery{}, errHistoryArgs
	}
	if _, ok := historyMessages[q.language]; !ok {
		return historyQuery{}, errHistoryArgs
	}
	switch q.section {
	case "summary":
		if fields["revision"] != nil || fields["offset"] != nil {
			return historyQuery{}, errHistoryArgs
		}
	case "days", "topics":
	default:
		return historyQuery{}, errHistoryArgs
	}
	if fields["through"] != nil {
		d, err := time.Parse(time.DateOnly, q.through)
		if err != nil || d.Year() < 1 || d.Format(time.DateOnly) != q.through {
			return historyQuery{}, errHistoryArgs
		}
	}
	if fields["topic"] != nil && (q.topic == "" || cleanTopic(q.topic) != q.topic || utf8.RuneCountInString(q.topic) > maxTopic ||
		strings.IndexFunc(q.topic, func(r rune) bool { return r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0) {
		return historyQuery{}, errHistoryArgs
	}
	return q, nil
}

// A civil date has a stable index even when local midnight is absent,
// the day lasts 25 hours or the date is skipped in this zone.
type historyDay int64

func calendarIndex(at time.Time, loc *time.Location) historyDay {
	y, m, d := at.In(loc).Date()
	return historyDay(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400)
}

func (day historyDay) date() time.Time { return time.Unix(int64(day)*86400, 0).UTC() }
func (day historyDay) label() string   { return day.date().Format(time.DateOnly) }

type historyRange struct {
	first, last historyDay
	days        int
	inProgress  bool
	zone        *time.Location
}

func historyDates(q historyQuery, now time.Time, loc *time.Location) (historyRange, error) {
	if loc == nil || now.IsZero() {
		return historyRange{}, errHistoryData
	}
	today := calendarIndex(now, loc)
	last := today - 1
	if q.through != "" {
		value, err := time.Parse(time.DateOnly, q.through)
		if err != nil {
			return historyRange{}, errHistoryArgs
		}
		last = calendarIndex(value, time.UTC)
	}
	first := last - historyDay(2*q.days-1)
	if last > today || first < calendarIndex(time.Time{}, time.UTC) {
		return historyRange{}, errHistoryArgs
	}
	return historyRange{first: first, last: last, days: q.days, inProgress: last == today, zone: loc}, nil
}

type historyAttempt struct {
	topic, verdict string
	rated          bool
	at             time.Time
}

type historyLog struct {
	dates    historyRange
	now      time.Time
	reviews  []Review
	attempts []historyAttempt
	topics   map[string]string
}

// Take a compact snapshot. No prompt, answer, lesson, practice response,
// source link or model object is needed to calculate these counts.
func (a *app) historySnapshot(ctx context.Context, q historyQuery) (historyLog, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	dates, err := historyDates(q, now, a.loc)
	if err != nil {
		return historyLog{}, err
	}
	if len(a.st.Reviews) > maxReviews || len(a.st.Attempts) > maxAttempts {
		return historyLog{}, errHistoryData
	}
	log := historyLog{dates: dates, now: now, reviews: slices.Clone(a.st.Reviews),
		topics: map[string]string{}, attempts: make([]historyAttempt, 0, len(a.st.Attempts))}
	needTopic := q.section == "topics" || q.topic != ""
	lookup := func(id string) string {
		if !needTopic || id == "" {
			return ""
		}
		if name, ok := log.topics[id]; ok {
			return name
		}
		name := ""
		if card := a.st.Cards[id]; card != nil {
			name = topicOf(card)
		}
		log.topics[id] = name
		return name
	}
	if needTopic {
		for _, r := range log.reviews {
			if err := ctx.Err(); err != nil {
				return historyLog{}, err
			}
			lookup(r.Card)
		}
	}
	for _, attempt := range a.st.Attempts {
		if err := ctx.Err(); err != nil {
			return historyLog{}, err
		}
		name := lookup(attempt.Card)
		if needTopic && name == "" {
			name = cleanTopic(attempt.Topic)
		}
		log.attempts = append(log.attempts, historyAttempt{name, attempt.Verdict, attempt.Rated, attempt.At})
	}
	return log, nil
}
