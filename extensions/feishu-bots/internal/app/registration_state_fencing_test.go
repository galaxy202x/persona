package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type registrationPollControl struct {
	entered          chan struct{}
	release          chan struct{}
	onPoll           func()
	configureEntered chan struct{}
	configureRelease chan struct{}
	configureOnce    sync.Once
}

func newRegistrationFenceService(t *testing.T, ctl *registrationPollControl) (*Service, *store.Store, context.Context) {
	t.Helper()
	accounts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.Form.Get("action") {
		case "begin":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":               "dev_fence",
				"user_code":                 "FENCE-1",
				"verification_uri_complete": "https://open.feishu.cn/oauth/v1/app/registration?user_code=FENCE-1",
				"expires_in":                600,
				"interval":                  60,
			})
		case "poll":
			select {
			case ctl.entered <- struct{}{}:
			default:
			}
			<-ctl.release
			if ctl.onPoll != nil {
				ctl.onPoll()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"client_id":     "cli_reg_new",
				"client_secret": "sec_reg_new",
				"user_info": map[string]any{
					"open_id":      "ou_reg_owner",
					"tenant_brand": "feishu",
				},
			})
		}
	}))
	t.Cleanup(accounts.Close)

	openAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && ctl.configureEntered != nil {
			ctl.configureOnce.Do(func() { close(ctl.configureEntered) })
			<-ctl.configureRelease
		}
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_fence", "expire": 7200})
		case "/open-apis/bot/v3/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]string{"open_id": "ou_bot", "app_name": "Bot"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(openAPI.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	svc := New("0.1.22", nil).
		WithRegistrar(feishu.NewRegistrar().WithHost(accounts.URL)).
		WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
			return feishu.NewClient(appID, appSecret, domain).WithBaseURL(openAPI.URL)
		})
	prog := svc.Program()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.22", DataDir: t.TempDir()},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	svc.stopRegistrationPoller("reg-bot")
	return svc, svc.store, ctx
}

func TestPollRegistrationDoesNotResurrectDeletedBotOrRegistration(t *testing.T) {
	ctl := &registrationPollControl{entered: make(chan struct{}, 1), release: make(chan struct{})}
	svc, st, ctx := newRegistrationFenceService(t, ctl)
	if _, err := st.UpsertBot(store.BotConfig{ID: "reg-bot", Name: "Reg Bot"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartRegistration(ctx, RegisterStartOpts{BotID: "reg-bot"}); err != nil {
		t.Fatalf("StartRegistration failed: %v", err)
	}
	svc.stopRegistrationPoller("reg-bot")

	type pollResult struct {
		reg store.PendingRegistration
		ok  bool
		err error
	}
	done := make(chan pollResult, 1)
	go func() {
		reg, ok, err := svc.PollRegistrationOnce(ctx, "reg-bot")
		done <- pollResult{reg, ok, err}
	}()
	<-ctl.entered
	if _, err := st.DeleteBot("reg-bot"); err != nil {
		t.Fatalf("DeleteBot failed: %v", err)
	}
	close(ctl.release)
	<-done

	if _, exists := st.GetBot("reg-bot"); exists {
		t.Fatal("deleted bot was resurrected by stale PollRegistrationOnce")
	}
	if _, exists := st.GetRegistration("reg-bot"); exists {
		t.Fatal("deleted registration was recreated by stale PollRegistrationOnce")
	}
}

func TestPollRegistrationFencesConcurrentAppRebindAndPreservesEdits(t *testing.T) {
	var svc *Service
	var st *store.Store
	ctl := &registrationPollControl{entered: make(chan struct{}, 1), release: make(chan struct{})}
	ctl.onPoll = func() {
		cur, ok := st.GetBot("reg-bot")
		if !ok {
			t.Errorf("bot missing during poll")
			return
		}
		cur.AppID = "cli_manual_new"
		cur.AppSecret = "sec_manual_new"
		cur.Name = "Edited During Poll"
		cur.SystemPrompt = "keep this prompt"
		if _, err := st.UpsertBot(cur); err != nil {
			t.Errorf("concurrent UpsertBot failed: %v", err)
		}
	}
	svc, st, ctx := newRegistrationFenceService(t, ctl)
	if _, err := st.UpsertBot(store.BotConfig{
		ID:        "reg-bot",
		Name:      "Reg Bot",
		AppID:     "cli_manual_old",
		AppSecret: "sec_manual_old",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartRegistration(ctx, RegisterStartOpts{BotID: "reg-bot"}); err != nil {
		t.Fatalf("StartRegistration failed: %v", err)
	}
	svc.stopRegistrationPoller("reg-bot")

	type pollResult struct {
		reg store.PendingRegistration
		ok  bool
		err error
	}
	done := make(chan pollResult, 1)
	go func() {
		reg, ok, err := svc.PollRegistrationOnce(ctx, "reg-bot")
		done <- pollResult{reg, ok, err}
	}()
	<-ctl.entered
	close(ctl.release)
	<-done

	got, exists := st.GetBot("reg-bot")
	if !exists {
		t.Fatal("expected bot to exist")
	}
	if got.AppID != "cli_manual_new" || got.AppSecret != "sec_manual_new" {
		t.Fatalf("stale registration overwrote rebound credentials: app_id=%q secret=%q", got.AppID, got.AppSecret)
	}
	if got.Name != "Edited During Poll" || got.SystemPrompt != "keep this prompt" {
		t.Fatalf("stale registration overwrote concurrent edits: %+v", got)
	}
	reg, hasReg := st.GetRegistration("reg-bot")
	if !hasReg || reg.Status != store.RegStatusFailed {
		t.Fatalf("expected failed registration record after AppID rebind, got ok=%v reg=%+v", hasReg, reg)
	}
}

func TestRegistrationFinishNormalizesRegionToDomain(t *testing.T) {
	cases := []struct {
		name       string
		region     string
		wantDomain string
	}{
		{name: "uppercase_lark", region: "LARK", wantDomain: "lark"},
		{name: "uppercase_feishu", region: "FEISHU", wantDomain: "feishu"},
		{name: "empty_region", region: "", wantDomain: "feishu"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctl := &registrationPollControl{entered: make(chan struct{}, 1), release: make(chan struct{})}
			svc, st, ctx := newRegistrationFenceService(t, ctl)
			if _, err := st.UpsertBot(store.BotConfig{ID: "reg-bot", Name: "Reg Bot", Domain: "lark"}); err != nil {
				t.Fatal(err)
			}
			emptyBase := ""
			saved, err := st.SaveRegistration(store.PendingRegistration{
				BotID:       "reg-bot",
				Region:      "feishu",
				Status:      store.RegStatusPending,
				AppID:       "cli_reg_new",
				AppSecret:   "sec_reg_new",
				OwnerOpenID: "ou_reg_owner",
				BaseAppID:   &emptyBase,
				LifecycleID: store.NewID("rg"),
				CreatedAt:   time.Now().UTC(),
			})
			if err != nil {
				t.Fatal(err)
			}
			saved.Region = tc.region
			done, keep, finishErr := svc.finishRegistration(ctx, st, saved)
			if finishErr != nil || !keep || done.Status != store.RegStatusCompleted {
				t.Fatalf("finishRegistration = (%+v, %v, %v), want completed", done, keep, finishErr)
			}
			got, exists := st.GetBot("reg-bot")
			if !exists {
				t.Fatal("bot missing after finishRegistration")
			}
			if got.Domain != tc.wantDomain {
				t.Fatalf("bot domain = %q, want %q", got.Domain, tc.wantDomain)
			}
			if got.AppID != "cli_reg_new" || got.AppSecret != "sec_reg_new" || !got.Enabled {
				t.Fatalf("unexpected bot after finishRegistration: %+v", got)
			}
		})
	}
}

func TestRegistrationCompletionDoesNotResurrectAfterDeleteAndRecreate(t *testing.T) {
	ctl := &registrationPollControl{
		entered:          make(chan struct{}, 1),
		release:          make(chan struct{}),
		configureEntered: make(chan struct{}),
		configureRelease: make(chan struct{}),
	}
	svc, st, ctx := newRegistrationFenceService(t, ctl)
	if _, err := st.UpsertBot(store.BotConfig{ID: "reg-bot", Name: "Reg Bot"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartRegistration(ctx, RegisterStartOpts{BotID: "reg-bot"}); err != nil {
		t.Fatalf("StartRegistration failed: %v", err)
	}
	svc.stopRegistrationPoller("reg-bot")

	type pollResult struct {
		reg store.PendingRegistration
		ok  bool
		err error
	}
	done := make(chan pollResult, 1)
	go func() {
		reg, ok, err := svc.PollRegistrationOnce(ctx, "reg-bot")
		done <- pollResult{reg, ok, err}
	}()
	close(ctl.release)
	released := false
	defer func() {
		if !released {
			close(ctl.configureRelease)
		}
	}()
	<-ctl.configureEntered
	if _, err := st.DeleteBot("reg-bot"); err != nil {
		t.Fatalf("DeleteBot failed: %v", err)
	}
	if _, err := st.UpsertBot(store.BotConfig{ID: "reg-bot", Name: "Recreated Bot"}); err != nil {
		t.Fatalf("recreate UpsertBot failed: %v", err)
	}
	released = true
	close(ctl.configureRelease)
	res := <-done
	if res.ok || res.err != nil {
		t.Fatalf("stale registration completion returned ok=%v err=%v", res.ok, res.err)
	}
	if _, exists := st.GetRegistration("reg-bot"); exists {
		t.Fatal("stale registration completion recreated state for recreated bot")
	}
	got, exists := st.GetBot("reg-bot")
	if !exists {
		t.Fatal("recreated bot missing")
	}
	if got.Name != "Recreated Bot" || got.AppID != "" || got.AppSecret != "" {
		t.Fatalf("stale registration mutated recreated bot: %+v", got)
	}
}

func TestRegistrationFinishRetryAfterAppliedCredentialsCompletes(t *testing.T) {
	ctl := &registrationPollControl{entered: make(chan struct{}, 1), release: make(chan struct{})}
	svc, st, ctx := newRegistrationFenceService(t, ctl)
	if _, err := st.UpsertBot(store.BotConfig{ID: "reg-bot", Name: "Reg Bot"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartRegistration(ctx, RegisterStartOpts{BotID: "reg-bot"}); err != nil {
		t.Fatalf("StartRegistration failed: %v", err)
	}
	svc.stopRegistrationPoller("reg-bot")
	reg, ok := st.GetRegistration("reg-bot")
	if !ok {
		t.Fatal("registration missing after start")
	}
	reg.AppID = "cli_reg_new"
	reg.AppSecret = "sec_reg_new"
	reg.OwnerOpenID = "ou_reg_owner"
	if _, err := st.SaveRegistration(reg); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyRegistrationCredentials(reg.BotID, reg.BaseAppID, reg.AppID, reg.AppSecret, reg.OwnerOpenID, reg.Region, reg.EnableMeeting); err != nil {
		t.Fatalf("simulated prior apply failed: %v", err)
	}
	done, ok, err := svc.PollRegistrationOnce(ctx, "reg-bot")
	if err != nil || !ok || done.Status != store.RegStatusCompleted {
		t.Fatalf("retry after applied credentials = (%+v, %v, %v), want completed", done, ok, err)
	}
	got, exists := st.GetBot("reg-bot")
	if !exists || got.AppID != "cli_reg_new" || got.AppSecret != "sec_reg_new" || !got.Enabled {
		t.Fatalf("unexpected bot after retry: exists=%v cfg=%+v", exists, got)
	}
}
