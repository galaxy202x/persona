// Package dayaudio contains the retention-window parsing and privacy-safe outcome metadata of day-audio uploads.
// It never sees audio bytes or transcript text.
//
//persona:layer library
package dayaudio

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const defaultTTL = 36 * time.Hour
const ttlEnv = "PERSONA_DAY_AUDIO_TTL"

// ParseTTL accepts a Go duration and clamps the staging window to 1h-168h. Unset, blank and malformed values keep
// the original 36-hour default.
func ParseTTL(raw string) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		return defaultTTL
	}
	return min(max(d, time.Hour), 168*time.Hour)
}

// ConfiguredTTL reads the operator's retention setting for the first accepted upload.
func ConfiguredTTL() time.Duration { return ParseTTL(os.Getenv(ttlEnv)) }

// Outcome is the complete content-free metadata of one day-audio PUT.
type Outcome struct {
	recordingID string
	fromSample  int64
	bodyBytes   int
	heldSpans   int
	until       time.Time
	status      int
	code        string
}

// UntilDestination lets the writer fill the deadline while the upload is processed.
func (o *Outcome) UntilDestination() *time.Time { return &o.until }

// Start begins an outcome and returns a writer that records the stable error code. The query is read only for the
// numeric log field; the route still performs its own validation.
func Start(w http.ResponseWriter, r *http.Request, id string, bodyBytes int) (*Outcome, http.ResponseWriter) {
	o := &Outcome{recordingID: id, fromSample: -1, bodyBytes: bodyBytes, status: http.StatusOK, code: "ok"}
	if from, err := strconv.ParseUint(r.URL.Query().Get("from_sample"), 10, 63); err == nil {
		o.fromSample = int64(from)
	}
	return o, &statusWriter{ResponseWriter: w, outcome: o}
}

// Logf emits one key=value line. The recording ID is shortened and no error text, path or request body is included.
func (o *Outcome) Logf(logf func(string, ...any)) {
	until := "-"
	if !o.until.IsZero() {
		until = o.until.UTC().Format(time.RFC3339Nano)
	}
	logf("day_audio_put recording_id=%.8s from_sample=%d body_bytes=%d held_spans_count=%d status=%d error_code=%s audio_until=%s",
		o.recordingID, o.fromSample, o.bodyBytes, o.heldSpans, o.status, o.code, until)
}

// WriteJSON writes the unchanged held spans plus the authoritative staging deadline.
func (o *Outcome) WriteJSON(w http.ResponseWriter, held [][2]float64) {
	o.heldSpans = len(held)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"held":        held,
		"audio_until": o.until.UTC().Format(time.RFC3339Nano),
	})
}

type statusWriter struct {
	http.ResponseWriter
	outcome *Outcome
}

func (w *statusWriter) NoteError(status int, body map[string]any) {
	w.outcome.status = status
	w.outcome.code, _ = body["code"].(string)
	noteError(w.ResponseWriter, status, body)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// noteError preserves the hub's own error noting through nested response writers without importing a server-internal
// package into this standalone extension module.
func noteError(w http.ResponseWriter, status int, body map[string]any) {
	for range 16 {
		if n, ok := w.(interface{ NoteError(int, map[string]any) }); ok {
			n.NoteError(status, body)
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}
