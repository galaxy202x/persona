package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAppIDChangeClearsPreviousAppSecretsAndCalendarAuth(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kr, err := NewKeyRing(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertBot(BotConfig{
		ID:        "switch-bot",
		Name:      "Switch Bot",
		AppID:     "cli_old",
		AppSecret: "sec_old",
		Meeting: MeetingConfig{
			CalendarUserToken:      "old_access",
			CalendarRefreshToken:   "old_refresh",
			CalendarTokenExpiresAt: time.Now().UTC().Add(time.Hour),
			CalendarAuthError:      "old error",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveCalendarAuth(PendingCalendarAuth{
		BotID:      "switch-bot",
		DeviceCode: "old_device",
		Status:     CalAuthStatusPending,
	}); err != nil {
		t.Fatal(err)
	}

	// Rebind to a new AppID without supplying a secret: the old app secret and
	// calendar OAuth state must not follow the new app.
	rebound, err := st.UpsertBot(BotConfig{
		ID:    "switch-bot",
		Name:  "Switch Bot",
		AppID: "cli_new",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rebound.AppSecret != "" {
		t.Fatalf("old app secret reused for new AppID: %q", rebound.AppSecret)
	}
	if rebound.Meeting.HasCalendarAuth() || rebound.Meeting.CalendarAuthError != "" || !rebound.Meeting.CalendarTokenExpiresAt.IsZero() {
		t.Fatalf("old calendar auth survived AppID change: %+v", rebound.Meeting)
	}
	if _, ok := st.GetCalendarAuth("switch-bot"); ok {
		t.Fatal("pending calendar auth survived AppID change")
	}

	// Same-AppID updates keep preserving omitted secrets and calendar tokens.
	if _, err := st.UpsertBot(BotConfig{
		ID:        "switch-bot",
		Name:      "Switch Bot 2",
		AppID:     "cli_new",
		AppSecret: "sec_new",
		Meeting: MeetingConfig{
			CalendarUserToken:      "new_access",
			CalendarRefreshToken:   "new_refresh",
			CalendarTokenExpiresAt: time.Now().UTC().Add(time.Hour),
		},
	}); err != nil {
		t.Fatal(err)
	}
	same, err := st.UpsertBot(BotConfig{ID: "switch-bot", Name: "Switch Bot 3", AppID: "cli_new"})
	if err != nil {
		t.Fatal(err)
	}
	if same.AppSecret != "sec_new" || same.Meeting.CalendarUserToken != "new_access" || same.Meeting.CalendarRefreshToken != "new_refresh" {
		t.Fatalf("same-AppID update lost secrets: %+v", same)
	}
}

func TestFailedStateSaveRollsBackInMemoryMutations(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertBot(BotConfig{ID: "rb-bot", Name: "Rollback Bot"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSession(SessionBinding{BotID: "rb-bot", RouteKey: "chat:oc_old", MachineID: "m", SessionID: "s"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "state.json"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := st.GrantPermit("rb-bot", "oc_chat", "ou_user"); err == nil {
		t.Fatal("expected GrantPermit save failure")
	}
	if st.IsPermitted("rb-bot", "oc_chat", "ou_user") {
		t.Fatal("failed GrantPermit mutated in-memory permit state")
	}
	if err := st.SaveSession(SessionBinding{BotID: "rb-bot", RouteKey: "chat:oc_new", MachineID: "m", SessionID: "s2"}); err == nil {
		t.Fatal("expected SaveSession save failure")
	}
	if _, ok := st.GetSession("rb-bot", "chat:oc_new"); ok {
		t.Fatal("failed SaveSession mutated in-memory sessions")
	}
	if err := st.DeleteSession("rb-bot", "chat:oc_old"); err == nil {
		t.Fatal("expected DeleteSession save failure")
	}
	if _, ok := st.GetSession("rb-bot", "chat:oc_old"); !ok {
		t.Fatal("failed DeleteSession removed in-memory session")
	}
	if _, err := st.SaveConfirm(PendingConfirm{BotID: "rb-bot", ChatID: "oc_chat", Draft: "d"}); err == nil {
		t.Fatal("expected SaveConfirm save failure")
	}
	if _, err := st.SavePendingPermit(PendingPermit{BotID: "rb-bot", ChatID: "oc_chat", SenderOpenID: "ou_u", Text: "hi"}); err == nil {
		t.Fatal("expected SavePendingPermit save failure")
	}
	if err := st.AddShadowBrief(ShadowBrief{BotID: "rb-bot", ChatID: "oc_chat", SourceMessageID: "om_1", Analysis: "a"}); err == nil {
		t.Fatal("expected AddShadowBrief save failure")
	}
	if got := st.RecallShadowBriefs("rb-bot", "oc_chat", "", "om_1", "", time.Now()); len(got) != 0 {
		t.Fatalf("failed AddShadowBrief mutated in-memory briefs: %+v", got)
	}
	if _, _, err := st.MarkChatsSeen("rb-bot", []string{"oc_chat"}); err == nil {
		t.Fatal("expected MarkChatsSeen save failure")
	}
	if err := st.RecordExternalMeetingEvent("ev_rb", time.Now().UTC(), time.Hour, 100); err == nil {
		t.Fatal("expected RecordExternalMeetingEvent save failure")
	}
	if st.HasExternalMeetingEvent("ev_rb", time.Now().UTC(), time.Hour) {
		t.Fatal("failed RecordExternalMeetingEvent mutated in-memory external events")
	}
}
