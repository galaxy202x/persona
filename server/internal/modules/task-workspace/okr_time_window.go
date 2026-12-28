package taskworkspace

import (
	"time"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

var okrTimedWindows = []struct {
	name     string
	duration time.Duration
}{
	{name: "24h", duration: 24 * time.Hour},
	{name: "7d", duration: 7 * 24 * time.Hour},
	{name: "30d", duration: 30 * 24 * time.Hour},
}

// okrLatestMeasuredAt returns the newest real measurement time in the series' comparable environment. Suspect and
// invalid observations are excluded: they cannot serve as the last valid reading. Reconciliation time is never used.
func okrLatestMeasuredAt(series okrwire.MetricSeries, observations []okrwire.Observation) time.Time {
	var latest time.Time
	for _, observation := range observations {
		if observation.SeriesID != "" && observation.SeriesID != series.ID {
			continue
		}
		if observation.EnvFingerprint != series.EnvFingerprint {
			continue
		}
		if observation.Quality == okrwire.QualitySuspect || observation.Quality == okrwire.QualityInvalid {
			continue
		}
		if observation.MeasuredAt.After(latest) {
			latest = observation.MeasuredAt
		}
	}
	return latest
}

func okrStaleAfter(series okrwire.MetricSeries) time.Duration {
	if series.StaleAfter > 0 {
		return series.StaleAfter
	}
	if series.ExpectedCadence > 0 {
		return 2 * series.ExpectedCadence
	}
	return okrwire.DefaultStaleAfter
}

// okrApplyFreshness derives the shared freshness and collection states from the latest real observation and the
// collection permission. An expired collector is offline even when the measured budget is still within limits.
func okrApplyFreshness(state *okrwire.SeriesState, authorized bool, now time.Time) {
	threshold := okrStaleAfter(state.Series)
	switch {
	case state.LastMeasuredAt.IsZero():
		state.FreshnessState = okrwire.FreshnessMissing
	case now.Sub(state.LastMeasuredAt) > threshold:
		state.FreshnessState = okrwire.FreshnessStale
	default:
		state.FreshnessState = okrwire.FreshnessFresh
	}

	switch {
	case !authorized:
		state.CollectionState = okrwire.CollectionUnauthorized
	case state.FreshnessState == okrwire.FreshnessStale:
		state.CollectionState = okrwire.CollectionOffline
	case state.LastMeasuredAt.IsZero():
		if state.Series.StaleAfter > 0 || state.Series.ExpectedCadence > 0 {
			state.CollectionState = okrwire.CollectionOffline
		} else {
			state.CollectionState = okrwire.CollectionUnconfigured
		}
	default:
		state.CollectionState = okrwire.CollectionActive
	}
}

// okrWindowSummaries aggregates the complete reconciled ledger, not the capped recent_entries list. Timed windows
// use each interval's ending measurement time. If any interval lacks that timestamp, timed windows are explicitly
// unavailable rather than presenting an event-count tail as a time range.
func okrWindowSummaries(entries []okrwire.TrendEntry, lastMeasuredAt time.Time, now time.Time) (bool, []okrwire.WindowSummary) {
	hasTimestamps := !lastMeasuredAt.IsZero()
	for _, entry := range entries {
		if entry.ToMeasuredAt.IsZero() {
			hasTimestamps = false
			break
		}
	}

	summaries := make([]okrwire.WindowSummary, 0, len(okrTimedWindows)+1)
	for _, candidate := range okrTimedWindows {
		summary := okrwire.WindowSummary{
			Window:        candidate.name,
			Available:     hasTimestamps,
			HasTimestamps: hasTimestamps,
		}
		if hasTimestamps {
			cutoff := now.Add(-candidate.duration)
			okrAccumulateWindow(&summary, entries, func(entry okrwire.TrendEntry) bool {
				return !entry.ToMeasuredAt.Before(cutoff)
			})
		}
		summaries = append(summaries, summary)
	}
	all := okrwire.WindowSummary{Window: "all", Available: true, HasTimestamps: hasTimestamps}
	okrAccumulateWindow(&all, entries, func(okrwire.TrendEntry) bool { return true })
	summaries = append(summaries, all)
	return hasTimestamps, summaries
}

func okrAccumulateWindow(summary *okrwire.WindowSummary, entries []okrwire.TrendEntry, include func(okrwire.TrendEntry) bool) {
	for _, entry := range entries {
		if !include(entry) {
			continue
		}
		summary.NetChange += entry.Delta
		summary.EventCount++
	}
}
