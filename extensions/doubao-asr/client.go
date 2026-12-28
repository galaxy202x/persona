package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
)

const (
	registerURL    = "https://log-klink.zijieapi.com/service/2/device_register/"
	wsURL          = "wss://frontier-audio-ime-ws.doubao.com/ocean/api/v1/ws"
	aid            = 401734
	appVersionCode = "100307013"
	appVersionName = "1.3.7"
	userAgent      = "com.bytedance.android.doubaoime/100307013 (Linux; U; Android 16; en_US; Pixel 7 Pro; Build/BP2A.250605.031.A2; Cronet/TTNetVersion:94cf429a 2025-11-17 QuicVersion:1f89f732 2025-05-08)"
	sampleRate     = 16000
	frameBytes     = 640
)

// deviceNotReadyCode is returned right after a fresh device registration
// before the server-side device record has propagated.
const deviceNotReadyCode = 40200001

// sameDeviceBackoff waits between attempts that reuse the cached device_id.
// Together with the immediate first attempt this gives four tries over 9.5s,
// covering the observed 2-4s propagation window without re-registering.
var sameDeviceBackoff = []time.Duration{1500 * time.Millisecond, 3 * time.Second, 5 * time.Second}

// reregisterRetryBackoff is the reuse schedule for the freshly registered
// device (device() already waited postRegisterWait before returning).
var reregisterRetryBackoff = []time.Duration{1500 * time.Millisecond, 3 * time.Second}

// upstreamError carries the Doubao failure code so retry policy can classify
// it without string matching. Error text stays identical to the old format.
type upstreamError struct {
	messageType string
	code        uint64
}

func (e *upstreamError) Error() string {
	return fmt.Sprintf("%s(code=%d)", e.messageType, e.code)
}

func isDeviceNotReady(err error) bool {
	var ue *upstreamError
	return errors.As(err, &ue) && ue.code == deviceNotReadyCode
}

// deviceNotReadyError marks the exhausted propagation window distinctly from
// other upstream failures.
type deviceNotReadyError struct {
	cause error
}

func (e *deviceNotReadyError) Error() string {
	return "豆包设备注册后尚未生效（40200001），同一设备退避重试后仍失败：" + e.cause.Error()
}

func (e *deviceNotReadyError) Unwrap() error { return e.cause }

type Device struct {
	DeviceID   string `json:"device_id"`
	InstallID  string `json:"install_id,omitempty"`
	CDID       string `json:"cdid,omitempty"`
	OpenUDID   string `json:"openudid,omitempty"`
	ClientUDID string `json:"clientudid,omitempty"`
}

type Client struct {
	AppKey      string
	DataDir     string
	RegisterURL string
	WSURL       string
	HTTP        *http.Client
	DevicePath  string

	// waitDelay is injectable in tests; nil uses a real timer.
	waitDelay func(ctx context.Context, d time.Duration) error

	// staticVocab is the manifest-configured glossary; learned entries from
	// vocabulary.json are merged on every job start.
	staticVocab []string
	vocab       *Vocabulary
}

func NewClient(appKey, dataDir string) *Client {
	return &Client{
		AppKey:      appKey,
		DataDir:     dataDir,
		RegisterURL: registerURL,
		WSURL:       wsURL,
		HTTP: &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return errors.New("too many redirects")
				}
				if req.URL.Scheme != "https" || req.URL.Host != "log-klink.zijieapi.com" {
					return fmt.Errorf("refuse redirect to %s://%s", req.URL.Scheme, req.URL.Host)
				}
				return nil
			},
		},
	}
}

func (c *Client) device(ctx context.Context, refresh bool) (Device, error) {
	if c.DataDir == "" {
		return Device{}, errors.New("扩展数据目录未初始化")
	}
	path := filepath.Join(c.DataDir, "doubao-device.json")
	c.DevicePath = path
	if !refresh {
		if data, err := os.ReadFile(path); err == nil {
			var d Device
			if json.Unmarshal(data, &d) == nil && d.DeviceID != "" {
				return d, nil
			}
		}
	}
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return Device{}, fmt.Errorf("创建数据目录: %w", err)
	}
	d, err := registerDevice(ctx, c.RegisterURL, c.HTTP)
	if err != nil {
		return Device{}, err
	}
	data, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return Device{}, err
	}
	tmp, err := os.CreateTemp(c.DataDir, ".device-*.json")
	if err != nil {
		return Device{}, fmt.Errorf("创建设备缓存: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return Device{}, err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return Device{}, err
	}
	if err := tmp.Close(); err != nil {
		return Device{}, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return Device{}, fmt.Errorf("保存设备缓存: %w", err)
	}
	// The server needs a couple of seconds before StartTask accepts a new
	// device_id. Settle once here so the first attempt of a fresh install
	// usually succeeds; the retry loop below covers the residual window.
	if err := c.wait(ctx, c.postRegisterWait()); err != nil {
		return Device{}, err
	}
	return d, nil
}

// postRegisterWait is the propagation settle after a fresh registration. It is
// a package-level variable so tests can shorten it without touching Client.
var postRegisterWait = 2 * time.Second

func (c *Client) postRegisterWait() time.Duration { return postRegisterWait }

func (c *Client) wait(ctx context.Context, d time.Duration) error {
	if c.waitDelay != nil {
		return c.waitDelay(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%08x-%04x-4000-8000-%012x", time.Now().UnixNano(), time.Now().UnixNano(), time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(b[:])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}

func registerDevice(ctx context.Context, registerEndpoint string, httpClient *http.Client) (Device, error) {
	cdid := randomID()
	openUDID := randomID()[:16]
	clientUDID := randomID()
	params := url.Values{}
	params.Set("device_platform", "android")
	params.Set("os", "android")
	params.Set("ssmix", "a")
	params.Set("_rticket", fmt.Sprint(time.Now().UnixMilli()))
	params.Set("cdid", cdid)
	params.Set("channel", "official")
	params.Set("aid", fmt.Sprint(aid))
	params.Set("app_name", "oime")
	params.Set("version_code", appVersionCode)
	params.Set("version_name", appVersionName)
	params.Set("manifest_version_code", appVersionCode)
	params.Set("update_version_code", appVersionCode)
	params.Set("resolution", "1080*2400")
	params.Set("dpi", "420")
	params.Set("device_type", "Pixel 7 Pro")
	params.Set("device_brand", "google")
	params.Set("language", "zh")
	params.Set("os_api", "34")
	params.Set("os_version", "16")
	params.Set("ac", "wifi")

	header := map[string]any{
		"device_id": 0, "install_id": 0, "aid": aid, "app_name": "oime",
		"version_code": 100307013, "version_name": appVersionName,
		"manifest_version_code": 100307013, "update_version_code": 100307013,
		"channel": "official", "package": "com.bytedance.android.doubaoime",
		"device_platform": "android", "os": "android", "os_api": "34", "os_version": "16",
		"device_type": "Pixel 7 Pro", "device_brand": "google", "device_model": "Pixel 7 Pro",
		"resolution": "1080*2400", "dpi": "420", "language": "zh", "timezone": 8,
		"access": "wifi", "rom": "UP1A.231005.007", "rom_version": "UP1A.231005.007",
		"region": "CN", "tz_name": "Asia/Shanghai", "tz_offset": 28800,
		"sim_region": "cn", "carrier_region": "cn", "cpu_abi": "arm64-v8a",
		"build_serial": "unknown", "not_request_sender": 0, "sig_hash": "",
		"google_aid": "", "mc": "", "serial_number": "",
		"openudid": openUDID, "clientudid": clientUDID, "cdid": cdid,
	}
	body := map[string]any{
		"magic_tag": "ss_app_log",
		"header":    header,
		"_gen_time": time.Now().UnixMilli(),
	}
	rawBody, err := json.Marshal(body)
	if err != nil {
		return Device{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, registerEndpoint+"?"+params.Encode(), strings.NewReader(string(rawBody)))
	if err != nil {
		return Device{}, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return Device{}, fmt.Errorf("设备注册请求失败: %s", redactErrorText(err.Error()))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Device{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Device{}, fmt.Errorf("设备注册 HTTP %d: %s", resp.StatusCode, truncate(string(raw), 300))
	}
	var parsed struct {
		DeviceID    json.Number `json:"device_id"`
		DeviceIDStr string      `json:"device_id_str"`
		InstallID   json.Number `json:"install_id"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Device{}, fmt.Errorf("解析设备注册响应失败: %w", err)
	}
	deviceID := parsed.DeviceIDStr
	if deviceID == "" && parsed.DeviceID.String() != "0" {
		deviceID = parsed.DeviceID.String()
	}
	if deviceID == "" {
		return Device{}, fmt.Errorf("设备注册响应缺少 device_id: %s", truncate(string(raw), 300))
	}
	installID := parsed.InstallID.String()
	if installID == "0" {
		installID = ""
	}
	return Device{DeviceID: deviceID, InstallID: installID, CDID: cdid, OpenUDID: openUDID, ClientUDID: clientUDID}, nil
}

var (
	asrAuthHeaderRe = regexp.MustCompile(`(?i)\b(proxy-authorization|authorization)\b(\s*[:=]\s*)(?:(?:bearer|basic|digest|token)\s+)?[^\s,;"]+`)
	asrAuthSchemeRe = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[^\s,;"]+`)
)

func isURLAuthorityStop(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ')', ']':
		return true
	}
	return false
}

func redactURLUserinfo(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if i+3 <= len(s) && s[i:i+3] == "://" {
			start := i + 3
			j := start
			for j < len(s) && !isURLAuthorityStop(s[j]) {
				j++
			}
			authority := s[start:j]
			if at := strings.LastIndexByte(authority, '@'); at >= 0 {
				b.WriteString(s[i:start])
				b.WriteString("[redacted]@")
				i = start + at + 1
				continue
			}
			b.WriteString(s[i:j])
			i = j
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func redactErrorText(s string) string {
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(key))
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
			if pw, ok := u.User.Password(); ok && pw != "" {
				s = strings.ReplaceAll(s, pw, "[redacted]")
				if esc := url.QueryEscape(pw); esc != pw {
					s = strings.ReplaceAll(s, esc, "[redacted]")
				}
			}
		}
	}
	s = redactURLUserinfo(s)
	s = asrAuthHeaderRe.ReplaceAllString(s, "${1}${2}[redacted]")
	s = asrAuthSchemeRe.ReplaceAllString(s, "${1} [redacted]")
	return s
}

func truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func (c *Client) transcribePCM(ctx context.Context, pcm []byte) (string, error) {
	return c.retry(ctx, func(refresh bool) (string, error) {
		return c.transcribeOnce(ctx, bytes.NewReader(pcm), refresh)
	})
}

// reloadVocabulary merges the static manifest glossary with the learned
// vocabulary.json at the start of every recognition job/window, so a learn
// entry applies to the next result without restarting the extension.
// It returns the loaded base vocabulary (also cached for the no-glossary and
// MCP paths).
func (c *Client) reloadVocabulary() *Vocabulary {
	if c.DataDir == "" {
		if c.vocab == nil {
			c.vocab = NewVocabulary(nil)
		}
		return c.vocab
	}
	v, err := LoadVocabulary(c.DataDir, c.staticVocab)
	if err != nil {
		// A corrupt vocabulary file must not break transcription; keep the
		// previous rules (or an empty set) and surface nothing here.
		if c.vocab == nil {
			c.vocab = NewVocabulary(nil)
		}
		return c.vocab
	}
	c.vocab = v
	return v
}

// jobVocabulary builds the vocabulary for one transcription job: learned
// vocabulary.json entries win, then this job's start-frame glossary, then the
// static manifest vocabulary. The glossary is job-scoped and never persisted;
// the shared cached vocabulary is left untouched so concurrent jobs cannot
// see each other's rules. Called on every session attempt so 40200001 retries
// and seek/flush rebuilds keep both the glossary and fresh learned entries.
func (c *Client) jobVocabulary(glossary []string) *Vocabulary {
	base := c.reloadVocabulary()
	if len(glossary) == 0 {
		return base
	}
	return base.withGlossary(glossary)
}

// streamPCM retains just the current bounded window. If registration expires,
// replay the consumed prefix before taking more audio from the manager.
// glossary is the job-scoped start-frame vocabulary; it is captured by the
// retry closure so every rebuilt session (40200001 retries, seek/flush windows)
// keeps it, and it never touches shared client state.
func (c *Client) streamPCM(ctx context.Context, chunks <-chan []byte, interim func(string), glossary []string) (string, error) {
	var history bytes.Buffer
	src := &chunkReader{chunks: chunks}
	return c.retry(ctx, func(refresh bool) (string, error) {
		attempt, cancel := context.WithCancel(ctx)
		defer cancel()
		src.ctx = attempt
		pcm := io.MultiReader(bytes.NewReader(history.Bytes()), io.TeeReader(src, &history))
		return c.session(attempt, pcm, refresh, interim, cancel, glossary)
	})
}

type chunkReader struct {
	ctx     context.Context
	chunks  <-chan []byte
	pending []byte
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if len(r.pending) == 0 {
		select {
		case b, ok := <-r.chunks:
			if !ok {
				return 0, io.EOF
			}
			r.pending = b
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

// retry runs a recognition session. 40200001 (device not propagated) first
// retries the SAME cached device_id with backoff (1.5s, 3s, 5s); only after
// those fail does it re-register once and retry the new device. Other errors
// fail immediately, preserving the previous behaviour.
//
// The run closure receives refresh=true only when the device cache must be
// replaced; everything else (including the stream history) stays owned by the
// caller, so retries replay buffered audio instead of re-reading the socket.
func (c *Client) retry(ctx context.Context, run func(refresh bool) (string, error)) (string, error) {
	if c.AppKey == "" {
		return "", fmt.Errorf("未配置 app_key")
	}

	var lastErr error
	// Phase 1: same device, up to len(sameDeviceBackoff)+1 attempts.
	for attempt := 0; attempt <= len(sameDeviceBackoff); attempt++ {
		if attempt > 0 {
			if err := c.wait(ctx, sameDeviceBackoff[attempt-1]); err != nil {
				return "", err
			}
		}
		text, err := run(false)
		if err == nil {
			return text, nil
		}
		lastErr = err
		if !isDeviceNotReady(err) {
			return "", err
		}
	}

	// Phase 2: re-register once and give the new device one propagation wait,
	// then retry it with the same backoff schedule.
	text, err := c.reregisterAndRetry(ctx, run)
	if err == nil {
		return text, nil
	}
	if !isDeviceNotReady(err) {
		return "", err
	}
	return "", &deviceNotReadyError{cause: lastErr}
}

// reregisterAndRetry replaces the device once (device() settles the new id for
// postRegisterWait) and then reuses that same new id for a shorter backoff
// schedule. run(true) must be called exactly once: later attempts pass
// refresh=false so we never register a storm of devices.
func (c *Client) reregisterAndRetry(ctx context.Context, run func(bool) (string, error)) (string, error) {
	text, err := run(true)
	if err == nil || !isDeviceNotReady(err) {
		return text, err
	}
	for _, d := range reregisterRetryBackoff {
		if err := c.wait(ctx, d); err != nil {
			return "", err
		}
		text, err = run(false)
		if err == nil || !isDeviceNotReady(err) {
			return text, err
		}
	}
	return "", err
}

func (c *Client) transcribeOnce(ctx context.Context, pcm io.Reader, refreshDevice bool) (string, error) {
	return c.session(ctx, pcm, refreshDevice, nil, nil, nil)
}

func (c *Client) session(ctx context.Context, pcm io.Reader, refreshDevice bool, interim func(string), stop context.CancelFunc, glossary []string) (string, error) {
	// Rebuild the vocabulary per session attempt from the learned file plus
	// this job's glossary; the shared cached vocabulary is never mutated.
	vocab := c.jobVocabulary(glossary)
	device, err := c.device(ctx, refreshDevice)
	if err != nil {
		return "", err
	}
	wsEndpoint := c.WSURL + "?aid=" + fmt.Sprint(aid) + "&device_id=" + url.QueryEscape(device.DeviceID)
	dialCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(dialCtx, wsEndpoint, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"User-Agent":         []string{userAgent},
			"proto-version":      []string{"v2"},
			"x-custom-keepalive": []string{"true"},
		},
	})
	if err != nil {
		return "", fmt.Errorf("连接豆包语音服务失败: %s", redactErrorText(err.Error()))
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	conn.SetReadLimit(8 << 20)

	requestID := randomID()
	startTask := encodeRequest(c.AppKey, "ASR", "StartTask", "", requestID)
	if err := conn.Write(ctx, websocket.MessageBinary, startTask); err != nil {
		return "", fmt.Errorf("发送 StartTask 失败: %w", err)
	}
	if _, err := waitControl(ctx, conn, "TaskStarted"); err != nil {
		return "", err
	}

	sessionConfig := map[string]any{
		"audio_info": map[string]any{
			"channel": 1, "format": "pcm", "sample_rate": sampleRate,
		},
		"enable_punctuation":      true,
		"enable_speech_rejection": false,
		"extra": map[string]any{
			"app_name": "com.android.chrome", "cell_compress_rate": 8,
			"did": device.DeviceID, "enable_asr_threepass": true,
			"enable_asr_twopass": true, "input_mode": "tool",
		},
	}
	configJSON, _ := json.Marshal(sessionConfig)
	startSession := encodeRequest(c.AppKey, "ASR", "StartSession", string(configJSON), requestID)
	if err := conn.Write(ctx, websocket.MessageBinary, startSession); err != nil {
		return "", fmt.Errorf("发送 StartSession 失败: %w", err)
	}
	if _, err := waitControl(ctx, conn, "SessionStarted"); err != nil {
		return "", err
	}

	var finishing atomic.Bool
	result := make(chan transcript, 1)
	go func() {
		text, err := readSession(ctx, conn, vocab, interim)
		if err == nil && !finishing.Load() {
			err = errors.New("unexpected early SessionFinished")
		}
		result <- transcript{text, err}
		if stop != nil && err != nil {
			stop()
		}
	}()
	err = sendAudio(ctx, conn, c.AppKey, requestID, pcm)
	if err == nil {
		finishing.Store(true)
		err = conn.Write(ctx, websocket.MessageBinary, encodeRequest(c.AppKey, "ASR", "FinishSession", "", requestID))
	}
	if err != nil {
		conn.CloseNow()
	}
	out := <-result
	if out.err != nil {
		return "", out.err
	}
	if err != nil {
		return "", err
	}
	if out.text == "" && stop == nil {
		return "", errors.New("豆包没有返回识别文本")
	}
	return out.text, nil
}

// Only SessionFinished commits the latest cumulative transcript. The local
// vocabulary layer is applied to every cumulative frame before it leaves the
// session, so interim captions and the final sentence share one correction.
func readSession(ctx context.Context, conn *websocket.Conn, vocab *Vocabulary, interim func(string)) (string, error) {
	var text string
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return "", fmt.Errorf("听写未收到完成确认: %w", err)
		}
		resp, err := decodeResponse(data)
		if err != nil {
			return "", err
		}
		switch resp.MessageType {
		case "TaskFailed", "SessionFailed":
			return "", &upstreamError{messageType: resp.MessageType, code: uint64(resp.StatusCode)}
		}
		raw := normalizeTranscript(extractTranscript(resp.ResultJSON))
		next := raw
		if vocab != nil {
			next = vocab.Apply(raw)
		}
		if next != "" && next != text {
			text = next
			if interim != nil && resp.MessageType != "SessionFinished" {
				interim(text)
			}
		}
		if resp.MessageType == "SessionFinished" {
			return text, nil
		}
	}
}

func waitControl(ctx context.Context, conn *websocket.Conn, wanted string) (asrResponse, error) {
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		readCtx, cancel := context.WithDeadline(ctx, deadline)
		_, data, err := conn.Read(readCtx)
		cancel()
		if err != nil {
			return asrResponse{}, fmt.Errorf("等待 %s 失败: %w", wanted, err)
		}
		resp, err := decodeResponse(data)
		if err != nil {
			return asrResponse{}, err
		}
		if resp.MessageType == wanted {
			return resp, nil
		}
		if resp.MessageType == "TaskFailed" || resp.MessageType == "SessionFailed" {
			return asrResponse{}, &upstreamError{messageType: resp.MessageType, code: uint64(resp.StatusCode)}
		}
	}
	return asrResponse{}, fmt.Errorf("等待 %s 超时", wanted)
}

// Hold one frame until we know whether it is the final frame (state 9).
func sendAudio(ctx context.Context, conn *websocket.Conn, appKey, requestID string, pcm io.Reader) error {
	return streamFrames(pcm, func(chunk []byte, state int) error {
		if err := conn.Write(ctx, websocket.MessageBinary, encodeAudio(appKey, "ASR", requestID, chunk, state)); err != nil {
			return fmt.Errorf("发送音频帧失败: %w", err)
		}
		return nil
	})
}

func streamFrames(r io.Reader, send func([]byte, int) error) error {
	current, next := make([]byte, frameBytes), make([]byte, frameBytes)
	n, err := io.ReadFull(r, current)
	state := 1
	for {
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			return err
		}
		if n == 0 || n%2 != 0 {
			return errors.New("空音频或 PCM 样本不完整")
		}
		m, e := io.ReadFull(r, next)
		if e == io.EOF {
			return send(current[:n], 9)
		}
		if e != nil && e != io.ErrUnexpectedEOF {
			return e
		}
		if err := send(current[:n], state); err != nil {
			return err
		}
		current, next = next, current
		n, err, state = m, e, 3
	}
}

func extractTranscript(raw string) string {
	var parsed struct {
		Results []struct {
			Text string `json:"text"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || len(parsed.Results) == 0 {
		return ""
	}
	return parsed.Results[0].Text
}

func normalizeTranscript(s string) string {
	return strings.TrimSpace(strings.TrimPrefix(s, " "))
}
