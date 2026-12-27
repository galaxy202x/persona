package docwriter

import "time"

// The rules of the host's recordingwire/rules.go that decide when minutes are made, when a meeting's audio has served
// and when a recording is matched to the calendar. The extension cannot import that package, so they are repeated here;
// recording_final_text_test.go and recording_calendar_test.go in server/internal/modules/all hold both to the same
// answers.
const (
	minutesHubWait     = 45 * time.Minute // MinutesHubWait
	minutesMinCalendar = 5 * 60           // MinutesMinCalendar, seconds
	calendarAhead      = 15 * time.Minute // CalendarAhead
	matchImportWait    = 24 * time.Hour   // how long after its end a recording is looked at for a meeting imported later

	// MatchVersion (MatchVersionSpanOverlap) marks a recording to match to the calendar: one uploaded since the
	// extension matches, or whose minutes were asked for since. One an earlier version stored has no mark and is left
	// alone.
	MatchVersion = 1
)

// CalendarDue says what m still needs of the calendar (recordingwire.ClassifyMatchCandidates): due, its revision is
// not matched yet; late, it is, and a meeting imported since may still be linked.
func CalendarDue(m *Meta, now time.Time) (due, late bool) {
	if m.MatchVersion != MatchVersion || !hasClock(m) || !m.Complete || m.Trimmed() || m.Kind == KindDay {
		return false, false
	}
	if m.MatchedRev < m.Revision {
		return true, false
	}
	return false, m.ImportedMeeting == nil && now.Sub(RecordingEnd(m)) < matchImportWait
}

// MatchWindow is when a calendar entry without an end starts that can be the meeting m recorded
// (recordingwire.MatchWindow).
func MatchWindow(m *Meta) (from, to time.Time) {
	return m.StartedAt.Add(-calendarAhead), RecordingEnd(m)
}

// IsMeetingWithin: m is a meeting, recorded at some time from from to to.
func IsMeetingWithin(m *Meta, from, to time.Time) bool {
	return GetsMinutes(m) && hasClock(m) && !m.StartedAt.After(to) && RecordingEnd(m).After(from)
}

func hasClock(m *Meta) bool { return !m.StartedAt.IsZero() && dateOnly(m) == "" }

// RecordingEnd is when m ended: ended_at, else its start plus what was recorded, at least a minute
// (recordingwire.RecordingEnd).
func RecordingEnd(m *Meta) time.Time {
	end := m.StartedAt.Add(time.Duration(m.Duration * float64(time.Second)))
	if m.EndedAt.After(end) {
		end = m.EndedAt
	}
	if least := m.StartedAt.Add(time.Minute); end.Before(least) {
		end = least
	}
	return end
}

// GetsMinutes: m gets minutes without being asked about it again (recordingwire.GetsMinutes). A recording that only
// overlaps a calendar item counts as a meeting from five minutes on.
func GetsMinutes(m *Meta) bool {
	if m.Kind == KindDay {
		return false
	}
	return m.Kind == KindMeeting || m.MinutesAsked || m.Meeting != nil && m.Duration >= minutesMinCalendar
}

// MinutesHeld: the minutes of st wait for its final transcript (recordingwire.TranscriptionHolds).
func MinutesHeld(st *RecordingState, now time.Time) bool {
	t := st.Transcription
	return t.hub() && !t.done() && !t.CompleteAt.IsZero() && now.Before(t.CompleteAt.Add(minutesHubWait))
}

// AudioDue: the final pass of st ended and no more minutes come of its transcript (they are written, they failed, or
// it gets none), so the hub's audio is to go. Never before the pass ended.
func AudioDue(st *RecordingState) bool {
	m, t := st.Meta, st.Transcription
	if !t.hub() || !t.done() || !t.AudioGoneAt.IsZero() || m.Trimmed() {
		return false
	}
	return !m.Complete || !GetsMinutes(m) || m.Chars == 0 || m.MinutesState == minutesFailed ||
		m.MinutesState == minutesReady && m.MinutesRev >= m.Revision
}
