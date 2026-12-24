package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testHexKey      = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testOtherHexKey = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

type raceSecretProvider struct {
	getCalls int
	winner   string
}

func (p *raceSecretProvider) Get(_ context.Context, _ string) (bool, string, error) {
	p.getCalls++
	if p.getCalls == 1 {
		return false, "", nil // initial miss before concurrent peer wins
	}
	return true, p.winner, nil // re-read returns hub's stored winner
}

func (p *raceSecretProvider) PutIfAbsent(_ context.Context, _, _ string) (bool, error) {
	return false, nil // lost the race: hub kept p.winner
}

func TestEnsureKeyRingUsesWinnerAfterPutIfAbsentRace(t *testing.T) {
	provider := &raceSecretProvider{winner: testHexKey}
	kr, err := EnsureKeyRing(context.Background(), provider, "")
	if err != nil || kr == nil {
		t.Fatalf("EnsureKeyRing failed: %v", err)
	}
	if provider.getCalls != 2 {
		t.Fatalf("expected second Get after losing PutIfAbsent race, got %d calls", provider.getCalls)
	}
	sealed, err := kr.Seal("hello")
	if err != nil {
		t.Fatal(err)
	}
	// Verify ciphertext decrypts with the hub's winning key, not a discarded local candidate.
	winnerKR, err := NewKeyRing(testHexKey)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := winnerKR.Open(sealed)
	if err != nil || pt != "hello" {
		t.Fatalf("winner key could not decrypt sealed value: pt=%q err=%v", pt, err)
	}
}

func TestSealedCredentialsPreservedWhenLockedAndQuarantinedOnWrongKey(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Refuses persisting new plaintext secret without a KeyRing.
	if _, err := st.UpsertBot(BotConfig{
		ID:        "b1",
		AppID:     "cli_1",
		AppSecret: "plaintext_secret_must_never_be_written",
	}); err == nil {
		t.Fatal("expected refusal when saving plaintext secret without KeyRing")
	}

	kr, err := NewKeyRing(testHexKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}

	if _, err := st.UpsertBot(BotConfig{
		ID:        "b1",
		Name:      "Bot One",
		Enabled:   true,
		AppID:     "cli_1",
		AppSecret: "my_super_secret_app_secret",
		Meeting: MeetingConfig{
			CalendarUserToken: "my_super_secret_user_token",
		},
	}); err != nil {
		t.Fatalf("UpsertBot with KeyRing failed: %v", err)
	}

	// Inspect raw state.json on disk: neither secret may appear in plaintext.
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "my_super_secret_app_secret") || strings.Contains(string(raw), "my_super_secret_user_token") {
		t.Fatalf("plaintext secret leaked to disk: %s", raw)
	}
	if !strings.Contains(string(raw), sealedPrefix) {
		t.Fatalf("expected sealed:v1: ciphertext in state.json: %s", raw)
	}

	// Reopen WITHOUT a KeyRing: unrelated writes (rules, permits, another bot) must succeed
	// while preserving b1's sealed ciphertext verbatim.
	lockedStore, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := lockedStore.GrantPermit("b1", "oc_123", ""); err != nil {
		t.Fatalf("locked store must allow unrelated permit save preserving ciphertext: %v", err)
	}
	if _, err := lockedStore.UpsertBot(BotConfig{ID: "b2", Name: "No Secret Bot"}); err != nil {
		t.Fatalf("locked store must allow adding non-secret bot: %v", err)
	}
	if deleted, err := lockedStore.DeleteBot("b2"); err != nil || !deleted {
		t.Fatalf("locked store must allow deleting unrelated bot: deleted=%v err=%v", deleted, err)
	}

	// Reopen with a WRONG key: SetKeyRing must return an error and quarantine b1 (never silently ignore).
	wrongStore, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	wrongKR, _ := NewKeyRing(testOtherHexKey)
	if err := wrongStore.SetKeyRing(wrongKR); err == nil {
		t.Fatal("expected SetKeyRing to surface decryption failure on wrong key")
	}
	if wrongStore.BotSecretError("b1") == "" {
		t.Fatal("expected BotSecretError to quarantine b1 on wrong key")
	}
	b1Wrong, _ := wrongStore.GetBot("b1")
	if !IsSealed(b1Wrong.AppSecret) {
		t.Fatalf("expected ciphertext retained on failed unlock, got %q", b1Wrong.AppSecret)
	}

	// Reopen with the CORRECT key: original values restored cleanly and quarantine cleared.
	goodStore, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := goodStore.SetKeyRing(kr); err != nil {
		t.Fatalf("SetKeyRing with correct key failed: %v", err)
	}
	if goodStore.BotSecretError("b1") != "" {
		t.Fatalf("unexpected secret error after valid unlock: %s", goodStore.BotSecretError("b1"))
	}
	got, ok := goodStore.GetBot("b1")
	if !ok {
		t.Fatal("bot b1 not found after reload")
	}
	if got.AppSecret != "my_super_secret_app_secret" || got.Meeting.CalendarUserToken != "my_super_secret_user_token" {
		t.Fatalf("decrypted secrets mismatch: %+v", got)
	}
}

func TestPendingRegistrationSealingRedactionAndQuarantine(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveRegistration(PendingRegistration{
		BotID:      "reg-bot",
		DeviceCode: "plain_device_code",
		Status:     RegStatusPending,
	}); err == nil {
		t.Fatal("expected refusal when saving plaintext device_code without KeyRing")
	}

	kr, err := NewKeyRing(testHexKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	saved, err := st.SaveRegistration(PendingRegistration{
		BotID:           "reg-bot",
		Region:          "feishu",
		DeviceCode:      "plain_device_code_secret",
		AppSecret:       "plain_temp_app_secret",
		VerificationURL: "https://accounts.feishu.cn/oauth/v1/app/registration?user_code=XYZ",
		Status:          RegStatusPending,
	})
	if err != nil {
		t.Fatalf("SaveRegistration failed: %v", err)
	}
	red := saved.Redacted()
	if red.DeviceCode != "" || red.AppSecret != "" {
		t.Fatalf("Redacted() must clear DeviceCode and AppSecret: %+v", red)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "plain_device_code_secret") || strings.Contains(string(raw), "plain_temp_app_secret") {
		t.Fatalf("plaintext registration secrets leaked to disk: %s", raw)
	}

	// Wrong key quarantines the registration.
	wrongStore, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	wrongKR, _ := NewKeyRing(testOtherHexKey)
	if err := wrongStore.SetKeyRing(wrongKR); err == nil {
		t.Fatal("expected decryption failure with wrong key")
	}
	if wrongStore.RegistrationSecretError("reg-bot") == "" {
		t.Fatal("expected RegistrationSecretError on wrong key")
	}

	// Correct key restores plaintext values in memory.
	goodStore, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !goodStore.HasSealedSecrets() {
		t.Fatal("expected HasSealedSecrets to detect sealed pending registration")
	}
	if err := goodStore.SetKeyRing(kr); err != nil {
		t.Fatalf("SetKeyRing failed: %v", err)
	}
	got, ok := goodStore.GetRegistration("reg-bot")
	if !ok || got.DeviceCode != "plain_device_code_secret" || got.AppSecret != "plain_temp_app_secret" {
		t.Fatalf("unexpected decrypted registration: %+v, ok=%v", got, ok)
	}
}

func TestCalendarRefreshTokenAndPendingCalendarAuthSealingAndRedaction(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Refuse persisting plaintext calendar refresh token or pending calendar auth device_code without KeyRing.
	if _, err := st.UpsertBot(BotConfig{
		ID:      "cal-bot",
		Meeting: MeetingConfig{CalendarRefreshToken: "plain_refresh_token"},
	}); err == nil {
		t.Fatal("expected refusal when saving plaintext calendar_refresh_token without KeyRing")
	}
	if _, err := st.SaveCalendarAuth(PendingCalendarAuth{
		BotID:      "cal-bot",
		DeviceCode: "plain_cal_device_code",
		Status:     CalAuthStatusPending,
	}); err == nil {
		t.Fatal("expected refusal when saving plaintext calendar auth device_code without KeyRing")
	}

	kr, err := NewKeyRing(testHexKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}

	savedBot, err := st.UpsertBot(BotConfig{
		ID:        "cal-bot",
		Name:      "Calendar Bot",
		AppID:     "cli_cal",
		AppSecret: "sec_cal_secret",
		Meeting: MeetingConfig{
			AutoJoin:             true,
			CalendarUserToken:    "u_access_secret_token",
			CalendarRefreshToken: "u_refresh_secret_token",
		},
	})
	if err != nil {
		t.Fatalf("UpsertBot with calendar tokens failed: %v", err)
	}
	redBot := savedBot.Redacted()
	if redBot.AppSecret != "" || redBot.Meeting.CalendarUserToken != "" || redBot.Meeting.CalendarRefreshToken != "" {
		t.Fatalf("BotConfig.Redacted() leaked secrets: %+v", redBot)
	}

	savedAuth, err := st.SaveCalendarAuth(PendingCalendarAuth{
		BotID:           "cal-bot",
		Region:          "feishu",
		DeviceCode:      "cal_device_code_secret_xyz",
		VerificationURL: "https://accounts.feishu.cn/oauth/v1/device?user_code=CAL-1",
		UserCode:        "CAL-1",
		Status:          CalAuthStatusPending,
	})
	if err != nil {
		t.Fatalf("SaveCalendarAuth failed: %v", err)
	}
	if redAuth := savedAuth.Redacted(); redAuth.DeviceCode != "" {
		t.Fatalf("PendingCalendarAuth.Redacted() leaked DeviceCode: %+v", redAuth)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"sec_cal_secret", "u_access_secret_token", "u_refresh_secret_token", "cal_device_code_secret_xyz"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("plaintext secret %q leaked to state.json", secret)
		}
	}

	// Wrong key quarantines both bot and calendar auth.
	wrongStore, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	wrongKR, _ := NewKeyRing(testOtherHexKey)
	if err := wrongStore.SetKeyRing(wrongKR); err == nil {
		t.Fatal("expected decryption failure with wrong key")
	}
	if wrongStore.BotSecretError("cal-bot") == "" || wrongStore.CalendarAuthSecretError("cal-bot") == "" {
		t.Fatalf("expected quarantine errors: bot=%q calAuth=%q", wrongStore.BotSecretError("cal-bot"), wrongStore.CalendarAuthSecretError("cal-bot"))
	}

	// Correct key restores plaintext values and ClearBotCalendarAuth wipes them cleanly.
	goodStore, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !goodStore.HasSealedSecrets() {
		t.Fatal("expected HasSealedSecrets=true")
	}
	if err := goodStore.SetKeyRing(kr); err != nil {
		t.Fatalf("SetKeyRing failed: %v", err)
	}
	gotBot, ok := goodStore.GetBot("cal-bot")
	if !ok || gotBot.Meeting.CalendarUserToken != "u_access_secret_token" || gotBot.Meeting.CalendarRefreshToken != "u_refresh_secret_token" {
		t.Fatalf("unexpected decrypted bot calendar tokens: %+v", gotBot.Meeting)
	}
	gotAuth, ok := goodStore.GetCalendarAuth("cal-bot")
	if !ok || gotAuth.DeviceCode != "cal_device_code_secret_xyz" {
		t.Fatalf("unexpected decrypted calendar auth: %+v", gotAuth)
	}
	cleared, err := goodStore.ClearBotCalendarAuth("cal-bot")
	if err != nil {
		t.Fatalf("ClearBotCalendarAuth failed: %v", err)
	}
	if cleared.Meeting.HasCalendarAuth() {
		t.Fatalf("expected calendar auth cleared: %+v", cleared.Meeting)
	}
}
