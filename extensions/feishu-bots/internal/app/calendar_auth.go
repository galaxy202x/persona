package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

const (
	defaultCalAuthTTL      = 10 * time.Minute
	defaultCalAuthInterval = 5
)

func (s *Service) acquireCalAuthGate(ctx context.Context, botID string) (func(), error) {
	s.mu.Lock()
	if s.calAuthGates == nil {
		s.calAuthGates = map[string]chan struct{}{}
	}
	gate := s.calAuthGates[botID]
	if gate == nil {
		gate = make(chan struct{}, 1)
		s.calAuthGates[botID] = gate
	}
	s.mu.Unlock()

	select {
	case gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-gate
			return nil, err
		}
		return func() { <-gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// StartCalendarAuth initiates a Feishu Calendar User OAuth (RFC 8628) device-code flow
// for an existing bot with AppID + AppSecret, persists the sealed PendingCalendarAuth,
// and starts background polling.
func (s *Service) StartCalendarAuth(ctx context.Context, botID string) (store.PendingCalendarAuth, error) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return store.PendingCalendarAuth{}, errors.New("feishu-bots: store not initialized")
	}
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return store.PendingCalendarAuth{}, errors.New("bot_id is required")
	}

	release, err := s.acquireCalAuthGate(ctx, botID)
	if err != nil {
		return store.PendingCalendarAuth{}, err
	}
	defer release()

	cfg, ok := st.GetBot(botID)
	if !ok {
		return store.PendingCalendarAuth{}, fmt.Errorf("bot %q not found", botID)
	}
	if err := s.ensureKeyRing(ctx); err != nil {
		return store.PendingCalendarAuth{}, fmt.Errorf("load sealing key: %w", err)
	}
	cfg, _ = st.GetBot(botID)
	if strings.TrimSpace(cfg.AppID) == "" || strings.TrimSpace(cfg.AppSecret) == "" {
		return store.PendingCalendarAuth{}, errors.New("请先绑定该机器人的飞书 App ID 和 App Secret，再授权飞书日历")
	}
	if store.IsSealed(cfg.AppSecret) || st.BotSecretError(botID) != "" {
		return store.PendingCalendarAuth{}, errors.New("机器人应用凭据已锁定，请先检查本地加密密钥")
	}

	region := feishu.NormalizeRegion(cfg.Domain)
	ch, err := s.getUserOAuth().BeginCalendarDeviceAuth(ctx, region, cfg.AppID, cfg.AppSecret)
	if err != nil {
		return store.PendingCalendarAuth{}, err
	}

	ttl := time.Duration(ch.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = defaultCalAuthTTL
	}
	interval := ch.Interval
	if interval <= 0 {
		interval = defaultCalAuthInterval
	}
	now := s.now()
	auth := store.PendingCalendarAuth{
		BotID:           botID,
		Region:          ch.Region,
		DeviceCode:      ch.DeviceCode,
		VerificationURL: ch.VerificationURL,
		UserCode:        ch.UserCode,
		Scope:           ch.Scope,
		ExpiresAt:       now.Add(ttl),
		IntervalSec:     interval,
		Status:          store.CalAuthStatusPending,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	saved, err := st.SaveCalendarAuth(auth)
	if err != nil {
		return store.PendingCalendarAuth{}, err
	}
	s.startCalAuthPoller(botID)
	return saved.Redacted(), nil
}

// PollCalendarAuthOnce advances a bot's pending calendar User OAuth flow by one poll.
func (s *Service) PollCalendarAuthOnce(ctx context.Context, botID string) (store.PendingCalendarAuth, bool, error) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return store.PendingCalendarAuth{}, false, errors.New("feishu-bots: store not initialized")
	}
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return store.PendingCalendarAuth{}, false, errors.New("bot_id is required")
	}

	release, err := s.acquireCalAuthGate(ctx, botID)
	if err != nil {
		return store.PendingCalendarAuth{}, false, err
	}
	defer release()

	auth, ok := st.GetCalendarAuth(botID)
	if !ok {
		return store.PendingCalendarAuth{}, false, nil
	}
	if auth.Status != store.CalAuthStatusPending {
		return auth.Redacted(), true, nil
	}

	if err := s.ensureKeyRing(ctx); err != nil {
		s.logf("feishu-bots: calendar auth keyring warning (%s): %v", botID, err)
	}
	if secErr := st.CalendarAuthSecretError(botID); secErr != "" {
		auth.Status = store.CalAuthStatusFailed
		auth.LastError = "日历授权设备码解密失败：" + secErr
		auth.DeviceCode = ""
		saved, _ := st.SaveCalendarAuth(auth)
		s.stopCalAuthPoller(botID)
		return saved.Redacted(), true, nil
	}
	if store.IsSealed(auth.DeviceCode) {
		auth.LastError = "加密密钥尚未就绪，暂无法轮询日历授权"
		return auth.Redacted(), true, nil
	}

	if !auth.ExpiresAt.IsZero() && !s.now().Before(auth.ExpiresAt) {
		auth.Status = store.CalAuthStatusExpired
		auth.LastError = "飞书日历授权链接已过期，请重新点击一键授权飞书日历。"
		auth.DeviceCode = ""
		saved, _ := st.SaveCalendarAuth(auth)
		s.stopCalAuthPoller(botID)
		return saved.Redacted(), true, nil
	}

	if strings.TrimSpace(auth.DeviceCode) == "" {
		auth.Status = store.CalAuthStatusFailed
		auth.LastError = "缺少日历授权设备码，请重新发起授权。"
		saved, _ := st.SaveCalendarAuth(auth)
		s.stopCalAuthPoller(botID)
		return saved.Redacted(), true, nil
	}

	cfg, exists := st.GetBot(botID)
	if !exists || strings.TrimSpace(cfg.AppID) == "" || strings.TrimSpace(cfg.AppSecret) == "" || store.IsSealed(cfg.AppSecret) {
		auth.Status = store.CalAuthStatusFailed
		auth.LastError = "机器人缺少可用 App ID / App Secret，无法完成日历授权。"
		auth.DeviceCode = ""
		saved := auth
		if exists {
			saved, _ = st.SaveCalendarAuth(auth)
		}
		s.stopCalAuthPoller(botID)
		return saved.Redacted(), exists, nil
	}

	expectedAppID := strings.TrimSpace(cfg.AppID)
	res, err := s.getUserOAuth().PollDeviceAuth(ctx, auth.Region, cfg.AppID, cfg.AppSecret, auth.DeviceCode)
	if err != nil {
		if ctx.Err() != nil {
			return auth.Redacted(), true, ctx.Err()
		}
		if _, stillExists := st.GetBot(botID); !stillExists {
			s.stopCalAuthPoller(botID)
			return store.PendingCalendarAuth{}, false, nil
		}
		auth.LastError = "日历授权轮询网络异常：" + err.Error()
		saved, _ := st.SaveCalendarAuth(auth)
		return saved.Redacted(), true, nil
	}

	switch res.Status {
	case feishu.DeviceAuthDone:
		if _, err := st.UpdateBotCalendarToken(botID, expectedAppID, res.Token.AccessToken, res.Token.RefreshToken, true, res.Token.ExpiresAt); err != nil {
			if errors.Is(err, store.ErrBotNotFound) {
				s.stopCalAuthPoller(botID)
				return store.PendingCalendarAuth{}, false, nil
			}
			if errors.Is(err, store.ErrBotAppChanged) {
				auth.Status = store.CalAuthStatusFailed
				auth.LastError = "机器人绑定的飞书应用已变更，请重新发起一键授权飞书日历。"
				auth.DeviceCode = ""
				saved, _ := st.SaveCalendarAuth(auth)
				s.stopCalAuthPoller(botID)
				return saved.Redacted(), true, nil
			}
			auth.LastError = "保存日历令牌失败：" + err.Error()
			saved, _ := st.SaveCalendarAuth(auth)
			return saved.Redacted(), true, err
		}
		auth.Status = store.CalAuthStatusCompleted
		auth.LastError = ""
		auth.DeviceCode = ""
		if res.Token.Scope != "" {
			auth.Scope = res.Token.Scope
		}
		saved, serr := st.SaveCalendarAuth(auth)
		s.stopCalAuthPoller(botID)
		if serr != nil {
			return auth.Redacted(), true, serr
		}
		return saved.Redacted(), true, nil

	case feishu.DeviceAuthPending:
		if _, stillExists := st.GetBot(botID); !stillExists {
			s.stopCalAuthPoller(botID)
			return store.PendingCalendarAuth{}, false, nil
		}
		if auth.LastError != "" {
			auth.LastError = ""
			saved, _ := st.SaveCalendarAuth(auth)
			return saved.Redacted(), true, nil
		}
		return auth.Redacted(), true, nil

	case feishu.DeviceAuthSlowDown:
		if _, stillExists := st.GetBot(botID); !stillExists {
			s.stopCalAuthPoller(botID)
			return store.PendingCalendarAuth{}, false, nil
		}
		if auth.IntervalSec <= 0 {
			auth.IntervalSec = defaultCalAuthInterval
		}
		auth.IntervalSec += slowDownIncrement
		auth.LastError = ""
		saved, _ := st.SaveCalendarAuth(auth)
		return saved.Redacted(), true, nil

	case feishu.DeviceAuthExpired:
		if _, stillExists := st.GetBot(botID); !stillExists {
			s.stopCalAuthPoller(botID)
			return store.PendingCalendarAuth{}, false, nil
		}
		auth.Status = store.CalAuthStatusExpired
		auth.LastError = "飞书侧日历授权码已过期，请重新发起一键授权。"
		auth.DeviceCode = ""
		saved, _ := st.SaveCalendarAuth(auth)
		s.stopCalAuthPoller(botID)
		return saved.Redacted(), true, nil

	case feishu.DeviceAuthDenied:
		if _, stillExists := st.GetBot(botID); !stillExists {
			s.stopCalAuthPoller(botID)
			return store.PendingCalendarAuth{}, false, nil
		}
		auth.Status = store.CalAuthStatusDenied
		auth.LastError = "已在飞书端拒绝日历授权，如需自动入会请重新发起。"
		auth.DeviceCode = ""
		saved, _ := st.SaveCalendarAuth(auth)
		s.stopCalAuthPoller(botID)
		return saved.Redacted(), true, nil

	default:
		if _, stillExists := st.GetBot(botID); !stillExists {
			s.stopCalAuthPoller(botID)
			return store.PendingCalendarAuth{}, false, nil
		}
		auth.Status = store.CalAuthStatusFailed
		auth.LastError = firstNonEmpty(res.ErrorText, "飞书日历授权失败，请确认应用已开通日历只读用户权限后重试。")
		auth.DeviceCode = ""
		saved, _ := st.SaveCalendarAuth(auth)
		s.stopCalAuthPoller(botID)
		return saved.Redacted(), true, nil
	}
}

// CancelCalendarAuth stops background polling and removes any pending/recent calendar OAuth record for botID.
func (s *Service) CancelCalendarAuth(ctx context.Context, botID string) (bool, error) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return false, errors.New("feishu-bots: store not initialized")
	}
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return false, errors.New("bot_id is required")
	}
	release, err := s.acquireCalAuthGate(ctx, botID)
	if err != nil {
		return false, err
	}
	defer release()

	s.stopCalAuthPoller(botID)
	return st.DeleteCalendarAuth(botID)
}

// ClearCalendarAuth clears saved calendar OAuth/manual tokens and any pending calendar auth state for botID.
func (s *Service) ClearCalendarAuth(ctx context.Context, botID string) error {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return errors.New("feishu-bots: store not initialized")
	}
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return errors.New("bot_id is required")
	}
	release, err := s.acquireCalAuthGate(ctx, botID)
	if err != nil {
		return err
	}
	defer release()

	s.stopCalAuthPoller(botID)
	_, _ = st.DeleteCalendarAuth(botID)
	_, err = st.ClearBotCalendarAuth(botID)
	return err
}

// refreshBotCalendarToken implements meeting.CalendarTokenRefresher backed by UserOAuthClient.
func (s *Service) refreshBotCalendarToken(ctx context.Context, bot store.BotConfig) (feishu.UserOAuthToken, error) {
	release, err := s.acquireCalAuthGate(ctx, bot.ID)
	if err != nil {
		return feishu.UserOAuthToken{}, err
	}
	defer release()

	// The meeting manager re-reads the latest bot config under its per-bot refresh
	// lock and fences the store update with this exact refresh token, so the token
	// used for the exchange must be the one passed in.
	if strings.TrimSpace(bot.AppID) == "" || strings.TrimSpace(bot.AppSecret) == "" || strings.TrimSpace(bot.Meeting.CalendarRefreshToken) == "" {
		return feishu.UserOAuthToken{}, errors.New("missing app credentials or calendar refresh_token")
	}
	return s.getUserOAuth().RefreshUserToken(ctx, bot.Domain, bot.AppID, bot.AppSecret, bot.Meeting.CalendarRefreshToken)
}

// resumePendingCalendarAuths restarts background pollers for unexpired pending calendar OAuth flows on startup.
func (s *Service) resumePendingCalendarAuths() {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return
	}
	now := s.now()
	for _, auth := range st.ListCalendarAuths() {
		if auth.Status != store.CalAuthStatusPending {
			continue
		}
		if !auth.ExpiresAt.IsZero() && !now.Before(auth.ExpiresAt) {
			auth.Status = store.CalAuthStatusExpired
			auth.LastError = "飞书日历授权链接已过期，请重新点击一键授权飞书日历。"
			auth.DeviceCode = ""
			_, _ = st.SaveCalendarAuth(auth)
			continue
		}
		s.startCalAuthPoller(auth.BotID)
	}
}

func (s *Service) startCalAuthPoller(botID string) {
	s.mu.Lock()
	baseCtx := s.ctx
	if baseCtx == nil {
		s.mu.Unlock()
		return
	}
	if prev, ok := s.calAuthPollers[botID]; ok && prev != nil {
		prev.cancel()
	}
	pctx, cancel := context.WithCancel(baseCtx)
	handle := &pollerHandle{cancel: cancel}
	s.calAuthPollers[botID] = handle
	s.mu.Unlock()

	go s.runCalAuthPoller(pctx, botID, handle)
}

func (s *Service) stopCalAuthPoller(botID string) {
	s.mu.Lock()
	if handle, ok := s.calAuthPollers[botID]; ok {
		if handle != nil {
			handle.cancel()
		}
		delete(s.calAuthPollers, botID)
	}
	s.mu.Unlock()
}

func (s *Service) runCalAuthPoller(ctx context.Context, botID string, handle *pollerHandle) {
	defer func() {
		handle.cancel()
		s.mu.Lock()
		if s.calAuthPollers[botID] == handle {
			delete(s.calAuthPollers, botID)
		}
		s.mu.Unlock()
	}()

	for {
		st, _, _ := s.snapshotDeps()
		if st == nil {
			return
		}
		interval := defaultCalAuthInterval
		if auth, ok := st.GetCalendarAuth(botID); ok {
			if auth.Status != store.CalAuthStatusPending {
				return
			}
			if auth.IntervalSec > 0 {
				interval = auth.IntervalSec
			}
		} else {
			return
		}

		timer := time.NewTimer(time.Duration(interval) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		auth, ok, err := s.PollCalendarAuthOnce(ctx, botID)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.logf("feishu-bots: calendar auth poll (%s): %v", botID, err)
			continue
		}
		if !ok || auth.Status != store.CalAuthStatusPending {
			return
		}
	}
}
