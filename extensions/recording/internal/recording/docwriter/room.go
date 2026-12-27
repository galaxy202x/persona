package docwriter

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// UpdateRoom changes recording id's room with fn, which may run again when another write came first. What fn does not
// know of the stored room stays. shown is the room's new revision when the apps can see the change, else 0.
// ErrNotFound: the recording is not a room meeting.
func (s *Service) UpdateRoom(ctx context.Context, id string, fn func(*RoomInfo)) (room RoomInfo, shown int64, err error) {
	did, err := domainID(id)
	if err != nil {
		return RoomInfo{}, 0, err
	}
	_, _, err = s.commitMeeting(ctx, did, "", func(rec *rawMeeting) (kbdoc.Commit, bool, error) {
		shown = 0
		cur, err := rec.room()
		if err != nil {
			return kbdoc.Commit{}, false, err
		}
		if cur == nil {
			return kbdoc.Commit{}, false, ErrNotFound
		}
		room = *cur
		fn(&room)
		if room == *cur {
			return kbdoc.Commit{}, false, nil
		}
		stored, _, err := rawObject(rec.meeting, partRoom)
		if err != nil {
			return kbdoc.Commit{}, false, err
		}
		before, after, err := roomFields(*cur, room)
		if err != nil {
			return kbdoc.Commit{}, false, err
		}
		for key := range before {
			delete(stored, key)
		}
		for key, value := range after {
			stored[key] = value
		}
		raw, err := json.Marshal(stored)
		if err != nil {
			return kbdoc.Commit{}, false, err
		}
		rec.meeting[partRoom] = raw
		if roomShown(*cur) != roomShown(room) {
			if err := bumpMeetingRevs(rec.meeting, partRoom); err != nil {
				return kbdoc.Commit{}, false, err
			}
			shown = rec.revs()[partRoom]
		}
		return rec.meetingCommit(did), true, nil
	})
	if err != nil {
		return RoomInfo{}, 0, err
	}
	return room, shown, nil
}

func roomFields(before, after RoomInfo) (b, a map[string]json.RawMessage, err error) {
	for _, one := range []struct {
		room RoomInfo
		into *map[string]json.RawMessage
	}{{before, &b}, {after, &a}} {
		raw, err := json.Marshal(one.room)
		if err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(raw, one.into); err != nil {
			return nil, nil, err
		}
	}
	return b, a, nil
}

// roomShown is what the apps see of a room.
func roomShown(r RoomInfo) RoomInfo {
	return RoomInfo{Attendance: r.Attendance, State: r.State, Problem: r.Problem, MachineID: r.MachineID,
		SessionID: r.SessionID, Started: r.Started}
}
