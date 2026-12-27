package main

import (
	"cmp"
	"container/heap"
	"context"
	"slices"
	"strings"
	"time"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

// Only scheduling values cross the lock boundary. A projection never holds
// pointers to the live cards, their sources, or review and training logs.
type forecastCard struct {
	id          string
	created     time.Time
	schedule    fsrs.Card
	lastSession int
}

type forecastSnapshot struct {
	now                            time.Time
	loc                            *time.Location
	at                             string
	retention                      float64
	configured, started, suspended int
	cards                          []forecastCard
}

func (a *app) forecastSnapshot(ctx context.Context) (forecastSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return forecastSnapshot{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.st.Cards) > maxCards || a.loc == nil {
		return forecastSnapshot{}, errForecastCards
	}
	now := a.now()
	s := forecastSnapshot{now: now, loc: a.loc, at: a.cfg.RemindAt, retention: a.cfg.Retention,
		configured: a.cfg.NewPerDay, started: newStartedOn(a.st, now, a.loc), cards: make([]forecastCard, 0, len(a.st.Cards))}
	for id, card := range a.st.Cards {
		if err := ctx.Err(); err != nil {
			return forecastSnapshot{}, err
		}
		if card == nil || id == "" || card.ID != id {
			return forecastSnapshot{}, errForecastCards
		}
		if card.Suspended {
			s.suspended++
			continue
		}
		s.cards = append(s.cards, forecastCard{id: id, created: card.Created, schedule: card.FSRS})
	}
	return s, nil
}

type dueHeap []*forecastCard

func (h dueHeap) Len() int { return len(h) }
func (h dueHeap) Less(i, j int) bool {
	a, b := h[i], h[j]
	if d := a.schedule.Due.Compare(b.schedule.Due); d != 0 {
		return d < 0
	}
	return a.id < b.id
}
func (h dueHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *dueHeap) Push(v any)   { *h = append(*h, v.(*forecastCard)) }
func (h *dueHeap) Pop() any {
	tail := len(*h) - 1
	card := (*h)[tail]
	(*h)[tail] = nil
	*h = (*h)[:tail]
	return card
}

// Each scenario owns a copy. New cards stay in creation order. A reviewed
// card goes back onto the same heap as every other scheduled card, including
// short learning steps that land later in the current session.
type forecastQueue struct {
	scheduled dueHeap
	unseen    []*forecastCard
	engine    *fsrs.FSRS
}

func newForecastQueue(ctx context.Context, s forecastSnapshot) (*forecastQueue, error) {
	engine := newScheduler(s.retention).f
	// Forecasts are reproducible for identical input. Real grades keep the
	// scheduler's usual randomized interval variation.
	engine.EnableFuzz = false
	q := &forecastQueue{engine: engine, scheduled: make(dueHeap, 0, len(s.cards))}
	cards := slices.Clone(s.cards)
	for i := range cards {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c := &cards[i]
		if c.schedule.State == fsrs.New {
			q.unseen = append(q.unseen, c)
		} else {
			if c.schedule.Due.IsZero() || c.schedule.LastReview.After(s.now) {
				return nil, errForecastCards
			}
			q.scheduled = append(q.scheduled, c)
		}
	}
	heap.Init(&q.scheduled)
	slices.SortFunc(q.unseen, func(a, b *forecastCard) int {
		return cmp.Or(a.created.Compare(b.created), strings.Compare(a.id, b.id))
	})
	return q, nil
}

func (q *forecastQueue) due(at time.Time) int {
	n := 0
	for _, card := range q.scheduled {
		if !card.schedule.Due.After(at) {
			n++
		}
	}
	return n
}

// next chooses the first card that could be answered, including a later
// start if no work is ready yet. It never pulls a review forward to fill
// an idle slot and never removes a card that will not fit in the session.
func (q *forecastQueue) next(at, lastStart time.Time, remaining int) (*forecastCard, time.Time) {
	if at.After(lastStart) {
		return nil, at
	}
	if len(q.scheduled) > 0 && !q.scheduled[0].schedule.Due.After(at) {
		return heap.Pop(&q.scheduled).(*forecastCard), at
	}
	if remaining > 0 && len(q.unseen) > 0 {
		c := q.unseen[0]
		q.unseen = q.unseen[1:]
		return c, at
	}
	if len(q.scheduled) > 0 && !q.scheduled[0].schedule.Due.After(lastStart) {
		card := heap.Pop(&q.scheduled).(*forecastCard)
		return card, card.schedule.Due
	}
	return nil, at
}

type dayLoad struct {
	Date         string `json:"date"`
	DayOff       bool   `json:"day_off,omitempty"`
	Adjustment   string `json:"clock_adjustment,omitempty"`
	Start        string `json:"session_start,omitempty"`
	End          string `json:"session_end,omitempty"`
	Budget       int    `json:"budget_seconds"`
	DueAtStart   int    `json:"due_at_start"`
	NewAvailable int    `json:"new_available"`
	Introduced   int    `json:"new_started"`
	Reviews      int    `json:"scheduled_reviews"`
	Repeats      int    `json:"in_session_repeats"`
	Answers      int    `json:"answers"`
	Active       int    `json:"answer_seconds"`
	Waiting      int    `json:"waiting_seconds"`
	Unused       int    `json:"unused_seconds"`
	DueAtEnd     int    `json:"due_at_session_end"`
	DueTonight   int    `json:"due_before_midnight"`
	Carry        int    `json:"unseen_remaining"`
}

func (q *forecastQueue) session(ctx context.Context, day int, w studyWindow, loc *time.Location, allowance int, opt forecastOptions) (dayLoad, error) {
	row := dayLoad{Date: w.date, DayOff: w.off, Adjustment: w.adjusted, Carry: len(q.unseen)}
	if w.midnight.IsZero() {
		return row, nil
	}
	row.Start = w.start.In(loc).Format(time.RFC3339)
	row.End = w.end.In(loc).Format(time.RFC3339)
	row.Budget = int(w.end.Sub(w.start) / time.Second)
	row.DueAtStart = q.due(w.start)
	if !w.off {
		row.NewAvailable = min(len(q.unseen), max(0, allowance))
	}
	interval := time.Duration(opt.Seconds) * time.Second
	cutoff := w.end
	// An answer recorded exactly at midnight would consume tomorrow's
	// allowance. Keep the last grade strictly inside this civil date.
	if cutoff.Equal(w.midnight) {
		cutoff = cutoff.Add(-time.Nanosecond)
	}
	last := cutoff.Add(-interval)
	cursor := w.start
	var waiting time.Duration
	for !cursor.After(last) {
		if err := ctx.Err(); err != nil {
			return dayLoad{}, err
		}
		card, start := q.next(cursor, last, row.NewAvailable-row.Introduced)
		if card == nil {
			break
		}
		waiting += start.Sub(cursor)
		cursor = start.Add(interval)
		info, err := q.engine.Next(card.schedule, cursor.UTC(), opt.Rating)
		if err != nil || !info.Card.Due.After(cursor) || info.Card.State == fsrs.New {
			return dayLoad{}, errForecastCards
		}
		switch {
		case card.schedule.State == fsrs.New:
			row.Introduced++
		case card.lastSession == day+1:
			row.Repeats++
		default:
			row.Reviews++
		}
		row.Answers++
		card.schedule = info.Card
		card.lastSession = day + 1
		heap.Push(&q.scheduled, card)
	}
	row.Active = row.Answers * opt.Seconds
	row.Waiting = int(waiting / time.Second)
	row.Unused = row.Budget - row.Active - row.Waiting
	row.DueAtEnd = q.due(cutoff)
	// A card due at the following midnight belongs to the next civil day.
	row.DueTonight = q.due(w.midnight.Add(-time.Nanosecond))
	row.Carry = len(q.unseen)
	return row, nil
}
