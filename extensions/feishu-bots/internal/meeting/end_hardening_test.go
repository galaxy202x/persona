package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func TestPollEndConfirmationPreventsPrematureLeaveOnSingleTransientAnomaly(t *testing.T) {
	t.Run("recovered immediate poll 122001 then live stays active", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
		rec := store.MeetingRecord{
			ID:            "mt_recover_transient_122001",
			BotID:         "bot1",
			MeetingID:     "vc_long_live_1",
			MeetingNo:     "123456789",
			Topic:         "3h Architecture Review",
			Status:        "active",
			JoinedAt:      now.Add(-3 * time.Hour),
			LinesCount:    1,
			PollPageToken: "tok_before",
		}
		if err := st.SaveMeeting(rec); err != nil {
			t.Fatal(err)
		}

		var pollCalls atomic.Int32
		var leaveCalls atomic.Int32
		fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
			case "/open-apis/vc/v1/bots/events":
				n := pollCalls.Add(1)
				if n <= 2 {
					// Two transient 122001 responses right after recovery (strict threshold is 3).
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 122001, "msg": "meeting status unexpected"})
					return
				}
				// Third poll recovers with a live caption.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"page_token": "tok_after",
						"items": []map[string]any{
							{"event_id": "ev_live_3", "speaker_name": "Alice", "content": "Still presenting", "event_type": "transcript"},
						},
					},
				})
			case "/open-apis/vc/v1/bots/leave":
				leaveCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		defer fakeFeishu.Close()

		shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
		defer shutdownCancel()

		mgr := NewManager(st, nil, nil)
		mgr.SetShutdownContext(shutdownCtx)
		mgr.now = func() time.Time { return now }
		mgr.pollInterval = 30 * time.Millisecond
		mgr.pollEndConfirmDelay = 15 * time.Millisecond

		bot := store.BotConfig{ID: "bot1", Name: "Bot1", Enabled: true, AppID: "cli_1", AppSecret: "sec_1"}
		client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

		if resumed := mgr.RecoverActiveMeetings(shutdownCtx, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client }); resumed != 1 {
			t.Fatalf("expected 1 resumed meeting, got %d", resumed)
		}

		waitUntil(t, 2*time.Second, func() bool {
			got, ok := st.FindMeeting("bot1", rec.ID)
			return ok && got.LinesCount >= 2 && got.PollPageToken == "tok_after"
		})

		got, ok := st.FindMeeting("bot1", rec.ID)
		if !ok || got.Status != "active" || got.EndReason != "" {
			t.Fatalf("expected meeting to remain active after transient 122001 recovery, got %+v", got)
		}
		if leaveCalls.Load() != 0 {
			t.Fatalf("expected 0 BotLeaveMeeting calls on transient 122001, got %d", leaveCalls.Load())
		}

		// Cleanly detach on shutdown without finalizing.
		shutdownCancel()
		waitUntil(t, 2*time.Second, func() bool {
			mgr.mu.Lock()
			defer mgr.mu.Unlock()
			return mgr.activeByBot["bot1"] == nil
		})
		if leaveCalls.Load() != 0 {
			t.Fatalf("expected 0 BotLeaveMeeting calls after detach, got %d", leaveCalls.Load())
		}
	})

	t.Run("recovered immediate poll non-strict 131006 requires 3 confirmations", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 26, 11, 5, 0, 0, time.UTC)
		rec := store.MeetingRecord{
			ID:            "mt_recover_nonstrict_131006",
			BotID:         "bot1",
			MeetingID:     "vc_recover_nonstrict",
			MeetingNo:     "555666777",
			Topic:         "Recovered Non-Strict Check",
			Status:        "active",
			JoinedAt:      now.Add(-2 * time.Hour),
			LinesCount:    1,
			PollPageToken: "tok_prev",
		}
		if err := st.SaveMeeting(rec); err != nil {
			t.Fatal(err)
		}

		var pollCalls atomic.Int32
		var leaveCalls atomic.Int32
		fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
			case "/open-apis/vc/v1/bots/events":
				n := pollCalls.Add(1)
				if n <= 2 {
					// Two non-strict 131006 errors starting on the first recovered poll must NOT finalize yet.
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 131006, "msg": "meeting has ended"})
					return
				}
				// Third poll recovers live, proving the 3-poll strict requirement carried across the sequence.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"page_token": "tok_recovered_live",
						"items": []map[string]any{
							{"event_id": "ev_rec_live", "speaker_name": "Carol", "content": "Meeting still live", "event_type": "transcript"},
						},
					},
				})
			case "/open-apis/vc/v1/bots/leave":
				leaveCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		defer fakeFeishu.Close()

		shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
		defer shutdownCancel()

		mgr := NewManager(st, nil, nil)
		mgr.SetShutdownContext(shutdownCtx)
		mgr.now = func() time.Time { return now }
		mgr.pollInterval = 30 * time.Millisecond
		mgr.pollEndConfirmDelay = 15 * time.Millisecond

		bot := store.BotConfig{ID: "bot1", Name: "Bot1", Enabled: true, AppID: "cli_1", AppSecret: "sec_1"}
		client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

		if resumed := mgr.RecoverActiveMeetings(shutdownCtx, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client }); resumed != 1 {
			t.Fatalf("expected 1 resumed meeting, got %d", resumed)
		}

		waitUntil(t, 2*time.Second, func() bool {
			got, ok := st.FindMeeting("bot1", rec.ID)
			return ok && got.LinesCount >= 2 && got.PollPageToken == "tok_recovered_live"
		})
		if leaveCalls.Load() != 0 {
			t.Fatalf("expected 0 BotLeaveMeeting calls when 3rd poll recovers, got %d", leaveCalls.Load())
		}
		shutdownCancel()
		waitUntil(t, 2*time.Second, func() bool {
			mgr.mu.Lock()
			defer mgr.mu.Unlock()
			return mgr.activeByBot["bot1"] == nil
		})
	})

	t.Run("single transient ended status then live poll clears pending confirmation", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}

		var pollCalls atomic.Int32
		var leaveCalls atomic.Int32
		fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
			case "/open-apis/vc/v1/bots/join":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_glitch_1"}})
			case "/open-apis/vc/v1/bots/events":
				n := pollCalls.Add(1)
				if n == 1 {
					// Single spurious ended status.
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code": 0,
						"data": map[string]any{
							"status": "ended",
							"items":  []any{},
						},
					})
					return
				}
				// Next poll is back to ongoing with caption.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"status": "ongoing",
						"items": []map[string]any{
							{"event_id": "ev_ok_1", "speaker_name": "Bob", "content": "Back online", "event_type": "transcript"},
						},
					},
				})
			case "/open-apis/vc/v1/bots/leave":
				leaveCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		defer fakeFeishu.Close()

		shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
		defer shutdownCancel()

		mgr := NewManager(st, nil, nil)
		mgr.SetShutdownContext(shutdownCtx)
		mgr.pollInterval = 25 * time.Millisecond
		mgr.pollEndConfirmDelay = 15 * time.Millisecond

		bot := store.BotConfig{ID: "bot1", Name: "Bot1", Enabled: true, AppID: "cli_1", AppSecret: "sec_1"}
		client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "222333444", "", "Glitch Guard")
		if err != nil {
			t.Fatal(err)
		}

		waitUntil(t, 2*time.Second, func() bool {
			got, ok := st.FindMeeting("bot1", rec.ID)
			return ok && got.LinesCount >= 1 && pollCalls.Load() >= 3
		})

		got, _ := st.FindMeeting("bot1", rec.ID)
		if got.Status != "active" || leaveCalls.Load() != 0 {
			t.Fatalf("expected meeting to stay active after single status=ended glitch, got status=%q leaves=%d", got.Status, leaveCalls.Load())
		}

		// Now verify explicit Leave still finalizes immediately and records manual_leave.
		if err := mgr.Leave(context.Background(), "bot1", rec.MeetingID); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 2*time.Second, func() bool {
			got, ok := st.FindMeeting("bot1", rec.ID)
			return ok && got.Status == "ended"
		})
		got, _ = st.FindMeeting("bot1", rec.ID)
		if got.EndReason != "manual_leave" {
			t.Fatalf("expected EndReason=manual_leave, got %q", got.EndReason)
		}
	})

	t.Run("confirmed poll end persists exact end_reason", func(t *testing.T) {
		cases := []struct {
			name       string
			handler    func(w http.ResponseWriter)
			wantReason string
			minPolls   int32
		}{
			{
				name: "api_error_131006",
				handler: func(w http.ResponseWriter) {
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 131006, "msg": "meeting has ended"})
				},
				wantReason: "poll:api_error:131006",
				minPolls:   2,
			},
			{
				name: "api_error_122001_strict",
				handler: func(w http.ResponseWriter) {
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 122001, "msg": "meeting status unexpected"})
				},
				wantReason: "poll:api_error:122001",
				minPolls:   3,
			},
			{
				name: "meeting_status_ended",
				handler: func(w http.ResponseWriter) {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code": 0,
						"data": map[string]any{"meeting": map[string]any{"status": 3}, "items": []any{}},
					})
				},
				wantReason: "poll:meeting_status_ended",
				minPolls:   2,
			},
			{
				name: "activity_ended",
				handler: func(w http.ResponseWriter) {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code": 0,
						"data": map[string]any{
							"items": []map[string]any{
								{"event_id": "ev_end", "event_type": "meeting_ended"},
							},
						},
					})
				},
				wantReason: "poll:activity_ended",
				minPolls:   2,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				st, err := store.Open(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				var pollCalls atomic.Int32
				fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/open-apis/auth/v3/tenant_access_token/internal":
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
					case "/open-apis/vc/v1/bots/join":
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_" + tc.name}})
					case "/open-apis/vc/v1/bots/events":
						pollCalls.Add(1)
						tc.handler(w)
					case "/open-apis/vc/v1/bots/leave":
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
					default:
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
					}
				}))
				defer fakeFeishu.Close()

				mgr := NewManager(st, nil, nil)
				mgr.pollInterval = 25 * time.Millisecond
				mgr.pollEndConfirmDelay = 15 * time.Millisecond

				bot := store.BotConfig{ID: "bot1", Name: "Bot1", Enabled: true, AppID: "cli_1", AppSecret: "sec_1"}
				client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

				rec, err := mgr.JoinByNumber(context.Background(), bot, client, "333444555", "", tc.name)
				if err != nil {
					t.Fatal(err)
				}

				waitUntil(t, 2*time.Second, func() bool {
					got, ok := st.FindMeeting("bot1", rec.ID)
					return ok && got.Status == "ended"
				})
				got, _ := st.FindMeeting("bot1", rec.ID)
				if got.EndReason != tc.wantReason {
					t.Fatalf("EndReason = %q, want %q", got.EndReason, tc.wantReason)
				}
				if pollCalls.Load() < tc.minPolls {
					t.Fatalf("expected at least %d confirmation polls, got %d", tc.minPolls, pollCalls.Load())
				}
			})
		}
	})
}

func TestClassifyMeetingEndedErrorRejectsUnanchoredNumbersAndTracksStrictness(t *testing.T) {
	// Unanchored numeric substrings in network/URL errors must NOT trigger meeting ended.
	falsePositives := []error{
		errors.New("dial tcp 127.0.0.1:20001: i/o timeout"),
		errors.New("Get https://open.feishu.cn/open-apis/vc/v1/bots/events?meeting_id=7723131006123456: EOF"),
		errors.New("request_id=req_20001999: HTTP 502 Bad Gateway"),
	}
	for _, err := range falsePositives {
		if ended, reason, _ := classifyMeetingEndedError(err); ended {
			t.Fatalf("unexpected ended classification for %q: reason=%q", err, reason)
		}
	}

	// Structured and anchored errors must classify accurately with expected strict flag.
	if ended, reason, strict := classifyMeetingEndedError(&feishu.APIError{Op: "bot_meeting_events", Code: 122001, Msg: "meeting status unexpected"}); !ended || reason != "poll:api_error:122001" || !strict {
		t.Fatalf("122001 classification mismatch: ended=%v reason=%q strict=%v", ended, reason, strict)
	}
	if ended, reason, strict := classifyMeetingEndedError(&feishu.APIError{Op: "bot_meeting_events", Code: 20001, Msg: "ended"}); !ended || reason != "poll:api_error:20001" || !strict {
		t.Fatalf("20001 classification mismatch: ended=%v reason=%q strict=%v", ended, reason, strict)
	}
	if ended, reason, strict := classifyMeetingEndedError(&feishu.APIError{Op: "bot_meeting_events", Code: 131006, Msg: "meeting has ended"}); !ended || reason != "poll:api_error:131006" || strict {
		t.Fatalf("131006 classification mismatch: ended=%v reason=%q strict=%v", ended, reason, strict)
	}
	if ended, reason, strict := classifyMeetingEndedError(errors.New("feishu bot_meeting_events: code=131006 msg=ended")); !ended || reason != "poll:api_error:131006" || strict {
		t.Fatalf("wrapped code=131006 classification mismatch: ended=%v reason=%q strict=%v", ended, reason, strict)
	}
}

func TestEndReasonRecordedForEventAndRecoverStale(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	// Expired record should record recover_stale:expired.
	if err := st.SaveMeeting(store.MeetingRecord{
		ID:        "mt_exp_reason",
		BotID:     "bot1",
		MeetingID: "vc_exp_reason",
		Status:    "active",
		JoinedAt:  now.Add(-5 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	// Active record for disabled bot should record recover_stale:bot_unavailable.
	if err := st.SaveMeeting(store.MeetingRecord{
		ID:        "mt_dis_reason",
		BotID:     "bot_off",
		MeetingID: "vc_dis_reason",
		Status:    "active",
		JoinedAt:  now.Add(-10 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_event_ended"}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	mgr := NewManager(st, nil, nil)
	mgr.now = func() time.Time { return now }
	mgr.pollInterval = time.Hour

	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)
	bot1 := store.BotConfig{ID: "bot1", Name: "Bot1", Enabled: true, AppID: "cli_1", AppSecret: "sec_1"}
	botOff := store.BotConfig{ID: "bot_off", Name: "BotOff", Enabled: false, AppID: "cli_2", AppSecret: "sec_2"}

	mgr.RecoverActiveMeetings(context.Background(), []store.BotConfig{bot1, botOff}, func(store.BotConfig) *feishu.Client { return client })

	expRec, _ := st.FindMeeting("bot1", "mt_exp_reason")
	if expRec.EndReason != "recover_stale:expired" {
		t.Fatalf("expected recover_stale:expired, got %q", expRec.EndReason)
	}
	disRec, _ := st.FindMeeting("bot_off", "mt_dis_reason")
	if disRec.EndReason != "recover_stale:bot_unavailable" {
		t.Fatalf("expected recover_stale:bot_unavailable, got %q", disRec.EndReason)
	}

	// Join a live meeting and end via OnMeetingEnded -> event:vc.bot.meeting_ended_v1.
	liveRec, err := mgr.JoinByNumber(context.Background(), bot1, client, "444555666", "", "Event End Test")
	if err != nil {
		t.Fatal(err)
	}
	mgr.OnMeetingEnded(liveRec.MeetingID)
	waitUntil(t, 2*time.Second, func() bool {
		got, ok := st.FindMeeting("bot1", liveRec.ID)
		return ok && got.Status == "ended"
	})
	gotLive, _ := st.FindMeeting("bot1", liveRec.ID)
	if gotLive.EndReason != "event:vc.bot.meeting_ended_v1" {
		t.Fatalf("expected event:vc.bot.meeting_ended_v1, got %q", gotLive.EndReason)
	}
}

func TestGenerateAndDeliverSummaryRetriesTransient502AndSendsCardOnce(t *testing.T) {
	t.Run("retries 502 launchers_pending and 503 then succeeds and sends card once", func(t *testing.T) {
		var startCalls atomic.Int32
		var cardSends atomic.Int32

		fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
				n := startCalls.Add(1)
				if n == 1 {
					w.WriteHeader(http.StatusBadGateway)
					_, _ = w.Write([]byte(`{"code":"internal","delivered":"none","detail":"launcher \"fakemodel\" probe did not answer","stage":"launchers_pending"}`))
					return
				}
				if n == 2 {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":"hub starting up"}`))
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "sum-retry-ok"})
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{
						{"role": "assistant", "kind": "text", "text": "Recovered summary after 502."},
					},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer fakeHub.Close()

		fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
			case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages"):
				cardSends.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_card_1"}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		defer fakeFeishu.Close()

		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
		mgr.summaryPollEvery = 10 * time.Millisecond
		mgr.summaryRetryMaxAttempts = 5
		mgr.summaryRetryInitialWait = 10 * time.Millisecond
		mgr.summaryRetryMaxWait = 30 * time.Millisecond

		bot := store.BotConfig{
			ID:          "bot1",
			Name:        "Bot1",
			OwnerOpenID: "ou_owner_1",
		}
		rec := store.MeetingRecord{
			ID:            "mt_sum_retry_1",
			BotID:         "bot1",
			MeetingID:     "vc_sum_retry_1",
			Topic:         "Rolling Upgrade Summary",
			SummaryChatID: "oc_target_group_1",
		}
		client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

		sum, err := mgr.generateAndDeliverSummary(rec, bot, client, []string{"Alice: Shipped fix"}, newParticipantDirectory(), "ou_bot")
		if err != nil {
			t.Fatalf("expected summary to succeed after transient 502/503 retries, got err: %v", err)
		}
		if sum != "Recovered summary after 502." {
			t.Fatalf("unexpected summary: %q", sum)
		}
		if startCalls.Load() != 3 {
			t.Fatalf("expected 3 StartConversation attempts (2 transient + 1 ok), got %d", startCalls.Load())
		}
		if cardSends.Load() != 1 {
			t.Fatalf("expected summary card sent exactly once, got %d", cardSends.Load())
		}
	})

	t.Run("retries WaitForAnswer transient session error status and delivers once", func(t *testing.T) {
		var startCalls atomic.Int32
		var cardSends atomic.Int32

		fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
				n := startCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": fmt.Sprintf("sum-wait-%d", n)})
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
				if strings.Contains(r.URL.Path, "sum-wait-1") {
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "error"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
				if strings.Contains(r.URL.Path, "sum-wait-1") {
					_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{
						{"role": "assistant", "kind": "text", "text": "Recovered summary after WaitForAnswer error."},
					},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer fakeHub.Close()

		fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
			case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages"):
				cardSends.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_card_w"}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		defer fakeFeishu.Close()

		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
		mgr.summaryPollEvery = 10 * time.Millisecond
		mgr.summaryRetryMaxAttempts = 5
		mgr.summaryRetryInitialWait = 10 * time.Millisecond
		mgr.summaryRetryMaxWait = 30 * time.Millisecond

		bot := store.BotConfig{ID: "bot1", Name: "Bot1", OwnerOpenID: "ou_owner_1"}
		rec := store.MeetingRecord{ID: "mt_sum_wait_1", BotID: "bot1", MeetingID: "vc_sum_wait_1", Topic: "Wait Retry"}
		client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

		sum, err := mgr.generateAndDeliverSummary(rec, bot, client, []string{"Alice: Done"}, newParticipantDirectory(), "ou_bot")
		if err != nil {
			t.Fatalf("expected summary to succeed after WaitForAnswer error retry, got: %v", err)
		}
		if sum != "Recovered summary after WaitForAnswer error." {
			t.Fatalf("unexpected summary: %q", sum)
		}
		if startCalls.Load() != 2 {
			t.Fatalf("expected 2 StartConversation calls (1 failed session + 1 retry), got %d", startCalls.Load())
		}
		if cardSends.Load() != 1 {
			t.Fatalf("expected summary card sent exactly once, got %d", cardSends.Load())
		}
	})

	t.Run("does not retry non-transient HTTP 400 and respects shutdownCtx cancellation", func(t *testing.T) {
		var calls400 atomic.Int32
		hub400 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls400.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid request payload"}`))
		}))
		defer hub400.Close()

		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		mgr := NewManager(st, hub.New(hub400.URL, "hub-tok"), nil)
		mgr.summaryRetryMaxAttempts = 5
		mgr.summaryRetryInitialWait = 10 * time.Millisecond

		_, err = mgr.generateAndDeliverSummary(
			store.MeetingRecord{ID: "mt_400", BotID: "bot1", MeetingID: "vc_400"},
			store.BotConfig{ID: "bot1", Name: "Bot1"},
			nil,
			[]string{"Alice: Hi"},
			newParticipantDirectory(),
			"",
		)
		if err == nil || calls400.Load() != 1 {
			t.Fatalf("expected HTTP 400 to fail immediately without retry; calls=%d err=%v", calls400.Load(), err)
		}

		// Shutdown cancellation aborts backoff wait promptly.
		var calls502 atomic.Int32
		hub502 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls502.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"stage":"launchers_pending"}`))
		}))
		defer hub502.Close()

		shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
		mgr2 := NewManager(st, hub.New(hub502.URL, "hub-tok"), nil)
		mgr2.SetShutdownContext(shutdownCtx)
		mgr2.summaryRetryMaxAttempts = 5
		mgr2.summaryRetryInitialWait = 5 * time.Second
		mgr2.summaryRetryMaxWait = 10 * time.Second

		go func() {
			time.Sleep(40 * time.Millisecond)
			shutdownCancel()
		}()

		start := time.Now()
		_, err = mgr2.generateAndDeliverSummary(
			store.MeetingRecord{ID: "mt_cancel", BotID: "bot1", MeetingID: "vc_cancel"},
			store.BotConfig{ID: "bot1", Name: "Bot1"},
			nil,
			[]string{"Alice: Hi"},
			newParticipantDirectory(),
			"",
		)
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("expected error when shutdownCtx cancels during retry backoff")
		}
		if elapsed > time.Second {
			t.Fatalf("expected shutdownCtx to abort retry sleep promptly, took %s", elapsed)
		}
		if calls502.Load() != 1 {
			t.Fatalf("expected only 1 attempt before shutdown cancellation, got %d", calls502.Load())
		}
	})

	t.Run("isTransientHubSummaryError matrix", func(t *testing.T) {
		transient := []error{
			errors.New(`hub POST /api/v1/assistant/conversations: HTTP 502: {"detail":"launcher \"fakemodel\" probe did not answer","stage":"launchers_pending"}`),
			errors.New("hub POST /api/v1/assistant/conversations: HTTP 503: Service Unavailable"),
			errors.New("hub POST /api/v1/assistant/conversations: HTTP 504: Gateway Timeout"),
			errors.New("Post http://127.0.0.1:9999/api/v1/assistant/conversations: dial tcp 127.0.0.1:9999: connect: connection refused"),
			fmt.Errorf("wrapped transport: %w", io.EOF),
			fmt.Errorf("wrapped unexpected: %w", io.ErrUnexpectedEOF),
		}
		for _, err := range transient {
			if !isTransientHubSummaryError(err) {
				t.Fatalf("expected transient error for %v", err)
			}
		}
		nonTransient := []error{
			nil,
			context.Canceled,
			context.DeadlineExceeded,
			errors.New("hub POST /api/v1/assistant/conversations: HTTP 400: bad request"),
			errors.New("hub POST /api/v1/assistant/conversations: HTTP 401: unauthorized"),
			errors.New("hub POST /api/v1/assistant/conversations: HTTP 403: forbidden"),
		}
		for _, err := range nonTransient {
			if isTransientHubSummaryError(err) {
				t.Fatalf("expected non-transient error for %v", err)
			}
		}
	})
}

func TestSanitizeEndReasonRedactsSecretsAndBoundsLength(t *testing.T) {
	got := sanitizeEndReason("poll:api_error:122001\nsecret=sk-1234567890abcdefghijklmnop")
	if strings.Contains(got, "sk-1234567890abcdefghijklmnop") || strings.Contains(got, "\n") {
		t.Fatalf("sanitizeEndReason leaked secret or newline: %q", got)
	}
	longReason := strings.Repeat("a", maxEndReasonRunes+50)
	if trimmed := sanitizeEndReason(longReason); len([]rune(trimmed)) != maxEndReasonRunes {
		t.Fatalf("expected bounded end_reason length %d, got %d", maxEndReasonRunes, len([]rune(trimmed)))
	}
}

// Keep unused-import guard clean when tests evolve.
var _ = sync.Mutex{}
