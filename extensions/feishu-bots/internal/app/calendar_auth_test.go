package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMeetingAutoJoinDefaultsSidebarToggleCalendarOAuthAndMCP(t *testing.T) {
	const (
		rawCalDevCode = "cal_dev_secret_never_leak"
		rawCalAccess  = "cal_access_secret_never_leak"
		rawCalRefresh = "cal_refresh_secret_never_leak"
		rawRegDevCode = "reg_dev_secret_never_leak"
	)

	var (
		calPollHits atomic.Int32
		regBeginHit atomic.Int32
	)

	accountsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case feishu.RegistrationPath:
			regBeginHit.Add(1)
			_ = r.ParseForm()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":               rawRegDevCode,
				"user_code":                 "REG-AUTO",
				"verification_uri_complete": "https://accounts.feishu.cn/oauth/v1/app/registration?user_code=REG-AUTO",
				"expires_in":                600,
				"interval":                  5,
			})
		case feishu.DeviceAuthPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":               rawCalDevCode,
				"user_code":                 "CAL-7788",
				"verification_uri_complete": "https://accounts.feishu.cn/oauth/v1/device?user_code=CAL-7788",
				"expires_in":                600,
				"interval":                  5,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer accountsSrv.Close()

	openSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case feishu.UserOAuthTokenPath:
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["grant_type"] == "urn:ietf:params:oauth:grant-type:device_code" {
				if calPollHits.Add(1) == 1 {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":               0,
					"access_token":       rawCalAccess,
					"refresh_token":      rawCalRefresh,
					"expires_in":         7200,
					"refresh_expires_in": 2592000,
					"scope":              "offline_access calendar:calendar:readonly",
				})
				return
			}
			w.WriteHeader(http.StatusBadRequest)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer openSrv.Close()

	dataDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	svc := New("0.1.7", nil).
		WithRegistrar(feishu.NewRegistrar().WithHost(accountsSrv.URL)).
		WithUserOAuth(feishu.NewUserOAuthClient().WithHosts(accountsSrv.URL, openSrv.URL)).
		WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
			return feishu.NewClient(appID, appSecret, domain).WithBaseURL(openSrv.URL)
		})
	prog := svc.Program()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.7", DataDir: dataDir},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	page := prog.UI[ExtensionID]
	mcpHandler := prog.Namespaces[ext.MCPToolsNamespace]

	// 1. Save plugin-level default meeting settings via UI.
	resSaveSettings, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "save_settings",
			Values: map[string]string{
				"default_meeting_auto_join":        "true",
				"default_meeting_accept_invites":   "true",
				"default_meeting_title_keywords":   "评审, 周会, 评审",
				"default_meeting_exclude_keywords": "1v1, 面试",
			},
		},
	})
	if err != nil || !strings.Contains(resSaveSettings.Toast, "已保存") {
		t.Fatalf("save_settings failed: %+v, %v", resSaveSettings, err)
	}
	assertValidSplitView(t, resSaveSettings.View)
	if f := findField(resSaveSettings.View, "default_meeting_auto_join"); f == nil || f.Value != "true" {
		t.Fatalf("expected default_meeting_auto_join prefilled true, got %+v", f)
	}

	// 2. Verify New Bot tab (both quick and manual modes) prefills meeting defaults.
	resNewQuick, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "select_tab",
			Values:       map[string]string{"tab": tabNew, "new_mode": newModeQuick},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertValidSplitView(t, resNewQuick.View)
	if f := findField(resNewQuick.View, "quick_meeting_auto_join"); f == nil || f.Value != "true" {
		t.Fatalf("quick form missing prefilled quick_meeting_auto_join=true: %+v", f)
	}
	if f := findField(resNewQuick.View, "quick_meeting_keywords"); f == nil || f.Value != "评审, 周会" {
		t.Fatalf("quick form missing prefilled quick_meeting_keywords: %+v", f)
	}
	if f := findField(resNewQuick.View, "quick_enable_calendar"); f == nil || f.Value != "false" {
		t.Fatalf("quick form must expose opt-in quick_enable_calendar defaulting to false: %+v", f)
	}

	resNewManual, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "select_new_mode",
			Values:       map[string]string{"new_mode": newModeManual},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertValidSplitView(t, resNewManual.View)
	if f := findField(resNewManual.View, "meeting_auto_join"); f == nil || f.Value != "true" {
		t.Fatalf("manual form missing prefilled meeting_auto_join=true: %+v", f)
	}

	// 3. Create manual bot with auto-join enabled, check sidebar badge, overview summary, and quick toggle.
	resManualSave, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resNewManual.View.State,
			Action:       "save_bot",
			Values: map[string]string{
				"bot_id":                 "meet-bot",
				"name":                   "会议助手",
				"app_id":                 "cli_meet_1",
				"app_secret":             "sec_meet_1",
				"meeting_auto_join":      "true",
				"meeting_accept_invites": "true",
				"meeting_keywords":       "评审, 复盘",
			},
		},
	})
	if err != nil || !strings.Contains(resManualSave.Toast, "已保存") {
		t.Fatalf("manual save_bot failed: %+v, %v", resManualSave, err)
	}
	assertValidSplitView(t, resManualSave.View)
	sideRow := findComponentByKey(resManualSave.View, "side-bot-meet-bot")
	if sideRow == nil || !strings.Contains(sideRow.Subtitle, "自动入会") {
		t.Fatalf("expected sidebar subtitle to show 自动入会, got %+v", sideRow)
	}
	overviewRow := findComponentByKey(resManualSave.View, "bot-overview-row-meet-bot")
	if overviewRow == nil || !strings.Contains(overviewRow.Subtitle, "自动入会: 已开启（待授权）") || !strings.Contains(overviewRow.Subtitle, "会议邀请: 自动接受") {
		t.Fatalf("unexpected bot overview summary: %+v", overviewRow)
	}
	toggleBtn := findComponentByKey(resManualSave.View, "bot-toggle-autojoin-meet-bot")
	if toggleBtn == nil || toggleBtn.Title != "关闭自动入会" {
		t.Fatalf("expected 关闭自动入会 button, got %+v", toggleBtn)
	}
	wantLauncherURL := "https://open.larkoffice.com/page/launcher?clientID=cli_meet_1&tp=vc"
	if topLink := findComponentByKey(resManualSave.View, "bot-vc-launcher-meet-bot"); topLink == nil || topLink.Type != wire.ComponentLink || topLink.URL != wantLauncherURL || topLink.Title != "一键开通飞书会议能力 (tp=vc)" {
		t.Fatalf("expected top tp=vc launcher link, got %+v", topLink)
	}
	if mtLink := findComponentByKey(resManualSave.View, "mt-vc-launcher-meet-bot"); mtLink == nil || mtLink.Type != wire.ComponentLink || mtLink.URL != wantLauncherURL || mtLink.Title != "一键开通飞书会议能力 (tp=vc)" {
		t.Fatalf("expected meeting config tp=vc launcher link, got %+v", mtLink)
	}
	if calUpgrade := findComponentByKey(resManualSave.View, "btn-cal-scope-upgrade-meet-bot"); calUpgrade == nil || calUpgrade.Action == nil || calUpgrade.Action.ID != "start_register_bot" || calUpgrade.Action.Values["enable_calendar"] != "true" {
		t.Fatalf("expected opt-in calendar scope upgrade button in meeting config, got %+v", calUpgrade)
	}

	// Toggle auto-join OFF -> disable AcceptInvites manually -> toggle ON -> AcceptInvites auto-enabled & tp=vc guidance toast.
	resOff, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resManualSave.View.State,
			Action:       "toggle_meeting_auto_join",
			Values:       map[string]string{"bot_id": "meet-bot"},
		},
	})
	if err != nil || !strings.Contains(resOff.Toast, "关闭自动入会") {
		t.Fatalf("toggle off failed: %+v, %v", resOff, err)
	}
	assertValidSplitView(t, resOff.View)
	if btn := findComponentByKey(resOff.View, "bot-toggle-autojoin-meet-bot"); btn == nil || btn.Title != "开启自动入会" {
		t.Fatalf("expected 开启自动入会 button after toggle off: %+v", btn)
	}

	// Manually disable AcceptInvites so we can verify toggle_meeting_auto_join links it back on.
	curBot, _ := svc.store.GetBot("meet-bot")
	curBot.Meeting.AcceptInvites = false
	if _, err := svc.store.UpsertBot(curBot); err != nil {
		t.Fatal(err)
	}

	resOn, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resOff.View.State,
			Action:       "toggle_meeting_auto_join",
			Values:       map[string]string{"bot_id": "meet-bot"},
		},
	})
	if err != nil || !strings.Contains(resOn.Toast, "一键开通飞书会议能力 (tp=vc)") || !strings.Contains(resOn.Toast, "自动接受会议邀请") {
		t.Fatalf("expected tp=vc launcher guidance toast when toggling on without auth, got %+v, %v", resOn, err)
	}
	assertValidSplitView(t, resOn.View)
	afterToggleOn, _ := svc.store.GetBot("meet-bot")
	if !afterToggleOn.Meeting.AutoJoin || !afterToggleOn.Meeting.AcceptInvites {
		t.Fatalf("expected toggle_meeting_auto_join on to enable both AutoJoin and AcceptInvites, got %+v", afterToggleOn.Meeting)
	}

	// Clicking scan_meetings while meet-bot lacks calendar auth reports explicit missing auth guidance.
	resScanMissing, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resOn.View.State,
			Action:       "scan_meetings",
		},
	})
	if err != nil || !strings.Contains(resScanMissing.Toast, "尚未授权飞书日历") {
		t.Fatalf("expected missing calendar auth toast in scan_meetings, got %+v, %v", resScanMissing, err)
	}

	// 4. One-click Feishu Calendar OAuth via UI: start -> pending link + buttons -> poll pending -> poll completed -> encrypted on disk & redacted in UI/MCP.
	resCalStart, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resOn.View.State,
			Action:       "start_calendar_auth",
			Values:       map[string]string{"bot_id": "meet-bot"},
		},
	})
	if err != nil || !strings.Contains(resCalStart.Toast, "飞书日历授权链接") {
		t.Fatalf("start_calendar_auth failed: %+v, %v", resCalStart, err)
	}
	assertValidSplitView(t, resCalStart.View)
	if link := findComponentByKey(resCalStart.View, "mt-cal-link-meet-bot"); link == nil || !strings.Contains(link.URL, "CAL-7788") {
		t.Fatalf("expected calendar auth verification link in UI, got %+v", link)
	}

	// Check once -> pending.
	resCalPending, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resCalStart.View.State,
			Action:       "check_calendar_auth",
			Values:       map[string]string{"bot_id": "meet-bot"},
		},
	})
	if err != nil || !strings.Contains(resCalPending.Toast, "仍在等待") {
		t.Fatalf("expected pending toast on first check_calendar_auth, got %+v, %v", resCalPending, err)
	}

	// Check again -> completed, tokens saved encrypted.
	resCalDone, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resCalPending.View.State,
			Action:       "check_calendar_auth",
			Values:       map[string]string{"bot_id": "meet-bot"},
		},
	})
	if err != nil || !strings.Contains(resCalDone.Toast, "飞书日历授权成功") {
		t.Fatalf("expected completed toast on second check_calendar_auth, got %+v, %v", resCalDone, err)
	}
	assertValidSplitView(t, resCalDone.View)
	overviewAfterAuth := findComponentByKey(resCalDone.View, "bot-overview-row-meet-bot")
	if overviewAfterAuth == nil || !strings.Contains(overviewAfterAuth.Subtitle, "自动入会: 已开启（日历已授权）") {
		t.Fatalf("expected overview to show 日历已授权, got %+v", overviewAfterAuth)
	}

	// Verify state.json never stores any secret in plaintext.
	rawState, err := os.ReadFile(filepath.Join(dataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{rawCalDevCode, rawCalAccess, rawCalRefresh, "sec_meet_1"} {
		if strings.Contains(string(rawState), secret) {
			t.Fatalf("secret %q leaked to state.json", secret)
		}
	}

	// 5. MCP feishubots_register_start with meeting_auto_join=true implicitly enables enable_meeting and saves title keywords.
	regStartRaw, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: "feishubots_register_start",
		RequestID:    "req-reg-autojoin-1",
		Args: wire.MCPToolArguments(`{
			"bot_id": "mcp-meet-bot",
			"name": "MCP Meet Bot",
			"meeting_auto_join": true,
			"meeting_title_keywords": ["架构", "复盘"]
		}`),
	})
	regRes, err := mcpHandler(ctx, "do", regStartRaw)
	if err != nil {
		t.Fatalf("feishubots_register_start failed: %v", err)
	}
	regText := regRes.(wire.MCPToolCallResult).Text
	if !strings.Contains(regText, `"enable_meeting": true`) || !strings.Contains(regText, `"meeting_auto_join": true`) || !strings.Contains(regText, `"enable_calendar": false`) {
		t.Fatalf("expected implicit enable_meeting, meeting_auto_join, and default enable_calendar=false in register_start output: %s", regText)
	}
	if strings.Contains(regText, rawRegDevCode) {
		t.Fatalf("device_code leaked in feishubots_register_start output")
	}
	// Explicit enable_calendar=true opt-in via MCP feishubots_register_start.
	regCalStartRaw, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: "feishubots_register_start",
		RequestID:    "req-reg-cal-optin-1",
		Args: wire.MCPToolArguments(`{
			"bot_id": "mcp-meet-bot",
			"enable_meeting": true,
			"enable_calendar": true
		}`),
	})
	regCalRes, err := mcpHandler(ctx, "do", regCalStartRaw)
	if err != nil {
		t.Fatalf("feishubots_register_start with enable_calendar=true failed: %v", err)
	}
	if !strings.Contains(regCalRes.(wire.MCPToolCallResult).Text, `"enable_calendar": true`) {
		t.Fatalf("expected enable_calendar=true in register_start output: %s", regCalRes.(wire.MCPToolCallResult).Text)
	}
	if regRec, ok := svc.store.GetRegistration("mcp-meet-bot"); !ok || !regRec.EnableCalendar {
		t.Fatalf("expected saved registration to persist EnableCalendar=true, got %+v", regRec)
	}
	savedMCPBot, ok := svc.store.GetBot("mcp-meet-bot")
	if !ok || !savedMCPBot.Meeting.AutoJoin || !savedMCPBot.Meeting.AcceptInvites || !slices.Equal(savedMCPBot.Meeting.TitleKeywords, []string{"架构", "复盘"}) {
		t.Fatalf("unexpected saved mcp-meet-bot meeting config: %+v", savedMCPBot.Meeting)
	}

	// 6. MCP feishubots_list exposes meeting_status summary and never leaks any token/refresh_token/device_code.
	listRaw, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution: "feishubots_list",
		Args:         wire.MCPToolArguments(`{}`),
	})
	listRes, err := mcpHandler(ctx, "call", listRaw)
	if err != nil {
		t.Fatalf("feishubots_list failed: %v", err)
	}
	listText := listRes.(wire.MCPToolCallResult).Text
	for _, secret := range []string{rawCalDevCode, rawCalAccess, rawCalRefresh, rawRegDevCode, "sec_meet_1"} {
		if strings.Contains(listText, secret) {
			t.Fatalf("secret %q leaked in feishubots_list output: %s", secret, listText)
		}
	}
	for _, want := range []string{
		`"has_calendar_auth": true`,
		`"has_calendar_refresh": true`,
		`"calendar_auth_status": "authorized"`,
		`"default_meeting_auto_join": true`,
	} {
		if !strings.Contains(listText, want) {
			t.Fatalf("expected %s in feishubots_list output: %s", want, listText)
		}
	}
	var listParsed struct {
		Bots []struct {
			ID            string `json:"id"`
			MeetingStatus struct {
				MeetingLauncherURL string `json:"meeting_launcher_url"`
			} `json:"meeting_status"`
		} `json:"bots"`
	}
	if err := json.Unmarshal([]byte(listText), &listParsed); err != nil {
		t.Fatalf("unmarshal feishubots_list output: %v", err)
	}
	var gotMeetLauncher, gotUnboundLauncher string
	for _, b := range listParsed.Bots {
		switch b.ID {
		case "meet-bot":
			gotMeetLauncher = b.MeetingStatus.MeetingLauncherURL
		case "mcp-meet-bot":
			gotUnboundLauncher = b.MeetingStatus.MeetingLauncherURL
		}
	}
	if gotMeetLauncher != wantLauncherURL {
		t.Fatalf("meet-bot meeting_launcher_url = %q, want %q", gotMeetLauncher, wantLauncherURL)
	}
	if gotUnboundLauncher != "" {
		t.Fatalf("unbound mcp-meet-bot should not have meeting_launcher_url, got %q", gotUnboundLauncher)
	}

	// 7. Clear saved calendar auth via UI.
	resClear, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resCalDone.View.State,
			Action:       "clear_calendar_auth",
			Values:       map[string]string{"bot_id": "meet-bot"},
		},
	})
	if err != nil || !strings.Contains(resClear.Toast, "已清除") {
		t.Fatalf("clear_calendar_auth failed: %+v, %v", resClear, err)
	}
	assertValidSplitView(t, resClear.View)
	afterClear, _ := svc.store.GetBot("meet-bot")
	if afterClear.Meeting.HasCalendarAuth() {
		t.Fatalf("expected calendar auth cleared: %+v", afterClear.Meeting)
	}

	// 8. Guard: start_calendar_auth on a bot without AppID/AppSecret shows friendly prompt instead of crashing.
	resUnboundCal, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "start_calendar_auth",
			Values:       map[string]string{"bot_id": "mcp-meet-bot"},
		},
	})
	if err != nil || !strings.Contains(resUnboundCal.Toast, "先完成该机器人的飞书应用绑定") {
		t.Fatalf("expected friendly unbound-app prompt on start_calendar_auth, got %+v, %v", resUnboundCal, err)
	}
	_ = time.Second
}

func setupCalendarPollTestService(t *testing.T, onTokenPoll func()) (*Service, *store.Store) {
	t.Helper()
	accountsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == feishu.DeviceAuthPath {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":               "cal_dev_code_1",
				"user_code":                 "CAL-1111",
				"verification_uri_complete": "https://accounts.feishu.cn/oauth/v1/device?user_code=CAL-1111",
				"expires_in":                600,
				"interval":                  3600,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(accountsSrv.Close)

	openSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == feishu.UserOAuthTokenPath {
			if onTokenPoll != nil {
				onTokenPoll()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":               0,
				"access_token":       "cal_access_fresh",
				"refresh_token":      "cal_refresh_fresh",
				"expires_in":         7200,
				"refresh_expires_in": 2592000,
				"scope":              "offline_access calendar:calendar:readonly",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(openSrv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	svc := New("0.1.7", nil).
		WithUserOAuth(feishu.NewUserOAuthClient().WithHosts(accountsSrv.URL, openSrv.URL))
	prog := svc.Program()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.7", DataDir: t.TempDir()},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if _, err := svc.store.UpsertBot(store.BotConfig{
		ID:        "meet-bot",
		Name:      "Initial Name",
		Enabled:   true,
		Domain:    "feishu",
		AppID:     "cli_old_app",
		AppSecret: "sec_old_app",
		Meeting:   store.MeetingConfig{AutoJoin: false},
	}); err != nil {
		t.Fatalf("seed bot: %v", err)
	}
	if _, err := svc.StartCalendarAuth(ctx, "meet-bot"); err != nil {
		t.Fatalf("StartCalendarAuth: %v", err)
	}
	svc.stopCalAuthPoller("meet-bot")
	return svc, svc.store
}

func TestPollCalendarAuthPreservesConcurrentBotEdits(t *testing.T) {
	var svc *Service
	var st *store.Store
	svc, st = setupCalendarPollTestService(t, func() {
		cur, ok := st.GetBot("meet-bot")
		if !ok {
			t.Errorf("bot missing during poll")
			return
		}
		cur.Name = "Updated Name"
		cur.SystemPrompt = "Updated Prompt"
		cur.Meeting.AutoJoin = true
		if _, err := st.UpsertBot(cur); err != nil {
			t.Errorf("concurrent UpsertBot failed: %v", err)
		}
	})

	auth, ok, err := svc.PollCalendarAuthOnce(context.Background(), "meet-bot")
	if err != nil || !ok || auth.Status != store.CalAuthStatusCompleted {
		t.Fatalf("PollCalendarAuthOnce = (%+v, %v, %v), want completed", auth, ok, err)
	}
	got, exists := st.GetBot("meet-bot")
	if !exists {
		t.Fatal("expected bot to exist")
	}
	if got.Meeting.CalendarUserToken != "cal_access_fresh" || got.Meeting.CalendarRefreshToken != "cal_refresh_fresh" {
		t.Fatalf("calendar tokens not applied: %+v", got.Meeting)
	}
	if got.Name != "Updated Name" || got.SystemPrompt != "Updated Prompt" || !got.Meeting.AutoJoin {
		t.Fatalf("concurrent bot edits were overwritten by stale calendar poll: name=%q prompt=%q auto_join=%v",
			got.Name, got.SystemPrompt, got.Meeting.AutoJoin)
	}
}

func TestPollCalendarAuthDoesNotResurrectDeletedBot(t *testing.T) {
	var svc *Service
	var st *store.Store
	svc, st = setupCalendarPollTestService(t, func() {
		if _, err := st.DeleteBot("meet-bot"); err != nil {
			t.Errorf("concurrent DeleteBot failed: %v", err)
		}
	})

	_, _, err := svc.PollCalendarAuthOnce(context.Background(), "meet-bot")
	if err != nil {
		t.Fatalf("PollCalendarAuthOnce returned unexpected error: %v", err)
	}
	if _, exists := st.GetBot("meet-bot"); exists {
		t.Fatal("deleted bot was resurrected by stale PollCalendarAuthOnce")
	}
	if _, exists := st.GetCalendarAuth("meet-bot"); exists {
		t.Fatal("orphan pending calendar auth record recreated for deleted bot")
	}
}

func TestPollCalendarAuthRejectsTokenWhenAppIDChanged(t *testing.T) {
	var svc *Service
	var st *store.Store
	svc, st = setupCalendarPollTestService(t, func() {
		cur, ok := st.GetBot("meet-bot")
		if !ok {
			t.Errorf("bot missing during poll")
			return
		}
		cur.AppID = "cli_new_app"
		cur.AppSecret = "sec_new_app"
		if _, err := st.UpsertBot(cur); err != nil {
			t.Errorf("concurrent app rebind failed: %v", err)
		}
	})

	auth, ok, err := svc.PollCalendarAuthOnce(context.Background(), "meet-bot")
	if err != nil || !ok {
		t.Fatalf("PollCalendarAuthOnce = (%+v, %v, %v)", auth, ok, err)
	}
	if auth.Status != store.CalAuthStatusFailed {
		t.Fatalf("expected failed calendar auth status after AppID changed mid-poll, got %q", auth.Status)
	}
	got, exists := st.GetBot("meet-bot")
	if !exists {
		t.Fatal("expected bot to exist")
	}
	if got.AppID != "cli_new_app" {
		t.Fatalf("bot AppID reverted to %q, want cli_new_app", got.AppID)
	}
	if got.Meeting.HasCalendarAuth() {
		t.Fatalf("stale old-app calendar token was applied onto rebound bot: %+v", got.Meeting)
	}
}
