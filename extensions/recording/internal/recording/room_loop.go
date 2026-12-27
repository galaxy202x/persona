package recordingext

import (
	"cmp"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/meetingroom"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
)

// The meeting's room conversation (docs/assistant/meeting-minutes.md "The room conversation"). A look at a recording
// moves its room along by one step: starts it, tells it what is due (room_feed.go), or ends it. Everything a look goes
// by is stored in meeting.json and live.json, so a restart goes on from there. Looks at one recording never overlap.

const (
	roomBatchEvery  = 2 * time.Minute  // at most one batch this often; the end batch does not wait
	roomBusyPoll    = 20 * time.Second // the room is busy, or something is on its way into it
	roomRetryEvery  = time.Minute      // the host said no, or cannot be asked now
	roomPortsAgain  = 10 * time.Minute // a host without the room's ports is asked again
	roomEnsureWait  = 2 * time.Minute
	roomCompactWait = 90 * time.Second // the host waits a minute for the computer
	roomBatching    = 2                // recordingwire.RoomBatchingLean
)

// roomLooks is when each recording's room is looked at next.
type roomLooks struct {
	mu      sync.Mutex
	due     map[string]time.Time
	looking map[string]bool
	scanned bool      // the stored recordings were gone through since the start
	noPorts time.Time // until then the host is taken to have no room ports
}

func (a *runtimeApp) roomClock() time.Time {
	if a.roomNow != nil {
		return a.roomNow()
	}
	return time.Now()
}

// kickRoom has recording id's room looked at now: something changed that it may have to be told.
func (a *runtimeApp) kickRoom(id string) {
	if id == "" {
		return
	}
	a.lookAtRoomBy(id, a.roomClock())
	a.maintenance.kick()
}

func (a *runtimeApp) lookAtRoomBy(id string, at time.Time) {
	l := &a.looks
	l.mu.Lock()
	defer l.mu.Unlock()
	if have, ok := l.due[id]; ok && !at.Before(have) {
		return
	}
	if l.due == nil {
		l.due = map[string]time.Time{}
	}
	l.due[id] = at
}

// roomLinesCame has recording id's room looked at for its new lines, unless it is about to be: a batch waits its time.
func (a *runtimeApp) roomLinesCame(id string) {
	now := a.roomClock()
	a.looks.mu.Lock()
	at, ok := a.looks.due[id]
	a.looks.mu.Unlock()
	if !ok || at.After(now.Add(roomBatchEvery)) {
		a.lookAtRoomBy(id, now)
	}
}

// rescanRooms has every stored recording gone through again: after a start, and after a drain that let go of looks.
func (a *runtimeApp) rescanRooms() {
	a.looks.mu.Lock()
	a.looks.scanned = false
	a.looks.mu.Unlock()
}

// runRoomLooks starts the looks that are due. A look can wait minutes for a computer, so none holds the round up.
func (a *runtimeApp) runRoomLooks(ctx context.Context) {
	if a == nil || a.docs == nil || a.sessions == nil {
		return
	}
	a.findRooms(ctx)
	now := a.roomClock()
	l := &a.looks
	l.mu.Lock()
	var ids []string
	for id, at := range l.due {
		if !now.Before(at) && !l.looking[id] {
			ids = append(ids, id)
		}
	}
	l.mu.Unlock()
	for _, id := range ids {
		release, err := a.gate.admit()
		if err != nil {
			return // draining: resume, or the next start, takes them up
		}
		l.mu.Lock()
		if l.looking == nil {
			l.looking = map[string]bool{}
		}
		l.looking[id] = true
		delete(l.due, id)
		l.mu.Unlock()
		go func() {
			defer release()
			next := a.lookAtRoom(ctx, id)
			if !next.IsZero() {
				a.lookAtRoomBy(id, next)
			}
			l.mu.Lock()
			delete(l.looking, id)
			l.mu.Unlock()
		}()
	}
}

// findRooms goes through the stored recordings once for the rooms a restart left under way.
func (a *runtimeApp) findRooms(ctx context.Context) {
	a.looks.mu.Lock()
	scanned := a.looks.scanned
	a.looks.scanned = true
	a.looks.mu.Unlock()
	if scanned {
		return
	}
	ids, err := a.listRecordingIDs(ctx)
	if err != nil {
		a.rescanRooms()
		return
	}
	a.readOwner(ctx) // whose words and times the messages to the rooms use
	now := a.roomClock()
	for _, id := range ids {
		state, err := a.recordingState(ctx, id)
		if err == nil && !roomUnderWay(state) || errors.Is(err, docwriter.ErrNotFound) || docwriter.IsRecordingDeleted(err) {
			continue
		}
		a.lookAtRoomBy(id, now)
	}
}

// roomUnderWay: a room was started and has not ended, or one may have to be started.
func roomUnderWay(state *docwriter.RecordingState) bool {
	if state == nil || state.Meta == nil || state.Room == nil {
		return false
	}
	switch livealgo.RoomState(state.Room.State) {
	case livealgo.RoomEnded, livealgo.RoomDeleted:
		return false
	case "", livealgo.RoomNone:
		return state.Attending && !state.Meta.Complete && !state.Meta.Trimmed()
	}
	return true
}

// lookAtRoom is one look at recording id's room; when to look again, zero for when something changes.
func (a *runtimeApp) lookAtRoom(ctx context.Context, id string) time.Time {
	now := a.roomClock()
	state, err := a.recordingState(ctx, id)
	switch {
	case errors.Is(err, docwriter.ErrNotFound), docwriter.IsRecordingDeleted(err):
		return time.Time{}
	case err != nil:
		return now.Add(roomRetryEvery)
	case state == nil || state.Meta == nil || state.Room == nil:
		return time.Time{}
	}
	live, err := a.readLiveDoc(ctx, id)
	if err != nil {
		return now.Add(roomRetryEvery)
	}
	room := *state.Room
	idle := room.State == "" || room.State == string(livealgo.RoomNone)
	if !state.Meta.EndedAt.IsZero() && live.EndedAt.IsZero() && !idle {
		// The meeting's last minutes are counted from here: ended_at is the phone's own time.
		if live, err = a.updateLive(ctx, id, func(l *docwriter.Live) bool { l.EndedAt = now.UTC(); return true }); err != nil {
			return now.Add(roomRetryEvery)
		}
	}
	endAt, ended := livealgo.MeetingEnd(livealgo.MeetingEndInput{Trimmed: state.Meta.Trimmed(), EndedAtSet: !state.Meta.EndedAt.IsZero(),
		Complete: state.Meta.Complete, LiveEndedAt: live.EndedAt, Updated: state.Meta.Updated}, now)
	m := roomMeeting{id: id, state: state, live: live, room: room, now: now}
	switch livealgo.RoomState(room.State) {
	case livealgo.RoomEnded, livealgo.RoomDeleted:
		return time.Time{}
	case livealgo.RoomReady:
		if ended {
			return a.endRoom(ctx, m)
		}
		return earliest(a.tellRoom(ctx, m, false), endAt)
	case livealgo.RoomStarting, livealgo.RoomUnavailable:
		if ended {
			return a.setRoomState(ctx, id, livealgo.RoomEnded)
		}
	default:
		if ended || !state.Attending {
			return time.Time{}
		}
		return earliest(a.startRoom(ctx, m), endAt)
	}
	starting := livealgo.RoomState(room.State) == livealgo.RoomStarting
	switch {
	case !state.Attending && starting && !room.Started:
		a.setRoomState(ctx, id, livealgo.RoomNone)
		return time.Time{}
	case !state.Attending:
		return endAt
	case starting:
	case room.Problem == sessionport.RoomNodeTooOld || room.Problem == sessionport.RoomRuntimeUnsupported:
		return endAt
	case now.Before(room.RetryAt):
		return earliest(room.RetryAt, endAt)
	}
	return earliest(a.startRoom(ctx, m), endAt)
}

// roomMeeting is a meeting as one look found it.
type roomMeeting struct {
	id    string
	state *docwriter.RecordingState
	live  docwriter.Live
	room  docwriter.RoomInfo
	now   time.Time
}

func (m roomMeeting) request() sessionport.RoomRequest {
	return sessionport.RoomRequest{DomainRef: sessionport.DomainRef{RecordingID: m.id},
		Target: sessionport.SessionRef{MachineID: m.room.MachineID, SessionID: m.room.SessionID}}
}

// startRoom asks the host for the room. That it was asked for is stored first, so a restart asks again; the host makes
// it once, under an id that follows from the recording. Nothing is sent to it before the id is stored.
func (a *runtimeApp) startRoom(ctx context.Context, m roomMeeting) time.Time {
	session := cmp.Or(m.room.SessionID, livealgo.MeetingSessionID(m.id, "room"))
	if until := a.roomPortsMissing(ctx, m, session); !until.IsZero() {
		return until
	}
	room, err := a.setRoom(ctx, m.id, func(r *docwriter.RoomInfo) {
		if r.State != string(livealgo.RoomStarting) {
			r.State, r.Problem, r.StartingAt = string(livealgo.RoomStarting), "", m.now.UTC()
		}
		r.Pending, r.SessionID, r.Batching = true, session, roomBatching
	})
	if err != nil {
		return m.now.Add(roomRetryEvery)
	}
	ectx, cancel := context.WithTimeout(ctx, roomEnsureWait)
	defer cancel()
	res, err := a.sessions.EnsureRoom(ectx, m.id)
	now := a.roomClock()
	switch {
	case err == nil && res.State == sessionport.RoomReady && res.Session != nil && res.Session.SessionID != "":
		if _, err := a.setRoom(ctx, m.id, func(r *docwriter.RoomInfo) {
			if r.State != string(livealgo.RoomStarting) {
				return
			}
			r.State, r.Problem, r.Pending, r.RetryAt = string(livealgo.RoomReady), "", false, time.Time{}
			r.MachineID, r.SessionID = res.Session.MachineID, res.Session.SessionID
			if !r.Started {
				r.Started, r.Told = true, m.room.Attendance // its first message names the role
			}
		}); err != nil {
			return now.Add(roomBusyPoll)
		}
		return now
	case err == nil:
		return a.roomUnavailable(ctx, m.id, cmp.Or(res.Problem, meetingroom.RoomStartFailed))
	case now.Sub(room.StartingAt) >= meetingroom.RoomStartWithin:
		return a.roomUnavailable(ctx, m.id, meetingroom.RoomStartFailed)
	}
	return now.Add(roomBusyPoll) // it may have been made: asked again, it is found
}

// roomPortsMissing asks a host once in a while whether it can make rooms at all: until when it is taken not to, zero
// when it can. A room is then never started, and the meeting goes on without one.
func (a *runtimeApp) roomPortsMissing(ctx context.Context, m roomMeeting, session string) time.Time {
	a.looks.mu.Lock()
	until := a.looks.noPorts
	a.looks.mu.Unlock()
	if m.now.Before(until) {
		return until
	}
	req := m.request()
	req.Target = sessionport.SessionRef{MachineID: cmp.Or(m.room.MachineID, "none"), SessionID: session}
	until = time.Time{}
	if _, err := a.sessions.RoomStatus(ctx, req); sessionport.IsNoPort(err) {
		until = m.now.Add(roomPortsAgain)
	} else if sessionport.IsUnsupported(err) { // it has them, but no assistant behind them yet
		until = m.now.Add(roomRetryEvery)
	}
	a.looks.mu.Lock()
	a.looks.noPorts = until
	a.looks.mu.Unlock()
	return until
}

// roomPortsKnownMissing: the host was asked and cannot make rooms.
func (a *runtimeApp) roomPortsKnownMissing() bool {
	a.looks.mu.Lock()
	defer a.looks.mu.Unlock()
	return a.roomClock().Before(a.looks.noPorts)
}

func (a *runtimeApp) roomUnavailable(ctx context.Context, id, problem string) time.Time {
	at := a.roomClock().Add(meetingroom.RoomRetry)
	_, _ = a.setRoom(ctx, id, func(r *docwriter.RoomInfo) {
		r.State, r.Problem, r.Pending, r.RetryAt = string(livealgo.RoomUnavailable), problem, false, at.UTC()
	})
	return at
}

// endRoom tells the room the meeting is over and waits for that turn, three minutes at most; a role that is off ends
// it at once. That the end began is stored before the end batch goes: the host takes nothing for an ended meeting
// without it, and nothing at all three minutes later.
func (a *runtimeApp) endRoom(ctx context.Context, m roomMeeting) time.Time {
	if !m.state.Attending || m.live.FedTo == nil && m.live.Feeding == nil && roomBatchOf(m.live, m.room.SessionID, true).empty() {
		return a.setRoomState(ctx, m.id, livealgo.RoomEnded)
	}
	if m.room.EndingAt.IsZero() {
		room, err := a.setRoom(ctx, m.id, func(r *docwriter.RoomInfo) {
			if r.EndingAt.IsZero() {
				r.EndingAt = m.now.UTC()
			}
		})
		if err != nil {
			return m.now.Add(roomBusyPoll)
		}
		m.room = room
	}
	deadline := m.room.EndingAt.Add(livealgo.FeedEndWait)
	if !m.now.Before(deadline) {
		return a.setRoomState(ctx, m.id, livealgo.RoomEnded)
	}
	if m.live.EndFed {
		st, err := a.sessions.RoomStatus(ctx, m.request())
		if err == nil && (st.State == sessionport.RoomGone || st.State == sessionport.RoomIdle && !st.UpdatedAt.Before(m.live.FedAt)) {
			return a.setRoomState(ctx, m.id, livealgo.RoomEnded)
		}
		return earliest(m.now.Add(roomBusyPoll), deadline)
	}
	return earliest(cmp.Or(a.tellRoom(ctx, m, true), m.now.Add(roomBusyPoll)), deadline)
}

// setRoomState moves the room to a state in which nothing more is due; when to look again if it could not be stored.
func (a *runtimeApp) setRoomState(ctx context.Context, id string, state livealgo.RoomState) time.Time {
	if _, err := a.setRoom(ctx, id, func(r *docwriter.RoomInfo) { r.State, r.Problem, r.Pending = string(state), "", false }); err != nil &&
		!errors.Is(err, docwriter.ErrNotFound) && !docwriter.IsRecordingDeleted(err) {
		return a.roomClock().Add(roomRetryEvery)
	}
	return time.Time{}
}

// setRoom stores a change of the room and tells the apps what they see of it.
func (a *runtimeApp) setRoom(ctx context.Context, id string, fn func(*docwriter.RoomInfo)) (docwriter.RoomInfo, error) {
	docs, ok := a.docs.(interface {
		UpdateRoom(context.Context, string, func(*docwriter.RoomInfo)) (docwriter.RoomInfo, int64, error)
	})
	if !ok {
		return docwriter.RoomInfo{}, errHostCapability
	}
	room, shown, err := docs.UpdateRoom(ctx, id, fn)
	if err == nil && shown != 0 {
		a.publishLiveEvent(id, []string{"room"}, map[string]int64{"room": shown})
	}
	return room, err
}

// updateLive changes live.json with fn, which says whether it changed anything.
func (a *runtimeApp) updateLive(ctx context.Context, id string, fn func(*docwriter.Live) bool) (docwriter.Live, error) {
	docs, ok := a.docs.(interface {
		UpdateLive(context.Context, string, func(*docwriter.Live) (bool, error)) (docwriter.Live, error)
	})
	if !ok {
		return docwriter.Live{}, errHostCapability
	}
	return docs.UpdateLive(ctx, id, func(l *docwriter.Live) (bool, error) { return fn(l), nil })
}

// earliest is the earlier of two times, a zero one counting as none.
func earliest(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}
