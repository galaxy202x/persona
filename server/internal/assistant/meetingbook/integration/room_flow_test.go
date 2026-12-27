package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// roomNode is the hub of an assistant whose one computer starts rooms, and keeps what it was asked.
type roomNode struct {
	roomHub
	mu    sync.Mutex
	calls map[string][]map[string]any
}

func (h *roomNode) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "Alex Example", Locale: "en", KB: &w.KBSettings{},
		Assistant: w.Placement{MachineID: "m1", Machines: []string{"m1"}}}, nil
}

func (h *roomNode) DeviceCall(ctx context.Context, c assistant.DeviceCall) (json.RawMessage, error) {
	raw, err := json.Marshal(c.Params)
	if err != nil {
		return nil, err
	}
	var p map[string]any
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.calls[c.Method] = append(h.calls[c.Method], p)
	h.mu.Unlock()
	switch c.Method {
	case assistant.DeviceDevicesList:
		return json.RawMessage(`{"devices":[{"id":"m1","name":"Mac","online":true,"reachable":true}]}`), nil
	case w.DeviceAssistantGuestPrepare:
		return json.Marshal(map[string]any{"cwd": "/home/a/" + p["dir"].(string), "kind": p["kind"], "start_ids": true, "max_tools": 24})
	case w.DeviceAssistantSend:
		return json.Marshal(map[string]any{"session_id": p["new_session_id"]})
	}
	return h.roomHub.DeviceCall(ctx, c)
}

func (h *roomNode) asked(method string) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls[method]
}

// putRoomMeeting stores a meeting under way, as change has it, with its room.
func putRoomMeeting(t *testing.T, store *kb.Store, id string, room *recordingwire.MeetingRoom, change func(*recordingwire.Recording)) {
	t.Helper()
	now := time.Now().UTC()
	rec := recordingwire.Recording{ID: recordingwire.ID(id), Kind: kb.RecordingMeeting, Title: "Weekly", StartedAt: now.Add(-time.Hour), Updated: now}
	change(&rec)
	at := filepath.Join(store.Dir, kb.KindRecording, id)
	if err := os.MkdirAll(at, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]any{"meta.json": rec, "meeting.json": recordingwire.Meeting{Room: room}} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(at, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A meeting's room from its start to its deletion, through the assistant as it runs.
func TestAMeetingsRoomFromItsStartToItsDeletion(t *testing.T) {
	const id, other = "44444444-4444-4444-8444-444444444444", "55555555-5555-4555-8555-555555555555"
	dir := t.TempDir()
	store, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	put := func(id string, room *recordingwire.MeetingRoom, change func(*recordingwire.Recording)) {
		t.Helper()
		putRoomMeeting(t, store, id, room, change)
	}
	underWay := func(*recordingwire.Recording) {}
	put(id, &recordingwire.MeetingRoom{Attendance: "listener", State: recordingwire.RoomStarting}, underWay)
	put(other, nil, underWay)

	hub := &roomNode{roomHub: roomHub{deleted: make(chan string, 8)}, calls: map[string][]map[string]any{}}
	st := &platformtest.MemStore{}
	if err := st.PutSetting(t.Context(), settings.ProfileKey, assistant.Settings{MachineID: "m1", Main: "main"}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st },
		KB: &knowledge.Options{Dir: dir}, Modules: []modapi.Module{}, Logf: t.Logf})
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := assistant.NewBusHub(assistant.BusOptions{}).Serve(ctx, svc); !errors.Is(err, context.Canceled) {
			t.Errorf("stop the assistant: Serve = %v, want context.Canceled", err)
		}
	})
	svc.RecordingRuntime().BindCandidateRun("run", 1)
	svc.RecordingRuntime().SetCandidateReady("run", 1, true)
	if !svc.RecordingRuntime().Ready() {
		t.Skip("recording is not in this build")
	}
	port := svc.RecordingBridge().(*meetingbook.Ports).HostC5c2Port().(interface {
		EnsureRoom(context.Context, meetingbook.DomainRef) (meetingbook.EnsureRoomResult, error)
		SendBound(context.Context, meetingbook.SendBoundRequest) (meetingbook.BoundSendResult, error)
	})

	ref := meetingbook.DomainRef{RecordingID: id}
	made, err := port.EnsureRoom(t.Context(), ref)
	if err != nil || made.State != meetingbook.RoomReady {
		t.Fatalf("EnsureRoom = %+v, %v", made, err)
	}
	prepared, started := hub.asked(w.DeviceAssistantGuestPrepare), hub.asked(w.DeviceAssistantSend)
	if len(prepared) != 1 || prepared[0]["kind"] != "meeting" || len(started) != 1 || started[0]["guest"].(map[string]any)["kind"] != "meeting" {
		t.Fatalf("prepared %v, started %v", prepared, started)
	}
	room := func(change func(*recordingwire.MeetingRoom)) *recordingwire.MeetingRoom {
		rm := &recordingwire.MeetingRoom{Attendance: "listener", State: recordingwire.RoomReady, Started: true,
			MachineID: made.Session.MachineID, SessionID: made.Session.SessionID}
		change(rm)
		return rm
	}
	send := func(msg string) error {
		_, err := port.SendBound(t.Context(), meetingbook.SendBoundRequest{DomainRef: ref, Target: *made.Session,
			Mode: meetingbook.BoundModeRoom, Source: meetingbook.BoundSourceMeeting, ClientMessageID: msg, Text: "New lines"})
		return err
	}
	owner := func() error {
		_, err := svc.SendParams(t.Context(), w.SendParams{MachineID: made.Session.MachineID, SessionID: made.Session.SessionID,
			Params: map[string]any{"text": "And the budget?"}})
		return err
	}

	put(id, room(func(*recordingwire.MeetingRoom) {}), underWay)
	if err := send("batch-1"); err != nil {
		t.Fatal(err)
	}
	batches := hub.asked(w.DeviceSessionSendOnce)
	if len(batches) != 1 || batches[0]["message_source"].(map[string]any)["kind"] != "meeting" || batches[0]["session_id"] != made.Session.SessionID {
		t.Fatalf("the batch went as %v", batches)
	}
	if err := owner(); err != nil {
		t.Fatalf("the owner's message while it records: %v", err)
	}

	over := func(r *recordingwire.Recording) { at := time.Now().UTC(); r.EndedAt, r.Complete = &at, true }
	put(id, room(func(rm *recordingwire.MeetingRoom) { rm.EndingAt = time.Now() }), over)
	if err := send("batch-end"); err != nil {
		t.Fatalf("the end batch: %v", err)
	}
	var refused *rpc.Error
	if err := owner(); !errors.As(err, &refused) || refused.Code != w.CodeMeetingEnded {
		t.Fatalf("the owner's message once it is over: %v, want meeting_ended", err)
	}
	put(id, room(func(rm *recordingwire.MeetingRoom) { rm.State = recordingwire.RoomEnded }), over)
	if err := send("batch-late"); !errors.Is(err, meetingbook.ErrRoomClosed) || len(hub.asked(w.DeviceSessionSendOnce)) != 2 {
		t.Fatalf("after the end: %v, %d sent", err, len(hub.asked(w.DeviceSessionSendOnce)))
	}

	put(id, room(func(rm *recordingwire.MeetingRoom) { rm.State = recordingwire.RoomEnded }), func(r *recordingwire.Recording) {
		over(r)
		r.TrimmedAt = r.EndedAt
	})
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/kb/recordings/"+other, nil) // runs the sweep
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body)
	}
	select {
	case raw := <-hub.deleted:
		var got map[string]string
		if err := json.Unmarshal([]byte(raw), &got); err != nil || got["session_id"] != made.Session.SessionID || got["dir"] != prepared[0]["dir"] {
			t.Fatalf("deleted %s (%v), want the room in %v", raw, err, prepared[0]["dir"])
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the room was not deleted")
	}
}
