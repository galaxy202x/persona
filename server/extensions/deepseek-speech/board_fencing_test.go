package deepseekspeech

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestSpeakFencesStatusBoardByGeneration(t *testing.T) {
	origTTS := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = origTTS })

	const (
		oldKey = "sk-deepseek-old-key-0123456789"
		newKey = "sk-deepseek-new-key-9876543210"
	)

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+oldKey {
			enterOnce.Do(func() { close(entered) })
			<-release
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
			return
		}
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write([]byte{1, 2, 3, 4})
	}))
	defer srv.Close()
	deepSeekTTSURL = srv.URL + "/v1/tools/tts"

	dataDir := t.TempDir()
	form := settingsForm{Voice: voiceStella}
	pl := newPlugin(form, oldKey, "en", nil)
	pl.replaceClient(srv.Client())
	pl.board.load(dataDir, fingerprint(oldKey, form))

	done := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", strings.NewReader(`{"text":"hello"}`))
		rec := httptest.NewRecorder()
		pl.Handler().ServeHTTP(rec, req)
		done <- rec.Code
	}()

	<-entered

	// Rotate to the new key while the old speak call is still in flight.
	pl.configure(form, newKey, "en", nil)
	pl.board.load(dataDir, fingerprint(newKey, form))
	if res := pl.checkSettings(t.Context(), form, newKey, srv.Client()); !res.Ok {
		t.Fatalf("new key checkSettings failed: %+v", res)
	}

	close(release)
	if code := <-done; code != http.StatusBadGateway && code != http.StatusUnauthorized && code != http.StatusServiceUnavailable && code != http.StatusForbidden {
		t.Fatalf("unexpected old speak status code: %d", code)
	}

	_, tts := pl.board.get()
	if tts == nil || !tts.OK {
		t.Fatalf("stale speak failure clobbered new generation board in memory: %+v", tts)
	}
	var reloaded board
	reloaded.load(dataDir, fingerprint(newKey, form))
	_, diskTTS := reloaded.get()
	if diskTTS == nil || !diskTTS.OK {
		t.Fatalf("stale speak failure clobbered new generation status.json: %+v", diskTTS)
	}
}

func TestTranscriptionFencesStatusBoardByGeneration(t *testing.T) {
	origASR := deepSeekASRURL
	origRetries := retryDelays
	t.Cleanup(func() {
		deepSeekASRURL = origASR
		retryDelays = origRetries
	})
	retryDelays = []time.Duration{0}

	const (
		oldKey = "sk-deepseek-old-asr-0123456789"
		newKey = "sk-deepseek-new-asr-9876543210"
	)

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+oldKey {
			enterOnce.Do(func() { close(entered) })
			<-release
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"request_id":  "req-new",
			"text":        "ok",
			"duration_ms": 500,
		})
	}))
	defer srv.Close()
	deepSeekASRURL = srv.URL + "/v1/tools/asr"

	dataDir := t.TempDir()
	form := settingsForm{Advanced: advancedSettings{VADSilenceMS: 400, LiveWindowS: 10}}
	pl := newPlugin(form, oldKey, "en", nil)
	pl.replaceClient(srv.Client())
	pl.board.load(dataDir, fingerprint(oldKey, form))

	conn, closeWS := dialTestWS(t, pl)
	defer closeWS()

	sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
	if ready := readFrame(t, conn); ready.Type != wire.TFReady {
		t.Fatalf("first frame = %+v, want ready", ready)
	}
	sendAudio(t, conn, makeTonePCM(500*time.Millisecond, 2500))
	sendAudio(t, conn, makeSilencePCM(500*time.Millisecond))

	<-entered

	// Rotate to the new key and record a healthy ASR state while the old ASR request is blocked.
	newPrint := fingerprint(newKey, form)
	pl.configure(form, newKey, "en", nil)
	pl.board.load(dataDir, newPrint)
	pl.board.put(newPrint, serviceASR, &serviceState{OK: true, Source: sourceUse})

	close(release)

	errFrame := readFrame(t, conn)
	if errFrame.Type != wire.TFError || !errFrame.Fatal {
		t.Fatalf("expected fatal error frame for rejected old key, got %+v", errFrame)
	}

	asr, _ := pl.board.get()
	if asr == nil || !asr.OK {
		t.Fatalf("stale transcription failure clobbered new generation board in memory: %+v", asr)
	}
	var reloaded board
	reloaded.load(dataDir, newPrint)
	diskASR, _ := reloaded.get()
	if diskASR == nil || !diskASR.OK {
		t.Fatalf("stale transcription failure clobbered new generation status.json: %+v", diskASR)
	}
}

func TestStatusActionFencesGenerationAndHandlesCancellation(t *testing.T) {
	origTTS := deepSeekTTSURL
	origInterval := testInterval
	t.Cleanup(func() {
		deepSeekTTSURL = origTTS
		testInterval = origInterval
	})
	testInterval = time.Hour

	t.Run("stale statusAction probe does not overwrite rotated generation", func(t *testing.T) {
		const (
			oldKey = "sk-deepseek-old-ui-0123456789"
			newKey = "sk-deepseek-new-ui-9876543210"
		)
		entered := make(chan struct{})
		release := make(chan struct{})
		var enterOnce sync.Once

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer "+oldKey {
				enterOnce.Do(func() { close(entered) })
				<-release
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
				return
			}
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		dataDir := t.TempDir()
		form := settingsForm{Voice: voiceStella}
		pl := newPlugin(form, oldKey, "en", nil)
		pl.replaceClient(srv.Client())
		pl.board.load(dataDir, fingerprint(oldKey, form))

		done := make(chan error, 1)
		go func() {
			_, err := pl.statusAction(t.Context(), &ext.UIRequest{Locale: "en", Action: "test"})
			done <- err
		}()

		<-entered

		newPrint := fingerprint(newKey, form)
		pl.configure(form, newKey, "en", nil)
		pl.board.load(dataDir, newPrint)
		pl.board.put(newPrint, serviceTTS, &serviceState{OK: true, Source: sourceTest})

		close(release)
		if err := <-done; err != nil {
			t.Fatalf("statusAction returned unexpected error: %v", err)
		}

		_, tts := pl.board.get()
		if tts == nil || !tts.OK {
			t.Fatalf("stale statusAction clobbered rotated generation board: %+v", tts)
		}
		var reloaded board
		reloaded.load(dataDir, newPrint)
		_, diskTTS := reloaded.get()
		if diskTTS == nil || !diskTTS.OK {
			t.Fatalf("stale statusAction clobbered rotated status.json: %+v", diskTTS)
		}
	})

	t.Run("canceled statusAction and checkSettings do not poison board or consume cooldown", func(t *testing.T) {
		const key = "sk-deepseek-cancel-key-012345"
		entered := make(chan struct{})
		stopSrv := make(chan struct{})
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				close(entered)
				select {
				case <-r.Context().Done():
				case <-stopSrv:
				}
				return
			}
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer func() {
			close(stopSrv)
			srv.Close()
		}()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		dataDir := t.TempDir()
		form := settingsForm{Voice: voiceStella}
		pl := newPlugin(form, key, "en", nil)
		pl.replaceClient(srv.Client())
		pl.board.load(dataDir, fingerprint(key, form))
		pl.board.put(fingerprint(key, form), serviceTTS, &serviceState{OK: true, Source: sourceTest})

		ctx, cancel := context.WithCancel(t.Context())
		errCh := make(chan error, 1)
		go func() {
			_, err := pl.statusAction(ctx, &ext.UIRequest{Locale: "en", Action: "test"})
			errCh <- err
		}()
		<-entered
		cancel()
		if err := <-errCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled statusAction error = %v, want context.Canceled", err)
		}

		_, tts := pl.board.get()
		if tts == nil || !tts.OK {
			t.Fatalf("canceled statusAction overwrote healthy board state: %+v", tts)
		}

		// Cooldown must have been rolled back so an immediate retry runs a real probe.
		act, err := pl.statusAction(t.Context(), &ext.UIRequest{Locale: "en", Action: "test"})
		if err != nil {
			t.Fatalf("follow-up statusAction failed: %v", err)
		}
		if pl.tests.Load() != 1 || act.Toast != message("en", "toast_ok") {
			t.Fatalf("canceled statusAction consumed test cooldown: tests=%d toast=%q", pl.tests.Load(), act.Toast)
		}

		// Canceled checkSettings against the active generation must not record a failure either.
		entered2 := make(chan struct{})
		stopSrv2 := make(chan struct{})
		srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered2)
			select {
			case <-r.Context().Done():
			case <-stopSrv2:
			}
		}))
		defer func() {
			close(stopSrv2)
			srv2.Close()
		}()
		deepSeekTTSURL = srv2.URL + "/v1/tools/tts"

		pl2 := newPlugin(form, key, "en", nil)
		pl2.board.load(t.TempDir(), fingerprint(key, form))
		ctx2, cancel2 := context.WithCancel(t.Context())
		done2 := make(chan wire.SettingsCheckResult, 1)
		go func() {
			done2 <- pl2.checkSettings(ctx2, form, key, srv2.Client())
		}()
		<-entered2
		cancel2()
		<-done2
		if _, tts2 := pl2.board.get(); tts2 != nil {
			t.Fatalf("canceled checkSettings recorded stale failure: %+v", tts2)
		}
	})
}

func TestBoardSaveRefusesExistingSymlinkAtTarget(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.json")
	if err := os.WriteFile(victim, []byte("KEEP"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, statusFile)
	if err := os.Symlink(victim, target); err != nil {
		t.Fatal(err)
	}

	b := &board{path: target, print: "fp"}
	b.save("fp", map[string]*serviceState{serviceTTS: {OK: true, Source: sourceTest}})

	fi, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("board.save replaced existing symlink at %s", target)
	}
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "KEEP" {
		t.Fatalf("victim modified: %q", got)
	}
}

func TestRapidBoardGenerationFencingInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		var b board
		generations := []string{"gen-a", "gen-b", "gen-c"}
		active := rapid.SampledFrom(generations).Draw(rt, "init_gen")
		b.load(dir, active)

		type modelState struct {
			asrOK *bool
			ttsOK *bool
		}
		diskPrint := ""
		var diskState modelState
		memModel := modelState{}
		hasDir := true

		steps := rapid.IntRange(5, 25).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			switch op {
			case 0: // recordIfCurrent from any generation (current or stale)
				gen := rapid.SampledFrom(generations).Draw(rt, "gen")
				svc := rapid.SampledFrom([]string{serviceASR, serviceTTS}).Draw(rt, "svc")
				ok := rapid.Bool().Draw(rt, "ok")
				var err error
				if !ok {
					err = &failure{service: svc, kind: failForbidden}
				}
				b.recordIfCurrent(gen, svc, err, 10*time.Millisecond, sourceUse)
				if gen == active {
					v := ok
					if svc == serviceASR {
						memModel.asrOK = &v
					} else {
						memModel.ttsOK = &v
					}
					if hasDir {
						diskPrint = active
						diskState = memModel
					}
				}
			case 1: // rotate generation via load
				next := rapid.SampledFrom(generations).Draw(rt, "next_gen")
				active = next
				hasDir = true
				b.load(dir, active)
				if diskPrint == active {
					memModel = diskState
				} else {
					memModel = modelState{}
				}
				asr, tts := b.get()
				assertServiceOK(rt, "load asr", asr, memModel.asrOK)
				assertServiceOK(rt, "load tts", tts, memModel.ttsOK)
			case 2: // failed init clears board
				active = ""
				hasDir = false
				b.load("", "")
				memModel = modelState{}
			case 3: // verify current in-memory state matches oracle
				asr, tts := b.get()
				assertServiceOK(rt, "get asr", asr, memModel.asrOK)
				assertServiceOK(rt, "get tts", tts, memModel.ttsOK)
			}
		}

		// Final consistency check between memory and on-disk reload.
		asr, tts := b.get()
		assertServiceOK(rt, "final asr", asr, memModel.asrOK)
		assertServiceOK(rt, "final tts", tts, memModel.ttsOK)
		if diskPrint != "" {
			var reloaded board
			reloaded.load(dir, diskPrint)
			rASR, rTTS := reloaded.get()
			assertServiceOK(rt, "disk asr", rASR, diskState.asrOK)
			assertServiceOK(rt, "disk tts", rTTS, diskState.ttsOK)
		}
	})
}

func assertServiceOK(rt *rapid.T, label string, got *serviceState, want *bool) {
	if want == nil {
		if got != nil {
			rt.Fatalf("%s: got %+v, want nil", label, got)
		}
		return
	}
	if got == nil || got.OK != *want {
		rt.Fatalf("%s: got %+v, want ok=%v", label, got, *want)
	}
}
