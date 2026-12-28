package main

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"math/bits"
	"slices"
)

type historyRate struct {
	Total   int      `json:"total"`
	Success int      `json:"successful"`
	Percent *float64 `json:"percent"`
}

func (n historyCount) rate() historyRate {
	out := historyRate{Total: n.total, Success: n.success}
	if n.total != 0 {
		value := math.Round(1000*float64(n.success)/float64(n.total)) / 10
		out.Percent = &value
	}
	return out
}

func changeInPoints(now, prior historyCount) *float64 {
	if now.total == 0 || prior.total == 0 {
		return nil
	}
	difference := float64(now.success)/float64(now.total) - float64(prior.success)/float64(prior.total)
	points := float64(int(math.Round(1000*difference))) / 10
	return &points
}

type historyPeriod struct {
	From              string      `json:"from,omitempty"`
	Through           string      `json:"through,omitempty"`
	ActiveDays        int         `json:"active_days"`
	Cards             int         `json:"distinct_reviewed_cards"`
	New               int         `json:"first_marked_new"`
	Grades            int         `json:"grades"`
	Again             int         `json:"again"`
	Hard              int         `json:"hard"`
	Good              int         `json:"good"`
	Easy              int         `json:"easy"`
	First             historyRate `json:"first_per_card_day"`
	Retries           historyRate `json:"later_same_day"`
	MissedThenRetried int         `json:"first_misses_retried"`
	Recovered         int         `json:"first_misses_recalled_by_last"`
	Practice          historyRate `json:"standalone_practice"`
	PartialAnswers    int         `json:"partial_practice_answers"`
	AlsoGraded        int         `json:"excluded_rated_practice"`
}

func (n historyTotals) report() historyPeriod {
	retries := historyCount{total: n.grades() - n.first.total, success: n.grades() - n.again - n.first.success}
	return historyPeriod{
		ActiveDays: bits.OnesCount64(n.active[0]) + bits.OnesCount64(n.active[1]), Cards: n.cards, New: n.newCards,
		Grades: n.grades(), Again: n.again, Hard: n.hard, Good: n.good, Easy: n.easy,
		First: n.first.rate(), Retries: retries.rate(), MissedThenRetried: n.retriedMiss, Recovered: n.recovered,
		Practice: n.practice.rate(), PartialAnswers: n.partial, AlsoGraded: n.alsoGraded,
	}
}

type historyChange struct {
	Grades         int      `json:"grades"`
	ActiveDays     int      `json:"active_days"`
	Cards          int      `json:"distinct_reviewed_cards"`
	FirstPoints    *float64 `json:"first_recall_percentage_points"`
	PracticePoints *float64 `json:"standalone_practice_percentage_points"`
}

type historyTiming struct {
	Group    string      `json:"timing"`
	Current  historyRate `json:"current"`
	Previous historyRate `json:"previous"`
}

type historyRow struct {
	Topic           string        `json:"topic,omitempty"`
	Unattributed    bool          `json:"unattributed,omitempty"`
	Date            string        `json:"date,omitempty"`
	Skipped         bool          `json:"date_skipped,omitempty"`
	PreviousSkipped bool          `json:"previous_date_skipped,omitempty"`
	PreviousDate    string        `json:"previous_date,omitempty"`
	Current         historyPeriod `json:"current"`
	Previous        historyPeriod `json:"previous"`
}

type historyReport struct {
	Notes           []string        `json:"notes"`
	Zone            string          `json:"time_zone"`
	Days            int             `json:"days_per_period"`
	InProgress      bool            `json:"includes_today"`
	Skipped         []string        `json:"skipped_dates,omitempty"`
	LimitedReviews  bool            `json:"review_log_at_capacity"`
	LimitedPractice bool            `json:"practice_log_at_capacity"`
	Filtered        bool            `json:"topic_filter_applied"`
	Current         historyPeriod   `json:"current"`
	Previous        historyPeriod   `json:"previous"`
	Change          historyChange   `json:"change"`
	Timing          []historyTiming `json:"first_recall_by_timing"`
	Section         string          `json:"section"`
	Matches         int             `json:"matches"`
	Offset          int             `json:"offset"`
	Next            int             `json:"next_offset,omitempty"`
	Revision        string          `json:"revision,omitempty"`
	Rows            []historyRow    `json:"rows"`
}

func (a *historyAggregate) summary(q historyQuery, log historyLog) historyReport {
	span := log.dates
	p, c := a.overall[0], a.overall[1]
	out := historyReport{
		Zone: span.zone.String(), Days: span.days, InProgress: span.inProgress,
		LimitedReviews: len(log.reviews) >= maxReviews, LimitedPractice: len(log.attempts) >= maxAttempts,
		Filtered: q.topic != "", Section: q.section, Rows: []historyRow{},
		Previous: p.report(), Current: c.report(),
	}
	labels := historyMessages[q.language]
	out.Notes = []string{labels.Basis}
	if out.InProgress {
		out.Notes = append(out.Notes, labels.Today)
	}
	if out.LimitedReviews || out.LimitedPractice {
		out.Notes = append(out.Notes, labels.Limited)
	}
	if q.section == "topics" || out.Filtered {
		out.Notes = append(out.Notes, labels.Topics)
	}
	for day := span.first; day <= span.last; day++ {
		if len(spansForDate(day.date(), span.zone)) == 0 {
			out.Skipped = append(out.Skipped, day.label())
		}
	}
	out.Previous.From = span.first.label()
	out.Previous.Through = (span.first + historyDay(q.days-1)).label()
	out.Current.From = (span.first + historyDay(q.days)).label()
	out.Current.Through = span.last.label()
	out.Change = historyChange{
		Grades: out.Current.Grades - out.Previous.Grades, ActiveDays: out.Current.ActiveDays - out.Previous.ActiveDays,
		Cards: c.cards - p.cards, FirstPoints: changeInPoints(c.first, p.first), PracticePoints: changeInPoints(c.practice, p.practice),
	}
	for i, counts := range a.timing {
		out.Timing = append(out.Timing, historyTiming{
			Group: historyTimingLabels[i], Previous: counts[0].rate(), Current: counts[1].rate(),
		})
	}
	return out
}

func (a *historyAggregate) topicNames() []string {
	names := make([]string, 0, len(a.topics))
	for name := range a.topics {
		names = append(names, name)
	}
	slices.SortFunc(names, func(left, right string) int {
		x, y := a.topics[left], a.topics[right]
		return cmp.Or(cmp.Compare(y[1].volume(), x[1].volume()), cmp.Compare(y[0].volume(), x[0].volume()), cmp.Compare(left, right))
	})
	return names
}

// Encode only the input counters when pinning the whole breakdown.
// Rounded percentages and full report rows are built for one page.
func (n historyTotals) counters() [15]int {
	return [15]int{bits.OnesCount64(n.active[0]) + bits.OnesCount64(n.active[1]), n.cards, n.newCards,
		n.again, n.hard, n.good, n.easy, n.first.total, n.first.success, n.retriedMiss, n.recovered,
		n.practice.total, n.practice.success, n.partial, n.alsoGraded}
}

func (a *historyAggregate) page(ctx context.Context, q historyQuery, log historyLog) (historyReport, error) {
	out := a.summary(q, log)
	if q.section == "summary" {
		return out, nil
	}
	names := a.topicNames()
	out.Matches = len(names) + len(a.dates)
	if q.offset > 0 && q.offset >= out.Matches {
		return historyReport{}, errHistoryPage
	}
	// Bind all rows including those beyond this page. Use the existing
	// per-process key so a continuation never exposes a topic fingerprint.
	key := rehearsalKey()
	mac := hmac.New(sha256.New, key[:])
	encoder := json.NewEncoder(mac)
	if encoder.Encode(q.topic) != nil || encoder.Encode(out) != nil {
		return historyReport{}, errHistoryData
	}
	for i := 0; i < out.Matches; i++ {
		if err := ctx.Err(); err != nil {
			return historyReport{}, err
		}
		var row historyRow
		var pair *historyPair
		if q.section == "days" {
			pair = &a.dates[i]
			row.PreviousDate = (log.dates.first + historyDay(i)).label()
			row.Date = (log.dates.first + historyDay(q.days+i)).label()
			row.Skipped = slices.Contains(out.Skipped, row.Date)
			row.PreviousSkipped = slices.Contains(out.Skipped, row.PreviousDate)
		} else {
			row.Topic = names[i]
			row.Unattributed = row.Topic == ""
			pair = a.topics[row.Topic]
		}
		if encoder.Encode(row.Topic) != nil || encoder.Encode([2][15]int{pair[0].counters(), pair[1].counters()}) != nil {
			return historyReport{}, errHistoryData
		}
		if i >= q.offset && len(out.Rows) < historyPage {
			row.Previous, row.Current = pair[0].report(), pair[1].report()
			out.Rows = append(out.Rows, row)
		}
	}
	out.Revision = hex.EncodeToString(mac.Sum(nil))
	if q.revision != "" && q.revision != out.Revision {
		return historyReport{}, errHistoryPage
	}
	out.Offset = q.offset
	if next := q.offset + len(out.Rows); next < out.Matches {
		out.Next = next
	}
	return out, nil
}
