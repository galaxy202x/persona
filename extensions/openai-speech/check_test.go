package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSettingsCheckAndStatusPage(t *testing.T) {
	t.Run("keyless local server with both STT and TTS passes", func(t *testing.T) {
		var sawSTT, sawTTS bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				t.Errorf("unexpected Authorization header on keyless check: %q", r.Header.Get("Authorization"))
			}
			switch r.URL.Path {
			case "/v1/audio/transcriptions":
				sawSTT = true
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"text":""}`))
			case "/v1/audio/speech":
				sawTTS = true
				w.Header().Set("Content-Type", "audio/pcm")
				_, _ = w.Write([]byte{1, 2, 3, 4})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		pl := newPlugin(settingsForm{}, "", "en", nil)
		res := pl.checkSettings(t.Context(), settingsForm{STTURL: srv.URL + "/v1"}, "", srv.Client())
		if !res.Ok || res.Error != "" {
			t.Fatalf("checkSettings failed: %+v", res)
		}
		if !sawSTT || !sawTTS {
			t.Fatalf("expected both probes: sawSTT=%v sawTTS=%v", sawSTT, sawTTS)
		}
	})

	t.Run("STT-only server with 404 on derived TTS still passes check and records TTS state", func(t *testing.T) {
		var sttCalls, ttsCalls int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/audio/transcriptions" {
				sttCalls++
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"text":""}`))
				return
			}
			ttsCalls++
			http.NotFound(w, r)
		}))
		defer srv.Close()

		dataDir := t.TempDir()
		pl := newPlugin(settingsForm{STTURL: srv.URL + "/v1"}, "", "en", nil)
		pl.board.load(dataDir, fingerprint("", pl.form))
		res := pl.checkSettings(t.Context(), pl.form, "", srv.Client())
		if !res.Ok {
			t.Fatalf("STT-only server should pass with derived TTS 404, got: %+v", res)
		}
		asr, tts := pl.board.get()
		if asr == nil || !asr.OK || tts == nil || tts.OK || tts.Kind != failNotFound {
			t.Fatalf("unexpected board state: asr=%+v tts=%+v", asr, tts)
		}

		// Subsequent save changing a non-STT setting skips ASR (already OK) and re-probes
		// derived TTS (still 404); it must continue to pass and preserve ASR state.
		next := pl.form
		next.Advanced.Language = "en"
		next.TTSVoice = "nova"
		res2 := pl.checkSettings(t.Context(), next, "", srv.Client())
		if !res2.Ok {
			t.Fatalf("subsequent save on STT-only server should pass when ASR is already verified, got: %+v", res2)
		}
		if sttCalls != 1 || ttsCalls != 2 {
			t.Fatalf("expected sttCalls=1 ttsCalls=2, got sttCalls=%d ttsCalls=%d", sttCalls, ttsCalls)
		}
		var reloaded board
		reloaded.load(dataDir, fingerprint("", next))
		asr2, tts2 := reloaded.get()
		if asr2 == nil || !asr2.OK || tts2 == nil || tts2.OK || tts2.Kind != failNotFound {
			t.Fatalf("unexpected reloaded board state after subsequent save: asr=%+v tts=%+v", asr2, tts2)
		}
	})

	t.Run("explicit tts_url returning 404 fails check", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/audio/transcriptions" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"text":""}`))
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		pl := newPlugin(settingsForm{}, "", "en", nil)
		res := pl.checkSettings(t.Context(), settingsForm{
			STTURL: srv.URL + "/v1",
			TTSURL: srv.URL + "/v1/audio/speech",
		}, "", srv.Client())
		if res.Ok || !strings.Contains(res.Error, "404") {
			t.Fatalf("expected 404 refusal for explicit tts_url, got: %+v", res)
		}
	})

	t.Run("401 refusal returns localized message in en, zh-Hans and ja", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid key"}}`))
		}))
		defer srv.Close()

		for _, tc := range []struct {
			lang string
			want string
		}{
			{"en", "refused authentication"},
			{"zh-Hans", "拒绝了鉴权"},
			{"ja", "認証が拒否"},
		} {
			pl := newPlugin(settingsForm{}, "", tc.lang, nil)
			res := pl.checkSettings(t.Context(), settingsForm{STTURL: srv.URL + "/v1"}, "bad-key", srv.Client())
			if res.Ok || !strings.Contains(res.Error, tc.want) {
				t.Errorf("lang %s: got %+v, want substring %q", tc.lang, res, tc.want)
			}
		}
	})

	t.Run("empty config passes check without network calls", func(t *testing.T) {
		pl := newPlugin(settingsForm{}, "", "en", nil)
		res := pl.checkSettings(t.Context(), settingsForm{}, "", &http.Client{})
		if !res.Ok {
			t.Fatalf("empty config should pass: %+v", res)
		}
	})

	t.Run("invalid URL rejected before network", func(t *testing.T) {
		pl := newPlugin(settingsForm{}, "", "en", nil)
		res := pl.checkSettings(t.Context(), settingsForm{STTURL: "ftp://invalid"}, "", &http.Client{})
		if res.Ok || res.Error == "" {
			t.Fatalf("invalid URL should fail: %+v", res)
		}
	})

	t.Run("status page renders unconfigured and tested states and rate-limits test button", func(t *testing.T) {
		origInterval := testInterval
		testInterval = time.Hour
		t.Cleanup(func() { testInterval = origInterval })

		unconfigured := newPlugin(settingsForm{}, "", "en", nil)
		v, err := unconfigured.renderStatus(t.Context(), &ext.UIRequest{Locale: "en"})
		if err != nil || len(v.Sections) != 1 || v.Sections[0].Items[0].Key != "need_url" {
			t.Fatalf("unconfigured view=%+v err=%v", v, err)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/audio/transcriptions" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"text":""}`))
				return
			}
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer srv.Close()

		pl := newPlugin(settingsForm{STTURL: srv.URL + "/v1"}, "", "en", nil)
		pl.client = srv.Client()
		pl.board.load(t.TempDir(), fingerprint("", pl.form))

		act, err := pl.statusAction(t.Context(), &ext.UIRequest{Locale: "en", Action: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if act.Toast != message("en", "toast_ok") || pl.tests.Load() != 1 {
			t.Fatalf("first test action: toast=%q tests=%d", act.Toast, pl.tests.Load())
		}
		if len(act.View.Sections) != 1 || act.View.Sections[0].Items[0].Badge == nil || act.View.Sections[0].Items[0].Badge.Tone != "positive" {
			t.Fatalf("unexpected connected view: %+v", act.View)
		}

		// Immediate second press is rate-limited (no extra probe).
		act2, err := pl.statusAction(t.Context(), &ext.UIRequest{Locale: "en", Action: "test"})
		if err != nil || pl.tests.Load() != 1 || act2.Toast != "" {
			t.Fatalf("rate-limited press: tests=%d toast=%q err=%v", pl.tests.Load(), act2.Toast, err)
		}

		// Verify settings RPC handler handles settings.check.
		rawParams, _ := json.Marshal(wire.SettingsCheckParams{
			Config: json.RawMessage(`{"stt_url":"` + srv.URL + `/v1"}`),
		})
		rpcRes, err := pl.settings(t.Context(), "check", rawParams)
		if err != nil {
			t.Fatal(err)
		}
		checkRes, ok := rpcRes.(wire.SettingsCheckResult)
		if !ok || !checkRes.Ok {
			t.Fatalf("rpc check result=%+v", rpcRes)
		}
	})
}

func TestMidflightCancelPreservesStatusBoardAndCooldown(t *testing.T) {
	t.Run("statusAction cancel preserves healthy board and rolls back cooldown", func(t *testing.T) {
		origInterval := testInterval
		testInterval = time.Hour
		t.Cleanup(func() { testInterval = origInterval })

		entered := make(chan struct{})
		var enterOnce sync.Once
		release := make(chan struct{})

		var mu sync.Mutex
		block := true
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			shouldBlock := block
			mu.Unlock()
			if shouldBlock {
				enterOnce.Do(func() { close(entered) })
				select {
				case <-r.Context().Done():
					return
				case <-release:
				}
			}
			if r.URL.Path == "/v1/audio/transcriptions" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"text":""}`))
				return
			}
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer srv.Close()
		defer close(release)

		dataDir := t.TempDir()
		form := settingsForm{STTURL: srv.URL + "/v1"}
		pl := newPlugin(form, "", "en", nil)
		pl.client = srv.Client()
		fp := fingerprint("", form)
		pl.board.load(dataDir, fp)
		pl.board.put(fp, serviceASR, &serviceState{OK: true, Latency: 12, Source: sourceUse})
		pl.board.put(fp, serviceTTS, &serviceState{OK: true, Latency: 15, Source: sourceUse})

		ctx, cancel := context.WithCancel(t.Context())
		type actionOutcome struct {
			res *wire.ActionResult
			err error
		}
		done := make(chan actionOutcome, 1)
		go func() {
			res, err := pl.statusAction(ctx, &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", Action: "test"}})
			done <- actionOutcome{res: res, err: err}
		}()

		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("probe did not reach upstream server")
		}
		cancel()

		out := <-done
		if !errors.Is(out.err, context.Canceled) || out.res != nil {
			t.Fatalf("canceled statusAction = (%+v, %v), want (nil, context.Canceled)", out.res, out.err)
		}
		asr, tts := pl.board.get()
		if asr == nil || !asr.OK || asr.Source != sourceUse || tts == nil || !tts.OK || tts.Source != sourceUse {
			t.Fatalf("healthy board corrupted after cancel: asr=%+v tts=%+v", asr, tts)
		}
		var reloaded board
		reloaded.load(dataDir, fp)
		asrDisk, ttsDisk := reloaded.get()
		if asrDisk == nil || !asrDisk.OK || asrDisk.Source != sourceUse || ttsDisk == nil || !ttsDisk.OK || ttsDisk.Source != sourceUse {
			t.Fatalf("status.json corrupted after cancel: asr=%+v tts=%+v", asrDisk, ttsDisk)
		}

		// Cooldown must be rolled back so an immediate retry actually runs.
		mu.Lock()
		block = false
		mu.Unlock()
		retryRes, err := pl.statusAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", Action: "test"}})
		if err != nil {
			t.Fatalf("immediate retry after cancel failed: %v", err)
		}
		if pl.tests.Load() != 1 || retryRes.Toast == "" {
			t.Fatalf("immediate retry was rate-limited after cancel: tests=%d toast=%q", pl.tests.Load(), retryRes.Toast)
		}
	})

	t.Run("checkSettings cancel preserves active board on disk", func(t *testing.T) {
		entered := make(chan struct{})
		var enterOnce sync.Once
		release := make(chan struct{})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			enterOnce.Do(func() { close(entered) })
			select {
			case <-r.Context().Done():
				return
			case <-release:
			}
		}))
		defer srv.Close()
		defer close(release)

		dataDir := t.TempDir()
		form := settingsForm{STTURL: srv.URL + "/v1"}
		pl := newPlugin(form, "", "en", nil)
		fp := fingerprint("", form)
		pl.board.load(dataDir, fp)
		// ASR is healthy; TTS is untested so checkSettings probes TTS for the same fingerprint.
		pl.board.put(fp, serviceASR, &serviceState{OK: true, Latency: 20, Source: sourceUse})

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan wire.SettingsCheckResult, 1)
		go func() {
			done <- pl.checkSettings(ctx, form, "", srv.Client())
		}()

		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("checkSettings probe did not reach upstream server")
		}
		cancel()
		<-done

		asr, tts := pl.board.get()
		if asr == nil || !asr.OK || tts != nil {
			t.Fatalf("board modified by canceled checkSettings: asr=%+v tts=%+v", asr, tts)
		}
		var reloaded board
		reloaded.load(dataDir, fp)
		asrDisk, ttsDisk := reloaded.get()
		if asrDisk == nil || !asrDisk.OK || ttsDisk != nil {
			t.Fatalf("status.json modified by canceled checkSettings: asr=%+v tts=%+v", asrDisk, ttsDisk)
		}
	})

	t.Run("genuine upstream timeout still records failNetwork", func(t *testing.T) {
		origMost := checkMost
		checkMost = 80 * time.Millisecond
		t.Cleanup(func() { checkMost = origMost })

		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer srv.Close()
		defer close(release)

		dataDir := t.TempDir()
		form := settingsForm{STTURL: srv.URL + "/v1"}
		pl := newPlugin(form, "", "en", nil)
		pl.client = srv.Client()
		fp := fingerprint("", form)
		pl.board.load(dataDir, fp)

		res, err := pl.statusAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", Action: "test"}})
		if err != nil || res == nil {
			t.Fatalf("timeout statusAction = (%+v, %v), want non-nil view and nil err", res, err)
		}
		asr, tts := pl.board.get()
		if asr == nil || asr.OK || asr.Kind != failNetwork || tts == nil || tts.OK || tts.Kind != failNetwork {
			t.Fatalf("timeout did not record failNetwork: asr=%+v tts=%+v", asr, tts)
		}
	})
}

// deadlineErrorContext reports context.DeadlineExceeded once expire is called,
// so a test can end an in-flight probe with a deadline without sleeping.
type deadlineErrorContext struct {
	context.Context
	done chan struct{}
	mu   sync.Mutex
	err  error
}

func newDeadlineErrorContext(parent context.Context) *deadlineErrorContext {
	return &deadlineErrorContext{Context: parent, done: make(chan struct{})}
}

func (c *deadlineErrorContext) Done() <-chan struct{} { return c.done }

func (c *deadlineErrorContext) Err() error {
	select {
	case <-c.done:
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.err
	default:
		return nil
	}
}

func (c *deadlineErrorContext) expire(err error) {
	c.mu.Lock()
	c.err = err
	c.mu.Unlock()
	close(c.done)
}

func TestProbeParentDeadlinePreservesStatusBoard(t *testing.T) {
	t.Run("statusAction", func(t *testing.T) {
		origInterval := testInterval
		testInterval = time.Hour
		t.Cleanup(func() { testInterval = origInterval })

		entered := make(chan struct{})
		var enterOnce sync.Once
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			enterOnce.Do(func() { close(entered) })
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer srv.Close()
		defer close(release)

		dataDir := t.TempDir()
		form := settingsForm{STTURL: srv.URL + "/v1"}
		pl := newPlugin(form, "", "en", nil)
		pl.client = srv.Client()
		fp := fingerprint("", form)
		pl.board.load(dataDir, fp)
		pl.board.put(fp, serviceASR, &serviceState{OK: true, Latency: 12, Source: sourceUse})
		pl.board.put(fp, serviceTTS, &serviceState{OK: true, Latency: 15, Source: sourceUse})

		ctx := newDeadlineErrorContext(t.Context())
		type outcome struct {
			res *wire.ActionResult
			err error
		}
		done := make(chan outcome, 1)
		go func() {
			res, err := pl.statusAction(ctx, &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", Action: "test"}})
			done <- outcome{res: res, err: err}
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("probe did not reach upstream server")
		}
		ctx.expire(context.DeadlineExceeded)
		out := <-done
		if !errors.Is(out.err, context.DeadlineExceeded) || out.res != nil {
			t.Fatalf("deadline statusAction = (%+v, %v), want (nil, context.DeadlineExceeded)", out.res, out.err)
		}
		asr, tts := pl.board.get()
		if asr == nil || !asr.OK || asr.Source != sourceUse || tts == nil || !tts.OK || tts.Source != sourceUse {
			t.Fatalf("healthy board corrupted after deadline: asr=%+v tts=%+v", asr, tts)
		}
		var reloaded board
		reloaded.load(dataDir, fp)
		asrDisk, ttsDisk := reloaded.get()
		if asrDisk == nil || !asrDisk.OK || ttsDisk == nil || !ttsDisk.OK {
			t.Fatalf("status.json corrupted after deadline: asr=%+v tts=%+v", asrDisk, ttsDisk)
		}
	})

	t.Run("checkSettings", func(t *testing.T) {
		entered := make(chan struct{})
		var enterOnce sync.Once
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			enterOnce.Do(func() { close(entered) })
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer srv.Close()
		defer close(release)

		dataDir := t.TempDir()
		form := settingsForm{STTURL: srv.URL + "/v1"}
		pl := newPlugin(form, "", "en", nil)
		fp := fingerprint("", form)
		pl.board.load(dataDir, fp)
		pl.board.put(fp, serviceASR, &serviceState{OK: true, Latency: 20, Source: sourceUse})

		ctx := newDeadlineErrorContext(t.Context())
		done := make(chan wire.SettingsCheckResult, 1)
		go func() {
			done <- pl.checkSettings(ctx, form, "", srv.Client())
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("checkSettings probe did not reach upstream server")
		}
		ctx.expire(context.DeadlineExceeded)
		<-done

		asr, tts := pl.board.get()
		if asr == nil || !asr.OK || tts != nil {
			t.Fatalf("board modified by deadline-expired checkSettings: asr=%+v tts=%+v", asr, tts)
		}
		var reloaded board
		reloaded.load(dataDir, fp)
		asrDisk, ttsDisk := reloaded.get()
		if asrDisk == nil || !asrDisk.OK || ttsDisk != nil {
			t.Fatalf("status.json modified by deadline-expired checkSettings: asr=%+v tts=%+v", asrDisk, ttsDisk)
		}
	})

	t.Run("settings handler", func(t *testing.T) {
		entered := make(chan struct{})
		var enterOnce sync.Once
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			enterOnce.Do(func() { close(entered) })
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer srv.Close()
		defer close(release)

		dataDir := t.TempDir()
		form := settingsForm{STTURL: srv.URL + "/v1"}
		pl := newPlugin(form, "", "en", nil)
		fp := fingerprint("", form)
		pl.board.load(dataDir, fp)
		pl.board.put(fp, serviceASR, &serviceState{OK: true, Latency: 20, Source: sourceUse})

		rawParams, err := json.Marshal(wire.SettingsCheckParams{
			Config: json.RawMessage(`{"stt_url":"` + srv.URL + `/v1"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx := newDeadlineErrorContext(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := pl.settings(ctx, "check", rawParams)
			done <- err
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("settings check probe did not reach upstream server")
		}
		ctx.expire(context.DeadlineExceeded)
		if err := <-done; err != nil {
			t.Fatalf("settings check error: %v", err)
		}

		asr, tts := pl.board.get()
		if asr == nil || !asr.OK || tts != nil {
			t.Fatalf("board modified by deadline-expired settings check: asr=%+v tts=%+v", asr, tts)
		}
		var reloaded board
		reloaded.load(dataDir, fp)
		asrDisk, ttsDisk := reloaded.get()
		if asrDisk == nil || !asrDisk.OK || ttsDisk != nil {
			t.Fatalf("status.json modified by deadline-expired settings check: asr=%+v tts=%+v", asrDisk, ttsDisk)
		}
	})
}

func TestSettingsCheckGenuineTimeoutRecordsFailure(t *testing.T) {
	origMost := checkMost
	checkMost = 60 * time.Millisecond
	t.Cleanup(func() { checkMost = origMost })

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	form := settingsForm{STTURL: srv.URL + "/v1"}
	pl := newPlugin(form, "", "en", nil)
	rawParams, err := json.Marshal(wire.SettingsCheckParams{
		Config: json.RawMessage(`{"stt_url":"` + srv.URL + `/v1"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := pl.settings(t.Context(), "check", rawParams)
	if err != nil {
		t.Fatalf("settings check error: %v", err)
	}
	checkRes, ok := res.(wire.SettingsCheckResult)
	if !ok || checkRes.Ok {
		t.Fatalf("hung upstream result=%+v, want Ok=false", res)
	}
	asr, tts := pl.board.get()
	if asr == nil || asr.OK || asr.Kind != failNetwork || tts == nil || tts.OK || tts.Kind != failNetwork {
		t.Fatalf("timeout did not record failNetwork: asr=%+v tts=%+v", asr, tts)
	}
}

func TestCheckSettingsCarryOverKeepsConcurrentStatusUpdate(t *testing.T) {
	entered := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	release := make(chan struct{})
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enterOnce.Do(func() { close(entered) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":""}`))
	}))
	defer srv.Close()
	defer unblock()

	dataDir := t.TempDir()
	form := settingsForm{STTURL: srv.URL + "/v1"}
	pl := newPlugin(form, "", "en", nil)
	fp := fingerprint("", form)
	pl.board.load(dataDir, fp)
	pl.board.put(fp, serviceTTS, &serviceState{OK: true, Latency: 10, Source: sourceUse})

	done := make(chan wire.SettingsCheckResult, 1)
	go func() {
		done <- pl.checkSettings(t.Context(), form, "", srv.Client())
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("ASR probe did not reach upstream server")
	}
	// A concurrent synthesis failure lands while the ASR probe is in flight.
	pl.recordIfCurrent(fp, serviceTTS, errors.New("synthesis failed"), 0, sourceUse)
	unblock()
	if res := <-done; !res.Ok {
		t.Fatalf("checkSettings failed: %+v", res)
	}

	asr, tts := pl.board.get()
	if asr == nil || !asr.OK {
		t.Fatalf("ASR state = %+v, want OK", asr)
	}
	if tts == nil || tts.OK || tts.Source != sourceUse {
		t.Fatalf("concurrent TTS failure was overwritten by stale carry-over: %+v", tts)
	}
	var reloaded board
	reloaded.load(dataDir, fp)
	_, ttsDisk := reloaded.get()
	if ttsDisk == nil || ttsDisk.OK || ttsDisk.Source != sourceUse {
		t.Fatalf("status.json lost concurrent TTS failure: %+v", ttsDisk)
	}
}

func TestStatusActionCooldownOnlyForMatchingGeneration(t *testing.T) {
	origInterval := testInterval
	testInterval = time.Hour
	t.Cleanup(func() { testInterval = origInterval })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/audio/transcriptions" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":""}`))
			return
		}
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write([]byte{1, 2, 3, 4})
	}))
	defer srv.Close()

	form := settingsForm{STTURL: srv.URL + "/v1"}
	pl := newPlugin(form, "", "en", nil)
	pl.client = srv.Client()
	pl.board.load(t.TempDir(), "other-generation")

	act, err := pl.statusAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", Action: "test"}})
	if err != nil || act == nil {
		t.Fatalf("statusAction = (%+v, %v), want view and nil error", act, err)
	}
	pl.board.mu.Lock()
	last := pl.board.last
	pl.board.mu.Unlock()
	if !last.IsZero() {
		t.Fatalf("cooldown was set on a mismatched generation: last=%v", last)
	}
}

func TestCheckSettingsDoesNotCarryStaleStatusOntoChangedTarget(t *testing.T) {
	t.Run("voice change while read_answers is off does not reuse old TTS status", func(t *testing.T) {
		var ttsCalls int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/audio/transcriptions" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"text":""}`))
				return
			}
			ttsCalls++
			if ttsCalls == 1 {
				w.Header().Set("Content-Type", "audio/pcm")
				_, _ = w.Write([]byte{1, 2, 3, 4})
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unknown voice"}}`))
		}))
		defer srv.Close()

		dataDir := t.TempDir()
		initial := settingsForm{STTURL: srv.URL + "/v1", TTSVoice: "alloy"}
		pl := newPlugin(initial, "", "en", nil)
		pl.board.load(dataDir, fingerprint("", initial))
		if res := pl.checkSettings(t.Context(), initial, "", srv.Client()); !res.Ok {
			t.Fatalf("initial check failed: %+v", res)
		}

		// Save with a new voice while read_answers is off: ASR carries over, old TTS must not.
		off := false
		next := settingsForm{STTURL: srv.URL + "/v1", TTSVoice: "invalid-voice", ReadAnswers: &off}
		if res := pl.checkSettings(t.Context(), next, "", srv.Client()); !res.Ok {
			t.Fatalf("save with read_answers=false failed: %+v", res)
		}

		// Reload as the restarted plugin: ASR stays OK, untested new voice TTS must be nil.
		reloaded := newPlugin(next, "", "en", nil)
		reloaded.board.load(dataDir, fingerprint("", next))
		asr, tts := reloaded.board.get()
		if asr == nil || !asr.OK {
			t.Fatalf("expected ASR OK to carry over, got %+v", asr)
		}
		if tts != nil {
			t.Fatalf("old voice TTS status leaked onto changed voice while read_answers=false: %+v", tts)
		}

		// Re-enabling read_answers must probe the new voice and catch the server error.
		on := true
		reEnabled := settingsForm{STTURL: srv.URL + "/v1", TTSVoice: "invalid-voice", ReadAnswers: &on}
		if res := reloaded.checkSettings(t.Context(), reEnabled, "", srv.Client()); res.Ok {
			t.Fatalf("re-enabling read_answers skipped probing the changed voice: %+v", res)
		}
		if ttsCalls != 2 {
			t.Fatalf("ttsCalls = %d, want 2", ttsCalls)
		}
	})

	t.Run("clearing stt_url does not carry old ASR status onto TTS-only config", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/audio/transcriptions" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"text":""}`))
				return
			}
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer srv.Close()

		dataDir := t.TempDir()
		initial := settingsForm{STTURL: srv.URL + "/v1", TTSURL: srv.URL + "/v1/audio/speech"}
		pl := newPlugin(initial, "", "en", nil)
		pl.board.load(dataDir, fingerprint("", initial))
		if res := pl.checkSettings(t.Context(), initial, "", srv.Client()); !res.Ok {
			t.Fatalf("initial check failed: %+v", res)
		}

		ttsOnly := settingsForm{TTSURL: srv.URL + "/v1/audio/speech"}
		if res := pl.checkSettings(t.Context(), ttsOnly, "", srv.Client()); !res.Ok {
			t.Fatalf("TTS-only check failed: %+v", res)
		}

		var reloaded board
		reloaded.load(dataDir, fingerprint("", ttsOnly))
		asr, tts := reloaded.get()
		if asr != nil {
			t.Fatalf("cleared stt_url carried stale ASR status onto TTS-only config: %+v", asr)
		}
		if tts == nil || !tts.OK {
			t.Fatalf("expected unchanged TTS status to carry over, got %+v", tts)
		}
	})
}
