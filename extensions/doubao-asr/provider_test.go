package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/nwverse/persona/sdk/go/wire"
)

const route = "/transcription/doubaoasr/"

func testApp(t *testing.T) *app {
	a := &app{appKey: "fixture", dataDir: t.TempDir(), slots: make(chan struct{}, maxProviderJobs)}
	a.active.Store(true)
	return a
}

func TestProviderInfo(t *testing.T) {
	a := testApp(t)
	h := a.handler()
	for _, tc := range []struct {
		path   string
		roles  []string
		status int
	}{
		{route + "info", nil, 200}, {route + "info", []string{"full"}, 200}, {route + "ws", []string{"answer"}, 403},
		{route + "info", []string{"extension"}, 403}, {route + "ws", []string{"full", "full"}, 403}, {"/transcription/other/info", nil, 404},
	} {
		r := httptest.NewRequest("GET", tc.path, nil)
		for _, v := range tc.roles {
			r.Header.Add(wire.HeaderRole, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatal(tc, w.Code)
		}
		if tc.status == 200 {
			var info wire.TranscriptionInfo
			if json.Unmarshal(w.Body.Bytes(), &info) != nil || info.Protocol != 1 || info.Setup != "" || !slices.Equal(info.Features, []string{"replay", "live", "interim"}) {
				t.Fatal(w.Body)
			}
		}
	}
	// Empty configured secret falls back to the built-in client key, so no
	// setup prompt is shown.
	a.appKey = ""
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", route+"info", nil))
	if strings.Contains(w.Body.String(), `"setup"`) {
		t.Fatal(w.Body)
	}
	a.active.Store(false)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", route+"info", nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}

type manager struct {
	t    *testing.T
	ctx  context.Context
	conn *websocket.Conn
}

func dialManager(t *testing.T, a *app) manager {
	t.Helper()
	s := httptest.NewServer(a.handler())
	t.Cleanup(s.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	t.Cleanup(cancel)
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(s.URL, "http")+route+"ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	return manager{t, ctx, c}
}
func (m manager) write(f frame) {
	m.t.Helper()
	if err := wsjson.Write(m.ctx, m.conn, f); err != nil {
		m.t.Fatal(err)
	}
}
func (m manager) audio(b []byte) {
	m.t.Helper()
	if err := m.conn.Write(m.ctx, websocket.MessageBinary, b); err != nil {
		m.t.Fatal(err)
	}
}
func (m manager) read(want string) frame {
	m.t.Helper()
	var f frame
	if err := wsjson.Read(m.ctx, m.conn, &f); err != nil || f.Type != want {
		m.t.Fatalf("want %s got %+v err %v", want, f, err)
	}
	return f
}
func (m manager) start(mode string) {
	m.t.Helper()
	m.write(frame{Type: "start", Mode: mode, At: wire.F(2.0)})
	ready := m.read("ready")
	if !slices.Contains(ready.Features, mode) || slices.Contains(ready.Features, "exact_times") {
		m.t.Fatal(ready)
	}
}
func (m manager) fatal(code string) {
	m.t.Helper()
	f := m.read("error")
	if !f.Fatal || f.Code != code || strings.Contains(f.Message, "fixture") {
		m.t.Fatal(f)
	}
}

func TestProviderSlots(t *testing.T) {
	a := testApp(t)
	first := dialManager(t, a)
	first.start("live")
	second := dialManager(t, a)
	second.start("replay")
	dialManager(t, a).fatal("upstream_busy")
	first.write(frame{Type: "end"})
	first.read("done")
	first.conn.Read(first.ctx)
	dialManager(t, a).start("live")
}

func TestProviderBadFrames(t *testing.T) {
	a := testApp(t)
	m := dialManager(t, a)
	m.audio([]byte{1, 2})
	m.fatal("bad_frame")
	m = dialManager(t, testApp(t))
	m.start("live")
	m.audio([]byte{1})
	m.fatal("bad_frame")
	// An explicitly empty client key (e.g. defensive path without Init) is
	// still rejected; normal Init now fills the built-in default.
	a = testApp(t)
	a.clientFactory = func() *Client { return NewClient("", "") }
	m = dialManager(t, a)
	m.write(frame{Type: "start", Mode: "replay"})
	m.fatal("no_upstream")
}

var sample = bytes.Repeat([]byte{7, 5}, frameBytes+7)

// Both registration and protobuf traffic terminate on loopback.
func upstream(t *testing.T, mode string) *app {
	a := testApp(t)
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			fmt.Fprint(w, `{"device_id_str":"123"}`)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		attempt := attempts.Add(1)
		reply := func(method, text string, code uint64) {
			resp := appendStringField(nil, 4, method)
			if code != 0 {
				resp = appendStringField(appendVarintField(resp, 5, code), 6, "fixture")
			}
			if text != "" {
				resp = appendStringField(resp, 7, `{"results":[{"text":" `+text+` "}]}`)
			}
			if err := c.Write(ctx, websocket.MessageBinary, resp); err != nil {
				t.Error(err)
			}
		}
		var got []byte
		for i, want := range []string{"StartTask", "StartSession", "", "", "", "FinishSession"} {
			_, b, err := c.Read(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			fields, err := decodeFields(b)
			if err != nil {
				t.Error(err)
				return
			}
			var method string
			var state uint64
			for _, f := range fields {
				switch f.number {
				case 5:
					method = string(f.bytes)
				case 7:
					got = append(got, f.bytes...)
				case 9:
					state = f.varint
				}
			}
			if method != want || state != []uint64{0, 0, 1, 3, 9, 0}[i] {
				t.Errorf("frame %d: %q %d", i, method, state)
				return
			}
			switch i {
			case 0:
				reply("TaskStarted", "", 0)
			case 1:
				reply("SessionStarted", "", 0)
			case 2:
				if mode == "midstream" && attempt == 1 {
					reply("SessionFailed", "", 40200001)
					return
				}
				if mode == "early" {
					reply("SessionFinished", "wrong", 0)
					return
				}
				if mode != "silence" {
					reply("PartialResult", "draft", 0)
				}
			case 5:
				if !bytes.Equal(got, sample) {
					t.Error("audio mismatch")
				}
				if mode == "retry" && attempt == 1 {
					reply("SessionFailed", "", 40200001)
					return
				}
				if mode == "disconnect" {
					return
				}
				if mode == "silence" {
					reply("SessionFinished", "", 0)
					return
				}
				reply("SessionFinished", "final", 0)
			}
		}
	}))
	t.Cleanup(srv.Close)
	oldSettle := postRegisterWait
	postRegisterWait = 0
	t.Cleanup(func() { postRegisterWait = oldSettle })
	a.clientFactory = func() *Client {
		c := NewClient(a.appKey, a.dataDir)
		c.RegisterURL = srv.URL
		c.WSURL = "ws" + strings.TrimPrefix(srv.URL, "http")
		c.waitDelay = func(context.Context, time.Duration) error { return nil }
		c.staticVocab = a.vocabLines
		return c
	}
	return a
}

func TestProviderReplayRetry(t *testing.T) {
	m := dialManager(t, upstream(t, "retry"))
	m.start("replay")
	m.write(frame{Type: "reference", From: wire.F(2.), To: wire.F(3.), Text: wire.F("old")})
	m.audio(sample[:42])
	m.audio(sample[42:])
	m.write(frame{Type: "end"})
	f := m.read("sentence")
	if *f.Start != 2 || *f.End != 2+float64(len(sample))/pcmSecond || *f.Text != "final" {
		t.Fatal(f)
	}
	w := m.read("window")
	if w.Kept || *w.From != *f.Start || *w.To != *f.End {
		t.Fatal(w)
	}
	m.read("done")
}

func TestProviderLiveFlush(t *testing.T) {
	m := dialManager(t, upstream(t, "live"))
	m.start("live")
	m.audio(sample)
	if *m.read("interim").Text != "draft" {
		t.Fatal("missing caption")
	}
	m.write(frame{Type: "flush"})
	f := m.read("sentence")
	if *f.Text != "final" || *m.read("flushed").At != *f.End {
		t.Fatal(f)
	}
	m.write(frame{Type: "seek", At: wire.F(10.)})
	if *m.read("ack").At != 10 {
		t.Fatal("seek")
	}
	m.audio(sample)
	m.read("interim")
	m.write(frame{Type: "end"})
	if *m.read("sentence").Start != 10 {
		t.Fatal("wrong origin")
	}
	m.read("done")
}

func TestProviderDisconnect(t *testing.T) {
	m := dialManager(t, upstream(t, "disconnect"))
	m.start("replay")
	m.audio(sample)
	m.write(frame{Type: "end"})
	m.fatal("upstream_failed")
}

func TestMCPFileLoopback(t *testing.T) {
	a := upstream(t, "file")
	path := filepath.Join(t.TempDir(), "fixture.pcm")
	if err := os.WriteFile(path, sample, 0600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(transcribeArgs{Path: path, Format: "pcm"})
	raw, _ := json.Marshal(wire.MCPToolCallParams{Contribution: toolName, Args: args})
	var params wire.MCPToolCallParams
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatal(err)
	}
	out, err := a.callTranscribe(context.Background(), params)
	if err != nil || !strings.Contains(out.(wire.MCPToolCallResult).Text, `"text":"final"`) {
		t.Fatal(out, err)
	}
}

func TestProviderMidstreamRetry(t *testing.T) {
	m := dialManager(t, upstream(t, "midstream"))
	m.start("live")
	m.audio(sample)
	m.read("interim")
	m.write(frame{Type: "end"})
	if *m.read("sentence").Text != "final" {
		t.Fatal("wrong result")
	}
	m.read("done")
}

func TestProviderEarlyFinish(t *testing.T) {
	m := dialManager(t, upstream(t, "early"))
	m.start("live")
	m.audio(sample)
	m.fatal("upstream_failed")
}

func TestProviderAppliesVocabulary(t *testing.T) {
	a := upstream(t, "live")
	a.vocabLines = []string{"final=>最终文本"}
	m := dialManager(t, a)
	m.start("live")
	m.audio(sample)
	if *m.read("interim").Text != "draft" {
		t.Fatal("unexpected interim")
	}
	m.write(frame{Type: "flush"})
	f := m.read("sentence")
	if f.Text == nil || *f.Text != "最终文本" {
		t.Fatalf("sentence not corrected: %+v", f.Text)
	}
	m.read("flushed")
	m.write(frame{Type: "end"})
	m.read("done")
}

func TestProviderDeviceNotReadyErrorMessage(t *testing.T) {
	a := upstream(t, "retry")
	m := dialManager(t, a)
	m.start("replay")
	m.audio(sample)
	m.write(frame{Type: "end"})
	// The retry loop succeeds with the same device on attempt 2 in the fixture.
	f := m.read("sentence")
	if *f.Text != "final" {
		t.Fatalf("unexpected text %q", *f.Text)
	}
	m.read("window")
	m.read("done")
}

func startWithGlossary(t *testing.T, m manager, mode string, glossary []string) {
	t.Helper()
	m.write(frame{Type: "start", Mode: mode, At: wire.F(2.0), Glossary: glossary})
	ready := m.read("ready")
	if !slices.Contains(ready.Features, mode) {
		t.Fatal(ready)
	}
}

// The start-frame glossary is job-scoped: a 40200001 retry rebuilds the session
// and must still apply it.
func TestProviderGlossarySurvivesRetry(t *testing.T) {
	m := dialManager(t, upstream(t, "retry"))
	startWithGlossary(t, m, "replay", []string{"final=>glossary 结果"})
	m.audio(sample)
	m.write(frame{Type: "end"})
	f := m.read("sentence")
	if f.Text == nil || *f.Text != "glossary 结果" {
		t.Fatalf("glossary lost across retry: %+v", f.Text)
	}
	m.read("window")
	m.read("done")
}

// Flush and seek open new internal sessions; the same job glossary must survive.
func TestProviderGlossarySurvivesFlushAndSeek(t *testing.T) {
	m := dialManager(t, upstream(t, "live"))
	startWithGlossary(t, m, "live", []string{"final=>GLOSS"})
	m.audio(sample)
	if *m.read("interim").Text != "draft" {
		t.Fatal("unexpected interim")
	}
	m.write(frame{Type: "flush"})
	if f := m.read("sentence"); f.Text == nil || *f.Text != "GLOSS" {
		t.Fatalf("flush sentence: %+v", f.Text)
	}
	m.read("flushed")
	m.write(frame{Type: "seek", At: wire.F(10.)})
	if *m.read("ack").At != 10 {
		t.Fatal("seek ack")
	}
	m.audio(sample)
	m.read("interim")
	m.write(frame{Type: "end"})
	f := m.read("sentence")
	if f.Text == nil || *f.Text != "GLOSS" || *f.Start != 10 {
		t.Fatalf("post-seek sentence lost glossary: %+v", f)
	}
	m.read("done")
}

// Two concurrent jobs (slots=2) must not see each other's glossary.
func TestProviderGlossaryJobIsolation(t *testing.T) {
	a := upstream(t, "replay")
	first := dialManager(t, a)
	second := dialManager(t, a)
	startWithGlossary(t, first, "replay", []string{"final=>任务甲"})
	startWithGlossary(t, second, "replay", []string{"final=>任务乙"})

	first.audio(sample)
	first.write(frame{Type: "end"})
	if f := first.read("sentence"); *f.Text != "任务甲" {
		t.Fatalf("first job: %q", *f.Text)
	}
	first.read("window")
	first.read("done")

	second.audio(sample)
	second.write(frame{Type: "end"})
	if f := second.read("sentence"); *f.Text != "任务乙" {
		t.Fatalf("second job: %q", *f.Text)
	}
	second.read("window")
	second.read("done")
}

// A start frame without glossary behaves exactly as in 0.4.0: no rules are
// added, and the static vocabulary still applies.
func TestProviderEmptyGlossaryUsesStaticOnly(t *testing.T) {
	a := upstream(t, "live")
	a.vocabLines = []string{"final=>静态结果"}
	m := dialManager(t, a)
	startWithGlossary(t, m, "live", nil)
	m.audio(sample)
	m.read("interim")
	m.write(frame{Type: "flush"})
	if f := m.read("sentence"); f.Text == nil || *f.Text != "静态结果" {
		t.Fatalf("empty glossary altered static behavior: %+v", f.Text)
	}
	m.read("flushed")
	m.write(frame{Type: "end"})
	m.read("done")
}

func TestProviderSilentReplay(t *testing.T) {
	m := dialManager(t, upstream(t, "silence"))
	m.start("replay")
	m.audio(sample)
	m.write(frame{Type: "end"})
	if !m.read("window").Kept {
		t.Fatal("empty window replaced existing text")
	}
	m.read("done")
}

func TestResolveAppKeyDefaultAndOverride(t *testing.T) {
	if got := resolveAppKey(""); got != defaultAppKey {
		t.Fatalf("empty secret should fall back to built-in key, len=%d", len(got))
	}
	if got := resolveAppKey("   "); got != defaultAppKey {
		t.Fatalf("blank secret should fall back, len=%d", len(got))
	}
	if got := resolveAppKey("  custom-key  "); got != "custom-key" {
		t.Fatalf("explicit secret should override, got %q", got)
	}
}
