package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/meeting"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/proactive"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	tabSettings = "settings"
	tabNew      = "new"
	tabBot      = "bot"

	newModeQuick  = "quick"
	newModeManual = "manual"

	maxViewStringRunes     = 2000
	maxViewKeyBytes        = 128
	maxViewComponents      = 300
	maxRenderedSideBots    = 100
	maxRenderedBotRules    = 100
	maxRenderedPendingRegs = 30
)

type pageState struct {
	Tab     string `json:"tab,omitempty"`      // "settings" | "new" | "bot"
	BotID   string `json:"bot_id,omitempty"`   // active bot when Tab == "bot"
	NewMode string `json:"new_mode,omitempty"` // "quick" | "manual"
	RuleID  string `json:"rule_id,omitempty"`  // optional rule being edited in current bot tab
}

func (st *pageState) clean() {
	st.Tab = strings.TrimSpace(st.Tab)
	st.BotID = strings.TrimSpace(st.BotID)
	st.NewMode = strings.TrimSpace(st.NewMode)
	st.RuleID = strings.TrimSpace(st.RuleID)
	if st.NewMode != newModeManual {
		st.NewMode = newModeQuick
	}
	if st.Tab != tabBot {
		st.BotID = ""
		st.RuleID = ""
	}
}

func decodePageState(r *ext.UIRequest) pageState {
	var st pageState
	if r != nil {
		_ = r.DecodeState(&st)
	}
	st.clean()
	return st
}

func (s *Service) resolvePageState(st pageState, bots []store.BotConfig, regs []store.PendingRegistration) pageState {
	st.clean()
	switch st.Tab {
	case tabSettings, tabNew:
		return st
	case tabBot:
		if st.BotID != "" {
			for _, b := range bots {
				if b.ID == st.BotID {
					if st.RuleID != "" && !botHasRule(b, st.RuleID) {
						st.RuleID = ""
					}
					return st
				}
			}
		}
		// Requested bot no longer exists: fall back cleanly.
		return s.defaultPageState(bots, regs, st.NewMode)
	default:
		return s.defaultPageState(bots, regs, st.NewMode)
	}
}

func (s *Service) defaultPageState(bots []store.BotConfig, regs []store.PendingRegistration, newMode string) pageState {
	if newMode != newModeManual {
		newMode = newModeQuick
	}
	if len(bots) == 0 {
		return pageState{Tab: tabNew, NewMode: newMode}
	}
	// Prefer a bot with an active pending registration so authorization links are immediately visible.
	regByBot := make(map[string]store.PendingRegistration, len(regs))
	for _, r := range regs {
		regByBot[r.BotID] = r
	}
	for _, b := range bots {
		if reg, ok := regByBot[b.ID]; ok && reg.Status == store.RegStatusPending {
			return pageState{Tab: tabBot, BotID: b.ID, NewMode: newMode}
		}
	}
	return pageState{Tab: tabBot, BotID: bots[0].ID, NewMode: newMode}
}

func botHasRule(b store.BotConfig, ruleID string) bool {
	for _, r := range b.Rules {
		if r.ID == ruleID {
			return true
		}
	}
	return false
}

func (s *Service) renderUI(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return nil, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "extension is not initialized"}
	}
	pst := decodePageState(r)
	return s.buildView(pst), nil
}

func (s *Service) actionUI(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if r == nil {
		return nil, &ext.Error{Code: "invalid", Message: "ui request is required"}
	}
	storeRef, _, mgr := s.snapshotDeps()
	if storeRef == nil {
		return nil, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "extension is not initialized"}
	}
	st := decodePageState(r)

	switch r.Action {
	case "select_tab":
		nextTab := strings.TrimSpace(r.Values["tab"])
		switch nextTab {
		case tabSettings:
			st = pageState{Tab: tabSettings, NewMode: st.NewMode}
		case tabNew:
			mode := strings.TrimSpace(r.Values["new_mode"])
			if mode == "" {
				mode = st.NewMode
			}
			st = pageState{Tab: tabNew, NewMode: mode}
		case tabBot:
			botID := strings.TrimSpace(r.Values["bot_id"])
			st = pageState{Tab: tabBot, BotID: botID, NewMode: st.NewMode}
		}
		return &wire.ActionResult{View: s.buildView(st)}, nil

	case "select_new_mode":
		mode := strings.TrimSpace(r.Values["new_mode"])
		if mode != newModeManual {
			mode = newModeQuick
		}
		st = pageState{Tab: tabNew, NewMode: mode}
		return &wire.ActionResult{View: s.buildView(st)}, nil

	case "save_settings":
		cur := storeRef.GetSettings()
		if v := strings.TrimSpace(r.Values["default_domain"]); v != "" {
			cur.DefaultDomain = feishu.NormalizeRegion(v)
		}
		if v, ok := r.Values["default_owner_open_id"]; ok {
			cur.DefaultOwnerOpenID = strings.TrimSpace(v)
		}
		if v := strings.TrimSpace(r.Values["default_route_mode"]); v != "" {
			cur.DefaultRouteMode = v
		}
		if v := strings.TrimSpace(r.Values["default_permit_mode"]); v != "" {
			cur.DefaultPermitMode = v
		}
		if v, ok := r.Values["default_space"]; ok {
			cur.DefaultSpace = strings.TrimSpace(v)
		}
		if v, ok := r.Values["default_launcher"]; ok {
			cur.DefaultLauncher = strings.TrimSpace(v)
		}
		if v, ok := r.Values["default_machine_id"]; ok {
			cur.DefaultMachineID = strings.TrimSpace(v)
		}
		if v, ok := r.Values["default_shadow"]; ok {
			cur.DefaultShadow = parseBoolFlag(v)
		}
		if v, ok := r.Values["default_meeting_auto_join"]; ok {
			cur.DefaultMeetingAutoJoin = parseBoolFlag(v)
		}
		if v, ok := r.Values["default_meeting_accept_invites"]; ok {
			cur.DefaultMeetingAcceptInvites = parseBoolFlag(v)
		}
		if v, ok := r.Values["default_meeting_title_keywords"]; ok {
			cur.DefaultMeetingTitleKeywords = splitCSV(v)
		}
		if v, ok := r.Values["default_meeting_exclude_keywords"]; ok {
			cur.DefaultMeetingExcludeKeywords = splitCSV(v)
		}
		if _, err := storeRef.SaveSettings(cur); err != nil {
			return &wire.ActionResult{Toast: "保存插件设置失败：" + err.Error(), View: s.buildView(pageState{Tab: tabSettings, NewMode: st.NewMode})}, nil
		}
		return &wire.ActionResult{
			Toast: "已保存插件全局默认设置",
			View:  s.buildView(pageState{Tab: tabSettings, NewMode: st.NewMode}),
		}, nil

	case "quick_create_bot":
		botID := strings.TrimSpace(r.Values["quick_bot_id"])
		if botID == "" {
			return &wire.ActionResult{Toast: "请填写 Bot ID", View: s.buildView(pageState{Tab: tabNew, NewMode: newModeQuick})}, nil
		}
		cfg, exists := storeRef.GetBot(botID)
		if !exists {
			cfg = storeRef.GetSettings().NewBotConfig(botID, false)
		}
		if v := strings.TrimSpace(r.Values["quick_name"]); v != "" {
			cfg.Name = v
		}
		if v, ok := r.Values["quick_system_prompt"]; ok {
			cfg.SystemPrompt = v
		}
		if v := strings.TrimSpace(r.Values["quick_domain"]); v != "" {
			cfg.Domain = feishu.NormalizeRegion(v)
		}
		if v := strings.TrimSpace(r.Values["quick_route_mode"]); v != "" {
			cfg.RouteMode = v
		}
		if v := strings.TrimSpace(r.Values["quick_permit_mode"]); v != "" {
			cfg.PermitMode = v
		}
		if v, ok := r.Values["quick_owner_open_id"]; ok && strings.TrimSpace(v) != "" {
			cfg.OwnerOpenID = strings.TrimSpace(v)
		}
		if v, ok := r.Values["quick_space"]; ok && strings.TrimSpace(v) != "" {
			cfg.Space = strings.TrimSpace(v)
		}
		if v, ok := r.Values["quick_launcher"]; ok && strings.TrimSpace(v) != "" {
			cfg.Launcher = strings.TrimSpace(v)
		}
		if v, ok := r.Values["quick_machine_id"]; ok && strings.TrimSpace(v) != "" {
			cfg.MachineID = strings.TrimSpace(v)
		}
		if v, ok := r.Values["quick_default_shadow"]; ok && strings.TrimSpace(v) != "" {
			cfg.DefaultShadow = parseBoolFlag(v)
		}
		if v, ok := r.Values["quick_meeting_auto_join"]; ok && strings.TrimSpace(v) != "" {
			cfg.Meeting.AutoJoin = parseBoolFlag(v)
		}
		if v, ok := r.Values["quick_meeting_accept_invites"]; ok && strings.TrimSpace(v) != "" {
			cfg.Meeting.AcceptInvites = parseBoolFlag(v)
		}
		if v, ok := r.Values["quick_meeting_keywords"]; ok {
			trimmed := strings.TrimSpace(v)
			if trimmed != "" {
				cfg.Meeting.TitleKeywords = splitCSV(trimmed)
			} else if !exists {
				cfg.Meeting.TitleKeywords = nil
			}
		}
		enableGroupAll := parseBoolFlag(r.Values["quick_enable_group_all_msg"])
		enableMeeting := parseBoolFlag(r.Values["quick_enable_meeting"]) || cfg.Meeting.AutoJoin || cfg.Meeting.AcceptInvites
		enableCalendar := parseBoolFlag(r.Values["quick_enable_calendar"])
		if enableMeeting {
			if _, explicit := r.Values["quick_meeting_accept_invites"]; !explicit {
				cfg.Meeting.AcceptInvites = true
			}
		}

		saved, err := storeRef.UpsertBot(cfg)
		if err != nil {
			return &wire.ActionResult{Toast: "保存机器人草稿失败：" + err.Error(), View: s.buildView(pageState{Tab: tabNew, NewMode: newModeQuick})}, nil
		}
		nextState := pageState{Tab: tabBot, BotID: saved.ID, NewMode: st.NewMode}
		reg, err := s.StartRegistration(ctx, RegisterStartOpts{
			BotID:             saved.ID,
			Region:            saved.Domain,
			AppID:             saved.AppID,
			EnableGroupAllMsg: enableGroupAll,
			EnableMeeting:     enableMeeting,
			EnableCalendar:    enableCalendar,
		})
		if err != nil {
			return &wire.ActionResult{Toast: "发起飞书一键创建失败：" + err.Error(), View: s.buildView(nextState)}, nil
		}
		return &wire.ActionResult{
			Toast: fmt.Sprintf("已为「%s」生成飞书授权链接，请打开链接完成确认（后台自动轮询上线）", saved.Name),
			View:  s.buildView(nextState),
		}, nilWithUnused(reg)

	case "start_register_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		if botID == "" {
			botID = st.BotID
		}
		cfg, ok := storeRef.GetBot(botID)
		if !ok {
			return &wire.ActionResult{Toast: "未找到机器人 " + botID, View: s.buildView(st)}, nil
		}
		nextState := pageState{Tab: tabBot, BotID: cfg.ID, NewMode: st.NewMode}
		enableGroupAll := parseBoolFlag(r.Values["enable_group_all_msg"])
		if !enableGroupAll && len(cfg.Rules) > 0 {
			enableGroupAll = true
		}
		enableMeeting := parseBoolFlag(r.Values["enable_meeting"]) || cfg.Meeting.AutoJoin || cfg.Meeting.AcceptInvites || cfg.Meeting.QAEnabled
		enableCalendar := parseBoolFlag(r.Values["enable_calendar"])
		if _, err := s.StartRegistration(ctx, RegisterStartOpts{
			BotID:             cfg.ID,
			Region:            cfg.Domain,
			AppID:             cfg.AppID,
			EnableGroupAllMsg: enableGroupAll,
			EnableMeeting:     enableMeeting,
			EnableCalendar:    enableCalendar,
		}); err != nil {
			return &wire.ActionResult{Toast: "发起飞书扫码绑定失败：" + err.Error(), View: s.buildView(nextState)}, nil
		}
		return &wire.ActionResult{
			Toast: fmt.Sprintf("已为「%s」生成飞书授权链接，点击上方链接完成授权即可自动上线", cfg.Name),
			View:  s.buildView(nextState),
		}, nil

	case "check_register_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		if botID == "" {
			botID = st.BotID
		}
		nextState := st
		if botID != "" {
			nextState = pageState{Tab: tabBot, BotID: botID, NewMode: st.NewMode}
		}
		reg, ok, err := s.PollRegistrationOnce(ctx, botID)
		if err != nil {
			return &wire.ActionResult{Toast: "检查授权状态失败：" + err.Error(), View: s.buildView(nextState)}, nil
		}
		if !ok {
			return &wire.ActionResult{Toast: "没有正在进行的授权任务", View: s.buildView(nextState)}, nil
		}
		switch reg.Status {
		case store.RegStatusCompleted:
			return &wire.ActionResult{Toast: fmt.Sprintf("授权完成！应用 %s 已绑定并启动连接", reg.AppID), View: s.buildView(nextState)}, nil
		case store.RegStatusPending:
			return &wire.ActionResult{Toast: "仍在等待飞书端确认授权，后台会持续自动检查", View: s.buildView(nextState)}, nil
		default:
			return &wire.ActionResult{Toast: "授权未完成：" + firstNonEmpty(reg.LastError, reg.Status), View: s.buildView(nextState)}, nil
		}

	case "cancel_register_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		if botID == "" {
			botID = st.BotID
		}
		nextState := st
		if botID != "" {
			nextState = pageState{Tab: tabBot, BotID: botID, NewMode: st.NewMode}
		}
		removed, err := s.CancelRegistration(ctx, botID)
		if err != nil {
			return &wire.ActionResult{Toast: "取消创建失败：" + err.Error(), View: s.buildView(nextState)}, nil
		}
		if !removed {
			return &wire.ActionResult{Toast: "未找到待授权任务", View: s.buildView(nextState)}, nil
		}
		return &wire.ActionResult{Toast: "已取消机器人 " + botID + " 的飞书授权任务", View: s.buildView(nextState)}, nil

	case "save_bot":
		return s.handleSaveBot(ctx, r, st)

	case "save_bot_meeting":
		return s.handleSaveBotMeeting(ctx, r, st)

	case "toggle_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		if botID == "" {
			botID = st.BotID
		}
		cfg, ok := storeRef.GetBot(botID)
		if !ok {
			return &wire.ActionResult{Toast: "未找到机器人", View: s.buildView(st)}, nil
		}
		cfg.Enabled = !cfg.Enabled
		if _, err := storeRef.UpsertBot(cfg); err != nil {
			return &wire.ActionResult{Toast: "切换失败：" + err.Error(), View: s.buildView(st)}, nil
		}
		if !cfg.Enabled {
			s.stopBotMeetings(cfg.ID)
		}
		s.syncAllRunners()
		nextState := pageState{Tab: tabBot, BotID: cfg.ID, NewMode: st.NewMode, RuleID: st.RuleID}
		actionLabel := "已启用"
		if !cfg.Enabled {
			actionLabel = "已停用"
		}
		return &wire.ActionResult{Toast: fmt.Sprintf("%s机器人「%s」", actionLabel, cfg.Name), View: s.buildView(nextState)}, nil

	case "toggle_meeting_auto_join":
		botID := firstNonEmpty(strings.TrimSpace(r.Values["bot_id"]), st.BotID)
		cfg, ok := storeRef.GetBot(botID)
		if !ok {
			return &wire.ActionResult{Toast: "未找到机器人 " + botID, View: s.buildView(st)}, nil
		}
		cfg.Meeting.AutoJoin = !cfg.Meeting.AutoJoin
		if cfg.Meeting.AutoJoin && !cfg.Meeting.AcceptInvites {
			cfg.Meeting.AcceptInvites = true
		}
		saved, err := storeRef.UpsertBot(cfg)
		if err != nil {
			return &wire.ActionResult{Toast: "切换自动入会失败：" + err.Error(), View: s.buildView(st)}, nil
		}
		s.syncAllRunners()
		nextState := pageState{Tab: tabBot, BotID: saved.ID, NewMode: st.NewMode, RuleID: st.RuleID}
		if saved.Meeting.AutoJoin {
			if !saved.Meeting.HasCalendarAuth() {
				return &wire.ActionResult{
					Toast: fmt.Sprintf("已为「%s」开启自动入会与自动接受会议邀请。请先点击「一键开通飞书会议能力 (tp=vc)」确认开通；支持由外部触发器或可选的飞书日历授权按规则自动入会。", saved.Name),
					View:  s.buildView(nextState),
				}, nil
			}
			return &wire.ActionResult{
				Toast: fmt.Sprintf("已为「%s」开启自动入会与自动接受会议邀请", saved.Name),
				View:  s.buildView(nextState),
			}, nil
		}
		return &wire.ActionResult{
			Toast: fmt.Sprintf("已为「%s」关闭自动入会（如需同时拒接会议邀请，可在下方会议配置中关闭）", saved.Name),
			View:  s.buildView(nextState),
		}, nil

	case "start_calendar_auth":
		botID := firstNonEmpty(strings.TrimSpace(r.Values["bot_id"]), st.BotID)
		cfg, ok := storeRef.GetBot(botID)
		if !ok {
			return &wire.ActionResult{Toast: "未找到机器人 " + botID, View: s.buildView(st)}, nil
		}
		nextState := pageState{Tab: tabBot, BotID: cfg.ID, NewMode: st.NewMode, RuleID: st.RuleID}
		if strings.TrimSpace(cfg.AppID) == "" || strings.TrimSpace(cfg.AppSecret) == "" {
			return &wire.ActionResult{
				Toast: "请先完成该机器人的飞书应用绑定（App ID 与 App Secret），再一键授权飞书日历。",
				View:  s.buildView(nextState),
			}, nil
		}
		if _, err := s.StartCalendarAuth(ctx, cfg.ID); err != nil {
			return &wire.ActionResult{
				Toast: "发起飞书日历一键授权失败：" + err.Error(),
				View:  s.buildView(nextState),
			}, nil
		}
		return &wire.ActionResult{
			Toast: fmt.Sprintf("已为「%s」生成飞书日历授权链接，请打开链接扫码确认（后台自动轮询并保存加密令牌）", cfg.Name),
			View:  s.buildView(nextState),
		}, nil

	case "check_calendar_auth":
		botID := firstNonEmpty(strings.TrimSpace(r.Values["bot_id"]), st.BotID)
		nextState := st
		if botID != "" {
			nextState = pageState{Tab: tabBot, BotID: botID, NewMode: st.NewMode, RuleID: st.RuleID}
		}
		auth, ok, err := s.PollCalendarAuthOnce(ctx, botID)
		if err != nil {
			return &wire.ActionResult{Toast: "检查日历授权失败：" + err.Error(), View: s.buildView(nextState)}, nil
		}
		if !ok {
			return &wire.ActionResult{Toast: "没有正在进行的飞书日历授权任务", View: s.buildView(nextState)}, nil
		}
		switch auth.Status {
		case store.CalAuthStatusCompleted:
			return &wire.ActionResult{Toast: "飞书日历授权成功！已加密保存令牌并支持自动刷新", View: s.buildView(nextState)}, nil
		case store.CalAuthStatusPending:
			return &wire.ActionResult{Toast: "仍在等待飞书端确认日历授权，后台会持续自动检查", View: s.buildView(nextState)}, nil
		default:
			return &wire.ActionResult{Toast: "日历授权未完成：" + firstNonEmpty(auth.LastError, auth.Status), View: s.buildView(nextState)}, nil
		}

	case "cancel_calendar_auth":
		botID := firstNonEmpty(strings.TrimSpace(r.Values["bot_id"]), st.BotID)
		nextState := st
		if botID != "" {
			nextState = pageState{Tab: tabBot, BotID: botID, NewMode: st.NewMode, RuleID: st.RuleID}
		}
		removed, err := s.CancelCalendarAuth(ctx, botID)
		if err != nil {
			return &wire.ActionResult{Toast: "取消日历授权失败：" + err.Error(), View: s.buildView(nextState)}, nil
		}
		if !removed {
			return &wire.ActionResult{Toast: "未找到待处理的日历授权任务", View: s.buildView(nextState)}, nil
		}
		return &wire.ActionResult{Toast: "已取消飞书日历授权任务", View: s.buildView(nextState)}, nil

	case "clear_calendar_auth":
		botID := firstNonEmpty(strings.TrimSpace(r.Values["bot_id"]), st.BotID)
		nextState := st
		if botID != "" {
			nextState = pageState{Tab: tabBot, BotID: botID, NewMode: st.NewMode, RuleID: st.RuleID}
		}
		if err := s.ClearCalendarAuth(ctx, botID); err != nil {
			return &wire.ActionResult{Toast: "清除日历授权失败：" + err.Error(), View: s.buildView(nextState)}, nil
		}
		return &wire.ActionResult{Toast: "已清除该机器人保存的飞书日历授权令牌", View: s.buildView(nextState)}, nil

	case "delete_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		if botID == "" {
			botID = st.BotID
		}
		s.stopRegistrationPoller(botID)
		s.stopCalAuthPoller(botID)
		s.stopBotMeetings(botID)
		deleted, err := storeRef.DeleteBot(botID)
		if err != nil {
			return &wire.ActionResult{Toast: "删除失败：" + err.Error(), View: s.buildView(st)}, nil
		}
		if !deleted {
			return &wire.ActionResult{Toast: "未找到机器人 " + botID, View: s.buildView(st)}, nil
		}
		s.syncAllRunners()
		// Choose the next remaining bot or fall back to plugin settings.
		nextState := st
		if st.Tab == "" || (st.Tab == tabBot && st.BotID == botID) {
			remaining := storeRef.ListBots()
			if len(remaining) > 0 {
				nextState = pageState{Tab: tabBot, BotID: remaining[0].ID, NewMode: st.NewMode}
			} else {
				nextState = pageState{Tab: tabSettings, NewMode: st.NewMode}
			}
		}
		return &wire.ActionResult{Toast: "已删除机器人 " + botID, View: s.buildView(nextState)}, nil

	case "edit_rule":
		botID := firstNonEmpty(strings.TrimSpace(r.Values["bot_id"]), st.BotID)
		ruleID := strings.TrimSpace(r.Values["rule_id"])
		nextState := pageState{Tab: tabBot, BotID: botID, NewMode: st.NewMode, RuleID: ruleID}
		return &wire.ActionResult{View: s.buildView(nextState)}, nil

	case "save_rule":
		return s.handleSaveRule(r, st)

	case "toggle_rule":
		botID := firstNonEmpty(strings.TrimSpace(r.Values["bot_id"]), st.BotID)
		ruleID := strings.TrimSpace(r.Values["rule_id"])
		cfg, ok := storeRef.GetBot(botID)
		if !ok {
			return &wire.ActionResult{Toast: "未找到机器人 " + botID, View: s.buildView(st)}, nil
		}
		var target *store.TriggerRule
		for i := range cfg.Rules {
			if cfg.Rules[i].ID == ruleID {
				cp := cfg.Rules[i]
				cp.Enabled = !cp.Enabled
				target = &cp
				break
			}
		}
		if target == nil {
			return &wire.ActionResult{Toast: "未找到规则 " + ruleID, View: s.buildView(pageState{Tab: tabBot, BotID: botID, NewMode: st.NewMode})}, nil
		}
		if _, err := storeRef.UpsertRule(botID, *target, false); err != nil {
			return &wire.ActionResult{Toast: "切换规则失败：" + err.Error(), View: s.buildView(pageState{Tab: tabBot, BotID: botID, NewMode: st.NewMode})}, nil
		}
		s.syncAllRunners()
		label := "已启用规则 "
		if !target.Enabled {
			label = "已停用规则 "
		}
		return &wire.ActionResult{
			Toast: label + target.ID,
			View:  s.buildView(pageState{Tab: tabBot, BotID: botID, NewMode: st.NewMode, RuleID: st.RuleID}),
		}, nil

	case "delete_rule":
		botID := firstNonEmpty(strings.TrimSpace(r.Values["bot_id"]), st.BotID)
		ruleID := strings.TrimSpace(r.Values["rule_id"])
		if botID == "" || ruleID == "" {
			return &wire.ActionResult{Toast: "缺少机器人或规则 ID", View: s.buildView(st)}, nil
		}
		if _, err := storeRef.UpsertRule(botID, store.TriggerRule{ID: ruleID}, true); err != nil {
			return &wire.ActionResult{Toast: "删除规则失败：" + err.Error(), View: s.buildView(pageState{Tab: tabBot, BotID: botID, NewMode: st.NewMode})}, nil
		}
		s.syncAllRunners()
		nextRuleID := st.RuleID
		if nextRuleID == ruleID {
			nextRuleID = ""
		}
		return &wire.ActionResult{
			Toast: "已删除规则 " + ruleID,
			View:  s.buildView(pageState{Tab: tabBot, BotID: botID, NewMode: st.NewMode, RuleID: nextRuleID}),
		}, nil

	case "scan_meetings":
		if mgr == nil {
			return &wire.ActionResult{Toast: "会议管理器尚未就绪", View: s.buildView(st)}, nil
		}
		sum := mgr.ScanAutoJoinWithSummary(ctx, storeRef.ListBots(), s.clientFor)
		return &wire.ActionResult{Toast: formatScanMeetingsToast(sum), View: s.buildView(st)}, nil

	case "leave_meeting":
		if mgr == nil {
			return &wire.ActionResult{Toast: "会议管理器尚未就绪", View: s.buildView(st)}, nil
		}
		botID := firstNonEmpty(strings.TrimSpace(r.Values["bot_id"]), st.BotID)
		meetingID := strings.TrimSpace(r.Values["meeting_id"])
		if botID == "" {
			return &wire.ActionResult{Toast: "缺少机器人 ID，无法退出会议", View: s.buildView(st)}, nil
		}
		if meetingID == "" {
			return &wire.ActionResult{Toast: "缺少会议 ID，无法精确退出会议", View: s.buildView(st)}, nil
		}
		if err := mgr.Leave(ctx, botID, meetingID); err != nil {
			return &wire.ActionResult{Toast: "退出会议失败：" + err.Error(), View: s.buildView(st)}, nil
		}
		return &wire.ActionResult{Toast: fmt.Sprintf("已请求机器人 %s 退出会议 %s", botID, meetingID), View: s.buildView(st)}, nil
	}

	return &wire.ActionResult{View: s.buildView(st)}, nil
}

func (s *Service) handleSaveBot(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.ActionResult, error) {
	storeRef, _, _ := s.snapshotDeps()
	if storeRef == nil {
		return nil, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "extension is not initialized"}
	}
	botID := strings.TrimSpace(r.Values["bot_id"])
	if botID == "" && st.Tab == tabBot {
		botID = st.BotID
	}
	if botID == "" {
		return &wire.ActionResult{Toast: "请填写 Bot ID", View: s.buildView(st)}, nil
	}
	oldCfg, exists := storeRef.GetBot(botID)
	cfg := oldCfg
	if !exists {
		cfg = storeRef.GetSettings().NewBotConfig(botID, true)
	}
	if v := strings.TrimSpace(r.Values["name"]); v != "" {
		cfg.Name = v
	}
	if v := strings.TrimSpace(r.Values["domain"]); v != "" {
		cfg.Domain = feishu.NormalizeRegion(v)
	}
	if v, ok := r.Values["app_id"]; ok {
		if trimmed := strings.TrimSpace(v); trimmed != "" || exists {
			cfg.AppID = trimmed
		}
	}
	if v := strings.TrimSpace(r.Values["app_secret"]); v != "" {
		cfg.AppSecret = v
	}
	if v, ok := r.Values["owner_open_id"]; ok {
		if trimmed := strings.TrimSpace(v); trimmed != "" || exists {
			cfg.OwnerOpenID = trimmed
		}
	}
	if v, ok := r.Values["system_prompt"]; ok {
		if v != "" || utf8.RuneCountInString(cfg.SystemPrompt) <= maxViewStringRunes {
			cfg.SystemPrompt = v
		}
	}
	if v := strings.TrimSpace(r.Values["route_mode"]); v != "" {
		cfg.RouteMode = v
	}
	if v := strings.TrimSpace(r.Values["permit_mode"]); v != "" {
		cfg.PermitMode = v
	}
	if v, ok := r.Values["default_shadow"]; ok && strings.TrimSpace(v) != "" {
		cfg.DefaultShadow = parseBoolFlag(v)
	}
	if v, ok := r.Values["space"]; ok {
		if trimmed := strings.TrimSpace(v); trimmed != "" || exists {
			cfg.Space = trimmed
		}
	}
	if v, ok := r.Values["launcher"]; ok {
		if trimmed := strings.TrimSpace(v); trimmed != "" || exists {
			cfg.Launcher = trimmed
		}
	}
	if v, ok := r.Values["machine_id"]; ok {
		if trimmed := strings.TrimSpace(v); trimmed != "" || exists {
			cfg.MachineID = trimmed
		}
	}

	if err := applyMeetingValues(&cfg.Meeting, r.Values, exists, st.Tab == tabBot); err != nil {
		return &wire.ActionResult{Toast: "保存失败：" + err.Error(), View: s.buildView(st)}, nil
	}
	if (cfg.AppSecret != "" || cfg.Meeting.CalendarUserToken != "") && !storeRef.HasKeyRing() {
		_ = s.ensureKeyRing(ctx)
	}
	saved, err := storeRef.UpsertBot(cfg)
	if err != nil {
		return &wire.ActionResult{Toast: "保存失败：" + err.Error(), View: s.buildView(st)}, nil
	}
	if exists && (strings.TrimSpace(oldCfg.AppID) != strings.TrimSpace(saved.AppID) ||
		strings.TrimSpace(oldCfg.AppSecret) != strings.TrimSpace(saved.AppSecret) ||
		strings.TrimSpace(oldCfg.Domain) != strings.TrimSpace(saved.Domain)) {
		s.stopBotMeetings(saved.ID)
	}
	s.syncAllRunners()
	nextState := pageState{Tab: tabBot, BotID: saved.ID, NewMode: st.NewMode, RuleID: st.RuleID}
	return &wire.ActionResult{Toast: "已保存机器人 " + saved.Name, View: s.buildView(nextState)}, nil
}

func (s *Service) handleSaveBotMeeting(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.ActionResult, error) {
	storeRef, _, _ := s.snapshotDeps()
	if storeRef == nil {
		return nil, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "extension is not initialized"}
	}
	botID := firstNonEmpty(strings.TrimSpace(r.Values["bot_id"]), st.BotID)
	cfg, ok := storeRef.GetBot(botID)
	if !ok {
		return &wire.ActionResult{Toast: "未找到机器人 " + botID, View: s.buildView(st)}, nil
	}
	nextState := pageState{Tab: tabBot, BotID: cfg.ID, NewMode: st.NewMode, RuleID: st.RuleID}
	if err := applyMeetingValues(&cfg.Meeting, r.Values, true, true); err != nil {
		return &wire.ActionResult{Toast: "保存会议配置失败：" + err.Error(), View: s.buildView(nextState)}, nil
	}
	if cfg.Meeting.CalendarUserToken != "" && !storeRef.HasKeyRing() {
		_ = s.ensureKeyRing(ctx)
	}
	saved, err := storeRef.UpsertBot(cfg)
	if err != nil {
		return &wire.ActionResult{Toast: "保存会议配置失败：" + err.Error(), View: s.buildView(nextState)}, nil
	}
	s.syncAllRunners()
	return &wire.ActionResult{Toast: "已保存「" + saved.Name + "」的飞书会议配置", View: s.buildView(nextState)}, nil
}

// applyMeetingValues updates m from submitted UI values.
// When explicitForm is true (dedicated meeting form on a bot tab), present empty fields clear their values
// (except secret calendar_user_token, which stays preserved when empty). When explicitForm is false
// (backward-compatible save_bot calls), omitted or empty optional meeting fields keep prior behavior.
func applyMeetingValues(m *store.MeetingConfig, values map[string]string, exists bool, explicitForm bool) error {
	if v := strings.TrimSpace(values["meeting_calendar_user_token"]); v != "" {
		m.CalendarUserToken = v
		m.CalendarRefreshToken = ""
		m.CalendarTokenExpiresAt = time.Time{}
		m.CalendarAuthError = ""
	}
	if v, ok := values["meeting_auto_join"]; ok && strings.TrimSpace(v) != "" {
		m.AutoJoin = parseBoolFlag(v)
	}
	if v, ok := values["meeting_accept_invites"]; ok && strings.TrimSpace(v) != "" {
		m.AcceptInvites = parseBoolFlag(v)
	}
	if v, ok := values["meeting_keywords"]; ok {
		trimmed := strings.TrimSpace(v)
		if trimmed != "" {
			m.TitleKeywords = splitCSV(trimmed)
			if !explicitForm {
				if _, hasAuto := values["meeting_auto_join"]; !hasAuto {
					m.AutoJoin = true
				}
				if _, hasAccept := values["meeting_accept_invites"]; !hasAccept {
					m.AcceptInvites = true
				}
			}
		} else if (explicitForm || !exists) && utf8.RuneCountInString(strings.Join(m.TitleKeywords, ", ")) <= maxViewStringRunes {
			m.TitleKeywords = nil
		}
	}
	if v, ok := values["meeting_exclude_keywords"]; ok {
		trimmed := strings.TrimSpace(v)
		if trimmed != "" {
			m.ExcludeKeywords = splitCSV(trimmed)
		} else if (explicitForm || !exists) && utf8.RuneCountInString(strings.Join(m.ExcludeKeywords, ", ")) <= maxViewStringRunes {
			m.ExcludeKeywords = nil
		}
	}
	if v, ok := values["meeting_greeting"]; ok {
		if explicitForm || strings.TrimSpace(v) != "" {
			m.Greeting = strings.TrimSpace(v)
		}
	}
	if v, ok := values["meeting_summary_prompt"]; ok {
		trimmed := strings.TrimSpace(v)
		if trimmed != "" {
			m.SummaryPrompt = trimmed
		} else if explicitForm && utf8.RuneCountInString(m.SummaryPrompt) <= maxViewStringRunes {
			m.SummaryPrompt = ""
		}
	}
	if v, ok := values["meeting_qa_enabled"]; ok && strings.TrimSpace(v) != "" {
		m.QAEnabled = parseBoolFlag(v)
	}
	if v, ok := values["meeting_wake_keywords"]; ok {
		trimmed := strings.TrimSpace(v)
		if trimmed != "" {
			m.WakeKeywords = splitCSV(trimmed)
		} else if (explicitForm || !exists) && utf8.RuneCountInString(strings.Join(m.WakeKeywords, ", ")) <= maxViewStringRunes {
			m.WakeKeywords = nil
		}
	}
	if v, ok := values["meeting_qa_cooldown_sec"]; ok {
		trimmed := strings.TrimSpace(v)
		if trimmed != "" {
			sec, err := strconv.Atoi(trimmed)
			if err != nil {
				return fmt.Errorf("会中问答冷却秒数必须为整数")
			}
			m.QACooldownSec = sec
		} else if explicitForm {
			m.QACooldownSec = 0
		}
	}
	if v, ok := values["meeting_space"]; ok {
		if explicitForm || strings.TrimSpace(v) != "" {
			m.Space = strings.TrimSpace(v)
		}
	}
	if v, ok := values["meeting_launcher"]; ok {
		if explicitForm || strings.TrimSpace(v) != "" {
			m.Launcher = strings.TrimSpace(v)
		}
	}
	if v, ok := values["meeting_model"]; ok {
		if explicitForm || strings.TrimSpace(v) != "" {
			m.Model = strings.TrimSpace(v)
		}
	}
	if v, ok := values["meeting_effort"]; ok && strings.TrimSpace(v) != "" {
		if strings.EqualFold(strings.TrimSpace(v), "default") {
			m.Effort = ""
		} else {
			m.Effort = strings.TrimSpace(v)
		}
	}
	if v, ok := values["meeting_ack_reaction"]; ok {
		trimmed := strings.TrimSpace(v)
		if explicitForm || trimmed != "" || !exists {
			m.AckReaction = trimmed
		}
	}
	return nil
}

func (s *Service) handleSaveRule(r *ext.UIRequest, st pageState) (*wire.ActionResult, error) {
	storeRef, _, _ := s.snapshotDeps()
	if storeRef == nil {
		return nil, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "extension is not initialized"}
	}
	botID := firstNonEmpty(strings.TrimSpace(r.Values["bot_id"]), st.BotID)
	cfg, ok := storeRef.GetBot(botID)
	if !ok {
		return &wire.ActionResult{Toast: "未找到机器人 " + botID, View: s.buildView(st)}, nil
	}
	nextState := pageState{Tab: tabBot, BotID: cfg.ID, NewMode: st.NewMode, RuleID: st.RuleID}

	ruleID := strings.TrimSpace(r.Values["rule_id"])
	if ruleID == "" {
		return &wire.ActionResult{Toast: "请填写规则 ID", View: s.buildView(nextState)}, nil
	}
	cooldown := 0
	if raw := strings.TrimSpace(r.Values["rule_cooldown_sec"]); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 86400 {
			return &wire.ActionResult{Toast: "保存规则失败：冷却秒数必须为 0~86400 的整数", View: s.buildView(nextState)}, nil
		}
		cooldown = n
	}
	enabled := true
	if v, exists := r.Values["rule_enabled"]; exists && strings.TrimSpace(v) != "" {
		enabled = parseBoolFlag(v)
	}
	rulePrompt := r.Values["rule_prompt"]
	if rulePrompt == "" {
		for _, existingRule := range cfg.Rules {
			if existingRule.ID == ruleID && utf8.RuneCountInString(existingRule.Prompt) > maxViewStringRunes {
				rulePrompt = existingRule.Prompt
				break
			}
		}
	}
	rule := store.TriggerRule{
		ID:                 ruleID,
		Name:               strings.TrimSpace(r.Values["rule_name"]),
		ChatID:             strings.TrimSpace(r.Values["rule_chat_id"]),
		ChatNamePattern:    strings.TrimSpace(r.Values["rule_chat_name_pattern"]),
		ChatExcludePattern: strings.TrimSpace(r.Values["rule_chat_exclude_pattern"]),
		Pattern:            strings.TrimSpace(r.Values["rule_pattern"]),
		Prompt:             rulePrompt,
		Mode:               strings.TrimSpace(r.Values["rule_mode"]),
		Enabled:            enabled,
		TriggerOnJoin:      parseBoolFlag(r.Values["rule_trigger_on_join"]),
		IncludeBots:        parseBoolFlag(r.Values["rule_include_bots"]),
		CooldownSec:        cooldown,
	}
	if rule.ChatID == "" {
		rule.ChatID = store.WildcardChatID
	}
	if _, err := storeRef.UpsertRule(cfg.ID, rule, false); err != nil {
		return &wire.ActionResult{Toast: "保存规则失败：" + err.Error(), View: s.buildView(nextState)}, nil
	}
	s.syncAllRunners()
	nextState.RuleID = ""
	return &wire.ActionResult{
		Toast: fmt.Sprintf("已保存规则「%s」", firstNonEmpty(rule.Name, rule.ID)),
		View:  s.buildView(nextState),
	}, nil
}

func nilWithUnused(_ store.PendingRegistration) error { return nil }

func parseBoolFlag(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes", "on":
		return true
	default:
		return false
	}
}

func boolStr(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (s *Service) botStatus(storeRef *store.Store, b store.BotConfig, reg store.PendingRegistration, hasReg bool) (string, string) {
	missingCreds := strings.TrimSpace(b.AppID) == "" || strings.TrimSpace(b.AppSecret) == ""
	if storeRef != nil {
		if secErr := storeRef.BotSecretError(b.ID); secErr != "" {
			return "密钥错误", wire.ToneDanger
		}
	}
	if store.IsSealed(b.AppSecret) || store.IsSealed(b.Meeting.CalendarUserToken) || store.IsSealed(b.Meeting.CalendarRefreshToken) {
		return "凭据已锁定", wire.ToneDanger
	}
	if hasReg && reg.Status == store.RegStatusPending {
		return "等待授权", wire.ToneCaution
	}
	if missingCreds {
		return "待绑定", wire.ToneCaution
	}
	if !b.Enabled {
		return "已停用", wire.ToneNeutral
	}
	if r := s.currentRunner(b.ID); r != nil {
		st := r.conn.State()
		if st.Connected {
			return "已连接", wire.TonePositive
		}
		if st.Error != "" {
			return "异常", wire.ToneDanger
		}
	}
	return "连接中", wire.ToneCaution
}

func (s *Service) buildView(rawState pageState) *wire.View {
	storeRef, _, _ := s.snapshotDeps()
	if storeRef == nil {
		return &wire.View{
			Title:  "飞书多机器人",
			Layout: wire.LayoutSplit,
			Sections: []wire.Section{
				{Key: "side-uninit", Pane: wire.PaneSide, Title: "状态", Items: []wire.Component{{Type: wire.ComponentText, Key: "side-uninit-msg", Text: "正在初始化…"}}},
				{Key: "main-uninit", Pane: wire.PaneMain, Title: "飞书多机器人", Items: []wire.Component{{Type: wire.ComponentText, Key: "main-uninit-msg", Text: "扩展尚未初始化，请稍后重试。"}}},
			},
		}
	}
	now := s.now()
	bots := storeRef.ListBots()
	regs := storeRef.ListRegistrations()
	settings := storeRef.GetSettings()

	regByBot := make(map[string]store.PendingRegistration, len(regs))
	for _, r := range regs {
		regByBot[r.BotID] = r
	}

	st := s.resolvePageState(rawState, bots, regs)

	sideSections := s.renderSidePane(storeRef, st, bots, regByBot)
	var mainSections []wire.Section
	switch st.Tab {
	case tabSettings:
		mainSections = s.renderSettingsMain(storeRef, now, settings, bots, regs, regByBot)
	case tabNew:
		mainSections = s.renderNewBotMain(st, settings)
	case tabBot:
		if b, ok := storeRef.GetBot(st.BotID); ok {
			reg, hasReg := regByBot[b.ID]
			mainSections = s.renderBotMain(storeRef, now, st, b, reg, hasReg)
		} else {
			st = pageState{Tab: tabSettings, NewMode: st.NewMode}
			sideSections = s.renderSidePane(storeRef, st, bots, regByBot)
			mainSections = s.renderSettingsMain(storeRef, now, settings, bots, regs, regByBot)
		}
	default:
		st = pageState{Tab: tabSettings, NewMode: st.NewMode}
		sideSections = s.renderSidePane(storeRef, st, bots, regByBot)
		mainSections = s.renderSettingsMain(storeRef, now, settings, bots, regs, regByBot)
	}

	sections := make([]wire.Section, 0, len(sideSections)+len(mainSections))
	sections = append(sections, sideSections...)
	sections = append(sections, mainSections...)

	view := &wire.View{
		Title:    "飞书多机器人",
		Layout:   wire.LayoutSplit,
		Sections: sections,
		State:    ext.EncodeState(st),
	}
	sanitizeViewBounds(view)
	return view
}

func clipRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	if maxRunes == 1 {
		return string(r[:1])
	}
	return string(r[:maxRunes-1]) + "…"
}

func clipKey(s string) string {
	if len(s) <= maxViewKeyBytes {
		return s
	}
	// Trim on a valid UTF-8 rune boundary within maxViewKeyBytes.
	n := 0
	for i := range s {
		if i > maxViewKeyBytes {
			break
		}
		n = i
	}
	if n == 0 {
		return s[:maxViewKeyBytes]
	}
	return s[:n]
}

func boundLongFieldValue(stored, defaultPlaceholder string) (string, string) {
	n := utf8.RuneCountInString(stored)
	if n <= maxViewStringRunes {
		return stored, defaultPlaceholder
	}
	return "", fmt.Sprintf("当前已保存 %d 字符（超过表单 %d 字回填上限）；留空保持原内容不变，输入新内容则覆盖", n, maxViewStringRunes)
}

func sanitizeViewBounds(v *wire.View) {
	if v == nil {
		return
	}
	v.Title = clipRunes(v.Title, maxViewStringRunes)
	remaining := maxViewComponents
	outSections := make([]wire.Section, 0, len(v.Sections))
	for _, sec := range v.Sections {
		if remaining <= 0 {
			break
		}
		sec.Key = clipKey(sec.Key)
		sec.Title = clipRunes(sec.Title, maxViewStringRunes)
		sec.Footer = clipRunes(sec.Footer, maxViewStringRunes)
		items := make([]wire.Component, 0, min(len(sec.Items), remaining))
		for _, it := range sec.Items {
			cost := max(1, len(it.Tiles)+len(it.Nodes)+len(it.Pins)+len(it.Markers))
			if cost > remaining {
				break
			}
			sanitizeComponentBounds(&it)
			items = append(items, it)
			remaining -= cost
		}
		if len(items) > 0 {
			sec.Items = items
			outSections = append(outSections, sec)
		}
	}
	v.Sections = outSections
}

func sanitizeComponentBounds(it *wire.Component) {
	it.Key = clipKey(it.Key)
	it.Title = clipRunes(it.Title, maxViewStringRunes)
	it.Subtitle = clipRunes(it.Subtitle, maxViewStringRunes)
	it.Text = clipRunes(it.Text, maxViewStringRunes)
	it.Label = clipRunes(it.Label, maxViewStringRunes)
	it.Value = clipRunes(it.Value, maxViewStringRunes)
	it.Placeholder = clipRunes(it.Placeholder, maxViewStringRunes)
	it.Detail = clipRunes(it.Detail, maxViewStringRunes)
	if it.Badge != nil {
		b := *it.Badge
		b.Text = clipRunes(b.Text, maxViewStringRunes)
		it.Badge = &b
	}
	if it.Action != nil {
		a := *it.Action
		a.Confirm = clipRunes(a.Confirm, maxViewStringRunes)
		it.Action = &a
	}
	for i := range it.Actions {
		it.Actions[i].Title = clipRunes(it.Actions[i].Title, maxViewStringRunes)
		it.Actions[i].Action.Confirm = clipRunes(it.Actions[i].Action.Confirm, maxViewStringRunes)
	}
	for i := range it.Stats {
		it.Stats[i].Label = clipRunes(it.Stats[i].Label, maxViewStringRunes)
		it.Stats[i].Value = clipRunes(it.Stats[i].Value, maxViewStringRunes)
	}
	for i := range it.Choices {
		it.Choices[i].Title = clipRunes(it.Choices[i].Title, maxViewStringRunes)
		it.Choices[i].Value = clipRunes(it.Choices[i].Value, maxViewStringRunes)
	}
}

func (s *Service) renderSidePane(storeRef *store.Store, st pageState, bots []store.BotConfig, regByBot map[string]store.PendingRegistration) []wire.Section {
	settingsRow := wire.Component{
		Type:     wire.ComponentRow,
		Key:      "side-nav-settings",
		Icon:     wire.NavIconSettings,
		Title:    "插件设置",
		Subtitle: "全局默认配置与会议扫描",
		Action:   &wire.Action{ID: "select_tab", Values: map[string]string{"tab": tabSettings}},
	}
	if st.Tab == tabSettings {
		settingsRow.Title = "● 插件设置"
		settingsRow.IconColor = "blue"
		settingsRow.Badge = &wire.Badge{Text: "当前", Tone: wire.TonePositive}
	}

	newRow := wire.Component{
		Type:     wire.ComponentRow,
		Key:      "side-nav-new",
		Icon:     wire.NavIconPlus,
		Title:    "新建机器人",
		Subtitle: "扫码一键创建或手动绑定",
		Action:   &wire.Action{ID: "select_tab", Values: map[string]string{"tab": tabNew}},
	}
	if st.Tab == tabNew {
		newRow.Title = "● 新建机器人"
		newRow.IconColor = "blue"
		newRow.Badge = &wire.Badge{Text: "当前", Tone: wire.TonePositive}
	}

	sidePlugin := wire.Section{
		Key:   "side-plugin",
		Pane:  wire.PaneSide,
		Title: "插件与创建",
		Items: []wire.Component{settingsRow, newRow},
	}

	botRows := make([]wire.Component, 0, min(max(1, len(bots)), maxRenderedSideBots+1))
	if len(bots) == 0 {
		botRows = append(botRows, wire.Component{
			Type:  wire.ComponentText,
			Key:   "side-bots-empty",
			Style: wire.TextStyleSecondary,
			Text:  "尚无机器人，点上方「新建机器人」快速上线。",
		})
	} else {
		visibleBots := bots
		clippedBots := false
		if len(bots) > maxRenderedSideBots {
			clippedBots = true
			visibleBots = make([]store.BotConfig, 0, maxRenderedSideBots)
			selectedIncluded := false
			for _, b := range bots {
				if len(visibleBots) < maxRenderedSideBots {
					visibleBots = append(visibleBots, b)
					if st.Tab == tabBot && st.BotID == b.ID {
						selectedIncluded = true
					}
					continue
				}
				if st.Tab == tabBot && st.BotID == b.ID && !selectedIncluded {
					visibleBots[maxRenderedSideBots-1] = b
					selectedIncluded = true
					break
				}
			}
		}
		_, _, mgr := s.snapshotDeps()
		for _, b := range visibleBots {
			reg, hasReg := regByBot[b.ID]
			statusText, statusTone := s.botStatus(storeRef, b, reg, hasReg)
			active := st.Tab == tabBot && st.BotID == b.ID
			title := firstNonEmpty(b.Name, b.ID)
			sub := b.ID
			if b.AppID != "" {
				sub += " · " + clipText(b.AppID, 16)
			}
			if mgr != nil {
				if n := len(mgr.ActiveMeetings(b.ID)); n > 0 {
					sub += fmt.Sprintf(" · 参会中(%d)", n)
				}
			}
			if b.Meeting.AutoJoin {
				sub += " · 自动入会"
			} else if b.Meeting.AcceptInvites {
				sub += " · 自动接邀"
			}
			iconColor := ""
			if active {
				title = "● " + title
				sub = "当前选中 · " + sub
				iconColor = "blue"
			}
			botRows = append(botRows, wire.Component{
				Type:      wire.ComponentRow,
				Key:       "side-bot-" + b.ID,
				Icon:      wire.NavIconRobot,
				IconColor: iconColor,
				Title:     title,
				Subtitle:  sub,
				Badge:     &wire.Badge{Text: statusText, Tone: statusTone},
				Action:    &wire.Action{ID: "select_tab", Values: map[string]string{"tab": tabBot, "bot_id": b.ID}},
			})
		}
		if clippedBots {
			botRows = append(botRows, wire.Component{
				Type:  wire.ComponentText,
				Key:   "side-bots-truncated",
				Style: wire.TextStyleSecondary,
				Text:  fmt.Sprintf("仅展示 %d / %d 个机器人（其余可通过 MCP 工具管理）。", len(visibleBots), len(bots)),
			})
		}
	}

	sideBots := wire.Section{
		Key:   "side-bots",
		Pane:  wire.PaneSide,
		Title: fmt.Sprintf("机器人列表 (%d)", len(bots)),
		Items: botRows,
	}

	return []wire.Section{sidePlugin, sideBots}
}

func (s *Service) renderSettingsMain(
	storeRef *store.Store,
	now time.Time,
	settings store.PluginSettings,
	bots []store.BotConfig,
	regs []store.PendingRegistration,
	regByBot map[string]store.PendingRegistration,
) []wire.Section {
	connectedCount := 0
	pendingRegCount := 0
	for _, b := range bots {
		reg, hasReg := regByBot[b.ID]
		statusText, _ := s.botStatus(storeRef, b, reg, hasReg)
		if statusText == "已连接" {
			connectedCount++
		}
	}
	var pendingRegs []store.PendingRegistration
	for _, r := range regs {
		if r.Status == store.RegStatusPending {
			pendingRegCount++
			pendingRegs = append(pendingRegs, r)
		}
	}

	keyLabel := "未就绪"
	keyTone := wire.ToneCaution
	if storeRef.HasKeyRing() {
		keyLabel = "托管正常"
		keyTone = wire.TonePositive
	}
	pendingTone := wire.ToneNeutral
	if pendingRegCount > 0 {
		pendingTone = wire.ToneCaution
	}
	connTone := wire.ToneNeutral
	if connectedCount > 0 {
		connTone = wire.TonePositive
	}

	sections := []wire.Section{
		{
			Key:   "settings-overview",
			Pane:  wire.PaneMain,
			Title: "全局概览",
			Items: []wire.Component{
				{
					Type: wire.ComponentStatGrid,
					Key:  "settings-stats",
					Stats: []wire.Stat{
						{Label: "机器人总数", Value: strconv.Itoa(len(bots)), Tone: wire.ToneNeutral},
						{Label: "已连接", Value: strconv.Itoa(connectedCount), Tone: connTone},
						{Label: "等待授权", Value: strconv.Itoa(pendingRegCount), Tone: pendingTone},
						{Label: "密钥加密", Value: keyLabel, Tone: keyTone},
					},
				},
			},
		},
		{
			Key:   "settings-defaults",
			Pane:  wire.PaneMain,
			Title: "插件全局默认设置",
			Items: []wire.Component{
				{
					Type:  wire.ComponentText,
					Key:   "settings-defaults-hint",
					Style: wire.TextStyleSecondary,
					Text:  "新建机器人（无论一键扫码创建还是手动绑定）会自动预填并继承以下默认值；修改全局默认不会覆盖已有机器人的独立配置。",
				},
				{
					Type: wire.ComponentField, Key: "f-def-domain", Name: "default_domain", Label: "默认飞书账号域",
					Kind: wire.FieldKindChoice, Value: firstNonEmpty(settings.DefaultDomain, "feishu"),
					Choices: domainChoices(),
				},
				{
					Type: wire.ComponentField, Key: "f-def-owner", Name: "default_owner_open_id", Label: "默认 Owner Open ID",
					Kind: wire.FieldKindText, Value: settings.DefaultOwnerOpenID, Placeholder: "ou_xxxxxxxx（可选）",
				},
				{
					Type: wire.ComponentField, Key: "f-def-route", Name: "default_route_mode", Label: "默认会话路由模式（均不进主对话）",
					Kind: wire.FieldKindChoice, Value: firstNonEmpty(settings.DefaultRouteMode, store.RoutePerThread),
					Choices: routeChoices(),
				},
				{
					Type: wire.ComponentField, Key: "f-def-permit", Name: "default_permit_mode", Label: "默认非 Owner 群内 @ 放行策略",
					Kind: wire.FieldKindChoice, Value: firstNonEmpty(settings.DefaultPermitMode, store.PermitAskOwner),
					Choices: permitChoices(),
				},
				{
					Type: wire.ComponentField, Key: "f-def-space", Name: "default_space", Label: "默认 Space",
					Kind: wire.FieldKindText, Value: settings.DefaultSpace, Placeholder: "留空使用 Persona 默认空间",
				},
				{
					Type: wire.ComponentField, Key: "f-def-launcher", Name: "default_launcher", Label: "默认 Launcher",
					Kind: wire.FieldKindText, Value: settings.DefaultLauncher, Placeholder: "留空使用默认执行器",
				},
				{
					Type: wire.ComponentField, Key: "f-def-machine", Name: "default_machine_id", Label: "默认 Machine ID",
					Kind: wire.FieldKindText, Value: settings.DefaultMachineID, Placeholder: "留空自动选择可用机器",
				},
				{
					Type: wire.ComponentField, Key: "f-def-shadow", Name: "default_shadow", Label: "默认开启 L1 暗中预研（群内免 @ 静默缓存简报）",
					Kind: wire.FieldKindToggle, Value: boolStr(settings.DefaultShadow),
				},
				{
					Type: wire.ComponentField, Key: "f-def-mt-auto", Name: "default_meeting_auto_join", Label: "默认按日历自动加入会议",
					Kind: wire.FieldKindToggle, Value: boolStr(settings.DefaultMeetingAutoJoin),
				},
				{
					Type: wire.ComponentField, Key: "f-def-mt-invite", Name: "default_meeting_accept_invites", Label: "默认自动接受飞书会议邀请",
					Kind: wire.FieldKindToggle, Value: boolStr(settings.DefaultMeetingAcceptInvites),
				},
				{
					Type: wire.ComponentField, Key: "f-def-mt-kw", Name: "default_meeting_title_keywords", Label: "默认自动入会标题关键词（逗号分隔，可选）",
					Kind: wire.FieldKindText, Value: strings.Join(settings.DefaultMeetingTitleKeywords, ", "), Placeholder: "例如 评审, 复盘, 周会",
				},
				{
					Type: wire.ComponentField, Key: "f-def-mt-exkw", Name: "default_meeting_exclude_keywords", Label: "默认自动入会排除关键词（逗号分隔，可选）",
					Kind: wire.FieldKindText, Value: strings.Join(settings.DefaultMeetingExcludeKeywords, ", "), Placeholder: "例如 1v1, 面试",
				},
				{
					Type:   wire.ComponentButton,
					Key:    "btn-save-settings",
					Title:  "保存全局默认设置",
					Role:   "normal",
					Action: &wire.Action{ID: "save_settings", Submit: true},
				},
			},
		},
	}

	if len(pendingRegs) > 0 {
		limit := min(len(pendingRegs), maxRenderedPendingRegs)
		items := make([]wire.Component, 0, limit+1)
		for _, reg := range pendingRegs[:limit] {
			badgeText, badgeTone := registrationBadge(reg, now)
			items = append(items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      "settings-pending-" + reg.BotID,
				Icon:     wire.NavIconClock,
				Title:    fmt.Sprintf("待完成授权：%s（%s）", reg.BotID, feishu.NormalizeRegion(reg.Region)),
				Subtitle: registrationSubtitle(reg, now),
				Badge:    &wire.Badge{Text: badgeText, Tone: badgeTone},
				Action:   &wire.Action{ID: "select_tab", Values: map[string]string{"tab": tabBot, "bot_id": reg.BotID}},
			})
		}
		if len(pendingRegs) > limit {
			items = append(items, wire.Component{
				Type:  wire.ComponentText,
				Key:   "settings-pending-truncated",
				Style: wire.TextStyleSecondary,
				Text:  fmt.Sprintf("仅展示前 %d / %d 个待授权任务。", limit, len(pendingRegs)),
			})
		}
		sections = append(sections, wire.Section{
			Key:   "settings-pending-regs",
			Pane:  wire.PaneMain,
			Title: "进行中的授权提醒",
			Items: items,
		})
	}

	sections = append(sections, s.renderMeetingsSection(storeRef, "settings-meetings", "飞书会议全局参会记录", "", true))
	return sections
}

func (s *Service) renderNewBotMain(st pageState, settings store.PluginSettings) []wire.Section {
	mode := st.NewMode
	if mode != newModeManual {
		mode = newModeQuick
	}

	sections := []wire.Section{
		{
			Key:   "new-mode-bar",
			Pane:  wire.PaneMain,
			Title: "新建飞书机器人",
			Items: []wire.Component{
				{
					Type:  wire.ComponentText,
					Key:   "new-mode-hint",
					Style: wire.TextStyleSecondary,
					Text:  "表单已自动预填「插件设置」中的全局默认值；创建完成后会自动跳转到新机器人的专属工作台。",
				},
				{
					Type:  wire.ComponentSegmented,
					Key:   "new-mode-segmented",
					Name:  "new_mode",
					Value: mode,
					Choices: []wire.Choice{
						{Value: newModeQuick, Title: "一键扫码创建"},
						{Value: newModeManual, Title: "手动绑定应用"},
					},
					Action: &wire.Action{ID: "select_new_mode"},
				},
			},
		},
	}

	if mode == newModeQuick {
		sections = append(sections, wire.Section{
			Key:   "quick_create",
			Pane:  wire.PaneMain,
			Title: "一键飞书扫码创建（免手工填 App Secret）",
			Items: []wire.Component{
				{
					Type:  wire.ComponentText,
					Key:   "quick-desc",
					Style: wire.TextStyleSecondary,
					Text:  "填写基本信息后点击一键创建，打开生成的飞书授权链接确认即可自动配置权限、长连接事件、提交发布并上线。",
				},
				{Type: wire.ComponentField, Key: "f-q-id", Kind: wire.FieldKindText, Name: "quick_bot_id", Label: "Bot ID", Placeholder: "例如 hello-bot / oncall-bot"},
				{Type: wire.ComponentField, Key: "f-q-name", Kind: wire.FieldKindText, Name: "quick_name", Label: "机器人名称", Placeholder: "例如 Oncall 排查助手"},
				{Type: wire.ComponentField, Key: "f-q-prompt", Kind: wire.FieldKindMultiline, Name: "quick_system_prompt", Label: "专属系统提示词", Placeholder: "输入该机器人的角色定位、回复风格、诊断纪律…"},
				{
					Type: wire.ComponentField, Key: "f-q-domain", Name: "quick_domain", Label: "飞书账号域（猜错会在轮询时自动纠正）",
					Kind: wire.FieldKindChoice, Value: firstNonEmpty(settings.DefaultDomain, "feishu"),
					Choices: domainChoices(),
				},
				{
					Type: wire.ComponentField, Key: "f-q-route", Name: "quick_route_mode", Label: "会话路由（均不进主对话）",
					Kind: wire.FieldKindChoice, Value: firstNonEmpty(settings.DefaultRouteMode, store.RoutePerThread),
					Choices: routeChoices(),
				},
				{
					Type: wire.ComponentField, Key: "f-q-permit", Name: "quick_permit_mode", Label: "非 Owner 群内 @ 放行策略",
					Kind: wire.FieldKindChoice, Value: firstNonEmpty(settings.DefaultPermitMode, store.PermitAskOwner),
					Choices: permitChoices(),
				},
				{
					Type: wire.ComponentField, Key: "f-q-group-all", Name: "quick_enable_group_all_msg", Label: "群免 @ 主动分诊 / 监听群消息（含机器人消息三件套权限）",
					Kind: wire.FieldKindChoice, Value: "false",
					Choices: []wire.Choice{
						{Value: "false", Title: "仅基础消息权限（私聊与 @ 机器人，审批更轻量）"},
						{Value: "true", Title: "申请群免 @ 与含机器人消息权限（适合告警群/主动分诊）"},
					},
				},
				{
					Type: wire.ComponentField, Key: "f-q-meeting", Name: "quick_enable_meeting", Label: "申请飞书会议租户权限（不默认请求日历用户权限，避免企业策略拦截）",
					Kind: wire.FieldKindChoice, Value: boolStr(settings.DefaultMeetingAutoJoin || settings.DefaultMeetingAcceptInvites),
					Choices: []wire.Choice{
						{Value: "false", Title: "暂不申请会议权限"},
						{Value: "true", Title: "同时申请飞书会议权限与事件（日历权限后续可选授权）"},
					},
				},
				{
					Type: wire.ComponentField, Key: "f-q-calendar", Name: "quick_enable_calendar", Label: "同时申请飞书日历只读用户权限（可选，企业禁用日历权限时请保持关闭）",
					Kind: wire.FieldKindToggle, Value: "false",
				},
				{
					Type: wire.ComponentField, Key: "f-q-mt-auto", Name: "quick_meeting_auto_join", Label: "是否自动加入会议（按日历扫描自动入会）",
					Kind: wire.FieldKindToggle, Value: boolStr(settings.DefaultMeetingAutoJoin),
				},
				{
					Type: wire.ComponentField, Key: "f-q-mt-invite", Name: "quick_meeting_accept_invites", Label: "自动接受飞书会议邀请",
					Kind: wire.FieldKindToggle, Value: boolStr(settings.DefaultMeetingAcceptInvites),
				},
				{
					Type: wire.ComponentField, Key: "f-q-mt-kw", Name: "quick_meeting_keywords", Label: "自动入会标题关键词（逗号分隔，可选）",
					Kind: wire.FieldKindText, Value: strings.Join(settings.DefaultMeetingTitleKeywords, ", "), Placeholder: "例如 评审, 复盘, 周会（留空匹配所有日历会议）",
				},
				{
					Type:   wire.ComponentButton,
					Key:    "quick-create-submit",
					Title:  "保存并一键创建飞书应用",
					Role:   "normal",
					Action: &wire.Action{ID: "quick_create_bot", Submit: true},
				},
			},
		})
	} else {
		sections = append(sections, wire.Section{
			Key:   "manual_create",
			Pane:  wire.PaneMain,
			Title: "手动绑定已有飞书自建应用",
			Items: []wire.Component{
				{
					Type:  wire.ComponentText,
					Key:   "manual-desc",
					Style: wire.TextStyleSecondary,
					Text:  "已有飞书开放平台自建应用时使用；App Secret 会通过宿主 AES-256-GCM 密钥加密保存，绝不以明文落盘。",
				},
				{Type: wire.ComponentField, Key: "f-m-id", Kind: wire.FieldKindText, Name: "bot_id", Label: "Bot ID", Placeholder: "例如 oncall-bot / review-bot"},
				{Type: wire.ComponentField, Key: "f-m-name", Kind: wire.FieldKindText, Name: "name", Label: "机器人名称", Placeholder: "例如 Oncall 排查助手"},
				{Type: wire.ComponentField, Key: "f-m-appid", Kind: wire.FieldKindText, Name: "app_id", Label: "飞书 App ID", Placeholder: "cli_xxxxxxxx"},
				{Type: wire.ComponentField, Key: "f-m-secret", Kind: wire.FieldKindSecret, Name: "app_secret", Label: "飞书 App Secret", Placeholder: "输入飞书开放平台 App Secret"},
				{
					Type: wire.ComponentField, Key: "f-m-domain", Name: "domain", Label: "账号域",
					Kind: wire.FieldKindChoice, Value: firstNonEmpty(settings.DefaultDomain, "feishu"),
					Choices: domainChoices(),
				},
				{Type: wire.ComponentField, Key: "f-m-owner", Kind: wire.FieldKindText, Name: "owner_open_id", Label: "Owner Open ID（可选）", Value: settings.DefaultOwnerOpenID, Placeholder: "ou_xxxxxxxx"},
				{Type: wire.ComponentField, Key: "f-m-prompt", Kind: wire.FieldKindMultiline, Name: "system_prompt", Label: "专属系统提示词", Placeholder: "输入该机器人的角色定位、回复风格、诊断纪律…"},
				{
					Type: wire.ComponentField, Key: "f-m-route", Name: "route_mode", Label: "会话路由（均不进主对话）",
					Kind: wire.FieldKindChoice, Value: firstNonEmpty(settings.DefaultRouteMode, store.RoutePerThread),
					Choices: routeChoices(),
				},
				{
					Type: wire.ComponentField, Key: "f-m-permit", Name: "permit_mode", Label: "非 Owner 群内 @ 放行策略",
					Kind: wire.FieldKindChoice, Value: firstNonEmpty(settings.DefaultPermitMode, store.PermitAskOwner),
					Choices: permitChoices(),
				},
				{Type: wire.ComponentField, Key: "f-m-shadow", Kind: wire.FieldKindToggle, Name: "default_shadow", Label: "默认开启 L1 暗中预研", Value: boolStr(settings.DefaultShadow)},
				{Type: wire.ComponentField, Key: "f-m-mt-auto", Kind: wire.FieldKindToggle, Name: "meeting_auto_join", Label: "按日历自动加入会议", Value: boolStr(settings.DefaultMeetingAutoJoin)},
				{Type: wire.ComponentField, Key: "f-m-mt-invite", Kind: wire.FieldKindToggle, Name: "meeting_accept_invites", Label: "自动接受飞书会议邀请", Value: boolStr(settings.DefaultMeetingAcceptInvites)},
				{Type: wire.ComponentField, Key: "f-m-mt-kw", Kind: wire.FieldKindText, Name: "meeting_keywords", Label: "自动入会标题关键词（逗号分隔，可选）", Value: strings.Join(settings.DefaultMeetingTitleKeywords, ", "), Placeholder: "例如 评审, 复盘, 周会"},
				{Type: wire.ComponentField, Key: "f-m-space", Kind: wire.FieldKindText, Name: "space", Label: "Space（可选）", Value: settings.DefaultSpace, Placeholder: "留空使用默认空间"},
				{Type: wire.ComponentField, Key: "f-m-launcher", Kind: wire.FieldKindText, Name: "launcher", Label: "Launcher（可选）", Value: settings.DefaultLauncher, Placeholder: "留空使用默认执行器"},
				{Type: wire.ComponentField, Key: "f-m-machine", Kind: wire.FieldKindText, Name: "machine_id", Label: "Machine ID（可选）", Value: settings.DefaultMachineID, Placeholder: "留空自动选择"},
				{
					Type:   wire.ComponentButton,
					Key:    "manual-create-submit",
					Title:  "保存并启动机器人",
					Role:   "normal",
					Action: &wire.Action{ID: "save_bot", Submit: true},
				},
			},
		})
	}

	return sections
}

func (s *Service) renderBotMain(
	storeRef *store.Store,
	now time.Time,
	st pageState,
	b store.BotConfig,
	reg store.PendingRegistration,
	hasReg bool,
) []wire.Section {
	statusText, statusTone := s.botStatus(storeRef, b, reg, hasReg)
	missingCreds := strings.TrimSpace(b.AppID) == "" || strings.TrimSpace(b.AppSecret) == ""
	calAuth, hasCalAuthRec := storeRef.GetCalendarAuth(b.ID)

	sections := make([]wire.Section, 0, 5)

	// 1. Per-bot status overview and quick actions.
	autoJoinSummary := "未开启"
	if b.Meeting.AutoJoin {
		if b.Meeting.HasCalendarAuth() {
			autoJoinSummary = "已开启（日历已授权）"
		} else {
			autoJoinSummary = "已开启（待授权）"
		}
	} else if b.Meeting.HasCalendarAuth() {
		autoJoinSummary = "未开启（日历已授权）"
	}
	inviteSummary := "关闭"
	if b.Meeting.AcceptInvites {
		inviteSummary = "自动接受"
	}
	_, _, mgr := s.snapshotDeps()
	var activeMeetingCount int
	if mgr != nil {
		activeMeetingCount = len(mgr.ActiveMeetings(b.ID))
	}
	summaryParts := []string{
		"ID: " + b.ID,
		"AppID: " + firstNonEmpty(b.AppID, "未绑定"),
		"域: " + firstNonEmpty(b.Domain, "feishu"),
		"Owner: " + firstNonEmpty(b.OwnerOpenID, "未设置"),
		"路由: " + b.RouteMode,
		"放行: " + b.PermitMode,
		"自动入会: " + autoJoinSummary,
		"会议邀请: " + inviteSummary,
	}
	if activeMeetingCount > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("参会中: %d 场", activeMeetingCount))
	}
	toggleLabel := "启用机器人"
	if b.Enabled {
		toggleLabel = "停用机器人"
	}
	autoJoinToggleLabel := "开启自动入会"
	if b.Meeting.AutoJoin {
		autoJoinToggleLabel = "关闭自动入会"
	}
	authLabel := "重新授权 / 升级权限"
	if missingCreds {
		authLabel = "一键扫码绑定应用"
	}

	overviewItems := []wire.Component{
		{
			Type:     wire.ComponentRow,
			Key:      "bot-overview-row-" + b.ID,
			Icon:     wire.NavIconRobot,
			Title:    firstNonEmpty(b.Name, b.ID),
			Subtitle: strings.Join(summaryParts, " · "),
			Badge:    &wire.Badge{Text: statusText, Tone: statusTone},
		},
		{
			Type:   wire.ComponentButton,
			Key:    "bot-toggle-" + b.ID,
			Title:  toggleLabel,
			Role:   "normal",
			Action: &wire.Action{ID: "toggle_bot", Values: map[string]string{"bot_id": b.ID}},
		},
		{
			Type:   wire.ComponentButton,
			Key:    "bot-toggle-autojoin-" + b.ID,
			Title:  autoJoinToggleLabel,
			Role:   "normal",
			Action: &wire.Action{ID: "toggle_meeting_auto_join", Values: map[string]string{"bot_id": b.ID}},
		},
		{
			Type:   wire.ComponentButton,
			Key:    "bot-auth-" + b.ID,
			Title:  authLabel,
			Role:   "normal",
			Action: &wire.Action{ID: "start_register_bot", Values: map[string]string{"bot_id": b.ID}},
		},
		{
			Type:  wire.ComponentButton,
			Key:   "bot-delete-" + b.ID,
			Title: "删除机器人",
			Role:  "destructive",
			Action: &wire.Action{
				ID:      "delete_bot",
				Confirm: "确认删除机器人 " + firstNonEmpty(b.Name, b.ID) + " 及其加密凭据与会话路由吗？",
				Values:  map[string]string{"bot_id": b.ID},
			},
		},
	}
	if b.AppID != "" {
		if vcURL := feishu.MeetingLauncherURL(b.Domain, b.AppID); isHTTPSURL(vcURL) {
			overviewItems = append(overviewItems, wire.Component{
				Type:  wire.ComponentLink,
				Key:   "bot-vc-launcher-" + b.ID,
				Title: "一键开通飞书会议能力 (tp=vc)",
				URL:   vcURL,
			})
		}
		if consoleURL := feishu.AppConsoleURL(b.Domain, b.AppID); isHTTPSURL(consoleURL) {
			overviewItems = append(overviewItems, wire.Component{
				Type:  wire.ComponentLink,
				Key:   "bot-console-" + b.ID,
				Title: "打开飞书开放平台控制台 (" + b.AppID + ")",
				URL:   consoleURL,
			})
		}
	}
	sections = append(sections, wire.Section{
		Key:   "bot-overview",
		Pane:  wire.PaneMain,
		Title: "状态与快捷操作",
		Items: overviewItems,
	})

	// 2. Per-bot one-click registration progress (only when present for this bot).
	if hasReg {
		badgeText, badgeTone := registrationBadge(reg, now)
		regItems := []wire.Component{
			{
				Type:     wire.ComponentRow,
				Key:      "reg-row-" + reg.BotID,
				Title:    fmt.Sprintf("飞书一键授权：%s（%s）", reg.BotID, feishu.NormalizeRegion(reg.Region)),
				Subtitle: registrationSubtitle(reg, now),
				Badge:    &wire.Badge{Text: badgeText, Tone: badgeTone},
			},
		}
		if reg.Status == store.RegStatusPending && isHTTPSURL(reg.VerificationURL) {
			linkTitle := "打开飞书授权页完成一键创建"
			if reg.UserCode != "" {
				linkTitle = fmt.Sprintf("打开飞书授权页（授权码 %s）", reg.UserCode)
			}
			regItems = append(regItems,
				wire.Component{
					Type:  wire.ComponentLink,
					Key:   "reg-link-" + reg.BotID,
					Title: linkTitle,
					URL:   reg.VerificationURL,
				},
				wire.Component{
					Type:   wire.ComponentButton,
					Key:    "reg-check-" + reg.BotID,
					Title:  "检查授权状态",
					Role:   "normal",
					Action: &wire.Action{ID: "check_register_bot", Values: map[string]string{"bot_id": reg.BotID}},
				},
				wire.Component{
					Type:   wire.ComponentButton,
					Key:    "reg-cancel-" + reg.BotID,
					Title:  "取消创建",
					Role:   "destructive",
					Action: &wire.Action{ID: "cancel_register_bot", Confirm: "确认取消该机器人的飞书授权任务吗？", Values: map[string]string{"bot_id": reg.BotID}},
				},
			)
		} else {
			if reg.ConfigureNote != "" {
				regItems = append(regItems, wire.Component{
					Type:  wire.ComponentText,
					Key:   "reg-note-" + reg.BotID,
					Style: wire.TextStyleSecondary,
					Text:  clipText(reg.ConfigureNote, 600),
				})
			}
			regAppID := firstNonEmpty(reg.AppID, b.AppID)
			if reg.Status == store.RegStatusCompleted && reg.EnableMeeting && regAppID != "" {
				if vcURL := feishu.MeetingLauncherURL(firstNonEmpty(reg.Region, b.Domain), regAppID); isHTTPSURL(vcURL) {
					regItems = append(regItems, wire.Component{
						Type:  wire.ComponentLink,
						Key:   "reg-vc-launcher-" + reg.BotID,
						Title: "一键开通飞书会议能力 (tp=vc)",
						URL:   vcURL,
					})
				}
			}
			if reg.AppID != "" && reg.AppID != b.AppID {
				if consoleURL := feishu.AppConsoleURL(reg.Region, reg.AppID); isHTTPSURL(consoleURL) {
					regItems = append(regItems, wire.Component{
						Type:  wire.ComponentLink,
						Key:   "reg-console-" + reg.BotID,
						Title: "打开飞书开放平台控制台 (" + reg.AppID + ")",
						URL:   consoleURL,
					})
				}
			}
			regItems = append(regItems, wire.Component{
				Type:   wire.ComponentButton,
				Key:    "reg-clear-" + reg.BotID,
				Title:  "关闭此状态卡片",
				Role:   "normal",
				Action: &wire.Action{ID: "cancel_register_bot", Values: map[string]string{"bot_id": reg.BotID}},
			})
		}
		sections = append(sections, wire.Section{
			Key:   "bot-registration",
			Pane:  wire.PaneMain,
			Title: "飞书一键授权进度",
			Items: regItems,
		})
	}

	// 3. Prefilled basic configuration & dedicated system prompt form.
	secretPlaceholder := "尚未保存 App Secret，填写后将由宿主加密存储"
	if b.AppSecret != "" {
		secretPlaceholder = "已保存加密凭据；留空则保留原 App Secret"
	}
	sysPromptVal, sysPromptPlaceholder := boundLongFieldValue(b.SystemPrompt, "输入该机器人的角色定位、回复风格、诊断纪律…")
	sections = append(sections, wire.Section{
		Key:   "bot-basic",
		Pane:  wire.PaneMain,
		Title: "基础信息与专属系统提示词",
		Items: []wire.Component{
			{Type: wire.ComponentField, Key: "f-b-name", Kind: wire.FieldKindText, Name: "name", Label: "机器人名称", Value: b.Name, Placeholder: "例如 Oncall 排查助手"},
			{Type: wire.ComponentField, Key: "f-b-prompt", Kind: wire.FieldKindMultiline, Name: "system_prompt", Label: "专属系统提示词", Value: sysPromptVal, Placeholder: sysPromptPlaceholder},
			{
				Type: wire.ComponentField, Key: "f-b-domain", Name: "domain", Label: "飞书账号域",
				Kind: wire.FieldKindChoice, Value: firstNonEmpty(b.Domain, "feishu"),
				Choices: domainChoices(),
			},
			{Type: wire.ComponentField, Key: "f-b-owner", Kind: wire.FieldKindText, Name: "owner_open_id", Label: "Owner Open ID", Value: b.OwnerOpenID, Placeholder: "ou_xxxxxxxx"},
			{
				Type: wire.ComponentField, Key: "f-b-route", Name: "route_mode", Label: "会话路由（均不进主对话）",
				Kind: wire.FieldKindChoice, Value: firstNonEmpty(b.RouteMode, store.RoutePerThread),
				Choices: routeChoices(),
			},
			{
				Type: wire.ComponentField, Key: "f-b-permit", Name: "permit_mode", Label: "非 Owner 群内 @ 放行策略",
				Kind: wire.FieldKindChoice, Value: firstNonEmpty(b.PermitMode, store.PermitAskOwner),
				Choices: permitChoices(),
			},
			{Type: wire.ComponentField, Key: "f-b-shadow", Kind: wire.FieldKindToggle, Name: "default_shadow", Label: "默认开启 L1 暗中预研", Value: boolStr(b.DefaultShadow)},
			{Type: wire.ComponentField, Key: "f-b-space", Kind: wire.FieldKindText, Name: "space", Label: "Space", Value: b.Space, Placeholder: "留空使用默认空间"},
			{Type: wire.ComponentField, Key: "f-b-launcher", Kind: wire.FieldKindText, Name: "launcher", Label: "Launcher", Value: b.Launcher, Placeholder: "留空使用默认执行器"},
			{Type: wire.ComponentField, Key: "f-b-machine", Kind: wire.FieldKindText, Name: "machine_id", Label: "Machine ID", Value: b.MachineID, Placeholder: "留空自动选择"},
			{Type: wire.ComponentField, Key: "f-b-appid", Kind: wire.FieldKindText, Name: "app_id", Label: "飞书 App ID", Value: b.AppID, Placeholder: "cli_xxxxxxxx"},
			{Type: wire.ComponentField, Key: "f-b-secret", Kind: wire.FieldKindSecret, Name: "app_secret", Label: "飞书 App Secret", Placeholder: secretPlaceholder},
			{
				Type:   wire.ComponentButton,
				Key:    "btn-save-bot-" + b.ID,
				Title:  "保存基础配置并重连",
				Role:   "normal",
				Action: &wire.Action{ID: "save_bot", Submit: true, Values: map[string]string{"bot_id": b.ID}},
			},
		},
	})

	// 4. Per-bot proactive group triage rules section.
	sections = append(sections, s.renderBotRulesSection(b, st.RuleID))

	// 5. Per-bot Feishu meeting configuration & history.
	sections = append(sections, s.renderBotMeetingConfigSection(now, b, calAuth, hasCalAuthRec))
	sections = append(sections, s.renderMeetingsSection(storeRef, "bot-meetings-"+b.ID, "本机器人参会记录", b.ID, false))

	return sections
}

func (s *Service) renderBotRulesSection(b store.BotConfig, editingRuleID string) wire.Section {
	var items []wire.Component
	if len(b.Rules) == 0 {
		items = append(items, wire.Component{
			Type:  wire.ComponentText,
			Key:   "rules-empty-" + b.ID,
			Style: wire.TextStyleSecondary,
			Text:  "暂无群主动分诊规则。可使用下方表单为本机器人添加 L1 暗中预研、L2 确认卡、L2.5 智能分诊或 L3 自动回复规则。",
		})
	} else {
		visibleRules := b.Rules
		clippedRules := false
		if len(b.Rules) > maxRenderedBotRules {
			clippedRules = true
			visibleRules = make([]store.TriggerRule, 0, maxRenderedBotRules)
			editIncluded := false
			for _, rule := range b.Rules {
				if len(visibleRules) < maxRenderedBotRules {
					visibleRules = append(visibleRules, rule)
					if editingRuleID != "" && rule.ID == editingRuleID {
						editIncluded = true
					}
					continue
				}
				if editingRuleID != "" && rule.ID == editingRuleID && !editIncluded {
					visibleRules[maxRenderedBotRules-1] = rule
					editIncluded = true
					break
				}
			}
		}
		for _, rule := range visibleRules {
			badgeText := "已启用"
			badgeTone := wire.TonePositive
			if !rule.Enabled {
				badgeText = "已停用"
				badgeTone = wire.ToneNeutral
			}
			toggleTitle := "停用"
			if !rule.Enabled {
				toggleTitle = "启用"
			}
			subParts := []string{
				"ID: " + rule.ID,
				"群: " + rule.ChatID,
				"模式: " + ruleModeLabel(rule.Mode),
			}
			if rule.ChatNamePattern != "" {
				subParts = append(subParts, "群名: "+clipText(rule.ChatNamePattern, 24))
			}
			if rule.Pattern != "" {
				subParts = append(subParts, "消息: "+clipText(rule.Pattern, 24))
			}
			items = append(items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      "rule-row-" + b.ID + "-" + rule.ID,
				Icon:     wire.NavIconTag,
				Title:    firstNonEmpty(rule.Name, rule.ID),
				Subtitle: strings.Join(subParts, " · "),
				Badge:    &wire.Badge{Text: badgeText, Tone: badgeTone},
				Action:   &wire.Action{ID: "edit_rule", Values: map[string]string{"bot_id": b.ID, "rule_id": rule.ID}},
				Actions: []wire.RowAction{
					{
						Title:  "编辑",
						Action: wire.Action{ID: "edit_rule", Values: map[string]string{"bot_id": b.ID, "rule_id": rule.ID}},
					},
					{
						Title:  toggleTitle,
						Action: wire.Action{ID: "toggle_rule", Values: map[string]string{"bot_id": b.ID, "rule_id": rule.ID}},
					},
					{
						Title: "删除",
						Role:  "destructive",
						Action: wire.Action{
							ID:      "delete_rule",
							Confirm: "确认删除分诊规则 " + firstNonEmpty(rule.Name, rule.ID) + " 吗？",
							Values:  map[string]string{"bot_id": b.ID, "rule_id": rule.ID},
						},
					},
				},
			})
		}
		if clippedRules {
			items = append(items, wire.Component{
				Type:  wire.ComponentText,
				Key:   "rules-truncated-" + b.ID,
				Style: wire.TextStyleSecondary,
				Text:  fmt.Sprintf("仅展示 %d / %d 条规则（其余可通过 MCP 工具管理）。", len(visibleRules), len(b.Rules)),
			})
		}
	}

	// Prefill editing rule if one is selected; otherwise prepare clean defaults for a new rule.
	edit := store.TriggerRule{
		ChatID:  store.WildcardChatID,
		Mode:    store.ModeTriage,
		Enabled: true,
	}
	formHint := "新增规则（点击上方规则行可回填编辑）"
	submitLabel := "保存分诊规则"
	if editingRuleID != "" {
		for _, r := range b.Rules {
			if r.ID == editingRuleID {
				edit = r
				formHint = "正在编辑规则：" + firstNonEmpty(r.Name, r.ID) + "（保存后更新原规则）"
				submitLabel = "更新分诊规则"
				break
			}
		}
	}
	cooldownVal := ""
	if edit.CooldownSec > 0 {
		cooldownVal = strconv.Itoa(edit.CooldownSec)
	}

	rulePromptVal, rulePromptPlaceholder := boundLongFieldValue(edit.Prompt, "补充该规则的分析重点与回复约束…")
	items = append(items,
		wire.Component{Type: wire.ComponentDivider, Key: "rules-div-" + b.ID},
		wire.Component{Type: wire.ComponentText, Key: "rules-form-hint-" + b.ID, Style: wire.TextStyleSecondary, Text: formHint},
		wire.Component{Type: wire.ComponentField, Key: "f-r-id", Kind: wire.FieldKindText, Name: "rule_id", Label: "Rule ID", Value: edit.ID, Placeholder: "例如 dynamic-oncall"},
		wire.Component{Type: wire.ComponentField, Key: "f-r-name", Kind: wire.FieldKindText, Name: "rule_name", Label: "规则名称", Value: edit.Name, Placeholder: "例如 告警群智能分诊"},
		wire.Component{Type: wire.ComponentField, Key: "f-r-chat", Kind: wire.FieldKindText, Name: "rule_chat_id", Label: "目标群 Chat ID（填 * 匹配动态通配群）", Value: edit.ChatID, Placeholder: "* 或 oc_xxxxxxxx"},
		wire.Component{Type: wire.ComponentField, Key: "f-r-cname", Kind: wire.FieldKindText, Name: "rule_chat_name_pattern", Label: "群名匹配正则（通配群可选）", Value: edit.ChatNamePattern, Placeholder: "(?i)oncall|告警"},
		wire.Component{Type: wire.ComponentField, Key: "f-r-cexcl", Kind: wire.FieldKindText, Name: "rule_chat_exclude_pattern", Label: "群名排除正则（可选）", Value: edit.ChatExcludePattern, Placeholder: `(?i)\[solved\]|已解决`},
		wire.Component{Type: wire.ComponentField, Key: "f-r-pat", Kind: wire.FieldKindText, Name: "rule_pattern", Label: "消息触发正则（留空匹配全部消息）", Value: edit.Pattern, Placeholder: "(?i)error|panic|报警"},
		wire.Component{
			Type: wire.ComponentField, Key: "f-r-mode", Name: "rule_mode", Label: "触发模式",
			Kind: wire.FieldKindChoice, Value: firstNonEmpty(edit.Mode, store.ModeTriage),
			Choices: []wire.Choice{
				{Value: store.ModeShadow, Title: "L1 暗中预研（shadow，仅静默缓存简报）"},
				{Value: store.ModeConfirm, Title: "L2 确认卡外发（confirm，私聊 Owner 确认）"},
				{Value: store.ModeTriage, Title: "L2.5 智能分诊（triage，必要时回复否则 NO_REPLY）"},
				{Value: store.ModeReply, Title: "L3 直接自动回复（reply）"},
			},
		},
		wire.Component{Type: wire.ComponentField, Key: "f-r-prompt", Kind: wire.FieldKindMultiline, Name: "rule_prompt", Label: "规则专属提示词（可选）", Value: rulePromptVal, Placeholder: rulePromptPlaceholder},
		wire.Component{Type: wire.ComponentField, Key: "f-r-enabled", Kind: wire.FieldKindToggle, Name: "rule_enabled", Label: "启用本规则", Value: boolStr(edit.Enabled)},
		wire.Component{Type: wire.ComponentField, Key: "f-r-join", Kind: wire.FieldKindToggle, Name: "rule_trigger_on_join", Label: "进群时自动触发首轮分诊", Value: boolStr(edit.TriggerOnJoin)},
		wire.Component{Type: wire.ComponentField, Key: "f-r-bots", Kind: wire.FieldKindToggle, Name: "rule_include_bots", Label: "包含其他机器人发送的消息（告警机器人群）", Value: boolStr(edit.IncludeBots)},
		wire.Component{Type: wire.ComponentField, Key: "f-r-cool", Kind: wire.FieldKindNumber, Name: "rule_cooldown_sec", Label: "冷却秒数（0 使用默认，triage 默认 180 秒）", Value: cooldownVal, Placeholder: "180"},
		wire.Component{
			Type:   wire.ComponentButton,
			Key:    "btn-save-rule-" + b.ID,
			Title:  submitLabel,
			Role:   "normal",
			Action: &wire.Action{ID: "save_rule", Submit: true, Values: map[string]string{"bot_id": b.ID}},
		},
	)

	return wire.Section{
		Key:   "bot-rules",
		Pane:  wire.PaneMain,
		Title: fmt.Sprintf("群主动分诊规则（%d）", len(b.Rules)),
		Items: items,
	}
}

func (s *Service) renderBotMeetingConfigSection(
	now time.Time,
	b store.BotConfig,
	calAuth store.PendingCalendarAuth,
	hasCalAuthRec bool,
) wire.Section {
	m := b.Meeting
	calPlaceholder := "未保存日历令牌（推荐上方一键扫码授权，此处可作为手工回退）"
	if m.CalendarUserToken != "" {
		calPlaceholder = "已保存加密日历令牌；留空保留原令牌"
	}
	effortVal := m.Effort
	if effortVal == "" {
		effortVal = "default"
	}
	cooldownVal := ""
	if m.QACooldownSec > 0 {
		cooldownVal = strconv.Itoa(m.QACooldownSec)
	}

	calBadgeText, calBadgeTone, calSub := calendarAuthDisplay(b, calAuth, hasCalAuthRec, now)
	var items []wire.Component
	if b.AppID != "" {
		if vcURL := feishu.MeetingLauncherURL(b.Domain, b.AppID); isHTTPSURL(vcURL) {
			items = append(items,
				wire.Component{
					Type:  wire.ComponentText,
					Key:   "mt-vc-launcher-hint-" + b.ID,
					Style: wire.TextStyleSecondary,
					Text:  "开启「自动加入会议」后，支持由外部触发器（经 Hub HTTP 转发）或可选的飞书日历扫描按标题关键词规则自动入会。若企业策略禁用日历权限，只需点击下方官方 tp=vc 链接开通飞书会议能力，即可配合外部触发器、会议邀请或会议号自动入会。",
				},
				wire.Component{
					Type:  wire.ComponentLink,
					Key:   "mt-vc-launcher-" + b.ID,
					Title: "一键开通飞书会议能力 (tp=vc)",
					URL:   vcURL,
				},
			)
		}
	}
	titleKWVal, titleKWPlaceholder := boundLongFieldValue(strings.Join(m.TitleKeywords, ", "), "例如 评审, 复盘, 周会")
	exclKWVal, exclKWPlaceholder := boundLongFieldValue(strings.Join(m.ExcludeKeywords, ", "), "例如 1v1, 面试")
	items = append(items,
		wire.Component{Type: wire.ComponentField, Key: "f-mt-auto", Kind: wire.FieldKindToggle, Name: "meeting_auto_join", Label: "自动加入会议（支持外部触发器或飞书日历按规则自动入会）", Value: boolStr(m.AutoJoin)},
		wire.Component{Type: wire.ComponentField, Key: "f-mt-invite", Kind: wire.FieldKindToggle, Name: "meeting_accept_invites", Label: "自动接受飞书会议邀请", Value: boolStr(m.AcceptInvites)},
		wire.Component{Type: wire.ComponentField, Key: "f-mt-kw", Kind: wire.FieldKindText, Name: "meeting_keywords", Label: "自动入会标题关键词（逗号分隔）", Value: titleKWVal, Placeholder: titleKWPlaceholder},
		wire.Component{Type: wire.ComponentField, Key: "f-mt-exkw", Kind: wire.FieldKindText, Name: "meeting_exclude_keywords", Label: "自动入会排除关键词（逗号分隔）", Value: exclKWVal, Placeholder: exclKWPlaceholder},
		wire.Component{Type: wire.ComponentDivider, Key: "mt-cal-div-" + b.ID},
		wire.Component{
			Type:     wire.ComponentRow,
			Key:      "mt-cal-status-" + b.ID,
			Icon:     wire.NavIconCalendar,
			Title:    "飞书日历授权状态（可选）",
			Subtitle: calSub,
			Badge:    &wire.Badge{Text: calBadgeText, Tone: calBadgeTone},
		},
		wire.Component{
			Type:   wire.ComponentButton,
			Key:    "btn-cal-auth-start-" + b.ID,
			Title:  "一键授权飞书日历",
			Role:   "normal",
			Action: &wire.Action{ID: "start_calendar_auth", Values: map[string]string{"bot_id": b.ID}},
		},
		wire.Component{
			Type:   wire.ComponentButton,
			Key:    "btn-cal-scope-upgrade-" + b.ID,
			Title:  "为应用追加日历权限（重新授权）",
			Role:   "normal",
			Action: &wire.Action{ID: "start_register_bot", Values: map[string]string{"bot_id": b.ID, "enable_calendar": "true"}},
		},
	)

	if hasCalAuthRec && calAuth.Status == store.CalAuthStatusPending {
		if isHTTPSURL(calAuth.VerificationURL) {
			linkTitle := "打开飞书日历授权页完成确认"
			if calAuth.UserCode != "" {
				linkTitle = fmt.Sprintf("打开飞书日历授权页（授权码 %s）", calAuth.UserCode)
			}
			items = append(items, wire.Component{
				Type:  wire.ComponentLink,
				Key:   "mt-cal-link-" + b.ID,
				Title: linkTitle,
				URL:   calAuth.VerificationURL,
			})
		}
		items = append(items,
			wire.Component{
				Type:   wire.ComponentButton,
				Key:    "btn-cal-auth-check-" + b.ID,
				Title:  "检查日历授权",
				Role:   "normal",
				Action: &wire.Action{ID: "check_calendar_auth", Values: map[string]string{"bot_id": b.ID}},
			},
			wire.Component{
				Type:   wire.ComponentButton,
				Key:    "btn-cal-auth-cancel-" + b.ID,
				Title:  "取消日历授权",
				Role:   "destructive",
				Action: &wire.Action{ID: "cancel_calendar_auth", Confirm: "确认取消当前的飞书日历授权任务吗？", Values: map[string]string{"bot_id": b.ID}},
			},
		)
	}
	if m.HasCalendarAuth() {
		items = append(items, wire.Component{
			Type:  wire.ComponentButton,
			Key:   "btn-cal-auth-clear-" + b.ID,
			Title: "清除已保存日历授权",
			Role:  "destructive",
			Action: &wire.Action{
				ID:      "clear_calendar_auth",
				Confirm: "确认清除该机器人已保存的飞书日历授权令牌吗？",
				Values:  map[string]string{"bot_id": b.ID},
			},
		})
	}

	wakeKWVal, wakeKWPlaceholder := boundLongFieldValue(strings.Join(m.WakeKeywords, ", "), "例如 助手, 小助, bot")
	sumPromptVal, sumPromptPlaceholder := boundLongFieldValue(m.SummaryPrompt, "输入会后纪要模板与行动项提取要求…")
	items = append(items,
		wire.Component{Type: wire.ComponentField, Key: "f-mt-cal", Kind: wire.FieldKindSecret, Name: "meeting_calendar_user_token", Label: "飞书日历 User Token（手工回退，加密保存）", Placeholder: calPlaceholder},
		wire.Component{Type: wire.ComponentField, Key: "f-mt-qa", Kind: wire.FieldKindToggle, Name: "meeting_qa_enabled", Label: "会中只读文字问答（仅显式唤醒触发）", Value: boolStr(m.QAEnabled)},
		wire.Component{Type: wire.ComponentField, Key: "f-mt-wake", Kind: wire.FieldKindText, Name: "meeting_wake_keywords", Label: "会中唤醒词（逗号分隔，留空回退机器人名称或 @）", Value: wakeKWVal, Placeholder: wakeKWPlaceholder},
		wire.Component{Type: wire.ComponentField, Key: "f-mt-cool", Kind: wire.FieldKindNumber, Name: "meeting_qa_cooldown_sec", Label: "会中问答冷却秒数（默认 10 秒）", Value: cooldownVal, Placeholder: "10"},
		wire.Component{Type: wire.ComponentField, Key: "f-mt-space", Kind: wire.FieldKindText, Name: "meeting_space", Label: "会议 Space（可选，留空回退机器人 Space）", Value: m.Space, Placeholder: "留空使用默认"},
		wire.Component{Type: wire.ComponentField, Key: "f-mt-launcher", Kind: wire.FieldKindText, Name: "meeting_launcher", Label: "会议 Launcher（可选，低延迟推荐）", Value: m.Launcher, Placeholder: "留空回退机器人默认执行器"},
		wire.Component{Type: wire.ComponentField, Key: "f-mt-model", Kind: wire.FieldKindText, Name: "meeting_model", Label: "会议轻量模型（可选）", Value: m.Model, Placeholder: "例如快速响应模型 ID"},
		wire.Component{
			Type: wire.ComponentField, Key: "f-mt-effort", Name: "meeting_effort", Label: "会议问答思考档位（可选）",
			Kind: wire.FieldKindChoice, Value: effortVal,
			Choices: []wire.Choice{
				{Value: "default", Title: "跟随默认"},
				{Value: "auto", Title: "自动 (auto)"},
				{Value: "none", Title: "关闭思考 (none)"},
				{Value: "minimal", Title: "极低 (minimal)"},
				{Value: "low", Title: "低 (low)"},
				{Value: "medium", Title: "中 (medium)"},
				{Value: "high", Title: "高 (high)"},
				{Value: "xhigh", Title: "超高 (xhigh)"},
				{Value: "max", Title: "最大 (max)"},
				{Value: "ultra", Title: "极致 (ultra)"},
			},
		},
		wire.Component{Type: wire.ComponentField, Key: "f-mt-ack", Kind: wire.FieldKindText, Name: "meeting_ack_reaction", Label: "会中唤醒确认表情（飞书表情 key，留空不发）", Value: m.AckReaction, Placeholder: "例如 OK、THUMBSUP 或 Get"},
		wire.Component{Type: wire.ComponentField, Key: "f-mt-greet", Kind: wire.FieldKindText, Name: "meeting_greeting", Label: "入会欢迎语（可选）", Value: m.Greeting, Placeholder: "例如 大家好，会议纪要助手已加入"},
		wire.Component{Type: wire.ComponentField, Key: "f-mt-sum", Kind: wire.FieldKindMultiline, Name: "meeting_summary_prompt", Label: "会后总结提示词（可选）", Value: sumPromptVal, Placeholder: sumPromptPlaceholder},
		wire.Component{
			Type:   wire.ComponentButton,
			Key:    "btn-save-meeting-" + b.ID,
			Title:  "保存会议配置",
			Role:   "normal",
			Action: &wire.Action{ID: "save_bot_meeting", Submit: true, Values: map[string]string{"bot_id": b.ID}},
		},
	)

	return wire.Section{
		Key:   "bot-meeting-config",
		Pane:  wire.PaneMain,
		Title: "飞书会议配置",
		Items: items,
	}
}

func (s *Service) renderMeetingsSection(storeRef *store.Store, sectionKey, title, botID string, includeScanButton bool) wire.Section {
	_, _, mgr := s.snapshotDeps()
	var activeMeetings []store.MeetingRecord
	activeByID := map[string]bool{}
	if mgr != nil {
		activeMeetings = mgr.ActiveMeetings(botID)
		for _, am := range activeMeetings {
			activeByID[am.ID] = true
		}
	}

	meetings := storeRef.ListMeetings(botID)
	// Show live active meetings first (so concurrent active sessions are always visible and
	// individually leavable even if many historical records exist), followed by recent records.
	ordered := make([]store.MeetingRecord, 0, len(activeMeetings)+min(len(meetings), 10))
	seen := map[string]bool{}
	for _, am := range activeMeetings {
		if !seen[am.ID] {
			seen[am.ID] = true
			ordered = append(ordered, am)
		}
	}
	historyLimit := max(10, len(activeMeetings)+10)
	for _, m := range meetings {
		if len(ordered) >= historyLimit {
			break
		}
		if seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		ordered = append(ordered, m)
	}

	sectionTitle := title
	if len(activeMeetings) > 0 {
		sectionTitle = fmt.Sprintf("%s（进行中 %d 场）", title, len(activeMeetings))
	}

	var items []wire.Component
	if len(ordered) == 0 {
		emptyMsg := "暂无参会记录。可为任意机器人配置自动参会关键词（或直接邀请机器人入会），单个机器人支持并发参加多场不同会议，同场会议会自动互斥避免 121007 冲突。"
		if botID != "" {
			emptyMsg = "该机器人暂无参会记录。开启自动入会或接受会议邀请后，参会历史与字幕统计会展示在此处（支持并发参加多场不同会议）。"
		}
		items = append(items, wire.Component{
			Type:  wire.ComponentText,
			Key:   sectionKey + "-empty",
			Style: wire.TextStyleSecondary,
			Text:  emptyMsg,
		})
	} else {
		for _, m := range ordered {
			var parts []string
			if botID == "" {
				parts = append(parts, "Bot: "+m.BotID)
			}
			if m.MeetingNo != "" {
				parts = append(parts, "会议号: "+m.MeetingNo)
			}
			parts = append(parts, "状态: "+m.Status)
			parts = append(parts, fmt.Sprintf("字幕行: %d", m.LinesCount))
			if strings.TrimSpace(m.Summary) != "" {
				parts = append(parts, "纪要: 已生成")
			} else {
				parts = append(parts, "纪要: 无")
			}
			if errText := strings.TrimSpace(m.Error); errText != "" {
				parts = append(parts, "异常: "+clipText(proactive.SanitizeOutbound(errText), 120))
			}
			badgeText, badgeTone := meetingBadge(m)
			row := wire.Component{
				Type:     wire.ComponentRow,
				Key:      sectionKey + "-mt-" + m.ID,
				Icon:     wire.NavIconCalendar,
				Title:    firstNonEmpty(m.Topic, m.MeetingNo, m.MeetingID),
				Subtitle: strings.Join(parts, " · "),
				Badge:    &wire.Badge{Text: badgeText, Tone: badgeTone},
			}
			if activeByID[m.ID] {
				leaveTarget := firstNonEmpty(m.MeetingID, m.MeetingNo, m.ID)
				row.Actions = []wire.RowAction{
					{
						Title: "退出会议",
						Role:  "destructive",
						Action: wire.Action{
							ID:      "leave_meeting",
							Confirm: fmt.Sprintf("确认让机器人 %s 退出会议「%s」吗？", m.BotID, firstNonEmpty(m.Topic, m.MeetingNo, leaveTarget)),
							Values: map[string]string{
								"bot_id":     m.BotID,
								"meeting_id": leaveTarget,
							},
						},
					},
				}
			}
			items = append(items, row)
		}
	}
	if includeScanButton {
		items = append(items, wire.Component{
			Type:   wire.ComponentButton,
			Key:    sectionKey + "-scan",
			Title:  "立即检查日历自动入会",
			Role:   "normal",
			Action: &wire.Action{ID: "scan_meetings"},
		})
	}
	return wire.Section{
		Key:   sectionKey,
		Pane:  wire.PaneMain,
		Title: sectionTitle,
		Items: items,
	}
}

func meetingBadge(m store.MeetingRecord) (string, string) {
	if strings.TrimSpace(m.Error) != "" {
		if m.Status == "failed" {
			return "失败", wire.ToneDanger
		}
		return "异常", wire.ToneDanger
	}
	switch m.Status {
	case "active":
		return "进行中", wire.TonePositive
	case "joining":
		return "加入中", wire.ToneCaution
	case "failed":
		return "失败", wire.ToneDanger
	case "ended":
		if strings.TrimSpace(m.Summary) != "" {
			return "已纪要", wire.TonePositive
		}
		return "已结束", wire.ToneNeutral
	default:
		return firstNonEmpty(m.Status, "未知"), wire.ToneNeutral
	}
}

func domainChoices() []wire.Choice {
	return []wire.Choice{
		{Value: "feishu", Title: "国内飞书 (feishu.cn)"},
		{Value: "lark", Title: "国际 Lark (larksuite.com)"},
	}
}

func routeChoices() []wire.Choice {
	return []wire.Choice{
		{Value: store.RoutePerThread, Title: "按话题/线程隔离（推荐）"},
		{Value: store.RoutePerChat, Title: "按群/私聊隔离"},
		{Value: store.RouteNewEach, Title: "每次消息新开对话"},
	}
}

func permitChoices() []wire.Choice {
	return []wire.Choice{
		{Value: store.PermitAskOwner, Title: "私聊 Owner 发授权卡（支持本群永久放行）"},
		{Value: store.PermitOwnerOnly, Title: "仅 Owner 可用"},
		{Value: store.PermitAllowAll, Title: "全员放行"},
	}
}

func ruleModeLabel(mode string) string {
	switch mode {
	case store.ModeShadow:
		return "L1 暗中预研"
	case store.ModeConfirm:
		return "L2 确认卡"
	case store.ModeTriage:
		return "L2.5 智能分诊"
	case store.ModeReply:
		return "L3 自动回复"
	default:
		return mode
	}
}

func registrationBadge(reg store.PendingRegistration, now time.Time) (string, string) {
	switch reg.Status {
	case store.RegStatusCompleted:
		return "已完成", wire.TonePositive
	case store.RegStatusExpired:
		return "已过期", wire.ToneDanger
	case store.RegStatusDenied:
		return "已拒绝", wire.ToneDanger
	case store.RegStatusFailed:
		return "失败", wire.ToneDanger
	default:
		if !reg.ExpiresAt.IsZero() && !now.Before(reg.ExpiresAt) {
			return "已过期", wire.ToneDanger
		}
		return "等待确认", wire.ToneCaution
	}
}

func registrationSubtitle(reg store.PendingRegistration, now time.Time) string {
	switch reg.Status {
	case store.RegStatusCompleted:
		parts := []string{"AppID: " + firstNonEmpty(reg.AppID, "-")}
		if reg.OwnerOpenID != "" {
			parts = append(parts, "Owner: "+reg.OwnerOpenID)
		}
		return strings.Join(parts, " · ")
	case store.RegStatusPending:
		var parts []string
		if reg.UserCode != "" {
			parts = append(parts, "授权码: "+reg.UserCode)
		}
		if !reg.ExpiresAt.IsZero() {
			rem := reg.ExpiresAt.Sub(now)
			if rem > 0 {
				mins := int(rem.Minutes())
				secs := int(rem.Seconds()) % 60
				parts = append(parts, fmt.Sprintf("剩余 %d分%02d秒", mins, secs))
			} else {
				parts = append(parts, "已超时")
			}
		}
		if reg.IntervalSec > 0 {
			parts = append(parts, fmt.Sprintf("自动轮询 %ds", reg.IntervalSec))
		}
		if reg.LastError != "" {
			parts = append(parts, clipText(reg.LastError, 80))
		}
		return strings.Join(parts, " · ")
	default:
		return firstNonEmpty(clipText(reg.LastError, 160), "状态: "+reg.Status)
	}
}

func isHTTPSURL(raw string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "https://")
}

func formatScanMeetingsToast(sum meeting.ScanSummary) string {
	if sum.EnabledAutoJoinBots == 0 {
		return "暂无开启自动入会的已启用机器人；可在单个机器人页面点击「开启自动入会」。"
	}
	var parts []string
	parts = append(parts, fmt.Sprintf("已扫描 %d/%d 个启用自动入会的机器人，本次加入 %d 场会议", sum.ScannedBots, sum.EnabledAutoJoinBots, sum.Joined))
	if sum.RefreshedBots > 0 {
		parts = append(parts, fmt.Sprintf("自动刷新 %d 个日历令牌", sum.RefreshedBots))
	}
	if len(sum.MissingAuthBots) > 0 {
		parts = append(parts, fmt.Sprintf("有 %d 个开启自动入会的机器人尚未授权飞书日历（%s），请在其页面点击一键授权飞书日历", len(sum.MissingAuthBots), strings.Join(sum.MissingAuthBots, ", ")))
	}
	if len(sum.AuthErrorBots) > 0 {
		parts = append(parts, fmt.Sprintf("有 %d 个机器人日历授权异常或已失效（%s），请重新一键授权", len(sum.AuthErrorBots), strings.Join(sum.AuthErrorBots, ", ")))
	}
	return strings.Join(parts, "；")
}

func calendarAuthStateSlug(b store.BotConfig, calAuth store.PendingCalendarAuth, hasCalAuth bool, now time.Time) string {
	if hasCalAuth && calAuth.Status == store.CalAuthStatusPending {
		if !calAuth.ExpiresAt.IsZero() && !now.Before(calAuth.ExpiresAt) {
			return "expired"
		}
		return "pending"
	}
	if b.Meeting.HasCalendarAuth() {
		if !b.Meeting.CalendarTokenExpiresAt.IsZero() && !now.Before(b.Meeting.CalendarTokenExpiresAt) && strings.TrimSpace(b.Meeting.CalendarRefreshToken) == "" {
			return "expired"
		}
		return "authorized"
	}
	if b.Meeting.CalendarAuthError != "" || (hasCalAuth && (calAuth.Status == store.CalAuthStatusFailed || calAuth.Status == store.CalAuthStatusExpired || calAuth.Status == store.CalAuthStatusDenied)) {
		return "needs_reauth"
	}
	return "unauthorized"
}

func calendarAuthDisplay(b store.BotConfig, calAuth store.PendingCalendarAuth, hasCalAuth bool, now time.Time) (string, string, string) {
	if hasCalAuth && calAuth.Status == store.CalAuthStatusPending {
		var parts []string
		if calAuth.UserCode != "" {
			parts = append(parts, "授权码: "+calAuth.UserCode)
		}
		if !calAuth.ExpiresAt.IsZero() {
			rem := calAuth.ExpiresAt.Sub(now)
			if rem > 0 {
				parts = append(parts, fmt.Sprintf("剩余 %d分%02d秒", int(rem.Minutes()), int(rem.Seconds())%60))
			} else {
				parts = append(parts, "已超时")
			}
		}
		if calAuth.IntervalSec > 0 {
			parts = append(parts, fmt.Sprintf("后台自动轮询 %ds", calAuth.IntervalSec))
		}
		if calAuth.LastError != "" {
			parts = append(parts, clipText(calAuth.LastError, 80))
		}
		return "等待日历授权", wire.ToneCaution, firstNonEmpty(strings.Join(parts, " · "), "请打开下方授权链接完成飞书日历扫码确认")
	}

	if b.Meeting.HasCalendarAuth() {
		var parts []string
		if strings.TrimSpace(b.Meeting.CalendarRefreshToken) != "" {
			parts = append(parts, "OAuth 已授权（支持自动刷新）")
		} else {
			parts = append(parts, "已保存手工日历令牌")
		}
		if !b.Meeting.CalendarTokenExpiresAt.IsZero() {
			expStr := b.Meeting.CalendarTokenExpiresAt.UTC().Format("2006-01-02 15:04 UTC")
			if !now.Before(b.Meeting.CalendarTokenExpiresAt) && strings.TrimSpace(b.Meeting.CalendarRefreshToken) == "" {
				parts = append(parts, "已过期 ("+expStr+")，请重新授权")
				return "令牌已过期", wire.ToneDanger, strings.Join(parts, " · ")
			}
			parts = append(parts, "访问令牌有效期至 "+expStr)
		}
		return "日历已授权", wire.TonePositive, strings.Join(parts, " · ")
	}

	if b.Meeting.CalendarAuthError != "" {
		return "需重新授权", wire.ToneDanger, clipText(b.Meeting.CalendarAuthError, 180)
	}
	if hasCalAuth && calAuth.Status != store.CalAuthStatusCompleted {
		return "授权未完成", wire.ToneDanger, firstNonEmpty(clipText(calAuth.LastError, 160), "状态: "+calAuth.Status)
	}
	if strings.TrimSpace(b.AppID) == "" || strings.TrimSpace(b.AppSecret) == "" {
		return "待绑定应用", wire.ToneCaution, "请先绑定机器人的 App ID 与 App Secret，然后点击「一键授权飞书日历」。"
	}
	if b.Meeting.AutoJoin {
		return "未授权（可选）", wire.ToneCaution, "尚未授权飞书日历（可选）；已开启自动加入会议时，仍可由外部触发器按标题规则自动入会，如需定时扫日历可点击「一键授权飞书日历」。"
	}
	return "未授权", wire.ToneCaution, "尚未授权飞书日历（可选）；如需定时扫描日历会议，点击「一键授权飞书日历」扫码即可，也可直接配合外部触发器按规则自动入会。"
}
