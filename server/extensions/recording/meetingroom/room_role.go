package meetingroom

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// CaptionAskID derives the deterministic UUID for a bot caption question,
// ported verbatim from meetingbot.captionAskID: SHA-256 of
// "persona-caption-ask:<recording>:<key>", version/variant bits set, first
// 16 bytes rendered as a UUID.
func CaptionAskID(recordingID, key string) string {
	sum := sha256.Sum256([]byte("persona-caption-ask:" + recordingID + ":" + key))
	sum[6], sum[8] = sum[6]&0x0f|0x40, sum[8]&0x3f|0x80
	h := hex.EncodeToString(sum[:16])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// AddCaptionAsk registers a caption-named question through the same ask book
// and identical-question cooldown. It returns the ask and whether a new ask
// record was created (false for an idempotent replay or cooldown reuse).
func (s *Service) AddCaptionAsk(recordingID, key string, at float64, now time.Time) (*liveAsk, bool, error) {
	id := CaptionAskID(recordingID, key)
	a, err := ParseAsk(AskRequest{ID: id, RecordingID: recordingID, At: &at, Captions: true})
	if err != nil {
		return nil, false, err
	}
	got, _, created, err := s.asks.start(a, now)
	if err != nil {
		return nil, false, err
	}
	return got, created, nil
}
