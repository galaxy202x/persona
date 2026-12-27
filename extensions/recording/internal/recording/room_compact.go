package recordingext

import (
	"context"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
)

// Compacting the room's conversation in a long meeting (docs/assistant/meeting-minutes.md "Long meetings: lean batches
// and compaction (#8253)"). That one was asked for is stored first, and the room's status says how it goes, so a
// restart neither asks twice nor loses one.

const (
	compactRetry    = 5 * time.Minute  // after a refused or failed one
	compactAttempts = 3                // for the same lines, then the room waits for as many more
	compactLost     = 10 * time.Minute // one the computer does not report by then has ended
)

// compactionSeen brings the room's bookkeeping up to what its status says of its compactions: one asked for, one the
// owner asked for, or one its runtime made on its own. fed is how far the room was given the meeting. held: one runs or
// may, and nothing goes into the room meanwhile.
func compactionSeen(ln docwriter.RoomLean, st sessionport.RoomStatusResult, fed int, now time.Time) (docwriter.RoomLean, bool) {
	c := st.Compaction
	fresh := c != nil && !c.StartedAt.Equal(ln.CompactSeen)
	asked := !ln.CompactStartedAt.IsZero()
	switch {
	case fresh && c.State == sessionport.CompactionRunning, asked && !fresh && now.Sub(ln.CompactStartedAt) < compactLost:
		return ln, true
	case fresh && c.State == sessionport.CompactionDone:
		if asked {
			fed = ln.CompactFed // what was given since is not in it
			ln.CompactedAt, ln.Compactions = now.UTC(), ln.Compactions+1
		}
		ln = compacted(ln, fed)
		ln.CompactSeen, ln.Tokens, ln.TokensStale = c.StartedAt, 0, st.ContextTokens
	case asked:
		ln = compactFailed(ln, fed, now)
		if fresh {
			ln.CompactSeen = c.StartedAt
		} else {
			ln.ListsDue = true // it may have been compacted all the same
		}
	case fresh:
		ln.CompactSeen = c.StartedAt
	}
	// The runtime compacts on its own too: its context falls below half of the most it held.
	if t := st.ContextTokens; t > 0 && t != ln.TokensStale && st.State == sessionport.RoomIdle {
		if ln.Tokens > 0 && t < ln.Tokens/2 {
			ln = compacted(ln, fed)
			ln.Tokens, ln.TokensStale = t, 0
		} else if t > ln.Tokens {
			ln.Tokens, ln.TokensStale = t, 0
		}
	}
	return ln, false
}

// compacted: the next batch shows the topics and highlights again, and the next compaction counts from fed.
func compacted(ln docwriter.RoomLean, fed int) docwriter.RoomLean {
	ln.ListsDue, ln.SpanAt, ln.Attempts, ln.RetryAt = true, fed, 0, time.Time{}
	ln.CompactStartedAt, ln.CompactFed = time.Time{}, 0
	return ln
}

func compactFailed(ln docwriter.RoomLean, fed int, now time.Time) docwriter.RoomLean {
	ln.CompactStartedAt, ln.CompactFed, ln.RetryAt = time.Time{}, 0, now.Add(compactRetry).UTC()
	if ln.Attempts++; ln.Attempts >= compactAttempts {
		ln.Attempts, ln.SpanAt = 0, fed
	}
	return ln
}

// compactRoom asks for the room to be compacted; when to look at how it went.
func (a *runtimeApp) compactRoom(ctx context.Context, m roomMeeting) time.Time {
	note := func(fn func(*docwriter.RoomLean)) error {
		_, err := a.setRoom(ctx, m.id, func(r *docwriter.RoomInfo) { fn(&r.Lean) })
		return err
	}
	if note(func(ln *docwriter.RoomLean) { ln.CompactStartedAt, ln.CompactFed = m.now.UTC(), m.live.Fed }) != nil {
		return m.now.Add(roomRetryEvery)
	}
	cctx, cancel := context.WithTimeout(ctx, roomCompactWait)
	defer cancel()
	res, err := a.sessions.CompactRoom(cctx, m.request())
	if sessionport.IsRefused(err) {
		res.State = sessionport.CompactRefused
	}
	switch res.State {
	case sessionport.CompactNotRunning: // the next batch starts its process
		_ = note(func(ln *docwriter.RoomLean) { ln.CompactStartedAt, ln.CompactFed = time.Time{}, 0 })
		return time.Time{}
	case sessionport.CompactUnsupported:
		_ = note(func(ln *docwriter.RoomLean) { ln.CompactStartedAt, ln.CompactFed, ln.Never = time.Time{}, 0, true })
		return time.Time{}
	case sessionport.CompactRefused:
		_ = note(func(ln *docwriter.RoomLean) { *ln = compactFailed(*ln, m.live.Fed, m.now) })
		return m.now.Add(compactRetry)
	}
	return m.now.Add(roomBusyPoll) // started, or it may have
}
