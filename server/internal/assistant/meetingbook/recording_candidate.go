package meetingbook

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// MeetingTurnToolRefusal is the writer-independent meeting turn policy. The caller supplies the authoritative resident
// turn-running observation; no recording Layer or candidate process health takes part in this decision.
func MeetingTurnToolRefusal(running bool, readErr error, name string, lang i18n.Lang) (proto.ToolResult, bool) {
	if readErr != nil {
		return proto.TextResult("tool unavailable for the moment: "+name, true), true
	}
	if !running || meetingTurnReadTool(name) {
		return proto.ToolResult{}, false
	}
	return proto.TextResult(i18n.T(lang, "assistant-meeting_feed.tool_needs_user", i18n.Args{"tool": name}), true), true
}

func meetingTurnReadTool(name string) bool {
	switch name {
	case "kb_search", "kb_list", "kb_get", "task_list", "task_get", "todo_list", "todo_get",
		"todo_repositories_get", "agents_list", "agent_read", "conversations_list", "conversation_read",
		"machines_list", "list_followups":
		return true
	default:
		return false
	}
}

// CandidateRoomSendError refuses a message of the owner's into a meeting's room: while the selected candidate is not
// ready, and once the meeting is over (knowledge says so; what cannot be read refuses nothing), when the apps write in
// its follow-up instead. An unknown ordinary session is not a recording room and is allowed.
//
// When the guest book cannot be read and the candidate is not ready, it decides as before #41755 retired the legacy
// layer: listed (read only then) is the session list's own row. A row that shows a meeting room (its origin or its room
// folder) is refused as a room. Any other conversation sends: an ordinary one, a plain guest's (its guest folder is no
// room, and its guest rules apply later) and one the list does not show, since refusing those would refuse ordinary
// conversations too.
func CandidateRoomSendError(ctx context.Context, rooms Port, ready bool, machine, session string, lang i18n.Lang, listed func() (proto.Session, bool), knowledge Knowledge) error {
	recording, found, err := rooms.RoomOf(ctx, machine, session)
	if ready {
		if err != nil || !found || !roomOverFor(ctx, knowledge, recording, session) {
			return nil
		}
		return &rpc.Error{Code: assistantwire.CodeMeetingEnded, Message: i18n.T(lang, "assistant-meeting.meeting_ended")}
	}
	if err != nil {
		row, ok := listed()
		found = ok && (row.Origin == sessionauth.OriginMeeting || sessionauth.IsMeetingRoomCwd(row.Cwd))
	}
	if !found {
		return nil
	}
	// Coded, so the hub shows these words (an uncoded error reaches the person as a generic failure).
	return &rpc.Error{Code: assistantwire.CodeBadRequest, Message: i18n.T(lang, "assistant-meeting.room_send_unavailable")}
}
