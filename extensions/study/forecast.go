package main

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

// CurrentQueue uses the real settings. The hypothetical session can start
// later and uses the selected cap. Those two counts need not agree.
type currentQueue struct {
	Due       int `json:"scheduled_due"`
	New       int `json:"new_available"`
	Total     int `json:"queue_size"`
	Started   int `json:"new_started_today"`
	Unseen    int `json:"unseen"`
	Suspended int `json:"suspended"`
	Active    int `json:"active"`
}

func (s forecastSnapshot) current() currentQueue {
	out := currentQueue{Active: len(s.cards), Started: s.started, Suspended: s.suspended}
	for _, card := range s.cards {
		if card.schedule.State == fsrs.New {
			out.Unseen++
		} else if !card.schedule.Due.After(s.now) {
			out.Due++
		}
	}
	out.New = min(out.Unseen, max(0, s.configured-s.started))
	out.Total = out.Due + out.New
	return out
}

type forecastAssumptions struct {
	AsOf      string  `json:"as_of"`
	Zone      string  `json:"time_zone"`
	Days      int     `json:"days"`
	At        string  `json:"local_session_time"`
	Minutes   int     `json:"minutes_per_session"`
	Seconds   int     `json:"seconds_per_answer"`
	Rating    string  `json:"rating_for_each_answer"`
	Retention float64 `json:"target_retention"`
	Fuzz      bool    `json:"randomize_intervals"`
	Saved     int     `json:"saved_new_per_day"`
	Selected  int     `json:"selected_new_per_day"`
}

type workload struct {
	Limit         int    `json:"new_per_day"`
	Sessions      int    `json:"sessions"`
	Answers       int    `json:"answers"`
	Introduced    int    `json:"new_started"`
	Reviews       int    `json:"scheduled_reviews"`
	Repeats       int    `json:"in_session_repeats"`
	Waiting       int    `json:"waiting_seconds"`
	Active        int    `json:"answer_seconds"`
	DueLeft       int    `json:"due_before_final_midnight"`
	Unseen        int    `json:"unseen_remaining"`
	PeakDue       int    `json:"peak_due_at_start"`
	PeakDate      string `json:"peak_date,omitempty"`
	CarryDays     int    `json:"sessions_with_due_left"`
	MissedStarts  int    `json:"sessions_below_available_new_limit"`
	FirstPressure string `json:"first_overloaded_session,omitempty"`
	Cleared       string `json:"first_session_with_no_due_left,omitempty"`
	Fits          bool   `json:"clears_each_session"`
}

func (w *workload) add(row dayLoad) {
	w.Answers += row.Answers
	w.Introduced += row.Introduced
	w.Reviews += row.Reviews
	w.Repeats += row.Repeats
	w.Active += row.Active
	w.Waiting += row.Waiting
	w.Unseen = row.Carry
	if row.Adjustment == "date_skipped" {
		return
	}
	w.DueLeft = row.DueTonight
	if row.DueAtStart > w.PeakDue {
		w.PeakDue = row.DueAtStart
		w.PeakDate = row.Date
	}
	if row.DayOff {
		return
	}
	w.Sessions++
	if row.DueAtEnd > 0 {
		w.CarryDays++
	} else if row.Answers > 0 && w.Cleared == "" {
		w.Cleared = row.Date
	}
	if row.Introduced < row.NewAvailable {
		w.MissedStarts++
	}
	if w.FirstPressure == "" && (row.DueAtEnd > 0 || row.Introduced < row.NewAvailable) {
		w.FirstPressure = row.Date
	}
}

// Keep the response numeric and bounded. Only the selected scenario gets
// a day-by-day table. A comparison points to a tested feasible cap, never
// a claim that every intermediate cap would be feasible.
type forecastReport struct {
	Assumptions forecastAssumptions `json:"assumptions"`
	Now         currentQueue        `json:"current"`
	Days        []dayLoad           `json:"selected_days"`
	Scenarios   []workload          `json:"scenarios"`
	Best        *int                `json:"best_tested_new_per_day,omitempty"`
}

func simulate(ctx context.Context, s forecastSnapshot, opt forecastOptions, windows []studyWindow, limit int) (workload, []dayLoad, error) {
	q, err := newForecastQueue(ctx, s)
	if err != nil {
		return workload{}, nil, err
	}
	summary := workload{Limit: limit, Unseen: len(q.unseen)}
	rows := make([]dayLoad, 0, len(windows))
	for i, w := range windows {
		if err := ctx.Err(); err != nil {
			return workload{}, nil, err
		}
		allowance := limit
		if i == 0 {
			allowance = max(0, limit-s.started)
		}
		row, err := q.session(ctx, i, w, s.loc, allowance, opt)
		if err != nil {
			return workload{}, nil, err
		}
		summary.add(row)
		rows = append(rows, row)
	}
	summary.Fits = summary.Sessions > 0 && summary.CarryDays == 0 && summary.MissedStarts == 0
	if err := ctx.Err(); err != nil {
		return workload{}, nil, err
	}
	return summary, rows, nil
}

func projectWorkload(ctx context.Context, s forecastSnapshot, opt forecastOptions) (forecastReport, error) {
	at := opt.At
	if at == "" {
		at = s.at
		if _, ok := clockMinute(at); !ok {
			at = defaults().RemindAt
		}
	}
	selected := s.configured
	if opt.Limit != nil {
		selected = *opt.Limit
	}
	windows, err := forecastWindows(s.now, s.loc, at, opt)
	if err != nil {
		return forecastReport{}, err
	}
	a := forecastAssumptions{AsOf: s.now.In(s.loc).Format(time.RFC3339), Zone: s.loc.String(), Days: opt.Days, At: at, Minutes: opt.Minutes,
		Seconds: opt.Seconds, Rating: ratingKey(opt.Rating), Retention: s.retention, Saved: s.configured, Selected: selected}
	out := forecastReport{Assumptions: a, Now: s.current()}
	limits := append([]int{0, s.configured, selected}, opt.Compare...)
	slices.Sort(limits)
	bestStarts := -1
	for _, limit := range slices.Compact(limits) {
		summary, rows, err := simulate(ctx, s, opt, windows, limit)
		if err != nil {
			return forecastReport{}, err
		}
		if limit == selected {
			out.Days = rows
		}
		out.Scenarios = append(out.Scenarios, summary)
		// Prefer the most starts with no scheduled work or eligible starts
		// left at the end of any study session. Ties prefer the smaller cap.
		// A plan with no study time or cards cannot demonstrate capacity.
		if out.Now.Unseen > 0 && summary.Fits && summary.Answers > 0 && summary.Introduced > bestStarts {
			candidate := limit
			out.Best = &candidate
			bestStarts = summary.Introduced
		}
	}
	return out, nil
}

func (a *app) forecast(ctx context.Context, raw json.RawMessage) (string, error) {
	opt, err := parseForecast(raw)
	if err != nil {
		return "", err
	}
	snapshot, err := a.forecastSnapshot(ctx)
	if err != nil {
		return "", err
	}
	result, err := projectWorkload(ctx, snapshot, opt)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(result)
	if err != nil {
		return "", errForecastCards
	}
	return string(data), nil
}
