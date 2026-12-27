package meetingbook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

type calendarTestCore map[recordingwire.CalendarKind][]recordingwire.CalendarItem

func (c calendarTestCore) CalendarItems(kind recordingwire.CalendarKind) []recordingwire.CalendarItem {
	return c[kind]
}

func TestRecordingCalendarListsWhatOverlapsTheSpan(t *testing.T) {
	from := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	item := func(id string, at, end time.Duration) recordingwire.CalendarItem {
		it := recordingwire.CalendarItem{ID: recordingwire.ItemID(id), Title: id, At: from.Add(at)}
		if end != 0 {
			it.EndAt = from.Add(end)
		}
		return it
	}
	folded := item("again", 2*time.Minute, 0)
	folded.Folded = true
	core := calendarTestCore{
		recordingwire.CalendarEvents: {item("over", -time.Hour, 0), item("ended", -time.Hour, 0-time.Second), item("running", -time.Hour, time.Second),
			item("first", 0, 0), item("last", time.Hour-time.Second, 0), item("next", time.Hour, 0), {ID: "undated", Title: "undated"}},
		recordingwire.CalendarMeetings: {item("call", time.Minute, 0), folded},
	}
	call := func(core any, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		NewSessionHandler(nil, func(context.Context) (any, error) { return core, nil }).
			ServeHTTP(w, httptest.NewRequest(http.MethodPost, RecordingSessionPrefix+"calendar", strings.NewReader(body)))
		return w
	}
	const span = `{"from":"2026-12-01T09:00:00Z","to":"2026-12-01T10:00:00Z"}`
	want := `{"entries":[{"kind":"events","id":"running","title":"running","at":"2026-12-01T08:00:00Z","end_at":"2026-12-01T09:00:01Z"},` +
		`{"kind":"events","id":"first","title":"first","at":"2026-12-01T09:00:00Z"},{"kind":"events","id":"last","title":"last","at":"2026-12-01T09:59:59Z"},` +
		`{"kind":"meetings","id":"call","title":"call","at":"2026-12-01T09:01:00Z"},{"kind":"meetings","id":"again","title":"again","at":"2026-12-01T09:02:00Z","folded":true}]}`
	if w := call(core, span); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != want {
		t.Errorf("listed %d %s\nwant %s", w.Code, w.Body, want)
	}
	if w := call(calendarTestCore{}, span); strings.TrimSpace(w.Body.String()) != `{"entries":[]}` {
		t.Errorf("an empty calendar: %s", w.Body)
	}
	if w := call(core, `{"from":"2026-12-01T09:00:00Z","to":"2026-12-01T09:00:00Z"}`); w.Code != http.StatusBadRequest {
		t.Errorf("an empty span: %d", w.Code)
	}
	if w := call(struct{}{}, span); w.Code != http.StatusServiceUnavailable {
		t.Errorf("a store without a calendar: %d", w.Code)
	}
}
