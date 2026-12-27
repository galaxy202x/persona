package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

func sampleForecast(t *testing.T, st state, now time.Time, loc *time.Location, limit int) forecastSnapshot {
	t.Helper()
	a := testApp(t, &fakeHub{}, defaults())
	a.st = st
	a.cfg.NewPerDay = limit
	a.now = func() time.Time { return now }
	a.loc = loc
	snapshot, err := a.forecastSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func dueCard(id string, due time.Time) *Card {
	return &Card{ID: id, Created: t0.AddDate(0, 0, -30), FSRS: fsrs.Card{Due: due,
		State: fsrs.Review, Reps: 4, Stability: 20, Difficulty: 4, ScheduledDays: 8, LastReview: t0.AddDate(0, 0, -10)}}
}
func freshCard(id string, at time.Time) *Card {
	return &Card{ID: id, Created: at, FSRS: fsrs.NewCard(at)}
}

func projectSample(t *testing.T, s forecastSnapshot, opt forecastOptions) forecastReport {
	t.Helper()
	r, err := projectWorkload(t.Context(), s, opt)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestForecastSnapshotMatchesRealQueueAndExcludesPrivateContent(t *testing.T) {
	st := emptyState()
	st.Cards["late"] = dueCard("late", t0.Add(-time.Hour))
	st.Cards["due"] = dueCard("due", t0)
	st.Cards["not-yet"] = dueCard("not-yet", t0.Add(time.Hour))
	st.Cards["suspended"] = dueCard("suspended", t0.Add(-2*time.Hour))
	st.Cards["suspended"].Suspended = true
	for _, id := range []string{"third", "first", "second"} {
		c := freshCard(id, t0)
		c.Front = "Confidential front"
		c.Back = "Confidential answer"
		c.Topic = "Confidential topic"
		c.Source = Source{Kind: srcObsidian, Ref: "Confidential path"}
		st.Cards[id] = c
	}
	st.Cards["third"].Created = t0.Add(-time.Hour)
	st.Reviews = []Review{{Card: "forgotten-id", At: t0.Add(-time.Minute), WasNew: true}}
	s := sampleForecast(t, st, t0, time.UTC, 3)
	expected := queue(st, t0, time.UTC, 3)
	current := s.current()
	if current.Total != len(expected) || current.Due != 2 || current.New != 2 || current.Started != 1 || current.Suspended != 1 || current.Active != 6 {
		t.Fatal(current)
	}
	q, err := newForecastQueue(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range expected {
		got, at := q.next(t0, t0, 1)
		if got == nil || got.id != want.ID || !at.Equal(t0) {
			t.Fatal(want.ID, got, at)
		}
	}
	before, _ := json.Marshal(st)
	report := projectSample(t, s, mustOptions(t, `{"days":1,"rating":"easy","session_time":"09:00","seconds_per_answer":30,"minutes":3}`))
	after, _ := json.Marshal(st)
	if string(before) != string(after) {
		t.Fatal("simulation mutated original state")
	}
	out, _ := json.Marshal(report)
	if strings.Contains(string(out), "Confidential") || strings.Contains(string(out), "forgotten-id") || strings.Contains(string(out), "not-yet") {
		t.Fatal("private material in response")
	}
	row := report.Days[0]
	if row.Introduced != 2 || row.Reviews != 2 || row.DueAtStart != 2 || row.Carry != 1 || row.DueAtEnd != 0 || row.DueTonight != 1 {
		t.Fatal(row)
	}
}

func TestForecastCountsLearningStepsAndIdleTime(t *testing.T) {
	st := emptyState()
	st.Cards["card"] = freshCard("card", t0)
	s := sampleForecast(t, st, t0, time.UTC, 5)
	report := projectSample(t, s, mustOptions(t, `{"days":1,"session_time":"09:00","minutes":15,"rating":"good","seconds_per_answer":30}`))
	row := report.Days[0]
	if row.Introduced != 1 || row.Repeats != 1 || row.Reviews != 0 || row.Answers != 2 || row.Active != 60 || row.Waiting != 600 || row.Unused != 240 || row.Carry != 0 {
		t.Fatal(row)
	}
	shorter := projectSample(t, s, mustOptions(t, `{"days":1,"session_time":"09:00","minutes":10,"rating":"good"}`))
	if d := shorter.Days[0]; d.Repeats != 0 || d.DueAtEnd != 0 || d.DueTonight != 1 || d.Unused != 570 {
		t.Fatal(d)
	}
	hard := projectSample(t, s, mustOptions(t, `{"days":1,"session_time":"09:00","minutes":15,"rating":"again"}`))
	if d := hard.Days[0]; d.Introduced != 1 || d.Repeats < 2 || d.Waiting == 0 || d.Answers > d.Budget/30 {
		t.Fatal(d)
	}
}

func TestForecastDoesNotBorrowFromTomorrow(t *testing.T) {
	now := mustForecastDate(t, "2026-11-26T23:59:40Z")
	st := emptyState()
	st.Cards["now"] = dueCard("now", now)
	st.Cards["next"] = dueCard("next", now.Add(20*time.Second))
	st.Cards["fresh"] = freshCard("fresh", t0)
	s := sampleForecast(t, st, now, time.UTC, 1)
	r := projectSample(t, s, mustOptions(t, `{"days":3,"minutes":2,"seconds_per_answer":30,"days_off":["2026-11-27"],"rating":"easy"}`))
	if first := r.Days[0]; first.Budget != 20 || first.Answers != 0 || first.DueAtStart != 1 || first.DueTonight != 1 || first.Unused != 20 {
		t.Fatal(first)
	}
	if second := r.Days[1]; !second.DayOff || second.Answers != 0 || second.Budget != 0 || second.DueTonight != 2 || second.Carry != 1 {
		t.Fatal(second)
	}
	if last := r.Days[2]; last.Answers != 3 || last.Reviews != 2 || last.Introduced != 1 {
		t.Fatal(last)
	}
	if r.Best != nil {
		t.Fatal("a session missed work", r.Best)
	}
}

func TestForecastComparesOnlyTestedCapsAndHonorsTimeBudget(t *testing.T) {
	st := emptyState()
	for i := range 20 {
		id := fmt.Sprintf("c-%02d", i)
		st.Cards[id] = freshCard(id, t0)
	}
	s := sampleForecast(t, st, t0, time.UTC, 8)
	opt := mustOptions(t, `{"days":1,"minutes":2,"seconds_per_answer":30,"new_per_day":4,"rating":"easy","compare_limits":[2,4,10]}`)
	r := projectSample(t, s, opt)
	if r.Best == nil || *r.Best != 4 || len(r.Scenarios) != 5 || r.Assumptions.Saved != 8 || r.Assumptions.Selected != 4 || r.Now.New != 8 {
		t.Fatal(r)
	}
	for i, cap := range []int{0, 2, 4, 8, 10} {
		v := r.Scenarios[i]
		if v.Limit != cap || v.Introduced != min(4, cap) || v.Fits != (cap <= 4) || v.Unseen != 20-min(4, cap) {
			t.Fatal(v)
		}
	}
	opt.Off = []string{t0.Format(time.DateOnly)}
	noTime := projectSample(t, s, opt)
	if noTime.Best != nil || noTime.Days[0].Answers != 0 || noTime.Scenarios[0].Fits {
		t.Fatal(noTime)
	}
	opt.Off = nil
	empty := projectSample(t, sampleForecast(t, emptyState(), t0, time.UTC, 8), opt)
	if empty.Best != nil {
		t.Fatal("empty deck inferred capacity")
	}
}

func TestForecastCanceledOrInvalidReturnsNoPartialResult(t *testing.T) {
	app := testApp(t, &fakeHub{}, defaults())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if data, err := app.forecast(ctx, nil); !errors.Is(err, context.Canceled) || data != "" {
		t.Fatal(err)
	}
	s := sampleForecast(t, emptyState(), t0, time.UTC, 1)
	opt := mustOptions(t, `{}`)
	if _, err := projectWorkload(ctx, s, opt); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, card := range []fsrs.Card{
		{State: fsrs.Review},
		{State: fsrs.Review, Due: t0},
		{State: fsrs.Review, Due: t0, LastReview: t0.Add(time.Hour)},
	} {
		app.st.Cards["private-id"] = &Card{ID: "private-id", Front: "private material", FSRS: card}
		if data, err := app.forecast(t.Context(), nil); !errors.Is(err, errForecastCards) || data != "" || strings.Contains(err.Error(), "private") {
			t.Fatal(data, err)
		}
	}
}

// This reference model asks the production queue for every answer and
// replays the grade on a separate state. It uses no forecast heap or
// incremental day counts, so policy drift in either path is visible.
func referenceSession(t *testing.T, st *state, start, end time.Time, limit int, loc *time.Location, interval time.Duration, rating fsrs.Rating) (newN, seen, repeated int, wait time.Duration) {
	t.Helper()
	engine := newScheduler(.9)
	engine.f.EnableFuzz = false
	answered := map[string]bool{}
	at := start
	for !at.Add(interval).After(end) {
		due := queue(*st, at, loc, limit)
		if len(due) == 0 {
			var next time.Time
			for _, c := range st.Cards {
				if c.Suspended || c.FSRS.State == fsrs.New || !c.FSRS.Due.After(at) {
					continue
				}
				if next.IsZero() || c.FSRS.Due.Before(next) {
					next = c.FSRS.Due
				}
			}
			if next.IsZero() || next.Add(interval).After(end) {
				break
			}
			wait += next.Sub(at)
			at = next
			continue
		}
		card := due[0]
		if card.FSRS.State == fsrs.New {
			newN++
		} else if answered[card.ID] {
			repeated++
		} else {
			seen++
		}
		answered[card.ID] = true
		at = at.Add(interval)
		if _, err := engine.grade(st, card.ID, rating, at); err != nil {
			t.Fatal(err)
		}
	}
	return
}

func TestForecastMatchesSeededQueueReplays(t *testing.T) {
	rng := rand.New(rand.NewPCG(42613, 2026))
	hit := map[string]bool{}
	for trial := range 96 {
		st := emptyState()
		for i := range 2 + rng.IntN(20) {
			id := fmt.Sprintf("q%d", i)
			c := freshCard(id, t0.Add(-time.Duration(rng.IntN(6))*time.Hour))
			if rng.IntN(3) > 0 {
				c = dueCard(id, t0.Add(time.Duration(rng.IntN(35)-10)*time.Minute))
			}
			c.Suspended = rng.IntN(8) == 0
			st.Cards[id] = c
		}
		limit := rng.IntN(9)
		for i := range rng.IntN(3) {
			st.Reviews = append(st.Reviews, Review{Card: fmt.Sprint(i), WasNew: true, At: t0.Add(-time.Minute)})
		}
		n := sampleForecast(t, st, t0, time.UTC, limit)
		opt := forecastOptions{Days: 4, Minutes: 1 + rng.IntN(22), Seconds: 10 + rng.IntN(70), Rating: ratings[rng.IntN(len(ratings))], At: "09:00"}
		if trial%2 == 0 {
			opt.Off = []string{"2026-11-27"}
		}
		r := projectSample(t, n, opt)
		rng.Shuffle(len(n.cards), func(i, j int) { n.cards[i], n.cards[j] = n.cards[j], n.cards[i] })
		if !reflect.DeepEqual(r, projectSample(t, n, opt)) {
			t.Fatal("order-dependent forecast", trial)
		}
		if r.Now.Total != len(queue(st, t0, time.UTC, limit)) {
			t.Fatal("wrong live count", trial)
		}
		newTotal := 0
		for i, row := range r.Days {
			start := t0.AddDate(0, 0, i)
			end := start.Add(time.Duration(opt.Minutes) * time.Minute)
			if slices.Contains(opt.Off, row.Date) {
				end = start
				hit["off"] = true
			}
			fresh, seen, repeats, wait := referenceSession(t, &st, start, end, limit, time.UTC, time.Duration(opt.Seconds)*time.Second, opt.Rating)
			newTotal += fresh
			if fresh != row.Introduced || seen != row.Reviews || repeats != row.Repeats || row.Waiting != int(wait/time.Second) {
				t.Fatalf("trial %d day %d got %+v, want %d %d %d %s", trial, i, row, fresh, seen, repeats, wait)
			}
			if row.Active+row.Waiting+row.Unused != row.Budget || row.Active != opt.Seconds*row.Answers || row.Unused < 0 ||
				row.Answers != fresh+seen+repeats || row.Carry != r.Now.Unseen-newTotal || row.DueAtEnd != len(queue(st, end, time.UTC, 0)) {
				t.Fatal(trial, i, row)
			}
			if repeats > 0 {
				hit["repeat"] = true
			}
			if row.DueAtEnd > 0 {
				hit["backlog"] = true
			}
			if row.Introduced > 0 {
				hit["fresh"] = true
			}
			if wait > 0 {
				hit["wait"] = true
			}
		}
	}
	for _, key := range []string{"repeat", "backlog", "off", "fresh", "wait"} {
		if !hit[key] {
			t.Fatal("missing case", key)
		}
	}
}
