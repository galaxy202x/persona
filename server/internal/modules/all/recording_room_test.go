//go:build !persona_without_recording && !persona_core_only

package all

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// roomComputer is the assistant's one computer: it starts a room, lists it as idle and takes what is sent to it.
type roomComputer struct {
	assistant.Hub
	sent chan map[string]any
}

func (h *roomComputer) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "Alex Example", Locale: "en", KB: &assistantwire.KBSettings{},
		Assistant: assistantwire.Placement{MachineID: "m1", Machines: []string{"m1"}}}, nil
}
func (h *roomComputer) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (h *roomComputer) Tell(string, any) error                         { return nil }
func (h *roomComputer) Broadcast(context.Context, assistant.Broadcast) {}
func (h *roomComputer) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (h *roomComputer) DeviceCall(_ context.Context, c assistant.DeviceCall) (json.RawMessage, error) {
	raw, err := json.Marshal(c.Params)
	if err != nil {
		return nil, err
	}
	var p map[string]any
	_ = json.Unmarshal(raw, &p)
	switch c.Method {
	case assistant.DeviceDevicesList:
		return json.RawMessage(`{"devices":[{"id":"m1","name":"Mac","online":true,"reachable":true}]}`), nil
	case assistantwire.DeviceAssistantGuestPrepare:
		return json.Marshal(map[string]any{"cwd": "/home/a/" + p["dir"].(string), "kind": p["kind"], "start_ids": true, "max_tools": 24})
	case assistantwire.DeviceAssistantSend:
		return json.Marshal(map[string]any{"session_id": p["new_session_id"]})
	case assistantwire.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": []map[string]any{{"machine_id": "m1", "assistant": true, "status": "idle",
			"session_id": meetingbook.MeetingRoomSessionID(endedMeeting), "updated_at": time.Now().UTC()}}})
	case assistantwire.DeviceSessionSendOnce:
		h.sent <- p
	}
	return json.RawMessage(`{}`), nil
}

const endedMeeting = "66666666-6666-4666-8666-666666666666"

// The host takes the end batch of a meeting that is over only once meeting.json says the end began. The extension's
// process ends such a meeting here through the assistant's own rules; only the computer is made up, and the socket's
// routes, which the Manager's bridge serves in a build (extmgr has its own tests for them).
func TestTheHostTakesTheExtensionsEndBatch(t *testing.T) {
	kbDir := t.TempDir()
	files, err := kb.NewStore(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	at := filepath.Join(files.Dir, kb.KindRecording, endedMeeting)
	put := func(name string, value any) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(os.MkdirAll(at, 0o700), os.WriteFile(filepath.Join(at, name), raw, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	rec := recordingwire.Recording{ID: endedMeeting, Kind: kb.RecordingMeeting, Title: "Weekly", Revision: 1, StartedAt: now.Add(-time.Hour), Updated: now}
	room := recordingwire.MeetingRoom{Attendance: "listener", State: recordingwire.RoomStarting}
	put("meta.json", rec)
	put("meeting.json", recordingwire.Meeting{Room: &room})

	computer := &roomComputer{sent: make(chan map[string]any, 8)}
	store := &platformtest.MemStore{}
	if err := store.PutSetting(t.Context(), settings.ProfileKey, assistant.Settings{MachineID: "m1", Main: "main"}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{Hub: computer, Store: func() assistant.Store { return store },
		KB: &knowledge.Options{Dir: kbDir}, Modules: []modapi.Module{}, Logf: t.Logf})
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = assistant.NewBusHub(assistant.BusOptions{}).Serve(ctx, svc)
	})
	svc.RecordingRuntime().BindCandidateRun("run", 1)
	svc.RecordingRuntime().SetCandidateReady("run", 1, true)
	host := svc.RecordingBridge().(*meetingbook.Ports).HostC5c2Port().(interface {
		EnsureRoom(context.Context, meetingbook.DomainRef) (meetingbook.EnsureRoomResult, error)
		RoomStatus(context.Context, meetingbook.RoomRequest) (meetingbook.RoomStatusResult, error)
		SendBound(context.Context, meetingbook.SendBoundRequest) (meetingbook.BoundSendResult, error)
	})
	made, err := host.EnsureRoom(t.Context(), meetingbook.DomainRef{RecordingID: endedMeeting})
	if err != nil || made.Session == nil {
		t.Fatalf("EnsureRoom = %+v, %v", made, err)
	}
	room.State, room.Started, room.Told = recordingwire.RoomReady, true, "listener"
	room.MachineID, room.SessionID = made.Session.MachineID, made.Session.SessionID
	rec.EndedAt, rec.Complete = &now, true
	put("meta.json", rec)
	put("meeting.json", recordingwire.Meeting{Room: &room})
	put("live.json", map[string]any{"segments": []map[string]any{{"start": 1, "end": 2, "text": "Ship on Friday"}}})

	engine := &kb.Engine{Store: files, Logf: t.Logf}
	documents := meetingbook.NewSessionHandler(
		func(context.Context) (recordingwire.KBDocStore, error) { return kbdocadapt.New(engine), nil },
		func(context.Context) (any, error) { return engine.RecordingCore(), nil })
	mux := http.NewServeMux()
	mux.Handle("/", documents)
	mux.HandleFunc("/session/room/status", roomRoute(t, host.RoomStatus))
	mux.HandleFunc("/session/bound/send", roomRoute(t, host.SendBound))
	dir, err := os.MkdirTemp("", "room-") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	process := startRecordingC5cChild(t, filepath.Join(dir, "ext.sock"), socket, dir)
	initializeRecordingC5cChild(t, process)
	select {
	case got := <-computer.sent:
		id, _ := got["client_msg_id"].(string)
		text, _ := got["text"].(string)
		source, _ := got["message_source"].(map[string]any)
		if !strings.HasSuffix(id, "-end") || !strings.Contains(text, "Ship on Friday") || source["kind"] != "meeting" ||
			got["session_id"] != room.SessionID {
			t.Fatalf("the room got %v, want the end batch as the meeting's", got)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the host took no end batch")
	}
}

// roomRoute serves one of the host's room operations as the Manager's bridge does.
func roomRoute[In, Out any](t *testing.T, op func(context.Context, In) (Out, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in In
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		out, err := op(r.Context(), in)
		if err != nil {
			t.Logf("%s: %v", r.URL.Path, err)
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "room_closed", "message": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}
}
