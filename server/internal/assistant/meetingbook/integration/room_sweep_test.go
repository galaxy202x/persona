package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	_ "github.com/nwverse/persona/server/internal/modules/all" // links the recording program
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// roomHub is the hub of an assistant whose computer deletes meeting rooms.
type roomHub struct{ deleted chan string }

func (h *roomHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "Alex Example", Locale: "en", KB: &w.KBSettings{}}, nil
}
func (h *roomHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (h *roomHub) DeviceCall(_ context.Context, c assistant.DeviceCall) (json.RawMessage, error) {
	if c.Method == w.DeviceAssistantGuestDelete {
		raw, _ := json.Marshal(c.Params)
		h.deleted <- string(raw)
	}
	return json.RawMessage(`{}`), nil
}
func (h *roomHub) Tell(string, any) error                         { return nil }
func (h *roomHub) Broadcast(context.Context, assistant.Broadcast) {}
func (h *roomHub) InboxChanged(context.Context, w.InboxChanged)   {}
func (h *roomHub) CredentialRevoked(context.Context, string) (bool, error) {
	return false, nil
}
func (h *roomHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (h *roomHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}

// Deleting a recording runs the assistant's own sweep: the room of a trimmed recording is deleted on its computer, that
// of a meeting in progress stays.
func TestDeletingARecordingSweepsTheRoomsLeft(t *testing.T) {
	const (
		gone = "11111111-1111-4111-8111-111111111111"
		cut  = "22222222-2222-4222-8222-222222222222"
		live = "33333333-3333-4333-8333-333333333333"
	)
	dir := t.TempDir()
	store, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	put := func(id string, trimmed *time.Time, room string) {
		t.Helper()
		at := filepath.Join(store.Dir, kb.KindRecording, id)
		if err := os.MkdirAll(at, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]any{
			"meta.json": recordingwire.Recording{ID: recordingwire.ID(id), Kind: kb.RecordingMeeting, StartedAt: now.Add(-time.Hour),
				Updated: now, Complete: trimmed != nil, TrimmedAt: trimmed},
			"meeting.json": recordingwire.Meeting{Room: &recordingwire.MeetingRoom{State: recordingwire.RoomReady, Started: true, MachineID: "m1", SessionID: room}},
		} {
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(at, name), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	put(gone, nil, "")
	put(cut, &now, "room-cut")
	put(live, nil, "room-live")

	hub, st := &roomHub{deleted: make(chan string, 8)}, &platformtest.MemStore{}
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

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/kb/recordings/"+gone, nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body)
	}
	select {
	case raw := <-hub.deleted:
		var got struct {
			Dir     string `json:"dir"`
			Session string `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(raw), &got); err != nil || got.Session != "room-cut" || filepath.Base(got.Dir) != cut {
			t.Fatalf("deleted %s (%v), want the trimmed recording's room", raw, err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the trimmed recording's room was not deleted")
	}
	select {
	case raw := <-hub.deleted:
		t.Fatalf("deleted %s too, want only the trimmed recording's room", raw)
	case <-time.After(200 * time.Millisecond):
	}
}
