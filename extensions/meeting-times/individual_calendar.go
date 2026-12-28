package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

func (r *individualReport) prepare(tool string, q individualRequest, now time.Time) error {
	if len(r.Sessions) > 0 {
		// Include the complete assignment and original schedules. Passing
		// an unchosen start on the grid need not invalidate the proposal.
		raw, err := json.Marshal([]any{"meeting-times-individual-v1", q.individualRules, r.Sessions})
		if err != nil {
			return errScope
		}
		digest := sha256.Sum256(raw)
		r.Preview = hex.EncodeToString(digest[:])
	}
	if tool != individualCalendarTool {
		return nil
	}
	if r.Preview == "" || q.Preview != r.Preview {
		return errIndividualSelection
	}
	titles := make(map[int]string, len(q.Selected))
	for _, entry := range q.Selected {
		titles[entry.Guest] = entry.Title
	}
	events := make([]calendarEvent, 0, len(q.Selected))
	// Fixing an already planned time changes the selection constraints
	// but the same occurrence in the same schedule keeps its calendar UID.
	eventRules := q.individualRules
	eventRules.Fixed = nil
	var exported []int
	for _, meeting := range r.Sessions {
		title, chosen := titles[meeting.Guest]
		if !chosen {
			continue
		}
		if meeting.Start.Before(now) {
			return errIndividualSelection
		}
		// An event keeps its ID when the owner exports a subset or
		// gives it a different title.
		raw, err := json.Marshal([]any{"meeting-times-interview-v1", eventRules, meeting.Guest, meeting.Start, meeting.End})
		if err != nil {
			return errScope
		}
		sum := sha256.Sum256(raw)
		events = append(events, calendarEvent{
			id: hex.EncodeToString(sum[:16]), title: title, start: meeting.Start, end: meeting.End,
		})
		exported = append(exported, meeting.Guest)
	}
	if len(events) == 0 || len(events) != len(q.Selected) {
		return errIndividualSelection
	}
	r.Exported = exported
	r.Calendar = calendarEvents(events, "", now)
	return nil
}
