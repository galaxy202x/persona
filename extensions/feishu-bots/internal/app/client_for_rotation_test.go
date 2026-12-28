package app

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func TestClientForReusesRunnerOnlyWhenCredentialsMatch(t *testing.T) {
	svc := New("0.1.22", nil)
	oldClient := feishu.NewClient("cli_old", "sec_old", "feishu")
	svc.runners["rot-bot"] = &botRunner{
		botID:     "rot-bot",
		appID:     "cli_old",
		appSecret: "sec_old",
		domain:    "feishu",
		client:    oldClient,
	}
	matching := store.BotConfig{ID: "rot-bot", AppID: "cli_old", AppSecret: "sec_old", Domain: "feishu"}
	if got := svc.clientFor(matching); got != oldClient {
		t.Fatal("matching runner client was not reused")
	}
	rebound := store.BotConfig{ID: "rot-bot", AppID: "cli_new", AppSecret: "sec_new", Domain: "feishu"}
	got := svc.clientFor(rebound)
	if got == nil {
		t.Fatal("expected a new client for rebound credentials")
	}
	if got == oldClient {
		t.Fatal("clientFor reused the old runner client after AppID/secret rotation")
	}
	if got.AppID() != "cli_new" {
		t.Fatalf("new client AppID = %q, want cli_new", got.AppID())
	}
}

func TestPublicMeetingRecordSanitizesSummary(t *testing.T) {
	rec := publicMeetingRecord(store.MeetingRecord{
		ID:      "mt_pub",
		Summary: "see /home/alice/secret.env and api_key=supersecretvalue123",
	})
	if rec.Summary == "" {
		t.Fatal("summary was dropped")
	}
	if strings.Contains(rec.Summary, "/home/alice") || strings.Contains(rec.Summary, "supersecretvalue123") {
		t.Fatalf("public meeting summary leaked sensitive data: %q", rec.Summary)
	}
	if !strings.Contains(rec.Summary, "[local-path]") || !strings.Contains(rec.Summary, "[REDACTED]") {
		t.Fatalf("expected redaction markers in summary: %q", rec.Summary)
	}
}
