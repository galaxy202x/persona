package meeting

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
)

func waitBotSessionIdle(t *testing.T, mgr *Manager, botID string) {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for {
		mgr.mu.Lock()
		idle := mgr.activeByBot[botID] == nil
		mgr.mu.Unlock()
		if idle {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for meeting session of bot %q to exit", botID)
		case <-tick.C:
		}
	}
}

func TestJoinByInviteRejectsEmptyInviterWhenOwnerSet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_owner_ok"}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"events": []any{}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer srv.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour

	bot := store.BotConfig{
		ID:          "owner-bot",
		Name:        "Owner Bot",
		Enabled:     true,
		OwnerOpenID: "ou_owner_only",
		Meeting:     store.MeetingConfig{AcceptInvites: true},
	}
	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(srv.URL)

	// Missing Inviter.OpenID MUST fail closed when OwnerOpenID is configured.
	if rec, err := mgr.JoinByInvite(context.Background(), bot, client, feishu.MeetingInvitedEvent{
		CallID:    "call_anon",
		MeetingNo: "123456789",
		Topic:     "Anon Invite",
	}); err == nil {
		_ = mgr.Leave(context.Background(), bot.ID, rec.MeetingID)
		t.Fatalf("expected JoinByInvite to reject empty inviter open_id when OwnerOpenID is set, got rec=%+v", rec)
	}

	// Non-owner Inviter.OpenID MUST fail closed.
	if rec, err := mgr.JoinByInvite(context.Background(), bot, client, feishu.MeetingInvitedEvent{
		CallID:    "call_other",
		MeetingNo: "123456789",
		Topic:     "Other Invite",
		Inviter: struct {
			OpenID string `json:"open_id"`
		}{OpenID: "ou_stranger"},
	}); err == nil {
		_ = mgr.Leave(context.Background(), bot.ID, rec.MeetingID)
		t.Fatalf("expected JoinByInvite to reject non-owner inviter, got rec=%+v", rec)
	}

	// Matching OwnerOpenID succeeds.
	rec, err := mgr.JoinByInvite(context.Background(), bot, client, feishu.MeetingInvitedEvent{
		CallID:    "call_owner",
		MeetingNo: "123456789",
		Topic:     "Owner Invite",
		Inviter: struct {
			OpenID string `json:"open_id"`
		}{OpenID: "ou_owner_only"},
	})
	if err != nil {
		t.Fatalf("expected matching owner invite to succeed, got %v", err)
	}
	_ = mgr.Leave(context.Background(), bot.ID, rec.MeetingID)
	waitBotSessionIdle(t, mgr, bot.ID)
}

func TestLeaveRefusesCrossBotMeeting(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_owned_by_a"}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"events": []any{}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer srv.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour

	botA := store.BotConfig{ID: "bot-a", Name: "Bot A", Enabled: true}
	client := feishu.NewClient("cli_a", "sec_a", "feishu").WithBaseURL(srv.URL)

	rec, err := mgr.JoinByNumber(context.Background(), botA, client, "123456789", "", "Bot A Meeting")
	if err != nil {
		t.Fatalf("JoinByNumber failed: %v", err)
	}
	defer func() {
		_ = mgr.Leave(context.Background(), "bot-a", rec.MeetingID)
		waitBotSessionIdle(t, mgr, "bot-a")
	}()

	// Bot B must NOT be allowed to force Bot A to leave its meeting (by meeting_id or record ID).
	if err := mgr.Leave(context.Background(), "bot-b", rec.MeetingID); err == nil {
		t.Fatal("expected cross-bot Leave by meeting_id to return an error")
	}
	if err := mgr.Leave(context.Background(), "bot-b", rec.ID); err == nil {
		t.Fatal("expected cross-bot Leave by record ID to return an error")
	}
	mgr.mu.Lock()
	sessA := mgr.activeByBot["bot-a"][rec.ID]
	stillActive := sessA != nil && sessA.ctx.Err() == nil
	mgr.mu.Unlock()
	if !stillActive {
		t.Fatal("cross-bot Leave canceled Bot A's active meeting session")
	}
}

func TestFinalizeCancelsSessionContextOnPollEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_poll_end"}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 131006, "msg": "meeting ended"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer srv.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = 5 * time.Millisecond
	mgr.pollEndConfirmCount = 1
	mgr.pollEndConfirmDelay = 5 * time.Millisecond

	bot := store.BotConfig{ID: "bot-end", Name: "Bot End", Enabled: true}
	client := feishu.NewClient("cli_end", "sec_end", "feishu").WithBaseURL(srv.URL)

	rec, err := mgr.JoinByNumber(context.Background(), bot, client, "987654321", "", "Poll End Meeting")
	if err != nil {
		t.Fatalf("JoinByNumber failed: %v", err)
	}
	mgr.mu.Lock()
	sess := mgr.activeByMeeting[rec.MeetingID]
	mgr.mu.Unlock()
	if sess == nil {
		t.Fatal("expected active session")
	}

	select {
	case <-sess.ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("session context was NOT canceled after poll-confirmed meeting end")
	}
	waitBotSessionIdle(t, mgr, bot.ID)
}

func TestRefreshCalendarTokenDoesNotResurrectDeletedBot(t *testing.T) {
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
	bot, err := st.UpsertBot(store.BotConfig{
		ID:        "cal-del-bot",
		Name:      "Calendar Bot",
		Enabled:   true,
		Domain:    "feishu",
		AppID:     "cli_cal_1",
		AppSecret: "sec_cal_1",
		Meeting: store.MeetingConfig{
			AutoJoin:             true,
			CalendarRefreshToken: "old_refresh",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	now := time.Now().UTC()

	refresher := func(_ context.Context, _ store.BotConfig) (feishu.UserOAuthToken, error) {
		if _, derr := st.DeleteBot(bot.ID); derr != nil {
			t.Errorf("DeleteBot during refresh failed: %v", derr)
		}
		return feishu.UserOAuthToken{
			AccessToken:  "fresh_access",
			RefreshToken: "fresh_refresh",
			ExpiresAt:    now.Add(2 * time.Hour),
		}, nil
	}

	_, ok := mgr.refreshCalendarToken(context.Background(), bot, refresher, now)
	if ok {
		t.Fatal("expected refreshCalendarToken to return ok=false when bot was deleted mid-refresh")
	}
	if _, exists := st.GetBot(bot.ID); exists {
		t.Fatal("deleted bot was resurrected by refreshCalendarToken")
	}
}
