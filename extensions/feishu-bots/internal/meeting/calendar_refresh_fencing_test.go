package meeting

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func TestRefreshCalendarTokenFencesClearedAuth(t *testing.T) {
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
	now := time.Date(2026, 12, 28, 4, 0, 0, 0, time.UTC)
	bot, err := st.UpsertBot(store.BotConfig{
		ID:        "cal-clear-bot",
		Name:      "Calendar Clear Bot",
		Enabled:   true,
		AppID:     "cli_clear",
		AppSecret: "sec_clear",
		Meeting: store.MeetingConfig{
			AutoJoin:               true,
			CalendarUserToken:      "access_old",
			CalendarRefreshToken:   "refresh_old",
			CalendarTokenExpiresAt: now.Add(1 * time.Minute),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	mgr.now = func() time.Time { return now }

	refresher := func(_ context.Context, _ store.BotConfig) (feishu.UserOAuthToken, error) {
		if _, cerr := st.ClearBotCalendarAuth(bot.ID); cerr != nil {
			t.Errorf("ClearBotCalendarAuth failed: %v", cerr)
		}
		return feishu.UserOAuthToken{
			AccessToken:  "access_stale",
			RefreshToken: "refresh_stale",
			ExpiresAt:    now.Add(2 * time.Hour),
		}, nil
	}

	_, ok := mgr.refreshCalendarToken(context.Background(), bot, refresher, now)
	if ok {
		t.Fatal("expected refreshCalendarToken to reject a result after auth was cleared mid-refresh")
	}
	got, exists := st.GetBot(bot.ID)
	if !exists {
		t.Fatal("expected bot to exist")
	}
	if got.Meeting.HasCalendarAuth() {
		t.Fatalf("stale refresh resurrected cleared calendar tokens: %+v", got.Meeting)
	}
}

func TestStopBotCancelsSessionsWithoutFinalizing(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	sess := &activeSession{
		record:           store.MeetingRecord{ID: "mt_stop_1", BotID: "stop-bot", MeetingID: "m_stop_1", Status: "active"},
		ctx:              ctx,
		cancel:           cancel,
		bot:              store.BotConfig{ID: "stop-bot"},
		seenEventIDs:     map[string]time.Time{},
		seenFingerprints: map[string]fingerprintRecord{},
	}
	mgr.mu.Lock()
	mgr.addActiveSessionLocked(sess)
	mgr.mu.Unlock()
	mgr.StopBot("stop-bot")
	select {
	case <-ctx.Done():
	default:
		t.Fatal("StopBot did not cancel the active session context")
	}
	sess.mu.Lock()
	detached := sess.detached
	sess.mu.Unlock()
	if !detached {
		t.Fatal("StopBot did not mark the session detached")
	}
	mgr.finalizeWithReason(sess, "should_not_finalize")
	if _, exists := st.FindMeeting("stop-bot", "mt_stop_1"); exists {
		t.Fatal("StopBot session was finalized and persisted after deletion/disable")
	}
}
