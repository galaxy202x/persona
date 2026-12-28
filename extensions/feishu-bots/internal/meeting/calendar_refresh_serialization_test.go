package meeting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func TestCalendarRefreshFencesStaleScanAndRefreshesOnce(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kr, err := store.NewKeyRing(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	bot, err := st.UpsertBot(store.BotConfig{
		ID:        "cal-race-bot",
		Name:      "Calendar Race Bot",
		Enabled:   true,
		AppID:     "cli_cal_race",
		AppSecret: "sec_cal_race",
		Meeting: store.MeetingConfig{
			AutoJoin:               true,
			CalendarUserToken:      "access_old",
			CalendarRefreshToken:   "refresh_old",
			CalendarTokenExpiresAt: now.Add(2 * time.Minute),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case strings.HasSuffix(r.URL.Path, "/calendars/primary"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"calendars": []map[string]any{{"calendar": map[string]any{"calendar_id": "cal_primary"}}}},
			})
		case strings.Contains(r.URL.Path, "/events/instance_view"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer feishuSrv.Close()

	var refreshCalls atomic.Int32
	mgr := NewManager(st, nil, nil)
	mgr.now = func() time.Time { return now }
	mgr.SetCalendarTokenRefresher(func(_ context.Context, got store.BotConfig) (feishu.UserOAuthToken, error) {
		n := refreshCalls.Add(1)
		return feishu.UserOAuthToken{
			AccessToken:  fmt.Sprintf("access_new_%d", n),
			RefreshToken: fmt.Sprintf("refresh_new_%d", n),
			ExpiresAt:    now.Add(2 * time.Hour),
		}, nil
	})
	clientOf := func(b store.BotConfig) *feishu.Client {
		return feishu.NewClient(b.AppID, b.AppSecret, b.Domain).WithBaseURL(feishuSrv.URL)
	}

	// First scan refreshes the expiring token.
	sum1 := mgr.ScanAutoJoinWithSummary(context.Background(), []store.BotConfig{bot}, clientOf)
	if sum1.RefreshedBots != 1 || sum1.ScannedBots != 1 {
		t.Fatalf("first scan summary = %+v, want 1 refreshed and 1 scanned", sum1)
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("refresh calls after first scan = %d, want 1", refreshCalls.Load())
	}

	// A second scan starting from the stale snapshot must observe the fresh token in the store
	// and must neither call the refresher again nor overwrite the rotated pair.
	_ = mgr.ScanAutoJoinWithSummary(context.Background(), []store.BotConfig{bot}, clientOf)
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("stale scan triggered %d refresh calls, want 1", got)
	}
	updated, ok := st.GetBot("cal-race-bot")
	if !ok {
		t.Fatal("bot missing after scans")
	}
	if updated.Meeting.CalendarUserToken != "access_new_1" || updated.Meeting.CalendarRefreshToken != "refresh_new_1" {
		t.Fatalf("stale scan overwrote rotated token pair: %+v", updated.Meeting)
	}
}

func TestCalendarRefreshReactiveRefusalDespiteFreshExpiry(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kr, err := store.NewKeyRing(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 28, 3, 30, 0, 0, time.UTC)
	bot, err := st.UpsertBot(store.BotConfig{
		ID:        "cal-reactive-bot",
		Name:      "Calendar Reactive Bot",
		Enabled:   true,
		AppID:     "cli_reactive",
		AppSecret: "sec_reactive",
		Meeting: store.MeetingConfig{
			AutoJoin:               true,
			CalendarUserToken:      "access_refused",
			CalendarRefreshToken:   "refresh_live",
			CalendarTokenExpiresAt: now.Add(2 * time.Hour),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var refusedHits atomic.Int32
	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case strings.HasSuffix(r.URL.Path, "/calendars/primary"):
			if r.Header.Get("Authorization") != "Bearer access_rotated" {
				refusedHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 99991661, "msg": "token invalid"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"calendars": []map[string]any{{"calendar": map[string]any{"calendar_id": "cal_primary"}}}},
			})
		case strings.Contains(r.URL.Path, "/events/instance_view"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer feishuSrv.Close()

	var refreshCalls atomic.Int32
	mgr := NewManager(st, nil, nil)
	mgr.now = func() time.Time { return now }
	mgr.SetCalendarTokenRefresher(func(_ context.Context, got store.BotConfig) (feishu.UserOAuthToken, error) {
		refreshCalls.Add(1)
		return feishu.UserOAuthToken{
			AccessToken:  "access_rotated",
			RefreshToken: "refresh_rotated",
			ExpiresAt:    now.Add(2 * time.Hour),
		}, nil
	})
	clientOf := func(b store.BotConfig) *feishu.Client {
		return feishu.NewClient(b.AppID, b.AppSecret, b.Domain).WithBaseURL(feishuSrv.URL)
	}

	sum := mgr.ScanAutoJoinWithSummary(context.Background(), []store.BotConfig{bot}, clientOf)
	if sum.RefreshedBots != 1 || sum.ScannedBots != 1 || len(sum.AuthErrorBots) != 0 {
		t.Fatalf("reactive refresh summary = %+v, want refreshed and scanned without auth errors", sum)
	}
	if refusedHits.Load() != 1 || refreshCalls.Load() != 1 {
		t.Fatalf("refusedHits=%d refreshCalls=%d, want 1 and 1", refusedHits.Load(), refreshCalls.Load())
	}
	updated, _ := st.GetBot("cal-reactive-bot")
	if updated.Meeting.CalendarUserToken != "access_rotated" {
		t.Fatalf("rotated token not persisted: %+v", updated.Meeting)
	}
}
