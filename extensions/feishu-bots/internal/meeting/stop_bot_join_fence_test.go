package meeting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func TestStopBotFencesInFlightMeetingJoin(t *testing.T) {
	var (
		mu          sync.Mutex
		joinEntered = make(chan struct{})
		releaseJoin = make(chan struct{})
		joinOnce    sync.Once
		greeted     bool
	)
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_stop_join", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			joinOnce.Do(func() { close(joinEntered) })
			<-releaseJoin
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_mt_stopped_join"}})
		case "/open-apis/im/v1/messages":
			mu.Lock()
			greeted = true
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_greet"}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"events": []any{}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(fakeFeishu.Close)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	bot := store.BotConfig{
		ID:        "stop-joining-bot",
		Name:      "Stop Joining Bot",
		Enabled:   true,
		AppID:     "cli_stop_join",
		AppSecret: "sec_stop_join",
		Meeting:   store.MeetingConfig{Greeting: "hello after stop"},
	}
	client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
	t.Cleanup(func() { mgr.StopBot(bot.ID) })

	type joinResult struct {
		rec store.MeetingRecord
		err error
	}
	done := make(chan joinResult, 1)
	go func() {
		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "123456789", "", "Stopped Join Topic")
		done <- joinResult{rec, err}
	}()

	<-joinEntered
	mgr.StopBot(bot.ID)
	close(releaseJoin)
	res := <-done

	if res.err == nil {
		t.Fatalf("expected in-flight join to fail after StopBot, got record %+v", res.rec)
	}
	if active := mgr.ActiveMeetings(bot.ID); len(active) != 0 {
		t.Fatalf("stopped bot published active meeting sessions: %+v", active)
	}
	mgr.mu.Lock()
	joining := len(mgr.joiningByBot[bot.ID])
	joiningMeeting := mgr.joiningByMeeting["123456789"]
	mgr.mu.Unlock()
	if joining != 0 || joiningMeeting != "" {
		t.Fatalf("stopped join leaked reservation: joiningByBot=%d joiningByMeeting=%q", joining, joiningMeeting)
	}
	mu.Lock()
	sent := greeted
	mu.Unlock()
	if sent {
		t.Fatal("stopped in-flight join sent the meeting greeting after StopBot")
	}
}

func TestOrdinaryLeaveDuringGreetingFinalizesPublishedJoin(t *testing.T) {
	var (
		greetingEntered = make(chan struct{})
		greetingRelease = make(chan struct{})
		greetingOnce    sync.Once
		leaveCalls      int
		leaveMu         sync.Mutex
	)
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_leave_greet", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_mt_leave_before_watch"}})
		case "/open-apis/vc/v1/bots/message":
			greetingOnce.Do(func() { close(greetingEntered) })
			<-greetingRelease
		case "/open-apis/vc/v1/bots/leave":
			leaveMu.Lock()
			leaveCalls++
			leaveMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"events": []any{}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(fakeFeishu.Close)
	t.Cleanup(func() { close(greetingRelease) })

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	bot := store.BotConfig{
		ID:        "leave-greeting-bot",
		Name:      "Leave Greeting Bot",
		Enabled:   true,
		AppID:     "cli_leave_greeting",
		AppSecret: "sec_leave_greeting",
		Meeting:   store.MeetingConfig{Greeting: "hello before leave"},
	}
	client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
	t.Cleanup(func() { mgr.StopBot(bot.ID) })

	type joinResult struct {
		rec store.MeetingRecord
		err error
	}
	done := make(chan joinResult, 1)
	go func() {
		rec, joinErr := mgr.JoinByNumber(context.Background(), bot, client, "123456781", "", "Leave Greeting Topic")
		done <- joinResult{rec, joinErr}
	}()
	<-greetingEntered
	if err := mgr.Leave(context.Background(), bot.ID, "vc_mt_leave_before_watch"); err != nil {
		t.Fatalf("Leave failed: %v", err)
	}

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	var res joinResult
	select {
	case res = <-done:
	case <-timer.C:
		t.Fatal("timed out waiting for join after ordinary Leave")
	}
	if res.err != nil {
		t.Fatalf("ordinary Leave misclassified as StopBot: %v", res.err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		cur, ok := st.FindMeeting(bot.ID, res.rec.ID)
		return ok && cur.Status == "ended" && cur.EndReason == "manual_leave"
	})
	waitUntil(t, 2*time.Second, func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.activeByBot[bot.ID] == nil
	})
	leaveMu.Lock()
	gotLeaves := leaveCalls
	leaveMu.Unlock()
	if gotLeaves == 0 {
		t.Fatal("expected Leave to call BotLeaveMeeting")
	}
}

func TestStopBotDuringGreetingAbandonsPublishedJoin(t *testing.T) {
	var (
		greetingEntered = make(chan struct{})
		greetingRelease = make(chan struct{})
		greetingOnce    sync.Once
	)
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_stop_greet", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_mt_stop_greet"}})
		case "/open-apis/vc/v1/bots/message":
			greetingOnce.Do(func() { close(greetingEntered) })
			<-greetingRelease
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"events": []any{}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(fakeFeishu.Close)
	t.Cleanup(func() { close(greetingRelease) })

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	bot := store.BotConfig{
		ID:        "stop-greeting-bot",
		Name:      "Stop Greeting Bot",
		Enabled:   true,
		AppID:     "cli_stop_greeting",
		AppSecret: "sec_stop_greeting",
		Meeting:   store.MeetingConfig{Greeting: "hello during stop"},
	}
	client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
	t.Cleanup(func() { mgr.StopBot(bot.ID) })

	type joinResult struct {
		rec store.MeetingRecord
		err error
	}
	done := make(chan joinResult, 1)
	go func() {
		rec, joinErr := mgr.JoinByNumber(context.Background(), bot, client, "123456780", "", "Stop Greeting Topic")
		done <- joinResult{rec, joinErr}
	}()
	<-greetingEntered
	mgr.StopBot(bot.ID)

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case res := <-done:
		if res.err == nil {
			t.Fatalf("expected stopped greeting join to fail, got record %+v", res.rec)
		}
	case <-timer.C:
		t.Fatal("timed out waiting for stopped greeting join to return")
	}
	if active := mgr.ActiveMeetings(bot.ID); len(active) != 0 {
		t.Fatalf("stopped greeting join left active sessions: %+v", active)
	}
}
