package main

import (
	"cmp"
	"context"
	"slices"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

const (
	timingNew = iota
	timingUnknown
	timingEarly
	timingOnDate
	timingLateShort
	timingLateWeek
	timingLateLong
	timingCount
)

var historyTimingLabels = [timingCount]string{
	"marked_new", "unknown_prior_due", "early", "on_due_date", "late_1_to_3_days", "late_4_to_7_days", "late_8_plus_days",
}

type cardDayGrades struct {
	n, misses, hard, good, easy int
	firstMissed, lastMissed     bool
	timing                      int
}

func (c *cardDayGrades) add(r Review) error {
	c.n++
	switch r.Rating {
	case fsrs.Again:
		c.misses++
	case fsrs.Hard:
		c.hard++
	case fsrs.Good:
		c.good++
	case fsrs.Easy:
		c.easy++
	default:
		return errHistoryData
	}
	c.lastMissed = r.Rating == fsrs.Again
	if c.n == 1 {
		c.firstMissed = c.lastMissed
	}
	return nil
}

type historyCount struct {
	total, success int
}

type historyTotals struct {
	active                  [2]uint64
	cards, newCards         int
	again, hard, good, easy int
	first, practice         historyCount
	retriedMiss, recovered  int
	partial, alsoGraded     int
}

func (c *historyTotals) markDay(day int) {
	c.active[day/64] |= 1 << (day % 64)
}

func (c *historyTotals) grades() int { return c.again + c.hard + c.good + c.easy }
func (c *historyTotals) volume() int { return c.grades() + c.practice.total }

func (c *historyTotals) addCard(day int, row cardDayGrades, firstInPeriod bool) {
	c.markDay(day)
	if firstInPeriod {
		c.cards++
	}
	if row.timing == timingNew {
		c.newCards++
	}
	c.again += row.misses
	c.hard += row.hard
	c.good += row.good
	c.easy += row.easy
	c.first.total++
	if !row.firstMissed {
		c.first.success++
	} else if row.n > 1 {
		c.retriedMiss++
		if !row.lastMissed {
			c.recovered++
		}
	}
}

func (c *historyTotals) addAttempt(day int, row historyAttempt) error {
	c.markDay(day)
	if row.rated {
		// Its FSRS grade belongs to the review log. With independent
		// retention caps the grade may even have expired already.
		c.alsoGraded++
		return nil
	}
	c.practice.total++
	switch row.verdict {
	case verdictCorrect:
		c.practice.success++
	case verdictPartial:
		c.partial++
	case verdictWrong:
	default:
		return errHistoryData
	}
	return nil
}

type historyPair [2]historyTotals

type historyAggregate struct {
	overall historyPair
	timing  [timingCount][2]historyCount
	dates   []historyPair
	topics  map[string]*historyPair
}

func (a *historyAggregate) detail(day int, name string) *historyPair {
	if a.dates != nil {
		return &a.dates[day]
	}
	if a.topics == nil {
		return nil
	}
	if a.topics[name] == nil {
		a.topics[name] = &historyPair{}
	}
	return a.topics[name]
}

// The scheduling log stores the next due instant *after* grading.
// The current review's due date is therefore on its predecessor.
func (span historyRange) timing(day historyDay, r, previous Review) int {
	switch {
	case r.WasNew:
		return timingNew
	case previous.Card != r.Card || previous.Due.IsZero() || previous.Due.Before(previous.At):
		return timingUnknown
	}
	late := day - calendarIndex(previous.Due, span.zone)
	switch {
	case late < 0:
		return timingEarly
	case late == 0:
		return timingOnDate
	case late <= 3:
		return timingLateShort
	case late <= 7:
		return timingLateWeek
	default:
		return timingLateLong
	}
}

// Group a card's attempts by local date, preserving the order written
// when timestamps tie. Reuse the same small day buffer for every card.
// A historical clock change can return to an earlier local date.
func (a *historyAggregate) reviews(ctx context.Context, log historyLog, topic string) error {
	slices.SortStableFunc(log.reviews, func(x, y Review) int {
		return cmp.Or(cmp.Compare(x.Card, y.Card), x.At.Compare(y.At))
	})
	span := log.dates
	var byDay [2 * maxHistoryDays]cardDayGrades
	var touched []int
	for i := 0; i < len(log.reviews); {
		card := log.reviews[i].Card
		name := log.topics[card]
		var previous Review
		for i < len(log.reviews) && log.reviews[i].Card == card {
			if err := ctx.Err(); err != nil {
				return err
			}
			r := log.reviews[i]
			i++
			if topic != "" && topic != name || r.At.After(log.now) {
				continue
			}
			if r.Card == "" || r.At.IsZero() {
				return errHistoryData
			}
			day := calendarIndex(r.At, span.zone)
			if day >= span.first && day <= span.last {
				at := int(day - span.first)
				entry := &byDay[at]
				if entry.n == 0 {
					touched = append(touched, at)
					entry.timing = span.timing(day, r, previous)
				}
				if err := entry.add(r); err != nil {
					return err
				}
			}
			previous = r
		}
		var seen [2]bool
		for _, at := range touched {
			entry := byDay[at]
			period, day := at/span.days, at%span.days
			a.overall[period].addCard(day, entry, !seen[period])
			if detail := a.detail(day, name); detail != nil {
				detail[period].addCard(day, entry, a.dates != nil || !seen[period])
			}
			group := &a.timing[entry.timing][period]
			group.total++
			if !entry.firstMissed {
				group.success++
			}
			seen[period] = true
			byDay[at] = cardDayGrades{}
		}
		touched = touched[:0]
	}
	return nil
}

func collectHistory(ctx context.Context, q historyQuery, log historyLog) (historyAggregate, error) {
	var a historyAggregate
	if q.section == "days" {
		a.dates = make([]historyPair, q.days)
	}
	if q.section == "topics" {
		a.topics = make(map[string]*historyPair)
	}
	if err := a.reviews(ctx, log, q.topic); err != nil {
		return historyAggregate{}, err
	}
	span := log.dates
	for _, row := range log.attempts {
		if err := ctx.Err(); err != nil {
			return historyAggregate{}, err
		}
		if q.topic != "" && row.topic != q.topic || row.at.After(log.now) {
			continue
		}
		if row.at.IsZero() {
			return historyAggregate{}, errHistoryData
		}
		at := int(calendarIndex(row.at, span.zone) - span.first)
		if at < 0 || at >= span.days*2 {
			continue
		}
		period, day := at/span.days, at%span.days
		if err := a.overall[period].addAttempt(day, row); err != nil {
			return historyAggregate{}, err
		}
		if detail := a.detail(day, row.topic); detail != nil {
			if err := detail[period].addAttempt(day, row); err != nil {
				return historyAggregate{}, err
			}
		}
	}
	return a, nil
}
