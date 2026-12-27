package recordingext

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/audioport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/transcribeport"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// The phone is told that a recording expired with a 200, and nothing else is done for it.
func TestAnExpiredUploadIsAnsweredNotRefused(t *testing.T) {
	docs := &fakeRecordingDocs{putOut: &docwriter.WriteOutcome{Status: docwriter.StatusExpired, MetaRevision: 7, Complete: true}}
	kicked := false
	app := &runtimeApp{docs: docs, finalKick: func(context.Context, string) { kicked = true }}
	rec := httptest.NewRecorder()
	newRecordingAPI(app).ServeHTTP(rec, httptest.NewRequest(http.MethodPut, recordingAPIPrefix+"/"+httpContractID, strings.NewReader(`{"revision":8,"started_at":"2026-01-01T10:00:00Z","kind":"meeting","complete":true}`)))
	var got putRecordingResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || got.Status != "expired" || got.Revision != 7 {
		t.Errorf("%d %s, %v", rec.Code, rec.Body, err)
	}
	if kicked {
		t.Error("its final pass was started")
	}
}

// The days are the host's; one that does not say, or cannot be asked, keeps the text for ever.
func TestTheDaysComeFromTheHost(t *testing.T) {
	var snap sessionport.PolicySnapshot
	var err error
	app := &runtimeApp{policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) { return snap, err }}
	for raw, want := range map[string]int{`{"owner":{"language":"en","text_days":30}}`: 30, `{"owner":{"language":"en"}}`: 0, `{}`: 0} {
		snap = sessionport.PolicySnapshot{}
		if err := json.Unmarshal([]byte(raw), &snap); err != nil {
			t.Fatal(err)
		}
		if got := app.textDays(t.Context()); got != want {
			t.Errorf("%s: %d days, want %d", raw, got, want)
		}
	}
	snap.Owner.TextDays, err = 30, errors.New("the host is away")
	if got := app.textDays(t.Context()); got != 0 {
		t.Errorf("away: %d days", got)
	}
}

func serveHost(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "h.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

// The hub can transcribe a meeting when the chosen service answers, is set up and does so live.
func TestTheHubIsReadyByTheHostsRule(t *testing.T) {
	for info, want := range map[string]bool{
		`{"protocol":1,"features":["live","replay"]}`:                true,
		`{"protocol":1,"features":["replay"]}`:                       false,
		`{"protocol":2,"features":["live"]}`:                         false,
		`{"protocol":1,"features":["live"],"setup":"live_upstream"}`: false,
		"": false,
	} {
		c, err := transcribeport.New(serveHost(t, func(w http.ResponseWriter, _ *http.Request) {
			if info == "" {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			_, _ = w.Write([]byte(info))
		}), "grant")
		if err != nil {
			t.Fatal(err)
		}
		if got := (&runtimeApp{transcribe: c}).transcriptionReady(t.Context()); got != want {
			t.Errorf("%s: ready %t, want %t", info, got, want)
		}
	}
}

func TestTheAudioEndsAtItsLastSample(t *testing.T) {
	for state, want := range map[string]float64{
		`{"spans":[[0,16000],[32000,1440000]]}`: 90, `{"spans":[]}`: 0, "gone": 0,
	} {
		c, err := audioport.New(serveHost(t, func(w http.ResponseWriter, _ *http.Request) {
			if state == "gone" {
				w.WriteHeader(http.StatusGone)
				_, _ = w.Write([]byte(`{"error":"final"}`))
				return
			}
			_, _ = w.Write([]byte(state))
		}), "grant")
		if err != nil {
			t.Fatal(err)
		}
		if got := (&runtimeApp{audio: c}).audioEnd(t.Context(), httpContractID); got != want {
			t.Errorf("%s: ends at %v, want %v", state, got, want)
		}
	}
}

// The program as production builds it asks the host, for a phone's meeting and a bot's: while nothing transcribes, the
// device does and the answer says why. A bot is refused an expired meeting, which a phone is only told of.
func TestTheProgramAsksTheHostAboutAnUpload(t *testing.T) {
	host := newCaptureHost(t)
	host.transcribesNothing, host.textDays = true, 30
	app := host.start(t)
	app.readOwner(t.Context()) // as at the start of every background round
	phone := func(id string, started time.Time) map[string]any {
		return send(t, newRecordingAPI(app), http.MethodPut, recordingAPIPrefix+"/"+id, map[string]any{
			"revision": 1, "started_at": started.UTC().Format(time.RFC3339), "device": "phone", "kind": "meeting", "transcription": "hub"})
	}
	for who, got := range map[string]map[string]any{
		"a phone": phone(httpContractID, time.Now()), "a bot": upload(t, app, "00000000-0000-4000-8000-000000000043", botUpload(1, "listener", nil)),
	} {
		if got["transcription"] != "device" || got["transcription_problem"] != "unavailable" {
			t.Errorf("%s: %v", who, got)
		}
	}
	if name, _ := host.doc(t, httpContractID, kbdoc.DocMeta)["name"].(string); !strings.HasPrefix(name, "録音 ") {
		t.Errorf("named %q, want it in the owner's language", name)
	}
	old := time.Now().AddDate(0, 0, -31)
	if got := phone("00000000-0000-4000-8000-000000000044", old); got["status"] != "expired" {
		t.Errorf("an expired meeting: %v", got)
	}
	raw, _ := json.Marshal(botUpload(1, "listener", map[string]any{"started_at": old.UTC().Format(time.RFC3339)}))
	req := httptest.NewRequest(http.MethodPut, "/capture/recordings/00000000-0000-4000-8000-000000000045", strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	app.capture.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "expired") {
		t.Errorf("a bot's expired meeting: %d %s", rec.Code, rec.Body)
	}
}
