package capturelive

import (
	"math"
	"net/http"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = encodeJSON(w, v)
}

func (st *recordingState) revision() int64 {
	// The projection revision advances on every accepted write: live lines,
	// topic/highlight/artifact revisions.
	return st.topicsRev + st.highRev + st.artifactsRev + int64(len(st.live))
}

// finiteTime reports a finite, non-negative recording timestamp.
func finiteTime(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}
