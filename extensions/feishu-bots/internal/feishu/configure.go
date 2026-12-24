package feishu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const (
	// CodeVersionUnderReview is returned by POST /applications/:app_id/publish when
	// a version is already submitted for review.
	CodeVersionUnderReview = 210302
)

// BaseConfigureEvents are subscribed over WebSocket long connection for every bot.
var BaseConfigureEvents = []string{
	"im.message.receive_v1",
	"im.chat.member.bot.added_v1",
}

// MeetingConfigureEvents are subscribed when meeting support is enabled.
var MeetingConfigureEvents = []string{
	"vc.bot.meeting_invited_v1",
	"vc.bot.meeting_ended_v1",
	"vc.bot.meeting_activity_v1",
}

// AutoConfigureOpts controls automatic Open Platform app configuration and publish.
type AutoConfigureOpts struct {
	BotName           string
	Region            string // "feishu" or "lark" (used for developer console links)
	EnableGroupAllMsg bool
	EnableMeeting     bool
	EnableCalendar    bool   // opt-in calendar user scopes (default false)
	OwnerOpenID       string // optional: send a best-effort welcome DM after publish
}

// ConfigureReport summarizes the outcome of AutoConfigure.
// AutoConfigure is strictly best-effort and never blocks saving credentials or starting the runner.
type ConfigureReport struct {
	Configured     bool   `json:"configured"`
	Published      bool   `json:"published"`
	UnderReview    bool   `json:"under_review,omitempty"`
	VersionID      string `json:"version_id,omitempty"`
	Greeted        bool   `json:"greeted,omitempty"`
	ConsoleURL     string `json:"console_url,omitempty"`
	ErrorCode      int    `json:"error_code,omitempty"`
	Note           string `json:"note"`
	DiagnosticText string `json:"diagnostic_text,omitempty"`
}

// AutoConfigure configures scopes, WebSocket long-connection events, and card callbacks via
// PATCH /open-apis/application/v7/applications/:app_id/config, submits a version via
// POST /open-apis/application/v7/applications/:app_id/publish, and best-effort greets OwnerOpenID.
func (c *Client) AutoConfigure(ctx context.Context, opts AutoConfigureOpts) ConfigureReport {
	region := opts.Region
	if strings.TrimSpace(region) == "" {
		if strings.Contains(strings.ToLower(c.domain), "larksuite") {
			region = "lark"
		} else {
			region = "feishu"
		}
	}
	consoleURL := AppConsoleURL(region, c.appID)
	rep := ConfigureReport{ConsoleURL: consoleURL}
	if strings.TrimSpace(c.appID) == "" {
		rep.Note = "跳过自动配置：缺少 App ID。"
		return rep
	}

	spec := BeginSpec{
		EnableGroupAllMsg: opts.EnableGroupAllMsg,
		EnableMeeting:     opts.EnableMeeting,
		EnableCalendar:    opts.EnableCalendar,
	}
	tenantScopes := ScopesForSpec(spec)
	userScopes := UserScopesForSpec(spec)
	addScopes := tokenScopesPayload(tenantScopes, "tenant")
	addScopes = append(addScopes, tokenScopesPayload(filterAppConfigUserScopes(userScopes), "user")...)

	events := append([]string(nil), BaseConfigureEvents...)
	if opts.EnableMeeting {
		events = append(events, MeetingConfigureEvents...)
	}
	events = uniqueNonEmpty(events)

	configBody := map[string]any{
		"scope": map[string]any{
			"add_scopes": addScopes,
		},
		"event": map[string]any{
			"subscription_type": "websocket",
			"add_events":        events,
		},
		"callback": map[string]any{
			"callback_type": "websocket",
			"add_callbacks": []string{CallbackCardAction},
		},
	}

	configPath := "/open-apis/application/v7/applications/" + url.PathEscape(c.appID) + "/config"
	if err := c.call(ctx, "auto_configure", http.MethodPatch, configPath, configBody, nil); err != nil {
		rep.ErrorCode, rep.DiagnosticText = describeConfigureError("自动配置权限与长连接事件失败", err, consoleURL)
		rep.Note = rep.DiagnosticText
		c.tryGreetOwner(ctx, opts, &rep)
		return rep
	}
	rep.Configured = true

	remark := "Persona 飞书多机器人自动配置"
	if name := strings.TrimSpace(opts.BotName); name != "" {
		remark = "Persona 机器人 " + name
	}
	pubBody := map[string]any{
		"remark":    remark,
		"changelog": "Automatically configured scopes, WebSocket events, and card callbacks via Persona feishu-bots",
	}
	var pubOut struct {
		VersionID string `json:"version_id"`
	}
	publishPath := "/open-apis/application/v7/applications/" + url.PathEscape(c.appID) + "/publish"
	if err := c.call(ctx, "auto_publish", http.MethodPost, publishPath, pubBody, &pubOut); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == CodeVersionUnderReview {
			rep.Published = true
			rep.UnderReview = true
			rep.Note = fmt.Sprintf("已自动配置权限与长连接事件；应用版本已在审核中（210302），审核通过后即可生效。开放平台：%s", consoleURL)
		} else {
			rep.ErrorCode, rep.DiagnosticText = describeConfigureError("已配置权限与长连接事件，但自动提交发布失败", err, consoleURL)
			rep.Note = rep.DiagnosticText
		}
	} else {
		rep.Published = true
		rep.VersionID = strings.TrimSpace(pubOut.VersionID)
		if rep.VersionID != "" {
			rep.Note = fmt.Sprintf("已自动配置权限、WebSocket 长连接事件并提交发布（版本 %s）。", rep.VersionID)
		} else {
			rep.Note = "已自动配置权限、WebSocket 长连接事件并提交发布。"
		}
	}

	c.tryGreetOwner(ctx, opts, &rep)
	return rep
}

func (c *Client) tryGreetOwner(ctx context.Context, opts AutoConfigureOpts, rep *ConfigureReport) {
	openID := strings.TrimSpace(opts.OwnerOpenID)
	if openID == "" {
		return
	}
	name := strings.TrimSpace(opts.BotName)
	if name == "" {
		name = "飞书机器人"
	}
	msg := fmt.Sprintf("你好，机器人「%s」已通过一键授权完成绑定并接入 Persona，现在可以直接给我发消息或拉我进群。", name)
	uuid := "feishubots-welcome-" + c.appID
	if len(uuid) > 50 {
		uuid = uuid[:50]
	}
	if _, err := c.SendMessage(ctx, "open_id", openID, "text", TextContent(msg), uuid); err == nil {
		rep.Greeted = true
	}
}

func tokenScopesPayload(names []string, tokenType string) []map[string]string {
	out := make([]map[string]string, 0, len(names))
	for _, n := range names {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			out = append(out, map[string]string{
				"scope_name": trimmed,
				"token_type": tokenType,
			})
		}
	}
	return out
}

// filterAppConfigUserScopes strips OAuth-only pseudo-scopes such as offline_access
// that are passed in device_authorization requests but rejected by Open Platform add_scopes.
func filterAppConfigUserScopes(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range uniqueNonEmpty(names) {
		if strings.EqualFold(n, ScopeOfflineAccess) {
			continue
		}
		out = append(out, n)
	}
	return out
}

func describeConfigureError(stage string, err error, consoleURL string) (int, string) {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case 230002, 230003, 99991672, 99991676:
			return apiErr.Code, fmt.Sprintf("%s（缺少应用自配置权限 code=%d），机器人凭据已保存并启动连接；请在开放平台检查权限、长连接事件订阅并手动发布：%s", stage, apiErr.Code, consoleURL)
		case 210041:
			return apiErr.Code, fmt.Sprintf("%s（未开启机器人能力 code=%d），机器人凭据已保存；请在开放平台开启机器人能力并发布：%s", stage, apiErr.Code, consoleURL)
		default:
			return apiErr.Code, fmt.Sprintf("%s（code=%d %s），机器人凭据已保存并启动连接；可在开放平台核对配置与发布状态：%s", stage, apiErr.Code, apiErr.Msg, consoleURL)
		}
	}
	return 0, fmt.Sprintf("%s（%v），机器人凭据已保存并启动连接；可在开放平台核对配置与发布状态：%s", stage, err, consoleURL)
}
