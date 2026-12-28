package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

// maxQRBytes bounds a generated QR PNG.
const maxQRBytes = 1 << 20

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// officialLoginSession drives the direct Alibaba passport QR flow used by the
// login_* tools. It has no dependency on the tickstep relay or the aliyunpan
// interactive login process.
type officialLoginSession struct {
	mu sync.Mutex

	client    officialClient
	dataDir   string
	now       func() time.Time
	gate      *credentialGate
	epoch     *atomic.Uint64
	gen       uint64
	status    string
	message   string
	qrPath    string
	nickname  string
	tokenPath string
	qr        *officialQR
}

func newOfficialLoginSession(dataDir string, now func() time.Time, epoch *atomic.Uint64, gen uint64) *officialLoginSession {
	if now == nil {
		now = time.Now
	}
	return &officialLoginSession{
		client:    newOfficialHTTP(),
		dataDir:   dataDir,
		now:       now,
		epoch:     epoch,
		gen:       gen,
		status:    loginIdle,
		tokenPath: filepath.Join(dataDir, "official-token.json"),
	}
}

// closeIdle releases the HTTP client's pooled connections.
func (s *officialLoginSession) closeIdle() {
	if s != nil {
		if hc, ok := s.client.(*officialHTTP); ok {
			hc.closeIdle()
		}
	}
}

// currentGeneration reports whether this session still owns the app epoch.
func (s *officialLoginSession) staleGeneration() bool {
	if s.gate != nil {
		return s.gate.current() != s.gen
	}
	return s.epoch != nil && s.epoch.Load() != s.gen
}

func (s *officialLoginSession) withCurrent(fn func() error) error {
	if s.gate != nil {
		return s.gate.ifCurrent(s.gen, fn)
	}
	if s.staleGeneration() {
		return errCredentialGeneration
	}
	return fn()
}

func (s *officialLoginSession) saveToken(tok *officialToken) error {
	store := &tokenStore{path: s.tokenPath}
	write := func() error { return store.save(tok, s.now()) }
	if s.gate != nil {
		unlock := s.gate.lockToken(s.tokenPath)
		defer unlock()
		return s.gate.ifCurrent(s.gen, write)
	}
	if s.staleGeneration() {
		return errCredentialGeneration
	}
	return write()
}

func (s *officialLoginSession) start(ctx context.Context) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.staleGeneration() {
		s.status = loginFailed
		s.message = "登录会话已失效，请重新调用 login_start。"
		return s.snapshotLocked(), nil
	}
	qrDir := filepath.Join(s.dataDir, "qrcode")
	if err := ensurePrivateDir(qrDir); err != nil {
		return nil, err
	}
	challenge, err := s.client.Generate(ctx)
	if err != nil {
		s.status = loginFailed
		s.message = "创建官方登录二维码失败: " + safeErr(err, 300)
		return s.snapshotLocked(), nil
	}
	if s.staleGeneration() {
		s.status = loginFailed
		s.message = "登录会话已被新的初始化取代，请重新登录。"
		return s.snapshotLocked(), nil
	}
	png, err := qrcode.Encode(challenge.CodeContent, qrcode.Medium, 320)
	if err != nil {
		s.status = loginFailed
		s.message = "生成二维码图片失败: " + safeErr(err, 300)
		return s.snapshotLocked(), nil
	}
	path := filepath.Join(qrDir, fmt.Sprintf("official-%d-%s.png", s.gen, s.now().Format("20060102-150405")))
	if err := writePrivateFile(path, png, maxQRBytes); err != nil {
		s.status = loginFailed
		s.message = "保存二维码失败: " + safeErr(err, 300)
		return s.snapshotLocked(), nil
	}
	publish := func() error {
		if s.staleGeneration() {
			return errCredentialGeneration
		}
		s.qr = challenge
		s.qrPath = path
		s.status = loginWaiting
		s.message = "请用阿里云盘 App 扫描二维码并在手机上确认登录（官方直连，仅需一步）。"
		return nil
	}
	if err := s.withCurrent(publish); err != nil {
		_ = os.Remove(path)
		s.status = loginFailed
		if errors.Is(err, errCredentialGeneration) {
			s.message = "登录会话已被新的初始化取代，请重新登录。"
		} else {
			s.message = "保存二维码失败: " + safeErr(err, 300)
		}
		return s.snapshotLocked(), nil
	}
	return s.snapshotLocked(), nil
}

func (s *officialLoginSession) poll(ctx context.Context) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.status == loginSuccess || s.status == loginFailed || s.status == loginExpired ||
		s.status == loginCanceled || s.status == loginIdle {
		return s.snapshotLocked(), nil
	}
	if s.qr == nil {
		return s.snapshotLocked(), nil
	}
	if s.staleGeneration() {
		s.status = loginFailed
		s.message = "登录会话已失效，请重新调用 login_start。"
		return s.snapshotLocked(), nil
	}
	st, tok, err := s.client.Query(ctx, s.qr.T, s.qr.CK)
	if err != nil {
		// Transient network error: keep waiting and report.
		s.message = "登录状态查询暂时失败，将重试: " + safeErr(err, 300)
		return s.snapshotLocked(), nil
	}
	switch st {
	case "SCANED":
		s.status = loginScanned
		s.message = "已扫码，请在手机上确认登录。"
	case "CONFIRMED":
		if tok == nil {
			s.status = loginFailed
			s.message = "已确认但未取得令牌，请重新发起登录。"
			return s.snapshotLocked(), nil
		}
		if s.staleGeneration() {
			s.status = loginFailed
			s.message = "登录会话已被新的初始化取代，未保存旧令牌，请重新登录。"
			return s.snapshotLocked(), nil
		}
		if err := s.saveToken(tok); err != nil {
			s.status = loginFailed
			if errors.Is(err, errCredentialGeneration) {
				s.message = "登录会话已被新的初始化取代，未保存旧令牌，请重新登录。"
			} else {
				s.message = "保存令牌失败: " + safeErr(err, 300)
			}
			return s.snapshotLocked(), nil
		}
		_ = lockConfigDir(s.dataDir) // tighten whole data dir tree best-effort
		s.nickname = firstNonEmpty(tok.Nickname, tok.UserName)
		s.status = loginSuccess
		s.message = "阿里云盘官方直连登录成功: " + s.nickname
	case "EXPIRED":
		s.status = loginExpired
		s.message = "二维码已过期，请重新调用 login_start。"
	case "CANCELED":
		s.status = loginCanceled
		s.message = "手机端取消了登录，请重新调用 login_start。"
	default: // NEW / unknown
		s.status = loginWaiting
		s.message = "等待扫码…"
	}
	return s.snapshotLocked(), nil
}

func (s *officialLoginSession) snapshotLocked() map[string]any {
	out := map[string]any{"status": s.status, "message": s.message}
	if s.qrPath != "" && (s.status == loginWaiting || s.status == loginScanned || s.status == loginStarting) {
		out["qr_image_path"] = s.qrPath
	}
	if s.nickname != "" {
		out["nickname"] = s.nickname
	}
	if s.status == loginWaiting || s.status == loginScanned {
		out["expires_in_seconds"] = 300
	}
	return out
}
