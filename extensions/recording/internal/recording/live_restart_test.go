package recordingext

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/capturelive"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/transcribeport"
	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/sdk/go/wire"
)

// speechHost stands in for the transcription service of a live meeting: it acknowledges what it hears, says the
// sentences the test has it say and answers end with the last of them.
type speechHost struct {
	mu     sync.Mutex
	refuse bool
	last   string // what a job says between end and done
	jobs   chan *speechJob
}

type speechJob struct {
	c    *websocket.Conn
	gone chan struct{}
}

func newSpeechHost(t *testing.T) *speechHost {
	t.Helper()
	h := &speechHost{jobs: make(chan *speechJob, 8)}
	dir, err := os.MkdirTemp("", "speech") // a socket's path must be short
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
	t.Setenv(transcribeport.EnvSocket, socket)
	return h
}

func (h *speechHost) set(refuse bool, last string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refuse, h.last = refuse, last
}

func (h *speechHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	refuse := h.refuse
	h.mu.Unlock()
	if refuse {
		http.Error(w, "no route to the service", http.StatusServiceUnavailable)
		return
	}
	if r.URL.Path == transcribeport.PathInfo { // asked when a meeting's first upload wants the hub
		_ = json.NewEncoder(w).Encode(wire.TranscriptionInfo{Protocol: wire.TranscriptionProtocol, Features: []string{wire.TranscriptionLive}})
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	j := &speechJob{c: c, gone: make(chan struct{})}
	defer close(j.gone)
	defer c.CloseNow()
	var at float64
	for {
		typ, raw, err := c.Read(r.Context())
		if err != nil {
			return
		}
		if typ == websocket.MessageBinary {
			at += float64(len(raw)/2) / audioRate
			j.frame(wire.TranscriptionFrame{Type: wire.TFAck, At: wire.F(at)})
			continue
		}
		var f wire.TranscriptionFrame
		_ = json.Unmarshal(raw, &f)
		switch f.Type {
		case wire.TFStart, wire.TFSeek:
			at = *f.At
			if f.Type == wire.TFStart {
				j.frame(wire.TranscriptionFrame{Type: wire.TFReady, Features: []string{wire.TranscriptionLive, wire.TranscriptionExactTimes}})
				h.jobs <- j
			}
		case wire.TFEnd:
			h.mu.Lock()
			last := h.last
			h.mu.Unlock()
			if last != "" {
				j.say(at-1, at, last)
			}
			j.frame(wire.TranscriptionFrame{Type: wire.TFDone})
		}
	}
}

func (j *speechJob) frame(f wire.TranscriptionFrame) {
	raw, _ := json.Marshal(f)
	_ = j.c.Write(context.Background(), websocket.MessageText, raw)
}

func (j *speechJob) say(start, end float64, text string) {
	j.frame(wire.TranscriptionFrame{Type: wire.TFSentence, Start: &start, End: &end, Text: &text})
}

func (h *speechHost) job(t *testing.T) *speechJob {
	t.Helper()
	select {
	case j := <-h.jobs:
		return j
	case <-time.After(10 * time.Second):
		t.Fatal("no transcription job was opened")
		return nil
	}
}

// hear gives the meeting one second of audio from second at, as the phone's socket does once it is stored.
func hear(app *runtimeApp, at int) {
	app.capture.IngestPhoneAudio(context.Background(), botMeeting, int64(at*audioRate), make([]byte, audioRate*2))
}

type liveEvents struct{ ch chan capturelive.FeedEvent }

func listen(t *testing.T, app *runtimeApp) liveEvents {
	t.Helper()
	e := liveEvents{make(chan capturelive.FeedEvent, 64)}
	t.Cleanup(app.capture.Subscribe(botMeeting, func(ev capturelive.FeedEvent) { e.ch <- ev }))
	return e
}

func (e liveEvents) next(t *testing.T, typ string) capturelive.FeedEvent {
	t.Helper()
	for deadline := time.After(10 * time.Second); ; {
		select {
		case ev := <-e.ch:
			if ev.Type == typ {
				return ev
			}
		case <-deadline:
			t.Fatalf("no %s event", typ)
		}
	}
}

// stored is the text of recording botMeeting's file, live.json or hub_segments.json, as the host holds it.
func (h *captureHost) stored(t *testing.T, file string) []string {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	var doc struct {
		Segments []struct{ Text string }
	}
	if raw := h.recs[botMeeting].files[file]; raw != nil {
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
	}
	out := []string{}
	for _, sg := range doc.Segments {
		out = append(out, sg.Text)
	}
	return out
}

func wantStored(t *testing.T, host *captureHost, file string, want ...string) {
	t.Helper()
	if got := host.stored(t, file); !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", file, got, want)
	}
}

func phoneSays(revision int, segs ...any) map[string]any {
	return botUpload(revision, "listener", map[string]any{"segments": segs})
}

func seg(start, end float64, text string) map[string]any {
	return map[string]any{"start": start, "end": end, "text": text}
}

// A restart in the middle of a meeting keeps the live text said before it, in the live log and in the hub's own text,
// and the lines told to the phone go on from the next position.
func TestLiveTextSurvivesARestart(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	upload(t, app, botMeeting, phoneSays(1))
	events := listen(t, app)
	hear(app, 0)
	speech.job(t).say(0, 1, "said before the restart")
	if ev := events.next(t, "line"); ev.N != 0 {
		t.Errorf("the first line is at %d, want 0", ev.N)
	}

	app = host.start(t)
	events = listen(t, app)
	hear(app, 1)
	speech.job(t).say(1, 2, "said after it")
	if ev := events.next(t, "line"); ev.N != 1 {
		t.Errorf("the line after the restart is at %d, want 1", ev.N)
	}
	wantStored(t, host, "live.json", "said before the restart", "said after it")
	wantStored(t, host, "hub_segments.json", "said before the restart", "said after it")
}

// Nothing the extension does right after a restart writes its empty memory over the stored log.
func TestARestartedExtensionNeverEmptiesTheLiveLog(t *testing.T) {
	for name, act := range map[string]func(*testing.T, *runtimeApp){
		"the bot adds a line": func(t *testing.T, app *runtimeApp) {
			send(t, app.capture.Handler(), http.MethodPost, "/capture/recordings/"+botMeeting+"/live",
				map[string]any{"from": 1, "segments": []any{seg(5, 6, "kept")}})
		},
		"the bot starts its count again": func(t *testing.T, app *runtimeApp) {
			send(t, app.capture.Handler(), http.MethodPost, "/capture/recordings/"+botMeeting+"/live",
				map[string]any{"from": 0, "segments": []any{seg(5, 6, "other")}})
		},
		"the feed ends": func(t *testing.T, app *runtimeApp) {
			c := dialCapture(t, app, "/capture/recordings/"+botMeeting+"/feed")
			_ = c.Write(t.Context(), websocket.MessageText, []byte(`{"type":"end","at":3}`))
			for {
				if _, _, err := c.Read(t.Context()); err != nil {
					return
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			host, speech := newCaptureHost(t), newSpeechHost(t)
			app := host.start(t)
			upload(t, app, botMeeting, phoneSays(1))
			events := listen(t, app)
			hear(app, 0)
			speech.job(t).say(0, 1, "said before the restart")
			events.next(t, "line")

			act(t, host.start(t))
			if got := host.stored(t, "live.json"); len(got) == 0 || got[0] != "said before the restart" {
				t.Errorf("live.json = %q: the stored line is gone", got)
			}
		})
	}
}

func dialCapture(t *testing.T, app *runtimeApp, path string) *websocket.Conn {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: app.capture.Handler()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c, _, err := websocket.Dial(t.Context(), "ws://"+ln.Addr().String()+path, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer token"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	return c
}

// The final pass that cannot transcribe the meeting leaves the live text as the hub's own.
func TestAFailedFinalPassKeepsTheLiveText(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	upload(t, app, botMeeting, phoneSays(1))
	events := listen(t, app)
	hear(app, 0)
	speech.job(t).say(0, 1, "said live")
	events.next(t, "line")

	speech.set(true, "")
	host.mu.Lock()
	host.audio[botMeeting] = 1
	host.mu.Unlock()
	upload(t, app, botMeeting, phoneSays(2, map[string]any{"start": 0, "end": 1, "text": "the phone's"}))
	done := phoneSays(3)
	done["complete"] = true
	upload(t, app, botMeeting, done)
	app = host.start(t)
	app.final.retry = finalRetryConfig{} // the first failed try is the last one
	app.final.run(t.Context())
	if err := app.final.drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantStored(t, host, "hub_segments.json", "said live")
	tr, _ := host.doc(t, botMeeting, kbdoc.DocMeeting)["transcription"].(map[string]any)
	if tr["state"] != "final" {
		t.Errorf("transcription = %v, want final with the live text", tr)
	}
}

// When the service has been out of reach for 30 seconds the phone's text fills the live log. Once the hub's sentences
// come again they go on after it, nothing is said twice, and the phone is told.
func TestThePhonesTextFillsInUntilTheServiceIsBack(t *testing.T) {
	for name, put := range map[string]func(*testing.T, *runtimeApp, string, map[string]any) map[string]any{
		"the phone uploads": func(t *testing.T, app *runtimeApp, id string, u map[string]any) map[string]any {
			delete(u, "capture")
			return send(t, app.api, http.MethodPut, recordingAPIPrefix+"/"+id, u)
		},
		"a bot uploads": upload,
	} {
		t.Run(name, func(t *testing.T) { testThePhonesTextFillsIn(t, put) })
	}
}

func testThePhonesTextFillsIn(t *testing.T, put func(*testing.T, *runtimeApp, string, map[string]any) map[string]any) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	put(t, app, botMeeting, phoneSays(1))
	events := listen(t, app)
	hear(app, 0)
	job := speech.job(t)
	job.say(0, 2, "the hub's first")
	events.next(t, "line")

	speech.set(true, "")
	job.frame(wire.TranscriptionFrame{Type: wire.TFDone}) // the service drops the job and is not opened again
	if ev := events.next(t, "problem"); ev.Code != "upstream_failed" {
		t.Errorf("problem = %q, want upstream_failed", ev.Code)
	}
	attached := func(string) bool { return true }
	check := func(after time.Duration) {
		app.capture.SweepIdleLiveTranscriptions(t.Context(), time.Now().Add(after), attached, time.Hour, time.Hour)
	}
	first := []any{seg(0, 2, "the phone heard the first too"), seg(2, 4, "the phone's second")}
	put(t, app, botMeeting, phoneSays(2, first...))
	check(29 * time.Second)
	wantStored(t, host, "live.json", "the hub's first")
	check(31 * time.Second)
	wantStored(t, host, "live.json", "the hub's first", "the phone's second")
	put(t, app, botMeeting, phoneSays(3, append(first, seg(4, 6, "the phone's third"))...))
	put(t, app, botMeeting, phoneSays(4, append(first, seg(4, 6, "the phone's third"))...))
	wantStored(t, host, "live.json", "the hub's first", "the phone's second", "the phone's third")
	tr := host.doc(t, botMeeting, kbdoc.DocMeeting)["transcription"].(map[string]any)
	if tr["fallback"] != true || tr["problem"] != "upstream_failed" {
		t.Errorf("transcription = %v, want the fallback and its problem", tr)
	}

	speech.set(false, "")
	app = host.start(t) // also what the fallback was is read back
	events = listen(t, app)
	hear(app, 6)
	job = speech.job(t)
	job.say(4, 6, "the hub heard the third late")
	if ev := events.next(t, "problem"); ev.Code != "" {
		t.Errorf("problem = %q, want none: the hub's sentences are back", ev.Code)
	}
	job.say(6, 7, "the hub's fourth")
	if ev := events.next(t, "line"); ev.N != 3 || ev.Text != "the hub's fourth" {
		t.Errorf("line = %+v, want the fourth at 3", ev)
	}
	put(t, app, botMeeting, phoneSays(5, append(first, seg(4, 6, "the phone's third"), seg(6, 7, "the phone's fourth"))...))
	wantStored(t, host, "live.json", "the hub's first", "the phone's second", "the phone's third", "the hub's fourth")
	wantStored(t, host, "hub_segments.json", "the hub's first", "the hub heard the third late", "the hub's fourth")
	tr = host.doc(t, botMeeting, kbdoc.DocMeeting)["transcription"].(map[string]any)
	if tr["fallback"] != nil || tr["problem"] != nil {
		t.Errorf("transcription = %v, want no fallback and no problem", tr)
	}
}

// Uploads repeat the whole text each time; in hub mode none of it joins the live log unless it fills in.
func TestUploadsDoNotJoinTheHubsLiveLog(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	events := listen(t, app)
	for revision := range 3 {
		upload(t, app, botMeeting, phoneSays(revision+1, seg(0, 1, "a caption")))
	}
	hear(app, 0)
	speech.job(t).say(0, 1, "the hub's")
	events.next(t, "line")
	wantStored(t, host, "live.json", "the hub's")
	active := send(t, app.capture.Handler(), http.MethodGet, "/capture/active?kind=lark", nil)["active"].([]any)
	if segs := active[0].(map[string]any)["segments"].([]any); len(segs) != 1 {
		t.Errorf("the bot goes on from %v, want its one caption", segs)
	}
}

// An upgrade ends the live job as the meeting's end does: the last sentence is stored before the connection closes,
// also while the phone's socket, which outlives the job, holds the drain.
func TestADrainKeepsTheLastSentence(t *testing.T) {
	for name, phone := range map[string]bool{"nobody attached": false, "the phone attached": true} {
		t.Run(name, func(t *testing.T) {
			host, speech := newCaptureHost(t), newSpeechHost(t)
			speech.set(false, "the last words")
			app := host.start(t)
			upload(t, app, botMeeting, phoneSays(1))
			hear(app, 0)
			job := speech.job(t)
			if phone {
				release, err := app.gate.admit()
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			g := newRecordingGateway()
			g.app.Store(app)
			from := time.Now()
			_, err := g.drainRPC(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain, TimeoutMS: 2000})
			if (err != nil) != phone {
				t.Errorf("drain = %v", err)
			}
			if took := time.Since(from); took > 4*time.Second {
				t.Errorf("the drain took %s, past its own limit", took)
			}
			select {
			case <-job.gone:
			case <-time.After(5 * time.Second):
				t.Fatal("the connection was not closed")
			}
			wantStored(t, host, "live.json", "the last words")
		})
	}
}

// A bot that restarts with the extension finds its meeting, with what was captured so far, as its uploads left it.
func TestARestartedBotFindsItsMeeting(t *testing.T) {
	const over, note = "1f8fad5b-d9cb-469f-a165-70867728950e", "2f8fad5b-d9cb-469f-a165-70867728950e"
	host := newCaptureHost(t)
	app := host.start(t)
	u := phoneSays(7, seg(0, 1, "captured so far"))
	u["capture"] = map[string]any{"kind": "lark", "meeting_id": "m-1", "owner": "owner-1", "page_token": "page-1"}
	u["calendar"] = map[string]any{"title": "Weekly", "attendees": []any{"Ada"}}
	put := upload(t, app, botMeeting, u)
	if got := put["meeting"]; !sameJSON(t, got, `{"capture":{"kind":"lark","meeting_id":"m-1","owner":"owner-1","page_token":"page-1"}}`) {
		t.Errorf("the answer's meeting = %v, want the capture as stored", got)
	}
	u["revision"], u["capture"] = 8, map[string]any{"kind": "lark", "meeting_id": "m-1", "owner": "owner-2"}
	put = upload(t, app, botMeeting, u)
	if got, _ := put["meeting"].(map[string]any)["capture"].(map[string]any); got["owner"] != "owner-1" {
		t.Errorf("the answer's owner = %v, want the first one", got["owner"])
	}
	ended := phoneSays(1)
	ended["complete"] = true
	upload(t, app, over, ended)
	plain := phoneSays(1)
	delete(plain, "capture")
	upload(t, app, note, plain)

	before := send(t, app.capture.Handler(), http.MethodGet, "/capture/active?kind=lark", nil)["active"].([]any)
	app = host.start(t)
	host.mu.Lock()
	clear(host.reads) // the reads of the start that follows
	host.recs["3f8fad5b-d9cb-469f-a165-70867728950e"] = &hostRecord{parts: map[kbdoc.DocKind][]byte{kbdoc.DocMeta: []byte("{")}}
	host.mu.Unlock()
	after := send(t, app.capture.Handler(), http.MethodGet, "/capture/active?kind=lark", nil)["active"].([]any)
	if len(before) != 1 || len(after) != 1 {
		t.Fatalf("active before = %v, after the restart = %v; want the one meeting", before, after)
	}
	if !reflect.DeepEqual(after, before) {
		t.Errorf("active after the restart = %v, want %v as before it", after, before)
	}
	if got := after[0].(map[string]any)["capture"].(map[string]any)["owner"]; got != "owner-1" {
		t.Errorf("the meeting is for %v, want the owner kept", got)
	}
	send(t, app.capture.Handler(), http.MethodGet, "/capture/active?kind=lark", nil)
	host.mu.Lock()
	reads := host.reads[over]
	host.mu.Unlock()
	if reads > 1 {
		t.Errorf("a finished recording was read %d times, want once", reads)
	}

	upload(t, app, botMeeting, func() map[string]any { u["revision"] = 9; u["complete"] = true; return u }())
	if left := send(t, app.capture.Handler(), http.MethodGet, "/capture/active?kind=lark", nil)["active"].([]any); len(left) != 0 {
		t.Errorf("active after the end = %v, want none", left)
	}
}
