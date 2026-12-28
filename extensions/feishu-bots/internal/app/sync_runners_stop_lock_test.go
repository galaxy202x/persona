package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/meeting"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func TestSyncAllRunnersStopsActiveMeetingsOnConfigRemoval(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, st *store.Store)
	}{
		{
			name: "disabled",
			mutate: func(t *testing.T, st *store.Store) {
				cfg, ok := st.GetBot("sync-bot")
				if !ok {
					t.Fatal("bot missing")
				}
				cfg.Enabled = false
				if _, err := st.UpsertBot(cfg); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "deleted",
			mutate: func(t *testing.T, st *store.Store) {
				if _, err := st.DeleteBot("sync-bot"); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "rotated",
			mutate: func(t *testing.T, st *store.Store) {
				cfg, ok := st.GetBot("sync-bot")
				if !ok {
					t.Fatal("bot missing")
				}
				cfg.AppID = "cli_rotated"
				cfg.AppSecret = "sec_rotated"
				if _, err := st.UpsertBot(cfg); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/open-apis/auth/v3/tenant_access_token/internal":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_sync", "expire": 7200})
				case "/open-apis/vc/v1/bots/join":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_sync_1"}})
				case "/open-apis/vc/v1/bots/events":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"events": []any{}}})
				case "/open-apis/vc/v1/bots/leave":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				}
			}))
			defer feishuSrv.Close()

			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			kr, err := store.NewKeyRing("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
			if err != nil {
				t.Fatal(err)
			}
			if err := st.SetKeyRing(kr); err != nil {
				t.Fatal(err)
			}
			bot, err := st.UpsertBot(store.BotConfig{
				ID:        "sync-bot",
				Name:      "Sync Bot",
				Enabled:   true,
				AppID:     "cli_sync",
				AppSecret: "sec_sync",
			})
			if err != nil {
				t.Fatal(err)
			}
			mgr := meeting.NewManager(st, nil, nil)
			client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(feishuSrv.URL)
			if _, err := mgr.JoinByNumber(context.Background(), bot, client, "123456789", "", "Sync Test"); err != nil {
				t.Fatalf("JoinByNumber failed: %v", err)
			}
			if len(mgr.ActiveMeetings(bot.ID)) != 1 {
				t.Fatalf("expected one active meeting before removal")
			}

			svc := New("0.1.22", nil)
			svc.store = st
			svc.meeting = mgr
			svc.runners = map[string]*botRunner{}
			runnerCtx, runnerCancel := context.WithCancel(context.Background())
			defer runnerCancel()
			svc.runners[bot.ID] = &botRunner{
				botID:     bot.ID,
				appID:     bot.AppID,
				appSecret: bot.AppSecret,
				domain:    bot.Domain,
				client:    client,
				ctx:       runnerCtx,
				cancel:    runnerCancel,
			}

			tc.mutate(t, st)
			svc.syncAllRunners()

			deadline := time.NewTimer(2 * time.Second)
			defer deadline.Stop()
			tick := time.NewTicker(5 * time.Millisecond)
			defer tick.Stop()
			for len(mgr.ActiveMeetings(bot.ID)) != 0 {
				select {
				case <-deadline.C:
					t.Fatalf("active meeting session was not stopped after %s", tc.name)
				case <-tick.C:
				}
			}
		})
	}
}
