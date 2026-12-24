package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const testRegHexKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestRegistrationEndToEndRestartDualRegionSlowDownAndRedaction(t *testing.T) {
	dataDir := t.TempDir()
	const (
		rawDeviceCode = "dev_code_ultra_secret_xyz"
		rawAppSecret  = "app_secret_ultra_secret_xyz"
	)

	var (
		feishuPollHits atomic.Int32
		larkPollHits   atomic.Int32
		autoConfigHits atomic.Int32
		autoPubHits    atomic.Int32
		greetHits      atomic.Int32
	)

	// Domestic accounts server: returns begin challenge, then reports tenant_brand="lark" on first poll.
	feishuAccounts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.Form.Get("action") {
		case "begin":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":               rawDeviceCode,
				"user_code":                 "FEI-8888",
				"verification_uri_complete": "https://accounts.feishu.cn/oauth/v1/app/registration?user_code=FEI-8888",
				"expires_in":                600,
				"interval":                  2,
			})
		case "poll":
			feishuPollHits.Add(1)
			// Tenant is actually on Lark cloud -> return tenant_brand="lark" while pending.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": "authorization_pending",
				"user_info": map[string]any{
					"tenant_brand": "lark",
				},
			})
		}
	}))
	defer feishuAccounts.Close()

	// International accounts server: first poll returns slow_down, second poll returns credentials.
	larkAccounts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("action") != "poll" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		n := larkPollHits.Add(1)
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": "slow_down",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"client_id":     "cli_auto_lark_1",
			"client_secret": rawAppSecret,
			"user_info": map[string]any{
				"open_id":      "ou_lark_owner_1",
				"tenant_brand": "lark",
			},
		})
	}))
	defer larkAccounts.Close()

	// Fake Feishu Open Platform server (handles AutoConfigure + publish + welcome DM + BotInfo).
	openAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_e2e", "expire": 7200})
		case r.Method == http.MethodPatch && r.URL.Path == "/open-apis/application/v7/applications/cli_auto_lark_1/config":
			autoConfigHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case r.Method == http.MethodPost && r.URL.Path == "/open-apis/application/v7/applications/cli_auto_lark_1/publish":
			autoPubHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"version_id": "v2"}})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages"):
			greetHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_hi"}})
		case r.URL.Path == "/open-apis/bot/v3/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]string{"open_id": "ou_bot_1", "app_name": "Hello Bot"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer openAPI.Close()

	hostResolver := func(region string) string {
		if region == "lark" {
			return larkAccounts.URL
		}
		return feishuAccounts.URL
	}
	clientFactory := func(appID, appSecret, domain string) *feishu.Client {
		return feishu.NewClient(appID, appSecret, domain).WithBaseURL(openAPI.URL)
	}

	// Phase 1: Start service #1, initiate registration via MCP feishubots_register_start.
	ctx1, cancel1 := context.WithCancel(context.Background())
	svc1 := New("0.1.4", nil).
		WithRegistrar(feishu.NewRegistrar().WithHostFunc(hostResolver)).
		WithFeishuClientFactory(clientFactory)
	prog1 := svc1.Program()
	initParams := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.4", DataDir: dataDir},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}
	if _, err := prog1.Init(ctx1, initParams, nil); err != nil {
		t.Fatalf("svc1 init failed: %v", err)
	}
	mcp1 := prog1.Namespaces[ext.MCPToolsNamespace]

	// Describe + Do feishubots_register_start (creates draft bot + starts registration in one call).
	startArgs := wire.MCPToolArguments(`{
		"bot_id": "hello-bot",
		"name": "Hello Bot",
		"system_prompt": "Be helpful and concise.",
		"domain": "feishu",
		"enable_group_all_msg": true,
		"enable_meeting": true
	}`)
	descRaw, _ := json.Marshal(wire.MCPToolCallParams{Contribution: "feishubots_register_start", Args: startArgs})
	if _, err := mcp1(ctx1, "describe", descRaw); err != nil {
		t.Fatalf("describe feishubots_register_start failed: %v", err)
	}
	doRaw, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: "feishubots_register_start",
		RequestID:    "reg-req-1",
		Args:         startArgs,
	})
	startResAny, err := mcp1(ctx1, "do", doRaw)
	if err != nil {
		t.Fatalf("do feishubots_register_start failed: %v", err)
	}
	startText := startResAny.(wire.MCPToolCallResult).Text
	if strings.Contains(startText, rawDeviceCode) || strings.Contains(startText, rawAppSecret) {
		t.Fatalf("feishubots_register_start leaked secret: %s", startText)
	}
	if !strings.Contains(startText, `"verification_url"`) || !strings.Contains(startText, `"FEI-8888"`) {
		t.Fatalf("feishubots_register_start missing expected fields: %s", startText)
	}

	// Idempotent replay with same request_id must return cached result without re-calling Begin.
	replayResAny, err := mcp1(ctx1, "do", doRaw)
	if err != nil || replayResAny.(wire.MCPToolCallResult).Text != startText {
		t.Fatalf("replay mismatch: err=%v", err)
	}

	// Verify state.json on disk seals device_code and never stores plaintext.
	rawDisk, err := os.ReadFile(filepath.Join(dataDir, "state.json"))
	if err != nil {
		t.Fatalf("read state.json: %v", err)
	}
	if strings.Contains(string(rawDisk), rawDeviceCode) {
		t.Fatalf("device_code leaked in plaintext on disk: %s", rawDisk)
	}
	if !strings.Contains(string(rawDisk), "sealed:v1:") {
		t.Fatalf("expected sealed ciphertext in state.json: %s", rawDisk)
	}

	// Verify UI view during pending registration validates against wire.CheckView and leaks no secret.
	view1, err := prog1.UI[ExtensionID].Render(ctx1, &ext.UIRequest{UIParams: wire.UIParams{Contribution: ExtensionID}})
	if err != nil {
		t.Fatalf("renderUI pending failed: %v", err)
	}
	if err := wire.CheckView(view1); err != nil {
		t.Fatalf("wire.CheckView failed for pending registration view: %v", err)
	}
	view1JSON, _ := json.Marshal(view1)
	if strings.Contains(string(view1JSON), rawDeviceCode) {
		t.Fatalf("UI view leaked device_code")
	}
	if !strings.Contains(string(view1JSON), "check_register_bot") || !strings.Contains(string(view1JSON), "cancel_register_bot") {
		t.Fatalf("UI view missing check/cancel actions: %s", view1JSON)
	}

	// Simulate extension restart! Cancel svc1 context and boot svc2 from the same dataDir.
	cancel1()

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	svc2 := New("0.1.4", nil).
		WithRegistrar(feishu.NewRegistrar().WithHostFunc(hostResolver)).
		WithFeishuClientFactory(clientFactory)
	prog2 := svc2.Program()
	if _, err := prog2.Init(ctx2, initParams, nil); err != nil {
		t.Fatalf("svc2 init failed: %v", err)
	}
	mcp2 := prog2.Namespaces[ext.MCPToolsNamespace]

	// Poll 1 (via MCP feishubots_register_status with poll=true): hits feishu, auto-corrects region -> lark.
	pollArgs, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution: "feishubots_register_status",
		Args:         wire.MCPToolArguments(`{"bot_id":"hello-bot","poll":true}`),
	})
	st1Any, err := mcp2(ctx2, "call", pollArgs)
	if err != nil {
		t.Fatalf("status poll 1 failed: %v", err)
	}
	var st1 map[string]any
	_ = json.Unmarshal([]byte(st1Any.(wire.MCPToolCallResult).Text), &st1)
	if st1["status"] != "pending" || st1["region"] != "lark" {
		t.Fatalf("expected dual-region auto-correction to lark, got %+v", st1)
	}

	// Poll 2: hits lark, receives slow_down -> interval_sec increases by 5 (2 -> 7).
	st2Any, err := mcp2(ctx2, "call", pollArgs)
	if err != nil {
		t.Fatalf("status poll 2 failed: %v", err)
	}
	var st2 map[string]any
	_ = json.Unmarshal([]byte(st2Any.(wire.MCPToolCallResult).Text), &st2)
	if st2["status"] != "pending" || int(st2["interval_sec"].(float64)) != 7 {
		t.Fatalf("expected slow_down interval 7, got %+v", st2)
	}

	// Poll 3: hits lark, receives credentials -> saves BotConfig, runs AutoConfigure, starts runner!
	st3Any, err := mcp2(ctx2, "call", pollArgs)
	if err != nil {
		t.Fatalf("status poll 3 failed: %v", err)
	}
	st3Text := st3Any.(wire.MCPToolCallResult).Text
	if strings.Contains(st3Text, rawDeviceCode) || strings.Contains(st3Text, rawAppSecret) {
		t.Fatalf("feishubots_register_status leaked secrets: %s", st3Text)
	}
	var st3 map[string]any
	_ = json.Unmarshal([]byte(st3Text), &st3)
	if st3["status"] != "completed" || st3["app_id"] != "cli_auto_lark_1" || st3["owner_open_id"] != "ou_lark_owner_1" {
		t.Fatalf("unexpected completed status: %+v", st3)
	}
	if autoConfigHits.Load() != 1 || autoPubHits.Load() != 1 || greetHits.Load() != 1 {
		t.Fatalf("expected AutoConfigure + publish + greet once each, got config=%d pub=%d greet=%d",
			autoConfigHits.Load(), autoPubHits.Load(), greetHits.Load())
	}

	// Verify BotConfig was populated with AppID, AppSecret, OwnerOpenID, Domain="lark", Enabled=true, and runner started.
	botCfg, ok := svc2.store.GetBot("hello-bot")
	if !ok || !botCfg.Enabled || botCfg.AppID != "cli_auto_lark_1" || botCfg.AppSecret != rawAppSecret || botCfg.OwnerOpenID != "ou_lark_owner_1" || botCfg.Domain != "lark" {
		t.Fatalf("unexpected saved BotConfig: %+v", botCfg)
	}
	if svc2.currentRunner("hello-bot") == nil {
		t.Fatalf("expected WebSocket runner to be started for hello-bot")
	}

	// Verify disk state has NO plaintext device_code or app_secret and completed PendingRegistration cleared secrets.
	rawDiskAfter, err := os.ReadFile(filepath.Join(dataDir, "state.json"))
	if err != nil {
		t.Fatalf("read state.json after completion: %v", err)
	}
	if strings.Contains(string(rawDiskAfter), rawDeviceCode) || strings.Contains(string(rawDiskAfter), rawAppSecret) {
		t.Fatalf("plaintext secret leaked to state.json after completion")
	}
	completedReg, _ := svc2.store.GetRegistration("hello-bot")
	if completedReg.DeviceCode != "" || completedReg.AppSecret != "" {
		t.Fatalf("completed registration must clear DeviceCode and AppSecret, got %+v", completedReg)
	}

	// Verify feishubots_list includes redacted registration summary without secrets.
	listRaw, _ := json.Marshal(wire.MCPToolCallParams{Contribution: "feishubots_list", Args: wire.MCPToolArguments(`{"bot_id":"hello-bot"}`)})
	listResAny, err := mcp2(ctx2, "call", listRaw)
	if err != nil {
		t.Fatalf("feishubots_list failed: %v", err)
	}
	listText := listResAny.(wire.MCPToolCallResult).Text
	if strings.Contains(listText, rawDeviceCode) || strings.Contains(listText, rawAppSecret) {
		t.Fatalf("feishubots_list leaked secrets: %s", listText)
	}
	if !strings.Contains(listText, `"registration"`) || !strings.Contains(listText, `"completed"`) {
		t.Fatalf("feishubots_list missing registration summary: %s", listText)
	}

	// Verify completed UI view also passes wire.CheckView.
	view2, err := prog2.UI[ExtensionID].Render(ctx2, &ext.UIRequest{UIParams: wire.UIParams{Contribution: ExtensionID}})
	if err != nil {
		t.Fatalf("renderUI completed failed: %v", err)
	}
	if err := wire.CheckView(view2); err != nil {
		t.Fatalf("wire.CheckView failed for completed registration view: %v", err)
	}
}

func TestRegistrationInvalidGrantIsTerminalWithoutRegionSwitch(t *testing.T) {
	var mu sync.Mutex
	var polledRegions []string

	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.Form.Get("action") {
		case "begin":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":               "dev_bad_1",
				"verification_uri_complete": "https://accounts.feishu.cn/oauth/v1/app/registration?user_code=BAD",
				"expires_in":                600,
				"interval":                  60,
			})
		case "poll":
			mu.Lock()
			polledRegions = append(polledRegions, "feishu")
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":             "invalid_grant",
				"error_description": "device_code invalid",
				"user_info":         map[string]any{"tenant_brand": "lark"},
			})
		}
	}))
	defer feishuSrv.Close()

	larkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		polledRegions = append(polledRegions, "lark")
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
	}))
	defer larkSrv.Close()

	dataDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := New("0.1.4", nil).WithRegistrar(feishu.NewRegistrar().WithHostFunc(func(region string) string {
		if region == "lark" {
			return larkSrv.URL
		}
		return feishuSrv.URL
	}))
	prog := svc.Program()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.4", DataDir: dataDir},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.UpsertBot(store.BotConfig{ID: "bad-bot", Name: "Bad Bot"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartRegistration(ctx, RegisterStartOpts{BotID: "bad-bot", Region: "feishu"}); err != nil {
		t.Fatal(err)
	}

	reg, ok, err := svc.PollRegistrationOnce(ctx, "bad-bot")
	if err != nil || !ok {
		t.Fatalf("PollRegistrationOnce = %+v, %v, %v", reg, ok, err)
	}
	if reg.Status != store.RegStatusFailed || reg.Region != "feishu" {
		t.Fatalf("invalid_grant must be terminal failed without switching region, got %+v", reg)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(polledRegions) != 1 || polledRegions[0] != "feishu" {
		t.Fatalf("expected only feishu to be polled once, got %v", polledRegions)
	}
}

func TestUIQuickCreateDraftBindCheckAndCancelActions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.Form.Get("action") {
		case "begin":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":               "dev_ui_1",
				"user_code":                 "UI-9999",
				"verification_uri_complete": "https://accounts.feishu.cn/oauth/v1/app/registration?user_code=UI-9999",
				"expires_in":                600,
				"interval":                  60,
			})
		case "poll":
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
		}
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := New("0.1.4", nil).WithRegistrar(feishu.NewRegistrar().WithHost(srv.URL))
	prog := svc.Program()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.4", DataDir: dataDir},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}
	uiPage := prog.UI[ExtensionID]

	// 1. Pre-existing draft bot without AppID/AppSecret should expose "一键扫码绑定应用".
	if _, err := svc.store.UpsertBot(store.BotConfig{ID: "draft-bot", Name: "Draft Bot"}); err != nil {
		t.Fatal(err)
	}
	v0, err := uiPage.Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Contribution: ExtensionID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v0); err != nil {
		t.Fatalf("initial view invalid: %v", err)
	}
	v0JSON, _ := json.Marshal(v0)
	if !strings.Contains(string(v0JSON), "start_register_bot") {
		t.Fatalf("expected start_register_bot row action for unbound draft bot")
	}

	// 2. Quick create bot via primary UI form.
	resQuick, err := uiPage.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "quick_create_bot",
			Values: map[string]string{
				"quick_bot_id":               "quick-bot",
				"quick_name":                 "Quick Bot",
				"quick_system_prompt":        "Fast helper",
				"quick_domain":               "feishu",
				"quick_enable_group_all_msg": "true",
				"quick_enable_meeting":       "false",
			},
		},
	})
	if err != nil || resQuick.View == nil {
		t.Fatalf("quick_create_bot failed: %+v, %v", resQuick, err)
	}
	if err := wire.CheckView(resQuick.View); err != nil {
		t.Fatalf("quick_create_bot returned invalid view: %v", err)
	}
	if !strings.Contains(resQuick.View.State, `"tab":"bot"`) || !strings.Contains(resQuick.View.State, `"bot_id":"quick-bot"`) {
		t.Fatalf("expected quick_create_bot to switch state to quick-bot tab, got %s", resQuick.View.State)
	}

	// 3. Click check_register_bot -> still pending.
	resCheck, err := uiPage.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "check_register_bot",
			Values:       map[string]string{"bot_id": "quick-bot"},
		},
	})
	if err != nil || !strings.Contains(resCheck.Toast, "等待") {
		t.Fatalf("check_register_bot unexpected result: %+v, %v", resCheck, err)
	}
	if err := wire.CheckView(resCheck.View); err != nil {
		t.Fatalf("check_register_bot returned invalid view: %v", err)
	}

	// 4. Click cancel_register_bot -> removes registration.
	resCancel, err := uiPage.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "cancel_register_bot",
			Values:       map[string]string{"bot_id": "quick-bot"},
		},
	})
	if err != nil || !strings.Contains(resCancel.Toast, "已取消") {
		t.Fatalf("cancel_register_bot unexpected result: %+v, %v", resCancel, err)
	}
	if _, exists := svc.store.GetRegistration("quick-bot"); exists {
		t.Fatalf("expected registration to be deleted after cancel")
	}
	if err := wire.CheckView(resCancel.View); err != nil {
		t.Fatalf("cancel_register_bot returned invalid view: %v", err)
	}

	// 5. Click start_register_bot on draft-bot -> starts registration.
	resBind, err := uiPage.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "start_register_bot",
			Values:       map[string]string{"bot_id": "draft-bot"},
		},
	})
	if err != nil || !strings.Contains(resBind.Toast, "授权链接") {
		t.Fatalf("start_register_bot unexpected result: %+v, %v", resBind, err)
	}
	if err := wire.CheckView(resBind.View); err != nil {
		t.Fatalf("start_register_bot returned invalid view: %v", err)
	}

	// Ensure background poller stops cleanly when context is canceled.
	cancel()
	time.Sleep(10 * time.Millisecond)
}

func TestRegistrationFinishRetryDoesNotRePollOrRecreateApp(t *testing.T) {
	var pollCalls atomic.Int32
	var configCalls atomic.Int32

	accountsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pollCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
	}))
	defer accountsSrv.Close()

	openAPISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_retry", "expire": 7200})
		case "/open-apis/application/v7/applications/cli_retry_1/config":
			configCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case "/open-apis/application/v7/applications/cli_retry_1/publish":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"version_id": "v1"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer openAPISrv.Close()

	// Pre-seed state.json with a pending registration that already holds sealed AppID+AppSecret
	// (simulating a crash after Poll succeeded but before BotConfig save completed).
	dataDir := t.TempDir()
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	kr, err := store.NewKeyRing(testRegHexKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertBot(store.BotConfig{ID: "retry-bot", Name: "Retry Bot"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveRegistration(store.PendingRegistration{
		BotID:       "retry-bot",
		Region:      "feishu",
		DeviceCode:  "dev_already_done",
		AppID:       "cli_retry_1",
		AppSecret:   "sec_retry_1",
		OwnerOpenID: "ou_retry_owner",
		ExpiresAt:   time.Now().UTC().Add(5 * time.Minute),
		IntervalSec: 60,
		Status:      store.RegStatusPending,
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := New("0.1.4", nil).
		WithRegistrar(feishu.NewRegistrar().WithHost(accountsSrv.URL)).
		WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
			return feishu.NewClient(appID, appSecret, domain).WithBaseURL(openAPISrv.URL)
		})
	prog := svc.Program()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.4", DataDir: dataDir},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}

	reg, ok, err := svc.PollRegistrationOnce(ctx, "retry-bot")
	if err != nil || !ok || reg.Status != store.RegStatusCompleted {
		t.Fatalf("expected finish retry to complete without re-polling: reg=%+v ok=%v err=%v", reg, ok, err)
	}
	if pollCalls.Load() != 0 {
		t.Fatalf("must not re-poll accounts server when credentials are already stored, got %d poll calls", pollCalls.Load())
	}
	if configCalls.Load() != 1 {
		t.Fatalf("expected AutoConfigure to run once, got %d", configCalls.Load())
	}
	cfg, _ := svc.store.GetBot("retry-bot")
	if cfg.AppID != "cli_retry_1" || cfg.AppSecret != "sec_retry_1" || cfg.OwnerOpenID != "ou_retry_owner" || !cfg.Enabled {
		t.Fatalf("unexpected BotConfig after finish retry: %+v", cfg)
	}
}

func TestBackgroundPollerResumesAfterRestartAndAutoCompletes(t *testing.T) {
	accountsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"client_id":     "cli_bg_1",
			"client_secret": "sec_bg_1",
			"user_info": map[string]any{
				"open_id":      "ou_bg_owner",
				"tenant_brand": "feishu",
			},
		})
	}))
	defer accountsSrv.Close()

	openAPISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_bg", "expire": 7200})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer openAPISrv.Close()

	dataDir := t.TempDir()
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	kr, _ := store.NewKeyRing(testRegHexKey)
	_ = st.SetKeyRing(kr)
	_, _ = st.UpsertBot(store.BotConfig{ID: "bg-bot", Name: "BG Bot"})
	_, err = st.SaveRegistration(store.PendingRegistration{
		BotID:       "bg-bot",
		Region:      "feishu",
		DeviceCode:  "dev_bg_1",
		ExpiresAt:   time.Now().UTC().Add(5 * time.Minute),
		IntervalSec: 1,
		Status:      store.RegStatusPending,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := New("0.1.4", nil).
		WithRegistrar(feishu.NewRegistrar().WithHost(accountsSrv.URL)).
		WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
			return feishu.NewClient(appID, appSecret, domain).WithBaseURL(openAPISrv.URL)
		})
	prog := svc.Program()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.4", DataDir: dataDir},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if reg, ok := svc.store.GetRegistration("bg-bot"); ok && reg.Status == store.RegStatusCompleted {
			cfg, _ := svc.store.GetBot("bg-bot")
			if cfg.AppID == "cli_bg_1" && cfg.OwnerOpenID == "ou_bg_owner" && cfg.Enabled {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	reg, _ := svc.store.GetRegistration("bg-bot")
	t.Fatalf("background poller did not auto-complete registration after restart: %+v", reg)
}
