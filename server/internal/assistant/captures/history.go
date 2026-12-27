package captures

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
)

// Reading the whole history (#42443): the list pages backwards by position, and the export writes every capture. Both
// belong to the Core read plane, so they keep working with the write module off or built out.

// historyRequest is what the list and the export share: a full-access caller, the store and the status filter. It has
// answered the request when ok is false.
func (c *Component) historyRequest(w http.ResponseWriter, r *http.Request) (st captureswire.Reader, f captureswire.Filter, ok bool) {
	if !c.host.UserOnly(w, r) {
		return nil, f, false
	}
	st, ok = c.host.Store().(captureswire.Reader)
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("capture store unavailable"))
		return nil, f, false
	}
	if status := r.URL.Query().Get("status"); status != "" {
		if !assistantwire.CaptureStatus(status).Valid() {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("status: one of %s", strings.Join(captureStatuses, ", ")))
			return nil, f, false
		}
		f.Statuses = []assistantwire.CaptureStatus{assistantwire.CaptureStatus(status)}
	}
	f.Limit = captureListMax
	return st, f, true
}

// pageRequest reads ?limit= and ?before= into f. A request with neither comes from a client that does not page.
func pageRequest(q url.Values, f *captureswire.Filter) (paged bool, err error) {
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > captureListMax {
			return false, fmt.Errorf("limit: from 1 to %d", captureListMax)
		}
		f.Limit, paged = n, true
	}
	if q.Has("before") {
		position, ok := parsePosition(q.Get("before"))
		if !ok {
			return false, errors.New("before: the next of an earlier page")
		}
		f.Before, paged = position, true
	}
	return paged, nil
}

// readPage reads one page at f and the position the next one starts before ("" on the last page).
func readPage(ctx context.Context, st captureswire.Reader, f captureswire.Filter) (rows []captureswire.Capture, next string, err error) {
	limit := f.Limit
	f.Limit++ // one more row says whether another page follows
	rows, err = st.Captures(ctx, f)
	if err != nil || len(rows) <= limit {
		return rows, "", err
	}
	return rows[:limit], formatPosition(rows[limit-1]), nil
}

// formatPosition is row's place in the list as clients pass it back: its creation time in microseconds, as Postgres
// keeps it, and its id, which orders captures of the same instant.
func formatPosition(row captureswire.Capture) string {
	return strconv.FormatInt(row.CreatedAt.UnixMicro(), 10) + "." + string(row.ID)
}

func parsePosition(raw string) (captureswire.Position, bool) {
	at, id, ok := strings.Cut(raw, ".")
	micros, err := strconv.ParseInt(at, 10, 64)
	if !ok || err != nil || micros <= 0 || id == "" ||
		strings.ContainsFunc(id, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return captureswire.Position{}, false
	}
	return captureswire.Position{CreatedAt: time.UnixMicro(micros).UTC(), ID: captureswire.CaptureID(id)}, true
}

// captureExportMost bounds an export. The hub gets it as one bus message (bus.MaxMessage) with the body in base64.
const captureExportMost = 45 << 20

// captureExport writes every capture as one JSON line, newest first, in the list's shape. The answer is built before it
// is sent, as the relay to the hub does anyway: a failed read or too large a history is a plain error, never a partial
// file.
func (c *Component) captureExport(w http.ResponseWriter, r *http.Request) {
	st, f, ok := c.historyRequest(w, r)
	if !ok {
		return
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	for {
		rows, next, err := readPage(r.Context(), st, f)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		for _, row := range c.wireCaptures(r.Context(), rows) {
			if err := encoder.Encode(row); err != nil {
				apierr.Write(w, http.StatusInternalServerError, err)
				return
			}
			if out.Len() > captureExportMost {
				apierr.WriteCode(w, http.StatusRequestEntityTooLarge, "capture_export_too_large",
					errors.New("too many captures to export at once: read them in pages with limit and before on GET /api/v1/assistant/captures"))
				return
			}
		}
		if next == "" {
			break
		}
		if f.Before, ok = parsePosition(next); !ok {
			apierr.Write(w, http.StatusInternalServerError, fmt.Errorf("captures: unreadable position %q", next))
			return
		}
	}
	header := w.Header()
	header.Set("Content-Type", "application/x-ndjson; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Disposition", `attachment; filename="captures.ndjson"`)
	_, _ = w.Write(out.Bytes())
}
