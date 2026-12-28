package main

import (
	"cmp"
	"slices"
	"time"
)

type seriesCounts struct {
	Entries      int   `json:"entries"`
	Played       int   `json:"played"`
	Started      int   `json:"in_progress"`
	Unstarted    int   `json:"not_started"`
	Combined     int   `json:"combined_entries"`
	Unknown      int   `json:"unknown_progress"`
	Unmeasured   int   `json:"unfinished_without_runtime"`
	Ambiguous    int   `json:"overlapping_entries"`
	KnownSeconds int64 `json:"known_remaining_seconds"`
	ticks        int64
}

type seasonCounts struct {
	Season int `json:"season"`
	seriesCounts
}

type episodePosition struct {
	Season   int    `json:"season"`
	Number   int    `json:"episode"`
	Through  int    `json:"through_episode,omitempty"`
	Title    string `json:"title,omitempty"`
	State    string `json:"state"`
	Position int64  `json:"resume_seconds,omitempty"`
	Seconds  *int64 `json:"remaining_seconds,omitempty"`
}

type sequenceIssue struct {
	Kind    string `json:"kind"`
	Season  int    `json:"season"`
	From    int    `json:"from"`
	Through int    `json:"through"`
}

type viewingWindow struct {
	Minutes      int               `json:"budget_minutes"`
	BreakMinutes int               `json:"break_minutes"`
	Items        []episodePosition `json:"finish_in_order"`
	Breaks       int64             `json:"break_seconds"`
	UsedSeconds  int64             `json:"used_seconds"`
	FreeSeconds  int64             `json:"unused_seconds"`
	Stop         string            `json:"stop_reason"`
	Next         *episodePosition  `json:"next_entry,omitempty"`
	ExtraSeconds int64             `json:"more_seconds_needed,omitempty"`
}

type seriesReport struct {
	Season        *int             `json:"season_filter,omitempty"`
	Specials      int              `json:"specials_excluded"`
	Unplaced      int              `json:"unnumbered_entries"`
	Incomplete    bool             `json:"incomplete"`
	Issues        int              `json:"numbering_issues"`
	Examples      []sequenceIssue  `json:"numbering_examples,omitempty"`
	Total         seriesCounts     `json:"totals"`
	Seasons       []seasonCounts   `json:"seasons"`
	First         *episodePosition `json:"first_unfinished,omitempty"`
	Resume        *episodePosition `json:"recent_resume,omitempty"`
	UnclearResume bool             `json:"resume_order_unknown"`
	Plan          *viewingWindow   `json:"viewing_window,omitempty"`
}

func ceilSeconds(ticks int64) int64 { return (ticks + seriesSecond - 1) / seriesSecond }

func (e progressRecord) describe() episodePosition {
	entry := episodePosition{
		Season: e.season, Number: e.number, State: e.state, Title: e.title, Position: e.position / seriesSecond,
	}
	if e.last > e.number {
		entry.Through = e.last
	}
	if e.state != "unknown" && e.state != "played" && e.runtime > 0 {
		remaining := ceilSeconds(e.runtime - e.position)
		entry.Seconds = &remaining
	}
	return entry
}

func (c *seriesCounts) add(e progressRecord, overlap bool) {
	c.Entries++
	if e.last > e.number {
		c.Combined++
	}
	if overlap {
		c.Ambiguous++
	}
	switch e.state {
	case "played":
		c.Played++
		return
	case "in_progress":
		c.Started++
	case "not_started":
		c.Unstarted++
	default:
		c.Unknown++
		return
	}
	if e.runtime == 0 {
		c.Unmeasured++
		return
	}
	if !overlap {
		c.ticks += e.runtime - e.position
		c.KnownSeconds = ceilSeconds(c.ticks)
	}
}

type episodeStep struct {
	entry progressRecord
	stop  string
}

func (r *seriesReport) gap(kind string, season, from, to int) episodeStep {
	r.Issues++
	if len(r.Examples) < 12 {
		r.Examples = append(r.Examples, sequenceIssue{Kind: kind, Season: season, From: from, Through: to})
	}
	return episodeStep{stop: kind}
}

// Consider an entire cluster of overlapping ranges before counting its
// runtime or offering a next episode. Two versions of the same numbered
// episode cannot be treated as two successive installments.
func (r *seriesReport) seasonSteps(season int, entries []progressRecord) ([]episodeStep, seasonCounts) {
	summary := seasonCounts{Season: season}
	var steps []episodeStep
	numbered := entries[:0]
	for _, e := range entries {
		if e.number == 0 {
			r.Unplaced++
			summary.add(e, false)
			r.Total.add(e, false)
		} else {
			numbered = append(numbered, e)
		}
	}
	slices.SortFunc(numbered, func(a, b progressRecord) int {
		return cmp.Or(cmp.Compare(a.number, b.number), cmp.Compare(a.last, b.last))
	})
	expected := 1
	for i := 0; i < len(numbered); {
		first := numbered[i]
		if first.number > expected {
			steps = append(steps, r.gap("episode_gap", season, expected, first.number-1))
		}
		end := first.last
		next := i + 1
		for next < len(numbered) && numbered[next].number <= end {
			end = max(end, numbered[next].last)
			next++
		}
		ambiguous := next > i+1
		if ambiguous {
			steps = append(steps, r.gap("overlapping_numbers", season, first.number, end))
		} else {
			steps = append(steps, episodeStep{entry: first})
		}
		for _, record := range numbered[i:next] {
			summary.add(record, ambiguous)
			r.Total.add(record, ambiguous)
		}
		expected = end + 1
		i = next
	}
	return steps, summary
}

func (r *seriesReport) sequence(records []progressRecord) ([]episodeStep, error) {
	groups := map[int][]progressRecord{}
	var seasons []int
	for _, e := range records {
		if e.season == 0 && (r.Season == nil || *r.Season != 0) {
			r.Specials++
			continue
		}
		if e.season < 0 {
			r.Unplaced++
			r.Total.add(e, false)
			continue
		}
		if _, known := groups[e.season]; !known {
			if len(seasons) == maxSeasonRows {
				return nil, errSeriesLimit
			}
			seasons = append(seasons, e.season)
		}
		groups[e.season] = append(groups[e.season], e)
	}
	slices.Sort(seasons)
	var steps []episodeStep
	expected := 1
	for _, season := range seasons {
		if r.Season == nil && season > expected {
			steps = append(steps, r.gap("season_gap", 0, expected, season-1))
		}
		rows, summary := r.seasonSteps(season, groups[season])
		r.Seasons = append(r.Seasons, summary)
		steps = append(steps, rows...)
		expected = season + 1
	}
	r.Incomplete = r.Unplaced > 0 || r.Issues > 0 || r.Total.Unknown > 0 || r.Total.Unmeasured > 0
	return steps, nil
}

// A recent bookmark and the earliest unfinished episode answer different
// questions. Avoid picking a winner when the available dates cannot
// establish a unique most recent position.
func (r *seriesReport) progress(steps []episodeStep) {
	var resume *episodePosition
	var latest time.Time
	started := 0
	undated, tie := false, false
	ordered := r.Unplaced == 0
	for _, step := range steps {
		e := step.entry
		if step.stop != "" || e.state == "unknown" {
			ordered = false
			continue
		}
		if e.state == "played" {
			continue
		}
		if ordered && r.First == nil {
			item := e.describe()
			r.First = &item
		}
		if e.state != "in_progress" {
			continue
		}
		started++
		if e.playedAt.IsZero() {
			undated = true
		}
		if resume == nil || e.playedAt.After(latest) {
			entry := e.describe()
			resume = &entry
			latest = e.playedAt
			tie = false
		} else if e.playedAt.Equal(latest) {
			tie = true
		}
	}
	r.UnclearResume = started != r.Total.Started || started > 1 && (undated || tie)
	if !r.UnclearResume {
		r.Resume = resume
	}
}

func (r *seriesReport) viewingPlan(steps []episodeStep, budget, rest int) *viewingWindow {
	plan := &viewingWindow{Minutes: budget, BreakMinutes: rest, Items: []episodePosition{}, FreeSeconds: int64(budget) * 60}
	if r.Unplaced != 0 {
		plan.Stop = "unnumbered_entries"
		return plan
	}
	if len(steps) == 0 {
		plan.Stop = "no_visible_entries"
		return plan
	}
	var used int64
	limit := int64(budget) * seriesMinute
	for _, step := range steps {
		if step.stop != "" {
			plan.Stop = step.stop
			return plan
		}
		e := step.entry
		if e.state == "played" {
			continue
		}
		item := e.describe()
		if e.state == "unknown" {
			plan.Stop = "unknown_progress"
			plan.Next = &item
			return plan
		}
		if e.runtime == 0 {
			plan.Stop = "unknown_runtime"
			plan.Next = &item
			return plan
		}
		if len(plan.Items) == maxWatchItems {
			plan.Stop = "entry_limit"
			plan.Next = &item
			return plan
		}
		var gap int64
		if len(plan.Items) != 0 {
			gap = int64(rest) * seriesMinute
		}
		cost := gap + e.runtime - e.position
		if used+cost > limit {
			plan.Stop = "budget"
			plan.Next = &item
			plan.ExtraSeconds = ceilSeconds(used + cost - limit)
			return plan
		}
		plan.Items = append(plan.Items, item)
		used += cost
		plan.Breaks += gap / seriesSecond
		plan.UsedSeconds = ceilSeconds(used)
		plan.FreeSeconds = int64(budget)*60 - plan.UsedSeconds
	}
	plan.Stop = "end_of_visible_list"
	if len(plan.Items) == 0 {
		plan.Stop = "all_visible_played"
	}
	return plan
}

func summarizeSeries(records []progressRecord, q seriesQuery) (seriesReport, error) {
	r := seriesReport{Season: q.Season, Seasons: []seasonCounts{}}
	steps, err := r.sequence(records)
	if err != nil {
		return seriesReport{}, err
	}
	r.progress(steps)
	if q.Minutes != nil {
		r.Plan = r.viewingPlan(steps, *q.Minutes, q.Break)
	}
	return r, nil
}
