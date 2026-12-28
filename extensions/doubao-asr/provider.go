package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/sdk/go/wire"
)

const maxProviderJobs = 2
const providerID = "doubaoasr"
const pcmSecond = sampleRate * 2

// defaultAppKey is the fixed client identifier baked into the official
// Doubao IME Android APK (com.bytedance.android.input.common.asr.api.IAsr),
// aid=401734. It is not a per-account or per-device secret: every install of
// the Android client sends the same value. It only identifies the calling
// client; device registration and server-side risk control still apply.
// Users may override it with the app_key extension secret if the upstream
// client rotates the value.
const defaultAppKey = "OrnqKvSSrs"

// resolveAppKey prefers an explicitly configured secret and falls back to the
// built-in client key so a fresh install works without manual setup.
func resolveAppKey(secret string) string {
	if secret = strings.TrimSpace(secret); secret != "" {
		return secret
	}
	return defaultAppKey
}

func (a *app) client() *Client {
	if a.clientFactory != nil {
		return a.clientFactory()
	}
	appKey, dataDir, vocabLines := a.configSnapshot()
	c := NewClient(resolveAppKey(appKey), dataDir)
	c.staticVocab = vocabLines
	return c
}

func (a *app) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /transcription/"+providerID+"/info", func(w http.ResponseWriter, r *http.Request) {
		info := wire.TranscriptionInfo{Protocol: wire.TranscriptionProtocol, Features: []string{wire.TranscriptionReplay, wire.TranscriptionLive, wire.TranscriptionInterim}}
		appKey, _, _ := a.configSnapshot()
		if resolveAppKey(appKey) == "" {
			info.Setup = "key"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(info)
	})
	mux.HandleFunc("GET /transcription/"+providerID+"/ws", a.serveJob)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.active.Load() {
			http.NotFound(w, r)
			return
		}
		// The manager omits the role. Reject ambiguous or forwarded lesser roles.
		var roles []string
		for k, v := range r.Header {
			if strings.EqualFold(k, wire.HeaderRole) {
				roles = append(roles, v...)
			}
		}
		if len(roles) > 0 && (len(roles) != 1 || strings.TrimSpace(roles[0]) != "full") {
			http.Error(w, "forbidden", 403)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

type frame = wire.TranscriptionFrame
type message struct {
	kind websocket.MessageType
	data []byte
}
type transcript struct {
	text string
	err  error
}
type job struct {
	ctx              context.Context
	cancel           context.CancelFunc
	ws               *websocket.Conn
	client           *Client
	mode             string
	speed, from, ack float64
	size             int
	began            time.Time
	glossary         []string // start-frame spellings, scoped to this job only
	chunks           chan []byte
	result           chan transcript
	lastErr          error
}

func (a *app) serveJob(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	j := &job{ctx: ctx, cancel: cancel, ws: ws, client: a.client()}
	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	default:
		j.fail(wire.TEUpstreamBusy)
		return
	}
	in := make(chan message, 4)
	go func() {
		defer cancel()
		for {
			k, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			select {
			case in <- message{k, b}:
			case <-ctx.Done():
				return
			}
		}
	}()
	j.run(in)
}

// normalizeGlossary trims and drops empty start-frame entries. The list stays
// job-private; entries are parsed later by the same vocabulary parser as
// static lines, so plain standard words and "recognized=>canonical" rules both
// work.
func normalizeGlossary(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, line := range in {
		line = strings.TrimSpace(line)
		if line == "" || seen[line] {
			continue
		}
		seen[line] = true
		out = append(out, line)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (j *job) send(f frame) bool {
	ctx, cancel := context.WithTimeout(j.ctx, 5*time.Second)
	defer cancel()
	data, err := json.Marshal(f)
	if err != nil || j.ws.Write(ctx, websocket.MessageText, data) != nil {
		j.cancel()
		return false
	}
	return true
}

func (j *job) fail(code string) bool {
	j.send(frame{Type: wire.TFError, Code: code, Fatal: true, Message: "Transcription job failed"})
	return false
}

func (j *job) failWith(code, message string) bool {
	j.send(frame{Type: wire.TFError, Code: code, Fatal: true, Message: message})
	return false
}

// isDeviceNotReadyErr recognizes both the raw 40200001 upstream error and the
// wrapped deviceNotReadyError produced after retries are exhausted.
func isDeviceNotReadyErr(err error) bool {
	var notReady *deviceNotReadyError
	return errors.As(err, &notReady) || isDeviceNotReady(err)
}

func (j *job) run(in <-chan message) {
	idle := time.NewTimer(30 * time.Second)
	defer idle.Stop()
	for {
		select {
		case <-j.ctx.Done():
			return
		case <-idle.C:
			if j.mode == wire.TranscriptionLive && j.size > 0 {
				if !j.finish() {
					return
				}
				continue
			}
			j.fail(wire.TEBadFrame)
			return
		case out := <-j.result:
			j.lastErr = out.err
			if isDeviceNotReadyErr(out.err) {
				j.failWith(wire.TEUpstreamUnavailable, "豆包设备注册后尚未生效（40200001），已重试仍失败，请稍后再试")
			} else {
				j.fail(wire.TEUpstreamFailed)
			}
			return
		case msg := <-in:
			if !j.handle(msg) {
				return
			}
			if j.mode == wire.TranscriptionLive && j.size > 0 {
				idle.Reset(3 * time.Second)
			} else if j.mode == wire.TranscriptionLive {
				idle.Stop()
			} else {
				idle.Reset(time.Minute)
			}
		}
	}
}

func (j *job) handle(msg message) bool {
	if msg.kind == websocket.MessageBinary {
		if j.mode == "" || len(msg.data) == 0 || len(msg.data)%2 != 0 {
			return j.fail(wire.TEBadFrame)
		}
		return j.audio(msg.data)
	}
	var f frame
	if json.Unmarshal(msg.data, &f) != nil || (j.mode == "" && f.Type != wire.TFStart) {
		return j.fail(wire.TEBadFrame)
	}
	switch f.Type {
	case wire.TFStart:
		if j.mode != "" || (f.Mode != wire.TranscriptionReplay && f.Mode != wire.TranscriptionLive) || f.Speed < 0 || (f.At != nil && *f.At < 0) {
			return j.fail(wire.TEBadFrame)
		}
		if j.client.AppKey == "" {
			return j.fail(wire.TENoUpstream)
		}
		j.mode = f.Mode
		// Job-scoped spellings from the hub. Kept on the job (not the shared
		// client) so seek/flush/retries rebuild sessions with the same list
		// while concurrent jobs stay isolated.
		j.glossary = normalizeGlossary(f.Glossary)
		if f.At != nil {
			j.from = *f.At
		}
		j.ack = j.from
		features := []string{j.mode}
		if j.mode == wire.TranscriptionLive {
			features = append(features, wire.TranscriptionInterim)
		} else {
			j.speed = f.Speed
			if j.speed == 0 {
				j.speed = 4
			}
			j.speed = max(1, min(j.speed, 4))
		}
		return j.send(frame{Type: wire.TFReady, Features: features})
	case wire.TFReference:
		if j.mode != wire.TranscriptionReplay {
			return j.fail(wire.TEBadFrame)
		}
	case wire.TFSeek:
		if f.At == nil || *f.At < 0 || *f.At < j.position()-0.0001 {
			return j.fail(wire.TEBadFrame)
		}
		if !j.finish() {
			return false
		}
		j.from = *f.At
		j.ack = j.from
		if !j.send(frame{Type: wire.TFAck, At: wire.F(j.from)}) {
			return false
		}
	case wire.TFFlush:
		if !j.finish() || !j.send(frame{Type: wire.TFFlushed, At: wire.F(j.from)}) {
			return false
		}
	case wire.TFEnd:
		if j.finish() {
			j.send(frame{Type: wire.TFDone})
		}
		return false
	default:
		return j.fail(wire.TEBadFrame)
	}

	return true
}

func (j *job) position() float64 { return j.from + float64(j.size)/pcmSecond }

func (j *job) open() {
	j.began = time.Now()
	chunks := make(chan []byte)
	result := make(chan transcript, 1)
	j.chunks, j.result = chunks, result
	var interim func(string)
	if j.mode == wire.TranscriptionLive {
		from := j.from
		interim = func(s string) { j.send(frame{Type: wire.TFInterim, Start: &from, Text: &s}) }
	}
	go func() {
		ctx, cancel := context.WithTimeout(j.ctx, 90*time.Second)
		defer cancel()
		text, err := j.client.streamPCM(ctx, chunks, interim, j.glossary)
		result <- transcript{text, err}
	}()
}

func (j *job) audio(b []byte) bool {
	// Keep retry memory bounded and commit live captions regularly.
	limit := 30 * pcmSecond
	if j.mode == wire.TranscriptionLive {
		limit = 12 * pcmSecond
	}
	// Reuse one pacing timer across the loop instead of creating a timer per chunk.
	var pace *time.Timer
	if j.speed > 0 {
		pace = time.NewTimer(time.Hour)
		defer pace.Stop()
	}
	for len(b) > 0 {
		if j.size == 0 {
			j.open()
		}
		n := min(len(b), limit-j.size, pcmSecond/2)
		if j.speed > 0 {
			due := j.began.Add(time.Duration(float64(time.Second) * float64(j.size) / pcmSecond / j.speed))
			wait := time.Until(due)
			if wait < 0 {
				wait = 0
			}
			if !pace.Stop() {
				select {
				case <-pace.C:
				default:
				}
			}
			pace.Reset(wait)
			select {
			case <-pace.C:
			case <-j.ctx.Done():
				return false
			}
		}
		select {
		case j.chunks <- b[:n]:
		case out := <-j.result:
			j.lastErr = out.err
			if isDeviceNotReadyErr(out.err) {
				return j.failWith(wire.TEUpstreamUnavailable, "豆包设备注册后尚未生效（40200001），已重试仍失败，请稍后再试")
			}
			return j.fail(wire.TEUpstreamFailed)
		case <-j.ctx.Done():
			return false
		}
		j.size += n
		b = b[n:]
		if j.position()-j.ack >= 5 {
			j.ack = j.position()
			if !j.send(frame{Type: wire.TFAck, At: wire.F(j.ack)}) {
				return false
			}
		}
		if j.size == limit && !j.finish() {
			return false
		}
	}
	return true
}

func (j *job) finish() bool {
	if j.size == 0 {
		return true
	}
	close(j.chunks)
	select {
	case <-j.ctx.Done():
		return false
	case <-time.After(14 * time.Second):
		return j.fail(wire.TEUpstreamUnavailable)
	case out := <-j.result:
		if out.err != nil {
			j.lastErr = out.err
			if isDeviceNotReadyErr(out.err) {
				return j.failWith(wire.TEUpstreamUnavailable, "豆包设备注册后尚未生效（40200001），已重试仍失败，请稍后再试")
			}
			return j.fail(wire.TEUpstreamFailed)
		}
		end := j.position()
		if out.text != "" && !j.send(frame{Type: wire.TFSentence, Start: &j.from, End: &end, Text: &out.text}) {
			return false
		}
		if j.mode == wire.TranscriptionReplay && !j.send(frame{Type: wire.TFWindow, From: &j.from, To: &end, Kept: out.text == ""}) {
			return false
		}
		j.from, j.size, j.result = end, 0, nil
		return true
	}
}
