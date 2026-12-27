package codexstart

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// firstSendWait is how long a new thread's first message waits, at most, while no app-server connection can take it.
var firstSendWait = 30 * time.Second

// SetFirstSendWaitForTest makes that wait d until t ends.
func SetFirstSendWaitForTest(t interface{ Cleanup(func()) }, d time.Duration) {
	was := firstSendWait
	firstSendWait = d
	t.Cleanup(func() { firstSendWait = was })
}

// firstSendAnswerBy is when, counted from the beginning of a start, its first message is refused rather than waited for:
// before whoever has the least patience (the hub, for somebody's own new session) gives the start up and can no longer
// tell whether it ran. The node is not told how long the caller waits, whose clock runs ahead by what it did before it
// asked, and a refused start still closes what it opened.
const firstSendAnswerBy = (nodeproto.DirectStartSeconds - 45) * time.Second

// SendFirst sends a new thread its first message, of a start that began at began. It is tried again while there is nobody
// to take it, so that nothing was sent; any other answer, whatever it says, ends it.
func SendFirst(ctx context.Context, began time.Time, send func() (nobody bool, err error)) error {
	until := time.NewTimer(min(firstSendWait, time.Until(began.Add(firstSendAnswerBy))))
	defer until.Stop()
	again := time.NewTicker(100 * time.Millisecond)
	defer again.Stop()
	for {
		nobody, err := send()
		if !nobody {
			return err
		}
		select {
		case <-again.C:
		case <-until.C:
			return err
		case <-ctx.Done():
			return err
		}
	}
}
