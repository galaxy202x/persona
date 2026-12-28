package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// ---- Red tests for fail-closed upstream JSON handling ----

func TestEmptyTranscriptionBodyIsRejected(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusNoContent} {
		for _, body := range []string{"", "   ", "\n\t"} {
			res, err := parseSTTResponse([]byte(body), "application/json", status, 0, 1)
			if err == nil {
				t.Errorf("status %d body %q: expected fail-closed error, got result %+v", status, body, res)
			}
		}
	}
}

// ---- Red tests for strict settings/config decoding ----

func TestInitRejectsMalformedConfig(t *testing.T) {
	cases := map[string]json.RawMessage{
		"duplicate exact key":  json.RawMessage(`{"stt_url":"http://a/v1","stt_url":"http://b/v1"}`),
		"duplicate folded key": json.RawMessage(`{"stt_url":"http://a/v1","STT_URL":"http://b/v1"}`),
		"wrong case known key": json.RawMessage(`{"STT_URL":"http://a/v1"}`),
		"trailing object":      json.RawMessage(`{"stt_url":"http://a/v1"}{"stt_url":"http://b/v1"}`),
		"trailing scalar":      json.RawMessage(`{"stt_url":"http://a/v1"} "x"`),
		"wrong integer type":   json.RawMessage(`{"tts_sample_rate":"24000"}`),
		"nested duplicate key": json.RawMessage(`{"advanced":{"language":"en","LANGUAGE":"ja"}}`),
		"nested wrong case":    json.RawMessage(`{"advanced":{"LANGUAGE":"en"}}`),
		"invalid utf8":         json.RawMessage(`{"stt_model":"a` + string([]byte{0xff}) + `b"}`),
	}
	deep := json.RawMessage(`{"advanced":` + strings.Repeat(`{"x":`, 70) + `1` + strings.Repeat(`}`, 70) + `}`)
	cases["excessive nesting"] = deep
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			prog := Program()
			init := &ext.Init{InitializeParams: wire.InitializeParams{Config: raw}}
			_, err := prog.Init(context.Background(), init, nil)
			if err == nil {
				t.Fatalf("Init accepted malformed config %s: %s", name, raw)
			}
		})
	}
}

func TestInitAcceptsNullEmptyAndAdditiveKeys(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`{}`), json.RawMessage(`null`), json.RawMessage(`   `)} {
		prog := Program()
		init := &ext.Init{InitializeParams: wire.InitializeParams{Config: raw}}
		if _, err := prog.Init(context.Background(), init, nil); err != nil {
			t.Fatalf("Init should accept empty/null config %q: %v", raw, err)
		}
	}
	// Unknown future keys remain allowed for rolling-upgrade compatibility.
	prog := Program()
	init := &ext.Init{InitializeParams: wire.InitializeParams{
		Config: json.RawMessage(`{"future_option":1,"advanced":{"future_nested":true}}`),
	}}
	if _, err := prog.Init(context.Background(), init, nil); err != nil {
		t.Fatalf("additive unknown keys should be accepted: %v", err)
	}
}

func TestSettingsRPCRejectsKnownKeyCaseVariant(t *testing.T) {
	pl := newPlugin(settingsForm{}, "", "en", nil)
	for _, raw := range []string{
		`{"Config":{}}`,
		`{"secrets":{},"PROXY":""}`,
		`{"config":{"STT_MODEL":"x"}}`,
	} {
		if _, err := pl.settings(context.Background(), "check", []byte(raw)); err == nil {
			t.Fatalf("settings.check accepted wrong-case known key: %s", raw)
		}
	}
}

func TestSettingsRPCRejectsMalformedParams(t *testing.T) {
	pl := newPlugin(settingsForm{}, "", "en", nil)
	raw := []byte(`{"config":{"stt_url":"http://a/v1","stt_url":"http://b/v1"}}`)
	if _, err := pl.settings(context.Background(), "check", raw); err == nil {
		t.Fatal("settings.check accepted duplicate config keys")
	}

	outer := []byte(`{"config":{},"config":{}}`)
	if _, err := pl.settings(context.Background(), "check", outer); err == nil {
		t.Fatal("settings.check accepted duplicate outer keys")
	}
}

func TestSpeakRejectsDuplicateAndInvalidUTF8(t *testing.T) {
	pl := newPlugin(settingsForm{}, "", "en", nil)
	h := pl.Handler()

	// Duplicate key must be a 400 bad request, not silently last-wins and then 503 no_upstream.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/speech/openai/speak",
		bytes.NewBufferString(`{"text":"hi","text":"bye"}`))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("duplicate key: status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}

	// Invalid UTF-8 must be rejected rather than replaced and accepted.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/speech/openai/speak",
		bytes.NewReader([]byte("{\"text\":\"hi\xff\"}")))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid utf8: status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}
}

func TestSpeakRejectsEmptyUnknownAndCaseVariantKeys(t *testing.T) {
	pl := newPlugin(settingsForm{}, "", "en", nil)
	h := pl.Handler()
	cases := map[string]string{
		"empty body":     "",
		"null body":      "null",
		"capital key":    `{"Text":"hi"}`,
		"unknown key":    `{"text":"hi","extra":1}`,
		"folded key":     `{"TEXT":"hi"}`,
		"trailing token": `{"text":"hi"} {}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/speech/openai/speak", bytes.NewBufferString(body))
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status=%d body=%s, want 400", name, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestResolveURLRejectsBiDiAndUnencodedSpace(t *testing.T) {
	for _, raw := range []string{
		"http://example.com/a\u202eb",
		"http://example.com/a\u061cb",
		"http://example.com/a\u200bb",
		"http://example.com/a b",
		"http://example.com/a\tb",
	} {
		if _, err := resolveSTTURL(raw); err == nil {
			t.Errorf("resolveSTTURL(%q) accepted unsafe URL", raw)
		}
	}
}

// ---- Red tests for HTTP error-path body closure and credential redaction ----

type errRespRoundTripper struct {
	body io.ReadCloser
	err  error
}

func (e errRespRoundTripper) RoundTrip(_ *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusFound,
		Header:     make(http.Header),
		Body:       e.body,
	}, e.err
}

func TestCloseResponseOnError(t *testing.T) {
	// An error with a non-nil response body must close it exactly once.
	var closed atomic.Int64
	body := &trackedBody{ReadCloser: io.NopCloser(strings.NewReader("redirect")), counter: &closed}
	closeResponseOnError(&http.Response{Body: body}, errors.New("redirect policy"))
	if got := closed.Load(); got != 1 {
		t.Fatalf("close count=%d, want 1", got)
	}

	// Nil response or body must be a safe no-op.
	closeResponseOnError(nil, errors.New("boom"))
	closeResponseOnError(&http.Response{}, errors.New("boom"))

	// On success the caller owns the close; the helper must not close early.
	closed.Store(0)
	body2 := &trackedBody{ReadCloser: io.NopCloser(strings.NewReader("ok")), counter: &closed}
	closeResponseOnError(&http.Response{Body: body2}, nil)
	if got := closed.Load(); got != 0 {
		t.Fatalf("close count=%d without error, want 0", got)
	}
}

func TestDoErrorClosesResponseBodyAtCallSite(t *testing.T) {
	// A redirect-policy rejection makes Do return both a response and an error.
	// The STT call site must close that response body on its error path.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/target", http.StatusFound)
	}))
	defer srv.Close()

	var closed atomic.Int64
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect policy") },
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := http.DefaultTransport.RoundTrip(req)
			if resp != nil && resp.Body != nil {
				resp.Body = &trackedBody{ReadCloser: resp.Body, counter: &closed}
			}
			return resp, err
		}),
	}
	_, err := transcribeWAV(context.Background(), client, srv.URL+"/v1/audio/transcriptions",
		"k", "whisper-1", "", "", make([]byte, 2*bytesPerSec), 0)
	if err == nil {
		t.Fatal("expected redirect policy error")
	}
	if closed.Load() == 0 {
		t.Fatal("response body was not closed on Do error at the call site")
	}
}

type trackedBody struct {
	io.ReadCloser
	counter *atomic.Int64
}

func (b *trackedBody) Close() error {
	b.counter.Add(1)
	return b.ReadCloser.Close()
}

func TestUpstreamErrorsDoNotLeakCredentials(t *testing.T) {
	const key = "sk-test-SECRET-0123456789"

	t.Run("url userinfo", func(t *testing.T) {
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, &url.Error{Op: "Post", URL: req.URL.String(), Err: errors.New("dial failure")}
		})}
		_, err := transcribeWAV(context.Background(), client,
			"http://user:passw0rd@127.0.0.1:1/v1/audio/transcriptions",
			key, "whisper-1", "", "", make([]byte, 2*bytesPerSec), 0)
		if err == nil {
			t.Fatal("expected network error")
		}
		if strings.Contains(err.Error(), "passw0rd") {
			t.Fatalf("error leaks URL userinfo: %v", err)
		}
	})

	t.Run("upstream echoes key in message", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"token `+key+` rejected"}}`)
		}))
		defer srv.Close()
		_, err := transcribeWAV(context.Background(), srv.Client(), srv.URL+"/v1/audio/transcriptions",
			key, "whisper-1", "", "", make([]byte, bytesPerSec), 0)
		if err == nil {
			t.Fatal("expected auth error")
		}
		if strings.Contains(err.Error(), key) {
			t.Fatalf("error leaks API key: %v", err)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCanceledContextPreservesErrorChain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := transcribeWAV(ctx, http.DefaultClient, "http://127.0.0.1:1/v1/audio/transcriptions",
		"k", "whisper-1", "", "", make([]byte, bytesPerSec), 0)
	if err == nil {
		t.Fatal("expected canceled request error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error chain lost context.Canceled: %v", err)
	}
}

// Board generation fencing

func TestBoardLoadClearsStaleGeneration(t *testing.T) {
	dir := t.TempDir()
	b := board{}
	fp1 := fingerprint("", settingsForm{STTURL: "http://a/v1"})
	b.load(dir, fp1)
	b.put(fp1, serviceASR, &serviceState{OK: true, Source: sourceUse})

	fp2 := fingerprint("", settingsForm{STTURL: "http://b/v1"})
	b.load(dir, fp2)
	asr, tts := b.get()
	if asr != nil || tts != nil {
		t.Fatalf("stale cross-generation state after load: asr=%+v tts=%+v", asr, tts)
	}
}

// Property test: a random sequence of generation loads and writes must never
// expose state that belongs to a different fingerprint. 12 bounded seeds.
func TestBoardGenerationProperty(t *testing.T) {
	const seeds = 12
	for seed := int64(1); seed <= seeds; seed++ {
		t.Run("seed", func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			dir := t.TempDir()
			b := board{}
			prints := []string{"fp-a", "fp-b", "fp-c"}
			current := prints[rng.Intn(len(prints))]
			b.load(dir, current)
			filePrint := current
			mismatches := 0
			writes := 0

			for step := 0; step < 40; step++ {
				if rng.Intn(3) == 0 {
					// Re-init to a (possibly different) generation.
					target := prints[rng.Intn(len(prints))]
					b.load(dir, target)
					if target != filePrint {
						mismatches++
						asr, tts := b.get()
						if asr != nil || tts != nil {
							t.Fatalf("seed %d step %d: stale state after load %q (file %q): asr=%+v",
								seed, step, target, filePrint, asr)
						}
						current = target
					} else {
						current = target
					}
				}
				if rng.Intn(2) == 0 {
					st := &serviceState{OK: true, Source: sourceUse}
					b.put(current, serviceASR, st)
					filePrint = current
					writes++
					asr, _ := b.get()
					if asr == nil {
						t.Fatalf("seed %d step %d: state missing after matching write", seed, step)
					}
				}
			}
			// Anti-vacuity: the seed must actually have exercised generation mismatch and writes.
			if mismatches == 0 {
				t.Fatalf("seed %d never switched generation; property vacuous", seed)
			}
			if writes == 0 {
				t.Fatalf("seed %d never wrote state; property vacuous", seed)
			}
		})
	}
}

// ---- Concurrent Init vs HTTP reads must be race-free ----

func TestInitConcurrentWithStatusReads(t *testing.T) {
	prog := Program()
	srv := httptest.NewServer(prog.HTTP)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	configs := []json.RawMessage{
		json.RawMessage(`{"stt_url":"http://127.0.0.1:1/v1","tts_url":"http://127.0.0.1:2/v1"}`),
		json.RawMessage(`{"stt_url":"http://127.0.0.1:3/v1","advanced":{"language":"en"}}`),
		json.RawMessage(`{}`),
	}
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				raw := configs[(i+g)%len(configs)]
				init := &ext.Init{InitializeParams: wire.InitializeParams{Config: raw}}
				_, _ = prog.Init(ctx, init, nil)
			}
		}(g)
	}
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				resp, err := http.Get(srv.URL + "/transcription/openai/info")
				if err == nil {
					_ = resp.Body.Close()
				}
				resp, err = http.Get(srv.URL + "/speech/openai/info")
				if err == nil {
					_ = resp.Body.Close()
				}
			}
		}()
	}
	wg.Wait()
}

// ---- Bounded seeded property test for the streaming window state machine ----

func TestTranscriptionWindowStateMachineProperty(t *testing.T) {
	const seeds = 12
	for seed := int64(1); seed <= seeds; seed++ {
		t.Run("seed", func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed*7919 + 1))
			pl := newPlugin(settingsForm{
				STTURL:   "http://127.0.0.1:1/v1",
				Advanced: advancedSettings{VADSilenceMS: 400, LiveWindowS: 3},
			}, "", "en", nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			j := &transcriptionJob{
				pl:                pl,
				ctx:               ctx,
				cancel:            cancel,
				work:              make(chan workItem, 2048),
				workDone:          make(chan struct{}),
				in:                make(chan inMsg, 64),
				mode:              wire.TranscriptionLive,
				started:           true,
				workerOn:          true,
				vadSilenceSamples: durationToSamples(400 * time.Millisecond),
				liveWindowSamples: durationToSamples(3 * time.Second),
				preRollBytes:      int(durationToSamples(200*time.Millisecond)) * 2,
			}

			// Guaranteed robust utterance + pause first, then random speech/silence runs.
			var pcm bytes.Buffer
			pcm.Write(makeTonePCM(1200*time.Millisecond, 2500))
			pcm.Write(makeSilencePCM(600 * time.Millisecond))
			for run := 0; run < 8; run++ {
				dur := time.Duration(200+rng.Intn(900)) * time.Millisecond
				n := int(durationToSamples(dur))
				buf := make([]byte, n*2)
				if run%2 == 0 {
					for i := 0; i < n; i++ {
						v := int16(2500 * math.Sin(2*math.Pi*440*float64(i)/sampleRate))
						binaryPut(buf, i*2, uint16(v))
					}
				}
				pcm.Write(buf)
				if run%2 == 1 {
					pcm.Write(makeSilencePCM(time.Duration(300+rng.Intn(500)) * time.Millisecond))
				}
			}
			// A long silence after the speech lets the live VAD emit an ack.
			pcm.Write(makeSilencePCM(5500 * time.Millisecond))
			// Split the stream into random-sized audio steps.
			raw := pcm.Bytes()
			pos := 0
			for pos < len(raw) {
				step := audioStepBytes
				if rng.Intn(3) != 0 {
					step = (1 + rng.Intn(audioStepBytes/2)) * 2
				}
				if pos+step > len(raw) {
					step = len(raw) - pos
				}
				j.onAudio(raw[pos : pos+step])
				pos += step
			}
			j.onFlush()
			j.onEnd()

			var chunks []workItem
			acks := 0
			done := false
			for !done {
				select {
				case item := <-j.work:
					switch item.kind {
					case workChunk:
						chunks = append(chunks, item)
					case workAck:
						acks++
					case workEnd:
						done = true
					}
				default:
					t.Fatal("work channel unexpectedly empty before end item")
				}
			}
			if len(chunks) == 0 {
				t.Fatalf("seed %d produced no transcription chunks; property vacuous", seed)
			}
			var prevTo float64
			for i, c := range chunks {
				if len(c.pcm) == 0 || len(c.pcm)%2 != 0 {
					t.Fatalf("seed %d chunk %d has bad pcm len %d", seed, i, len(c.pcm))
				}
				if c.to < c.from {
					t.Fatalf("seed %d chunk %d reversed range %.3f..%.3f", seed, i, c.from, c.to)
				}
				wantDur := float64(len(c.pcm)/2) / float64(sampleRate)
				if math.Abs((c.to-c.from)-wantDur) > 0.05 {
					t.Fatalf("seed %d chunk %d range %.3f..%.3f does not match pcm %.3fs",
						seed, i, c.from, c.to, wantDur)
				}
				if i > 0 && c.from+0.05 < prevTo {
					t.Fatalf("seed %d chunk %d overlaps previous end: prevTo=%.3f from=%.3f",
						seed, i, prevTo, c.from)
				}
				prevTo = c.to
			}
			if acks == 0 {
				t.Fatalf("seed %d produced no ack frames", seed)
			}
		})
	}
}

func binaryPut(b []byte, off int, v uint16) {
	b[off] = byte(v)
	b[off+1] = byte(v >> 8)
}

// ---- Status file symlink / size hardening ----

func TestReadStatusFileRejectsSymlinkAndOversize(t *testing.T) {
	dir := t.TempDir()

	// Missing file is empty, no error.
	if raw, err := readStatusFile(filepath.Join(dir, "missing.json")); err != nil || len(raw) != 0 {
		t.Fatalf("missing file: raw=%q err=%v", raw, err)
	}

	target := filepath.Join(dir, "target.json")
	if err := os.WriteFile(target, []byte(`{"print":"fp"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, statusFile)
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if _, err := readStatusFile(link); err == nil {
		t.Fatal("readStatusFile followed a symlink")
	}
	b := board{}
	b.load(dir, "fp")
	if asr, tts := b.get(); asr != nil || tts != nil {
		t.Fatalf("board loaded state through symlink: asr=%+v tts=%+v", asr, tts)
	}

	big := filepath.Join(dir, "big.json")
	if err := os.WriteFile(big, bytes.Repeat([]byte("x"), maxStatusFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readStatusFile(big); err == nil {
		t.Fatal("readStatusFile accepted an oversized file")
	}
}

func TestBoardSaveRejectsSymlinkTargetAndSymlinkDir(t *testing.T) {
	realDir := t.TempDir()

	// A symlinked status file must not be replaced.
	target := filepath.Join(realDir, "target.json")
	if err := os.WriteFile(target, []byte(`{"print":"old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(realDir, statusFile)
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	b := board{}
	b.load(realDir, "fp")
	b.put("fp", serviceASR, &serviceState{OK: true, Source: sourceUse})
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("save replaced or removed the symlink target path")
	}
	if got, _ := os.ReadFile(target); string(got) != `{"print":"old"}` {
		t.Fatalf("symlink target was overwritten: %s", got)
	}

	// A symlinked data directory must not receive a status file.
	parent := t.TempDir()
	real := filepath.Join(parent, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(parent, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	b2 := board{}
	b2.load(alias, "fp2")
	b2.put("fp2", serviceTTS, &serviceState{OK: true, Source: sourceUse})
	if _, err := os.Stat(filepath.Join(real, statusFile)); !os.IsNotExist(err) {
		t.Fatalf("write landed in symlinked directory: err=%v", err)
	}
	entries, _ := os.ReadDir(real)
	if len(entries) != 0 {
		t.Fatalf("unexpected files in symlinked dir: %v", entries)
	}
}

// ---- Secret redaction coverage ----

func TestRedactSecretsCoversSchemesAndAssignments(t *testing.T) {
	cases := map[string]string{
		"bare bearer":  "Bearer abc123def456ghi",
		"bare basic":   "Basic dXNlcjpwYXNzZXdvcg==",
		"x-api-key":    "x-api-key: sk-live-1234567890abcdef",
		"api key eq":   "api_key=supersecretvalue123",
		"token colon":  `{"token":"tok-abcdef123456"}`,
		"sk prefix":    "sk-proj-ABCDEFGHIJKLMNOP",
		"bearer colon": "Authorization: Bearer sk-test-9999999999",
	}
	for name, in := range cases {
		out := redactSecrets(in, "")
		if strings.Contains(out, "abc123def456ghi") ||
			strings.Contains(out, "dXNlcjpwYXNzZXdvcg==") ||
			strings.Contains(out, "sk-live-1234567890abcdef") ||
			strings.Contains(out, "supersecretvalue123") ||
			strings.Contains(out, "tok-abcdef123456") ||
			strings.Contains(out, "ABCDEFGHIJKLMNOP") ||
			strings.Contains(out, "sk-test-9999999999") {
			t.Errorf("%s leaked secret: %q", name, out)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Errorf("%s was not redacted: %q", name, out)
		}
	}
	// Ordinary prose must not be rewritten.
	for _, in := range []string{"Invalid API key provided", "authorization required", "token limit reached"} {
		if got := redactSecrets(in, ""); got != in {
			t.Errorf("benign text changed: %q -> %q", in, got)
		}
	}
	// Exact output must not double-redact or leave brackets.
	for in, want := range map[string]string{
		"Bearer abc123def456":                "Bearer [REDACTED]",
		"Authorization: Bearer sk-abcdef123": "Authorization: Bearer [REDACTED]",
		`{"token":"tok-abcdef123456"}`:       `{"token":"[REDACTED]"}`,
		"api_key=supersecretvalue123":        "api_key=[REDACTED]",
	} {
		if got := redactSecrets(in, ""); got != want {
			t.Errorf("redactSecrets(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRedactSecretsHeaderParenAndQueryLeaks(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"letter authorization secret", "Authorization: mysecretkey failed", "Authorization: [REDACTED] failed"},
		{"letter proxy-authorization secret", "Proxy-Authorization: myproxytoken failed", "Proxy-Authorization: [REDACTED] failed"},
		{"letter bearer colon secret", "Bearer: mysecretkey failed", "Bearer: [REDACTED] failed"},
		{"letter basic colon secret", "Basic: mybasicsecret failed", "Basic: [REDACTED] failed"},
		{"known bearer scheme kept", "Authorization: Bearer mysecretkey failed", "Authorization: Bearer [REDACTED] failed"},
		{"known basic scheme kept", "Proxy-Authorization: Basic mybasicsecret failed", "Proxy-Authorization: Basic [REDACTED] failed"},
		{"token scheme keeps credential redacted", "Authorization: Token mysecretkey failed", "Authorization: Token [REDACTED] failed"},
		{"apikey scheme keeps credential redacted", "Authorization: ApiKey mysecretkey failed", "Authorization: ApiKey [REDACTED] failed"},
		{"hyphenated apikey scheme redacts credential", "Authorization: Api-Key secret123", "Authorization: Api-Key [REDACTED]"},
		{"aws signature scheme redacts parameters", "Authorization: AWS4-HMAC-SHA256 Credential=AKIA/2026, SignedHeaders=host, Signature=deadbeef", "Authorization: AWS4-HMAC-SHA256 [REDACTED]"},
		{"unknown scheme redacts remainder", "Authorization: CustomScheme secret123", "Authorization: [REDACTED]"},
		{"digest scheme redacts parameters", "Authorization: Digest username=\"bob\", response=\"deadbeef\"", "Authorization: Digest [REDACTED]"},
		{"marker suffix in header redacted", "Authorization: Bearer [REDACTED]secret123", "Authorization: Bearer [REDACTED]"},
		{"marker suffix in bare scheme redacted", "Bearer [REDACTED]secret123", "Bearer [REDACTED]"},
		{"marker suffix in json redacted", "{\"api_key\":\"[REDACTED]secret123\"}", "{\"api_key\":\"[REDACTED]\"}"},
		{"quoted json key with spaces before colon", "{\"api_key\" : \"secret123\"}", "{\"api_key\" : \"[REDACTED]\"}"},
		{"quoted bearer credential", "Authorization: Bearer \"secret with space\" failed", "Authorization: Bearer \"[REDACTED]\" failed"},
		{"quoted authorization value", "Authorization: \"secret with space\" failed", "Authorization: \"[REDACTED]\" failed"},
		{"json authorization token value", "{\"Authorization\":\"Token mysecretkey\"}", "{\"Authorization\":\"[REDACTED]\"}"},
		{"json authorization bearer value", "{\"Authorization\":\"Bearer mysecretkey\"}", "{\"Authorization\":\"[REDACTED]\"}"},
		{"apikey assignment", "apikey=mysecretkey", "apikey=[REDACTED]"},
		{"refresh token assignment", "refresh_token=mysecretkey", "refresh_token=[REDACTED]"},
		{"quoted bare bearer credential", "Bearer \"secret with space\" failed", "Bearer \"[REDACTED]\" failed"},
		{"quoted json credential", "{\"api_key\": \"secret with space\"}", "{\"api_key\": \"[REDACTED]\"}"},
		{"escaped quote in json credential", "{\"api_key\":\"a\\\"b c\"}", "{\"api_key\":\"[REDACTED]\"}"},
		{"env style api key", "OPENAI_API_KEY=supersecret123", "OPENAI_API_KEY=[REDACTED]"},
		{"lower env style api key", "openai_api_key=supersecret123", "openai_api_key=[REDACTED]"},
		{"password assignment", "password=hunter2", "password=[REDACTED]"},
		{"quoted secret assignment", "{\"secret\":\"abc def\"}", "{\"secret\":\"[REDACTED]\"}"},
		{"already redacted header stays", "Authorization: Bearer \"[REDACTED]\"", "Authorization: Bearer \"[REDACTED]\""},
		{"already redacted assignment stays", "{\"token\":\"[REDACTED]\"}", "{\"token\":\"[REDACTED]\"}"},
		{"paren in proxy password", "Post \"https://user:sec)ret@proxy.example:8080/v1/audio/speech\"", "Post \"https://[REDACTED]@proxy.example:8080/v1/audio/speech\""},
		{"bracket in proxy password", "Post \"https://user:pa]ss@proxy.example:8080/v1/audio/speech\"", "Post \"https://[REDACTED]@proxy.example:8080/v1/audio/speech\""},
		{"bracketed url keeps closing bracket", "[https://user:pass@host]", "[https://[REDACTED]@host]"},
		{"ipv6 url keeps host", "https://user:pass@[::1]:8080/v1", "https://[REDACTED]@[::1]:8080/v1"},
		{"overlapping url after bracket still redacted", "https://host]https://u:p@h", "https://host]https://[REDACTED]@h"},
		{"proxy wrapper paren keeps outer", "proxy(https://u:secretpw@h):a@b", "proxy(https://[REDACTED]@h):a@b"},
		{"query key param", "Post \"https://api.example/v1/audio/speech?key=secretval&model=tts-1\"", "Post \"https://api.example/v1/audio/speech?key=[REDACTED]&model=tts-1\""},
		{"query api-key param", "Post \"https://api.example/v1/audio/transcriptions?api-key=azuresecret&api-version=2024\"", "Post \"https://api.example/v1/audio/transcriptions?api-key=[REDACTED]&api-version=2024\""},
		{"query api_key preserves next param", "Post \"https://api.example/v1/audio/speech?api_key=mysecret&model=tts-1\"", "Post \"https://api.example/v1/audio/speech?api_key=[REDACTED]&model=tts-1\""},
		{"query access_token param", "https://api.example/v1/audio/speech?access_token=tok123&voice=alloy", "https://api.example/v1/audio/speech?access_token=[REDACTED]&voice=alloy"},
		{"query token with slash and question", "https://api.example/v1/audio/speech?token=abc/def?ghi&voice=alloy", "https://api.example/v1/audio/speech?token=[REDACTED]&voice=alloy"},
		{"nested query token redacted", "https://api.example/v1/audio/speech?next=https://other.example/cb?token=secret&voice=alloy", "https://api.example/v1/audio/speech?next=https://other.example/cb?token=[REDACTED]&voice=alloy"},
		{"second question starts param", "https://api.example/v1/audio/speech?a=1?token=secret", "https://api.example/v1/audio/speech?a=1?token=[REDACTED]"},
		{"query password param", "https://api.example/v1/audio/speech?password=p%2Fq&voice=alloy", "https://api.example/v1/audio/speech?password=[REDACTED]&voice=alloy"},
		{"query token inside paren", "proxy(https://api.example/v1/audio/speech?token=secret123)", "proxy(https://api.example/v1/audio/speech?token=[REDACTED])"},
		{"basic prefix is ordinary word", "basically ok", "basically ok"},
		{"basic underscore is not scheme", "basic_auth=1", "basic_auth=1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := redactSecrets(tc.in, ""); got != tc.want {
				t.Errorf("redactSecrets(%q)\n got %q\nwant %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestScrubErrorPreservesChainWhenRedacted(t *testing.T) {
	const secret = "plainsecret123"
	base := &failure{
		service: serviceASR,
		kind:    failNetwork,
		err:     fmt.Errorf("rejected %s: %w", secret, context.Canceled),
	}
	err := scrubError(base, secret)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("redacted error still leaks secret: %v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("errors.Is lost context.Canceled: %v", err)
	}
	var f *failure
	if !errors.As(err, &f) || f.kind != failNetwork {
		t.Fatalf("errors.As lost *failure: %v", err)
	}
}

// ---- Speak PCM byte circuit breaker ----

func TestSpeakCapsStreamedPCM(t *testing.T) {
	old := speakAudioCapSeconds
	speakAudioCapSeconds = 1.0 // 48000 bytes at the default 24 kHz rate
	t.Cleanup(func() { speakAudioCapSeconds = old })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(bytes.Repeat([]byte{1, 2}, 120000)) // 240000 bytes
	}))
	defer srv.Close()

	pl := newPlugin(settingsForm{TTSURL: srv.URL + "/v1/audio/speech"}, "", "en", nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/speech/openai/speak",
		bytes.NewBufferString(`{"text":"hi"}`))
	pl.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s, want streamed 200 header", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() == 0 {
		t.Fatal("expected some PCM before the limit")
	}
	if rec.Body.Len() > 48000 {
		t.Fatalf("streamed %d bytes, cap 48000", rec.Body.Len())
	}
}

// ---- Concurrent initialization vs language/status reads ----

func TestInitConcurrentWithLangReaders(t *testing.T) {
	pl := newPlugin(settingsForm{}, "", "en", nil)
	ctx := context.Background()
	var wg sync.WaitGroup
	configs := []json.RawMessage{
		json.RawMessage(`{"stt_url":"http://127.0.0.1:1/v1","advanced":{"language":"zh"}}`),
		json.RawMessage(`{"stt_url":"http://127.0.0.1:2/v1","advanced":{"language":"ja"}}`),
		json.RawMessage(`{}`),
	}
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				init := &ext.Init{InitializeParams: wire.InitializeParams{Config: configs[(i+g)%len(configs)]}}
				_ = pl.initialize(init)
			}
		}(g)
	}
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				_, _ = pl.renderStatus(ctx, &ext.UIRequest{Locale: "en"})
				// Invalid URL takes the localized error branch that reads the lang snapshot.
				_ = pl.checkSettings(ctx, settingsForm{STTURL: "ftp://invalid"}, "", http.DefaultClient)
				_ = pl.statusView("en")
			}
		}()
	}
	wg.Wait()
}

func TestBoardLoadAndResetClearPath(t *testing.T) {
	dir := t.TempDir()
	b := board{}
	fp := fingerprint("", settingsForm{STTURL: "http://a/v1"})
	b.load(dir, fp)
	if b.path == "" {
		t.Fatal("board path not set after valid load")
	}
	b.load("", fp)
	if b.path != "" {
		t.Fatalf("board path survived empty dir: %q", b.path)
	}
	notADir := filepath.Join(dir, "file")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.load(notADir, fp)
	if b.path != "" {
		t.Fatalf("board path survived non-directory: %q", b.path)
	}
	b.load(dir, fp)
	b.reset()
	if b.path != "" || b.print != "" {
		t.Fatalf("reset left path=%q print=%q", b.path, b.print)
	}
}

func TestInitializeUsesInitInfoDataDir(t *testing.T) {
	t.Setenv("PERSONA_EXTENSION_DATA", "")
	dir := t.TempDir()
	form := settingsForm{STTURL: "http://127.0.0.1:8000/v1"}
	fp := fingerprint("", form)
	seed := board{}
	seed.load(dir, fp)
	seed.put(fp, serviceASR, &serviceState{OK: true, Latency: 9, Source: sourceUse})

	pl := newPlugin(settingsForm{}, "", "en", nil)
	rawCfg, _ := json.Marshal(form)
	init := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, DataDir: dir},
			Config:    rawCfg,
		},
	}
	if err := pl.initialize(init); err != nil {
		t.Fatalf("initialize failed: %v", err)
	}
	asr, _ := pl.board.get()
	if asr == nil || !asr.OK || asr.Source != sourceUse {
		t.Fatalf("initialize ignored init.Info().DataDir; loaded asr=%+v", asr)
	}
}

func TestInitializeConcurrentGenerationsKeepBoardAligned(t *testing.T) {
	pl := newPlugin(settingsForm{}, "", "en", nil)
	dir := t.TempDir()
	configs := []json.RawMessage{
		json.RawMessage(`{"stt_url":"http://127.0.0.1:1/v1"}`),
		json.RawMessage(`{"stt_url":"http://127.0.0.1:2/v1"}`),
		json.RawMessage(`{"stt_url":"http://127.0.0.1:3/v1"}`),
		json.RawMessage(`{"stt_url":"http://127.0.0.1:4/v1"}`),
		json.RawMessage(`{"stt_url":"http://127.0.0.1:5/v1"}`),
	}
	for iter := 0; iter < 50; iter++ {
		var wg sync.WaitGroup
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				init := &ext.Init{InitializeParams: wire.InitializeParams{
					Extension: &wire.ExtensionInfo{ID: ExtensionID, DataDir: dir},
					Config:    configs[(iter+g)%len(configs)],
				}}
				_ = pl.initialize(init)
			}(g)
		}
		wg.Wait()
		cfg := pl.snapshot()
		if got, want := pl.board.currentPrint(), fingerprint(cfg.key, cfg.form); got != want {
			t.Fatalf("iteration %d: board print %s != cfg print %s", iter, got, want)
		}
	}
}

func TestInFlightOperationsFenceStatusBoardByGeneration(t *testing.T) {
	seedHealthy := func(t *testing.T, dir string, formB settingsForm) string {
		t.Helper()
		fpB := fingerprint("key-b", formB)
		seed := board{}
		seed.load(dir, fpB)
		seed.put(fpB, serviceASR, &serviceState{OK: true, Latency: 10, Source: sourceUse})
		seed.put(fpB, serviceTTS, &serviceState{OK: true, Latency: 11, Source: sourceUse})
		return fpB
	}
	assertHealthy := func(t *testing.T, pl *Plugin, dir, fpB string) {
		t.Helper()
		asr, tts := pl.board.get()
		if asr == nil || !asr.OK || asr.Source != sourceUse || tts == nil || !tts.OK || tts.Source != sourceUse {
			t.Fatalf("new generation B memory overwritten by stale A request: asr=%+v tts=%+v", asr, tts)
		}
		var reloaded board
		reloaded.load(dir, fpB)
		asrDisk, ttsDisk := reloaded.get()
		if asrDisk == nil || !asrDisk.OK || asrDisk.Source != sourceUse || ttsDisk == nil || !ttsDisk.OK || ttsDisk.Source != sourceUse {
			t.Fatalf("new generation B status.json overwritten by stale A request: asr=%+v tts=%+v", asrDisk, ttsDisk)
		}
	}
	reinitToB := func(t *testing.T, pl *Plugin, dir string, formB settingsForm) {
		t.Helper()
		rawCfg, _ := json.Marshal(formB)
		init := &ext.Init{
			InitializeParams: wire.InitializeParams{
				Extension: &wire.ExtensionInfo{ID: ExtensionID, DataDir: dir},
				Config:    rawCfg,
				Secrets:   map[string]string{SecretKey: "key-b"},
			},
		}
		if err := pl.initialize(init); err != nil {
			t.Fatalf("re-init to generation B failed: %v", err)
		}
	}

	t.Run("statusAction", func(t *testing.T) {
		dir := t.TempDir()
		formB := settingsForm{STTURL: "http://127.0.0.1:2/v1"}
		fpB := seedHealthy(t, dir, formB)

		entered := make(chan struct{})
		var once, releaseOnce sync.Once
		release := make(chan struct{})
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() { close(entered) })
			<-release
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"revoked"}}`))
		}))
		defer srvA.Close()
		defer unblock()

		formA := settingsForm{STTURL: srvA.URL + "/v1"}
		pl := newPlugin(formA, "key-a", "en", nil)
		pl.client = srvA.Client()
		pl.board.load(dir, fingerprint("key-a", formA))

		done := make(chan error, 1)
		go func() {
			_, err := pl.statusAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", Action: "test"}})
			done <- err
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("probe did not reach server A")
		}
		reinitToB(t, pl, dir, formB)
		unblock()
		if err := <-done; err != nil {
			t.Fatalf("statusAction error: %v", err)
		}
		assertHealthy(t, pl, dir, fpB)
	})

	t.Run("checkSettings", func(t *testing.T) {
		dir := t.TempDir()
		formB := settingsForm{STTURL: "http://127.0.0.1:2/v1"}
		fpB := seedHealthy(t, dir, formB)

		entered := make(chan struct{})
		var once, releaseOnce sync.Once
		release := make(chan struct{})
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() { close(entered) })
			<-release
			if strings.HasSuffix(r.URL.Path, "/audio/transcriptions") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"text":""}`))
				return
			}
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer srvA.Close()
		defer unblock()

		formA := settingsForm{STTURL: srvA.URL + "/v1"}
		pl := newPlugin(formA, "key-a", "en", nil)
		pl.client = srvA.Client()
		pl.board.load(dir, fingerprint("key-a", formA))

		done := make(chan wire.SettingsCheckResult, 1)
		go func() {
			done <- pl.checkSettings(t.Context(), formA, "key-a", srvA.Client())
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("settings check did not reach server A")
		}
		reinitToB(t, pl, dir, formB)
		unblock()
		if res := <-done; !res.Ok {
			t.Fatalf("in-flight settings check failed: %+v", res)
		}
		assertHealthy(t, pl, dir, fpB)
	})

	t.Run("serveSpeak", func(t *testing.T) {
		dir := t.TempDir()
		formB := settingsForm{STTURL: "http://127.0.0.1:2/v1"}
		fpB := seedHealthy(t, dir, formB)

		entered := make(chan struct{})
		var once, releaseOnce sync.Once
		release := make(chan struct{})
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() { close(entered) })
			<-release
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"revoked"}}`))
		}))
		defer srvA.Close()
		defer unblock()

		formA := settingsForm{TTSURL: srvA.URL + "/v1/audio/speech"}
		pl := newPlugin(formA, "key-a", "en", nil)
		pl.client = srvA.Client()
		pl.board.load(dir, fingerprint("key-a", formA))

		done := make(chan struct{})
		go func() {
			defer close(done)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/speech/openai/speak", bytes.NewBufferString(`{"text":"hello"}`))
			pl.Handler().ServeHTTP(rec, req)
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("speak did not reach server A")
		}
		reinitToB(t, pl, dir, formB)
		unblock()
		<-done
		assertHealthy(t, pl, dir, fpB)
	})

	t.Run("transcription", func(t *testing.T) {
		dir := t.TempDir()
		formB := settingsForm{STTURL: "http://127.0.0.1:2/v1"}
		fpB := seedHealthy(t, dir, formB)

		entered := make(chan struct{})
		var once, releaseOnce sync.Once
		release := make(chan struct{})
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() { close(entered) })
			<-release
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"revoked"}}`))
		}))
		defer srvA.Close()
		defer unblock()

		formA := settingsForm{STTURL: srvA.URL + "/v1"}
		pl := newPlugin(formA, "key-a", "en", nil)
		pl.client = srvA.Client()
		pl.board.load(dir, fingerprint("key-a", formA))

		conn, closeWS := dialTestWS(t, pl)
		defer closeWS()
		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
		_ = readFrame(t, conn) // ready
		sendAudio(t, conn, makeTonePCM(500*time.Millisecond, 2500))
		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFEnd})

		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("transcription did not reach server A")
		}
		reinitToB(t, pl, dir, formB)
		unblock()
		f := readFrame(t, conn)
		if f.Type != wire.TFError || !f.Fatal {
			t.Fatalf("expected fatal error frame from server A, got %+v", f)
		}
		assertHealthy(t, pl, dir, fpB)
	})
}
