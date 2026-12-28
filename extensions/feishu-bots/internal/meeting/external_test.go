package meeting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func TestAutoJoinExternalRulesDedupArbitrationAndConflicts(t *testing.T) {
	var (
		mu          sync.Mutex
		joinCalls   []string
		joinErrCode int
		joinDelay   time.Duration
		meetingSeq  atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			var body struct {
				AppID string `json:"app_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":                0,
				"tenant_access_token": "tok_" + body.AppID,
				"expire":              7200,
			})
		case "/open-apis/vc/v1/bots/join":
			auth := r.Header.Get("Authorization")
			mu.Lock()
			delay := joinDelay
			errCode := joinErrCode
			joinCalls = append(joinCalls, auth)
			mu.Unlock()
			if delay > 0 {
				time.Sleep(delay)
			}
			if errCode != 0 {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": errCode, "msg": "conflict or failure"})
				return
			}
			seq := meetingSeq.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]string{"meeting_id": "mt_ext_" + string(rune('0'+seq))},
			})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	st, err := store.Open(dataDir)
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

	botDisabled := store.BotConfig{
		ID: "a-disabled", Name: "Disabled", Enabled: false, AppID: "cli_a", AppSecret: "sec_a",
		Meeting: store.MeetingConfig{AutoJoin: true},
	}
	botNoAuto := store.BotConfig{
		ID: "b-noauto", Name: "NoAuto", Enabled: true, AppID: "cli_b", AppSecret: "sec_b",
		Meeting: store.MeetingConfig{AutoJoin: false},
	}
	botReview := store.BotConfig{
		ID: "c-review", Name: "ReviewBot", Enabled: true, AppID: "cli_c", AppSecret: "sec_c",
		Meeting: store.MeetingConfig{
			AutoJoin:        true,
			TitleKeywords:   []string{"评审", "Review"},
			ExcludeKeywords: []string{"1:1", "私密"},
		},
	}
	botFallback := store.BotConfig{
		ID: "d-fallback", Name: "FallbackBot", Enabled: true, AppID: "cli_d", AppSecret: "sec_d",
		Meeting: store.MeetingConfig{
			AutoJoin:        true,
			TitleKeywords:   []string{"周会", "Review"},
			ExcludeKeywords: []string{"面试"},
		},
	}
	bots := []store.BotConfig{botFallback, botReview, botNoAuto, botDisabled}

	clientOf := func(b store.BotConfig) *feishu.Client {
		return feishu.NewClient(b.AppID, b.AppSecret, "feishu").WithBaseURL(srv.URL)
	}

	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	mgr := NewManager(st, nil, nil)
	mgr.now = func() time.Time { return now }

	// 1. Targeted bot with auto_join=false -> skipped (no Feishu join call).
	res := mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo: "258206453",
		Topic:     "Architecture Review",
		BotID:     "b-noauto",
		EventKey:  "ev-skip-1",
	}, bots, clientOf)
	if res.Joined || res.Status != "skipped" || res.BotID != "b-noauto" {
		t.Fatalf("expected skipped for auto_join=false bot, got %+v", res)
	}

	// 2. Targeted bot with excluded title -> skipped, event_key NOT recorded.
	res = mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo: "258206453",
		Topic:     "Architecture Review 1:1",
		BotID:     "c-review",
		EventKey:  "ev-skip-1",
	}, bots, clientOf)
	if res.Joined || res.Status != "skipped" {
		t.Fatalf("expected skipped for excluded keyword, got %+v", res)
	}

	// 3. Auto-select with unmatched title -> no_matching_bot.
	res = mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo: "258206453",
		Topic:     "Lunch Chat",
		EventKey:  "ev-nomatch",
	}, bots, clientOf)
	if res.Joined || res.Status != "no_matching_bot" {
		t.Fatalf("expected no_matching_bot, got %+v", res)
	}
	mu.Lock()
	if len(joinCalls) != 0 {
		mu.Unlock()
		t.Fatalf("expected 0 join calls before first eligible match, got %d", len(joinCalls))
	}
	mu.Unlock()

	// 4. Feishu join failure (transient/generic) must NOT mark event_key as processed.
	mu.Lock()
	joinErrCode = 121005
	mu.Unlock()
	resFail := mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo: "258206453",
		Topic:     "Architecture Review",
		BotID:     "c-review",
		EventKey:  "ev-retryable",
	}, bots, clientOf)
	if resFail.Joined || resFail.Status != "failed" {
		t.Fatalf("expected failed on Feishu 121005, got %+v", resFail)
	}

	// Retrying the same event_key after failure succeeds once Feishu recovers.
	mu.Lock()
	joinErrCode = 0
	mu.Unlock()
	resOK := mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo: "258-206-453",
		Topic:     "Architecture Review",
		EventKey:  "ev-retryable",
	}, bots, clientOf)
	if !resOK.Joined || resOK.Status != "joined" || resOK.BotID != "c-review" || resOK.Meeting == nil || resOK.MeetingID == "" {
		t.Fatalf("expected deterministic first matching bot c-review to join, got %+v", resOK)
	}

	// 5. Same event_key is deduplicated without calling Feishu again.
	mu.Lock()
	callsAfterFirstJoin := len(joinCalls)
	mu.Unlock()
	resDup := mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo: "258206453",
		Topic:     "Architecture Review",
		EventKey:  "ev-retryable",
	}, bots, clientOf)
	if resDup.Joined || resDup.Status != "duplicate_event" {
		t.Fatalf("expected duplicate_event for repeated event_key, got %+v", resDup)
	}

	// 6. Restart resilience: a fresh Manager opening the same store still remembers ev-retryable within 24h.
	stReloaded, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	mgrReloaded := NewManager(stReloaded, nil, nil)
	mgrReloaded.now = func() time.Time { return now.Add(2 * time.Hour) }
	resAfterRestart := mgrReloaded.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo: "258206453",
		Topic:     "Architecture Review",
		EventKey:  "ev-retryable",
	}, bots, clientOf)
	if resAfterRestart.Joined || resAfterRestart.Status != "duplicate_event" {
		t.Fatalf("expected persisted event_key dedup after restart, got %+v", resAfterRestart)
	}

	// 7. Single-bot-per-meeting arbitration: a new event_key for the same active meeting returns already_joined
	// without calling Feishu API, and records the new event_key.
	resArb := mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo: "258206453",
		Topic:     "Architecture Review",
		EventKey:  "ev-same-meeting-second-trigger",
	}, bots, clientOf)
	if resArb.Joined || resArb.Status != "already_joined" || resArb.BotID != "c-review" || resArb.MeetingID != resOK.MeetingID {
		t.Fatalf("expected already_joined by c-review, got %+v", resArb)
	}
	mu.Lock()
	if len(joinCalls) != callsAfterFirstJoin {
		mu.Unlock()
		t.Fatalf("expected no extra Feishu join call on duplicate/arbitration, got %d -> %d", callsAfterFirstJoin, len(joinCalls))
	}
	mu.Unlock()

	// 8. Concurrent meetings on one bot: c-review is already attending 258206453, and a second
	// distinct meeting matching c-review joins concurrently on c-review (deterministic first match).
	resSecond := mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo: "987654321",
		Topic:     "Weekly Design Review",
		EventKey:  "ev-second-meeting",
	}, bots, clientOf)
	if !resSecond.Joined || resSecond.Status != "joined" || resSecond.BotID != "c-review" {
		t.Fatalf("expected c-review to concurrently join second meeting, got %+v", resSecond)
	}

	// Leave both active meetings explicitly by meeting_id before testing 121007 conflict.
	_ = mgr.Leave(context.Background(), "c-review", resOK.MeetingID)
	_ = mgr.Leave(context.Background(), "c-review", resSecond.MeetingID)
	time.Sleep(50 * time.Millisecond)

	// 9. Feishu 121007 (meeting already has another bot) must stop immediately without trying remaining bots,
	// and must not mark event_key as processed.
	mu.Lock()
	joinCalls = nil
	joinErrCode = 121007
	mu.Unlock()
	resConflict := mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo: "111222333",
		Topic:     "Weekly Review",
		EventKey:  "ev-conflict-121007",
	}, bots, clientOf)
	if resConflict.Joined || resConflict.Status != "conflict" || resConflict.BotID != "c-review" {
		t.Fatalf("expected conflict status from c-review on 121007, got %+v", resConflict)
	}
	mu.Lock()
	if len(joinCalls) != 1 {
		mu.Unlock()
		t.Fatalf("expected 121007 to stop after 1 join call instead of trying d-fallback, got %d calls", len(joinCalls))
	}
	mu.Unlock()
	if st.HasExternalMeetingEvent("ev-conflict-121007", now, externalEventRetention) {
		t.Fatal("121007 conflict must not mark event_key as processed")
	}

	// 10. Concurrent requests for the same meeting/event_key are race-safe and invoke Feishu join at most once.
	mu.Lock()
	joinCalls = nil
	joinErrCode = 0
	joinDelay = 30 * time.Millisecond
	mu.Unlock()

	var wg sync.WaitGroup
	results := make([]ExternalAutoJoinResult, 6)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
				MeetingNo: "444555666",
				Topic:     "Concurrent Review",
				EventKey:  "ev-concurrent-1",
			}, bots, clientOf)
		}(i)
	}
	wg.Wait()

	joinedCount := 0
	for _, r := range results {
		if r.Joined {
			joinedCount++
		} else if r.Status != "duplicate_event" && r.Status != "already_joined" {
			t.Fatalf("unexpected concurrent non-joined result: %+v", r)
		}
	}
	if joinedCount != 1 {
		t.Fatalf("expected exactly 1 joined result across concurrent callers, got %d (%+v)", joinedCount, results)
	}
	mu.Lock()
	if len(joinCalls) != 1 {
		mu.Unlock()
		t.Fatalf("expected exactly 1 Feishu join call across concurrent callers, got %d", len(joinCalls))
	}
	mu.Unlock()

	_ = mgr.Leave(context.Background(), "c-review", "")
	time.Sleep(50 * time.Millisecond)
}

func TestAutoJoinExternalInFlightJoinFailureDoesNotPoisonPeerEventKey(t *testing.T) {
	joinEntered := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var attempt atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			n := attempt.Add(1)
			if n == 1 {
				joinEntered <- struct{}{}
				<-releaseFirst
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 121005, "msg": "transient failure"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_retry_ok"}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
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
	now := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)
	mgr.now = func() time.Time { return now }

	bots := []store.BotConfig{
		{
			ID: "bot-a", Name: "Bot A", Enabled: true, AppID: "cli_a", AppSecret: "sec_a",
			Meeting: store.MeetingConfig{AutoJoin: true},
		},
	}
	clientOf := func(b store.BotConfig) *feishu.Client {
		return feishu.NewClient(b.AppID, b.AppSecret, "feishu").WithBaseURL(srv.URL)
	}

	// Start request A which enters BotJoinMeeting and blocks before failing.
	doneA := make(chan ExternalAutoJoinResult, 1)
	go func() {
		doneA <- mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
			MeetingNo: "777888999",
			Topic:     "Sync",
			EventKey:  "ev-inflight-A",
		}, bots, clientOf)
	}()

	<-joinEntered

	// Request B arrives with a different event_key while A is only mid-join.
	resB := mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo: "777888999",
		Topic:     "Sync",
		EventKey:  "ev-inflight-B",
	}, bots, clientOf)
	if resB.Joined || resB.Status != "already_joined" {
		t.Fatalf("expected already_joined while A is mid-join, got %+v", resB)
	}
	if st.HasExternalMeetingEvent("ev-inflight-B", now, externalEventRetention) {
		t.Fatal("ev-inflight-B must NOT be persisted while holder is only mid-join")
	}

	// Let A fail; retrying B with the same event_key must succeed rather than returning duplicate_event.
	close(releaseFirst)
	resA := <-doneA
	if resA.Joined || resA.Status != "failed" {
		t.Fatalf("expected A to fail, got %+v", resA)
	}

	resBRetry := mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo: "777888999",
		Topic:     "Sync",
		EventKey:  "ev-inflight-B",
	}, bots, clientOf)
	if !resBRetry.Joined || resBRetry.Status != "joined" || resBRetry.MeetingID != "mt_retry_ok" {
		t.Fatalf("expected retry of ev-inflight-B to succeed after A failed, got %+v", resBRetry)
	}

	_ = mgr.Leave(context.Background(), "bot-a", "mt_retry_ok")
	time.Sleep(50 * time.Millisecond)
}

func TestAutoJoinExternalEventRetentionAndBound(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	if err := st.RecordExternalMeetingEvent("ev-old", base, 24*time.Hour, 3); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordExternalMeetingEvent("ev-1", base.Add(1*time.Hour), 24*time.Hour, 3); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordExternalMeetingEvent("ev-2", base.Add(2*time.Hour), 24*time.Hour, 3); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordExternalMeetingEvent("ev-3", base.Add(3*time.Hour), 24*time.Hour, 3); err != nil {
		t.Fatal(err)
	}
	if st.HasExternalMeetingEvent("ev-old", base.Add(4*time.Hour), 24*time.Hour) {
		t.Fatal("expected ev-old to be evicted by maxEntries=3 cap")
	}
	if !st.HasExternalMeetingEvent("ev-3", base.Add(4*time.Hour), 24*time.Hour) {
		t.Fatal("expected ev-3 to remain recorded")
	}
	if st.HasExternalMeetingEvent("ev-3", base.Add(28*time.Hour), 24*time.Hour) {
		t.Fatal("expected ev-3 to expire after 24h retention window")
	}
}
