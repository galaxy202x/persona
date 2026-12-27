package channel

import (
	"crypto/sha256"
	"encoding/base64"
	"time"
)

// AskToken names the card of one occurrence of question id in channel ch: 24 characters, the same each time it is
// worked out. It matches a press to its card and proves nothing about who pressed.
func AskToken(ch, id string, at time.Time) string {
	sum := sha256.Sum256([]byte(ch + "\x00" + id + "\x00" + at.UTC().Format(time.RFC3339Nano)))
	return base64.RawURLEncoding.EncodeToString(sum[:18])
}
