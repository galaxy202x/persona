package updateprogram

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
)

func TestBuildStatusViewCurrentCommitAt(t *testing.T) {
	const (
		version     = "web-dev-aaaaaaaaaaaa-202611251445"
		buildNumber = int64(202611251445)
	)
	installed := time.Date(2026, 11, 26, 9, 10, 11, 0, time.UTC)
	for _, tc := range []struct{ name, commitTime, want string }{
		{name: "Git commit time", commitTime: "2026-11-25T14:45:00+08:00", want: "2026-11-25T14:45:00+08:00"},
		{name: "not injected", want: ""},
		{name: "invalid", commitTime: "not-a-time", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := ViewInput{
				Version:     version,
				Build:       update.Build{Number: buildNumber, CommitTime: tc.commitTime},
				SelfUpdates: true,
				Settings: Settings{History: []HistoryRecord{{
					Result: "updated", ToVersion: version, ToBuild: buildNumber, Ended: installed,
				}}},
				Layers:                func() *assistantwire.RedactedUpdateLayers { return nil },
				DevelopmentAvailable:  func() bool { return true },
				DevelopmentWhy:        func() string { return "" },
				BackupConfig:          func() update.DevelopmentBackupConfig { return update.DevelopmentBackupConfig{} },
				DevelopmentQuiesceErr: func(update.DevelopmentBackupConfig) error { return nil },
				ConfirmClientCompat:   func() string { return "" },
			}
			got := BuildStatusView(in)
			if got.Development == nil {
				t.Fatal("BuildStatusView returned no development section")
			}
			if got.Development.CurrentCommitAt != tc.want {
				t.Errorf("CurrentCommitAt = %q, want %q", got.Development.CurrentCommitAt, tc.want)
			}
			if wantInstalled := installed.Format(time.RFC3339); got.Development.CurrentUpdatedAt != wantInstalled {
				t.Errorf("CurrentUpdatedAt = %q, want unchanged installation time %q", got.Development.CurrentUpdatedAt, wantInstalled)
			}
		})
	}
}

func TestPublicUpdateViewCurrentCommitAt(t *testing.T) {
	const installedAt = "2026-11-26T09:10:11Z"
	for _, tc := range []struct{ name, commitAt, want string }{
		{name: "valid", commitAt: "2026-11-25T14:45:00+08:00", want: "2026-11-25T14:45:00+08:00"},
		{name: "empty", want: ""},
		{name: "invalid", commitAt: "not-a-time", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := PublicUpdateView(StatusView{
				Version: "web-dev-aaaaaaaaaaaa-202611251445", Channel: update.Release, Source: "web-dev", State: "idle",
				Development: &DevelopmentView{
					Configured: true, Branch: "main", CurrentCommit: strings.Repeat("a", 40),
					CurrentCommitAt: tc.commitAt, CurrentUpdatedAt: installedAt,
				},
			}, "")
			if got.Development == nil {
				t.Fatal("PublicUpdateView returned no development section")
			}
			if got.Development.CurrentCommitAt != tc.want {
				t.Errorf("CurrentCommitAt = %q, want %q", got.Development.CurrentCommitAt, tc.want)
			}
			if got.Development.CurrentUpdatedAt != installedAt {
				t.Errorf("CurrentUpdatedAt = %q, want %q", got.Development.CurrentUpdatedAt, installedAt)
			}
			raw, err := json.Marshal(got.Development)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), `"current_commit_at"`) != (tc.want != "") {
				t.Errorf("development JSON = %s, current_commit_at presence does not match %q", raw, tc.want)
			}
		})
	}
}

// The app asks which features in use a newer release drops, so the status says what the release carries: an empty list
// is a release that carries none, and an absent one a release that does not say. The shared event leaves it out.
func TestBuildStatusViewBuiltinExtensions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		carried []string
		want    string
	}{
		{name: "some", carried: []string{"briefing", "github"}, want: `"builtin_extensions":["briefing","github"]`},
		{name: "none", carried: []string{}, want: `"builtin_extensions":[]`},
		{name: "not said"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := BuildStatusView(ViewInput{
				Version: "0.3.0", Build: update.Build{Number: 1}, SelfUpdates: true,
				Release:               &update.Published{Manifest: &update.Manifest{Version: "0.4.0", Build: 2, BuiltinExtensions: tc.carried}},
				Layers:                func() *assistantwire.RedactedUpdateLayers { return nil },
				DevelopmentAvailable:  func() bool { return true },
				DevelopmentWhy:        func() string { return "" },
				BackupConfig:          func() update.DevelopmentBackupConfig { return update.DevelopmentBackupConfig{} },
				DevelopmentQuiesceErr: func(update.DevelopmentBackupConfig) error { return nil },
				ConfirmClientCompat:   func() string { return "" },
			})
			raw, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			if has := strings.Contains(string(raw), "builtin_extensions"); has != (tc.want != "") || !strings.Contains(string(raw), tc.want) {
				t.Fatalf("status = %s, want %s", raw, tc.want)
			}
			if view.Upgrade != nil || !view.Latest.Newer {
				t.Fatalf("what a release carries changed whether it can go in: %+v", view.Latest)
			}
			if raw, _ = json.Marshal(PublicUpdateView(view, i18n.En)); strings.Contains(string(raw), "builtin_extensions") {
				t.Fatalf("broadcast = %s", raw)
			}
		})
	}
}
