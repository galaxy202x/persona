package meetingbook

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type c5eKnowledge struct{ engine *kb.Engine }

func (k c5eKnowledge) Get(context.Context) (*kb.Engine, error) { return k.engine, nil }

type c5eMaterial struct {
	earlier []recordingwire.EarlierMeeting
	arts    []recordingwire.Artifact
	rec     recordingwire.Recording
}

func (m *c5eMaterial) EarlierMaterial(string, string) ([]recordingwire.EarlierMeeting, error) {
	return m.earlier, nil
}
func (m *c5eMaterial) Artifacts(string) ([]recordingwire.Artifact, int64, error) {
	return m.arts, 1, nil
}
func (m *c5eMaterial) MeetingRead(string) (recordingwire.Meeting, recordingwire.Recording, error) {
	return recordingwire.Meeting{}, m.rec, nil
}

var _ RoomMaterialReader = (*c5eMaterial)(nil)

func c5eBackend(material *c5eMaterial, readDoc func(bool) (recordingwire.CaptureDoc, bool, error)) *c5c2Backend {
	ports := &Ports{
		knowledge: c5eKnowledge{engine: &kb.Engine{}},
		room: &roomHostPorts{
			material: func(*kb.Engine) RoomMaterialReader { return material },
			lang:     func(context.Context) i18n.Lang { return i18n.En },
			actionTodo: func(_ context.Context, id string) string {
				if id == "a1" {
					return "done"
				}
				return "open"
			},
			readDoc: func(_ context.Context, _ recordingwire.Recording, _ string, allow bool) (recordingwire.CaptureDoc, bool, error) {
				return readDoc(allow)
			},
		},
	}
	return &c5c2Backend{ports: ports}
}

func TestC5eEarlierRoomToolShowsTodoStateAndSources(t *testing.T) {
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	material := &c5eMaterial{earlier: []recordingwire.EarlierMeeting{{
		ID: "old-1", Name: "Old planning", When: "2026-12-20", Start: start, End: start.Add(time.Hour),
		Minutes: recordingwire.Minutes{
			Attendees: []string{" Ada "},
			Actions:   []recordingwire.MinutesAction{{Who: "Ada", What: "Ship", TodoID: "a1"}},
		},
		Projects: []recordingwire.EarlierProject{{Slug: "proj-1", Name: "Project", Status: "active"}},
	}}}
	backend := c5eBackend(material, nil)
	out, err := backend.EarlierRoomTool(context.Background(), RoomToolDataRequest{RecordingID: "rec-1", Args: json.RawMessage(`{"query":"ship"}`)})
	if err != nil || out.Failed {
		t.Fatalf("EarlierRoomTool = %+v, %v", out, err)
	}
	// The recording extension reads these names for the answers it gives itself (ask_earlier_test.go there).
	const text = `{"earlier_meetings":[{"ID":"old-1","Title":"Old planning","When":"2026-12-20","Attendees":["Ada"],"Points":null,` +
		`"Decisions":null,"Open":null,"Actions":[{"Who":"Ada","What":"Ship","By":"","DueDate":"","Todo":"done"}],` +
		`"Projects":[{"Slug":"proj-1","Name":"Project","Status":"active"}]}]}`
	if out.Text != text {
		t.Fatalf("text = %s\nwant   %s", out.Text, text)
	}
	var envelope struct {
		Earlier []map[string]any `json:"earlier_meetings"`
	}
	if err := json.Unmarshal([]byte(out.Text), &envelope); err != nil {
		t.Fatalf("earlier JSON: %v\n%s", err, out.Text)
	}
	items := envelope.Earlier
	if len(items) != 1 {
		t.Fatalf("items=%d", len(items))
	}
	actions, _ := items[0]["Actions"].([]any)
	if len(actions) != 1 || actions[0].(map[string]any)["Todo"] != "done" {
		t.Fatalf("action state missing: %+v", items[0])
	}
	if want := []recordingwire.AskSource{
		{Kind: recordingwire.KindRecording, ID: "old-1", Name: "Old planning", When: "2026-12-20", Start: start, End: start.Add(time.Hour)},
		{Kind: recordingwire.KindProject, ID: "proj-1", Name: "Project"},
	}; !slices.Equal(out.Sources, want) {
		t.Fatalf("sources = %+v, want %+v", out.Sources, want)
	}
}

func TestC5eArtifactListAndFullUseTheSameBook(t *testing.T) {
	longBody := "BEGIN " + strings.Repeat("x", 500) + " END-MARKER"
	material := &c5eMaterial{arts: []recordingwire.Artifact{{
		N: 1, Kind: recordingwire.ArtifactDoc, Source: recordingwire.ArtifactSourceMagicShare,
		Title: "Runbook", URL: "https://docs.example.com/runbook", Content: longBody,
	}}}
	backend := c5eBackend(material, nil)
	list, err := backend.ArtifactsRoomTool(context.Background(), RoomToolDataRequest{RecordingID: "rec-1", Args: json.RawMessage(`{}`)})
	if err != nil || list.Failed || strings.Contains(list.Text, "END-MARKER") {
		t.Fatalf("list preview leaked the full body or failed: %+v err=%v", list, err)
	}
	full, err := backend.ArtifactsRoomTool(context.Background(), RoomToolDataRequest{RecordingID: "rec-1", Args: json.RawMessage(`{"n":1}`)})
	if err != nil || full.Failed || !strings.Contains(full.Text, "END-MARKER") {
		t.Fatalf("full artifact omitted stored content: %+v err=%v", full, err)
	}
	missing, err := backend.ArtifactsRoomTool(context.Background(), RoomToolDataRequest{RecordingID: "rec-1", Args: json.RawMessage(`{"n":9}`)})
	if err != nil || !missing.Failed || !strings.Contains(missing.Text, "no shared artifact 9") {
		t.Fatalf("missing artifact = %+v err=%v", missing, err)
	}
}

func TestC5eReadDocOwnerFallbackIsBoundToThisMeetingsArtifacts(t *testing.T) {
	material := &c5eMaterial{
		rec: recordingwire.Recording{ID: "rec-1"},
		arts: []recordingwire.Artifact{
			{N: 1, URL: "https://docs.example.com/magic", Source: recordingwire.ArtifactSourceMagicShare},
			{N: 2, URL: "https://docs.example.com/owner", Source: recordingwire.ArtifactSourceChat, OwnerShared: true},
			{N: 3, URL: "https://docs.example.com/guest", Source: recordingwire.ArtifactSourceChat},
		},
	}
	var allowed []bool
	backend := c5eBackend(material, func(allow bool) (recordingwire.CaptureDoc, bool, error) {
		allowed = append(allowed, allow)
		return recordingwire.CaptureDoc{Title: "Doc", URL: "https://docs.example.com/doc", Content: "body"}, true, nil
	})
	call := func(args string) {
		t.Helper()
		out, err := backend.ReadDocRoomTool(context.Background(), RoomToolDataRequest{RecordingID: "rec-1", Args: json.RawMessage(args)})
		if err != nil || out.Failed {
			t.Fatalf("ReadDocRoomTool(%s) = %+v, %v", args, out, err)
		}
	}
	call(`{"artifact":1}`)
	call(`{"artifact":2}`)
	call(`{"artifact":3}`)
	call(`{"url":"https://docs.example.com/magic"}`)
	call(`{"url":"https://docs.example.com/unrelated"}`)
	want := []bool{true, true, false, true, false}
	if len(allowed) != len(want) {
		t.Fatalf("reader calls=%v", allowed)
	}
	for i := range want {
		if allowed[i] != want[i] {
			t.Fatalf("owner fallback calls=%v, want %v", allowed, want)
		}
	}
}

type c5eRuntimeDocCapture struct {
	recordingwire.Capture
	calls int
}

func (c *c5eRuntimeDocCapture) ReadCaptureDoc(context.Context, recordingwire.CaptureKind,
	recordingwire.CaptureDocRead) (recordingwire.CaptureDoc, bool, error) {
	c.calls++
	return recordingwire.CaptureDoc{Title: "Resolved", Content: "runtime resolved"}, true, nil
}

func TestC5eReadDocResolvesRuntimeAtCallTime(t *testing.T) {
	material := &c5eMaterial{
		rec: recordingwire.Recording{ID: "rec-1"},
		arts: []recordingwire.Artifact{{
			N: 1, URL: "https://docs.example.com/runtime", Source: recordingwire.ArtifactSourceMagicShare,
		}},
	}
	var runtime *RecordingRuntime
	backend := c5eBackend(material, nil)
	backend.ports.room.readDoc = nil
	backend.ports.room.runtime = func() *RecordingRuntime { return runtime }
	req := RoomToolDataRequest{RecordingID: "rec-1", Args: json.RawMessage(`{"artifact":1}`)}

	if _, err := backend.ReadDocRoomTool(context.Background(), req); !errors.Is(err, ErrHostPortUnavailable) {
		t.Fatalf("before runtime assignment err=%v, want unavailable", err)
	}
	capture := &c5eRuntimeDocCapture{}
	runtime = NewRecordingRuntime(true, WriterCandidate, nil)
	runtime.capture = capture
	out, err := backend.ReadDocRoomTool(context.Background(), req)
	if err != nil || out.Failed || capture.calls != 1 || !strings.Contains(out.Text, "runtime resolved") {
		t.Fatalf("after runtime assignment out=%+v err=%v capture calls=%d", out, err, capture.calls)
	}
}
