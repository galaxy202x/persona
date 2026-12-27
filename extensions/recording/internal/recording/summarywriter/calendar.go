package summarywriter

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/kbport"
	matwire "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo/wire"
	minutesalgo "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/minutesalgo"
	recapalgo "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/recapalgo"
	"github.com/nwverse/persona/sdk/go/textfmt"
)

const (
	// matchWait is how long after its end a recording that overlaps nothing is looked at again: the calendar is
	// collected every half hour, and a call is listed once it was held.
	matchWait        = time.Hour
	recapMaxMeetings = 30

	kindEvents   matwire.MeetingRefKind = "events"
	kindMeetings matwire.MeetingRefKind = "meetings"
)

var errNoCalendar = errors.New("the host reads no calendar")

// calendarEntries are the knowledge base's events and imported meetings from from to to.
func (s *Service) calendarEntries(ctx context.Context, from, to time.Time) (events, meetings []kbport.CalendarEntry, err error) {
	st, ok := s.store.(kbport.CalendarReader)
	if !ok {
		return nil, nil, errNoCalendar
	}
	entries, err := st.CalendarEntries(ctx, from, to)
	for _, e := range entries {
		switch e.Kind {
		case kindEvents:
			events = append(events, e)
		case kindMeetings:
			meetings = append(meetings, e)
		}
	}
	return events, meetings, err
}

// matchCalendar links the recordings among recs that are due for it to the calendar, and updates their entry in recs.
// What fails is left to the next round: the minutes do not wait for it.
func (s *Service) matchCalendar(ctx context.Context, recs []dueItem, now time.Time) {
	var open []int
	var from, to time.Time
	for i, d := range recs {
		if due, late := docwriter.CalendarDue(d.m, now); !due && !late {
			continue
		}
		first, last := docwriter.MatchWindow(d.m)
		if len(open) == 0 || first.Before(from) {
			from = first
		}
		to = latest(to, last)
		open = append(open, i)
	}
	if len(open) == 0 {
		return
	}
	events, meetings, err := s.calendarEntries(ctx, from, to)
	for _, i := range open {
		link := func(m *Meta) bool {
			if err != nil {
				return giveUpMatch(m, now)
			}
			return s.linkCalendar(m, events, meetings, now)
		}
		if probe := *recs[i].m; !link(&probe) {
			continue
		}
		var saved *Meta
		if _, err := s.commitMeta(ctx, recs[i].id, func(cur *Meta) {
			link(cur)
			saved = cur
		}); err == nil {
			recs[i].m = saved
		}
	}
}

// giveUpMatch: the calendar cannot be read. Past the time an entry is waited for, m is matched to nothing new.
func giveUpMatch(m *Meta, now time.Time) bool {
	if due, _ := docwriter.CalendarDue(m, now); !due || now.Sub(docwriter.RecordingEnd(m)) < matchWait {
		return false
	}
	m.MatchedRev = m.Revision
	return true
}

// linkCalendar matches m to the calendar once per revision, and a matched one to a meeting imported later. False when
// m stays as it is.
func (s *Service) linkCalendar(m *Meta, events, meetings []kbport.CalendarEntry, now time.Time) bool {
	due, late := docwriter.CalendarDue(m, now)
	imported := pickEntry(m, meetings)
	if !due {
		if !late || imported == nil {
			return false
		}
		m.ImportedMeeting = linkEntry(m, imported)
		return true
	}
	it := pickEntry(m, events, meetings)
	if it == nil && m.Meeting == nil && now.Sub(docwriter.RecordingEnd(m)) < matchWait {
		return false
	}
	m.Items = slices.DeleteFunc(slices.Clone(m.Items), func(item string) bool {
		return m.Meeting != nil && item == itemOf(m.Meeting) || m.ImportedMeeting != nil && item == itemOf(m.ImportedMeeting)
	})
	m.Meeting, m.ImportedMeeting = linkEntry(m, it), linkEntry(m, imported)
	m.MatchedRev = m.Revision
	m.Name = s.nameOf(m)
	planMinutes(m)
	return true
}

func itemOf(r *matwire.MeetingRef) string { return string(r.Kind) + "/" + string(r.ID) }

// linkEntry lists e among m's items and returns the reference to it; nil for none.
func linkEntry(m *Meta, e *kbport.CalendarEntry) *matwire.MeetingRef {
	if e == nil {
		return nil
	}
	ref := &matwire.MeetingRef{Kind: e.Kind, ID: e.ID, Name: entryName(*e)}
	if item := itemOf(ref); !slices.Contains(m.Items, item) {
		m.Items = append(slices.Clone(m.Items), item)
	}
	return ref
}

func entryName(e kbport.CalendarEntry) string {
	return textfmt.Clip(strings.Join(strings.Fields(e.Title), " "), 200)
}

// pickEntry is the entry m recorded, of the first kind that has one (minutesalgo.MatchCalendar).
func pickEntry(m *Meta, kinds ...[]kbport.CalendarEntry) *kbport.CalendarEntry {
	from, to := docwriter.MatchWindow(m)
	items := make([][]minutesalgo.CalendarItem, len(kinds))
	for k, entries := range kinds {
		for _, e := range entries {
			items[k] = append(items[k], minutesalgo.CalendarItem{At: e.At, EndAt: e.EndAt, Title: e.Title})
		}
	}
	k, i := minutesalgo.MatchCalendar(minutesalgo.CalendarWindow{Start: m.StartedAt, From: from, To: to}, items...)
	if k < 0 {
		return nil
	}
	return &kinds[k][i]
}

// dayMeetings are the meetings known of day recording m's day, by start: the owner's meeting recordings while it
// recorded, then the imported meetings and the events that start on the day. What cannot be read is left out.
func (s *Service) dayMeetings(ctx context.Context, m *Meta, now time.Time) []recapalgo.Meeting {
	zone := s.zoneFor(m)
	out := []recapalgo.Meeting{}
	add := func(kind recapalgo.MeetingRefKind, id, name string, from, to time.Time) {
		if !to.IsZero() {
			to = to.In(zone)
		}
		out = append(out, recapalgo.Meeting{Ref: recapalgo.MeetingRef{Kind: kind, ID: recapalgo.RefID(id), Name: name}, From: from.In(zone), To: to})
	}
	ids, _ := s.listRecordingIDs(ctx)
	end := s.daySpanEnd(m, now)
	for _, id := range ids {
		if o, _, exists, err := s.loadMeta(ctx, id); err == nil && exists && docwriter.IsMeetingWithin(o, m.StartedAt, end) {
			add(recapalgo.RefRecording, string(id), o.Name, o.StartedAt, docwriter.RecordingEnd(o))
		}
	}
	if start, next, ok := dayBounds(m.Day, zone); ok {
		events, meetings, _ := s.calendarEntries(ctx, start, next)
		for _, e := range slices.Concat(meetings, events) {
			if name := entryName(e); name != "" && !e.Folded && !e.At.Before(start) && e.At.Before(next) {
				add(recapalgo.MeetingRefKind(e.Kind), string(e.ID), name, e.At, time.Time{})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b recapalgo.Meeting) int { return a.From.Compare(b.From) })
	return out[:min(len(out), recapMaxMeetings)]
}
