package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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

const maxStatusFile = 64 << 10

var errUnsafeStatusFile = errors.New("unsafe status file")

const (
	serviceASR = "asr"
	serviceTTS = "tts"
	sourceTest = "test"
	sourceUse  = "use"

	StatusPage = "status"
	statusFile = "status.json"
	probeText  = "Hi" // i18n-ignore: tiny probe sent to the TTS service, not shown
)

var (
	checkMost        = 9 * time.Second
	probeSilenceSecs = 0.5
	testInterval     = 10 * time.Second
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
	stt, _ := f.sttEndpoint()
	tts, _, _ := f.ttsEndpoint()
	h := sha256.Sum256([]byte(strings.Join([]string{
		strings.TrimSpace(key), stt, f.sttModel(), tts, f.ttsModel(), f.ttsVoice(),
	}, "\x00")))
	return hex.EncodeToString(h[:8])
}

func (b *board) load(dir, print string) {
	path, asr, tts := b.prepare(dir, print)
	b.install(print, path, asr, tts)
}

// prepare reads the status file for one configuration generation without
// changing the live board, so initialization can do the file I/O before it
// atomically installs the new settings and status.
func (b *board) prepare(dir, print string) (path string, asr, tts *serviceState) {
	if dir == "" || !safeStatusDir(dir) {
		return "", nil, nil
	}
	path = filepath.Join(dir, statusFile)
	raw, err := readStatusFile(path)
	if err != nil {
		// A missing, symlinked, non-regular or oversized file is treated as no
		// usable status; the in-memory generation stays empty.
		return path, nil, nil
	}
	var kept struct {
		Print string        `json:"print"`
		ASR   *serviceState `json:"asr"`
		TTS   *serviceState `json:"tts"`
	}
	if json.Unmarshal(raw, &kept) == nil && kept.Print == print {
		return path, kept.ASR, kept.TTS
	}
	return path, nil, nil
}

// install replaces the board with one generation's state.
func (b *board) install(print, path string, asr, tts *serviceState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.print = print
	b.path = path
	b.asr = asr
	b.tts = tts
	b.last = time.Time{}
}

// readStatusFile reads the status file only after closing the symlink/TOCTOU
// gap: lstat rejects symlinks and oversized files, open+fstat+SameFile proves
// the opened inode is the same regular file, and LimitReader bounds the bytes.
// A missing file yields empty content and no error.
func readStatusFile(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() || fi.Size() > maxStatusFile {
		return nil, errUnsafeStatusFile
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(fi, st) {
		return nil, errUnsafeStatusFile
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxStatusFile+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxStatusFile {
		return nil, errUnsafeStatusFile
	}
	return raw, nil
}

// safeStatusDir reports whether dir itself is a real directory and not a
// symlink. Parent directories are followed by the kernel; only the final
// component is checked, matching the path the file is created in.
func safeStatusDir(dir string) bool {
	fi, err := os.Lstat(dir)
	return err == nil && fi.Mode().IsDir() && fi.Mode()&os.ModeSymlink == 0
}

// reset drops all cached status and the generation token after a rejected
// initialization so no previous configuration can remain visible.
func (b *board) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.print = ""
	b.path = ""
	b.asr = nil
	b.tts = nil
	b.last = time.Time{}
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
	dir := filepath.Dir(b.path)
	if !safeStatusDir(dir) {
		// Never create a temp file inside or rename through a symlinked directory.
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
	} else if !errors.Is(err, os.ErrNotExist) {
		// Refuse to merge over or replace an unsafe/oversized existing file.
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

	tmp, err := os.CreateTemp(dir, ".status-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	if err := os.Rename(tmpName, b.path); err != nil {
		return
	}
	cleanup = false
}

func (b *board) get() (asr, tts *serviceState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.asr, b.tts
}

func probeASR(ctx context.Context, client *http.Client, endpoint, key, model, langHint string) (time.Duration, error) {
	began := time.Now()
	silence := make([]byte, int(probeSilenceSecs*sampleRate)*2)
	_, err := transcribeWAV(ctx, client, endpoint, key, model, langHint, "", silence, 0)
	return time.Since(began), err
}

func probeTTS(ctx context.Context, client *http.Client, endpoint, key, model, voice string, rate int) (time.Duration, error) {
	began := time.Now()
	var first time.Duration
	err := synthesize(ctx, client, endpoint, key, model, voice, probeText, nil, rate, func(_ int, pcm []byte) error {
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

type probeResult struct {
	asrTried    bool
	ttsTried    bool
	ttsExplicit bool
	asrErr      error
	ttsErr      error
	asrLat      time.Duration
	ttsLat      time.Duration
}

func probe(ctx context.Context, client *http.Client, key string, f settingsForm, tryASR, tryTTS bool) probeResult {
	sttEndpoint, sttErr := f.sttEndpoint()
	ttsEndpoint, ttsExplicit, ttsErr := f.ttsEndpoint()
	r := probeResult{
		asrTried:    tryASR && (sttEndpoint != "" || sttErr != nil),
		ttsTried:    tryTTS && (ttsEndpoint != "" || ttsErr != nil),
		ttsExplicit: ttsExplicit,
	}
	var wg sync.WaitGroup
	if r.asrTried {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if sttErr != nil {
				r.asrErr = &failure{service: serviceASR, kind: failInvalidURL, err: sttErr}
				return
			}
			r.asrLat, r.asrErr = probeASR(ctx, client, sttEndpoint, key, f.sttModel(), f.languageHint())
		}()
	}
	if r.ttsTried {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ttsErr != nil {
				r.ttsErr = &failure{service: serviceTTS, kind: failInvalidURL, err: ttsErr}
				return
			}
			r.ttsLat, r.ttsErr = probeTTS(ctx, client, ttsEndpoint, key, f.ttsModel(), f.ttsVoice(), f.ttsSampleRate())
		}()
	}
	wg.Wait()
	return r
}

func (pl *Plugin) checkSettings(ctx context.Context, f settingsForm, key string, client *http.Client) wire.SettingsCheckResult {
	key = strings.TrimSpace(key)
	// Read the configuration and its status board together so language and
	// current settings cannot be mixed with a concurrent re-initialization.
	cfg, asr, tts := pl.snapshotBoard()
	gen := cfg.gen
	lang := cfg.lang
	sttEndpoint, sttErr := f.sttEndpoint()
	ttsEndpoint, ttsExplicit, ttsErr := f.ttsEndpoint()

	if sttErr != nil {
		return wire.SettingsCheckResult{Ok: false, Error: message(lang, "failed_with", arguments{
			"service": message(lang, "asr"),
			"why":     message(lang, "why_invalid_url"),
		})}
	}
	if ttsErr != nil {
		return wire.SettingsCheckResult{Ok: false, Error: message(lang, "failed_with", arguments{
			"service": message(lang, "tts"),
			"why":     message(lang, "why_invalid_url"),
		})}
	}
	if sttEndpoint == "" && ttsEndpoint == "" {
		return wire.SettingsCheckResult{Ok: true}
	}

	curSTT, _ := cfg.form.sttEndpoint()
	curTTS, _, _ := cfg.form.ttsEndpoint()
	sameKey := key == cfg.key
	sameASR := sameKey && sttEndpoint != "" && sttEndpoint == curSTT && f.sttModel() == cfg.form.sttModel()
	sameTTS := sameKey && ttsEndpoint != "" && ttsEndpoint == curTTS && f.ttsModel() == cfg.form.ttsModel() && f.ttsVoice() == cfg.form.ttsVoice()

	needASR := sttEndpoint != "" && !(sameASR && asr != nil && asr.OK)
	wantTTS := f.readAnswers() && ttsEndpoint != ""
	needTTS := wantTTS && !(sameTTS && tts != nil && tts.OK)

	print := fingerprint(key, f)
	if !needASR && !needTTS {
		if ctx.Err() == nil {
			pl.initMu.Lock()
			if pl.gen == gen {
				curASR, curTTS := pl.board.get()
				if sameASR && curASR != nil {
					pl.board.put(print, serviceASR, curASR)
				}
				if sameTTS && curTTS != nil {
					pl.board.put(print, serviceTTS, curTTS)
				}
			}
			pl.initMu.Unlock()
		}
		return wire.SettingsCheckResult{Ok: true}
	}

	pctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	r := probe(pctx, client, key, f, needASR, needTTS)
	r.ttsExplicit = ttsExplicit

	// When tts_url is blank and derived from stt_url, an STT-only local server (such as
	// whisper.cpp) commonly answers 404 on /audio/speech. Record that status on the page
	// without blocking saving a working STT server, including subsequent saves where
	// unchanged ASR was already verified OK and skipped.
	asrOK := (r.asrTried && r.asrErr == nil) || (!needASR && sttEndpoint != "")
	ignoreDerivedTTS404 := !ttsExplicit && asrOK && r.ttsTried && r.ttsErr != nil && kindOf(r.ttsErr) == failNotFound

	why := ""
	if ignoreDerivedTTS404 {
		checkR := r
		checkR.ttsTried = false
		checkR.ttsErr = nil
		why = pl.failureText(lang, checkR)
	} else {
		why = pl.failureText(lang, r)
	}

	if ctx.Err() == nil {
		pl.initMu.Lock()
		sameGen := pl.gen == gen
		current := pl.board.currentPrint()
		// A result for the active generation always applies. A successful check
		// may stage the proposed generation on disk, but only while no newer
		// initialization happened during the probe; a failed check for a
		// proposed (not active) generation is not recorded.
		if print == current || (sameGen && why == "") {
			curASR, curTTS := pl.board.get()
			if r.asrTried {
				pl.board.record(print, serviceASR, r.asrErr, r.asrLat, sourceTest)
			} else if sameGen && sameASR && curASR != nil {
				pl.board.put(print, serviceASR, curASR)
			}
			if r.ttsTried {
				pl.board.record(print, serviceTTS, r.ttsErr, r.ttsLat, sourceTest)
			} else if sameGen && wantTTS && sameTTS && curTTS != nil {
				pl.board.put(print, serviceTTS, curTTS)
			}
		}
		pl.initMu.Unlock()
	}

	pl.logf("settings check: recognition %s, synthesis %s",
		map[bool]string{true: outcomeOf(r.asrErr, r.asrLat), false: "not tried"}[r.asrTried],
		map[bool]string{true: outcomeOf(r.ttsErr, r.ttsLat), false: "not tried"}[r.ttsTried])
	if why != "" {
		return wire.SettingsCheckResult{Ok: false, Error: why}
	}
	return wire.SettingsCheckResult{Ok: true}
}

func outcomeOf(err error, lat time.Duration) string {
	if err != nil {
		return "failed (" + err.Error() + ")"
	}
	return "ok in " + lat.Round(time.Millisecond).String()
}

func (pl *Plugin) failureText(l string, r probeResult) string {
	if r.asrTried && r.asrErr != nil && kindOf(r.asrErr) == failForbidden &&
		(!r.ttsTried || (r.ttsErr != nil && kindOf(r.ttsErr) == failForbidden)) {
		return message(l, "why_forbidden")
	}
	var parts []string
	if r.asrTried && r.asrErr != nil {
		parts = append(parts, message(l, "failed_with", arguments{
			"service": message(l, "asr"),
			"why":     whyText(l, serviceASR, r.asrErr, r.ttsExplicit),
		}))
	}
	if r.ttsTried && r.ttsErr != nil {
		parts = append(parts, message(l, "failed_with", arguments{
			"service": message(l, "tts"),
			"why":     whyText(l, serviceTTS, r.ttsErr, r.ttsExplicit),
		}))
	}
	return strings.Join(parts, " ")
}

func whyText(l string, service string, err error, ttsExplicit bool) string {
	switch kindOf(err) {
	case failForbidden:
		return message(l, "why_forbidden")
	case failNotFound:
		if service == serviceTTS && !ttsExplicit {
			return message(l, "why_tts_not_found")
		}
		return message(l, "why_not_found")
	case failBusy:
		return message(l, "why_busy")
	case failNetwork:
		return message(l, "why_network")
	case failInvalidURL:
		return message(l, "why_invalid_url")
	}
	return message(l, "why_failed")
}

func (pl *Plugin) renderStatus(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	cfg, asr, tts := pl.snapshotBoard()
	l := language(r.Locale, cfg.lang)
	return pl.statusViewWith(l, cfg, asr, tts), nil
}

func (pl *Plugin) uiLang(r *ext.UIRequest) string {
	return language(r.Locale, pl.snapshot().lang)
}

func (pl *Plugin) statusView(l string) *wire.View {
	cfg, asr, tts := pl.snapshotBoard()
	return pl.statusViewWith(l, cfg, asr, tts)
}

func (pl *Plugin) statusViewWith(l string, cfg pluginConfig, asr, tts *serviceState) *wire.View {
	t := func(key string, args ...arguments) string { return message(l, key, args...) }
	sttEndpoint, sttErr := cfg.form.sttEndpoint()
	ttsEndpoint, ttsExplicit, ttsErr := cfg.form.ttsEndpoint()

	v := &wire.View{}
	if (sttEndpoint == "" && sttErr == nil) && (ttsEndpoint == "" && ttsErr == nil) {
		v.Sections = []wire.Section{{Items: []wire.Component{
			{Type: "text", Key: "need_url", Text: t("need_url")},
			{Type: "text", Key: "steps", Text: t("steps"), Style: "secondary"},
		}}}
		return v
	}
	rows := []wire.Component{
		pl.stateRow(l, "asr", serviceASR, asr, sttEndpoint != "" || sttErr != nil, true, ttsExplicit),
		pl.stateRow(l, "tts", serviceTTS, tts, ttsEndpoint != "" || ttsErr != nil, cfg.form.readAnswers(), ttsExplicit),
		{Type: "button", Key: "test", Title: t("test"), Action: &wire.Action{ID: "test"}},
	}
	v.Sections = []wire.Section{
		{Key: "connection", Title: t("section_connection"), Footer: t("footer"), Items: rows},
	}
	return v
}

func (pl *Plugin) stateRow(l string, key, service string, st *serviceState, configured, on, ttsExplicit bool) wire.Component {
	t := func(label string, args ...arguments) string { return message(l, label, args...) }
	row := wire.Component{Type: "row", Key: key, Title: t(service)}
	switch {
	case !configured:
		row.Value = t("not_configured")
	case !on:
		row.Value = t("off")
	case st == nil:
		row.Value = t("untested")
	case st.OK:
		if st.Latency > 0 {
			row.Value = t("latency", arguments{"ms": st.Latency})
		}
		row.Badge = &wire.Badge{Text: t("ok"), Tone: "positive"}
	default:
		row.Subtitle = whyText(l, service, &failure{kind: st.Kind}, ttsExplicit)
		row.Badge = &wire.Badge{Text: t("failed"), Tone: "danger"}
	}
	return row
}

func (pl *Plugin) statusAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	pl.initMu.Lock()
	cfg := pl.snapshot()
	l := language(r.Locale, cfg.lang)
	print := fingerprint(cfg.key, cfg.form)
	sttEndpoint, sttErr := cfg.form.sttEndpoint()
	ttsEndpoint, _, ttsErr := cfg.form.ttsEndpoint()
	configured := sttEndpoint != "" || sttErr != nil || ttsEndpoint != "" || ttsErr != nil
	if r.Action != "test" || !configured {
		pl.initMu.Unlock()
		return &wire.ActionResult{View: pl.statusView(l)}, nil
	}
	if err := ctx.Err(); err != nil {
		pl.initMu.Unlock()
		return nil, err
	}
	now := time.Now()
	pl.board.mu.Lock()
	recent := now.Sub(pl.board.last) < testInterval
	prevLast := pl.board.last
	if !recent && pl.board.print == print {
		pl.board.last = now
	}
	pl.board.mu.Unlock()
	pl.initMu.Unlock()
	if recent {
		return &wire.ActionResult{View: pl.statusView(l)}, nil
	}
	pctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	res := probe(pctx, cfg.client, cfg.key, cfg.form, sttEndpoint != "" || sttErr != nil, cfg.form.readAnswers() && (ttsEndpoint != "" || ttsErr != nil))
	if err := ctx.Err(); err != nil {
		pl.board.mu.Lock()
		if pl.board.last.Equal(now) {
			pl.board.last = prevLast
		}
		pl.board.mu.Unlock()
		return nil, err
	}
	n := pl.tests.Add(1)
	if res.asrTried {
		pl.recordIfCurrent(print, serviceASR, res.asrErr, res.asrLat, sourceTest)
	}
	if res.ttsTried {
		pl.recordIfCurrent(print, serviceTTS, res.ttsErr, res.ttsLat, sourceTest)
	}
	pl.logf("test %d: recognition %s, synthesis %s", n,
		map[bool]string{true: outcomeOf(res.asrErr, res.asrLat), false: "not tried"}[res.asrTried],
		map[bool]string{true: outcomeOf(res.ttsErr, res.ttsLat), false: "not tried"}[res.ttsTried])

	toast := message(l, "toast_ok")
	switch why := pl.failureText(l, res); {
	case why != "":
		toast = message(l, "toast_failed", arguments{"why": why})
	case res.asrTried && !res.ttsTried:
		toast = message(l, "toast_asr_ok")
	case !res.asrTried && res.ttsTried:
		toast = message(l, "toast_tts_ok")
	}
	return &wire.ActionResult{View: pl.statusView(l), Toast: toast}, nil
}
