package meeting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func TestMatchesTitleAndArbitration(t *testing.T) {
	cfg := store.MeetingConfig{
		AutoJoin:        true,
		TitleKeywords:   []string{"评审", "Review"},
		ExcludeKeywords: []string{"1:1", "私密"},
	}
	if !MatchesTitle(cfg, "架构评审会") || !MatchesTitle(cfg, "Weekly Design Review") {
		t.Fatal("expected matching titles to pass")
	}
	if MatchesTitle(cfg, "架构评审 1:1") || MatchesTitle(cfg, "普通午饭") {
		t.Fatal("expected excluded or unmatched titles to be rejected")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_live_1"}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer srv.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	c1 := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(srv.URL)
	c2 := feishu.NewClient("cli_2", "sec_2", "feishu").WithBaseURL(srv.URL)

	b1 := store.BotConfig{ID: "bot1", Name: "Bot 1"}
	b2 := store.BotConfig{ID: "bot2", Name: "Bot 2"}

	rec, err := mgr.JoinByNumber(context.Background(), b1, c1, "123456789", "", "Design Review")
	if err != nil || rec.MeetingID != "mt_live_1" {
		t.Fatalf("bot1 join failed: %+v, %v", rec, err)
	}
	// Second bot attempting to join the same meeting number must be arbitrated out.
	if _, err := mgr.JoinByNumber(context.Background(), b2, c2, "123456789", "", "Design Review"); err == nil {
		t.Fatal("expected single-bot arbitration error for second bot on same meeting")
	}

	_ = mgr.Leave(context.Background(), "bot1", "mt_live_1")
	time.Sleep(50 * time.Millisecond)
}

func TestWakeTriggerMatchingRules(t *testing.T) {
	botWithKeywords := store.BotConfig{
		ID:   "ops-bot",
		Name: "Ops Assistant",
		Meeting: store.MeetingConfig{
			QAEnabled:    true,
			WakeKeywords: []string{"bot", "小助"},
		},
	}
	botFallbackName := store.BotConfig{
		ID:   "note-bot",
		Name: "MeetingHelper",
		Meeting: store.MeetingConfig{
			QAEnabled: true,
		},
	}

	// Ordinary captions never trigger, and ASCII word boundaries prevent "robot"/"both" false wakes.
	for _, line := range []string{
		"We deployed a robot automation script for both clusters",
		"Let's discuss Q3 roadmap next",
		"Can someone check the dashboard?",
	} {
		if _, ok := matchWakeTrigger(botWithKeywords, "ou_bot", "OpsApp", feishu.MeetingActivityEvent{IsChat: false}, line); ok {
			t.Fatalf("ordinary caption unexpectedly triggered wake: %q", line)
		}
		if _, ok := matchWakeTrigger(botWithKeywords, "ou_bot", "OpsApp", feishu.MeetingActivityEvent{IsChat: true}, line); ok {
			t.Fatalf("unrelated chat unexpectedly triggered wake: %q", line)
		}
	}

	// Explicit wake keywords trigger on captions with punctuation / case normalization.
	for _, line := range []string{
		"Hey, BOT: what was the error rate?",
		"小助，帮我总结一下刚刚的两个方案",
	} {
		if _, ok := matchWakeTrigger(botWithKeywords, "ou_bot", "OpsApp", feishu.MeetingActivityEvent{IsChat: false}, line); !ok {
			t.Fatalf("expected caption wake keyword match for %q", line)
		}
	}

	// Chat @mention by open_id triggers and strips mention placeholder key.
	q, ok := matchWakeTrigger(botFallbackName, "ou_bot", "AppHelper", feishu.MeetingActivityEvent{
		IsChat:   true,
		Mentions: []feishu.MeetingMention{{Key: "@_user_1", Name: "AppHelper", OpenID: "ou_bot"}},
	}, "@_user_1 summarize the release blocker")
	if !ok || q != "summarize the release blocker" {
		t.Fatalf("expected chat @mention trigger with stripped key, got ok=%v q=%q", ok, q)
	}

	// Chat explicit @name and empty WakeKeywords fallback to bot name.
	if _, ok := matchWakeTrigger(botFallbackName, "ou_bot", "AppHelper", feishu.MeetingActivityEvent{IsChat: true}, "@MeetingHelper what is the ETA?"); !ok {
		t.Fatal("expected @MeetingHelper chat message to trigger")
	}
	if _, ok := matchWakeTrigger(botFallbackName, "ou_bot", "AppHelper", feishu.MeetingActivityEvent{IsChat: false}, "MeetingHelper, please clarify the SLA"); !ok {
		t.Fatal("expected fallback bot name in caption to trigger")
	}
}

func TestPerMeetingSessionIsolationIncrementalTranscriptAndReadOnly(t *testing.T) {
	var mu sync.Mutex
	var startPayloads []map[string]any
	var sendPayloads []struct {
		Path string
		Body map[string]any
	}
	var meetingMsgs []map[string]any
	var nextMeetingIdx int

	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			startPayloads = append(startPayloads, body)
			id := fmt.Sprintf("sess-%d", len(startPayloads))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"machine_id": "node-1",
				"session_id": id,
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sendPayloads = append(sendPayloads, struct {
				Path string
				Body map[string]any
			}{Path: r.URL.Path, Body: body})
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			mu.Lock()
			var items []map[string]any
			if len(sendPayloads) > 0 && strings.Contains(r.URL.Path, "sess-1") {
				cmsg, _ := sendPayloads[len(sendPayloads)-1].Body["client_msg_id"].(string)
				items = append(items,
					map[string]any{"role": "user", "kind": "text", "text": "q", "client_msg_id": cmsg},
					map[string]any{"role": "assistant", "kind": "text", "text": "## Update\n**Follow-up** verified without /home/alice/secret.env or sk-1234567890abcdefghij"},
				)
			} else {
				items = append(items, map[string]any{
					"role": "assistant",
					"kind": "text",
					"text": "Initial answer based on meeting context.",
				})
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeHub.Close()

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			mu.Lock()
			nextMeetingIdx++
			mid := fmt.Sprintf("mt_live_%d", nextMeetingIdx)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": mid}})
		case "/open-apis/vc/v1/bots/message":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			meetingMsgs = append(meetingMsgs, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	curTime := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	var timeMu sync.Mutex
	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
	mgr.now = func() time.Time {
		timeMu.Lock()
		defer timeMu.Unlock()
		return curTime
	}
	mgr.pollInterval = time.Hour
	mgr.qaPollInterval = 10 * time.Millisecond
	mgr.SetBotIdentity("qa-bot", "ou_bot_self", "QABot")

	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)
	bot := store.BotConfig{
		ID:           "qa-bot",
		Name:         "QABot",
		Space:        "default-space",
		Launcher:     "heavy-launcher",
		MachineID:    "node-1",
		SystemPrompt: "CUSTOM_MEETING_BOT_PROMPT",
		Meeting: store.MeetingConfig{
			Greeting:      "小助已入会，仅在被唤醒时只读回答。",
			QAEnabled:     true,
			WakeKeywords:  []string{"小助"},
			QACooldownSec: 10,
			Space:         "meeting-space",
			Launcher:      "fast-launcher",
			Model:         "fast-model",
			Effort:        "low",
		},
	}

	// Join Meeting #1.
	rec1, err := mgr.JoinByNumber(context.Background(), bot, client, "111222333", "", "Incident Review A")
	if err != nil {
		t.Fatalf("join meeting 1 failed: %v", err)
	}

	// Self-echo of greeting (even though it contains wake keyword "小助") MUST NOT trigger Q&A.
	mgr.OnMeetingActivity("qa-bot", "ou_bot_self", "QABot", feishu.MeetingActivityEvent{
		EventID:     "ev_echo_greet",
		MeetingID:   rec1.MeetingID,
		SpeakerName: "QABot",
		IsChat:      true,
		Text:        "小助已入会，仅在被唤醒时只读回答。",
	})
	// Ordinary captions MUST NOT trigger Q&A.
	mgr.OnMeetingActivity("qa-bot", "ou_bot_self", "QABot", feishu.MeetingActivityEvent{
		EventID:     "ev_cap_1",
		MeetingID:   rec1.MeetingID,
		SpeakerName: "Alice",
		Text:        "MARKER_EARLY_CAPTION: latency spiked on shard 2",
	})
	mgr.waitActiveQA(rec1.MeetingID)

	mu.Lock()
	if len(startPayloads) != 0 {
		t.Fatalf("greeting echo or ordinary caption must never call hub, got %d starts", len(startPayloads))
	}
	mu.Unlock()

	// Question #1 in Meeting #1 (triggered via wake keyword).
	mgr.OnMeetingActivity("qa-bot", "ou_bot_self", "QABot", feishu.MeetingActivityEvent{
		EventID:     "ev_q1",
		MeetingID:   rec1.MeetingID,
		SpeakerName: "Bob",
		Text:        "小助，刚才提到哪个分片延迟高？",
	})
	mgr.waitActiveQA(rec1.MeetingID)

	mu.Lock()
	if len(startPayloads) != 1 {
		t.Fatalf("expected 1 start for first meeting Q&A, got %d", len(startPayloads))
	}
	p1 := startPayloads[0]
	if p1["main"] != false || p1["space"] != "meeting-space" || p1["launcher"] != "fast-launcher" ||
		p1["model"] != "fast-model" || p1["effort"] != "low" || p1["permission_mode"] != "plan" {
		t.Fatalf("unexpected start payload for meeting Q&A: %+v", p1)
	}
	prompt1, _ := p1["prompt"].(string)
	if !strings.Contains(prompt1, "Strict Read-Only In-Meeting Guardrails") ||
		!strings.Contains(prompt1, "MARKER_EARLY_CAPTION") ||
		!strings.Contains(prompt1, "Incident Review A") ||
		!strings.Contains(prompt1, "CUSTOM_MEETING_BOT_PROMPT") {
		t.Fatalf("initial prompt missing expected sections: %s", prompt1)
	}
	if len(meetingMsgs) != 2 { // greeting + Q1 reply
		t.Fatalf("expected greeting + 1 Q&A reply, got %d messages: %+v", len(meetingMsgs), meetingMsgs)
	}
	q1Reply, _ := meetingMsgs[1]["content"].(string)
	mu.Unlock()

	// Bot's own Q1 reply echoed back MUST NOT trigger Q&A.
	mgr.OnMeetingActivity("qa-bot", "ou_bot_self", "QABot", feishu.MeetingActivityEvent{
		EventID:     "ev_echo_q1",
		MeetingID:   rec1.MeetingID,
		SpeakerName: "Unknown",
		IsChat:      true,
		Text:        q1Reply,
	})

	// Advance clock past cooldown, add incremental caption, then ask Question #2 in Meeting #1.
	timeMu.Lock()
	curTime = curTime.Add(20 * time.Second)
	timeMu.Unlock()

	mgr.OnMeetingActivity("qa-bot", "ou_bot_self", "QABot", feishu.MeetingActivityEvent{
		EventID:     "ev_cap_2",
		MeetingID:   rec1.MeetingID,
		SpeakerName: "Carol",
		Text:        "MARKER_DELTA_CAPTION: failover to replica B completed",
	})
	mgr.OnMeetingActivity("qa-bot", "ou_bot_self", "QABot", feishu.MeetingActivityEvent{
		EventID:     "ev_q2",
		MeetingID:   rec1.MeetingID,
		SpeakerName: "Bob",
		IsChat:      true,
		Text:        "@QABot 现在的切换结果是什么？",
	})
	mgr.waitActiveQA(rec1.MeetingID)

	mu.Lock()
	if len(startPayloads) != 1 {
		t.Fatalf("follow-up question in same meeting must reuse existing session, starts=%d", len(startPayloads))
	}
	if len(sendPayloads) != 1 || sendPayloads[0].Path != "/api/v1/sessions/node-1/sess-1/messages" {
		t.Fatalf("expected 1 follow-up SendMessage to sess-1, got %+v", sendPayloads)
	}
	followText, _ := sendPayloads[0].Body["text"].(string)
	if !strings.Contains(followText, "MARKER_DELTA_CAPTION") {
		t.Fatalf("follow-up prompt must include incremental transcript: %s", followText)
	}
	if strings.Contains(followText, "MARKER_EARLY_CAPTION") {
		t.Fatalf("follow-up prompt must NOT re-send already-delivered early transcript: %s", followText)
	}
	if len(meetingMsgs) != 3 {
		t.Fatalf("expected 3rd meeting message for Q2 reply, got %d", len(meetingMsgs))
	}
	q2Reply, _ := meetingMsgs[2]["content"].(string)
	mu.Unlock()

	// Outbound redaction and Markdown cleanup verified on Q2 reply.
	if strings.Contains(q2Reply, "/home/alice") || strings.Contains(q2Reply, "sk-1234567890") || strings.Contains(q2Reply, "**") || strings.Contains(q2Reply, "##") {
		t.Fatalf("meeting reply was not properly sanitized/cleaned: %q", q2Reply)
	}

	// Leave Meeting #1 (note: finalize triggers 1 summary start on leave).
	_ = mgr.Leave(context.Background(), "qa-bot", rec1.MeetingID)
	waitUntil(t, 2*time.Second, func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.activeByBot["qa-bot"] == nil
	})

	mu.Lock()
	startsBeforeMeeting2 := len(startPayloads)
	mu.Unlock()

	// Join Meeting #2: must open a brand-new isolated session with zero Meeting #1 transcript leakage.
	rec2, err := mgr.JoinByNumber(context.Background(), bot, client, "444555666", "", "Planning Sync B")
	if err != nil {
		t.Fatalf("join meeting 2 failed: %v", err)
	}
	mgr.OnMeetingActivity("qa-bot", "ou_bot_self", "QABot", feishu.MeetingActivityEvent{
		EventID:     "ev_m2_q1",
		MeetingID:   rec2.MeetingID,
		SpeakerName: "Dave",
		Text:        "小助，这场会主题是什么？",
	})
	mgr.waitActiveQA(rec2.MeetingID)

	mu.Lock()
	if len(startPayloads) != startsBeforeMeeting2+1 {
		t.Fatalf("meeting 2 must create its own isolated session, got starts=%d want %d", len(startPayloads), startsBeforeMeeting2+1)
	}
	m2Prompt, _ := startPayloads[len(startPayloads)-1]["prompt"].(string)
	mu.Unlock()
	if strings.Contains(m2Prompt, "MARKER_EARLY_CAPTION") || strings.Contains(m2Prompt, "MARKER_DELTA_CAPTION") || strings.Contains(m2Prompt, "Incident Review A") {
		t.Fatalf("meeting 2 leaked context from meeting 1: %s", m2Prompt)
	}
	if !strings.Contains(m2Prompt, "Planning Sync B") {
		t.Fatalf("meeting 2 prompt missing its own topic: %s", m2Prompt)
	}

	_ = mgr.Leave(context.Background(), "qa-bot", rec2.MeetingID)
	waitUntil(t, 2*time.Second, func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.activeByBot["qa-bot"] == nil
	})
}

func TestPushPollDeduplicationAndDisabledQA(t *testing.T) {
	var mu sync.Mutex
	var starts int
	var polledOnce bool

	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			mu.Lock()
			starts++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "n1", "session_id": "s1"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{{"role": "assistant", "kind": "text", "text": "One answer."}},
			})
		}
	}))
	defer fakeHub.Close()

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_dedup"}})
		case "/open-apis/vc/v1/bots/message":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case "/open-apis/vc/v1/bots/events":
			mu.Lock()
			sendItems := !polledOnce
			polledOnce = true
			mu.Unlock()
			items := []any{}
			if sendItems {
				items = []any{
					map[string]any{
						"event_id":   "ev_shared_1",
						"event_type": "vc.bot.meeting_activity_v1",
						"payload": map[string]any{
							"activity_event_type": "caption",
							"speaker_name":        "Alice",
							"text":                "小助，请确认一下状态",
						},
					},
					map[string]any{
						"event_id":   "",
						"event_type": "vc.bot.meeting_activity_v1",
						"payload": map[string]any{
							"activity_event_type": "caption",
							"speaker_name":        "Bob",
							"text":                "普通字幕行",
						},
					},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": items}})
		case "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, hub.New(fakeHub.URL, "tok"), nil)
	mgr.pollInterval = 25 * time.Millisecond
	mgr.qaPollInterval = 10 * time.Millisecond

	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)
	bot := store.BotConfig{
		ID:   "dedup-bot",
		Name: "DedupBot",
		Meeting: store.MeetingConfig{
			QAEnabled:     true,
			WakeKeywords:  []string{"小助"},
			QACooldownSec: 1,
		},
	}

	rec, err := mgr.JoinByNumber(context.Background(), bot, client, "999888777", "", "Dedup Test")
	if err != nil {
		t.Fatal(err)
	}

	// Push both events first, then let poll deliver the same events again.
	mgr.OnMeetingActivity("dedup-bot", "ou_bot", "DedupBot", feishu.MeetingActivityEvent{
		EventID:     "ev_shared_1",
		MeetingID:   rec.MeetingID,
		SpeakerName: "Alice",
		Text:        "小助，请确认一下状态",
		Source:      "push",
	})
	mgr.OnMeetingActivity("dedup-bot", "ou_bot", "DedupBot", feishu.MeetingActivityEvent{
		EventID:     "ev_push_only_id",
		MeetingID:   rec.MeetingID,
		SpeakerName: "Bob",
		Text:        "普通字幕行",
		Source:      "push",
	})

	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return polledOnce
	})
	time.Sleep(40 * time.Millisecond)
	mgr.waitActiveQA(rec.MeetingID)

	mgr.mu.Lock()
	sess := mgr.activeByMeeting[rec.MeetingID]
	mgr.mu.Unlock()
	sess.mu.Lock()
	transcriptLen := len(sess.transcript)
	sess.mu.Unlock()

	mu.Lock()
	gotStarts := starts
	mu.Unlock()

	if transcriptLen != 2 {
		t.Fatalf("push + poll must deduplicate into exactly 2 transcript lines, got %d", transcriptLen)
	}
	if gotStarts != 1 {
		t.Fatalf("push + poll must trigger Q&A only once, got %d starts", gotStarts)
	}

	_ = mgr.Leave(context.Background(), "dedup-bot", rec.MeetingID)
	waitUntil(t, 2*time.Second, func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.activeByBot["dedup-bot"] == nil
	})

	// When QAEnabled is false, even explicit wake keywords and @mentions must never call Hub.
	mu.Lock()
	startsBeforeDisabled := starts
	mu.Unlock()
	disabledBot := store.BotConfig{
		ID:   "disabled-qa-bot",
		Name: "QuietBot",
		Meeting: store.MeetingConfig{
			QAEnabled:    false,
			WakeKeywords: []string{"小助"},
		},
	}
	recDis, err := mgr.JoinByNumber(context.Background(), disabledBot, client, "222333444", "", "Disabled QA Meeting")
	if err != nil {
		t.Fatal(err)
	}
	mgr.OnMeetingActivity("disabled-qa-bot", "ou_bot", "QuietBot", feishu.MeetingActivityEvent{
		EventID:     "ev_dis_1",
		MeetingID:   recDis.MeetingID,
		SpeakerName: "Alice",
		IsChat:      true,
		Text:        "@QuietBot 小助，帮我回答一下",
	})
	mgr.waitActiveQA(recDis.MeetingID)

	mu.Lock()
	startsAfterDisabled := starts
	mu.Unlock()
	if startsAfterDisabled != startsBeforeDisabled {
		t.Fatalf("QAEnabled=false must never trigger Q&A, starts grew from %d to %d", startsBeforeDisabled, startsAfterDisabled)
	}
	_ = mgr.Leave(context.Background(), "disabled-qa-bot", recDis.MeetingID)
	waitUntil(t, 2*time.Second, func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.activeByBot["disabled-qa-bot"] == nil
	})
}

func TestCooldownSingleInFlightAndPermissionModeFallback(t *testing.T) {
	var mu sync.Mutex
	var startCalls int
	var lastClientMsgID string
	var modes []string
	releaseFirstTurn := make(chan struct{})
	firstTurnStarted := make(chan struct{})

	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mode, _ := body["permission_mode"].(string)
			mu.Lock()
			modes = append(modes, mode)
			mu.Unlock()
			// Simulate launcher rejecting permission_mode="plan" once to verify graceful fallback.
			if mode == "plan" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"permission_mode plan is not supported by this launcher"}`))
				return
			}
			mu.Lock()
			startCalls++
			callNum := startCalls
			mu.Unlock()
			if callNum == 1 {
				close(firstTurnStarted)
				<-releaseFirstTurn
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "n1", "session_id": "s1"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			startCalls++
			lastClientMsgID, _ = body["client_msg_id"].(string)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			mu.Lock()
			cmsg := lastClientMsgID
			mu.Unlock()
			var items []map[string]any
			if cmsg != "" {
				items = append(items, map[string]any{"role": "user", "kind": "text", "text": "q", "client_msg_id": cmsg})
			}
			items = append(items, map[string]any{"role": "assistant", "kind": "text", "text": "Short answer."})
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		}
	}))
	defer fakeHub.Close()

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_cd"}})
		case "/open-apis/vc/v1/bots/message", "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		}
	}))
	defer fakeFeishu.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	curTime := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	var timeMu sync.Mutex
	mgr := NewManager(st, hub.New(fakeHub.URL, "tok"), nil)
	mgr.now = func() time.Time {
		timeMu.Lock()
		defer timeMu.Unlock()
		return curTime
	}
	mgr.pollInterval = time.Hour
	mgr.qaPollInterval = 10 * time.Millisecond

	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)
	bot := store.BotConfig{
		ID:   "cd-bot",
		Name: "CooldownBot",
		Meeting: store.MeetingConfig{
			QAEnabled:     true,
			WakeKeywords:  []string{"helper"},
			QACooldownSec: 15,
		},
	}

	rec, err := mgr.JoinByNumber(context.Background(), bot, client, "123123123", "", "Cooldown Test")
	if err != nil {
		t.Fatal(err)
	}

	// Trigger #1 (holds in-flight).
	mgr.OnMeetingActivity("cd-bot", "ou_bot", "CooldownBot", feishu.MeetingActivityEvent{
		EventID:     "ev_1",
		MeetingID:   rec.MeetingID,
		SpeakerName: "Alice",
		Text:        "helper first question",
	})
	<-firstTurnStarted

	// Trigger #2 while #1 is still in-flight -> MUST be dropped.
	mgr.OnMeetingActivity("cd-bot", "ou_bot", "CooldownBot", feishu.MeetingActivityEvent{
		EventID:     "ev_2",
		MeetingID:   rec.MeetingID,
		SpeakerName: "Bob",
		Text:        "helper concurrent question",
	})

	close(releaseFirstTurn)
	mgr.waitActiveQA(rec.MeetingID)

	// Trigger #3 within 15s cooldown -> MUST be dropped.
	timeMu.Lock()
	curTime = curTime.Add(5 * time.Second)
	timeMu.Unlock()
	mgr.OnMeetingActivity("cd-bot", "ou_bot", "CooldownBot", feishu.MeetingActivityEvent{
		EventID:     "ev_3",
		MeetingID:   rec.MeetingID,
		SpeakerName: "Carol",
		Text:        "helper too soon question",
	})
	mgr.waitActiveQA(rec.MeetingID)

	mu.Lock()
	callsDuringCooldown := startCalls
	gotModes := append([]string(nil), modes...)
	mu.Unlock()
	if callsDuringCooldown != 1 {
		t.Fatalf("expected concurrent and cooldown triggers to be suppressed, got %d calls", callsDuringCooldown)
	}
	if len(gotModes) != 2 || gotModes[0] != "plan" || gotModes[1] != "" {
		t.Fatalf("expected permission_mode plan then fallback empty retry, got %v", gotModes)
	}

	// Trigger #4 after cooldown expires -> MUST execute.
	timeMu.Lock()
	curTime = curTime.Add(20 * time.Second)
	timeMu.Unlock()
	mgr.OnMeetingActivity("cd-bot", "ou_bot", "CooldownBot", feishu.MeetingActivityEvent{
		EventID:     "ev_4",
		MeetingID:   rec.MeetingID,
		SpeakerName: "Dave",
		Text:        "helper after cooldown question",
	})
	mgr.waitActiveQA(rec.MeetingID)

	mu.Lock()
	finalCalls := startCalls
	mu.Unlock()
	if finalCalls != 2 {
		t.Fatalf("expected post-cooldown question to execute, got %d calls", finalCalls)
	}

	_ = mgr.Leave(context.Background(), "cd-bot", rec.MeetingID)
	waitUntil(t, 2*time.Second, func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.activeByBot["cd-bot"] == nil
	})
}

func TestFormatMeetingReplyRedactionAndTruncation(t *testing.T) {
	if got := FormatMeetingReply("NO_REPLY"); got != "" {
		t.Fatalf("expected NO_REPLY to be suppressed, got %q", got)
	}
	raw := "### Summary\n**Result**: token `sk-abcdefghij1234567890` at /home/alice/work/config.json\n```go\nfmt.Println(\"hi\")\n```\nSee [Doc](https://example.com)"
	got := FormatMeetingReply(raw)
	if strings.Contains(got, "sk-abcdefghij1234567890") || strings.Contains(got, "/home/alice") {
		t.Fatalf("secret or local path leaked: %q", got)
	}
	if strings.Contains(got, "###") || strings.Contains(got, "**") || strings.Contains(got, "```") {
		t.Fatalf("markdown noise not stripped: %q", got)
	}
	if !strings.Contains(got, "Doc (https://example.com)") {
		t.Fatalf("expected link preserved cleanly, got %q", got)
	}

	longText := strings.Repeat("测", maxMeetingReplyRunes+120)
	truncated := FormatMeetingReply(longText)
	if !strings.HasSuffix(truncated, "…") {
		t.Fatalf("expected ellipsis suffix on truncated reply")
	}
	if len([]rune(truncated)) != maxMeetingReplyRunes+1 {
		t.Fatalf("unexpected truncated rune count: %d", len([]rune(truncated)))
	}
}

func TestMeetingQAAndSummaryEffortFallbackAndModelForwarding(t *testing.T) {
	var mu sync.Mutex
	var startBodies []map[string]any
	var postedReplies []string
	var postedReactions []string

	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			startBodies = append(startBodies, body)
			mu.Unlock()
			if body["effort"] == "none" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"unsupported effort level: none"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "qa-fallback-1"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "qa-fallback-1", "status": "idle"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "1", "seq": 1, "role": "assistant", "kind": "text", "text": "Fallback worked."},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer hubSrv.Close()

	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_fb_1"}})
		case "/open-apis/vc/v1/bots/message":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			if body["msg_type"] == "reaction" {
				postedReactions = append(postedReactions, body["content"])
			} else {
				postedReplies = append(postedReplies, body["content"])
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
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
	mgr := NewManager(st, hub.New(hubSrv.URL, "tok"), nil)
	mgr.pollInterval = time.Hour
	mgr.qaPollInterval = 10 * time.Millisecond

	bot := store.BotConfig{
		ID:        "fb-bot",
		Name:      "persona",
		Enabled:   true,
		MachineID: "m1",
		Launcher:  "fast-launcher",
		Meeting: store.MeetingConfig{
			AcceptInvites: true,
			QAEnabled:     true,
			WakeKeywords:  []string{"persona"},
			Launcher:      "fast-launcher",
			Model:         "fast-model",
			Effort:        "none",
			AckReaction:   "OK",
		},
	}
	client := feishu.NewClient("cli_fb", "sec_fb", "feishu").WithBaseURL(feishuSrv.URL)

	rec, err := mgr.JoinByInvite(context.Background(), bot, client, feishu.MeetingInvitedEvent{
		CallID:    "call_fb",
		MeetingNo: "123456789",
		Topic:     "Fallback Test",
	})
	if err != nil {
		t.Fatalf("JoinByInvite failed: %v", err)
	}

	mgr.OnMeetingActivity("fb-bot", "ou_bot", "persona", feishu.MeetingActivityEvent{
		EventID:     "ev_fb_1",
		MeetingID:   rec.MeetingID,
		SpeakerName: "Alice",
		IsChat:      true,
		Text:        "persona hello",
		Source:      "push",
	})
	mgr.waitActiveQA(rec.MeetingID)

	mu.Lock()
	gotReplies := append([]string(nil), postedReplies...)
	gotReactions := append([]string(nil), postedReactions...)
	mu.Unlock()
	if len(gotReactions) != 1 || gotReactions[0] != "OK" {
		t.Fatalf("expected ack reaction OK posted, got %v", gotReactions)
	}
	if len(gotReplies) != 1 || gotReplies[0] != "Fallback worked." {
		t.Fatalf("expected effort fallback reply posted, got %v", gotReplies)
	}

	_ = mgr.Leave(context.Background(), "fb-bot", rec.MeetingID)
	waitUntil(t, 2*time.Second, func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.activeByBot["fb-bot"] == nil
	})

	mu.Lock()
	bodies := append([]map[string]any(nil), startBodies...)
	mu.Unlock()
	// Expect 2 Q&A calls (rejected effort=none + fallback) + 2 summary calls (rejected effort=none + fallback), all with meeting model.
	if len(bodies) != 4 {
		t.Fatalf("expected 4 conversation start calls (QA + summary with fallback), got %d: %+v", len(bodies), bodies)
	}
	for i, b := range bodies {
		if b["model"] != "fast-model" {
			t.Fatalf("start call %d lost meeting model: %+v", i, b)
		}
	}
}

func (m *Manager) waitActiveQA(meetingID string) {
	m.mu.Lock()
	sess := m.activeByMeeting[meetingID]
	m.mu.Unlock()
	if sess != nil {
		sess.qaWG.Wait()
	}
}

func TestScanAutoJoinRefreshesExpiringTokenHandlesInvalidGrantAndReportsMissingAuth(t *testing.T) {
	const testKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kr, err := store.NewKeyRing(testKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}

	fixedNow := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	var (
		mu             sync.Mutex
		seenUserTokens []string
		refreshCalls   map[string]int = map[string]int{}
	)

	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_t", "expire": 7200})
		case r.URL.Path == "/open-apis/calendar/v4/calendars/primary":
			mu.Lock()
			seenUserTokens = append(seenUserTokens, r.Header.Get("Authorization"))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"calendars": []map[string]any{{"calendar": map[string]any{"calendar_id": "cal_primary"}}},
				},
			})
		case strings.Contains(r.URL.Path, "/events/instance_view"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"items": []map[string]any{
						{
							"event_id": "ev_design_1",
							"summary":  "架构评审周会",
							"status":   "confirmed",
							"start_time": map[string]string{
								"timestamp": fmt.Sprintf("%d", fixedNow.Add(1*time.Minute).Unix()),
							},
							"end_time": map[string]string{
								"timestamp": fmt.Sprintf("%d", fixedNow.Add(30*time.Minute).Unix()),
							},
							"vchat": map[string]string{
								"vc_type":     "vc",
								"meeting_url": "https://vc.feishu.cn/j/555666777",
							},
						},
					},
				},
			})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_auto_1"}})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer feishuSrv.Close()

	// Bot 1: auto_join enabled, access token expiring in 2 minutes (< 5m lead) -> must auto-refresh & rotate.
	botRefresh, err := st.UpsertBot(store.BotConfig{
		ID:        "bot-refresh",
		Name:      "Refresh Bot",
		Enabled:   true,
		AppID:     "cli_1",
		AppSecret: "sec_1",
		Meeting: store.MeetingConfig{
			AutoJoin:               true,
			TitleKeywords:          []string{"评审"},
			CalendarUserToken:      "old_expiring_access",
			CalendarRefreshToken:   "refresh_v1",
			CalendarTokenExpiresAt: fixedNow.Add(2 * time.Minute),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Bot 2: auto_join enabled, no calendar auth -> must appear in MissingAuthBots.
	botNoAuth, err := st.UpsertBot(store.BotConfig{
		ID:        "bot-no-auth",
		Name:      "NoAuth Bot",
		Enabled:   true,
		AppID:     "cli_2",
		AppSecret: "sec_2",
		Meeting:   store.MeetingConfig{AutoJoin: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Bot 3: auto_join enabled, expired token + dead refresh_token (20037 invalid_grant) -> must clear tokens and stop retry loop.
	botDeadRefresh, err := st.UpsertBot(store.BotConfig{
		ID:        "bot-dead-refresh",
		Name:      "DeadRefresh Bot",
		Enabled:   true,
		AppID:     "cli_3",
		AppSecret: "sec_3",
		Meeting: store.MeetingConfig{
			AutoJoin:               true,
			CalendarUserToken:      "expired_access",
			CalendarRefreshToken:   "dead_refresh",
			CalendarTokenExpiresAt: fixedNow.Add(-1 * time.Minute),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(st, nil, nil)
	mgr.now = func() time.Time { return fixedNow }
	mgr.SetCalendarTokenRefresher(func(_ context.Context, bot store.BotConfig) (feishu.UserOAuthToken, error) {
		mu.Lock()
		refreshCalls[bot.ID]++
		mu.Unlock()
		if bot.ID == "bot-dead-refresh" {
			return feishu.UserOAuthToken{}, &feishu.OAuthError{
				Op:           "refresh_token",
				Status:       http.StatusBadRequest,
				Code:         20037,
				OAuthCode:    "invalid_grant",
				Msg:          "invalid_grant (code 20037)",
				InvalidGrant: true,
			}
		}
		return feishu.UserOAuthToken{
			AccessToken:  "fresh_access_v2",
			RefreshToken: "refresh_v2",
			ExpiresAt:    fixedNow.Add(2 * time.Hour),
		}, nil
	})

	clientOf := func(b store.BotConfig) *feishu.Client {
		return feishu.NewClient(b.AppID, b.AppSecret, b.Domain).WithBaseURL(feishuSrv.URL)
	}

	sum := mgr.ScanAutoJoinWithSummary(context.Background(), []store.BotConfig{botRefresh, botNoAuth, botDeadRefresh}, clientOf)
	if sum.EnabledAutoJoinBots != 3 || sum.ScannedBots != 1 || sum.Joined != 1 || sum.RefreshedBots != 1 {
		t.Fatalf("unexpected ScanSummary: %+v", sum)
	}
	if len(sum.MissingAuthBots) != 1 || sum.MissingAuthBots[0] != "bot-no-auth" {
		t.Fatalf("expected MissingAuthBots=[bot-no-auth], got %v", sum.MissingAuthBots)
	}
	if len(sum.AuthErrorBots) != 1 || sum.AuthErrorBots[0] != "bot-dead-refresh" {
		t.Fatalf("expected AuthErrorBots=[bot-dead-refresh], got %v", sum.AuthErrorBots)
	}

	// Verify rotated token pair persisted in store and used for calendar request.
	gotRefresh, _ := st.GetBot("bot-refresh")
	if gotRefresh.Meeting.CalendarUserToken != "fresh_access_v2" || gotRefresh.Meeting.CalendarRefreshToken != "refresh_v2" {
		t.Fatalf("rotated token pair not persisted: %+v", gotRefresh.Meeting)
	}
	mu.Lock()
	if len(seenUserTokens) != 1 || seenUserTokens[0] != "Bearer fresh_access_v2" {
		t.Fatalf("expected calendar request to use refreshed token, got %v", seenUserTokens)
	}
	mu.Unlock()

	// Verify dead refresh token bot had tokens cleared with explicit re-auth error, so a second scan does NOT retry refresh.
	gotDead, _ := st.GetBot("bot-dead-refresh")
	if gotDead.Meeting.HasCalendarAuth() || !strings.Contains(gotDead.Meeting.CalendarAuthError, "20037") {
		t.Fatalf("expected dead refresh bot to clear tokens and record error, got %+v", gotDead.Meeting)
	}
	sum2 := mgr.ScanAutoJoinWithSummary(context.Background(), st.ListBots(), clientOf)
	if sum2.Joined != 0 {
		t.Fatalf("expected deduplicated event on second scan, got joined=%d", sum2.Joined)
	}
	mu.Lock()
	if refreshCalls["bot-dead-refresh"] != 1 {
		t.Fatalf("expected dead refresh bot not to loop retries, got %d refresh calls", refreshCalls["bot-dead-refresh"])
	}
	mu.Unlock()

	_ = mgr.Leave(context.Background(), "bot-refresh", "mt_auto_1")
	waitUntil(t, 2*time.Second, func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.activeByBot["bot-refresh"] == nil
	})
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}
