package deepseekspeech

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The connection test (docs/extensions/deepseek-speech.md "Connection test"):
// one tiny synthesis ("好", two billing characters), the cheaper of a small
// synthesis and half a second of silence sent to transcription. The last
// outcome of each service, by a test or by real use, stays on the extension's
// page and in its data directory for the settings it was for.

const (
	serviceASR = "asr"
	serviceTTS = "tts"
	sourceTest = "test"
	sourceUse  = "use"

	StatusPage = "status"
	statusFile = "status.json"
	probeText  = "好" // i18n-ignore: tiny probe sent to the TTS service, not shown
)

var (
	checkMost    = 9 * time.Second
	testInterval = 10 * time.Second
)

type serviceState struct {
	At      time.Time `json:"at"`
	OK      bool      `json:"ok"`
	Kind    string    `json:"kind,omitempty"`
	Latency int64     `json:"latency_ms,omitempty"`
	Source  string    `json:"source"`
}

type board struct {
	mu    sync.Mutex
	path  string
	print string
	asr   *serviceState
	tts   *serviceState
	last  time.Time
}

func fingerprint(key string, f settingsForm) string {
	h := sha256.Sum256([]byte(strings.Join([]string{strings.TrimSpace(key), f.voice()}, "\x00")))
	return hex.EncodeToString(h[:8])
}

const maxStatusFileBytes = 64 << 10

// readStatusFile reads the private status file without following a planted
// symlink or trusting its size. It stats the path, re-opens it and verifies
// the opened inode matches (defeating a symlink/TOCTOU swap), then reads at
// most maxStatusFileBytes+1 bytes. A missing file is reported as empty.
func readStatusFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > maxStatusFileBytes {
		return nil, fmt.Errorf("status file %q is not a regular file within %d bytes", path, maxStatusFileBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) {
		return nil, fmt.Errorf("status file %q changed between stat and open", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxStatusFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxStatusFileBytes {
		return nil, fmt.Errorf("status file %q exceeds %d bytes", path, maxStatusFileBytes)
	}
	return raw, nil
}

func (b *board) load(dir, print string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	// Start from an empty generation so a failed init, a cleared key or a
	// changed fingerprint never leaves the previous service states on screen.
	b.asr = nil
	b.tts = nil
	b.last = time.Time{}
	b.print = print
	if dir == "" {
		b.path = ""
		return
	}
	b.path = filepath.Join(dir, statusFile)
	raw, err := readStatusFile(b.path)
	if err != nil || len(raw) == 0 {
		return
	}
	var kept struct {
		Print string        `json:"print"`
		ASR   *serviceState `json:"asr"`
		TTS   *serviceState `json:"tts"`
	}
	if json.Unmarshal(raw, &kept) == nil && kept.Print == print {
		b.asr, b.tts = kept.ASR, kept.TTS
	}
}

func (b *board) set(service string, err error, latency time.Duration, source string) {
	b.record(b.currentPrint(), service, err, latency, source)
}

func (b *board) currentPrint() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.print
}

func (b *board) record(print, service string, err error, latency time.Duration, source string) {
	st := &serviceState{At: time.Now().UTC(), OK: err == nil, Latency: latency.Milliseconds(), Source: source}
	if err != nil {
		st.Kind = kindOf(err)
	}
	b.put(print, service, st)
}

// recordIfCurrent stores an outcome only while print is still the active
// configuration generation, preventing late results from an earlier generation
// from overwriting memory or status.json.
func (b *board) recordIfCurrent(print, service string, err error, latency time.Duration, source string) {
	st := &serviceState{At: time.Now().UTC(), OK: err == nil, Latency: latency.Milliseconds(), Source: source}
	if err != nil {
		st.Kind = kindOf(err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.print != print {
		return
	}
	if service == serviceASR {
		b.asr = st
	} else {
		b.tts = st
	}
	b.save(print, map[string]*serviceState{serviceASR: b.asr, serviceTTS: b.tts})
}

func (b *board) put(print, service string, st *serviceState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if print != b.print {
		b.save(print, map[string]*serviceState{service: st})
		return
	}
	if service == serviceASR {
		b.asr = st
	} else {
		b.tts = st
	}
	b.save(print, map[string]*serviceState{serviceASR: b.asr, serviceTTS: b.tts})
}

func (b *board) save(print string, states map[string]*serviceState) {
	if b.path == "" {
		return
	}
	// Refuse a symlinked or missing directory so the temp file and rename
	// cannot be redirected outside the private data directory.
	dir := filepath.Dir(b.path)
	if di, err := os.Lstat(dir); err != nil || di.Mode()&os.ModeSymlink != 0 || !di.Mode().IsDir() {
		return
	}
	// Never replace an existing symlink with a rename: fail closed instead.
	if fi, err := os.Lstat(b.path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return
	}
	var kept struct {
		Print string        `json:"print"`
		ASR   *serviceState `json:"asr,omitempty"`
		TTS   *serviceState `json:"tts,omitempty"`
	}
	if raw, err := readStatusFile(b.path); err == nil {
		_ = json.Unmarshal(raw, &kept)
	} else {
		// Refuse to merge over or replace an unsafe or oversized existing file.
		return
	}
	if kept.Print != print {
		kept.ASR, kept.TTS = nil, nil
	}
	kept.Print = print
	if st, ok := states[serviceASR]; ok {
		kept.ASR = st
	}
	if st, ok := states[serviceTTS]; ok {
		kept.TTS = st
	}
	raw, _ := json.Marshal(kept)
	// A random O_EXCL temp file in the private data directory avoids following
	// a planted symlink at a fixed ".tmp" path (symlink/TOCTOU hardening).
	tmp, err := os.CreateTemp(dir, ".status-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, b.path); err != nil {
		_ = os.Remove(tmpName)
	}
}

func (b *board) get() (asr, tts *serviceState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.asr, b.tts
}

// probeTTS synthesizes probeText and reports latency to the first audio.
func probeTTS(ctx context.Context, client *http.Client, key, voice string) (time.Duration, error) {
	began := time.Now()
	var first time.Duration
	err := synthesize(ctx, client, deepSeekTTSURL, key, voice, probeText, func(_ int, pcm []byte) error {
		if first == 0 && len(pcm) > 0 {
			first = time.Since(began)
		}
		return nil
	})
	if err == nil && first == 0 {
		err = &failure{service: serviceTTS, kind: failFailed, msg: "no audio"}
	}
	return first, err
}

func (pl *Plugin) checkSettings(ctx context.Context, f settingsForm, key string, client *http.Client) wire.SettingsCheckResult {
	key = strings.TrimSpace(key)
	if key == "" {
		return wire.SettingsCheckResult{Ok: true}
	}
	snap := pl.snapshot()
	asr, tts := pl.board.get()
	sameKey := key == snap.key
	needTTS := !(sameKey && f.voice() == snap.form.voice() && tts != nil && tts.OK)
	print := fingerprint(key, f)
	if !needTTS {
		pl.board.put(print, serviceTTS, tts)
		return wire.SettingsCheckResult{Ok: true}
	}

	pctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	lat, err := probeTTS(pctx, client, key, f.voice())
	if !errors.Is(ctx.Err(), context.Canceled) && (err == nil || print == pl.board.currentPrint()) {
		if err == nil && sameKey && asr != nil && print != pl.board.currentPrint() {
			pl.board.put(print, serviceASR, asr)
		}
		pl.board.record(print, serviceTTS, err, lat, sourceTest)
	}
	pl.logf("settings check: synthesis %s", outcomeOf(pl.redactError(err), lat))
	if err != nil {
		return wire.SettingsCheckResult{Ok: false, Error: pl.failureText(snap.lang, err)}
	}
	return wire.SettingsCheckResult{Ok: true}
}

func outcomeOf(detail string, lat time.Duration) string {
	if detail == "" {
		return "ok in " + lat.Round(time.Millisecond).String()
	}
	return "failed (" + detail + ")"
}

func (pl *Plugin) failureText(l string, err error) string {
	if err == nil {
		return ""
	}
	return message(l, "failed_with", arguments{
		"service": message(l, "tts"),
		"why":     whyText(l, serviceTTS, err),
	})
}

func whyText(l string, service string, err error) string {
	switch kindOf(err) {
	case failForbidden:
		return message(l, "why_forbidden")
	case failNotFound:
		return message(l, "why_not_found")
	case failBusy:
		return message(l, "why_busy")
	case failNetwork:
		return message(l, "why_network")
	}
	return message(l, "why_failed")
}

func (pl *Plugin) renderStatus(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	return pl.statusView(pl.uiLang(r)), nil
}

func (pl *Plugin) uiLang(r *ext.UIRequest) string {
	return language(r.Locale, pl.snapshot().lang)
}

func (pl *Plugin) statusView(l string) *wire.View {
	t := func(key string, args ...arguments) string { return message(l, key, args...) }
	v := &wire.View{}
	snap := pl.snapshot()
	if strings.TrimSpace(snap.key) == "" {
		v.Sections = []wire.Section{{Items: []wire.Component{
			{Type: "text", Key: "need_key", Text: t("need_key")},
			{Type: "text", Key: "steps", Text: t("steps"), Style: "secondary"},
		}}}
		return v
	}
	asr, tts := pl.board.get()
	rows := []wire.Component{
		pl.stateRow(l, "asr", serviceASR, asr),
		pl.stateRow(l, "tts", serviceTTS, tts),
		{Type: "button", Key: "test", Title: t("test"), Action: &wire.Action{ID: "test"}},
	}
	v.Sections = []wire.Section{
		{Key: "connection", Title: t("section_connection"), Footer: t("footer"), Items: rows},
	}
	return v
}

func (pl *Plugin) stateRow(l string, key, service string, st *serviceState) wire.Component {
	t := func(label string, args ...arguments) string { return message(l, label, args...) }
	row := wire.Component{Type: "row", Key: key, Title: t(service)}
	switch {
	case st == nil:
		row.Value = t("untested")
	case st.OK:
		if st.Latency > 0 {
			row.Value = t("latency", arguments{"ms": st.Latency})
		}
		row.Badge = &wire.Badge{Text: t("ok"), Tone: "positive"}
	default:
		row.Subtitle = whyText(l, service, &failure{kind: st.Kind})
		row.Badge = &wire.Badge{Text: t("failed"), Tone: "danger"}
	}
	return row
}

func (pl *Plugin) statusAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	l := pl.uiLang(r)
	snap := pl.snapshot()
	print := fingerprint(snap.key, snap.form)
	if r.Action != "test" || strings.TrimSpace(snap.key) == "" {
		return &wire.ActionResult{View: pl.statusView(l)}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	pl.board.mu.Lock()
	recent := now.Sub(pl.board.last) < testInterval
	prevLast := pl.board.last
	if !recent {
		pl.board.last = now
	}
	pl.board.mu.Unlock()
	if recent {
		return &wire.ActionResult{View: pl.statusView(l)}, nil
	}
	pctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	lat, err := probeTTS(pctx, snap.client, snap.key, snap.form.voice())
	if errors.Is(ctx.Err(), context.Canceled) {
		pl.board.mu.Lock()
		if pl.board.last.Equal(now) {
			pl.board.last = prevLast
		}
		pl.board.mu.Unlock()
		return nil, ctx.Err()
	}
	n := pl.tests.Add(1)
	pl.board.recordIfCurrent(print, serviceTTS, err, lat, sourceTest)
	pl.logf("test %d: synthesis %s", n, outcomeOf(pl.redactError(err), lat))

	toast := message(l, "toast_ok")
	if err != nil {
		toast = message(l, "toast_failed", arguments{"why": pl.failureText(l, err)})
	}
	return &wire.ActionResult{View: pl.statusView(l), Toast: toast}, nil
}
