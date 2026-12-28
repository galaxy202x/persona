package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func assertValidSplitView(t *testing.T, v *wire.View) {
	t.Helper()
	if v == nil {
		t.Fatal("view is nil")
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("wire.CheckView failed: %v", err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	if err := exttest.CheckView(raw, false); err != nil {
		t.Fatalf("exttest.CheckView failed: %v", err)
	}
	if v.Layout != wire.LayoutSplit {
		t.Fatalf("expected Layout=%q, got %q", wire.LayoutSplit, v.Layout)
	}
	var hasSide, hasMain bool
	for _, sec := range v.Sections {
		if sec.Collapsible == wire.SectionFoldFlagTrue {
			t.Fatalf("section %q has Collapsible=true, which breaks Web ViewBody8 LayoutSplit", sec.Key)
		}
		if sec.Collapsed != wire.SectionFoldFlagDefault {
			t.Fatalf("section %q has Collapsed set (%v)", sec.Key, sec.Collapsed)
		}
		switch sec.Pane {
		case wire.PaneSide:
			hasSide = true
		case wire.PaneMain, "":
			hasMain = true
		}
	}
	if !hasSide || !hasMain {
		t.Fatalf("expected both PaneSide (%v) and PaneMain (%v) sections", hasSide, hasMain)
	}
}

func findSection(v *wire.View, key string) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Key == key {
			return &v.Sections[i]
		}
	}
	return nil
}

func findField(v *wire.View, name string) *wire.Component {
	for i := range v.Sections {
		for j := range v.Sections[i].Items {
			it := &v.Sections[i].Items[j]
			if it.Type == wire.ComponentField && it.Name == name {
				return it
			}
		}
	}
	return nil
}

func findComponentByKey(v *wire.View, key string) *wire.Component {
	for i := range v.Sections {
		for j := range v.Sections[i].Items {
			it := &v.Sections[i].Items[j]
			if it.Key == key {
				return it
			}
		}
	}
	return nil
}

func decodeStateFromView(t *testing.T, v *wire.View) pageState {
	t.Helper()
	var st pageState
	if v.State == "" {
		t.Fatal("expected non-empty View.State")
	}
	if err := json.Unmarshal([]byte(v.State), &st); err != nil {
		t.Fatalf("unmarshal View.State %q: %v", v.State, err)
	}
	return st
}

func newTestUIService(t *testing.T, regSrvURL string) (*Service, ext.Page, context.Context) {
	t.Helper()
	dataDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	svc := New("0.1.5", nil)
	if regSrvURL != "" {
		svc = svc.WithRegistrar(feishu.NewRegistrar().WithHost(regSrvURL))
	}
	prog := svc.Program()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.5", DataDir: dataDir},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	return svc, prog.UI[ExtensionID], ctx
}

func TestUISplitLayoutDefaultSelectionAndSidebarStructure(t *testing.T) {
	svc, page, ctx := newTestUIService(t, "")

	// 1. Empty store: defaults to "new" tab with quick mode, sidebar has Plugin Settings + New Bot + empty guidance.
	vEmpty, err := page.Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Contribution: ExtensionID}})
	if err != nil {
		t.Fatal(err)
	}
	assertValidSplitView(t, vEmpty)
	stEmpty := decodeStateFromView(t, vEmpty)
	if stEmpty.Tab != tabNew || stEmpty.NewMode != newModeQuick {
		t.Fatalf("empty default state = %+v, want tab=new new_mode=quick", stEmpty)
	}
	sidePlugin := findSection(vEmpty, "side-plugin")
	if sidePlugin == nil || sidePlugin.Pane != wire.PaneSide || len(sidePlugin.Items) != 2 {
		t.Fatalf("unexpected side-plugin section: %+v", sidePlugin)
	}
	if sidePlugin.Items[0].Icon != wire.NavIconSettings || sidePlugin.Items[0].Action == nil || sidePlugin.Items[0].Action.Values["tab"] != tabSettings {
		t.Fatalf("first sidebar item must be Plugin Settings: %+v", sidePlugin.Items[0])
	}
	if sidePlugin.Items[1].Icon != wire.NavIconPlus || sidePlugin.Items[1].Action == nil || sidePlugin.Items[1].Action.Values["tab"] != tabNew {
		t.Fatalf("second sidebar item must be New Bot: %+v", sidePlugin.Items[1])
	}
	if findComponentByKey(vEmpty, "side-bots-empty") == nil {
		t.Fatalf("expected empty bot guidance in sidebar")
	}

	// 2. Add two bots: default initial selection picks first bot alphabetically ("alpha-bot").
	if _, err := svc.store.UpsertBot(store.BotConfig{ID: "beta-bot", Name: "Beta Bot", AppID: "cli_beta", AppSecret: "sec_beta", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.UpsertBot(store.BotConfig{ID: "alpha-bot", Name: "Alpha Bot", AppID: "cli_alpha", AppSecret: "sec_alpha", Enabled: false}); err != nil {
		t.Fatal(err)
	}

	vBots, err := page.Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Contribution: ExtensionID}})
	if err != nil {
		t.Fatal(err)
	}
	assertValidSplitView(t, vBots)
	stBots := decodeStateFromView(t, vBots)
	if stBots.Tab != tabBot || stBots.BotID != "alpha-bot" {
		t.Fatalf("expected default selection alpha-bot, got %+v", stBots)
	}
	sideBots := findSection(vBots, "side-bots")
	if sideBots == nil || sideBots.Pane != wire.PaneSide || len(sideBots.Items) != 2 {
		t.Fatalf("expected 2 bot rows in side-bots, got %+v", sideBots)
	}
	if !strings.HasPrefix(sideBots.Items[0].Title, "● ") || sideBots.Items[0].IconColor != "blue" {
		t.Fatalf("expected active selection indicator on alpha-bot row: %+v", sideBots.Items[0])
	}
	if strings.HasPrefix(sideBots.Items[1].Title, "● ") {
		t.Fatalf("inactive bot row should not have active indicator: %+v", sideBots.Items[1])
	}

	// 3. When beta-bot has a pending registration, default initial selection prioritizes beta-bot.
	if _, err := svc.store.SaveRegistration(store.PendingRegistration{
		BotID:           "beta-bot",
		Region:          "feishu",
		DeviceCode:      "dev_pending_beta",
		VerificationURL: "https://accounts.feishu.cn/oauth/v1/app/registration?user_code=BETA-1",
		UserCode:        "BETA-1",
		ExpiresAt:       time.Now().UTC().Add(10 * time.Minute),
		Status:          store.RegStatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	vPending, err := page.Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Contribution: ExtensionID}})
	if err != nil {
		t.Fatal(err)
	}
	assertValidSplitView(t, vPending)
	stPending := decodeStateFromView(t, vPending)
	if stPending.Tab != tabBot || stPending.BotID != "beta-bot" {
		t.Fatalf("expected pending registration bot beta-bot to be selected first, got %+v", stPending)
	}
	if findSection(vPending, "bot-registration") == nil {
		t.Fatalf("expected bot-registration section on beta-bot tab")
	}
	betaRow := findComponentByKey(vPending, "side-bot-beta-bot")
	if betaRow == nil || betaRow.Badge == nil || betaRow.Badge.Text != "等待授权" || betaRow.Badge.Tone != wire.ToneCaution {
		t.Fatalf("expected 等待授权 caution badge on beta-bot sidebar row, got %+v", betaRow)
	}
}

func TestUISettingsSaveAndNewBotDefaultsInheritance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.Form.Get("action") {
		case "begin":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":               "dev_quick_inherit",
				"user_code":                 "INH-1234",
				"verification_uri_complete": "https://accounts.larksuite.com/oauth/v1/app/registration?user_code=INH-1234",
				"expires_in":                600,
				"interval":                  60,
			})
		case "poll":
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
		}
	}))
	defer srv.Close()

	svc, page, ctx := newTestUIService(t, srv.URL)

	// 1. Switch to Plugin Settings tab and verify overview + defaults form.
	resTab, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "select_tab",
			Values:       map[string]string{"tab": tabSettings},
		},
	})
	if err != nil || resTab.View == nil {
		t.Fatalf("select_tab settings failed: %+v, %v", resTab, err)
	}
	assertValidSplitView(t, resTab.View)
	if st := decodeStateFromView(t, resTab.View); st.Tab != tabSettings {
		t.Fatalf("expected tab=settings, got %+v", st)
	}
	if findComponentByKey(resTab.View, "settings-stats") == nil {
		t.Fatal("expected settings-stats stat_grid in Plugin Settings tab")
	}

	// 2. Save plugin global default settings.
	resSave, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resTab.View.State,
			Action:       "save_settings",
			Values: map[string]string{
				"default_domain":        "lark",
				"default_owner_open_id": "ou_default_owner",
				"default_route_mode":    store.RoutePerChat,
				"default_permit_mode":   store.PermitOwnerOnly,
				"default_space":         "global-space",
				"default_launcher":      "global-launcher",
				"default_machine_id":    "global-machine",
				"default_shadow":        "true",
			},
		},
	})
	if err != nil || !strings.Contains(resSave.Toast, "已保存") {
		t.Fatalf("save_settings failed: %+v, %v", resSave, err)
	}
	assertValidSplitView(t, resSave.View)
	if f := findField(resSave.View, "default_domain"); f == nil || f.Value != "lark" {
		t.Fatalf("expected default_domain prefilled as lark, got %+v", f)
	}
	if f := findField(resSave.View, "default_owner_open_id"); f == nil || f.Value != "ou_default_owner" {
		t.Fatalf("expected default_owner_open_id prefilled, got %+v", f)
	}
	if f := findField(resSave.View, "default_shadow"); f == nil || f.Value != "true" {
		t.Fatalf("expected default_shadow prefilled as true, got %+v", f)
	}

	// 3. Switch to New Bot tab -> quick mode prefills plugin defaults.
	resNewQuick, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resSave.View.State,
			Action:       "select_tab",
			Values:       map[string]string{"tab": tabNew},
		},
	})
	if err != nil || resNewQuick.View == nil {
		t.Fatal(err)
	}
	assertValidSplitView(t, resNewQuick.View)
	if f := findField(resNewQuick.View, "quick_domain"); f == nil || f.Value != "lark" {
		t.Fatalf("quick_domain did not inherit default lark: %+v", f)
	}
	if f := findField(resNewQuick.View, "quick_route_mode"); f == nil || f.Value != store.RoutePerChat {
		t.Fatalf("quick_route_mode did not inherit default per_chat: %+v", f)
	}
	if f := findField(resNewQuick.View, "quick_permit_mode"); f == nil || f.Value != store.PermitOwnerOnly {
		t.Fatalf("quick_permit_mode did not inherit default owner_only: %+v", f)
	}

	// 4. Switch New Bot mode to manual -> manual form also prefills all plugin defaults.
	resNewManual, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resNewQuick.View.State,
			Action:       "select_new_mode",
			Values:       map[string]string{"new_mode": newModeManual},
		},
	})
	if err != nil || resNewManual.View == nil {
		t.Fatal(err)
	}
	assertValidSplitView(t, resNewManual.View)
	if st := decodeStateFromView(t, resNewManual.View); st.Tab != tabNew || st.NewMode != newModeManual {
		t.Fatalf("expected manual new mode, got %+v", st)
	}
	for field, want := range map[string]string{
		"domain":         "lark",
		"owner_open_id":  "ou_default_owner",
		"route_mode":     store.RoutePerChat,
		"permit_mode":    store.PermitOwnerOnly,
		"space":          "global-space",
		"launcher":       "global-launcher",
		"machine_id":     "global-machine",
		"default_shadow": "true",
	} {
		if f := findField(resNewManual.View, field); f == nil || f.Value != want {
			t.Fatalf("manual field %q = %+v, want Value=%q", field, f, want)
		}
	}

	// 5. Quick create omitting optional fields -> inherits defaults AND auto-switches to the new bot's tab.
	resQuick, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resNewQuick.View.State,
			Action:       "quick_create_bot",
			Values: map[string]string{
				"quick_bot_id":        "inherited-bot",
				"quick_name":          "Inherited Bot",
				"quick_system_prompt": "Global defaults prompt",
			},
		},
	})
	if err != nil || resQuick.View == nil {
		t.Fatalf("quick_create_bot failed: %+v, %v", resQuick, err)
	}
	assertValidSplitView(t, resQuick.View)
	if st := decodeStateFromView(t, resQuick.View); st.Tab != tabBot || st.BotID != "inherited-bot" {
		t.Fatalf("quick_create_bot must auto-switch to new bot tab, got %+v", st)
	}
	if findSection(resQuick.View, "bot-registration") == nil {
		t.Fatalf("expected bot-registration progress section immediately on new bot tab")
	}
	savedBot, ok := svc.store.GetBot("inherited-bot")
	if !ok {
		t.Fatal("inherited-bot missing in store")
	}
	if savedBot.Domain != "lark" || savedBot.OwnerOpenID != "ou_default_owner" ||
		savedBot.RouteMode != store.RoutePerChat || savedBot.PermitMode != store.PermitOwnerOnly ||
		savedBot.Space != "global-space" || savedBot.Launcher != "global-launcher" ||
		savedBot.MachineID != "global-machine" || !savedBot.DefaultShadow {
		t.Fatalf("quick-created bot did not inherit global defaults: %+v", savedBot)
	}

	// 6. Plugin Settings tab now surfaces the pending registration shortcut row.
	resSettingsPending, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resQuick.View.State,
			Action:       "select_tab",
			Values:       map[string]string{"tab": tabSettings},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertValidSplitView(t, resSettingsPending.View)
	if findComponentByKey(resSettingsPending.View, "settings-pending-inherited-bot") == nil {
		t.Fatalf("expected pending authorization shortcut row in Plugin Settings")
	}
}

func TestUIBotTabPrefillEditRulesMeetingAndDeleteFallback(t *testing.T) {
	svc, page, ctx := newTestUIService(t, "")

	// Seed two bots and per-bot meetings.
	_, err := svc.store.UpsertBot(store.BotConfig{
		ID:            "ops-bot",
		Name:          "Ops Bot",
		Enabled:       false,
		AppID:         "cli_ops_1",
		AppSecret:     "sec_ops_secret",
		Domain:        "feishu",
		OwnerOpenID:   "ou_ops_owner",
		SystemPrompt:  "Initial SRE prompt line 1\nline 2",
		Space:         "ops-space",
		Launcher:      "ops-launcher",
		MachineID:     "ops-node",
		RouteMode:     store.RoutePerThread,
		PermitMode:    store.PermitAskOwner,
		DefaultShadow: true,
		Meeting: store.MeetingConfig{
			AutoJoin:          true,
			AcceptInvites:     true,
			TitleKeywords:     []string{"评审", "周会"},
			ExcludeKeywords:   []string{"1v1"},
			CalendarUserToken: "cal_tok_secret",
			Greeting:          "你好，参会助手已就绪",
			SummaryPrompt:     "列出结论与 TODO",
			QAEnabled:         true,
			WakeKeywords:      []string{"小助", "ops"},
			QACooldownSec:     15,
			Space:             "mt-space",
			Launcher:          "mt-launcher",
			Model:             "fast-model",
			Effort:            "low",
			AckReaction:       "OK",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.store.UpsertBot(store.BotConfig{
		ID:      "second-bot",
		Name:    "Second Bot",
		Enabled: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.store.SaveMeeting(store.MeetingRecord{ID: "mt-ops", BotID: "ops-bot", Topic: "Ops Weekly", Status: "ended", LinesCount: 42}); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.SaveMeeting(store.MeetingRecord{ID: "mt-second", BotID: "second-bot", Topic: "Other Meeting", Status: "ended", LinesCount: 7}); err != nil {
		t.Fatal(err)
	}

	// 1. Select ops-bot tab and verify EVERY basic + meeting field is prefilled (no secrets leaked).
	resSelect, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "select_tab",
			Values:       map[string]string{"tab": tabBot, "bot_id": "ops-bot"},
		},
	})
	if err != nil || resSelect.View == nil {
		t.Fatal(err)
	}
	assertValidSplitView(t, resSelect.View)
	rawView, _ := json.Marshal(resSelect.View)
	if strings.Contains(string(rawView), "sec_ops_secret") || strings.Contains(string(rawView), "cal_tok_secret") {
		t.Fatalf("bot tab view leaked secret values")
	}
	for name, want := range map[string]string{
		"name":                     "Ops Bot",
		"system_prompt":            "Initial SRE prompt line 1\nline 2",
		"domain":                   "feishu",
		"owner_open_id":            "ou_ops_owner",
		"route_mode":               store.RoutePerThread,
		"permit_mode":              store.PermitAskOwner,
		"default_shadow":           "true",
		"space":                    "ops-space",
		"launcher":                 "ops-launcher",
		"machine_id":               "ops-node",
		"app_id":                   "cli_ops_1",
		"meeting_auto_join":        "true",
		"meeting_accept_invites":   "true",
		"meeting_keywords":         "评审, 周会",
		"meeting_exclude_keywords": "1v1",
		"meeting_qa_enabled":       "true",
		"meeting_wake_keywords":    "小助, ops",
		"meeting_qa_cooldown_sec":  "15",
		"meeting_space":            "mt-space",
		"meeting_launcher":         "mt-launcher",
		"meeting_model":            "fast-model",
		"meeting_effort":           "low",
		"meeting_ack_reaction":     "OK",
		"meeting_greeting":         "你好，参会助手已就绪",
		"meeting_summary_prompt":   "列出结论与 TODO",
	} {
		if f := findField(resSelect.View, name); f == nil || f.Value != want {
			t.Fatalf("prefill field %q = %+v, want Value=%q", name, f, want)
		}
	}
	// Console link, tp=vc launcher links, and scoped meeting list (ops-bot only, not second-bot).
	if findComponentByKey(resSelect.View, "bot-console-ops-bot") == nil {
		t.Fatal("expected Feishu console link for bound bot")
	}
	wantOpsVC := "https://open.larkoffice.com/page/launcher?clientID=cli_ops_1&tp=vc"
	if vcTop := findComponentByKey(resSelect.View, "bot-vc-launcher-ops-bot"); vcTop == nil || vcTop.Type != wire.ComponentLink || vcTop.URL != wantOpsVC {
		t.Fatalf("expected overview tp=vc launcher link, got %+v", vcTop)
	}
	if vcMt := findComponentByKey(resSelect.View, "mt-vc-launcher-ops-bot"); vcMt == nil || vcMt.Type != wire.ComponentLink || vcMt.URL != wantOpsVC {
		t.Fatalf("expected meeting config tp=vc launcher link, got %+v", vcMt)
	}
	if findComponentByKey(resSelect.View, "bot-meetings-ops-bot-mt-mt-ops") == nil {
		t.Fatal("expected ops-bot's own meeting record")
	}
	if findComponentByKey(resSelect.View, "bot-meetings-ops-bot-mt-mt-second") != nil {
		t.Fatal("bot tab must not show another bot's meeting record")
	}

	// 2. Save updated basic config & prompt; stay on ops-bot tab and preserve existing AppSecret.
	resEditBasic, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resSelect.View.State,
			Action:       "save_bot",
			Values: map[string]string{
				"bot_id":         "ops-bot",
				"name":           "Ops Bot v2",
				"system_prompt":  "Updated prompt for ops",
				"route_mode":     store.RouteNewEach,
				"permit_mode":    store.PermitAllowAll,
				"default_shadow": "false",
				"space":          "ops-space-v2",
				"app_id":         "cli_ops_1",
				"app_secret":     "",
			},
		},
	})
	if err != nil || !strings.Contains(resEditBasic.Toast, "已保存") {
		t.Fatalf("save_bot update failed: %+v, %v", resEditBasic, err)
	}
	assertValidSplitView(t, resEditBasic.View)
	if st := decodeStateFromView(t, resEditBasic.View); st.Tab != tabBot || st.BotID != "ops-bot" {
		t.Fatalf("expected to stay on ops-bot tab, got %+v", st)
	}
	gotBasic, _ := svc.store.GetBot("ops-bot")
	if gotBasic.Name != "Ops Bot v2" || gotBasic.SystemPrompt != "Updated prompt for ops" ||
		gotBasic.RouteMode != store.RouteNewEach || gotBasic.PermitMode != store.PermitAllowAll ||
		gotBasic.DefaultShadow || gotBasic.Space != "ops-space-v2" || gotBasic.AppSecret != "sec_ops_secret" {
		t.Fatalf("unexpected updated BotConfig: %+v", gotBasic)
	}

	// 3. Save dedicated meeting config via save_bot_meeting (preserving encrypted calendar token when blank).
	resEditMeeting, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resEditBasic.View.State,
			Action:       "save_bot_meeting",
			Values: map[string]string{
				"bot_id":                   "ops-bot",
				"meeting_auto_join":        "false",
				"meeting_accept_invites":   "true",
				"meeting_keywords":         "架构评审",
				"meeting_exclude_keywords": "",
				"meeting_qa_enabled":       "false",
				"meeting_wake_keywords":    "",
				"meeting_qa_cooldown_sec":  "20",
				"meeting_effort":           "medium",
				"meeting_greeting":         "新欢迎语",
				"meeting_summary_prompt":   "新总结模板",
			},
		},
	})
	if err != nil || !strings.Contains(resEditMeeting.Toast, "会议配置") {
		t.Fatalf("save_bot_meeting failed: %+v, %v", resEditMeeting, err)
	}
	assertValidSplitView(t, resEditMeeting.View)
	gotMt, _ := svc.store.GetBot("ops-bot")
	if gotMt.Meeting.AutoJoin || !gotMt.Meeting.AcceptInvites || len(gotMt.Meeting.TitleKeywords) != 1 || gotMt.Meeting.TitleKeywords[0] != "架构评审" ||
		len(gotMt.Meeting.ExcludeKeywords) != 0 || gotMt.Meeting.QAEnabled || gotMt.Meeting.QACooldownSec != 20 ||
		gotMt.Meeting.Effort != "medium" || gotMt.Meeting.Greeting != "新欢迎语" || gotMt.Meeting.SummaryPrompt != "新总结模板" ||
		gotMt.Meeting.CalendarUserToken != "cal_tok_secret" {
		t.Fatalf("unexpected updated MeetingConfig: %+v", gotMt.Meeting)
	}

	// 4. Rule CRUD: save_rule -> edit_rule (prefills rule form) -> toggle_rule -> delete_rule.
	resAddRule, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resEditMeeting.View.State,
			Action:       "save_rule",
			Values: map[string]string{
				"bot_id":                    "ops-bot",
				"rule_id":                   "oncall-triage",
				"rule_name":                 "告警智能分诊",
				"rule_chat_id":              "*",
				"rule_chat_name_pattern":    "(?i)oncall",
				"rule_chat_exclude_pattern": "(?i)solved",
				"rule_pattern":              "(?i)error|panic",
				"rule_mode":                 store.ModeTriage,
				"rule_prompt":               "Focus on root cause",
				"rule_enabled":              "true",
				"rule_trigger_on_join":      "true",
				"rule_include_bots":         "true",
				"rule_cooldown_sec":         "120",
			},
		},
	})
	if err != nil || !strings.Contains(resAddRule.Toast, "已保存规则") {
		t.Fatalf("save_rule failed: %+v, %v", resAddRule, err)
	}
	assertValidSplitView(t, resAddRule.View)
	if findComponentByKey(resAddRule.View, "rule-row-ops-bot-oncall-triage") == nil {
		t.Fatal("expected rule row after save_rule")
	}

	resEditRule, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resAddRule.View.State,
			Action:       "edit_rule",
			Values:       map[string]string{"bot_id": "ops-bot", "rule_id": "oncall-triage"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertValidSplitView(t, resEditRule.View)
	if f := findField(resEditRule.View, "rule_name"); f == nil || f.Value != "告警智能分诊" {
		t.Fatalf("edit_rule did not prefill rule_name: %+v", f)
	}
	if f := findField(resEditRule.View, "rule_cooldown_sec"); f == nil || f.Value != "120" {
		t.Fatalf("edit_rule did not prefill rule_cooldown_sec: %+v", f)
	}

	resToggleRule, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resEditRule.View.State,
			Action:       "toggle_rule",
			Values:       map[string]string{"bot_id": "ops-bot", "rule_id": "oncall-triage"},
		},
	})
	if err != nil || !strings.Contains(resToggleRule.Toast, "已停用规则") {
		t.Fatalf("toggle_rule failed: %+v, %v", resToggleRule, err)
	}
	assertValidSplitView(t, resToggleRule.View)
	gotAfterToggle, _ := svc.store.GetBot("ops-bot")
	if len(gotAfterToggle.Rules) != 1 || gotAfterToggle.Rules[0].Enabled {
		t.Fatalf("expected rule to be disabled after toggle: %+v", gotAfterToggle.Rules)
	}

	resDelRule, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resToggleRule.View.State,
			Action:       "delete_rule",
			Values:       map[string]string{"bot_id": "ops-bot", "rule_id": "oncall-triage"},
		},
	})
	if err != nil || !strings.Contains(resDelRule.Toast, "已删除规则") {
		t.Fatalf("delete_rule failed: %+v, %v", resDelRule, err)
	}
	assertValidSplitView(t, resDelRule.View)
	gotAfterDelRule, _ := svc.store.GetBot("ops-bot")
	if len(gotAfterDelRule.Rules) != 0 {
		t.Fatalf("expected 0 rules after delete_rule, got %+v", gotAfterDelRule.Rules)
	}

	// 5. Delete current bot (ops-bot) -> falls back to next remaining bot (second-bot).
	resDelFirst, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resDelRule.View.State,
			Action:       "delete_bot",
			Values:       map[string]string{"bot_id": "ops-bot"},
		},
	})
	if err != nil || !strings.Contains(resDelFirst.Toast, "已删除机器人") {
		t.Fatalf("delete_bot ops-bot failed: %+v, %v", resDelFirst, err)
	}
	assertValidSplitView(t, resDelFirst.View)
	if st := decodeStateFromView(t, resDelFirst.View); st.Tab != tabBot || st.BotID != "second-bot" {
		t.Fatalf("expected fallback to second-bot after deleting ops-bot, got %+v", st)
	}

	// 6. Delete last remaining bot (second-bot) -> falls back safely to Plugin Settings tab.
	resDelLast, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        resDelFirst.View.State,
			Action:       "delete_bot",
			Values:       map[string]string{"bot_id": "second-bot"},
		},
	})
	if err != nil || !strings.Contains(resDelLast.Toast, "已删除机器人") {
		t.Fatalf("delete_bot second-bot failed: %+v, %v", resDelLast, err)
	}
	assertValidSplitView(t, resDelLast.View)
	if st := decodeStateFromView(t, resDelLast.View); st.Tab != tabSettings {
		t.Fatalf("expected fallback to settings tab after deleting last bot, got %+v", st)
	}
}

func TestUICompletedRegistrationShowsVCLauncherLinkAndLarkRegion(t *testing.T) {
	svc, page, ctx := newTestUIService(t, "")
	if _, err := svc.store.UpsertBot(store.BotConfig{
		ID:        "lark-meet",
		Name:      "Lark Meet Bot",
		AppID:     "cli_lark_vc_1",
		AppSecret: "sec_lark_vc_1",
		Domain:    "lark",
		Enabled:   false,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.SaveRegistration(store.PendingRegistration{
		BotID:         "lark-meet",
		Region:        "lark",
		Status:        store.RegStatusCompleted,
		AppID:         "cli_lark_vc_1",
		EnableMeeting: true,
		ConfigureNote: "已自动配置权限、WebSocket 长连接事件并提交发布。",
	}); err != nil {
		t.Fatal(err)
	}

	view, err := page.Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Contribution: ExtensionID}})
	if err != nil {
		t.Fatal(err)
	}
	assertValidSplitView(t, view)

	wantLarkVC := "https://open.larksuite.com/page/launcher?clientID=cli_lark_vc_1&tp=vc"
	for _, key := range []string{"bot-vc-launcher-lark-meet", "reg-vc-launcher-lark-meet", "mt-vc-launcher-lark-meet"} {
		link := findComponentByKey(view, key)
		if link == nil || link.Type != wire.ComponentLink || link.URL != wantLarkVC || link.Title != "一键开通飞书会议能力 (tp=vc)" {
			t.Fatalf("component %q = %+v, want ComponentLink with URL=%q", key, link, wantLarkVC)
		}
	}
}

func TestUIConcurrentActiveMeetingsRenderAndPreciseLeave(t *testing.T) {
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_ui", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			var body struct {
				JoinIdentify struct {
					MeetingNo string `json:"meeting_no"`
				} `json:"join_identify"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_ui_" + body.JoinIdentify.MeetingNo}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"events": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	svc, page, ctx := newTestUIService(t, "")
	svc.WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
		return feishu.NewClient(appID, appSecret, domain).WithBaseURL(fakeFeishu.URL)
	})

	bot, err := svc.store.UpsertBot(store.BotConfig{
		ID:        "multi-ui-bot",
		Name:      "Multi UI Bot",
		Enabled:   true,
		AppID:     "cli_ui",
		AppSecret: "sec_ui",
		Meeting:   store.MeetingConfig{AutoJoin: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
	rec1, err := svc.meeting.JoinByNumber(ctx, bot, client, "111222333", "", "UI Meeting One")
	if err != nil {
		t.Fatal(err)
	}
	rec2, err := svc.meeting.JoinByNumber(ctx, bot, client, "444555666", "", "UI Meeting Two")
	if err != nil {
		t.Fatal(err)
	}

	view, err := page.Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: ExtensionID,
		State:        ext.EncodeState(pageState{Tab: tabBot, BotID: bot.ID}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertValidSplitView(t, view)

	mtSec := findSection(view, "bot-meetings-"+bot.ID)
	if mtSec == nil {
		t.Fatal("missing bot meetings section")
	}
	if !strings.Contains(mtSec.Title, "进行中 2 场") {
		t.Fatalf("expected meetings section title to show 2 active meetings, got %q", mtSec.Title)
	}
	row1 := findComponentByKey(view, "bot-meetings-"+bot.ID+"-mt-"+rec1.ID)
	row2 := findComponentByKey(view, "bot-meetings-"+bot.ID+"-mt-"+rec2.ID)
	if row1 == nil || row2 == nil {
		t.Fatalf("expected both concurrent active meeting rows rendered, got row1=%v row2=%v", row1 != nil, row2 != nil)
	}
	if len(row1.Actions) != 1 || row1.Actions[0].Action.ID != "leave_meeting" || row1.Actions[0].Action.Values["meeting_id"] != rec1.MeetingID {
		t.Fatalf("unexpected row1 leave action: %+v", row1.Actions)
	}
	if len(row2.Actions) != 1 || row2.Actions[0].Action.ID != "leave_meeting" || row2.Actions[0].Action.Values["meeting_id"] != rec2.MeetingID {
		t.Fatalf("unexpected row2 leave action: %+v", row2.Actions)
	}

	// Verify MCP feishubots_list also reports both active meetings cleanly.
	listRes, err := svc.toolList(json.RawMessage(`{"bot_id":"multi-ui-bot"}`))
	if err != nil {
		t.Fatal(err)
	}
	var listOut struct {
		Bots []struct {
			MeetingStatus struct {
				ActiveMeetingsCount int                   `json:"active_meetings_count"`
				ActiveMeetings      []store.MeetingRecord `json:"active_meetings"`
			} `json:"meeting_status"`
		} `json:"bots"`
	}
	if err := json.Unmarshal([]byte(listRes.Text), &listOut); err != nil {
		t.Fatal(err)
	}
	if len(listOut.Bots) != 1 || listOut.Bots[0].MeetingStatus.ActiveMeetingsCount != 2 || len(listOut.Bots[0].MeetingStatus.ActiveMeetings) != 2 {
		t.Fatalf("unexpected MCP list active meetings: %s", listRes.Text)
	}

	// Trigger precise leave on Meeting One via UI action; Meeting Two must remain active.
	actRes, err := page.Action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: ExtensionID,
		Action:       "leave_meeting",
		State:        view.State,
		Values: map[string]string{
			"bot_id":     bot.ID,
			"meeting_id": rec1.MeetingID,
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertValidSplitView(t, actRes.View)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(svc.meeting.ActiveMeetings(bot.ID)) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	remaining := svc.meeting.ActiveMeetings(bot.ID)
	if len(remaining) != 1 || remaining[0].MeetingID != rec2.MeetingID {
		t.Fatalf("expected only Meeting Two to remain active after UI leave on Meeting One, got %+v", remaining)
	}
	_ = svc.meeting.Leave(ctx, bot.ID, rec2.MeetingID)
}
