package sessionport

import (
	"context"
	"net/http"
	"time"
)

// The meeting's room conversation: the host makes it, says how it is and compacts it.
const (
	pathRoomEnsure  = "/session/room/ensure"
	pathRoomStatus  = "/session/room/status"
	pathRoomCompact = "/session/room/compact"
)

// BoundSourceMeeting marks a message to the room as the meeting's, not the owner's.
const BoundSourceMeeting = "meeting"

// What the room can take now.
const (
	RoomIdle    = "idle"
	RoomBusy    = "busy"
	RoomOffline = "offline"
	RoomGone    = "gone"
)

// Why there is no room now; any other unavailable problem is tried again.
const (
	RoomReady              = "ready"
	RoomMachineOffline     = "machine_offline"
	RoomNodeTooOld         = "node_too_old"
	RoomRuntimeUnsupported = "runtime_unsupported"
)

// How a compaction is, and what came of asking for one.
const (
	CompactionRunning  = "running"
	CompactionDone     = "done"
	CompactStarted     = "started"
	CompactNotRunning  = "not_running"
	CompactRefused     = "refused"
	CompactUnsupported = "unsupported"
	CompactUnknown     = "unknown"
)

type ensureRoomResult struct {
	State   string      `json:"state"`
	Problem string      `json:"problem,omitempty"`
	Session *SessionRef `json:"session,omitempty"`
}

// EnsureRoomResult is the recording's room, or why there is none now.
type EnsureRoomResult = ensureRoomResult

type roomRequest struct {
	DomainRef DomainRef  `json:"domain_ref"`
	Target    SessionRef `json:"target"`
}

// RoomRequest names a recording's room.
type RoomRequest = roomRequest

type roomCompaction struct {
	State     string    `json:"state"`
	Error     string    `json:"error,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
}

// RoomCompaction is the room's last compaction.
type RoomCompaction = roomCompaction

type roomStatusResult struct {
	State         string          `json:"state"`
	Running       bool            `json:"running"`
	UpdatedAt     time.Time       `json:"updated_at,omitzero"`
	ContextTokens int32           `json:"context_tokens,omitempty"`
	Compaction    *RoomCompaction `json:"compaction,omitempty"`
}

// RoomStatusResult is how the room is.
type RoomStatusResult = roomStatusResult

type compactRoomResult struct {
	State string `json:"state"`
}

// CompactRoomResult is what came of asking for a compaction.
type CompactRoomResult = compactRoomResult

// EnsureRoom makes the recording's one room or finds it: asking again never makes a second. ctx's deadline is its limit.
func (c *Client) EnsureRoom(ctx context.Context, recording string) (EnsureRoomResult, error) {
	var out EnsureRoomResult
	err := c.callOn(ctx, c.ownLimit(ctx), pathRoomEnsure, domainRef{RecordingID: recording}, &out)
	return out, err
}

// RoomStatus says how the room is.
func (c *Client) RoomStatus(ctx context.Context, req RoomRequest) (RoomStatusResult, error) {
	var out RoomStatusResult
	err := c.call(ctx, pathRoomStatus, req, &out)
	return out, err
}

// CompactRoom asks for the room to be compacted, with ctx's deadline as its limit.
func (c *Client) CompactRoom(ctx context.Context, req RoomRequest) (CompactRoomResult, error) {
	var out CompactRoomResult
	err := c.callOn(ctx, c.ownLimit(ctx), pathRoomCompact, req, &out)
	return out, err
}

// IsNoPort reports a host that does not know the asked port: an older one has no such path.
func IsNoPort(err error) bool {
	e := AsError(err)
	return e != nil && e.status == http.StatusNotFound
}

// IsUnsupported reports a host that knows the port and has nothing behind it, for now or in this build.
func IsUnsupported(err error) bool {
	e := AsError(err)
	return e != nil && e.code == "unsupported"
}

// IsRefused reports a host's plain no: nothing was done.
func IsRefused(err error) bool {
	e := AsError(err)
	return e != nil && (e.status >= 400 && e.status < 500 || e.status == http.StatusServiceUnavailable)
}
