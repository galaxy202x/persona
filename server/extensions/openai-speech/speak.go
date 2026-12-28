package openaispeech

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	speakMostRunes  = 4096
	headerAudioRate = "X-Persona-Audio-Rate"
	setupURL        = "url"
	setupOff        = "off"
	SpeechProtocol  = 1
)

var (
	speakMost    = 150 * time.Second
	voicePattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

	// speakAudioCapSeconds bounds the streamed PCM length independently of the
	// wall-clock deadline; it defaults to speakMost and is scaled by sample rate
	// so a fast local server cannot stream an unbounded amount of audio. Tests
	// may lower it without shortening the request timeout.
	speakAudioCapSeconds = speakMost.Seconds()
)

var errAudioLimit = errors.New("speech server exceeded the maximum audio length")

type speakRequest struct {
	Text  string   `json:"text"`
	Voice string   `json:"voice,omitempty"`
	Lang  string   `json:"lang,omitempty"`
	Speed *float64 `json:"speed,omitempty"`
}

func (pl *Plugin) speechCaller(w http.ResponseWriter, r *http.Request) bool {
	if cid := r.PathValue("cid"); cid != SpeechContribution || !pl.on("speech", cid) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such speech contribution", "code": "not_found"})
		return false
	}
	return fullCaller(w, r)
}

func (pl *Plugin) serveSpeechInfo(w http.ResponseWriter, r *http.Request) {
	if !pl.speechCaller(w, r) {
		return
	}
	cfg := pl.snapshot()
	endpoint, _, err := cfg.form.ttsEndpoint()
	info := wire.SpeechInfo{Protocol: SpeechProtocol, Rate: cfg.form.ttsSampleRate()}
	switch {
	case err != nil || endpoint == "":
		info.Setup = setupURL
	case !cfg.form.readAnswers():
		info.Setup = setupOff
	}
	writeJSON(w, http.StatusOK, info)
}

func speakError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": msg, "code": code})
}

var speakAllowedKeys = map[string]struct{}{
	"text": {}, "voice": {}, "lang": {}, "speed": {},
}

// decodeSpeakRequest requires a non-empty object with exactly the known keys
// and their exact spelling; unknown and case-variant keys are rejected.
func decodeSpeakRequest(body []byte, out *speakRequest) error {
	data := bytes.TrimSpace(body)
	if len(data) == 0 {
		return errInvalidJSON
	}
	if err := checkStrictJSONObject(data, maxSpeakBodyBytes); err != nil {
		return err
	}
	if err := validateExactKeys(data, speakAllowedKeys); err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errInvalidConfig
	}
	return nil
}

func (pl *Plugin) serveSpeak(w http.ResponseWriter, r *http.Request) {
	if !pl.speechCaller(w, r) {
		return
	}
	var req speakRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSpeakBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			speakError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "the request body exceeds 64 KB")
			return
		}
		speakError(w, http.StatusBadRequest, "bad_request", "the body is JSON: {text, voice?, lang?, speed?}")
		return
	}
	if err := decodeSpeakRequest(body, &req); err != nil {
		speakError(w, http.StatusBadRequest, "bad_request", "the body is JSON: {text, voice?, lang?, speed?}")
		return
	}
	if req.Lang != "" && !validBoundedText(strings.TrimSpace(req.Lang), maxLanguageRunes, false) {
		speakError(w, http.StatusBadRequest, "bad_request", "invalid language")
		return
	}

	text := strings.TrimSpace(req.Text)
	n := utf8.RuneCountInString(text)
	cfg := pl.snapshot()
	print := fingerprint(cfg.key, cfg.form)
	endpoint, _, urlErr := cfg.form.ttsEndpoint()
	switch {
	case n == 0:
		speakError(w, http.StatusBadRequest, "bad_request", "no text to read")
		return
	case n > speakMostRunes:
		speakError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("the text is longer than %d characters", speakMostRunes))
		return
	case hasUnsafeText(text):
		speakError(w, http.StatusBadRequest, "bad_request", "the text contains invalid control characters")
		return
	case req.Speed != nil && (*req.Speed < 0.25 || *req.Speed > 4.0):
		speakError(w, http.StatusBadRequest, "bad_request", "speed must be between 0.25 and 4.0")
		return
	case urlErr != nil || endpoint == "":
		speakError(w, http.StatusServiceUnavailable, "no_upstream", "no speech server URL is configured")
		return
	case !cfg.form.readAnswers():
		speakError(w, http.StatusServiceUnavailable, "off", "reading answers aloud is turned off in the settings")
		return
	}

	voice := cfg.form.ttsVoice()
	if v := strings.TrimSpace(req.Voice); v != "" && voicePattern.MatchString(v) {
		voice = v
	}

	id := pl.speaks.Add(1)
	began := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), speakMost)
	defer cancel()

	sentBytes, first := int64(0), time.Duration(0)
	actualRate := cfg.form.ttsSampleRate()
	err = synthesize(ctx, cfg.client, endpoint, cfg.key, cfg.form.ttsModel(), voice, text, req.Speed, cfg.form.ttsSampleRate(), func(rate int, pcm []byte) error {
		if sentBytes == 0 {
			first = time.Since(began)
			actualRate = rate
			h := w.Header()
			h.Set("Content-Type", "audio/pcm")
			h.Set(headerAudioRate, strconv.Itoa(rate))
			h.Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
		}
		limit := int64(speakAudioCapSeconds * float64(rate) * 2)
		if sentBytes+int64(len(pcm)) > limit {
			return errAudioLimit
		}
		if _, err := w.Write(pcm); err != nil {
			return errHungUp
		}
		_ = http.NewResponseController(w).Flush()
		sentBytes += int64(len(pcm))
		return nil
	})

	outcome := "done"
	switch {
	case errors.Is(err, errHungUp), err != nil && r.Context().Err() != nil:
		outcome = "the app hung up"
	case err != nil && sentBytes > 0:
		outcome = "cut off: " + kindOf(err)
		pl.board.recordIfCurrent(print, serviceTTS, err, 0, sourceUse)
	case err != nil:
		status, code := speakStatus(err)
		outcome = fmt.Sprintf("failed, %d %s", status, code)
		pl.board.recordIfCurrent(print, serviceTTS, err, 0, sourceUse)
		speakError(w, status, code, "speech server did not read it: "+kindOf(err))
	case sentBytes == 0:
		outcome = "done (quiet)"
		speakError(w, http.StatusGatewayTimeout, "no_audio", "speech server sent no audio")
	default:
		pl.board.recordIfCurrent(print, serviceTTS, nil, first, sourceUse)
	}
	pl.logf("speak %d: voice %s, %d characters: %s; %d bytes at %d Hz in %v (first audio %v)%s",
		id, voice, n, outcome, sentBytes, actualRate, since(began), first.Round(time.Millisecond), errNote(err))
}

var errHungUp = errors.New("the app hung up")

func errNote(err error) string {
	if err == nil || errors.Is(err, errHungUp) {
		return ""
	}
	return ": " + err.Error()
}
