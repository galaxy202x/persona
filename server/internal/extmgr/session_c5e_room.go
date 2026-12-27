package extmgr

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
)

// Wave C5e read-only room data. These routes are not Hub API routes: the recording extension reaches them over its
// per-run session UDS. In addition to the recording-only grant, they require the grant's process generation to equal
// the Manager's current candidate generation, so a late request from an exited process cannot read as the new run.

const c5eRoomArgsMost = 64 << 10

const (
	c5eRoomEarlierPath   = "/session/recording/room/earlier"
	c5eRoomArtifactsPath = "/session/recording/room/artifacts"
	c5eRoomReadDocPath   = "/session/recording/room/read-doc"
)

type c5eRoomToolBackend interface {
	EarlierRoomTool(context.Context, meetingbook.RoomToolDataRequest) (meetingbook.RoomToolDataResult, error)
	ArtifactsRoomTool(context.Context, meetingbook.RoomToolDataRequest) (meetingbook.RoomToolDataResult, error)
	ReadDocRoomTool(context.Context, meetingbook.RoomToolDataRequest) (meetingbook.RoomToolDataResult, error)
}

func (b *sessionBridge) registerC5eRoomRoutes(mux *http.ServeMux) {
	mux.HandleFunc(c5eRoomEarlierPath, serveRoom(b, validRoomTool, c5eRoomToolBackend.EarlierRoomTool))
	mux.HandleFunc(c5eRoomArtifactsPath, serveRoom(b, validRoomTool, c5eRoomToolBackend.ArtifactsRoomTool))
	mux.HandleFunc(c5eRoomReadDocPath, serveRoom(b, validRoomTool, c5eRoomToolBackend.ReadDocRoomTool))
	mux.HandleFunc(roomEnsurePath, serveRoom(b, meetingbook.DomainRef.Valid, roomBackend.EnsureRoom))
	mux.HandleFunc(roomStatusPath, serveRoom(b, meetingbook.RoomRequest.Valid, roomBackend.RoomStatus))
	mux.HandleFunc(roomCompactPath, serveRoom(b, meetingbook.RoomRequest.Valid, roomBackend.CompactRoom))
}

func validRoomTool(req meetingbook.RoomToolDataRequest) bool {
	return meetingbook.DomainRef{RecordingID: req.RecordingID}.Valid() && len(req.Args) <= c5eRoomArgsMost
}

func (b *sessionBridge) grantRunGeneration(g *bridgeGrant) uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return g.runGeneration
}

func (b *sessionBridge) authorizeC5eRoom(w http.ResponseWriter, r *http.Request) (*bridgeGrant, bool) {
	g, ok := b.authorizeC5c2(w, r)
	if !ok {
		return nil, false
	}
	b.c5c2Mu.RLock()
	current := b.c5c2ProcessGeneration
	b.c5c2Mu.RUnlock()
	bound := b.grantRunGeneration(g)
	if current == nil || bound == 0 {
		writeDomainBridgeError(w, http.StatusForbidden, "generation_unavailable", "the recording run generation is not bound")
		return nil, false
	}
	generation := current()
	if generation == 0 || generation != bound {
		writeDomainBridgeError(w, http.StatusForbidden, "generation_mismatch", "the recording run generation is not current")
		return nil, false
	}
	return g, true
}

// The meeting's room: made once, asked how it is, compacted (docs/assistant/meeting-minutes.md "The room conversation").
const (
	roomEnsurePath  = "/session/room/ensure"
	roomStatusPath  = "/session/room/status"
	roomCompactPath = "/session/room/compact"
)

type roomBackend interface {
	EnsureRoom(context.Context, meetingbook.DomainRef) (meetingbook.EnsureRoomResult, error)
	RoomStatus(context.Context, meetingbook.RoomRequest) (meetingbook.RoomStatusResult, error)
	CompactRoom(context.Context, meetingbook.RoomRequest) (meetingbook.CompactRoomResult, error)
}

// serveRoom answers a room request of the current recording run with op.
func serveRoom[Backend, In, Out any](b *sessionBridge, valid func(In) bool, op func(Backend, context.Context, In) (Out, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireMethod(w, r, http.MethodPost) {
			return
		}
		if _, ok := b.authorizeC5eRoom(w, r); !ok {
			return
		}
		var req In
		if !decodeC5c2Request(w, r, &req) {
			return
		}
		if !valid(req) {
			writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "the recording (and the room) are required and bounded; args are too large")
			return
		}
		backend, ok := b.c5c2Backend().(Backend)
		if !ok {
			c5c2Unsupported(w)
			return
		}
		out, err := op(backend, r.Context(), req)
		if err != nil {
			writeC5c2BackendError(w, err)
			return
		}
		writeSessionResult(w, http.StatusOK, out)
	}
}
