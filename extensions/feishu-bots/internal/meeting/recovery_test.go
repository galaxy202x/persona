package meeting

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestRecoverActiveMeetingsResumesPollsDeduplicatesAndFinalizesSummary(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	rec := store.MeetingRecord{
		ID:            "mt_recover_1",
		BotID:         "bot1",
		MeetingID:     "vc_live_recover",
		MeetingNo:     "123456789",
		Topic:         "Architecture Sync",
		Status:        "active",
		JoinedAt:      now.Add(-30 * time.Minute),
		LinesCount:    2,
		PollPageToken: "tok_prev",
	}
	if err := st.SaveMeeting(rec); err != nil {
		t.Fatal(err)
	}
	// Pre-persist two transcript lines before simulated restart.
	if err := st.AppendMeetingTranscript(rec.ID, store.TranscriptEntry{
		Speaker: "Alice",
		Text:    "First line before restart",
		At:      now.Add(-10 * time.Minute),
		EventID: "ev_1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendMeetingTranscript(rec.ID, store.TranscriptEntry{
		Speaker: "Bob",
		Text:    "Second chat line before restart",
		IsChat:  true,
		At:      now.Add(-5 * time.Minute),
		EventID: "ev_2",
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate restart by opening a fresh Store over the same directory.
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var pollTokens []string
	var summaryPrompt string
	var ownerCardSent bool
	var pollCount int

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			mu.Lock()
			pollCount++
			n := pollCount
			pollTokens = append(pollTokens, r.URL.Query().Get("page_token"))
			mu.Unlock()
			if n == 1 {
				// Return one already-persisted event (ev_2) and one new event (ev_3).
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"page_token": "tok_next",
						"items": []map[string]any{
							{"event_id": "ev_2", "speaker_name": "Bob", "content": "Second chat line before restart", "event_type": "chat"},
							{"event_id": "ev_3", "speaker_name": "Carol", "content": "Third line after restart", "event_type": "transcript"},
						},
					},
				})
				return
			}
			// Second poll signals meeting ended (Feishu code 131006).
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 131006, "msg": "meeting has ended"})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages"):
			mu.Lock()
			ownerCardSent = true
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_sum_1"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			summaryPrompt, _ = body["prompt"].(string)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "sum-1"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"role": "assistant", "kind": "text", "text": "Summary: agreed on recovery plan."},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeHub.Close()

	hc := hub.New(fakeHub.URL, "hub-tok")
	mgr := NewManager(st2, hc, nil)
	mgr.now = func() time.Time { return now }
	mgr.pollInterval = 25 * time.Millisecond
	mgr.summaryPollEvery = 10 * time.Millisecond

	bot := store.BotConfig{
		ID:          "bot1",
		Name:        "Meeting Bot",
		Enabled:     true,
		AppID:       "cli_1",
		AppSecret:   "sec_1",
		OwnerOpenID: "ou_owner_1",
	}
	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

	resumed := mgr.RecoverActiveMeetings(context.Background(), []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client {
		return client
	})
	if resumed != 1 {
		t.Fatalf("RecoverActiveMeetings resumed = %d, want 1", resumed)
	}

	// Wait for watchLoop to poll, finalize, and generate summary.
	deadline := time.Now().Add(3 * time.Second)
	var final store.MeetingRecord
	for time.Now().Before(deadline) {
		if m, ok := st2.FindMeeting("bot1", rec.ID); ok && m.Status == "ended" {
			final = m
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if final.Status != "ended" {
		t.Fatalf("expected recovered meeting to finalize to ended, got %+v", final)
	}
	if final.LinesCount != 3 {
		t.Fatalf("expected LinesCount=3 (no lost or duplicated lines), got %d", final.LinesCount)
	}
	if final.Summary != "Summary: agreed on recovery plan." {
		t.Fatalf("unexpected summary: %q", final.Summary)
	}
	if final.PollPageToken != "tok_next" {
		t.Fatalf("expected PollPageToken=tok_next, got %q", final.PollPageToken)
	}

	entries, err := st2.LoadAllMeetingTranscript(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 deduplicated transcript entries on disk, got %d: %+v", len(entries), entries)
	}
	if entries[0].Text != "First line before restart" || entries[1].Text != "Second chat line before restart" || entries[2].Text != "Third line after restart" {
		t.Fatalf("unexpected persisted entries: %+v", entries)
	}

	mu.Lock()
	gotTokens := append([]string(nil), pollTokens...)
	gotPrompt := summaryPrompt
	gotOwnerCard := ownerCardSent
	mu.Unlock()
	if len(gotTokens) < 2 || gotTokens[0] != "tok_prev" || gotTokens[1] != "tok_next" {
		t.Fatalf("expected poll page_tokens [tok_prev, tok_next...], got %+v", gotTokens)
	}
	if !strings.Contains(gotPrompt, "First line before restart") || !strings.Contains(gotPrompt, "Third line after restart") {
		t.Fatalf("summary prompt missing pre- or post-restart transcript: %q", gotPrompt)
	}
	if !gotOwnerCard {
		t.Fatal("expected summary card to be sent to owner")
	}
}

func TestRecoverActiveMeetingsConvergesExpiredDisabledAndDuplicateRecords(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)

	// 1. Expired active meeting (>4h) with persisted transcript -> should converge to ended + backfill summary.
	expiredRec := store.MeetingRecord{
		ID:        "mt_expired",
		BotID:     "bot_ok",
		MeetingID: "vc_expired",
		Topic:     "Long Expired Sync",
		Status:    "active",
		JoinedAt:  now.Add(-5 * time.Hour),
	}
	if err := st.SaveMeeting(expiredRec); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendMeetingTranscript(expiredRec.ID, store.TranscriptEntry{
		Speaker: "Alice",
		Text:    "Shipped v1",
		At:      now.Add(-4*time.Hour - 30*time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Active meeting belonging to a disabled bot -> should converge to ended without resuming.
	disabledRec := store.MeetingRecord{
		ID:        "mt_disabled",
		BotID:     "bot_off",
		MeetingID: "vc_disabled",
		Topic:     "Disabled Bot Meeting",
		Status:    "active",
		JoinedAt:  now.Add(-20 * time.Minute),
	}
	if err := st.SaveMeeting(disabledRec); err != nil {
		t.Fatal(err)
	}

	// 3. Duplicate active records for the SAME meeting (shared meeting_id/meeting_no): older one
	// converges to ended, newest resumes. Meanwhile a distinct concurrent active meeting on the
	// same bot ALSO resumes.
	olderDup := store.MeetingRecord{
		ID:        "mt_dup_old",
		BotID:     "bot_ok",
		MeetingID: "vc_dup_same",
		MeetingNo: "333444555",
		Topic:     "Older Duplicate Same Meeting",
		Status:    "active",
		JoinedAt:  now.Add(-40 * time.Minute),
	}
	newerDup := store.MeetingRecord{
		ID:        "mt_dup_new",
		BotID:     "bot_ok",
		MeetingID: "vc_dup_same",
		MeetingNo: "333444555",
		Topic:     "Newer Active Same Meeting",
		Status:    "active",
		JoinedAt:  now.Add(-10 * time.Minute),
	}
	concurrentDistinct := store.MeetingRecord{
		ID:        "mt_concurrent_distinct",
		BotID:     "bot_ok",
		MeetingID: "vc_distinct_2",
		MeetingNo: "666777888",
		Topic:     "Concurrent Second Meeting",
		Status:    "active",
		JoinedAt:  now.Add(-15 * time.Minute),
	}
	if err := st.SaveMeeting(olderDup); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveMeeting(concurrentDistinct); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveMeeting(newerDup); err != nil {
		t.Fatal(err)
	}

	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "sum-exp"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"role": "assistant", "kind": "text", "text": "Backfilled summary for expired meeting."},
				},
			})
		}
	}))
	defer fakeHub.Close()

	var leaveMu sync.Mutex
	var leftMeetingIDs []string
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			leaveMu.Lock()
			leftMeetingIDs = append(leftMeetingIDs, body["meeting_id"])
			leaveMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
	mgr.now = func() time.Time { return now }
	mgr.pollInterval = 50 * time.Millisecond
	mgr.summaryPollEvery = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bots := []store.BotConfig{
		{ID: "bot_ok", Name: "OK Bot", Enabled: true, AppID: "cli_ok", AppSecret: "sec_ok"},
		{ID: "bot_off", Name: "Off Bot", Enabled: false, AppID: "cli_off", AppSecret: "sec_off"},
	}
	client := feishu.NewClient("cli_ok", "sec_ok", "feishu").WithBaseURL(fakeFeishu.URL)

	resumed := mgr.RecoverActiveMeetings(ctx, bots, func(b store.BotConfig) *feishu.Client {
		if b.ID == "bot_ok" {
			return client
		}
		return nil
	})
	if resumed != 2 {
		t.Fatalf("expected 2 resumed distinct meetings (mt_dup_new + mt_concurrent_distinct), got %d", resumed)
	}

	gotExp, _ := st.FindMeeting("", "mt_expired")
	if gotExp.Status != "ended" || gotExp.LinesCount != 1 || gotExp.Summary != "Backfilled summary for expired meeting." {
		t.Fatalf("unexpected expired meeting convergence: %+v", gotExp)
	}
	leaveMu.Lock()
	leftExpired := false
	for _, id := range leftMeetingIDs {
		if id == "vc_expired" {
			leftExpired = true
		}
	}
	leaveMu.Unlock()
	if !leftExpired {
		t.Fatalf("expected BotLeaveMeeting called for expired meeting vc_expired, got %v", leftMeetingIDs)
	}
	gotDis, _ := st.FindMeeting("", "mt_disabled")
	if gotDis.Status != "ended" {
		t.Fatalf("expected disabled-bot meeting to converge to ended, got %+v", gotDis)
	}
	gotOldDup, _ := st.FindMeeting("", "mt_dup_old")
	if gotOldDup.Status != "ended" {
		t.Fatalf("expected older duplicate active meeting to converge to ended, got %+v", gotOldDup)
	}
	gotNewDup, _ := st.FindMeeting("", "mt_dup_new")
	if gotNewDup.Status != "active" {
		t.Fatalf("expected newest meeting to remain active while polling, got %+v", gotNewDup)
	}
	gotDistinct, _ := st.FindMeeting("", "mt_concurrent_distinct")
	if gotDistinct.Status != "active" {
		t.Fatalf("expected distinct concurrent meeting on same bot to remain active, got %+v", gotDistinct)
	}

	cancel()
	time.Sleep(80 * time.Millisecond)
}

func TestPollErrorRateLimitedLoggingPermissionHintAndRecoveryClear(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	var logMu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}

	var phase atomic.Int32 // 0: perm error 99991672 (3 polls), 1: recover ok with 1 line, 2: meeting ended
	var pollCalls atomic.Int32
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_err_test"}})
		case "/open-apis/vc/v1/bots/events":
			c := pollCalls.Add(1)
			switch phase.Load() {
			case 0:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 99991672, "msg": "Access denied. Missing scope vc:meeting.meetingevent:read"})
				if c >= 4 {
					// Stay on phase 0 until test advances it.
				}
			case 1:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"page_token": "tok_ok",
						"items": []map[string]any{
							{"event_id": "ev_ok_1", "speaker_name": "Alice", "content": "Recovered caption", "event_type": "transcript"},
						},
					},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte("not found"))
			}
		case "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	// Fake Hub that fails StartConversation to test summary failure logging & MeetingRecord.Error persistence.
	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("hub internal error"))
	}))
	defer fakeHub.Close()

	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), logf)
	mgr.pollInterval = 20 * time.Millisecond
	mgr.pollErrLogWindow = 10 * time.Second // wide enough that repeated identical errors within test only log once

	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)
	bot := store.BotConfig{ID: "bot1", Name: "Bot 1"}

	rec, err := mgr.JoinByNumber(context.Background(), bot, client, "987654321", "", "Permission Test")
	if err != nil {
		t.Fatalf("join failed: %v", err)
	}

	// Wait for >= 4 error polls.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && pollCalls.Load() < 4 {
		time.Sleep(15 * time.Millisecond)
	}
	if pollCalls.Load() < 4 {
		t.Fatalf("expected >=4 polls, got %d", pollCalls.Load())
	}

	// Verify permission hint written to MeetingRecord.Error and poll error logged only once (rate-limited).
	midRec, ok := st.FindMeeting("bot1", rec.ID)
	if !ok {
		t.Fatal("meeting record not found")
	}
	if !strings.Contains(midRec.Error, "99991672") || !strings.Contains(midRec.Error, "vc:meeting.meetingevent:read") || !strings.Contains(midRec.Error, "vc.bot.meeting_activity_v1") {
		t.Fatalf("expected actionable permission hint in MeetingRecord.Error, got %q", midRec.Error)
	}
	logMu.Lock()
	pollErrLogs := 0
	for _, l := range logs {
		if strings.Contains(l, "poll error:") {
			pollErrLogs++
		}
	}
	logMu.Unlock()
	if pollErrLogs != 1 {
		t.Fatalf("expected rate-limited poll error log count = 1, got %d (logs: %v)", pollErrLogs, logs)
	}

	// Switch to phase 1 (healthy poll): Error must be cleared and first activity logged & persisted.
	phase.Store(1)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := st.FindMeeting("bot1", rec.ID)
		if cur.Error == "" && cur.LinesCount >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	recAfterRecover, _ := st.FindMeeting("bot1", rec.ID)
	if recAfterRecover.Error != "" {
		t.Fatalf("expected MeetingRecord.Error cleared after poll recovery, got %q", recAfterRecover.Error)
	}
	if recAfterRecover.LinesCount != 1 {
		t.Fatalf("expected LinesCount=1 after recovered poll, got %d", recAfterRecover.LinesCount)
	}

	// Switch to phase 2 (HTTP 404 -> ended): finalize should run, record summary error, and preserve LinesCount & transcript.
	phase.Store(2)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := st.FindMeeting("bot1", rec.ID)
		if cur.Status == "ended" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	finalRec, _ := st.FindMeeting("bot1", rec.ID)
	if finalRec.Status != "ended" {
		t.Fatalf("expected 404 to converge meeting to ended, got %+v", finalRec)
	}
	if finalRec.LinesCount != 1 {
		t.Fatalf("expected LinesCount=1 preserved after summary failure, got %d", finalRec.LinesCount)
	}
	if !strings.Contains(finalRec.Error, "summary:") {
		t.Fatalf("expected summary failure recorded in MeetingRecord.Error, got %q", finalRec.Error)
	}
	entries, err := st.LoadAllMeetingTranscript(rec.ID)
	if err != nil || len(entries) != 1 || entries[0].Text != "Recovered caption" {
		t.Fatalf("expected persisted transcript preserved, got %+v (err=%v)", entries, err)
	}

	logMu.Lock()
	hasFirstActivityLog := false
	hasSummaryErrLog := false
	for _, l := range logs {
		if strings.Contains(l, "first activity captured (source=poll)") {
			hasFirstActivityLog = true
		}
		if strings.Contains(l, "summary failed:") {
			hasSummaryErrLog = true
		}
	}
	logMu.Unlock()
	if !hasFirstActivityLog {
		t.Fatalf("expected first activity diagnostic log, logs=%v", logs)
	}
	if !hasSummaryErrLog {
		t.Fatalf("expected summary failure log, logs=%v", logs)
	}
}

func TestIsMeetingEndedErrorCoverage(t *testing.T) {
	endedCases := []error{
		&feishu.APIError{Op: "bot_meeting_events", Code: 20001, Msg: "ended"},
		&feishu.APIError{Op: "bot_meeting_events", Code: 131006, Msg: "ended"},
		&feishu.APIError{Op: "bot_meeting_events", Code: 121004, Msg: "meeting not found"},
		fmt.Errorf("feishu bot_meeting_events: HTTP 404: invalid character"),
		fmt.Errorf("meeting does not exist"),
		fmt.Errorf("bot is not in the meeting"),
		fmt.Errorf("会议不存在"),
		fmt.Errorf("机器人不在会议中"),
		fmt.Errorf("会议已结束"),
	}
	for _, err := range endedCases {
		if !isMeetingEndedError(err) {
			t.Fatalf("expected isMeetingEndedError(%v) == true", err)
		}
	}

	nonEndedCases := []error{
		&feishu.APIError{Op: "bot_meeting_events", Code: 99991672, Msg: "missing scope"},
		fmt.Errorf("context deadline exceeded"),
		fmt.Errorf("feishu bot_meeting_events: HTTP 502: bad gateway"),
	}
	for _, err := range nonEndedCases {
		if isMeetingEndedError(err) {
			t.Fatalf("expected isMeetingEndedError(%v) == false", err)
		}
	}
}

func TestRecoverRespectsInFlightJoinAndKeepsLinesCountMonotonicAndStripsAutoJoinCursor(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)

	// 1. Recovery must respect joiningByBot / joiningByMeeting reservations.
	if err := st.SaveMeeting(store.MeetingRecord{
		ID:        "mt_conflict_join",
		BotID:     "bot_busy",
		MeetingID: "vc_conflict",
		MeetingNo: "555666777",
		Status:    "active",
		JoinedAt:  now.Add(-5 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Upgraded/compacted active meeting with pre-existing LinesCount=50 and no JSONL file
	// must advance monotonically to 51 on next activity instead of dropping to 1.
	if err := st.SaveMeeting(store.MeetingRecord{
		ID:            "mt_monotonic",
		BotID:         "bot_mono",
		MeetingID:     "vc_mono",
		MeetingNo:     "888999000",
		Status:        "active",
		JoinedAt:      now.Add(-5 * time.Minute),
		LinesCount:    50,
		PollPageToken: "internal_cursor_secret",
	}); err != nil {
		t.Fatal(err)
	}

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	mgr := NewManager(st, nil, nil)
	mgr.now = func() time.Time { return now }
	mgr.pollInterval = time.Hour

	// Simulate an in-flight join reservation on bot_busy for meeting 555666777.
	mgr.mu.Lock()
	mgr.addBotJoiningLocked("bot_busy", "555666777")
	mgr.joiningByMeeting["555666777"] = "bot_busy"
	mgr.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := feishu.NewClient("cli_x", "sec_x", "feishu").WithBaseURL(fakeFeishu.URL)
	bots := []store.BotConfig{
		{ID: "bot_busy", Name: "Busy", Enabled: true, AppID: "cli_1", AppSecret: "sec_1"},
		{ID: "bot_mono", Name: "Mono", Enabled: true, AppID: "cli_2", AppSecret: "sec_2"},
	}

	resumed := mgr.RecoverActiveMeetings(ctx, bots, func(store.BotConfig) *feishu.Client { return client })
	if resumed != 1 {
		t.Fatalf("expected only bot_mono resumed while bot_busy is joining, got %d", resumed)
	}
	if rec, _ := st.FindMeeting("bot_busy", "mt_conflict_join"); rec.Status != "ended" {
		t.Fatalf("expected conflicting active record to converge to ended, got %+v", rec)
	}

	// Verify AutoJoinExternal already_joined strips PollPageToken.
	autoRes := mgr.AutoJoinExternal(ctx, ExternalAutoJoinRequest{MeetingNo: "888999000"}, bots, func(store.BotConfig) *feishu.Client { return client })
	if autoRes.Status != "already_joined" || autoRes.Meeting == nil {
		t.Fatalf("expected already_joined with meeting snapshot, got %+v", autoRes)
	}
	if autoRes.Meeting.PollPageToken != "" {
		t.Fatalf("expected PollPageToken stripped from AutoJoinExternal response, got %q", autoRes.Meeting.PollPageToken)
	}

	// Ingest one new caption on bot_mono and verify LinesCount advances monotonically to 51.
	mgr.OnMeetingActivity("bot_mono", "", "", feishu.MeetingActivityEvent{
		MeetingID:   "vc_mono",
		EventID:     "ev_mono_1",
		SpeakerName: "Alice",
		Text:        "New line after upgrade",
		Source:      "push",
	})
	monoRec, _ := st.FindMeeting("bot_mono", "mt_monotonic")
	if monoRec.LinesCount != 51 {
		t.Fatalf("expected monotonic LinesCount=51, got %d", monoRec.LinesCount)
	}

	cancel()
	time.Sleep(60 * time.Millisecond)
}

func TestRecoverDoesNotLeaveOrEndLiveMeetingAndFlushesFirstRecoveredActivityWithPersistedHistory(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)

	// Case A: An older expired record shares MeetingID "vc_shared" with a newer active record.
	// ListMeetings returns newest first, so mt_shared_new resumes first; mt_shared_old must NOT call BotLeaveMeeting!
	if err := st.SaveMeeting(store.MeetingRecord{
		ID:        "mt_shared_old",
		BotID:     "bot_shared",
		MeetingID: "vc_shared",
		MeetingNo: "777888999",
		Status:    "active",
		JoinedAt:  now.Add(-5 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveMeeting(store.MeetingRecord{
		ID:            "mt_shared_new",
		BotID:         "bot_shared",
		MeetingID:     "vc_shared",
		MeetingNo:     "777888999",
		Status:        "active",
		JoinedAt:      now.Add(-15 * time.Minute),
		LinesCount:    2,
		PollPageToken: "cursor_xyz_secret",
		Error:         `poll: Get "https://open.feishu.cn/open-apis/vc/v1/bots/events?meeting_id=vc_shared&page_size=50&page_token=cursor_xyz_secret": i/o timeout`,
	}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		if err := st.AppendMeetingTranscript("mt_shared_new", store.TranscriptEntry{
			Speaker: "Alice",
			Text:    fmt.Sprintf("pre-restart line %d", i),
			At:      now.Add(-10 * time.Minute),
			EventID: fmt.Sprintf("ev_pre_%d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}

	var leaveMu sync.Mutex
	var leftIDs []string
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_live_concurrent"}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			leaveMu.Lock()
			leftIDs = append(leftIDs, body["meeting_id"])
			leaveMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	mgr := NewManager(st, nil, nil)
	mgr.now = func() time.Time { return now }
	mgr.pollInterval = time.Hour

	client := feishu.NewClient("cli_s", "sec_s", "feishu").WithBaseURL(fakeFeishu.URL)
	botShared := store.BotConfig{ID: "bot_shared", Name: "Shared", Enabled: true, AppID: "cli_s", AppSecret: "sec_s"}
	botConcurrent := store.BotConfig{ID: "bot_conc", Name: "Conc", Enabled: true, AppID: "cli_c", AppSecret: "sec_c"}

	// Case B: Simulate a join that already completed before async RecoverActiveMeetings runs.
	// Its active record is present in Store AND already running in activeByBot/activeByMeeting.
	liveRec, err := mgr.JoinByNumber(context.Background(), botConcurrent, client, "333444555", "", "Live Concurrent")
	if err != nil {
		t.Fatalf("concurrent JoinByNumber failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	resumed := mgr.RecoverActiveMeetings(ctx, []store.BotConfig{botShared, botConcurrent}, func(store.BotConfig) *feishu.Client { return client })
	if resumed != 1 {
		t.Fatalf("expected 1 newly recovered meeting (mt_shared_new; bot_conc already live), got %d", resumed)
	}

	// Verify bot_conc's live session was NOT converged to ended.
	gotLive, _ := st.FindMeeting("bot_conc", liveRec.ID)
	if gotLive.Status != "active" {
		t.Fatalf("expected already-running session %s to stay active, got %+v", liveRec.ID, gotLive)
	}

	// Verify mt_shared_old converged to ended WITHOUT calling BotLeaveMeeting on vc_shared.
	gotOld, _ := st.FindMeeting("bot_shared", "mt_shared_old")
	if gotOld.Status != "ended" {
		t.Fatalf("expected mt_shared_old ended, got %+v", gotOld)
	}
	leaveMu.Lock()
	for _, id := range leftIDs {
		if id == "vc_shared" {
			leaveMu.Unlock()
			t.Fatalf("BotLeaveMeeting was called on vc_shared while newer session owns it! leftIDs=%v", leftIDs)
		}
	}
	leaveMu.Unlock()

	// Verify AutoJoinExternal strips embedded page_token from Error as well as PollPageToken.
	autoRes := mgr.AutoJoinExternal(ctx, ExternalAutoJoinRequest{MeetingNo: "777888999"}, []store.BotConfig{botShared}, func(store.BotConfig) *feishu.Client { return client })
	if autoRes.Status != "already_joined" || autoRes.Meeting == nil {
		t.Fatalf("expected already_joined for 777888999, got %+v", autoRes)
	}
	if autoRes.Meeting.PollPageToken != "" || strings.Contains(autoRes.Meeting.Error, "cursor_xyz_secret") {
		t.Fatalf("AutoJoinExternal leaked poll cursor: %+v", autoRes.Meeting)
	}

	// Case C: Recovered session already has 2 persisted lines; the very first new caption after recovery
	// must flush LinesCount=3 to disk immediately even within the throttle window.
	mgr.OnMeetingActivity("bot_shared", "", "", feishu.MeetingActivityEvent{
		MeetingID:   "vc_shared",
		EventID:     "ev_post_1",
		SpeakerName: "Bob",
		Text:        "First caption after recovery with existing history",
		Source:      "push",
	})
	gotNew, _ := st.FindMeeting("bot_shared", "mt_shared_new")
	if gotNew.LinesCount != 3 {
		t.Fatalf("expected immediate LinesCount=3 flush after recovery with non-empty history, got %d", gotNew.LinesCount)
	}

	_ = mgr.Leave(context.Background(), "bot_conc", liveRec.MeetingID)
	cancel()
	time.Sleep(60 * time.Millisecond)
}

func TestShutdownDetachesRecoveredMeetingWithoutLeavingOrEndingAndFlushesState(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)
	rec := store.MeetingRecord{
		ID:            "mt_shutdown_rec",
		BotID:         "bot1",
		MeetingID:     "vc_shutdown_rec",
		MeetingNo:     "123456789",
		Topic:         "Hot Upgrade Live Sync",
		Status:        "active",
		JoinedAt:      now.Add(-20 * time.Minute),
		LinesCount:    1,
		PollPageToken: "tok_before",
	}
	if err := st.SaveMeeting(rec); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendMeetingTranscript(rec.ID, store.TranscriptEntry{
		Speaker: "Alice",
		Text:    "Line before upgrade",
		At:      now.Add(-5 * time.Minute),
		EventID: "ev_pre",
	}); err != nil {
		t.Fatal(err)
	}

	var leaveCalls atomic.Int32
	var summaryCalls atomic.Int32
	var pollCalls atomic.Int32
	inFlightPollStarted := make(chan struct{}, 1)
	unblockInFlightPoll := make(chan struct{})

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/events":
			n := pollCalls.Add(1)
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"page_token": "tok_after_poll1",
						"items": []map[string]any{
							{"event_id": "ev_post_1", "speaker_name": "Bob", "content": "Line after first recovery", "event_type": "transcript"},
						},
					},
				})
				return
			}
			// Second poll stays in-flight until process shutdown cancels it, verifying
			// pollOnce treats shutdown context cancellation as a clean detach (no finalize, no poll error).
			select {
			case inFlightPollStarted <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-unblockInFlightPoll:
			}
		case "/open-apis/vc/v1/bots/leave":
			leaveCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer func() {
		close(unblockInFlightPoll)
		fakeFeishu.Close()
	}()

	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		summaryCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "sum-unexpected"})
	}))
	defer fakeHub.Close()

	var logMu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}

	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), logf)
	curNow := now
	var nowMu sync.Mutex
	mgr.now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}
	mgr.pollInterval = 25 * time.Millisecond
	mgr.statePersistEveryN = 100 // force throttled in-memory LinesCount/LastActivityAt so detach must flush
	mgr.statePersistWindow = time.Hour

	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	mgr.SetShutdownContext(shutdownCtx)

	bot := store.BotConfig{ID: "bot1", Name: "Bot 1", Enabled: true, AppID: "cli_1", AppSecret: "sec_1"}
	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

	resumed := mgr.RecoverActiveMeetings(shutdownCtx, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client })
	if resumed != 1 {
		t.Fatalf("RecoverActiveMeetings resumed = %d, want 1", resumed)
	}

	// Wait until the first poll finishes and the second poll is actively blocked in-flight.
	select {
	case <-inFlightPollStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for in-flight poll (pollCalls=%d)", pollCalls.Load())
	}

	// Ingest two more captions inside the throttle window so LinesCount (4) and LastActivityAt
	// are ahead of what was last flushed to meetings.json (LinesCount=2 from initial recovery flush).
	nowMu.Lock()
	curNow = now.Add(3 * time.Second)
	expectedLastAct := curNow.UTC()
	nowMu.Unlock()
	mgr.OnMeetingActivity("bot1", "", "", feishu.MeetingActivityEvent{
		MeetingID:   "vc_shutdown_rec",
		EventID:     "ev_push_2",
		SpeakerName: "Carol",
		Text:        "Throttled line 1",
		Source:      "push",
	})
	mgr.OnMeetingActivity("bot1", "", "", feishu.MeetingActivityEvent{
		MeetingID:   "vc_shutdown_rec",
		EventID:     "ev_push_3",
		SpeakerName: "Dave",
		Text:        "Throttled line 2",
		Source:      "push",
	})

	// Simulate Hub hot-upgrade / graceful extension process shutdown.
	shutdownCancel()

	// watchLoop must exit cleanly and release active maps.
	waitUntil(t, 2*time.Second, func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.activeByBot["bot1"] == nil && mgr.activeByMeeting["vc_shutdown_rec"] == nil && mgr.activeByMeeting["123456789"] == nil
	})

	if leaveCalls.Load() != 0 {
		t.Fatalf("expected 0 BotLeaveMeeting calls on process shutdown, got %d", leaveCalls.Load())
	}
	if summaryCalls.Load() != 0 {
		t.Fatalf("expected 0 Hub summary calls on process shutdown, got %d", summaryCalls.Load())
	}

	// Reload store from disk to verify detached record is still active with flushed metadata and no poll error.
	stReload, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := stReload.FindMeeting("bot1", rec.ID)
	if !ok {
		t.Fatalf("expected meeting record %s on disk after shutdown", rec.ID)
	}
	if got.Status != "active" {
		t.Fatalf("expected status=active after process shutdown, got %q (%+v)", got.Status, got)
	}
	if !got.EndedAt.IsZero() {
		t.Fatalf("expected EndedAt zero after detach, got %v", got.EndedAt)
	}
	if got.Error != "" {
		t.Fatalf("expected empty Error after shutdown detach (no 'poll: context canceled'), got %q", got.Error)
	}
	if got.Summary != "" {
		t.Fatalf("expected empty Summary after shutdown detach, got %q", got.Summary)
	}
	if got.LinesCount != 4 {
		t.Fatalf("expected flushed LinesCount=4 after shutdown detach, got %d", got.LinesCount)
	}
	if got.PollPageToken != "tok_after_poll1" {
		t.Fatalf("expected PollPageToken=tok_after_poll1 preserved, got %q", got.PollPageToken)
	}
	if !got.LastActivityAt.Equal(expectedLastAct) {
		t.Fatalf("expected flushed LastActivityAt=%v, got %v", expectedLastAct, got.LastActivityAt)
	}

	entries, err := stReload.LoadAllMeetingTranscript(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Fatalf("expected 4 persisted transcript entries preserved, got %d", len(entries))
	}

	// Verify a freshly started Manager (new plugin process) seamlessly recovers and resumes the meeting.
	mgr2 := NewManager(stReload, nil, nil)
	mgr2.now = func() time.Time { return now.Add(10 * time.Second) }
	mgr2.pollInterval = time.Hour
	nextCtx, nextCancel := context.WithCancel(context.Background())
	defer nextCancel()
	mgr2.SetShutdownContext(nextCtx)
	if resumed2 := mgr2.RecoverActiveMeetings(nextCtx, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client }); resumed2 != 1 {
		t.Fatalf("expected restarted process to recover 1 active meeting, got %d", resumed2)
	}
	nextCancel()
	waitUntil(t, 2*time.Second, func() bool {
		mgr2.mu.Lock()
		defer mgr2.mu.Unlock()
		return mgr2.activeByBot["bot1"] == nil
	})
}

func TestShutdownDetachesFreshlyJoinedMeetingWithoutLeavingOrEnding(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	var leaveCalls atomic.Int32
	var summaryCalls atomic.Int32
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_fresh_1"}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page_token": "tok_fresh_1", "items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			leaveCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		summaryCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "sum-unexpected"})
	}))
	defer fakeHub.Close()

	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
	mgr.pollInterval = 20 * time.Millisecond
	mgr.statePersistEveryN = 100
	mgr.statePersistWindow = time.Hour

	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	mgr.SetShutdownContext(shutdownCtx)

	bot := store.BotConfig{ID: "bot-fresh", Name: "Fresh Bot", Enabled: true, AppID: "cli_f", AppSecret: "sec_f"}
	client := feishu.NewClient("cli_f", "sec_f", "feishu").WithBaseURL(fakeFeishu.URL)

	rec, err := mgr.JoinByNumber(context.Background(), bot, client, "222333444", "", "Fresh Live Meeting")
	if err != nil {
		t.Fatalf("JoinByNumber failed: %v", err)
	}

	// Wait for at least one poll cursor update, then ingest captions (2nd caption stays throttled until detach).
	waitUntil(t, 2*time.Second, func() bool {
		cur, ok := st.FindMeeting(bot.ID, rec.ID)
		return ok && cur.PollPageToken == "tok_fresh_1"
	})
	mgr.OnMeetingActivity(bot.ID, "", "", feishu.MeetingActivityEvent{
		MeetingID:   rec.MeetingID,
		EventID:     "ev_f1",
		SpeakerName: "Alice",
		Text:        "First live line",
		Source:      "push",
	})
	mgr.OnMeetingActivity(bot.ID, "", "", feishu.MeetingActivityEvent{
		MeetingID:   rec.MeetingID,
		EventID:     "ev_f2",
		SpeakerName: "Bob",
		Text:        "Second live line (throttled)",
		Source:      "push",
	})

	// Cancel process shutdown context -> must detach cleanly without leaving or ending.
	shutdownCancel()
	waitUntil(t, 2*time.Second, func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.activeByBot[bot.ID] == nil && mgr.activeByMeeting[rec.MeetingID] == nil
	})

	if leaveCalls.Load() != 0 {
		t.Fatalf("expected 0 BotLeaveMeeting calls for freshly joined meeting on shutdown, got %d", leaveCalls.Load())
	}
	if summaryCalls.Load() != 0 {
		t.Fatalf("expected 0 summary calls for freshly joined meeting on shutdown, got %d", summaryCalls.Load())
	}

	got, ok := st.FindMeeting(bot.ID, rec.ID)
	if !ok {
		t.Fatalf("meeting record %s missing after shutdown", rec.ID)
	}
	if got.Status != "active" || got.Error != "" || !got.EndedAt.IsZero() {
		t.Fatalf("expected clean active record after shutdown, got %+v", got)
	}
	if got.LinesCount != 2 || got.PollPageToken != "tok_fresh_1" {
		t.Fatalf("expected flushed LinesCount=2 and PollPageToken=tok_fresh_1, got %+v", got)
	}
}

func TestRecoverActiveMeetingsSkipsConvergenceWhenContextAlreadyCanceled(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	// Store an expired active record that would normally be converged to ended via convergeStaleRecord.
	if err := st.SaveMeeting(store.MeetingRecord{
		ID:        "mt_pre_canceled",
		BotID:     "bot1",
		MeetingID: "vc_pre_canceled",
		Status:    "active",
		JoinedAt:  now.Add(-5 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	var leaveCalls atomic.Int32
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/open-apis/vc/v1/bots/leave" {
			leaveCalls.Add(1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
	}))
	defer fakeFeishu.Close()

	mgr := NewManager(st, nil, nil)
	mgr.now = func() time.Time { return now }

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	bot := store.BotConfig{ID: "bot1", Name: "Bot 1", Enabled: true, AppID: "cli_1", AppSecret: "sec_1"}
	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

	resumed := mgr.RecoverActiveMeetings(canceledCtx, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client })
	if resumed != 0 {
		t.Fatalf("expected 0 resumed when ctx already canceled, got %d", resumed)
	}
	if leaveCalls.Load() != 0 {
		t.Fatalf("expected 0 BotLeaveMeeting calls when ctx already canceled, got %d", leaveCalls.Load())
	}
	got, ok := st.FindMeeting("bot1", "mt_pre_canceled")
	if !ok || got.Status != "active" {
		t.Fatalf("expected record untouched (status=active) when ctx already canceled, got %+v", got)
	}
}

func TestRecoveredMeetingStillFinalizesOnExplicitLeaveOnMeetingEndedAndMaxDeadline(t *testing.T) {
	runCase := func(t *testing.T, name string, trigger func(mgr *Manager, rec store.MeetingRecord)) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 25, 13, 0, 0, 0, time.UTC)
			joinedAt := now.Add(-15 * time.Minute)
			if name == "maxDeadline" {
				// Leave only 40ms remaining in the 4-hour meeting window.
				joinedAt = now.Add(-(maxMeetingDuration - 40*time.Millisecond))
			}
			rec := store.MeetingRecord{
				ID:         "mt_fin_" + name,
				BotID:      "bot1",
				MeetingID:  "vc_fin_" + name,
				MeetingNo:  "666777888",
				Topic:      "Finalize Case " + name,
				Status:     "active",
				JoinedAt:   joinedAt,
				LinesCount: 1,
			}
			if err := st.SaveMeeting(rec); err != nil {
				t.Fatal(err)
			}
			if err := st.AppendMeetingTranscript(rec.ID, store.TranscriptEntry{
				Speaker: "Alice",
				Text:    "Conclusion line",
				At:      now.Add(-2 * time.Minute),
				EventID: "ev_" + name,
			}); err != nil {
				t.Fatal(err)
			}

			var leaveCalls atomic.Int32
			var summaryCalls atomic.Int32
			fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/open-apis/auth/v3/tenant_access_token/internal":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
				case "/open-apis/vc/v1/bots/events":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
				case "/open-apis/vc/v1/bots/leave":
					leaveCalls.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				}
			}))
			defer fakeFeishu.Close()

			fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
					summaryCalls.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "sum-" + name})
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
					_ = json.NewEncoder(w).Encode(map[string]any{
						"items": []map[string]any{
							{"role": "assistant", "kind": "text", "text": "Summary for " + name},
						},
					})
				}
			}))
			defer fakeHub.Close()

			mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
			mgr.now = func() time.Time { return now }
			mgr.pollInterval = 5 * time.Second
			mgr.summaryPollEvery = 10 * time.Millisecond

			shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
			defer shutdownCancel()
			mgr.SetShutdownContext(shutdownCtx)

			bot := store.BotConfig{ID: "bot1", Name: "Bot 1", Enabled: true, AppID: "cli_1", AppSecret: "sec_1"}
			client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

			if resumed := mgr.RecoverActiveMeetings(shutdownCtx, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client }); resumed != 1 {
				t.Fatalf("expected 1 resumed, got %d", resumed)
			}

			trigger(mgr, rec)

			waitUntil(t, 2*time.Second, func() bool {
				cur, ok := st.FindMeeting("bot1", rec.ID)
				return ok && cur.Status == "ended"
			})
			waitUntil(t, 2*time.Second, func() bool {
				mgr.mu.Lock()
				defer mgr.mu.Unlock()
				return mgr.activeByBot["bot1"] == nil
			})

			if leaveCalls.Load() == 0 {
				t.Fatalf("expected BotLeaveMeeting called on %s", name)
			}
			if summaryCalls.Load() != 1 {
				t.Fatalf("expected 1 summary generation on %s, got %d", name, summaryCalls.Load())
			}
			got, _ := st.FindMeeting("bot1", rec.ID)
			if got.Summary != "Summary for "+name {
				t.Fatalf("unexpected summary for %s: %q", name, got.Summary)
			}
		})
	}

	runCase(t, "Leave", func(mgr *Manager, rec store.MeetingRecord) {
		if err := mgr.Leave(context.Background(), rec.BotID, rec.MeetingID); err != nil {
			t.Fatalf("Leave failed: %v", err)
		}
	})
	runCase(t, "OnMeetingEnded", func(mgr *Manager, rec store.MeetingRecord) {
		mgr.OnMeetingEnded(rec.MeetingID)
	})
	runCase(t, "maxDeadline", func(mgr *Manager, rec store.MeetingRecord) {
		// Driven purely by remaining maxMeetingDuration timer (~40ms).
	})
}
