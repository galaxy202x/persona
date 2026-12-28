package travel

import "time"

type delayTail struct {
	id  string
	end time.Time
}

func (tail *delayTail) include(id string, at time.Time) {
	if tail.id == "" || at.After(tail.end) {
		tail.id, tail.end = id, at
	}
}

func gapMinutes(start, finish time.Time) int64 { return (start.Unix() - finish.Unix()) / 60 }

func delayedInstant(at time.Time, minutes int) (time.Time, error) {
	value := at.Add(time.Duration(minutes) * time.Minute)
	_, offset := value.Zone()
	if value.Year() < 1 || value.Year() > 9999 || value.UTC().Year() < 1 || value.UTC().Year() > 9999 || offset%60 != 0 {
		return time.Time{}, ErrDelay
	}
	return value, nil
}

func (s delaySequence) change(q DelayRequest, index int, original, projected delayTail) (DelayEffect, error) {
	stop := s.stops[index]
	row := DelayEffect{
		ID: stop.ID, Title: stop.Title, StartZone: stop.StartZone, EndZone: stop.EndZone,
		Before: DelayInterval{stop.Start, stop.End}, Limit: s.limits[stop.ID], Linked: s.linked[stop.ID],
	}
	if index == s.source {
		row.Late = q.Minutes
		if q.Mode == "whole" {
			row.Pushed = q.Minutes
		}
	} else if row.Limit > 0 {
		// Move only enough to recover delay-induced pressure. A preexisting
		// short transfer is not permission to fix unrelated plans.
		before := gapMinutes(stop.Start, original.end)
		now := gapMinutes(stop.Start, projected.end)
		required := min(int64(s.report.Buffer), before) - now
		row.Pushed = int(min(int64(row.Limit), max(0, required)))
		row.Late = row.Pushed
	}
	var err error
	row.After.Start, err = delayedInstant(stop.Start, row.Pushed)
	if err != nil {
		return DelayEffect{}, err
	}
	row.After.End, err = delayedInstant(stop.End, row.Late)
	if err != nil {
		return DelayEffect{}, err
	}
	row.Outside = s.report.outsideInterval(row.After.Start, row.After.End)
	if original.id != "" {
		before := gapMinutes(stop.Start, original.end)
		after := gapMinutes(row.After.Start, projected.end)
		buffer := int64(s.report.Buffer)
		link := &DelayTransfer{
			BeforeID: original.id, AfterID: projected.id, Before: before, After: after,
			OriginalShort: max(0, buffer-before), Short: max(0, buffer-after), Spare: max(0, after-buffer),
		}
		link.Worse = link.Short > link.OriginalShort
		row.Transfer = link
	}
	return row, nil
}

func (s delaySequence) project(q DelayRequest) (DelayReport, error) {
	trip := s.report
	out := DelayReport{
		TripID: trip.ID, Mode: q.Mode, Minutes: q.Minutes, Buffer: trip.Buffer,
		Parallel: s.parallel, Incomplete: s.unknown, Existing: trip.Totals.Overlaps + trip.Totals.Tight,
		Headroom: s.headroom(), Blocks: []string{},
	}
	var original, projected delayTail
	for i, stop := range s.stops {
		if i < s.source {
			original.include(stop.ID, stop.End)
			projected = original
			continue
		}
		effect, err := s.change(q, i, original, projected)
		if err != nil {
			return DelayReport{}, err
		}
		effect.Conditional = out.NewRisks > 0
		if effect.Transfer != nil && effect.Transfer.Worse {
			out.NewRisks++
			if out.FirstRisk == "" {
				out.FirstRisk = stop.ID
			}
		}
		if effect.Late > 0 {
			out.Moved++
			if effect.Linked {
				out.LinkedChanges++
			}
		}
		if effect.Outside {
			out.Outside++
		}
		if len(out.Effects) < maxDelayRows {
			out.Effects = append(out.Effects, effect)
		} else {
			out.Omitted++
		}
		original.include(stop.ID, stop.End)
		projected.include(stop.ID, effect.After.End)
		if original.end.Equal(projected.end) {
			// A fixed stop may absorb the timeline even though a transfer
			// was missed. Never present that as a successful recovery.
			if out.NewRisks == 0 && out.Existing == 0 && out.Incomplete == 0 {
				out.RecoveredAt = stop.ID
			}
			break
		}
	}
	if _, ok := civil(trip.Start); !ok {
		out.Blocks = append(out.Blocks, "missing_trip_start")
	}
	if _, ok := civil(trip.End); !ok {
		out.Blocks = append(out.Blocks, "missing_trip_end")
	}
	if out.Incomplete > 0 {
		out.Blocks = append(out.Blocks, "unknown_times")
	}
	if out.Existing > 0 {
		out.Blocks = append(out.Blocks, "existing_connections")
	}
	if out.NewRisks > 0 {
		out.Blocks = append(out.Blocks, "unresolved_connections")
	}
	if trip.Totals.Outside > 0 || out.Outside > 0 {
		out.Blocks = append(out.Blocks, "outside_trip")
	}
	if out.LinkedChanges > 0 {
		out.Blocks = append(out.Blocks, "linked_booking")
	}
	if out.Omitted > 0 {
		out.Blocks = append(out.Blocks, "incomplete_review")
	}
	return out, nil
}
