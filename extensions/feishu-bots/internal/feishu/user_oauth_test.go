package feishu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestUserOAuthDeviceBeginFallbackPollAndRefreshRotation(t *testing.T) {
	var (
		mu             sync.Mutex
		beginScopes    []string
		pollHits       atomic.Int32
		refreshTokens  []string
		gotBasicHeader string
	)

	accountsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != DeviceAuthPath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		user, pass, ok := r.BasicAuth()
		if !ok || user != "cli_cal_1" || pass != "sec_cal_1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = r.ParseForm()
		scope := r.Form.Get("scope")
		mu.Lock()
		gotBasicHeader = r.Header.Get("Authorization")
		beginScopes = append(beginScopes, scope)
		mu.Unlock()

		// First attempt (calendar:calendar:readonly) returns invalid_scope -> client must fall back.
		if strings.Contains(scope, ScopeCalendarReadonly) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_scope"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code":               "dev_cal_secret_1",
			"user_code":                 "CAL-9999",
			"verification_uri_complete": "https://accounts.feishu.cn/oauth/v1/device?user_code=CAL-9999",
			"expires_in":                600,
			"interval":                  5,
		})
	}))
	defer accountsSrv.Close()

	openSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != UserOAuthTokenPath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch body["grant_type"] {
		case deviceCodeGrantType:
			n := pollHits.Add(1)
			switch n {
			case 1:
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
			case 2:
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "slow_down"})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":               0,
					"access_token":       "u_cal_access_1",
					"refresh_token":      "u_cal_refresh_1",
					"expires_in":         7200,
					"refresh_expires_in": 2592000,
					"scope":              "offline_access calendar:calendar:read calendar:calendar.event:read",
				})
			}
		case "refresh_token":
			rt := body["refresh_token"]
			mu.Lock()
			refreshTokens = append(refreshTokens, rt)
			mu.Unlock()
			switch rt {
			case "u_cal_refresh_1":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":          0,
					"access_token":  "u_cal_access_2",
					"refresh_token": "u_cal_refresh_2",
					"expires_in":    7200,
				})
			case "u_cal_refresh_expired":
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":  20037,
					"error": "invalid_grant",
				})
			default:
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 20064})
			}
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer openSrv.Close()

	fixedNow := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	oauth := NewUserOAuthClient().WithHosts(accountsSrv.URL, openSrv.URL).WithNow(func() time.Time { return fixedNow })

	ch, err := oauth.BeginCalendarDeviceAuth(context.Background(), "feishu", "cli_cal_1", "sec_cal_1")
	if err != nil {
		t.Fatalf("BeginCalendarDeviceAuth failed: %v", err)
	}
	if ch.DeviceCode != "dev_cal_secret_1" || ch.UserCode != "CAL-9999" || !strings.Contains(ch.VerificationURL, "CAL-9999") {
		t.Fatalf("unexpected device challenge: %+v", ch)
	}
	mu.Lock()
	gotScopes := append([]string(nil), beginScopes...)
	basic := gotBasicHeader
	mu.Unlock()
	if !strings.HasPrefix(basic, "Basic ") {
		t.Fatalf("expected Basic auth header, got %q", basic)
	}
	if len(gotScopes) != 2 || !strings.Contains(gotScopes[0], ScopeCalendarReadonly) || !strings.Contains(gotScopes[1], ScopeCalendarEventRead) {
		t.Fatalf("expected primary -> fallback scope sequence, got %v", gotScopes)
	}

	p1, err := oauth.PollDeviceAuth(context.Background(), "feishu", "cli_cal_1", "sec_cal_1", ch.DeviceCode)
	if err != nil || p1.Status != DeviceAuthPending {
		t.Fatalf("poll 1 = %+v, %v; want pending", p1, err)
	}
	p2, err := oauth.PollDeviceAuth(context.Background(), "feishu", "cli_cal_1", "sec_cal_1", ch.DeviceCode)
	if err != nil || p2.Status != DeviceAuthSlowDown {
		t.Fatalf("poll 2 = %+v, %v; want slow_down", p2, err)
	}
	p3, err := oauth.PollDeviceAuth(context.Background(), "feishu", "cli_cal_1", "sec_cal_1", ch.DeviceCode)
	if err != nil || p3.Status != DeviceAuthDone {
		t.Fatalf("poll 3 = %+v, %v; want done", p3, err)
	}
	if p3.Token.AccessToken != "u_cal_access_1" || p3.Token.RefreshToken != "u_cal_refresh_1" || !p3.Token.ExpiresAt.Equal(fixedNow.Add(2*time.Hour)) {
		t.Fatalf("unexpected token: %+v", p3.Token)
	}

	// Refresh rotates refresh_token.
	refreshed, err := oauth.RefreshUserToken(context.Background(), "feishu", "cli_cal_1", "sec_cal_1", "u_cal_refresh_1")
	if err != nil {
		t.Fatalf("RefreshUserToken failed: %v", err)
	}
	if refreshed.AccessToken != "u_cal_access_2" || refreshed.RefreshToken != "u_cal_refresh_2" {
		t.Fatalf("unexpected refreshed token: %+v", refreshed)
	}

	// Invalid grant codes (20037 / 20064 / 20073 / 20074) are classified via IsInvalidGrant.
	for _, rt := range []string{"u_cal_refresh_expired", "u_cal_refresh_other"} {
		_, err := oauth.RefreshUserToken(context.Background(), "feishu", "cli_cal_1", "sec_cal_1", rt)
		if !IsInvalidGrant(err) {
			t.Fatalf("RefreshUserToken(%s) err = %v; want IsInvalidGrant=true", rt, err)
		}
	}
}
