package feishu

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func decodeAddonsParam(t *testing.T, encoded string) map[string]any {
	t.Helper()
	rawGzip, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("base64url decode addons failed: %v", err)
	}
	gr, err := gzip.NewReader(bytes.NewReader(rawGzip))
	if err != nil {
		t.Fatalf("gzip reader failed: %v", err)
	}
	defer gr.Close()
	rawJSON, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("gzip read failed: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(rawJSON, &out); err != nil {
		t.Fatalf("json unmarshal addons failed: %v (raw=%s)", err, rawJSON)
	}
	return out
}

func extractStringSlice(t *testing.T, v any) []string {
	t.Helper()
	arr, ok := v.([]any)
	if !ok {
		t.Fatalf("expected []any, got %T (%v)", v, v)
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		out = append(out, item.(string))
	}
	return out
}

func TestRegistrarBeginAddonsAndUpgradeAppID(t *testing.T) {
	var mu sync.Mutex
	var forms []url.Values

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != RegistrationPath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm failed: %v", err)
		}
		mu.Lock()
		forms = append(forms, r.Form)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code":               "dev_code_secret_1",
			"user_code":                 "ABCD-1234",
			"verification_uri_complete": "https://accounts.feishu.cn/oauth/v1/app/registration?user_code=ABCD-1234",
			"expire_in":                 600,
			"interval":                  5,
		})
	}))
	defer srv.Close()

	reg := NewRegistrar().WithHost(srv.URL)

	// 1. Minimal base scopes (no group-all-msg, no meeting).
	chBase, err := reg.Begin(context.Background(), BeginSpec{
		AppName: "Hello Bot",
		Region:  "feishu",
	})
	if err != nil {
		t.Fatalf("Begin base failed: %v", err)
	}
	if chBase.DeviceCode != "dev_code_secret_1" || chBase.UserCode != "ABCD-1234" || chBase.ExpiresIn != 600 || chBase.Interval != 5 {
		t.Fatalf("unexpected challenge: %+v", chBase)
	}
	parsedBase, err := url.Parse(chBase.VerificationURL)
	if err != nil {
		t.Fatalf("parse base verification URL: %v", err)
	}
	qBase := parsedBase.Query()
	if qBase.Get("name") != "Hello Bot" || qBase.Get("from") != "sdk" || qBase.Get("tp") != "sdk" {
		t.Fatalf("unexpected query params: %v", qBase)
	}
	addonsBase := decodeAddonsParam(t, qBase.Get("addons"))
	baseScopes := extractStringSlice(t, addonsBase["scopes"].(map[string]any)["tenant"])
	for _, want := range []string{"im:message", "im:message:send_as_bot", "im:message.p2p_msg:readonly", "im:message.group_at_msg:readonly", "im:chat:readonly", "contact:user.base:readonly"} {
		if !slices.Contains(baseScopes, want) {
			t.Errorf("base addons missing scope %q: %v", want, baseScopes)
		}
	}
	for _, forbidden := range []string{ScopeGroupMessage, ScopeGroupMessageIncludeBot, ScopeGroupAtMessageIncludeBot, "vc:meeting.bot.join:write"} {
		if slices.Contains(baseScopes, forbidden) {
			t.Errorf("base addons must not request optional scope %q", forbidden)
		}
	}
	if _, hasUser := addonsBase["scopes"].(map[string]any)["user"]; hasUser {
		t.Errorf("base addons must not request user scopes when EnableMeeting=false: %v", addonsBase["scopes"])
	}
	callbacks := extractStringSlice(t, addonsBase["callbacks"].(map[string]any)["items"])
	if !slices.Contains(callbacks, CallbackCardAction) {
		t.Fatalf("missing card.action.trigger callback: %v", callbacks)
	}

	// 2. Opt-in group-all-msg triple + meeting scopes (EnableCalendar=false by default) + existing app_id upgrade mode.
	chFull, err := reg.Begin(context.Background(), BeginSpec{
		AppName:           "Oncall Bot",
		Region:            "lark",
		AppID:             "cli_existing_123",
		EnableGroupAllMsg: true,
		EnableMeeting:     true,
	})
	if err != nil {
		t.Fatalf("Begin full failed: %v", err)
	}
	parsedFull, err := url.Parse(chFull.VerificationURL)
	if err != nil {
		t.Fatalf("parse full verification URL: %v", err)
	}
	qFull := parsedFull.Query()
	if qFull.Get("clientID") != "cli_existing_123" {
		t.Fatalf("expected clientID=cli_existing_123, got %q", qFull.Get("clientID"))
	}
	addonsFull := decodeAddonsParam(t, qFull.Get("addons"))
	if addonsFull["app_id"] != "cli_existing_123" {
		t.Fatalf("expected app_id in addons payload, got %v", addonsFull["app_id"])
	}
	fullScopes := extractStringSlice(t, addonsFull["scopes"].(map[string]any)["tenant"])
	for _, want := range []string{
		ScopeGroupMessage,
		ScopeGroupMessageIncludeBot,
		ScopeGroupAtMessageIncludeBot,
		"vc:meeting.bot.join:write",
		"vc:meeting.meetingevent:read",
		"vc:meeting:readonly",
		"vc:meeting.message:write",
	} {
		if !slices.Contains(fullScopes, want) {
			t.Errorf("full addons missing opt-in scope %q: %v", want, fullScopes)
		}
	}
	if _, hasUser := addonsFull["scopes"].(map[string]any)["user"]; hasUser {
		t.Errorf("meeting addons must not request calendar user scopes when EnableCalendar=false: %v", addonsFull["scopes"])
	}
	if got := UserScopesForSpec(BeginSpec{EnableMeeting: true}); len(got) != 0 {
		t.Errorf("UserScopesForSpec(EnableMeeting=true, EnableCalendar=false) = %v, want empty", got)
	}

	// 3. Explicit EnableCalendar=true opts into calendar:calendar:readonly under scopes.user.
	chCal, err := reg.Begin(context.Background(), BeginSpec{
		AppName:        "Calendar Bot",
		Region:         "feishu",
		EnableMeeting:  true,
		EnableCalendar: true,
	})
	if err != nil {
		t.Fatalf("Begin calendar opt-in failed: %v", err)
	}
	parsedCal, err := url.Parse(chCal.VerificationURL)
	if err != nil {
		t.Fatalf("parse calendar verification URL: %v", err)
	}
	addonsCal := decodeAddonsParam(t, parsedCal.Query().Get("addons"))
	calUserScopes := extractStringSlice(t, addonsCal["scopes"].(map[string]any)["user"])
	if !slices.Contains(calUserScopes, ScopeCalendarReadonly) {
		t.Errorf("calendar opt-in addons missing user scope %q: %v", ScopeCalendarReadonly, calUserScopes)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(forms) != 3 {
		t.Fatalf("expected 3 begin requests, got %d", len(forms))
	}
	if forms[0].Get("archetype") != "PersonalAgent" || forms[0].Get("auth_method") != "client_secret" || forms[0].Get("request_user_info") != "open_id tenant_brand" {
		t.Fatalf("unexpected begin form fields: %v", forms[0])
	}
	if forms[1].Get("client_id") != "cli_existing_123" || forms[1].Get("app_id") != "cli_existing_123" {
		t.Fatalf("expected upgrade app_id/client_id in begin form, got %v", forms[1])
	}
}

func TestMeetingLauncherURL(t *testing.T) {
	cases := []struct {
		region string
		appID  string
		want   string
	}{
		{region: "feishu", appID: "cli_xxx", want: "https://open.larkoffice.com/page/launcher?clientID=cli_xxx&tp=vc"},
		{region: "", appID: " cli_xxx ", want: "https://open.larkoffice.com/page/launcher?clientID=cli_xxx&tp=vc"},
		{region: "lark", appID: "cli_xxx", want: "https://open.larksuite.com/page/launcher?clientID=cli_xxx&tp=vc"},
		{region: "LARK", appID: "cli_a+b", want: "https://open.larksuite.com/page/launcher?clientID=cli_a%2Bb&tp=vc"},
		{region: "feishu", appID: "", want: ""},
		{region: "lark", appID: "   ", want: ""},
	}
	for _, tc := range cases {
		if got := MeetingLauncherURL(tc.region, tc.appID); got != tc.want {
			t.Errorf("MeetingLauncherURL(%q, %q) = %q, want %q", tc.region, tc.appID, got, tc.want)
		}
	}
}

func TestEncodeAddonsWithUserScopesOmitsUserWhenEmpty(t *testing.T) {
	spec := BeginSpec{EnableMeeting: true}
	if got := UserScopesForSpec(spec); got != nil {
		t.Fatalf("UserScopesForSpec(EnableMeeting=true, EnableCalendar=false) = %v, want nil", got)
	}
	encoded, err := EncodeAddonsWithUserScopes(ScopesForSpec(spec), UserScopesForSpec(spec), []string{CallbackCardAction}, "")
	if err != nil {
		t.Fatalf("EncodeAddonsWithUserScopes failed: %v", err)
	}
	decoded := decodeAddonsParam(t, encoded)
	scopesObj := decoded["scopes"].(map[string]any)
	if _, hasUser := scopesObj["user"]; hasUser {
		t.Fatalf("expected no scopes.user when EnableCalendar=false, got %v", scopesObj)
	}

	specWithCal := BeginSpec{EnableMeeting: true, EnableCalendar: true}
	encodedCal, err := EncodeAddonsWithUserScopes(ScopesForSpec(specWithCal), UserScopesForSpec(specWithCal), []string{CallbackCardAction}, "")
	if err != nil {
		t.Fatalf("EncodeAddonsWithUserScopes with calendar failed: %v", err)
	}
	decodedCal := decodeAddonsParam(t, encodedCal)
	userScopes := extractStringSlice(t, decodedCal["scopes"].(map[string]any)["user"])
	if !slices.Contains(userScopes, ScopeCalendarReadonly) {
		t.Fatalf("expected %q in scopes.user when EnableCalendar=true, got %v", ScopeCalendarReadonly, userScopes)
	}
}

func TestRegistrarPollStatusesHTTP200ErrorsAndDualRegion(t *testing.T) {
	cases := []struct {
		name       string
		body       map[string]any
		wantStatus PollStatus
		wantBrand  string
		wantAppID  string
		wantOpenID string
	}{
		{
			name:       "authorization_pending with HTTP 200",
			body:       map[string]any{"error": "authorization_pending", "user_info": map[string]any{"tenant_brand": "lark"}},
			wantStatus: PollPending,
			wantBrand:  "lark",
		},
		{
			name:       "slow_down with HTTP 200",
			body:       map[string]any{"error": "slow_down"},
			wantStatus: PollSlowDown,
		},
		{
			name:       "expired_token",
			body:       map[string]any{"error": "expired_token"},
			wantStatus: PollExpired,
		},
		{
			name:       "access_denied",
			body:       map[string]any{"error": "access_denied"},
			wantStatus: PollDenied,
		},
		{
			name:       "invalid_grant is terminal invalid",
			body:       map[string]any{"error": "invalid_grant", "error_description": "bad device code", "user_info": map[string]any{"tenant_brand": "lark"}},
			wantStatus: PollInvalid,
			wantBrand:  "lark",
		},
		{
			name:       "empty error without secret stays pending",
			body:       map[string]any{"error": "", "client_id": "cli_provisioning", "user_info": map[string]any{"tenant_brand": "lark"}},
			wantStatus: PollPending,
			wantBrand:  "lark",
			wantAppID:  "cli_provisioning",
		},
		{
			name: "done with credentials and owner open_id",
			body: map[string]any{
				"client_id":     "cli_done_1",
				"client_secret": "sec_done_1",
				"user_info": map[string]any{
					"open_id":      "ou_owner_1",
					"tenant_brand": "feishu",
				},
			},
			wantStatus: PollDone,
			wantBrand:  "feishu",
			wantAppID:  "cli_done_1",
			wantOpenID: "ou_owner_1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK) // Feishu returns HTTP 200 even on protocol errors.
				_ = json.NewEncoder(w).Encode(tc.body)
			}))
			defer srv.Close()

			ticket, err := NewRegistrar().WithHost(srv.URL).Poll(context.Background(), "feishu", "dev_1")
			if err != nil {
				t.Fatalf("Poll returned unexpected transport error: %v", err)
			}
			if ticket.Status != tc.wantStatus {
				t.Fatalf("Status = %q, want %q", ticket.Status, tc.wantStatus)
			}
			if ticket.TenantBrand != tc.wantBrand {
				t.Fatalf("TenantBrand = %q, want %q", ticket.TenantBrand, tc.wantBrand)
			}
			if ticket.AppID != tc.wantAppID {
				t.Fatalf("AppID = %q, want %q", ticket.AppID, tc.wantAppID)
			}
			if ticket.OwnerOpenID != tc.wantOpenID {
				t.Fatalf("OwnerOpenID = %q, want %q", ticket.OwnerOpenID, tc.wantOpenID)
			}
		})
	}
}

func TestRegistrarRefusesRedirects(t *testing.T) {
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var targetHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "redirected"})
			}))
			defer target.Close()

			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+r.URL.Path, code)
			}))
			defer origin.Close()

			reg := NewRegistrar().WithHost(origin.URL)
			if _, err := reg.Begin(context.Background(), BeginSpec{AppName: "Test"}); err == nil || !strings.Contains(err.Error(), "HTTP "+strconv.Itoa(code)) {
				t.Fatalf("Begin error = %v, want HTTP %d redirect refusal", err, code)
			}
			if _, err := reg.Poll(context.Background(), "feishu", "dev_secret_must_not_leak"); err == nil || !strings.Contains(err.Error(), "HTTP "+strconv.Itoa(code)) {
				t.Fatalf("Poll error = %v, want HTTP %d redirect refusal", err, code)
			}
			if targetHits.Load() != 0 {
				t.Fatalf("redirect target received %d hits, want 0", targetHits.Load())
			}
		})
	}
}

func TestClientAutoConfigureSuccessUnderReviewAndPermissionDegrade(t *testing.T) {
	t.Run("full success with meeting events and owner greeting", func(t *testing.T) {
		var mu sync.Mutex
		var gotPatch map[string]any
		var gotPublish bool
		var gotGreet bool

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_1", "expire": 7200})
			case r.Method == http.MethodPatch && r.URL.Path == "/open-apis/application/v7/applications/cli_auto_1/config":
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				gotPatch = body
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			case r.Method == http.MethodPost && r.URL.Path == "/open-apis/application/v7/applications/cli_auto_1/publish":
				mu.Lock()
				gotPublish = true
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"version_id": "v1.0.0"}})
			case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages"):
				mu.Lock()
				gotGreet = true
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_greet"}})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		c := NewClient("cli_auto_1", "sec_1", "feishu").WithBaseURL(srv.URL)
		rep := c.AutoConfigure(context.Background(), AutoConfigureOpts{
			BotName:           "MeetBot",
			Region:            "feishu",
			EnableGroupAllMsg: true,
			EnableMeeting:     true,
			OwnerOpenID:       "ou_owner",
		})
		if !rep.Configured || !rep.Published || rep.UnderReview || rep.VersionID != "v1.0.0" || !rep.Greeted {
			t.Fatalf("unexpected ConfigureReport: %+v", rep)
		}
		mu.Lock()
		defer mu.Unlock()
		if !gotPublish || !gotGreet || gotPatch == nil {
			t.Fatalf("missing expected calls: patch=%v publish=%v greet=%v", gotPatch != nil, gotPublish, gotGreet)
		}
		ev := gotPatch["event"].(map[string]any)
		if ev["subscription_type"] != "websocket" {
			t.Fatalf("subscription_type = %v, want websocket", ev["subscription_type"])
		}
		events := extractStringSlice(t, ev["add_events"])
		for _, want := range []string{"im.message.receive_v1", "im.chat.member.bot.added_v1", "vc.bot.meeting_invited_v1", "vc.bot.meeting_ended_v1", "vc.bot.meeting_activity_v1"} {
			if !slices.Contains(events, want) {
				t.Errorf("add_events missing %q: %v", want, events)
			}
		}
		rawScopes := gotPatch["scope"].(map[string]any)["add_scopes"].([]any)
		for _, item := range rawScopes {
			m := item.(map[string]any)
			if m["scope_name"] == ScopeOfflineAccess {
				t.Errorf("add_scopes must not include offline_access: %v", rawScopes)
			}
			if m["scope_name"] == ScopeCalendarReadonly {
				t.Errorf("add_scopes must not include %q when EnableCalendar=false: %v", ScopeCalendarReadonly, rawScopes)
			}
		}
	})

	t.Run("explicit EnableCalendar=true adds calendar user scope", func(t *testing.T) {
		var mu sync.Mutex
		var gotPatch map[string]any

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_cal", "expire": 7200})
			case r.Method == http.MethodPatch && r.URL.Path == "/open-apis/application/v7/applications/cli_auto_cal/config":
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				gotPatch = body
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			case r.Method == http.MethodPost && r.URL.Path == "/open-apis/application/v7/applications/cli_auto_cal/publish":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"version_id": "v1.0.1"}})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		c := NewClient("cli_auto_cal", "sec_cal", "feishu").WithBaseURL(srv.URL)
		rep := c.AutoConfigure(context.Background(), AutoConfigureOpts{
			BotName:        "CalMeetBot",
			Region:         "feishu",
			EnableMeeting:  true,
			EnableCalendar: true,
		})
		if !rep.Configured || !rep.Published {
			t.Fatalf("unexpected ConfigureReport: %+v", rep)
		}
		mu.Lock()
		defer mu.Unlock()
		rawScopes := gotPatch["scope"].(map[string]any)["add_scopes"].([]any)
		foundCalUser := false
		for _, item := range rawScopes {
			m := item.(map[string]any)
			if m["scope_name"] == ScopeOfflineAccess {
				t.Errorf("add_scopes must not include offline_access: %v", rawScopes)
			}
			if m["scope_name"] == ScopeCalendarReadonly && m["token_type"] == "user" {
				foundCalUser = true
			}
		}
		if !foundCalUser {
			t.Errorf("add_scopes missing user scope %q when EnableCalendar=true: %v", ScopeCalendarReadonly, rawScopes)
		}
	})

	t.Run("210302 already under review counts as published", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_2", "expire": 7200})
			case "/open-apis/application/v7/applications/cli_auto_2/config":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			case "/open-apis/application/v7/applications/cli_auto_2/publish":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": CodeVersionUnderReview, "msg": "version under review"})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		defer srv.Close()

		rep := NewClient("cli_auto_2", "sec_2", "feishu").WithBaseURL(srv.URL).AutoConfigure(context.Background(), AutoConfigureOpts{
			BotName: "ReviewBot",
			Region:  "feishu",
		})
		if !rep.Configured || !rep.Published || !rep.UnderReview {
			t.Fatalf("expected 210302 to be treated as published under review, got %+v", rep)
		}
		if !strings.Contains(rep.Note, "210302") || !strings.Contains(rep.Note, "https://open.feishu.cn/app/cli_auto_2") {
			t.Fatalf("expected clear Chinese diagnostic with console link, got %q", rep.Note)
		}
	})

	t.Run("missing permission degrades gracefully with diagnostic and console link", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_3", "expire": 7200})
			case "/open-apis/application/v7/applications/cli_auto_3/config":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 99991672, "msg": "no patch permission"})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		defer srv.Close()

		rep := NewClient("cli_auto_3", "sec_3", "lark").WithBaseURL(srv.URL).AutoConfigure(context.Background(), AutoConfigureOpts{
			BotName: "LarkBot",
			Region:  "lark",
		})
		if rep.Configured || rep.Published {
			t.Fatalf("expected graceful degrade on missing scope, got %+v", rep)
		}
		if rep.ErrorCode != 99991672 || !strings.Contains(rep.Note, "https://open.larksuite.com/app/cli_auto_3") {
			t.Fatalf("expected diagnostic with lark console URL, got %+v", rep)
		}
	})
}
