package meetingbook

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrRoomClosed refuses what would start a turn in a meeting's room that may take none.
var ErrRoomClosed = errors.New("the meeting's room takes no more messages")

const (
	// roomClosingWait is how long after the meeting's end began (room.ending_at) the extension may still send: its end
	// batch, and what goes before it (docs/assistant/meeting-minutes.md "The meeting's end").
	roomClosingWait = 3 * time.Minute
	roomCompactWait = time.Minute // for the node's answer to assistant.compact
)

// roomOver: recording rec's meeting is over for its room.
func roomOver(rec recordingwire.Recording, room recordingwire.MeetingRoom) bool {
	return roomEnded(rec, room) || !room.EndingAt.IsZero() || rec.EndedAt != nil && rec.Complete
}

// roomEnded: nothing goes into the room any more, the end batch neither.
func roomEnded(rec recordingwire.Recording, room recordingwire.MeetingRoom) bool {
	return rec.Trimmed() || room.State == recordingwire.RoomEnded || room.State == recordingwire.RoomDeleted
}

func (b *c5c2Backend) meetingRead(ctx context.Context, recording string) (recordingwire.Meeting, recordingwire.Recording, error) {
	if b.ports.knowledge == nil {
		return recordingwire.Meeting{}, recordingwire.Recording{}, ErrHostPortUnavailable
	}
	return meetingRead(ctx, b.ports.knowledge, recording)
}

// meetingRead is recording's meeting.json and upload: ErrRoomClosed when it is gone, ErrHostPortUnavailable when it
// cannot be read now.
func meetingRead(ctx context.Context, knowledge Knowledge, recording string) (recordingwire.Meeting, recordingwire.Recording, error) {
	e, err := knowledge.Get(ctx)
	if err != nil || e == nil {
		return recordingwire.Meeting{}, recordingwire.Recording{}, ErrHostPortUnavailable
	}
	m, rec, err := e.MeetingRead(recording)
	switch {
	case errors.Is(err, recordingwire.ErrRecordingDeleted), errors.Is(err, kbwire.ErrNotFound):
		return m, rec, ErrRoomClosed
	case err != nil:
		return m, rec, ErrHostPortUnavailable
	}
	return m, rec, nil
}

// meetingToAttend is the recording a room may be started for: a room meeting under way that Persona attends.
func (b *c5c2Backend) meetingToAttend(ctx context.Context, recording string) (recordingwire.Recording, error) {
	m, rec, err := b.meetingRead(ctx, recording)
	if err != nil {
		return rec, err
	}
	if m.Room == nil || !rec.Attending() || roomOver(rec, *m.Room) {
		return rec, ErrRoomClosed
	}
	return rec, nil
}

// roomTaking is the recording whose room may be given a message of the extension's now: target is the room its
// meeting.json names, Persona attends, and the meeting is not over or its end is still being told.
func (b *c5c2Backend) roomTaking(ctx context.Context, recording string, target SessionRef) (recordingwire.Recording, error) {
	m, rec, err := b.meetingRead(ctx, recording)
	if err != nil {
		return rec, err
	}
	if m.Room == nil || m.Room.SessionID != target.SessionID || !rec.Attending() {
		return rec, ErrRoomClosed
	}
	if room := *m.Room; roomOver(rec, room) &&
		(roomEnded(rec, room) || room.EndingAt.IsZero() || !time.Now().Before(room.EndingAt.Add(roomClosingWait))) {
		return rec, ErrRoomClosed
	}
	return rec, nil
}

// roomTargetOf is the host, for a target that is the recording's room.
func (b *c5c2Backend) roomTargetOf(ctx context.Context, req RoomRequest) (MeetingRoomHost, error) {
	a, err := b.assistant()
	if err != nil {
		return nil, err
	}
	if !b.boundTargetAllowed(ctx, a, req.DomainRef.RecordingID, BoundModeRoom, req.Target) {
		return nil, ErrBoundTargetForbidden
	}
	return b.roomHost()
}

// RoomStatus says how the recording's room is: whether it can take a message, and its last compaction.
func (b *c5c2Backend) RoomStatus(ctx context.Context, req RoomRequest) (RoomStatusResult, error) {
	host, err := b.roomTargetOf(ctx, req)
	if err != nil {
		return RoomStatusResult{}, err
	}
	machine := host.CanonicalMachine(req.Target.MachineID)
	if ours, online := host.AttendeeMachine(ctx, machine); !ours || !online {
		return RoomStatusResult{State: RoomStateOffline}, nil
	}
	row, found, err := host.AttendeeRow(ctx, machine, req.Target.SessionID)
	switch {
	case err != nil:
		return RoomStatusResult{}, ErrHostPortUnavailable
	case !found:
		return RoomStatusResult{State: RoomStateGone}, nil
	}
	out := RoomStatusResult{State: RoomStateIdle, Running: row.Status != proto.StatusOffline, UpdatedAt: row.UpdatedAt,
		ContextTokens: row.ContextTokens}
	if roomBusy(row) {
		out.State = RoomStateBusy
	}
	if c := row.Compaction; c != nil {
		out.Compaction = &RoomCompaction{State: c.State, Error: c.Error, StartedAt: c.StartedAt}
	}
	return out, nil
}

// roomBusy: the room can take no message now: a turn runs or is about to, something waits on it, or it is compacted.
func roomBusy(row proto.Session) bool {
	return roomTurnWorking(row) || row.Status == proto.StatusBlocked || row.Status == proto.StatusUnknown || row.Status == "" ||
		row.PendingInteractions > 0 || row.State == proto.StateNeedsYou || row.BackgroundWorking || row.TurnErrorResumes
}

// CompactRoom asks for the room's conversation to be compacted in place, only while its process runs. How it goes is
// the room's status to tell.
func (b *c5c2Backend) CompactRoom(ctx context.Context, req RoomRequest) (CompactRoomResult, error) {
	host, err := b.roomTargetOf(ctx, req)
	if err != nil {
		return CompactRoomResult{}, err
	}
	if rec, err := b.roomTaking(ctx, req.DomainRef.RecordingID, req.Target); err != nil {
		return CompactRoomResult{}, err
	} else if rec.EndedAt != nil || roomOver(rec, *rec.Conv.Room) {
		return CompactRoomResult{}, ErrRoomClosed // nothing comes after a meeting's end to compact for
	}
	ctx, cancel := context.WithTimeout(ctx, roomCompactWait)
	defer cancel()
	err = host.Call(ctx, req.Target.MachineID, assistantwire.DeviceAssistantCompact,
		map[string]any{"session_id": req.Target.SessionID, "only_running": true}, nil)
	return CompactRoomResult{State: roomCompactState(err)}, nil
}

func roomCompactState(err error) string {
	var re *rpc.Error
	switch {
	case err == nil:
		return RoomCompactStarted
	case errors.As(err, &re) && re.Code == "not_running":
		return RoomCompactNotRunning
	case models.IsUnknownMethod(err), strings.Contains(err.Error(), "guest conversation runs on Claude Code only"),
		strings.Contains(err.Error(), "lost its record on this computer"): // it would run the room without its restrictions
		return RoomCompactUnsupported
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled), !errors.Is(err, rpc.ErrNotWritten) &&
		(errors.Is(err, rpc.ErrClosed) || re != nil && re.Message == rpc.ErrClosed.Error()):
		return RoomCompactUnknown // the node may have taken it
	}
	return RoomCompactRefused
}

// roomOverFor: session is recording's room and its meeting is over, or it is no longer the recording's room.
func roomOverFor(ctx context.Context, knowledge Knowledge, recording, session string) bool {
	m, rec, err := meetingRead(ctx, knowledge, recording)
	if err != nil {
		return errors.Is(err, ErrRoomClosed)
	}
	return m.Room == nil || m.Room.SessionID != session || roomOver(rec, *m.Room)
}
