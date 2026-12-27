package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// launcherComputers are two computers with Claude Code; the assistant is on the one named.
type launcherComputers struct {
	roomNode
	assistant atomic.Value
}

func (h *launcherComputers) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "Alex Example", Locale: "en", KB: &w.KBSettings{},
		Assistant: w.Placement{MachineID: h.assistant.Load().(string), Machines: []string{"m1", "m2"}}}, nil
}

func (h *launcherComputers) DeviceCall(ctx context.Context, c assistant.DeviceCall) (json.RawMessage, error) {
	switch c.Method {
	case assistant.DeviceDevicesList:
		return json.RawMessage(`{"devices":[{"id":"m1","name":"One","online":true,"reachable":true,"model_configuration":true},` +
			`{"id":"m2","name":"Two","online":true,"reachable":true,"model_configuration":true}]}`), nil
	case w.DeviceLaunchersList:
		return json.Marshal(map[string]any{"launchers": []proto.Launcher{{Name: "claude", Agent: "claude", Source: "zshrc", Assistant: true}}})
	}
	return h.roomNode.DeviceCall(ctx, c)
}

// A room stays on the computer it was started on. Asked for again after the assistant moved, it starts on what that
// computer has, not on what the assistant's new one has.
func TestARoomStartsOnALauncherOfItsOwnComputer(t *testing.T) {
	const id = "77777777-7777-4777-8777-777777777777"
	dir := t.TempDir()
	files, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	putRoomMeeting(t, files, id, &recordingwire.MeetingRoom{Attendance: "listener", State: recordingwire.RoomStarting}, func(*recordingwire.Recording) {})
	hub := &launcherComputers{roomNode: roomNode{roomHub: roomHub{deleted: make(chan string, 1)}, calls: map[string][]map[string]any{}}}
	hub.assistant.Store("m1")
	st := &platformtest.MemStore{}
	if err := st.PutSetting(t.Context(), settings.ProfileKey, assistant.Settings{Main: "main"}); err != nil {
		t.Fatal(err)
	}
	launchers := func(share string) {
		t.Helper()
		var list []models.StoredLauncher
		for name, machine := range map[string]string{"claude-one": "m1", "claude-two": "m2"} {
			list = append(list, models.StoredLauncher{Share: share, ScopeMachines: []string{machine}, ManagedLauncher: proto.ManagedLauncher{
				Name: name, Agent: "claude", BaseURL: "https://" + name + ".example.test", Model: "claude-sonnet-4-5"}})
		}
		if err := st.PutSetting(t.Context(), models.LaunchersManagedKey, list); err != nil {
			t.Fatal(err)
		}
	}
	launchers("all")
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
	req := httptest.NewRequest(http.MethodPut, "/api/v1/model-config/purposes/"+recordingwire.PurposeMeetingRoom,
		strings.NewReader(`{"revision":0,"provider":"launcher.claude-two","fallbacks":[{"provider":"launcher.claude-one"}]}`))
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	if svc.ServeHTTP(rec, req); rec.Code != http.StatusOK {
		t.Fatalf("choose the room's launchers = %d: %s", rec.Code, rec.Body)
	}
	launchers("selected") // from now on each is for one computer only
	port := svc.RecordingBridge().(*meetingbook.Ports).HostC5c2Port().(interface {
		EnsureRoom(context.Context, meetingbook.DomainRef) (meetingbook.EnsureRoomResult, error)
	})
	ensure := func() {
		t.Helper()
		got, err := port.EnsureRoom(t.Context(), meetingbook.DomainRef{RecordingID: id})
		if err != nil || got.Session == nil || got.Session.MachineID != "m1" {
			t.Fatalf("EnsureRoom = %+v, %v; want the room on m1", got, err)
		}
	}
	ensure()
	hub.assistant.Store("m2")
	ensure()
	for i, start := range hub.asked(w.DeviceAssistantSend) {
		if start["launcher"] != "claude-one" {
			t.Errorf("start %d on m1 is on launcher %v, which m1 does not have", i+1, start["launcher"])
		}
	}
}
