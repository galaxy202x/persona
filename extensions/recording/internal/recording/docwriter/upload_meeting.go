package docwriter

import (
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
	matwire "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo/wire"
)

// Attendance problem codes mirrored from recordingwire.
const (
	AttendanceUnknownRole = "unknown_role"
	AttendanceNotMeeting  = "not_meeting"
	AttendanceBadSession  = "bad_session"

	maxSessionIDRunes = 200
)

// Transcription problem codes mirrored from recordingwire.
const (
	TranscriptionUnavailable = "unavailable"
	TranscriptionNotMeeting  = "not_meeting"
	TranscriptionDevice      = "device"
	TranscriptionHub         = "hub"
)

func normalizeTranscriptionMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case TranscriptionDevice:
		return TranscriptionDevice
	case TranscriptionHub:
		return TranscriptionHub
	}
	return ""
}

// normalizeUploadAttendance settles the upload's attendance, attending session
// and room role exactly as the legacy writer does. roomPresent reports whether
// the meeting already has a room block or this upload carries one; when true
// the top-level attendance fields are cleared and ignored.
func normalizeUploadAttendanceFull(u materialalgo.Upload, req *PutRecordingRequest, roomPresent bool) (role, problem string, session *SessionRef) {
	rawRole := strings.ToLower(strings.TrimSpace(req.Attendance))
	rawSession := req.AttendingSession
	switch {
	case req.AttendanceBad:
		problem = AttendanceUnknownRole
	case rawRole == "" || rawRole == "off":
		problem = ""
	case rawRole != "listener" && rawRole != "participant":
		problem = AttendanceUnknownRole
	case u.Kind != materialalgo.KindMeeting:
		problem = AttendanceNotMeeting
	case req.AttendingSessionBad:
		problem = AttendanceBadSession
	}
	if problem != "" {
		if roomPresent {
			return "", problem, nil
		}
		return "", problem, nil
	}
	if rawRole == "" || rawRole == "off" {
		if roomPresent {
			return "", problem, nil
		}
		return "", problem, nil
	}
	if rawSession != nil {
		ref := SessionRef{MachineID: matwire.MachineID(strings.TrimSpace(string(rawSession.MachineID))), SessionID: matwire.SessionID(strings.TrimSpace(string(rawSession.SessionID)))}
		switch {
		case (ref.MachineID == "") != (ref.SessionID == ""),
			utf8.RuneCountInString(string(ref.MachineID)) > maxSessionIDRunes,
			utf8.RuneCountInString(string(ref.SessionID)) > maxSessionIDRunes:
			if roomPresent {
				return "", AttendanceBadSession, nil
			}
			return "", AttendanceBadSession, nil
		case ref.MachineID != "":
			session = &ref
		}
	}
	if roomPresent {
		return "", problem, nil
	}
	return rawRole, problem, session
}

// uploadRoomRole normalizes req.Room's attendance (notes allowed besides
// participant/listener/off), mirroring uploadRoomRole.
func uploadRoomRole(req *PutRecordingRequest, kind materialalgo.UploadKind) (role, problem string) {
	if req.Room == nil {
		return "", ""
	}
	if req.Room.Bad {
		return "", AttendanceUnknownRole
	}
	raw := strings.ToLower(strings.TrimSpace(req.Room.Attendance))
	switch {
	case raw == "" || raw == "off":
		return "", ""
	case raw != "notes" && raw != "listener" && raw != "participant":
		return "", AttendanceUnknownRole
	case kind != materialalgo.KindMeeting:
		return "", AttendanceNotMeeting
	}
	return raw, ""
}

// applyUploadMeeting mutates meeting.json's raw map for the upload's room,
// first private mark and transcription block. It returns whether the document
// changed and the bumped part names. end is where the recording ends once it is
// complete, hubReady whether the hub can transcribe it.
func applyUploadMeeting(meet *rawMeeting, req *PutRecordingRequest, u materialalgo.Upload, end float64, hubReady func() bool, now time.Time) (changed bool, parts []string, room bool, roomProblem, transMode, transProblem string) {
	meet.meeting = ensureMeetingMap(meet.meeting)
	existingRoom, _ := meet.room()
	room = existingRoom != nil || req.Room != nil
	if req.Room != nil {
		role, problem := uploadRoomRole(req, u.Kind)
		roomProblem = problem
		rawRoom, ok := meet.meeting["room"]
		obj := map[string]json.RawMessage{}
		if ok && len(rawRoom) > 0 && string(rawRoom) != "null" {
			_ = json.Unmarshal(rawRoom, &obj)
		}
		if obj == nil {
			obj = map[string]json.RawMessage{}
		}
		if _, ok := obj["state"]; !ok {
			obj["state"] = json.RawMessage(`"none"`)
		}
		before, _ := json.Marshal(obj["attendance"])
		if b, err := json.Marshal(role); err == nil && string(before) != string(b) {
			obj["attendance"] = b
			changed = true
			parts = append(parts, partRoom)
		}
		if !ok || string(rawRoom) == "null" {
			changed = true
			if !containsPart(parts, partRoom) {
				parts = append(parts, partRoom)
			}
		}
		if changed {
			if raw, err := json.Marshal(obj); err == nil {
				meet.meeting["room"] = raw
			}
		}
	} else if existingRoom != nil {
		rawRoom := meet.meeting["room"]
		obj := map[string]json.RawMessage{}
		_ = json.Unmarshal(rawRoom, &obj)
		if obj != nil {
			before, _ := json.Marshal(obj["attendance"])
			if string(before) != `""` && string(before) != "null" {
				obj["attendance"] = json.RawMessage(`""`)
				if raw, err := json.Marshal(obj); err == nil {
					meet.meeting["room"] = raw
					changed = true
					parts = append(parts, partRoom)
				}
			}
		}
	}
	if req.PrivateSet && u.Kind == materialalgo.KindMeeting {
		cur, _ := meet.private()
		if cur == nil {
			raw, _ := json.Marshal(req.Private)
			meet.meeting["private"] = raw
			changed = true
			parts = append(parts, partPrivate)
		}
	}
	transMode, transProblem = applyUploadTranscription(meet, req, u, end, hubReady, now, &changed, &parts)
	return changed, parts, room, roomProblem, transMode, transProblem
}

// applyUploadCapture stores what an upload says of the meeting's server-side capture. An upload fills in what it knows:
// an empty value leaves the stored one, the participants are replaced whole, and the owner is kept once. The block is
// the manager's own, so a change raises no part's revision.
func applyUploadCapture(meet *rawMeeting, c *materialalgo.Capture) (bool, error) {
	obj, _, err := rawObject(meet.meeting, "capture")
	if err != nil {
		return false, err
	}
	before, err := json.Marshal(obj)
	if err != nil {
		return false, err
	}
	for key, value := range map[string]string{
		"kind": string(c.Kind), "meeting_id": string(c.MeetingID), "meeting_no": c.MeetingNo,
		"bot_open_id": string(c.BotOpenID), "page_token": c.PageToken,
		"card_message_id": string(c.CardMessageID), "card_chat_id": string(c.CardChatID),
	} {
		if value != "" {
			setJSONString(obj, key, value)
		}
	}
	if _, kept := obj["owner"]; !kept && c.Owner != "" {
		setJSONString(obj, "owner", string(c.Owner))
	}
	for key, at := range map[string]time.Time{"joined_at": c.JoinedAt, "owner_asked_at": c.OwnerAskedAt} {
		if !at.IsZero() {
			if err := putRaw(obj, key, at); err != nil {
				return false, err
			}
		}
	}
	delete(obj, "participants")
	if len(c.Participants) > 0 {
		if err := putRaw(obj, "participants", c.Participants); err != nil {
			return false, err
		}
	}
	after, err := json.Marshal(obj)
	if err != nil || string(before) == string(after) {
		return false, err
	}
	meet.meeting["capture"] = after
	return true, nil
}

// applyUploadTranscription settles who transcribes a meeting at the first upload that says, for good: the phone when
// the hub was asked and cannot now.
func applyUploadTranscription(meet *rawMeeting, req *PutRecordingRequest, u materialalgo.Upload, end float64, hubReady func() bool, now time.Time, changed *bool, parts *[]string) (string, string) {
	asked := normalizeTranscriptionMode(req.Transcription)
	cur, _ := meet.transcription()
	mode := TranscriptionDevice
	if cur != nil && cur.Mode != "" {
		mode = cur.Mode
	}
	if u.Kind != materialalgo.KindMeeting {
		if asked == TranscriptionHub && (cur == nil || cur.Mode == "") {
			return mode, TranscriptionNotMeeting
		}
		return mode, ""
	}
	if cur == nil || cur.Mode == "" {
		if asked == "" {
			return mode, ""
		}
		problem := ""
		mode = asked
		if mode == TranscriptionHub && !hubReady() {
			mode, problem = TranscriptionDevice, TranscriptionUnavailable
		}
		next := &transcriptionInfo{Mode: mode}
		applyTranscriptionUploadFields(next, req, end, now)
		if raw, err := json.Marshal(next); err == nil {
			meet.meeting["transcription"] = raw
			*changed = true
			*parts = append(*parts, partTranscription)
		}
		return mode, problem
	}
	problem := ""
	if asked == TranscriptionHub && cur.Mode != TranscriptionHub {
		problem = TranscriptionUnavailable
	}
	if cur.Mode == TranscriptionHub {
		before, _ := json.Marshal(cur)
		applyTranscriptionUploadFields(cur, req, end, now)
		after, _ := json.Marshal(cur)
		if string(before) != string(after) {
			if raw, err := json.Marshal(cur); err == nil {
				meet.meeting["transcription"] = raw
				*changed = true
				*parts = append(*parts, partTranscription)
			}
		}
	}
	return mode, problem
}

func applyTranscriptionUploadFields(t *transcriptionInfo, req *PutRecordingRequest, end float64, now time.Time) {
	if req.Complete {
		if t.CompleteAt.IsZero() {
			t.CompleteAt = now.UTC()
		}
		if t.End == 0 && end > 0 {
			t.End = end
		}
	}
}

func ensureMeetingMap(m map[string]json.RawMessage) map[string]json.RawMessage {
	if m == nil {
		return map[string]json.RawMessage{}
	}
	return m
}

func containsPart(parts []string, want string) bool {
	for _, p := range parts {
		if p == want {
			return true
		}
	}
	return false
}
