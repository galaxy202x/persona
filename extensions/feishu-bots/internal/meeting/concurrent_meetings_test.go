package meeting

import (
	"context"
	"encoding/json"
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

func waitMeetingSessionGone(t *testing.T, mgr *Manager, meetingID string) {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for {
		mgr.mu.Lock()
		gone := mgr.activeByMeeting[meetingID] == nil
		mgr.mu.Unlock()
		if gone {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for meeting session %q to exit", meetingID)
		case <-tick.C:
		}
	}
}

func TestSingleBotConcurrentMeetingsArbitrationIdentityLeaveAndIsolation(t *testing.T) {
	var (
		mu             sync.Mutex
		joinCounts     = map[string]int{}
		leftIDs        []string
		sentCards      = map[string]string{} // target (open_id or chat_id) -> card JSON
		join1Entered   = make(chan struct{})
		releaseJoin1   = make(chan struct{})
		join1Once      sync.Once
		summarySeq     atomic.Int32
		summaryPrompts = map[string]string{}
	)

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_conc", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			var body struct {
				JoinIdentify struct {
					MeetingNo string `json:"meeting_no"`
				} `json:"join_identify"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			no := body.JoinIdentify.MeetingNo
			mu.Lock()
			joinCounts[no]++
			mu.Unlock()
			if no == "989767042" {
				join1Once.Do(func() { close(join1Entered) })
				<-releaseJoin1
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_mt_alpha"}})
				return
			}
			if no == "125622493" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_mt_beta"}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_mt_" + no}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"events": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			leftIDs = append(leftIDs, body["meeting_id"])
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case "/open-apis/im/v1/messages":
			var body struct {
				ReceiveID string `json:"receive_id"`
				Content   string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sentCards[body.ReceiveID] = body.Content
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_sum"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			var body struct {
				Prompt string `json:"prompt"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			id := "sum-" + string(rune('a'+summarySeq.Add(1)-1))
			mu.Lock()
			summaryPrompts[id] = body.Prompt
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": id})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			sid := parts[len(parts)-2]
			mu.Lock()
			prompt := summaryPrompts[sid]
			mu.Unlock()
			text := "Summary unknown"
			if strings.Contains(prompt, "Alpha Secret Topic") && !strings.Contains(prompt, "Beta Secret Topic") {
				text = "Alpha Summary Only"
			} else if strings.Contains(prompt, "Beta Secret Topic") && !strings.Contains(prompt, "Alpha Secret Topic") {
				text = "Beta Summary Only"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{{"role": "assistant", "kind": "text", "text": text}},
			})
		}
	}))
	defer fakeHub.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
	mgr.pollInterval = time.Hour
	mgr.summaryPollEvery = 5 * time.Millisecond

	bot := store.BotConfig{
		ID:          "solo-bot",
		Name:        "Solo Bot",
		Enabled:     true,
		AppID:       "cli_solo",
		AppSecret:   "sec_solo",
		OwnerOpenID: "ou_owner_solo",
		Meeting:     store.MeetingConfig{AutoJoin: true, AcceptInvites: true},
	}
	botOther := store.BotConfig{
		ID:        "other-bot",
		Name:      "Other Bot",
		Enabled:   true,
		AppID:     "cli_other",
		AppSecret: "sec_other",
		Meeting:   store.MeetingConfig{AutoJoin: true},
	}
	client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)

	// 1. Start joining Meeting A (blocked in RPC), concurrently join Meeting B on the SAME bot!
	// Also fire a duplicate join for Meeting A carrying summary_chat_id to test in-flight same-meeting arbitration.
	type joinRes struct {
		rec store.MeetingRecord
		err error
	}
	joinACh := make(chan joinRes, 1)
	go func() {
		r, e := mgr.JoinByNumberWithOptions(context.Background(), bot, client, "989767042", "", "Alpha Secret Topic", JoinOptions{})
		joinACh <- joinRes{r, e}
	}()

	<-join1Entered

	// While Meeting A join is in flight on solo-bot, Meeting B MUST succeed concurrently on solo-bot.
	recB, err := mgr.JoinByNumberWithOptions(context.Background(), bot, client, "125622493", "", "Beta Secret Topic", JoinOptions{
		SummaryChatID: "oc_chat_beta",
	})
	if err != nil {
		close(releaseJoin1)
		t.Fatalf("expected concurrent JoinByNumber for Meeting B while Meeting A is joining to succeed, got %v", err)
	}

	// Duplicate join on Meeting A while in flight MUST be rejected by same-meeting arbitration and backfill SummaryChatID.
	if _, dupErr := mgr.JoinByNumberWithOptions(context.Background(), bot, client, "989767042", "", "Alpha Dup", JoinOptions{
		SummaryChatID: "oc_chat_alpha",
	}); dupErr == nil {
		close(releaseJoin1)
		t.Fatal("expected duplicate join for in-flight Meeting A to be rejected")
	}

	close(releaseJoin1)
	resA := <-joinACh
	if resA.err != nil {
		t.Fatalf("Meeting A join failed: %v", resA.err)
	}
	recA := resA.rec
	if recA.SummaryChatID != "oc_chat_alpha" {
		t.Fatalf("expected Meeting A to inherit backfilled summary_chat_id oc_chat_alpha, got %q", recA.SummaryChatID)
	}

	// 2. Same-meeting single-bot arbitration still blocks both solo-bot and other-bot from re-joining Meeting A.
	if _, err := mgr.JoinByNumber(context.Background(), bot, client, "989767042", "", "Alpha Again"); err == nil {
		t.Fatal("expected solo-bot re-joining active Meeting A to fail")
	}
	if _, err := mgr.JoinByNumber(context.Background(), botOther, client, "989767042", "", "Alpha Other Bot"); err == nil {
		t.Fatal("expected other-bot joining active Meeting A to fail single-bot arbitration")
	}
	extRes := mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo: "125622493",
		Topic:     "Beta Again",
		EventKey:  "ev-beta-dup",
		BotID:     "solo-bot",
	}, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client })
	if extRes.Joined || extRes.Status != "already_joined" || extRes.MeetingID != recB.MeetingID {
		t.Fatalf("expected external auto-join on active Meeting B to return already_joined, got %+v", extRes)
	}

	// Verify ActiveMeetings reports both concurrent meetings for solo-bot.
	activeList := mgr.ActiveMeetings("solo-bot")
	if len(activeList) != 2 {
		t.Fatalf("expected 2 active meetings for solo-bot, got %d: %+v", len(activeList), activeList)
	}

	// 3. SetBotIdentity must broadcast to ALL active sessions of solo-bot and filter botOpenID from participant directories.
	mgr.OnMeetingActivity("solo-bot", "", "", feishu.MeetingActivityEvent{
		MeetingID:     recA.MeetingID,
		EventID:       "ev_a_pre",
		SpeakerName:   "Solo Bot",
		SpeakerOpenID: "ou_bot_solo",
		Text:          "Alpha bot pre-identity line",
		Source:        "push",
	})
	mgr.OnMeetingActivity("solo-bot", "", "", feishu.MeetingActivityEvent{
		MeetingID:     recB.MeetingID,
		EventID:       "ev_b_pre",
		SpeakerName:   "Solo Bot",
		SpeakerOpenID: "ou_bot_solo",
		Text:          "Beta bot pre-identity line",
		Source:        "push",
	})
	mgr.SetBotIdentity("solo-bot", "ou_bot_solo", "Solo App")

	mgr.mu.Lock()
	for _, mid := range []string{recA.MeetingID, recB.MeetingID} {
		s := mgr.activeByMeeting[mid]
		s.mu.Lock()
		if s.botOpenID != "ou_bot_solo" || s.botAppName != "Solo App" {
			s.mu.Unlock()
			mgr.mu.Unlock()
			t.Fatalf("session %s did not receive SetBotIdentity update: openID=%q appName=%q", mid, s.botOpenID, s.botAppName)
		}
		if _, leaked := s.participants.byName["Solo Bot"]; leaked {
			s.mu.Unlock()
			mgr.mu.Unlock()
			t.Fatalf("session %s still has bot OpenID in participant directory after SetBotIdentity", mid)
		}
		s.mu.Unlock()
	}
	mgr.mu.Unlock()

	// 4. Ingest isolated transcript lines concurrently into Meeting A and Meeting B; self-echo suppressed in both.
	var ingestWG sync.WaitGroup
	for i := 0; i < 15; i++ {
		i := i
		ingestWG.Add(2)
		go func() {
			defer ingestWG.Done()
			mgr.OnMeetingActivity("solo-bot", "", "", feishu.MeetingActivityEvent{
				MeetingID:     recA.MeetingID,
				EventID:       "ev_a_" + string(rune('a'+i)),
				SpeakerName:   "Alice",
				SpeakerOpenID: "ou_alice",
				Text:          "Alpha discussion line " + string(rune('A'+i)),
				Source:        "push",
			})
		}()
		go func() {
			defer ingestWG.Done()
			mgr.OnMeetingActivity("solo-bot", "", "", feishu.MeetingActivityEvent{
				MeetingID:     recB.MeetingID,
				EventID:       "ev_b_" + string(rune('a'+i)),
				SpeakerName:   "Bob",
				SpeakerOpenID: "ou_bob",
				Text:          "Beta discussion line " + string(rune('A'+i)),
				Source:        "push",
			})
		}()
	}
	ingestWG.Wait()

	// 5. Leave without meeting_id while bot has >= 2 active meetings MUST fail safely without leaving either meeting.
	if err := mgr.Leave(context.Background(), "solo-bot", ""); err == nil || !strings.Contains(err.Error(), "leave_meeting_id") {
		t.Fatalf("expected Leave with empty meetingID and 2 active meetings to return leave_meeting_id error, got %v", err)
	}
	if len(mgr.ActiveMeetings("solo-bot")) != 2 {
		t.Fatalf("ambiguous Leave must not stop any active meeting, remaining=%d", len(mgr.ActiveMeetings("solo-bot")))
	}

	// 6. Leave Meeting A precisely by meeting_no while Meeting B stays live and unaffected.
	if err := mgr.Leave(context.Background(), "solo-bot", "989767042"); err != nil {
		t.Fatalf("precise Leave Meeting A by meeting_no failed: %v", err)
	}
	waitMeetingSessionGone(t, mgr, recA.MeetingID)

	if remaining := mgr.ActiveMeetings("solo-bot"); len(remaining) != 1 || remaining[0].MeetingID != recB.MeetingID {
		t.Fatalf("expected only Meeting B to remain active after leaving A, got %+v", remaining)
	}

	// 7. Now that only 1 meeting remains on solo-bot, Leave with empty meetingID preserves backward compatibility.
	if err := mgr.Leave(context.Background(), "solo-bot", ""); err != nil {
		t.Fatalf("backward-compatible single-meeting Leave with empty meetingID failed: %v", err)
	}
	waitMeetingSessionGone(t, mgr, recB.MeetingID)
	waitBotSessionIdle(t, mgr, "solo-bot")

	// 8. Verify complete transcript JSONL & summary isolation on disk and in delivered Feishu cards.
	trA, err := st.LoadAllMeetingTranscript(recA.ID)
	if err != nil {
		t.Fatal(err)
	}
	trB, err := st.LoadAllMeetingTranscript(recB.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range trA {
		if strings.Contains(e.Text, "Beta") {
			t.Fatalf("Meeting A transcript contaminated with Meeting B line: %+v", e)
		}
	}
	for _, e := range trB {
		if strings.Contains(e.Text, "Alpha") {
			t.Fatalf("Meeting B transcript contaminated with Meeting A line: %+v", e)
		}
	}
	if len(trA) < 15 || len(trB) < 15 {
		t.Fatalf("expected >=15 persisted transcript lines per meeting, got A=%d B=%d", len(trA), len(trB))
	}

	finalA, _ := st.FindMeeting("solo-bot", recA.ID)
	finalB, _ := st.FindMeeting("solo-bot", recB.ID)
	if finalA.Status != "ended" || finalA.Summary != "Alpha Summary Only" {
		t.Fatalf("unexpected finalized Meeting A: %+v", finalA)
	}
	if finalB.Status != "ended" || finalB.Summary != "Beta Summary Only" {
		t.Fatalf("unexpected finalized Meeting B: %+v", finalB)
	}

	mu.Lock()
	cardA := sentCards["oc_chat_alpha"]
	cardB := sentCards["oc_chat_beta"]
	joinCountA := joinCounts["989767042"]
	joinCountB := joinCounts["125622493"]
	mu.Unlock()
	if !strings.Contains(cardA, "Alpha Summary Only") || strings.Contains(cardA, "Beta Summary Only") {
		t.Fatalf("Meeting A summary card leaked or missing: %q", cardA)
	}
	if !strings.Contains(cardB, "Beta Summary Only") || strings.Contains(cardB, "Alpha Summary Only") {
		t.Fatalf("Meeting B summary card leaked or missing: %q", cardB)
	}
	if joinCountA != 1 || joinCountB != 1 {
		t.Fatalf("expected exactly 1 join RPC per meeting, got A=%d B=%d", joinCountA, joinCountB)
	}
}

func TestScanAutoJoinJoinsMultipleOverlappingCalendarMeetingsOnSingleBot(t *testing.T) {
	now := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC)

	var (
		mu         sync.Mutex
		joinedNos  []string
		meetingSeq atomic.Int32
	)
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_cal", "expire": 7200})
		case "/open-apis/calendar/v4/calendars/primary":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"calendars": []map[string]any{
						{"calendar": map[string]string{"calendar_id": "cal_primary"}},
					},
				},
			})
		case "/open-apis/calendar/v4/calendars/cal_primary/events/instance_view":
			start := now.Add(-1 * time.Minute).Unix()
			end := now.Add(59 * time.Minute).Unix()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"items": []map[string]any{
						{
							"event_id":   "ev_cal_1",
							"summary":    "Architecture Review A",
							"status":     "confirmed",
							"start_time": map[string]string{"timestamp": jsonNumberString(start)},
							"end_time":   map[string]string{"timestamp": jsonNumberString(end)},
							"vchat":      map[string]string{"vc_type": "vc", "meeting_url": "https://vc.feishu.cn/j/111222333"},
						},
						{
							"event_id":   "ev_cal_2",
							"summary":    "Design Review B",
							"status":     "confirmed",
							"start_time": map[string]string{"timestamp": jsonNumberString(start)},
							"end_time":   map[string]string{"timestamp": jsonNumberString(end)},
							"vchat":      map[string]string{"vc_type": "vc", "meeting_url": "https://vc.feishu.cn/j/444555666"},
						},
						{
							"event_id":   "ev_cal_skip",
							"summary":    "Private 1:1",
							"status":     "confirmed",
							"start_time": map[string]string{"timestamp": jsonNumberString(start)},
							"end_time":   map[string]string{"timestamp": jsonNumberString(end)},
							"vchat":      map[string]string{"vc_type": "vc", "meeting_url": "https://vc.feishu.cn/j/777888999"},
						},
					},
				},
			})
		case "/open-apis/vc/v1/bots/join":
			var body struct {
				JoinIdentify struct {
					MeetingNo string `json:"meeting_no"`
				} `json:"join_identify"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			joinedNos = append(joinedNos, body.JoinIdentify.MeetingNo)
			mu.Unlock()
			seq := meetingSeq.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_cal_" + string(rune('0'+seq))}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"events": []any{}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	mgr.now = func() time.Time { return now }
	mgr.pollInterval = time.Hour

	bot := store.BotConfig{
		ID:        "cal-multi-bot",
		Name:      "Calendar Multi Bot",
		Enabled:   true,
		AppID:     "cli_cal",
		AppSecret: "sec_cal",
		Meeting: store.MeetingConfig{
			AutoJoin:          true,
			TitleKeywords:     []string{"Review"},
			ExcludeKeywords:   []string{"1:1"},
			CalendarUserToken: "u_tok_valid",
		},
	}
	client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)

	sum := mgr.ScanAutoJoinWithSummary(context.Background(), []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client })
	if sum.Joined != 2 {
		t.Fatalf("expected ScanAutoJoinWithSummary to join 2 overlapping meetings, got %+v", sum)
	}
	scanSt, ok := mgr.LastScanStatus(bot.ID)
	if !ok || scanSt.Status != "joined" || scanSt.Joined != 2 || !strings.Contains(scanSt.Detail, "2") {
		t.Fatalf("unexpected LastScanStatus: ok=%v status=%+v", ok, scanSt)
	}
	if active := mgr.ActiveMeetings(bot.ID); len(active) != 2 {
		t.Fatalf("expected 2 active meetings on bot after calendar scan, got %d", len(active))
	}

	mu.Lock()
	gotNos := append([]string(nil), joinedNos...)
	mu.Unlock()
	if len(gotNos) != 2 || gotNos[0] != "111222333" || gotNos[1] != "444555666" {
		t.Fatalf("unexpected joined meeting numbers: %v", gotNos)
	}

	// Clean up both active sessions explicitly.
	for _, am := range mgr.ActiveMeetings(bot.ID) {
		if err := mgr.Leave(context.Background(), bot.ID, am.MeetingID); err != nil {
			t.Fatalf("Leave %s failed: %v", am.MeetingID, err)
		}
	}
	waitBotSessionIdle(t, mgr, bot.ID)
}

func jsonNumberString(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestRecoverActiveMeetingsResumesMultipleConcurrentMeetingsOnSameBotAndLeavesIndependently(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	rec1 := store.MeetingRecord{
		ID:            "mt_rec_a",
		BotID:         "bot_multi",
		MeetingID:     "vc_rec_a",
		MeetingNo:     "100200300",
		Topic:         "Recovered Meeting A",
		Status:        "active",
		JoinedAt:      now.Add(-20 * time.Minute),
		LinesCount:    1,
		SummaryChatID: "oc_rec_a",
	}
	rec2 := store.MeetingRecord{
		ID:            "mt_rec_b",
		BotID:         "bot_multi",
		MeetingID:     "vc_rec_b",
		MeetingNo:     "400500600",
		Topic:         "Recovered Meeting B",
		Status:        "active",
		JoinedAt:      now.Add(-10 * time.Minute),
		LinesCount:    1,
		SummaryChatID: "oc_rec_b",
	}
	// Duplicate record for Meeting A (older) -> must converge to ended without touching Meeting A or Meeting B.
	rec1Dup := store.MeetingRecord{
		ID:        "mt_rec_a_dup",
		BotID:     "bot_multi",
		MeetingID: "vc_rec_a",
		MeetingNo: "100200300",
		Topic:     "Recovered Meeting A Dup",
		Status:    "active",
		JoinedAt:  now.Add(-30 * time.Minute),
	}
	for _, r := range []store.MeetingRecord{rec1Dup, rec1, rec2} {
		if err := st.SaveMeeting(r); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.AppendMeetingTranscript(rec1.ID, store.TranscriptEntry{Speaker: "Alice", Text: "Line A1", At: now.Add(-15 * time.Minute)})
	_ = st.AppendMeetingTranscript(rec2.ID, store.TranscriptEntry{Speaker: "Bob", Text: "Line B1", At: now.Add(-5 * time.Minute)})

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_rec", "expire": 7200})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"events": []any{}}})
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

	bot := store.BotConfig{ID: "bot_multi", Name: "Multi", Enabled: true, AppID: "cli_m", AppSecret: "sec_m"}
	client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)

	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	defer shutdownCancel()

	resumed := mgr.RecoverActiveMeetings(shutdownCtx, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client })
	if resumed != 2 {
		t.Fatalf("expected 2 concurrent meetings resumed for bot_multi, got %d", resumed)
	}
	if dup, _ := st.FindMeeting("bot_multi", "mt_rec_a_dup"); dup.Status != "ended" || dup.EndReason != "recover_stale:duplicate" {
		t.Fatalf("expected duplicate record for Meeting A converged to ended, got %+v", dup)
	}

	// Leave only Meeting A by record ID (mt_rec_a) and verify Meeting B remains active.
	if err := mgr.Leave(context.Background(), "bot_multi", "mt_rec_a"); err != nil {
		t.Fatalf("Leave by record ID mt_rec_a failed: %v", err)
	}
	waitMeetingSessionGone(t, mgr, "vc_rec_a")

	active := mgr.ActiveMeetings("bot_multi")
	if len(active) != 1 || active[0].ID != "mt_rec_b" {
		t.Fatalf("expected only mt_rec_b still active, got %+v", active)
	}

	// Graceful shutdown detaches remaining Meeting B without changing its status away from active.
	shutdownCancel()
	waitBotSessionIdle(t, mgr, "bot_multi")
	afterShutdown, _ := st.FindMeeting("bot_multi", "mt_rec_b")
	if afterShutdown.Status != "active" {
		t.Fatalf("expected detached Meeting B to stay status=active on shutdown, got %+v", afterShutdown)
	}
}
