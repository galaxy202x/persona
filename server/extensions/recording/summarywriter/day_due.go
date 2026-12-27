package summarywriter

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// When a day's recap is written and told (docs/assistant/day-recap.md "When a recap is due", "The push"). While the day
// is recorded only its finished hours are read, once each.
const (
	recapBefore  = 30 * time.Minute // the recap time is this long before the evening routine's
	recapEvening = 21*time.Hour + 30*time.Minute
	recapCutoff  = 6 * time.Hour    // after its day ended, a recording not complete gets its final recap
	recapQuiet   = 30 * time.Minute // once no upload came for this long

	dayPushGiveUp = 24 * time.Hour // after it became due, a notice not taken by all is given up
	dayPushBudget = time.Minute    // what a round spends on notices: the rest wait for the next one

	dueAsked, dueEvening, dueComplete, dueCutoff = "asked", "evening", "complete", "cutoff"
)

// dayBounds is the start of day (YYYY-MM-DD) in zone and of the day after. A midnight a clock change skips starts the
// day at the first moment there is.
func dayBounds(day string, zone *time.Location) (start, next time.Time, ok bool) {
	d, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	at := func(d time.Time) time.Time {
		t := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, zone)
		if t.Day() != d.Day() {
			if _, end := t.ZoneBounds(); !end.IsZero() {
				return end.In(zone)
			}
		}
		return t
	}
	return at(d), at(d.AddDate(0, 0, 1)), true
}

// recapTime is the recap time of the owner's day.
func recapTime(o Owner, day string) time.Time {
	evening := recapEvening
	if at, err := time.Parse("15:04", o.Evening); err == nil {
		evening = time.Duration(at.Hour())*time.Hour + time.Duration(at.Minute())*time.Minute
	}
	d, err := time.ParseInLocation(time.DateOnly, day, o.Zone)
	if err != nil {
		return time.Time{}
	}
	return time.Date(d.Year(), d.Month(), d.Day(), int(evening/time.Hour), int(evening/time.Minute)%60, 0, 0, o.Zone).Add(-recapBefore)
}

// dayCutoff is when day recording m gets its final recap without being complete.
func (s *Service) dayCutoff(m *Meta) time.Time {
	if _, end, ok := dayBounds(m.Day, s.zoneFor(m)); ok {
		return end.Add(recapCutoff)
	}
	return m.StartedAt.Add(24*time.Hour + recapCutoff)
}

// recordedWithin: what m holds as of now overlaps from–to. A day still being recorded reaches now, at most its midnight.
func (s *Service) recordedWithin(m *Meta, now, from, to time.Time) bool {
	end := s.daySpanEnd(m, now)
	return m.StartedAt.Before(to) && (end.After(from) || !m.StartedAt.Before(from))
}

// daySpanEnd is until when day recording m has recorded, as of now.
func (s *Service) daySpanEnd(m *Meta, now time.Time) time.Time {
	end := m.StartedAt.Add(time.Duration(coverageTo(m) * float64(time.Second)))
	switch {
	case !m.EndedAt.IsZero():
		end = latest(end, m.EndedAt)
	case !m.Complete:
		if _, midnight, ok := dayBounds(m.Day, s.zoneFor(m)); ok {
			if now.Before(midnight) {
				midnight = now
			}
			end = latest(end, midnight)
		}
	}
	return end
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// lastUploads is when each recording's last upload came. The host moves a record's updated time at every save, the
// writer's own and those of a notice tried again among them, so it is kept as it was when the upload's text was first
// seen. A new process may take the last save for an upload, which puts the cutoff off by recapQuiet at most. The zero
// value is ready to use.
type lastUploads struct {
	mu   sync.Mutex
	seen map[kbdoc.DomainID]lastUpload
}

type lastUpload struct {
	text int64 // the recording's TextRev
	at   time.Time
}

func (l *lastUploads) last(m *Meta) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	id := kbdoc.DomainID(m.ID)
	if u, ok := l.seen[id]; ok && u.text == m.TextRev {
		return u.at
	}
	if l.seen == nil {
		l.seen = map[kbdoc.DomainID]lastUpload{}
	}
	l.seen[id] = lastUpload{m.TextRev, m.Updated}
	return m.Updated
}

func (l *lastUploads) only(there []kbdoc.DomainID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	maps.DeleteFunc(l.seen, func(id kbdoc.DomainID, _ lastUpload) bool { return !slices.Contains(there, id) })
}

// dayPush is what the other recordings of a day say of its one notice.
type dayPush struct{ pushed, waits, recapped bool }

func dayPushOf(days []dueItem, id kbdoc.DomainID, day string) dayPush {
	var p dayPush
	for _, d := range days {
		if d.id != id && d.m.Day == day {
			p.pushed = p.pushed || d.m.RecapPush || d.m.RecapPushed
			p.waits = p.waits || d.m.RecapWait
			p.recapped = p.recapped || d.m.RecapVersion > 0
		}
	}
	return p
}

// recapsArmed makes due on m what became due by now, each once; false when nothing did.
func (s *Service) recapsArmed(m *Meta, now time.Time, others dayPush) bool {
	o, armed := s.owner(), false
	today := now.In(o.Zone).Format(time.DateOnly)
	from, to, _ := dayBounds(today, o.Zone)
	if m.RecapEvening != today && !now.Before(recapTime(o, today)) && s.recordedWithin(m, now, from, to) {
		m.RecapEvening, armed = today, true
		if m.Chars > 0 && (m.RecapVersion == 0 || m.RecapText < m.TextRev) {
			armRecap(m, dueEvening, now)
		}
		// The day's notice, after what else is due now: from a recap that is ready at once, else with the day's first one.
		defer func() {
			switch {
			case m.RecapPush || m.RecapPushed || others.pushed:
			case m.RecapState == stateReady:
				pushDue(m, now)
			default:
				m.RecapWait = true
			}
		}()
	}
	if m.Chars == 0 {
		return armed // no text when a recap comes due: no recap
	}
	switch {
	case m.Complete && !m.RecapComplete:
		// One that has its final recap of all the text got it from a version that did not keep this mark.
		has := m.RecapFinal && m.RecapDue == nil && m.RecapText >= m.TextRev
		if m.RecapComplete, armed = true, true; !has {
			armRecap(m, dueComplete, now)
		}
	case !m.Complete && !m.RecapCutoff && !now.Before(s.dayCutoff(m)) && !now.Before(s.uploads.last(m).Add(recapQuiet)):
		m.RecapCutoff, armed = true, true
		armRecap(m, dueCutoff, now)
	}
	return armed
}

func armRecap(m *Meta, reason string, now time.Time) {
	m.RecapTargets++
	m.RecapDue = &RecapTarget{N: m.RecapTargets, Reason: reason, Base: m.Base, Revision: m.Revision, To: coverageTo(m), At: now.UTC()}
	planRecap(m)
}

// pushDue has the day's notice sent from now on, taken by none yet.
func pushDue(m *Meta, now time.Time) {
	m.RecapPush, m.RecapWait, m.RecapPushSince = true, false, now.UTC()
	m.RecapPushTries, m.RecapPushAt, m.RecapPushTook = 0, time.Time{}, nil
}

// pushWithRecap marks the day's notice due with m's new recap, written for target. One asked for before the recap time
// never has it told; a final recap of a day that had none does.
func (s *Service) pushWithRecap(m *Meta, target *RecapTarget, final bool, now time.Time, others dayPush) {
	if m.RecapPush || m.RecapPushed || target.Reason == dueAsked && now.Before(recapTime(s.owner(), m.Day)) {
		return
	}
	switch {
	case others.pushed:
		m.RecapWait = false
	case m.RecapWait || others.waits, !target.Silent && final && m.RecapVersion == 0 && !others.recapped:
		pushDue(m, now)
	}
}

// dayMetas are the all-day recordings among ids as they are stored now, trimmed ones left out.
func dayMetas(items []dueItem) []dueItem {
	return slices.DeleteFunc(slices.Clone(items), func(d dueItem) bool { return d.m.Kind != KindDay || d.m.Trimmed() })
}
