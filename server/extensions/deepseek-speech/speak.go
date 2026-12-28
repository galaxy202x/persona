package deepseekspeech

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	speakMostRunes = 4096
	SpeechProtocol = 1
)

var speakMost = 150 * time.Second

// ttsAudioByteLimit bounds the PCM bytes forwarded for one request. The
// upstream stream is copied chunk by chunk and never buffered, but a runaway
// response is cut at the same audio budget speakMost allows at 24 kHz PCM16.
var ttsAudioByteLimit int64 = int64(speakMost/time.Second) * ttsSampleRate * 2

var errAudioLimit = errors.New("audio response exceeded the byte limit")

type speakRequest struct {
	Text  string `json:"text"`
	Voice string `json:"voice,omitempty"`
	Lang  string `json:"lang,omitempty"`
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
	info := wire.SpeechInfo{Protocol: SpeechProtocol, Rate: ttsSampleRate}
	if strings.TrimSpace(pl.snapshot().key) == "" {
		info.Setup = setupKey
	}
	writeJSON(w, http.StatusOK, info)
}

func speakError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": msg, "code": code})
}

func validVoice(v string) bool { return v == voiceStella || v == voiceTide }

func (pl *Plugin) serveSpeak(w http.ResponseWriter, r *http.Request) {
	if !pl.speechCaller(w, r) {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSpeakBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			speakError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "the request body exceeds 64 KB")
			return
		}
		speakError(w, http.StatusBadRequest, "bad_request", "the body is JSON: {text, voice?, lang?}")
		return
	}
	req, err := decodeSpeakRequest(body)
	if err != nil {
		speakError(w, http.StatusBadRequest, "bad_request", "the body is JSON: {text, voice?, lang?}")
		return
	}

	text := strings.TrimSpace(req.Text)
	n := utf8.RuneCountInString(text)
	snap := pl.snapshot()
	print := fingerprint(snap.key, snap.form)
	switch {
	case n == 0:
		speakError(w, http.StatusBadRequest, "bad_request", "no text to read")
		return
	case n > speakMostRunes:
		speakError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("the text is longer than %d characters", speakMostRunes))
		return
	case billingChars(text) > maxTTSBillingChars:
		speakError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("the text exceeds %d billing characters", maxTTSBillingChars))
		return
	case strings.TrimSpace(snap.key) == "" || !validSecret(snap.key):
		speakError(w, http.StatusServiceUnavailable, "no_upstream", "no DeepSeek API key is configured")
		return
	}

	voice := snap.form.voice()
	if v := strings.ToLower(strings.TrimSpace(req.Voice)); validVoice(v) {
		voice = v
	}

	id := pl.speaks.Add(1)
	began := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), speakMost)
	defer cancel()

	var sentBytes int64
	first := time.Duration(0)
	err = synthesize(ctx, snap.client, deepSeekTTSURL, snap.key, voice, text, func(rate int, pcm []byte) error {
		if sentBytes+int64(len(pcm)) > ttsAudioByteLimit {
			return errAudioLimit
		}
		if sentBytes == 0 {
			first = time.Since(began)
			h := w.Header()
			h.Set("Content-Type", "audio/pcm")
			h.Set(speechHeaderAudioRate, strconv.Itoa(rate))
			h.Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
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
		speakError(w, status, code, "DeepSeek did not read it: "+kindOf(err))
	case sentBytes == 0:
		outcome = "done (quiet)"
		speakError(w, http.StatusGatewayTimeout, "no_audio", "DeepSeek sent no audio")
	default:
		pl.board.recordIfCurrent(print, serviceTTS, nil, first, sourceUse)
	}
	pl.logf("speak %d: voice %s, %d characters: %s; %d bytes at %d Hz in %v (first audio %v)%s",
		id, voice, n, outcome, sentBytes, ttsSampleRate, since(began), first.Round(time.Millisecond), pl.noteForLog(err))
}

var errHungUp = errors.New("the app hung up")

func (pl *Plugin) noteForLog(err error) string {
	if err == nil || errors.Is(err, errHungUp) {
		return ""
	}
	return ": " + pl.redactError(err)
}
