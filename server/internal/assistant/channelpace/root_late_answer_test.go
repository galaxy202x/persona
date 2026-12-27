package channelpace_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// An older delayed end for the same ask must not replace the newest late-answer marker.
func TestChannelDelayedEndKeepsNewerLateAnswerMarker(t *testing.T) {
	firstAt := time.Date(2026, 11, 24, 10, 0, 0, 123456789, time.UTC)
	first := proto.Interaction{ID: "ix_same", Kind: proto.IxPermission, CreatedAt: firstAt}
	replacement := first
	replacement.CreatedAt = firstAt.Add(time.Second)
	var ledger channelpace.Ledger
	ledger.NoteEnded(channel.NewAsk("examplechat", replacement, time.Unix(1000, 0)), time.Unix(1000, 0))
	ledger.NoteEnded(channel.NewAsk("examplechat", first, time.Unix(100, 0)), time.Unix(1001, 0))
	ended := ledger.EndedAsks("examplechat", time.Unix(1002, 0))
	if len(ended) != 1 || !ended[0].CreatedAt.Equal(replacement.CreatedAt) {
		t.Fatalf("an older delayed end replaced the newest late-answer marker: %+v", ended)
	}
}
