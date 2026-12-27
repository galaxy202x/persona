package channel

import (
	"regexp"
	"testing"
	"time"
)

// The token fits a button's data beside the longest action id, whatever zone the time is read in.
func TestAskToken(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 678, time.UTC)
	token := AskToken("examplechat", "ix_1", at)
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{24}$`).MatchString(token) || token != AskToken("examplechat", "ix_1", at.In(time.FixedZone("x", 3600))) {
		t.Fatalf("token %q is not 24 characters, or not the same again", token)
	}
	if len(token)+len("dismiss") > 64 {
		t.Fatal("token and action are over 64 bytes")
	}
}
