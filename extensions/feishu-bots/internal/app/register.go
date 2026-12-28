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
	defaultRegTTL      = 10 * time.Minute
	defaultRegInterval = 5
	slowDownIncrement  = 5
)

// RegisterStartOpts configures one-click Feishu app registration for a bot.
type RegisterStartOpts struct {
	BotID             string
	Region            string // "feishu" or "lark"; defaults to bot's domain or "feishu"
	AppID             string // optional: upgrade/add scopes to an existing app
	EnableGroupAllMsg bool
	EnableMeeting     bool
	EnableCalendar    bool // opt-in calendar user scopes (default false)
}

// acquireRegGate serializes registration begin/poll/cancel operations for a single botID
// so concurrent background polls and manual UI/MCP checks cannot race or overwrite each other.
func (s *Service) acquireRegGate(ctx context.Context, botID string) (func(), error) {
	s.mu.Lock()
	if s.regGates == nil {
		s.regGates = map[string]chan struct{}{}
	}
	gate := s.regGates[botID]
	if gate == nil {
		gate = make(chan struct{}, 1)
		s.regGates[botID] = gate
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

// StartRegistration begins a Feishu/Lark device-code app registration for an existing bot config,
// persists the sealed PendingRegistration, and launches background polling.
func (s *Service) StartRegistration(ctx context.Context, opts RegisterStartOpts) (store.PendingRegistration, error) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return store.PendingRegistration{}, errors.New("feishu-bots: store not initialized")
	}
	botID := strings.TrimSpace(opts.BotID)
	if botID == "" {
		return store.PendingRegistration{}, errors.New("bot_id is required")
	}

	release, err := s.acquireRegGate(ctx, botID)
	if err != nil {
		return store.PendingRegistration{}, err
	}
	defer release()

	cfg, ok := st.GetBot(botID)
	if !ok {
		return store.PendingRegistration{}, fmt.Errorf("bot %q not found", botID)
	}
	if err := s.ensureKeyRing(ctx); err != nil {
		return store.PendingRegistration{}, fmt.Errorf("load sealing key: %w", err)
	}

	region := strings.TrimSpace(opts.Region)
	if region == "" {
		region = cfg.Domain
	}
	region = feishu.NormalizeRegion(region)

	appID := strings.TrimSpace(opts.AppID)
	enableMeeting := opts.EnableMeeting || cfg.Meeting.AutoJoin || cfg.Meeting.AcceptInvites || cfg.Meeting.QAEnabled

	ch, err := s.getRegistrar().Begin(ctx, feishu.BeginSpec{
		AppName:           cfg.Name,
		Region:            region,
		AppID:             appID,
		EnableGroupAllMsg: opts.EnableGroupAllMsg,
		EnableMeeting:     enableMeeting,
		EnableCalendar:    opts.EnableCalendar,
	})
	if err != nil {
		return store.PendingRegistration{}, err
	}

	ttl := time.Duration(ch.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = defaultRegTTL
	}
	interval := ch.Interval
	if interval <= 0 {
		interval = defaultRegInterval
	}
	now := s.now()
	baseAppID := strings.TrimSpace(cfg.AppID)
	reg := store.PendingRegistration{
		BotID:             botID,
		Region:            ch.Region,
		DeviceCode:        ch.DeviceCode,
		VerificationURL:   ch.VerificationURL,
		UserCode:          ch.UserCode,
		ExpiresAt:         now.Add(ttl),
		IntervalSec:       interval,
		Status:            store.RegStatusPending,
		EnableGroupAllMsg: opts.EnableGroupAllMsg,
		EnableMeeting:     enableMeeting,
		EnableCalendar:    opts.EnableCalendar,
		BaseAppID:         &baseAppID,
		LifecycleID:       store.NewID("rg"),
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	saved, err := st.SaveRegistrationForBot(reg, cfg.UpdatedAt)
	if err != nil {
		return store.PendingRegistration{}, err
	}
	s.startRegistrationPoller(botID)
	return saved.Redacted(), nil
}

// PollRegistrationOnce advances a bot's pending registration by one poll (or finishes
// writing credentials if they were already obtained and a previous finish attempt failed).
func (s *Service) PollRegistrationOnce(ctx context.Context, botID string) (store.PendingRegistration, bool, error) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return store.PendingRegistration{}, false, errors.New("feishu-bots: store not initialized")
	}
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return store.PendingRegistration{}, false, errors.New("bot_id is required")
	}

	release, err := s.acquireRegGate(ctx, botID)
	if err != nil {
		return store.PendingRegistration{}, false, err
	}
	defer release()

	saveCurrent := func(updated store.PendingRegistration) (store.PendingRegistration, bool, error) {
		saved, err := st.SaveRegistrationIfCurrent(updated)
		if errors.Is(err, store.ErrRegistrationStale) {
			s.stopRegistrationPoller(botID)
			return store.PendingRegistration{}, false, nil
		}
		if err != nil {
			return updated, true, err
		}
		return saved, true, nil
	}
	saveCurrentRedacted := func(updated store.PendingRegistration) (store.PendingRegistration, bool) {
		saved, keep, _ := saveCurrent(updated)
		if !keep {
			return store.PendingRegistration{}, false
		}
		return saved.Redacted(), true
	}

	reg, ok := st.GetRegistration(botID)
	if !ok {
		return store.PendingRegistration{}, false, nil
	}
	if reg.Status != store.RegStatusPending {
		return reg.Redacted(), true, nil
	}
	if _, exists := st.GetBot(botID); !exists {
		s.stopRegistrationPoller(botID)
		return store.PendingRegistration{}, false, nil
	}

	if err := s.ensureKeyRing(ctx); err != nil {
		s.logf("feishu-bots: registration keyring warning (%s): %v", botID, err)
	}
	if secErr := st.RegistrationSecretError(botID); secErr != "" {
		reg.Status = store.RegStatusFailed
		reg.LastError = "注册凭据解密失败：" + secErr
		reg.DeviceCode = ""
		reg.AppSecret = ""
		saved, keep := saveCurrentRedacted(reg)
		s.stopRegistrationPoller(botID)
		if !keep {
			return store.PendingRegistration{}, false, nil
		}
		return saved, true, nil
	}
	if store.IsSealed(reg.DeviceCode) || store.IsSealed(reg.AppSecret) {
		reg.LastError = "加密密钥尚未就绪，暂无法轮询"
		return reg.Redacted(), true, nil
	}

	// If credentials were already obtained on a prior poll (for example, a restart or
	// transient save failure happened mid-finish), retry finishing without creating another app.
	if reg.AppID != "" && reg.AppSecret != "" {
		done, keep, ferr := s.finishRegistration(ctx, st, reg)
		if !keep {
			return store.PendingRegistration{}, false, nil
		}
		return done.Redacted(), true, ferr
	}

	if !reg.ExpiresAt.IsZero() && !s.now().Before(reg.ExpiresAt) {
		reg.Status = store.RegStatusExpired
		reg.LastError = "飞书授权已过期，请重新发起一键创建。"
		reg.DeviceCode = ""
		reg.AppSecret = ""
		saved, keep := saveCurrentRedacted(reg)
		s.stopRegistrationPoller(botID)
		if !keep {
			return store.PendingRegistration{}, false, nil
		}
		return saved, true, nil
	}

	if strings.TrimSpace(reg.DeviceCode) == "" {
		reg.Status = store.RegStatusFailed
		reg.LastError = "缺少设备码，请重新发起一键创建。"
		saved, keep := saveCurrentRedacted(reg)
		s.stopRegistrationPoller(botID)
		if !keep {
			return store.PendingRegistration{}, false, nil
		}
		return saved, true, nil
	}

	ticket, err := s.getRegistrar().Poll(ctx, reg.Region, reg.DeviceCode)
	if _, still := st.GetRegistration(botID); !still {
		s.stopRegistrationPoller(botID)
		return store.PendingRegistration{}, false, nil
	}
	if _, still := st.GetBot(botID); !still {
		s.stopRegistrationPoller(botID)
		return store.PendingRegistration{}, false, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return reg.Redacted(), true, ctx.Err()
		}
		// Transient network error: keep pending so the next poll retries.
		reg.LastError = "轮询网络异常：" + err.Error()
		saved, keep := saveCurrentRedacted(reg)
		if !keep {
			return store.PendingRegistration{}, false, nil
		}
		return saved, true, nil
	}

	switch ticket.Status {
	case feishu.PollDone:
		reg.AppID = ticket.AppID
		reg.AppSecret = ticket.AppSecret
		if ticket.OwnerOpenID != "" {
			reg.OwnerOpenID = ticket.OwnerOpenID
		}
		if ticket.TenantBrand == "feishu" || ticket.TenantBrand == "lark" {
			reg.Region = ticket.TenantBrand
		}
		reg.LastError = ""
		// Persist obtained credentials (sealed) before applying to BotConfig so a crash
		// or failed write can retry cleanly without creating a duplicate Feishu app.
		saved, keep, serr := saveCurrent(reg)
		if !keep {
			return store.PendingRegistration{}, false, nil
		}
		if serr != nil {
			return reg.Redacted(), true, serr
		}
		reg = saved
		done, keep, ferr := s.finishRegistration(ctx, st, reg)
		if !keep {
			return store.PendingRegistration{}, false, nil
		}
		return done.Redacted(), true, ferr

	case feishu.PollPending:
		// Dual-region auto-correction: if tenant_brand reports the other cloud while still
		// pending (or empty credentials), switch region immediately and keep polling.
		if switchRegistrationRegion(&reg, ticket.TenantBrand) {
			reg.LastError = ""
			saved, keep := saveCurrentRedacted(reg)
			if !keep {
				return store.PendingRegistration{}, false, nil
			}
			return saved, true, nil
		}
		if reg.LastError != "" {
			reg.LastError = ""
			saved, keep := saveCurrentRedacted(reg)
			if !keep {
				return store.PendingRegistration{}, false, nil
			}
			return saved, true, nil
		}
		return reg.Redacted(), true, nil

	case feishu.PollSlowDown:
		if reg.IntervalSec <= 0 {
			reg.IntervalSec = defaultRegInterval
		}
		reg.IntervalSec += slowDownIncrement
		switchRegistrationRegion(&reg, ticket.TenantBrand)
		reg.LastError = ""
		saved, keep := saveCurrentRedacted(reg)
		if !keep {
			return store.PendingRegistration{}, false, nil
		}
		return saved, true, nil

	case feishu.PollExpired:
		reg.Status = store.RegStatusExpired
		reg.LastError = "飞书侧授权码已过期，请重新发起一键创建。"
		reg.DeviceCode = ""
		reg.AppSecret = ""
		saved, keep := saveCurrentRedacted(reg)
		s.stopRegistrationPoller(botID)
		if !keep {
			return store.PendingRegistration{}, false, nil
		}
		return saved, true, nil

	case feishu.PollDenied:
		reg.Status = store.RegStatusDenied
		reg.LastError = "已在飞书端拒绝授权，如需绑定请重新发起。"
		reg.DeviceCode = ""
		reg.AppSecret = ""
		saved, keep := saveCurrentRedacted(reg)
		s.stopRegistrationPoller(botID)
		if !keep {
			return store.PendingRegistration{}, false, nil
		}
		return saved, true, nil

	case feishu.PollInvalid:
		// invalid_grant is strictly terminal and must NOT trigger a region switch.
		reg.Status = store.RegStatusFailed
		reg.LastError = firstNonEmpty(ticket.ErrorDescription, "授权码无效（invalid_grant），请重新发起一键创建。")
		reg.DeviceCode = ""
		reg.AppSecret = ""
		saved, keep := saveCurrentRedacted(reg)
		s.stopRegistrationPoller(botID)
		if !keep {
			return store.PendingRegistration{}, false, nil
		}
		return saved, true, nil

	default:
		// Unrecognized error: if tenant_brand indicates the other cloud, switch region and keep polling.
		if switchRegistrationRegion(&reg, ticket.TenantBrand) {
			reg.LastError = ""
			saved, keep := saveCurrentRedacted(reg)
			if !keep {
				return store.PendingRegistration{}, false, nil
			}
			return saved, true, nil
		}
		reg.Status = store.RegStatusFailed
		reg.LastError = firstNonEmpty(ticket.ErrorDescription, ticket.Error, "飞书返回未知授权状态，请重新发起。")
		reg.DeviceCode = ""
		reg.AppSecret = ""
		saved, keep := saveCurrentRedacted(reg)
		s.stopRegistrationPoller(botID)
		if !keep {
			return store.PendingRegistration{}, false, nil
		}
		return saved, true, nil
	}
}

func switchRegistrationRegion(reg *store.PendingRegistration, tenantBrand string) bool {
	brand := strings.ToLower(strings.TrimSpace(tenantBrand))
	if brand != "feishu" && brand != "lark" {
		return false
	}
	if feishu.NormalizeRegion(reg.Region) == brand {
		return false
	}
	reg.Region = brand
	return true
}

func (s *Service) finishRegistration(ctx context.Context, st *store.Store, reg store.PendingRegistration) (store.PendingRegistration, bool, error) {
	cfg, ok := st.GetBot(reg.BotID)
	if !ok {
		s.stopRegistrationPoller(reg.BotID)
		return store.PendingRegistration{}, false, nil
	}
	prevCfg := cfg
	cfg, err := st.ApplyRegistrationCredentialsFor(reg, feishu.NormalizeRegion(reg.Region))
	if err != nil {
		if errors.Is(err, store.ErrBotNotFound) || errors.Is(err, store.ErrRegistrationStale) {
			s.stopRegistrationPoller(reg.BotID)
			return store.PendingRegistration{}, false, nil
		}
		if errors.Is(err, store.ErrBotAppChanged) {
			reg.Status = store.RegStatusFailed
			reg.LastError = "机器人绑定的飞书应用已变更，请重新发起一键创建。"
			reg.DeviceCode = ""
			reg.AppSecret = ""
			saved, serr := st.SaveRegistrationIfCurrent(reg)
			s.stopRegistrationPoller(reg.BotID)
			if errors.Is(serr, store.ErrRegistrationStale) {
				return store.PendingRegistration{}, false, nil
			}
			if serr != nil {
				return reg.Redacted(), true, nil
			}
			return saved, true, nil
		}
		// Keep reg.Status = pending with sealed AppID/AppSecret intact so next poll retries cleanly.
		reg.LastError = "写入机器人配置失败（将自动重试）：" + err.Error()
		saved, serr := st.SaveRegistrationIfCurrent(reg)
		if errors.Is(serr, store.ErrRegistrationStale) {
			s.stopRegistrationPoller(reg.BotID)
			return store.PendingRegistration{}, false, nil
		}
		if serr != nil {
			return reg.Redacted(), true, err
		}
		return saved, true, err
	}

	if strings.TrimSpace(prevCfg.AppID) != strings.TrimSpace(cfg.AppID) ||
		strings.TrimSpace(prevCfg.AppSecret) != strings.TrimSpace(cfg.AppSecret) ||
		strings.TrimSpace(prevCfg.Domain) != strings.TrimSpace(cfg.Domain) {
		s.stopBotMeetings(reg.BotID)
	}

	// Best-effort AutoConfigure: never blocks saving credentials or starting the WebSocket runner.
	client := s.newFeishuClient(cfg.AppID, cfg.AppSecret, cfg.Domain)
	cfgCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	rep := client.AutoConfigure(cfgCtx, feishu.AutoConfigureOpts{
		BotName:           cfg.Name,
		Region:            cfg.Domain,
		EnableGroupAllMsg: reg.EnableGroupAllMsg,
		EnableMeeting:     reg.EnableMeeting,
		EnableCalendar:    reg.EnableCalendar,
		OwnerOpenID:       cfg.OwnerOpenID,
	})
	cancel()

	// Start the bot's WebSocket long connection immediately.
	s.syncAllRunners()

	// Mark registration completed and clear secret fields from PendingRegistration.
	reg.Status = store.RegStatusCompleted
	reg.LastError = ""
	reg.ConfigureNote = rep.Note
	reg.DeviceCode = ""
	reg.AppSecret = ""
	saved, err := st.SaveRegistrationIfCurrent(reg)
	s.stopRegistrationPoller(reg.BotID)
	if errors.Is(err, store.ErrRegistrationStale) {
		return store.PendingRegistration{}, false, nil
	}
	if err != nil {
		return reg, true, err
	}
	return saved, true, nil
}

// CancelRegistration stops background polling and removes the pending registration for botID.
func (s *Service) CancelRegistration(ctx context.Context, botID string) (bool, error) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return false, errors.New("feishu-bots: store not initialized")
	}
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return false, errors.New("bot_id is required")
	}
	release, err := s.acquireRegGate(ctx, botID)
	if err != nil {
		return false, err
	}
	defer release()

	s.stopRegistrationPoller(botID)
	return st.DeleteRegistration(botID)
}

// resumePendingRegistrations restarts background pollers for all unexpired pending registrations on startup.
func (s *Service) resumePendingRegistrations() {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return
	}
	now := s.now()
	for _, reg := range st.ListRegistrations() {
		if reg.Status != store.RegStatusPending {
			continue
		}
		if reg.AppID == "" && !reg.ExpiresAt.IsZero() && !now.Before(reg.ExpiresAt) {
			reg.Status = store.RegStatusExpired
			reg.LastError = "飞书授权已过期，请重新发起一键创建。"
			reg.DeviceCode = ""
			reg.AppSecret = ""
			_, _ = st.SaveRegistrationIfCurrent(reg)
			continue
		}
		s.startRegistrationPoller(reg.BotID)
	}
}

func (s *Service) startRegistrationPoller(botID string) {
	s.mu.Lock()
	baseCtx := s.ctx
	if baseCtx == nil {
		s.mu.Unlock()
		return
	}
	if prev, ok := s.regPollers[botID]; ok && prev != nil {
		prev.cancel()
	}
	pctx, cancel := context.WithCancel(baseCtx)
	handle := &pollerHandle{cancel: cancel}
	s.regPollers[botID] = handle
	s.mu.Unlock()

	go s.runRegistrationPoller(pctx, botID, handle)
}

func (s *Service) stopRegistrationPoller(botID string) {
	s.mu.Lock()
	if handle, ok := s.regPollers[botID]; ok {
		if handle != nil {
			handle.cancel()
		}
		delete(s.regPollers, botID)
	}
	s.mu.Unlock()
}

func (s *Service) runRegistrationPoller(ctx context.Context, botID string, handle *pollerHandle) {
	defer func() {
		handle.cancel()
		s.mu.Lock()
		if s.regPollers[botID] == handle {
			delete(s.regPollers, botID)
		}
		s.mu.Unlock()
	}()

	for {
		st, _, _ := s.snapshotDeps()
		if st == nil {
			return
		}
		interval := defaultRegInterval
		if reg, ok := st.GetRegistration(botID); ok {
			if reg.Status != store.RegStatusPending {
				return
			}
			if reg.IntervalSec > 0 {
				interval = reg.IntervalSec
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

		reg, ok, err := s.PollRegistrationOnce(ctx, botID)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.logf("feishu-bots: registration poll (%s): %v", botID, err)
			continue
		}
		if !ok || reg.Status != store.RegStatusPending {
			return
		}
	}
}
