package docwriter

import (
	"strings"
	"time"
)

// Name-source vocabulary, mirroring recordingwire.NamedBy* (the values are
// part of the historical name derivation, not persisted themselves).
const (
	nameByRename   = "renamed"
	nameByTitle    = "title"
	nameByCalendar = "calendar"
	nameByModel    = "model"
)

// WithLanguageFrom sets the owner's language, in which a new recording that nobody named is named.
func WithLanguageFrom(language func() string) Option {
	return func(s *Service) { s.languageFrom = language }
}

// name is what m is called now (RecordingName).
func (s *Service) name(m *Meta) string {
	language := ""
	if s.languageFrom != nil {
		language = s.languageFrom()
	}
	return RecordingName(m, s.zoneFor(m), language)
}

// RecordingName derives meta.name with the exact legacy precedence of
// recordingwire.Recording.NameSource + the store's recordingName fallback:
// rename -> upload title (unless it is the calendar title) -> calendar/meeting
// title -> AI title -> the all-day label with its day -> a date-only
// meeting -> the start, in zone. The last two labels are in the owner's
// language; a recording that has one already (m.Name) keeps its words.
func RecordingName(m *Meta, zone *time.Location, language string) string {
	switch nameSource(m) {
	case nameByRename:
		return m.Renamed
	case nameByTitle:
		return m.Title
	case nameByCalendar:
		return calendarTitle(m)
	case nameByModel:
		return m.AITitle
	}
	labels := labelsOf(m.Name, language)
	if m.Kind == KindDay {
		return labels.day + m.Day
	}
	if d := dateOnly(m); d != "" {
		return d
	}
	return labels.start + m.StartedAt.In(zone).Format(startNameLayout)
}

const startNameLayout = "2006-01-02 15:04"

// nameLabels go before the day of an all-day recording and before the start of any other.
type nameLabels struct{ language, day, start string }

// defaultNames are the hub's own words, as its other names of a recording; the first are for a language there are none
// for.
var defaultNames = []nameLabels{
	{"zh", "全天录音 ", "录音 "},
	{"en", "Day · ", "Recording "},
	{"ja", "終日 · ", "録音 "},
}

// labelsOf are the labels name was made with, else language's.
func labelsOf(name, language string) nameLabels {
	for _, l := range defaultNames {
		if isDate(name, l.day, time.DateOnly) || isDate(name, l.start, startNameLayout) {
			return l
		}
	}
	for _, l := range defaultNames {
		if strings.HasPrefix(strings.ToLower(language), l.language) {
			return l
		}
	}
	return defaultNames[0]
}

func isDate(name, label, layout string) bool {
	at, ok := strings.CutPrefix(name, label)
	if !ok {
		return false
	}
	_, err := time.Parse(layout, at)
	return err == nil
}

// nameSource mirrors Recording.NameSource.
func nameSource(m *Meta) string {
	switch {
	case m.Renamed != "":
		return nameByRename
	case m.Title != "":
		if m.Calendar != nil && m.Calendar.Title == m.Title {
			return nameByCalendar
		}
		return nameByTitle
	case m.Kind == KindDay:
		return ""
	case calendarTitle(m) != "":
		return nameByCalendar
	case m.AITitle != "":
		return nameByModel
	}
	return ""
}

// calendarTitle mirrors Recording.CalendarTitle: the phone calendar hint,
// else the matched meeting reference's name.
func calendarTitle(m *Meta) string {
	if m.Calendar != nil && m.Calendar.Title != "" {
		return m.Calendar.Title
	}
	if m.Meeting != nil {
		return m.Meeting.Name
	}
	return ""
}

// dateOnly mirrors Recording.DateOnly: an imported, zero-duration meeting at
// exactly UTC midnight with no end carries a civil date without a clock.
func dateOnly(m *Meta) string {
	if m == nil || m.Writer == nil || m.Kind != KindMeeting || m.Duration != 0 ||
		m.StartedAt.IsZero() || !m.EndedAt.IsZero() && m.EndedAt.After(m.StartedAt) {
		return ""
	}
	at := m.StartedAt.UTC()
	if !at.Equal(at.Truncate(24 * time.Hour)) {
		return ""
	}
	return at.Format(time.DateOnly)
}
