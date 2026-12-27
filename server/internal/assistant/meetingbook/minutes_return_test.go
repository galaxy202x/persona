package meetingbook

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const returnRecID = "22222222-2222-4222-8222-222222222222"

// returnHost is the notification side of the host: what went to the phone, to Feishu and to the plugin channels.
type returnHost struct {
	C5c2Assistant
	notify   assistantwire.NotifyResult
	phone    []string
	feishu   []string
	channels []string
	web      string // the owner's web address, "" when there is none
	links    []string
	bodies   map[string]string // by destination
}

func (h *returnHost) MainSession(context.Context) (string, string) { return "m1", "main" }
func (h *returnHost) Notify(_ context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error) {
	h.phone, h.links = append(h.phone, n.ID), append(h.links, n.Link)
	h.said(DestinationPhone, n.Body)
	return h.notify, nil
}
func (h *returnHost) NoteCard(context.Context, string, assistantwire.Notification, assistantwire.NotifyResult) {
}
func (h *returnHost) WebBase(context.Context) string { return h.web }
func (h *returnHost) said(to, body string) {
	if h.bodies == nil {
		h.bodies = map[string]string{}
	}
	h.bodies[to] = body
}
func (h *returnHost) FeishuPushKeyed(_ context.Context, _, _, _, body, key string) error {
	h.feishu = append(h.feishu, key)
	h.said(DestinationFeishu, body)
	return nil
}
func (h *returnHost) ChannelPushTo(_ context.Context, _, _, title, body, _ string, _ func(string) bool) (map[string]error, error) {
	h.channels = append(h.channels, title)
	h.said(DestinationChannels, body)
	return nil, nil
}

func writeRecordingFile(t *testing.T, store *kb.Store, id, name string, value any) {
	t.Helper()
	dir := filepath.Join(store.Dir, kb.KindRecording, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

type returnBench struct {
	store   *kb.Store
	host    *returnHost
	capture recordingwire.Capture
	backend *c5c2Backend
}

func newReturnBench(t *testing.T, device string, capture *recordingwire.MeetingCapture) *returnBench {
	t.Helper()
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	writeRecordingFile(t, store, returnRecID, "meta.json", recordingwire.Recording{
		ID: returnRecID, Kind: kb.RecordingMeeting, Device: device, StartedAt: now.Add(-time.Hour), Complete: true, Updated: now})
	writeRecordingFile(t, store, returnRecID, "meeting.json", recordingwire.Meeting{Capture: capture})
	devices := 1
	b := &returnBench{store: store, host: &returnHost{notify: assistantwire.NotifyResult{OK: true, Devices: &devices}}}
	ports := &Ports{knowledge: c5eKnowledge{engine: &kb.Engine{Store: store}}}
	runtime := NewRecordingRuntime(true, WriterCandidate, ports)
	ports = ports.WithC5c2Assistant(b.host).WithRoomHost(moduleswitch.Set{},
		func(context.Context) i18n.Lang { return i18n.En }, nil, func() *RecordingRuntime { return runtime })
	b.capture, b.backend = runtime.Capture(), &c5c2Backend{ports: ports}
	return b
}

func (b *returnBench) minutes(t *testing.T, version int) {
	t.Helper()
	writeRecordingFile(t, b.store, returnRecID, "minutes.json", recordingwire.Minutes{Version: version, Title: "Planning"})
}

func (b *returnBench) deliver(t *testing.T, kind, key string) DeliverResult {
	t.Helper()
	out, err := b.backend.Deliver(t.Context(), DeliverRequest{
		Kind: kind, OccurrenceKey: key, Title: "Minutes are ready", Body: "Planning",
		Destinations: []string{DestinationPhone, DestinationFeishu, DestinationChannels},
		DomainRef:    DomainRef{RecordingID: returnRecID}, RecordingID: returnRecID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The minutes of a meeting a bot attended go into that meeting's own card (its registered handler), in place of the
// general Feishu notice; the phone and the plugin channels are told as for any recording.
func TestBotMinutesReturnToTheirCapture(t *testing.T) {
	b := newReturnBench(t, recordingwire.DeviceLark, &recordingwire.MeetingCapture{
		Kind: recordingwire.CaptureKindLark, Owner: "ou_owner", CardMessageID: "om_card"})
	var versions []int
	b.capture.RegisterMinutesHandler(recordingwire.CaptureKindLark, func(_ context.Context, r recordingwire.Recording, m recordingwire.Minutes) bool {
		if r.ID != returnRecID || r.Conv == nil || r.Conv.Capture == nil || r.Conv.Capture.Owner != "ou_owner" || r.Conv.Capture.CardMessageID != "om_card" {
			t.Errorf("the handler got %+v, want the recording with its stored owner and card", r)
		}
		versions = append(versions, m.Version)
		return true
	})
	b.minutes(t, 1)
	b.deliver(t, DeliverMinutes, "minutes_1")
	b.minutes(t, 2)
	b.deliver(t, DeliverMinutes, "minutes_2")
	if !slices.Equal(versions, []int{1, 2}) {
		t.Fatalf("versions returned = %v, want each version once", versions)
	}
	if len(b.host.feishu) != 0 {
		t.Fatalf("general Feishu notices = %v, want none beside the meeting's own card", b.host.feishu)
	}
	if len(b.host.phone) != 2 || len(b.host.channels) != 2 {
		t.Fatalf("phone = %v, channels = %v, want both told of both versions", b.host.phone, b.host.channels)
	}
}

func TestMinutesReturnKeepsThePreviousTargets(t *testing.T) {
	lark := &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, Owner: "ou_owner"}
	for _, tc := range []struct {
		name            string
		device          string
		capture         *recordingwire.MeetingCapture
		kind            string
		held, noMinutes bool
		returned        int
		feishu          int
	}{
		{name: "a phone recording", device: "phone", kind: DeliverMinutes, feishu: 1},
		{name: "failed minutes", device: recordingwire.DeviceLark, capture: lark, kind: DeliverMinutesFailed, feishu: 1},
		{name: "a notice held back", device: recordingwire.DeviceLark, capture: lark, kind: DeliverMinutes, held: true},
		{name: "minutes that cannot be read", device: recordingwire.DeviceLark, capture: lark, kind: DeliverMinutes, noMinutes: true},
		{name: "a bot recording known by its device only", device: recordingwire.DeviceLark, kind: DeliverMinutes, returned: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newReturnBench(t, tc.device, tc.capture)
			returned := 0
			b.capture.RegisterMinutesHandler(recordingwire.CaptureKindLark, func(context.Context, recordingwire.Recording, recordingwire.Minutes) bool {
				returned++
				return true
			})
			if tc.held {
				b.host.notify = assistantwire.NotifyResult{OK: true, Held: true}
			}
			if !tc.noMinutes {
				b.minutes(t, 1)
			}
			out := b.deliver(t, tc.kind, "k")
			if returned != tc.returned || len(b.host.feishu) != tc.feishu {
				t.Fatalf("returned = %d, general Feishu notices = %d, want %d and %d", returned, len(b.host.feishu), tc.returned, tc.feishu)
			}
			if out.Unknown != tc.noMinutes {
				t.Fatalf("unknown = %v, want %v", out.Unknown, tc.noMinutes)
			}
		})
	}
}

// upsertBridge is the extension's side of an artifact upload: what reaches it is what is stored.
type upsertBridge struct {
	recoveryCaptureBridge
	stored []recordingwire.ArtifactUpsert
}

func (b *upsertBridge) RegisterMinutesHandler(recordingwire.CaptureKind, func(context.Context, recordingwire.Recording, recordingwire.Minutes) bool) {
}
func (b *upsertBridge) UpsertArtifact(_ context.Context, _ string, in recordingwire.ArtifactUpsert) (recordingwire.Artifact, bool, error) {
	b.stored = append(b.stored, in)
	return recordingwire.Artifact{ID: in.ID, Content: in.Content, UnreadableReason: in.UnreadableReason}, true, nil
}

type brokenKnowledge struct{}

func (brokenKnowledge) Get(context.Context) (*kb.Engine, error) {
	return nil, errors.New("knowledge base is unavailable")
}

// What the bot read with the owner's authorization is filtered before it is stored; what it read as itself is not.
func TestOwnerReadDocumentsAreFilteredBeforeTheyAreStored(t *testing.T) {
	const secretURL, plainURL = "https://docs.example.test/docx/secretdoc", "https://docs.example.test/docx/plaindoc"
	const body = "Roadmap\n[用户原话] a private remark\nShip on Tuesday" // i18n-ignore: the label of a private profile line
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutItem(&kb.Item{Kind: kb.KindDoc, ID: "secretdoc", Title: "Pay review", URL: secretURL, Sensitive: true}); err != nil {
		t.Fatal(err)
	}
	engine := &kb.Engine{Store: store}
	for _, tc := range []struct {
		name            string
		knowledge       Knowledge
		url             string
		owner           bool
		content, reason string
		refused         bool
	}{
		{name: "sensitive, as the owner", knowledge: c5eKnowledge{engine: engine}, url: secretURL, owner: true, reason: sensitiveMeetingDocReason},
		{name: "ordinary, as the owner", knowledge: c5eKnowledge{engine: engine}, url: plainURL, owner: true, content: "Roadmap\nShip on Tuesday"},
		{name: "as the bot", knowledge: c5eKnowledge{engine: engine}, url: secretURL, content: body},
		{name: "as the owner, filter unavailable", knowledge: brokenKnowledge{}, url: plainURL, owner: true, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := NewRecordingRuntime(true, WriterCandidate, &Ports{knowledge: tc.knowledge})
			runtime.BindCandidateRun("run-1", 1)
			bridge := &upsertBridge{}
			if err := runtime.BindCandidateCapture("run-1", 1, bridge); err != nil {
				t.Fatal(err)
			}
			_, _, err := runtime.Capture().UpsertArtifact(t.Context(), returnRecID, recordingwire.ArtifactUpsert{
				ID: "share:1", Kind: recordingwire.ArtifactDoc, URL: tc.url, Content: body, UsedOwnerToken: tc.owner})
			if tc.refused {
				if err == nil || len(bridge.stored) != 0 {
					t.Fatalf("stored %+v, err = %v, want nothing stored", bridge.stored, err)
				}
				return
			}
			if err != nil || len(bridge.stored) != 1 {
				t.Fatalf("stored = %+v, err = %v", bridge.stored, err)
			}
			if got := bridge.stored[0]; got.Content != tc.content || got.UnreadableReason != tc.reason {
				t.Fatalf("stored content = %q, reason = %q, want %q, %q", got.Content, got.UnreadableReason, tc.content, tc.reason)
			}
		})
	}
}

// Outside the apps a page of theirs is opened at the owner's web address, and is not named when there is none. The phone
// gets the page itself, and a notice without one, or with a whole address, is told as it is.
func TestNoticesLinkToTheOwnersWebAddress(t *testing.T) {
	page := deeplink.Recording(returnRecID)
	for _, tc := range []struct{ name, web, link, copied string }{
		{"a web address", "https://persona.example.com/", page, "Planning\nhttps://persona.example.com" + page},
		{"a web address with a path", "https://example.com/persona", page, "Planning\nhttps://example.com/persona" + page},
		{"no web address", "", page, "Planning"},
		{"no link", "https://persona.example.com", "", "Planning"},
		{"a whole address", "https://persona.example.com", "https://example.com/doc", "Planning\nhttps://example.com/doc"},
		{"a whole address, no web address", "", "https://example.com/doc", "Planning\nhttps://example.com/doc"},
	} {
		for _, kind := range []string{DeliverMinutes, DeliverMinutesFailed, DeliverDayRecap} {
			t.Run(tc.name+" "+kind, func(t *testing.T) {
				b := newReturnBench(t, "phone", nil)
				b.host.web = tc.web
				if _, err := b.backend.Deliver(t.Context(), DeliverRequest{
					Kind: kind, OccurrenceKey: "k", Title: "Ready", Body: "Planning", Link: tc.link,
					Destinations: []string{DestinationPhone, DestinationFeishu, DestinationChannels},
					DomainRef:    DomainRef{RecordingID: returnRecID}, RecordingID: returnRecID,
				}); err != nil {
					t.Fatal(err)
				}
				want := map[string]string{DestinationPhone: "Planning", DestinationFeishu: tc.copied, DestinationChannels: tc.copied}
				if !maps.Equal(b.host.bodies, want) {
					t.Errorf("told %q, want %q", b.host.bodies, want)
				}
				if !slices.Equal(b.host.links, []string{tc.link}) {
					t.Errorf("the phone opens %q, want %q", b.host.links, tc.link)
				}
			})
		}
	}
}
