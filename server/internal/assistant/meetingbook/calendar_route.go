package meetingbook

import (
	"net/http"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type recordingCalendarRequest struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type recordingCalendarEntry struct {
	Kind   recordingwire.CalendarKind `json:"kind"`
	ID     recordingwire.ItemID       `json:"id"`
	Title  string                     `json:"title"`
	At     time.Time                  `json:"at"`
	EndAt  time.Time                  `json:"end_at,omitzero"`
	Folded bool                       `json:"folded,omitempty"`
}

type recordingCalendarResponse struct {
	Entries []recordingCalendarEntry `json:"entries"`
}

type recordingCalendarCore interface {
	CalendarItems(kind recordingwire.CalendarKind) []recordingwire.CalendarItem
}

// handleRecordingCalendar answers with the knowledge base's calendar events, then its imported meetings, that start in
// [from, to) or are still going on at from. It reads what is stored and asks no calendar.
func (b *sessionRouteHost) handleRecordingCalendar(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	var req recordingCalendarRequest
	if !decodeRecordingKBDocRequest(w, r, &req) {
		return
	}
	if req.From.IsZero() || !req.To.After(req.From) {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "to", Message: "must be after from"})
		return
	}
	rawCore, err := b.recordingCore(r.Context())
	if err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	core, ok := rawCore.(recordingCalendarCore)
	if !ok {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "current knowledge base has no calendar entries"})
		return
	}
	out := recordingCalendarResponse{Entries: []recordingCalendarEntry{}}
	for _, kind := range []recordingwire.CalendarKind{recordingwire.CalendarEvents, recordingwire.CalendarMeetings} {
		for _, it := range core.CalendarItems(kind) {
			if it.At.IsZero() || !it.At.Before(req.To) || it.At.Before(req.From) && !it.EndAt.After(req.From) {
				continue
			}
			out.Entries = append(out.Entries, recordingCalendarEntry{Kind: kind, ID: it.ID, Title: it.Title, At: it.At,
				EndAt: it.EndAt, Folded: it.Folded})
		}
	}
	writeSessionResult(w, http.StatusOK, out)
}
