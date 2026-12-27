package recordingext

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
	matwire "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo/wire"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/meetingprompts"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/meetingroom"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
)

// roomTextMost is the longest message the host takes for a room, in bytes.
const roomTextMost = 96_000

// tellRoom gives a ready room the next thing due: a changed role, a photo's withdrawal or a photo, a batch of the
// meeting, or a compaction, one at a time and only while it is free. A question goes before all of them. end: the
// meeting is over, and the batch is its last. Nothing goes while the role is off.
func (a *runtimeApp) tellRoom(ctx context.Context, m roomMeeting, end bool) time.Time {
	if !m.state.Attending {
		return time.Time{} // turned on again, it goes on where it was
	}
	if roomAskWaiting(m.live) {
		(&recordingAPI{app: a}).settleStaleAsks(ctx, m.id, &m.live) // a restart left one nobody answers
		if roomAskWaiting(m.live) {
			return m.now.Add(roomBusyPoll)
		}
	}
	queued, withdraw, err := a.photosForRoom(ctx, m.id)
	if err != nil {
		return m.now.Add(roomBusyPoll)
	}
	if end {
		queued = nil
	}
	told := meetingroom.RoomTold(m.room.Attendance, m.room.Told, "", false)
	due := m.live.FedAt.Add(roomBatchEvery)
	batch := m.live.Feeding != nil || end && !m.live.EndFed
	var next time.Time
	if !batch && !end {
		switch b := roomBatchOf(m.live, m.room.SessionID, false); {
		case b.empty() && b.Upto > m.live.Fed: // only positions without words came
			if _, err := a.updateLive(ctx, m.id, func(l *docwriter.Live) bool { l.Fed = max(l.Fed, b.Upto); return true }); err != nil {
				return m.now.Add(roomBusyPoll)
			}
		case b.empty():
		case m.now.Before(due):
			next = due
		default:
			batch = true
		}
	}
	lean := m.room.Lean
	compact := !end && m.state.Meta.EndedAt.IsZero() && !lean.Never && livealgo.RoomCompactDue(liveSegmentsOf(m.live), m.live.Fed, lean.SpanAt)
	if compact && m.now.Before(lean.RetryAt) {
		compact, next = false, earliest(next, lean.RetryAt)
	}
	if !batch && !compact && told == m.room.Told && len(queued) == 0 && len(withdraw) == 0 && lean.CompactStartedAt.IsZero() {
		return next
	}

	st, err := a.sessions.RoomStatus(ctx, m.request())
	if err != nil || st.State == sessionport.RoomOffline || st.State == sessionport.RoomGone {
		return m.now.Add(roomRetryEvery)
	}
	lean, held := compactionSeen(lean, st, m.live.Fed, m.now)
	if lean != m.room.Lean {
		if m.room, err = a.setRoom(ctx, m.id, func(r *docwriter.RoomInfo) { r.Lean = lean }); err != nil {
			return m.now.Add(roomBusyPoll)
		}
		compact = compact && !m.now.Before(lean.RetryAt) && livealgo.RoomCompactDue(liveSegmentsOf(m.live), m.live.Fed, lean.SpanAt)
	}
	if held || st.State != sessionport.RoomIdle {
		return m.now.Add(roomBusyPoll)
	}
	release, _, ok := a.takeRoom(m.id)
	if !ok {
		return m.now.Add(roomBusyPoll)
	}
	defer release()
	if told != m.room.Told {
		return a.sendRole(ctx, m, told)
	}
	photo, failed := a.sendRoomPhoto(ctx, m, queued, withdraw)
	if photo {
		return m.now.Add(roomBusyPoll)
	}
	if failed {
		next = earliest(next, m.now.Add(roomRetryEvery)) // the batch does not wait for a photo that cannot go
	}
	if batch {
		return earliest(a.sendBatch(ctx, m, end), next)
	}
	if compact && st.Running {
		return earliest(a.compactRoom(ctx, m), next)
	}
	return next
}

// roomAskWaiting: a question waits for the room or is being answered in it.
func roomAskWaiting(l docwriter.Live) bool {
	return slices.ContainsFunc(l.Asks, func(q docwriter.LiveAsk) bool {
		return q.State == "pending" && !q.Captions && q.Via != "material"
	})
}

// takeRoom takes the recording's one place in its room: a question, a batch, a photo or a compaction at a time.
func (a *runtimeApp) takeRoom(id string) (release func(), held <-chan struct{}, ok bool) {
	if a.rooms == nil {
		return func() {}, nil, true
	}
	return a.rooms.TakeRoom(id)
}

// What is known of a message to the room.
const (
	roomGot     = "sent"
	roomRefused = "refused" // it did not go
	roomDoubt   = "doubt"   // nobody can say now; the same id again may tell
)

// sendRoom sends the room a message once under msgID. source says whose words they are.
func (a *runtimeApp) sendRoom(ctx context.Context, m roomMeeting, source, msgID, text string, images ...sessionport.Image) string {
	sctx, cancel := context.WithTimeout(ctx, roomSendWait)
	defer cancel()
	req := m.request()
	res, err := a.sessions.SendBound(sctx, sessionport.SendBoundRequest{DomainRef: req.DomainRef, Target: req.Target,
		Mode: sessionport.BoundModeRoom, ClientMessageID: msgID, Text: text, Images: images, Source: source})
	switch {
	case err == nil && res.State == sessionport.BoundDeliverySent:
		return roomGot
	case err == nil && res.State == sessionport.BoundDeliveryNotSent, sessionport.IsRefused(err):
		return roomRefused
	}
	return roomDoubt
}

func (a *runtimeApp) sendRole(ctx context.Context, m roomMeeting, told string) time.Time {
	text := meetingroom.RenderRoomRole(meetingroom.RoomRoleView{Title: meetingName(m.state.Meta, a.zoneOr()),
		Role: m.room.Attendance, Changed: m.room.Told != ""})
	got := a.sendRoom(ctx, m, sessionport.BoundSourceMeeting, meetingroom.RoleMessageID(m.id, m.room.ToldN, told), text)
	if got != roomRefused {
		if _, err := a.setRoom(ctx, m.id, func(r *docwriter.RoomInfo) {
			r.ToldN = m.room.ToldN + 1
			if got == roomGot {
				r.Told = told
			}
		}); err == nil && got == roomGot {
			return m.now.Add(roomBusyPoll)
		}
	}
	return m.now.Add(roomRetryEvery) // one in doubt is said again under a new id: hearing a role twice does no harm
}

// sendRoomPhoto sends one withdrawal or one photo: sent, or failed when one is left that did not go.
func (a *runtimeApp) sendRoomPhoto(ctx context.Context, m roomMeeting, queued []materialalgo.Photo, withdraw []materialalgo.PhotoRef) (sent, failed bool) {
	for _, w := range withdraw {
		if a.sendRoom(ctx, m, sessionport.BoundSourceMeeting, fmt.Sprintf("photo-withdrawn-%s", w.ID), meetingprompts.RenderPhotoWithdrawn(w.N)) != roomGot {
			failed = true
			continue
		}
		_ = a.photoWithdrawn(ctx, m.id, w.N) // unstored, the same id is not sent again
		return true, failed
	}
	for _, p := range queued {
		mime, data, err := a.photoImage(ctx, m.id, p.N)
		if errors.Is(err, docwriter.ErrPhotoNotFound) { // deleted since
			_ = a.photoForwarded(ctx, m.id, p.N)
			continue
		}
		if err != nil || a.photoSending(ctx, m.id, p.N) != nil {
			failed = true
			continue
		}
		text := meetingprompts.RenderPhoto(meetingprompts.Photo{N: p.N, At: livealgo.MeetingClock(p.At), Caption: oneLineText(p.Caption), Text: p.Text})
		if a.sendRoom(ctx, m, sessionport.BoundSourceMeeting, fmt.Sprintf("photo-%s", p.ID), text,
			sessionport.Image{Mime: mime, Data: base64.StdEncoding.EncodeToString(data)}) == roomRefused {
			failed = true
			continue
		}
		_ = a.photoForwarded(ctx, m.id, p.N) // one in doubt too: the room is never shown a photo twice
		return true, failed
	}
	return false, failed
}

// roomBatch is what the room has not been given.
type roomBatch struct {
	livealgo.FeedBatch
}

func (b roomBatch) empty() bool { return len(b.Lines) == 0 && len(b.Answers) == 0 }

// roomBatchOf is the batch of l due now for the room session: the lines after the last one given, and the answers it
// did not write itself. A room nothing was given to gets the meeting so far.
func roomBatchOf(l docwriter.Live, session string, end bool) roomBatch {
	var asks []livealgo.FeedAsk
	for _, q := range l.Asks {
		if q.Via != "room" {
			asks = append(asks, livealgo.FeedAsk{ID: livealgo.AskID(q.ID), State: livealgo.AskState(q.State), Answer: q.Answer, Fed: q.Fed})
		}
	}
	fresh := l.FedTo == nil || string(l.FedTo.SessionID) != session
	return roomBatch{livealgo.FeedBatchOf(liveSegmentsOf(l), asks, l.Fed, fresh, end)}
}

// batchID is the message id of a batch: what it gives, so that no two batches share one.
func batchID(recording string, b docwriter.LiveBatch) string {
	id := fmt.Sprintf("feed-%s-%d-%d", recording, b.From, b.Upto)
	if b.From == b.Upto && len(b.Asks) > 0 {
		id += "-" + b.Asks[0]
	}
	if b.End {
		id += "-end"
	}
	return id
}

// sendBatch stores which lines and answers go now, unless a batch is on its way already, and sends it.
func (a *runtimeApp) sendBatch(ctx context.Context, m roomMeeting, end bool) time.Time {
	if m.live.Feeding == nil {
		live, err := a.updateLive(ctx, m.id, func(l *docwriter.Live) bool {
			if l.Feeding != nil {
				return false
			}
			b := roomBatchOf(*l, m.room.SessionID, end)
			next := docwriter.LiveBatch{From: min(l.Fed, b.Upto), Upto: b.Upto, SoFar: b.SoFar, End: end}
			if b.SoFar {
				next.From = 0
			}
			for _, q := range b.Answers {
				next.Asks = append(next.Asks, string(q.ID))
			}
			next.MsgID = batchID(m.id, next)
			l.Feeding = &next
			return true
		})
		if err != nil || live.Feeding == nil {
			return m.now.Add(roomBusyPoll)
		}
		m.live = live
	}
	b := *m.live.Feeding
	lists := b.SoFar || livealgo.RoomListsDue(m.room.Lean.ListsDue, m.room.Lean.ListsAt, m.now)
	switch a.sendRoom(ctx, m, sessionport.BoundSourceMeeting, b.MsgID, a.batchText(m, b, lists)) {
	case roomRefused:
		return m.now.Add(roomBusyPoll)
	case roomDoubt:
		if !b.DoubtAt.IsZero() && !m.now.Before(b.DoubtAt.Add(roomBatchEvery)) {
			// Asked again and again, nobody can say whether it went. Giving it under another id could give the room the
			// same words twice, so it counts as given, and the next batch says how many lines may be missing.
			_ = a.batchGiven(ctx, &m, b, true)
		} else if b.DoubtAt.IsZero() {
			_, _ = a.updateLive(ctx, m.id, func(l *docwriter.Live) bool {
				if l.Feeding == nil || l.Feeding.MsgID != b.MsgID {
					return false
				}
				doubt := *l.Feeding
				doubt.DoubtAt = m.now.UTC()
				l.Feeding = &doubt
				return true
			})
		}
		return m.now.Add(roomBusyPoll)
	}
	if err := a.batchGiven(ctx, &m, b, false); err != nil {
		return m.now.Add(roomBusyPoll) // the same id again is answered as sent
	}
	if lists {
		if room, err := a.setRoom(ctx, m.id, func(r *docwriter.RoomInfo) { r.Lean.ListsAt, r.Lean.ListsDue = m.now.UTC(), false }); err == nil {
			m.room = room
		}
	}
	if end || !m.room.Lean.Never && livealgo.RoomCompactDue(liveSegmentsOf(m.live), m.live.Fed, m.room.Lean.SpanAt) {
		return m.now.Add(roomBusyPoll) // once its turn ended
	}
	return m.now.Add(roomBatchEvery)
}

// batchGiven notes b as given to the room. doubt: it may not have been, which the next batch says.
func (a *runtimeApp) batchGiven(ctx context.Context, m *roomMeeting, b docwriter.LiveBatch, doubt bool) error {
	live, err := a.updateLive(ctx, m.id, func(l *docwriter.Live) bool {
		if l.Feeding == nil || l.Feeding.MsgID != b.MsgID {
			return false
		}
		l.Feeding, l.Fed, l.FedAt, l.Problem = nil, max(l.Fed, b.Upto), m.now.UTC(), ""
		l.FedTo = &docwriter.SessionRef{MachineID: matwire.MachineID(m.room.MachineID), SessionID: matwire.SessionID(m.room.SessionID)}
		l.EndFed = l.EndFed || b.End
		if !doubt {
			l.Doubt = 0
		} else {
			for _, sg := range l.Segments[min(b.From, len(l.Segments)):min(b.Upto, len(l.Segments))] {
				if sg.Text != "" {
					l.Doubt++
				}
			}
		}
		for i := range l.Asks {
			l.Asks[i].Fed = l.Asks[i].Fed || slices.Contains(b.Asks, l.Asks[i].ID)
		}
		return true
	})
	if err == nil {
		m.live = live
	}
	return err
}

// batchText is batch b as the room reads it, the oldest lines left out when it would be too long.
func (a *runtimeApp) batchText(m roomMeeting, b docwriter.LiveBatch, lists bool) string {
	zone := a.zoneOr()
	clock := func(sec float64) string { return livealgo.LiveClock(m.state.Meta.StartedAt, sec, zone) }
	segs := liveSegmentsOf(m.live)
	got := livealgo.FeedBatchOf(segs[:min(b.Upto, len(segs))], nil, b.From, b.SoFar, b.End)
	d := meetingprompts.FeedData{Lang: a.owner.get().Language, Title: meetingName(m.state.Meta, zone), Role: m.room.Attendance,
		SoFar: b.SoFar, LeftOut: got.LeftOut + m.live.Doubt, Ended: b.End, Lists: lists}
	for _, q := range m.live.Asks {
		if slices.Contains(b.Asks, q.ID) {
			d.Asks = append(d.Asks, meetingprompts.QA{Question: oneLineText(q.Question), Answer: oneLineText(q.Answer)})
		}
	}
	if lists {
		for _, t := range m.live.Topics {
			at := ""
			if t.At != nil {
				at = livealgo.MeetingClock(*t.At)
			}
			d.TopicsSoFar = append(d.TopicsSoFar, meetingprompts.Topic{State: t.State, Title: oneLineText(t.Title), At: at, Note: oneLineText(t.Note)})
		}
		for _, h := range m.live.Highlights {
			d.HighlightsSoFar = append(d.HighlightsSoFar, meetingprompts.Highlight{At: clock(h.At), Text: oneLineText(h.Text)})
		}
	}
	for lines := got.Lines; ; {
		d.Lines, d.From, d.To = nil, "", ""
		for _, sg := range lines {
			d.Lines = append(d.Lines, meetingprompts.Line{At: clock(sg.Start), Text: oneLineText(sg.Text)})
		}
		if n := len(lines); n > 0 {
			if d.From, d.To = clock(lines[0].Start), clock(lines[n-1].End); d.To == d.From {
				d.To = ""
			}
		}
		text := strings.TrimSpace(meetingprompts.RenderFeed(d))
		if len(text) <= roomTextMost || len(lines) == 0 {
			return text
		}
		cut := len(lines)/4 + 1
		lines, d.LeftOut = lines[cut:], d.LeftOut+cut
	}
}
