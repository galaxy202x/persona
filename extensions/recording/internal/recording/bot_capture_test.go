package recordingext

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/audioport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/kbport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/transcribeport"
	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/sdk/go/wire"
)

const botMeeting = "0f8fad5b-d9cb-469f-a165-70867728950e"

// captureHost is the host behind the bridge socket as a bot's meeting needs it: any number of recordings, the seconds
// of audio it holds for each and the owner's reminder settings. It counts what is read of each recording.
type captureHost struct {
	mu                 sync.Mutex
	recs               map[kbdoc.DomainID]*hostRecord
	reads              map[string]int
	lists              int
	audio              map[string]float64
	transcribesNothing bool // its chosen service is not there
	textDays           int
	reminders          []string
	language           string                       // the owner's, "ja" when empty
	delivered          []sessionport.DeliverRequest // every notice, as the host gets it
	answers            func(slot string) string     // the model's, by slot; outside mu, as it may take its time
	broken             string                       // requests that end so fail
	room               *roomHost                    // the assistant's part for meetings' rooms; nil: a host without it
}

type hostRecord struct {
	rev   int64
	parts map[kbdoc.DocKind][]byte
	files map[string][]byte
}

func newCaptureHost(t *testing.T) *captureHost {
	t.Helper()
	h := &captureHost{recs: map[kbdoc.DomainID]*hostRecord{}, reads: map[string]int{}, audio: map[string]float64{}}
	dir, err := os.MkdirTemp("", "bot") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	for _, env := range [][2]string{{kbport.EnvSocket, kbport.EnvToken}, {audioport.EnvSocket, audioport.EnvToken}, {transcribeport.EnvSocket, transcribeport.EnvToken}} {
		t.Setenv(env[0], socket)
		t.Setenv(env[1], "grant")
	}
	return h
}

// start is the program as production builds it, over what the host holds.
func (h *captureHost) start(t *testing.T) *runtimeApp {
	t.Helper()
	app, err := newRuntimeApp(nil, "token")
	if err != nil {
		t.Fatal(err)
	}
	app.guardAutoEnd = time.Millisecond
	return app
}

func (h *captureHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.answers != nil && strings.HasSuffix(r.URL.Path, "/session/assigned-model") {
		var in struct {
			Slot string `json:"slot"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		_ = json.NewEncoder(w).Encode(map[string]any{"text": h.answers(in.Slot), "model": "m", "stop_reason": "end_turn"})
		return
	}
	if h.room != nil && h.room.serve(w, r) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.broken != "" && strings.HasSuffix(r.URL.Path, h.broken) {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	refuse := func(status int, code kbdoc.ErrorCode) {
		w.WriteHeader(status)
		answer(map[string]any{"error": code, "message": "no"})
	}
	if r.URL.Path == transcribeport.PathInfo {
		if h.transcribesNothing {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		answer(wire.TranscriptionInfo{Protocol: wire.TranscriptionProtocol, Features: []string{wire.TranscriptionLive}})
		return
	}
	if r.URL.Path == audioport.PathState || r.URL.Path == audioport.PathSync {
		held := int64(h.audio[r.URL.Query().Get("id")] * audioRate)
		spans := [][2]int64{}
		if held > 0 {
			spans = append(spans, [2]int64{0, held})
		}
		answer(map[string]any{"spans": spans, "gaps": [][2]int64{}, "confirmed_to": held})
		return
	}
	var body json.RawMessage
	_ = json.NewDecoder(r.Body).Decode(&body)
	var in struct {
		ID       string        `json:"id"`
		DomainID string        `json:"domain_id"`
		File     string        `json:"file"`
		Kind     kbdoc.DocKind `json:"kind"`
		Data     []byte        `json:"data"`
		Key      string        `json:"occurrence_key"`
	}
	_ = json.Unmarshal(body, &in)
	id := kbdoc.DomainID(in.DomainID + in.ID)
	rec := h.recs[id]
	switch strings.TrimPrefix(r.URL.Path, "/recording/kbdoc") {
	case "/session/policy-snapshot":
		answer(map[string]any{"guard": map[string]any{"quiet_seconds": 1200, "limit_seconds": 10800, "auto_end": false},
			"owner": map[string]any{"text_days": h.textDays, "language": cmp.Or(h.language, "ja")}})
	case "/session/deliver":
		h.reminders = append(h.reminders, in.Key)
		var notice sessionport.DeliverRequest
		_ = json.Unmarshal(body, &notice)
		h.delivered = append(h.delivered, notice)
		results := []map[string]string{}
		for _, to := range notice.Destinations {
			results = append(results, map[string]string{"destination": to, "state": "sent"})
		}
		answer(map[string]any{"accepted": true, "results": results})
	case "/list":
		h.lists++
		page := kbdoc.ListPage{}
		for id, rec := range h.recs {
			page.Items = append(page.Items, kbdoc.Snapshot{DomainID: id, Revision: rec.rev})
		}
		answer(page)
	case "/read-snapshot":
		h.reads[string(id)]++
		if rec == nil {
			refuse(http.StatusNotFound, kbdoc.CodeNotFound)
			return
		}
		s := kbdoc.Snapshot{DomainID: id, Revision: rec.rev}
		for kind, raw := range rec.parts {
			s.Parts = append(s.Parts, kbdoc.DocPart{Kind: kind, Content: raw})
		}
		answer(s)
	case "/read-part":
		if rec == nil || rec.parts[in.Kind] == nil {
			refuse(http.StatusNotFound, kbdoc.CodeNotFound)
			return
		}
		answer(kbdoc.DocPart{Kind: in.Kind, Content: rec.parts[in.Kind]})
	case "/commit":
		var c kbdoc.Commit
		_ = json.Unmarshal(body, &c)
		if rec == nil {
			rec = &hostRecord{parts: map[kbdoc.DocKind][]byte{}, files: map[string][]byte{}}
			h.recs[c.DomainID] = rec
		}
		if c.BaseRevision != rec.rev {
			refuse(http.StatusConflict, kbdoc.CodeConflict)
			return
		}
		rec.rev++
		for _, p := range c.Docs {
			rec.parts[p.Kind] = p.Content
		}
		answer(kbdoc.CommitReceipt{DomainID: c.DomainID, Revision: rec.rev})
	case "/aux/read", "/aux/write":
		if rec == nil {
			refuse(http.StatusNotFound, kbdoc.CodeNotFound)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/write") {
			rec.files[in.File] = in.Data
		}
		data, found := rec.files[in.File]
		answer(map[string]any{"found": found, "data": data, "sha256": fmt.Sprintf("%x", sha256.Sum256(data)), "bytes": len(data)})
	case "/read-book", "/update-book", "/put-asset", "/get-asset":
		var in struct {
			Book    kbdoc.BookName  `json:"book"`
			AssetID kbdoc.AssetID   `json:"asset_id"`
			Patch   kbdoc.BookPatch `json:"patch"`
			Asset   kbdoc.AssetPut  `json:"asset"`
		}
		_ = json.Unmarshal(body, &in)
		name := string(in.Book) + string(in.Patch.Book) + string(in.AssetID) + string(in.Asset.ID)
		switch {
		case rec == nil:
			refuse(http.StatusNotFound, kbdoc.CodeNotFound)
		case strings.HasSuffix(r.URL.Path, "/update-book"):
			rec.files[name] = in.Patch.Data
			answer(map[string]any{"revision": in.Patch.Revision + 1})
		case strings.HasSuffix(r.URL.Path, "/put-asset"):
			rec.files[name] = in.Asset.Data
			answer(kbdoc.AssetRef{ID: in.Asset.ID, Kind: in.Asset.Kind, MIME: in.Asset.MIME, Bytes: int64(len(in.Asset.Data)), Revision: 1})
		case rec.files[name] == nil:
			refuse(http.StatusNotFound, kbdoc.CodeNotFound)
		case strings.HasSuffix(r.URL.Path, "/read-book"):
			answer(kbdoc.BookPatch{Book: in.Book, Revision: 1, Data: rec.files[name]})
		default:
			answer(kbdoc.AssetChunk{Data: rec.files[name]})
		}
	default:
		refuse(http.StatusNotFound, kbdoc.CodeNotFound)
	}
}

// doc is one stored document of recording id, decoded.
func (h *captureHost) doc(t *testing.T, id string, kind kbdoc.DocKind) map[string]any {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string]any{}
	if rec := h.recs[kbdoc.DomainID(id)]; rec != nil && rec.parts[kind] != nil {
		if err := json.Unmarshal(rec.parts[kind], &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func (h *captureHost) told() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.reminders)
}

// botUpload is a bot's upload in the shape the host's capture bridge sends it.
func botUpload(revision int, attendance string, more map[string]any) map[string]any {
	u := map[string]any{
		"revision": revision, "started_at": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "duration": 3600,
		"language": "", "device": "lark", "title": "Weekly", "bookmarks": nil, "segments": []any{}, "complete": false,
		"kind": "meeting", "transcription": "hub", "room": map[string]any{"attendance": attendance},
		"capture": map[string]any{"kind": "lark", "meeting_id": "m-1"},
	}
	for k, v := range more {
		u[k] = v
	}
	return u
}

// send makes one authorized request of handler h and decodes its answer.
func send(t *testing.T, h http.Handler, method, path string, body any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body)
	}
	out := map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func upload(t *testing.T, app *runtimeApp, id string, u map[string]any) map[string]any {
	t.Helper()
	return send(t, app.capture.Handler(), http.MethodPut, "/capture/recordings/"+id, u)
}

func TestABotMeetingKeepsWhatItsUploadSays(t *testing.T) {
	host := newCaptureHost(t)
	app := host.start(t)
	put := upload(t, app, botMeeting, botUpload(1, "listener", map[string]any{
		"language":  "en-US",
		"bookmarks": []any{map[string]any{"at": 12.5, "label": "Decision"}},
		"calendar":  map[string]any{"title": "Weekly", "attendees": []any{"Ada", "Bob"}, "location": "Room 1"},
		"private":   true,
		"spoken":    []any{map[string]any{"start": 10, "end": 14, "text": "I will send the notes after the meeting"}},
		"segments": []any{
			map[string]any{"start": 1, "end": 3, "text": "Hello everyone"},
			map[string]any{"start": 10, "end": 14, "text": "I will send the notes after the meeting"},
		},
		"timeline": map[string]any{
			"roles":    []any{map[string]any{"at": 0, "attendance": "listener"}},
			"speaking": []any{map[string]any{"start": 10, "end": 14, "text": "I will send the notes after the meeting"}},
		},
		"capture": map[string]any{
			"participants": []any{"Ada", "Bob"}, "kind": "lark", "meeting_id": "m-1", "meeting_no": "123", "bot_open_id": "bot-1",
			"page_token": "page-1", "joined_at": "2026-12-21T09:00:00Z", "card_message_id": "card-1", "card_chat_id": "chat-1",
			"owner": "owner-1", "owner_asked_at": "2026-12-21T09:01:00Z",
		},
	}))
	if put["transcription"] != "hub" || put["attendance"] != "listener" || put["room"] != true {
		t.Errorf("the answer %v does not say what is stored", put)
	}

	meeting := host.doc(t, botMeeting, kbdoc.DocMeeting)
	for key, want := range map[string]string{
		"capture": `{"participants":["Ada","Bob"],"kind":"lark","meeting_id":"m-1","meeting_no":"123","bot_open_id":"bot-1",
			"page_token":"page-1","joined_at":"2026-12-21T09:00:00Z","card_message_id":"card-1","card_chat_id":"chat-1",
			"owner":"owner-1","owner_asked_at":"2026-12-21T09:01:00Z"}`,
		"room":    `{"state":"none","attendance":"listener"}`,
		"private": `true`,
		"transcription": `{"mode":"hub","timeline":{"roles":[{"at":0,"attendance":"listener"}],
			"speaking":[{"start":10,"end":14,"text":"I will send the notes after the meeting"}]}}`,
	} {
		if !sameJSON(t, meeting[key], want) {
			t.Errorf("meeting.json %s = %v, want %s", key, meeting[key], want)
		}
	}
	meta := host.doc(t, botMeeting, kbdoc.DocMeta)
	for key, want := range map[string]string{
		"calendar":  `{"title":"Weekly","attendees":["Ada","Bob"],"location":"Room 1"}`,
		"bookmarks": `[{"at":12.5,"label":"Decision"}]`,
		"language":  `"en-US"`,
	} {
		if !sameJSON(t, meta[key], want) {
			t.Errorf("meta.json %s = %v, want %s", key, meta[key], want)
		}
	}
	if segs := string(host.recs[botMeeting].parts[kbdoc.DocSegments]); strings.Count(segs, `"echo"`) != 1 {
		t.Errorf("what Persona said is not marked as its echo: %s", segs)
	}

	// What the bot goes on from after its module restarts.
	active := send(t, app.capture.Handler(), http.MethodGet, "/capture/active?kind=lark", nil)["active"].([]any)
	if len(active) != 1 {
		t.Fatalf("active = %v", active)
	}
	for key, want := range map[string]string{
		"transcription": `"hub"`, "language": `"en-US"`, "attendance": `"listener"`,
		"calendar": `{"title":"Weekly","attendees":["Ada","Bob"],"location":"Room 1"}`,
	} {
		if got := active[0].(map[string]any)[key]; !sameJSON(t, got, want) {
			t.Errorf("active %s = %v, want %s", key, got, want)
		}
	}
}

func sameJSON(t *testing.T, got any, want string) bool {
	t.Helper()
	var w any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(got, w)
}

// An upload that names none of the fields stores no meeting document, as before.
func TestABotUploadWithoutTheFieldsStoresNoMeeting(t *testing.T) {
	host := newCaptureHost(t)
	app := host.start(t)
	upload(t, app, botMeeting, map[string]any{
		"revision": 1, "started_at": "2026-12-21T09:00:00Z", "duration": 5, "device": "lark", "kind": "meeting",
		"segments": []any{map[string]any{"start": 1, "end": 3, "text": "Hello"}},
	})
	if meeting := host.doc(t, botMeeting, kbdoc.DocMeeting); len(meeting) != 0 {
		t.Errorf("meeting.json = %v, want none", meeting)
	}
	if meta := host.doc(t, botMeeting, kbdoc.DocMeta); meta["title"] != nil || meta["calendar"] != nil || meta["segments"] != 1.0 {
		t.Errorf("meta.json = %v", meta)
	}
}

// Nobody speaks in a bot's meeting: from the upload to the reminder to the end, whether Persona attends or not. The bot
// uploads all along, which is not speech, and is told to leave.
func TestAQuietBotMeetingIsRemindedThenEnded(t *testing.T) {
	for _, tc := range []struct {
		name, attendance string
		audio            float64
	}{
		{"attending, no audio", "listener", 0},
		{"not attending, no audio", "off", 0},
		{"attending, silent audio", "listener", 3600},
		{"not attending, silent audio", "off", 3600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := newCaptureHost(t)
			host.audio[botMeeting] = tc.audio
			app := host.start(t)
			upload(t, app, botMeeting, botUpload(1, tc.attendance, nil))

			srv := httptest.NewServer(app.capture.Handler())
			defer srv.Close()
			feed, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http")+"/capture/recordings/"+botMeeting+"/feed",
				&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer token"}}})
			if err != nil {
				t.Fatal(err)
			}
			defer feed.CloseNow()

			app.maintenance.run(t.Context())
			if told := host.told(); len(told) != 1 || !strings.Contains(told[0], ":quiet:") {
				t.Fatalf("reminders = %q, want one, quiet", told)
			}
			if host.doc(t, botMeeting, kbdoc.DocMeta)["stopped_at"] != nil {
				t.Fatal("ended before anyone could answer the reminder")
			}
			upload(t, app, botMeeting, botUpload(2, tc.attendance, nil))
			<-time.After(2 * app.guardAutoEnd)
			app.maintenance.run(t.Context())
			if host.doc(t, botMeeting, kbdoc.DocMeta)["stopped_at"] == nil {
				t.Fatal("a quiet meeting nobody answered for goes on")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			for {
				_, raw, err := feed.Read(ctx)
				if err != nil {
					t.Fatalf("the bot was not told to leave: %v", err)
				}
				var ev struct {
					Type, Code string
					Fatal      bool
				}
				if json.Unmarshal(raw, &ev) == nil && ev.Type == "error" {
					if ev.Code != "recording_stopped" || !ev.Fatal {
						t.Fatalf("the bot was told %s", raw)
					}
					break
				}
			}
			if put := upload(t, app, botMeeting, botUpload(3, tc.attendance, nil)); put["stopped"] != true {
				t.Errorf("a later upload is answered %v, want stopped", put)
			}
			app.maintenance.run(t.Context())
			if told := host.told(); len(told) != 1 {
				t.Errorf("reminders after the end = %q", told)
			}
		})
	}
}

func TestKeepRecordingGoesByTheHubsTranscriptionNotAttendance(t *testing.T) {
	for _, tc := range []struct {
		attendance, transcription string
		kept                      bool
	}{{"off", "hub", true}, {"listener", "hub", true}, {"listener", "device", false}} {
		t.Run(tc.attendance+" "+tc.transcription, func(t *testing.T) {
			host := newCaptureHost(t)
			app := host.start(t)
			upload(t, app, botMeeting, botUpload(1, tc.attendance, map[string]any{"transcription": tc.transcription}))
			app.maintenance.run(t.Context())
			got := send(t, app.api, http.MethodPost, "/api/v1/recordings/"+botMeeting+"/keep", map[string]string{"reason": "quiet"})
			if got["kept"] != tc.kept {
				t.Fatalf("keep = %v, want %t", got, tc.kept)
			}
			<-time.After(2 * app.guardAutoEnd)
			app.maintenance.run(t.Context())
			if host.doc(t, botMeeting, kbdoc.DocMeta)["stopped_at"] != nil {
				t.Error("ended although it was kept or is not the hub's")
			}
		})
	}
}

// A round reads the recordings in progress, however many are over, and a restart finds the ones in progress again.
func TestTheGuardReadsOnlyRecordingsInProgress(t *testing.T) {
	round := func(t *testing.T, over int) int {
		host := newCaptureHost(t)
		app := host.start(t)
		for n := range over {
			upload(t, app, fmt.Sprintf("0f8fad5b-d9cb-469f-a165-%012d", n), botUpload(1, "listener", map[string]any{
				"complete": true, "ended_at": time.Now().UTC().Format(time.RFC3339),
			}))
		}
		upload(t, app, botMeeting, botUpload(1, "listener", nil))

		app = host.start(t) // restarted: nothing in memory
		app.guardAutoEnd = time.Hour
		app.maintenance.run(t.Context())
		if told := host.told(); len(told) != 1 {
			t.Fatalf("after a restart the meeting in progress is not looked at: reminders %q", told)
		}
		// The first round also has the meeting's room looked at once, beside it: that is over before the reads are counted.
		if err := app.gate.drain(t.Context()); err != nil {
			t.Fatal(err)
		}
		host.mu.Lock()
		host.reads, host.lists = map[string]int{}, 0
		host.mu.Unlock()
		for range 3 {
			app.maintenance.run(t.Context())
		}
		host.mu.Lock()
		defer host.mu.Unlock()
		if host.lists != 0 || len(host.reads) != 1 || host.reads[botMeeting] == 0 {
			t.Errorf("with %d recordings over: %d lists, reads of %d recordings; want none and the one in progress", over, host.lists, len(host.reads))
		}
		total := 0
		for _, n := range host.reads {
			total += n
		}
		return total
	}
	if few, many := round(t, 1), round(t, 40); few != many {
		t.Errorf("three rounds read %d times with 1 recording over, %d with 40", few, many)
	}
}

// A recording opened again after it was over is looked at again.
func TestTheGuardLooksAgainAtAReopenedRecording(t *testing.T) {
	host := newCaptureHost(t)
	app := host.start(t)
	upload(t, app, botMeeting, botUpload(1, "off", map[string]any{"complete": true, "ended_at": time.Now().UTC().Format(time.RFC3339)}))
	app.maintenance.run(t.Context())
	upload(t, app, botMeeting, botUpload(2, "off", nil))
	app.maintenance.run(t.Context())
	if told := host.told(); len(told) != 1 {
		t.Errorf("reminders = %q, want one", told)
	}
}

// Uploads another instance took while this one was drained are found when it resumes.
func TestAResumedGuardFindsWhatAnotherInstanceTook(t *testing.T) {
	host := newCaptureHost(t)
	app, other := host.start(t), host.start(t)
	app.maintenance.run(t.Context())
	if err := app.maintenance.drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	upload(t, other, botMeeting, botUpload(1, "off", nil))
	app.maintenance.resume()
	app.maintenance.run(t.Context())
	if told := host.told(); len(told) != 1 {
		t.Errorf("reminders = %q, want one", told)
	}
}

// What was said is not audio: with none held, the silence goes by the clock, and lines and captions count as speech.
func TestTheGuardTakesOnlyHeldAudioForAudio(t *testing.T) {
	host := newCaptureHost(t)
	app := host.start(t)
	upload(t, app, botMeeting, botUpload(1, "off", map[string]any{
		"segments": []any{map[string]any{"start": 1, "end": 3, "text": "Hello"}},
	}))
	look := func() (edge, speech float64, seq int64) {
		t.Helper()
		state, err := app.recordingState(t.Context(), botMeeting)
		if err != nil {
			t.Fatal(err)
		}
		in, err := app.guardInput(t.Context(), botMeeting, state)
		if err != nil {
			t.Fatal(err)
		}
		return in.EdgeSeconds, in.SpeechTo, in.SpeechSeq
	}
	_, _, captions := look()
	send(t, app.capture.Handler(), http.MethodPost, "/capture/recordings/"+botMeeting+"/live",
		map[string]any{"from": 0, "segments": []any{map[string]any{"start": 20, "end": 30, "text": "The plan"}}})
	edge, speech, seq := look()
	if edge != 0 || speech != 30 || captions == 0 || seq <= captions {
		t.Errorf("edge %v, speech to %v, sequence %d after %d; want no edge, 30 and more than some", edge, speech, seq, captions)
	}
	host.mu.Lock()
	host.audio[botMeeting] = 90
	host.mu.Unlock()
	if edge, _, _ := look(); edge != 90 {
		t.Errorf("edge = %v, want the 90 seconds held", edge)
	}
}
