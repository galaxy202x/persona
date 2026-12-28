package wa

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentStopFailureAllowsRetryQuotedUnquotedAndAfterRestart(t *testing.T) {
	t.Run("unquoted retry after hub failure stops background work", func(t *testing.T) {
		conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
		run := regStartOne(t, conn, fh, *now)

		fh.mu.Lock()
		fh.stopStatus = http.StatusInternalServerError
		fh.stopResp = map[string]any{"error": "hub temporarily unavailable"}
		fh.mu.Unlock()

		deliverLive(conn, regOwnMsg("STOP1", regFriend, "/stop", now.Add(time.Second)), Chat{Kind: "dm"})
		if fh.countPath(http.MethodPost, "/stop") != 1 {
			t.Fatalf("expected 1 stop call, got %d", fh.countPath(http.MethodPost, "/stop"))
		}
		if run.State != "stopped" || !run.StopPending {
			t.Fatalf("expected state=stopped stop_pending=true when stopAtHub failed (state=%s stop_pending=%v)", run.State, run.StopPending)
		}
		if len(be.sentTexts) != 1 || !strings.Contains(be.sentTexts[0].text, "重试") {
			t.Fatalf("expected visible stop-failure notice asking to retry, got %+v", be.sentTexts)
		}

		// Hub recovers: unquoted /stop must retry and confirm stop.
		fh.mu.Lock()
		fh.stopStatus = http.StatusOK
		fh.stopResp = map[string]any{"conversation": true, "tasks": []map[string]any{{"title": "后台分析"}}}
		fh.mu.Unlock()

		deliverLive(conn, regOwnMsg("STOP2", regFriend, "/stop", now.Add(2*time.Second)), Chat{Kind: "dm"})
		if fh.countPath(http.MethodPost, "/stop") != 2 {
			t.Fatalf("expected unquoted /stop retry to call hub /stop again, got %d calls", fh.countPath(http.MethodPost, "/stop"))
		}
		if run.State != "stopped" || run.StopPending {
			t.Fatalf("expected run state=stopped stop_pending=false after confirmed stop, got state=%s stop_pending=%v", run.State, run.StopPending)
		}
		if len(be.sentTexts) != 2 || !strings.Contains(be.sentTexts[1].text, "已停止") || !strings.Contains(be.sentTexts[1].text, "后台分析") {
			t.Fatalf("expected confirmed stop summary on retry, got %+v", be.sentTexts)
		}
	})

	t.Run("quoted retry after hub timeout then idempotent third stop", func(t *testing.T) {
		conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
		run := regStartOne(t, conn, fh, *now)

		fh.mu.Lock()
		fh.stopStatus = http.StatusGatewayTimeout
		fh.stopResp = map[string]any{"error": "gateway timeout"}
		fh.mu.Unlock()

		s1 := regOwnMsg("STOP1", regFriend, "/stop", now.Add(time.Second))
		s1.ReplyToID = "REQ1"
		deliverLive(conn, s1, Chat{Kind: "dm"})
		if run.State != "stopped" || !run.StopPending {
			t.Fatalf("expected state=stopped stop_pending=true after timeout, got state=%s stop_pending=%v", run.State, run.StopPending)
		}

		fh.mu.Lock()
		fh.stopStatus = http.StatusOK
		fh.stopResp = map[string]any{"conversation": true, "tasks": []any{}}
		fh.mu.Unlock()

		s2 := regOwnMsg("STOP2", regFriend, "/stop", now.Add(2*time.Second))
		s2.ReplyToID = "REQ1"
		deliverLive(conn, s2, Chat{Kind: "dm"})
		if fh.countPath(http.MethodPost, "/stop") != 2 || run.State != "stopped" || run.StopPending {
			t.Fatalf("quoted retry did not confirm stop: calls=%d state=%s stop_pending=%v", fh.countPath(http.MethodPost, "/stop"), run.State, run.StopPending)
		}
		if len(be.sentTexts) < 2 || !strings.Contains(be.sentTexts[1].text, "已停止") {
			t.Fatalf("expected confirmed stop reply, got %+v", be.sentTexts)
		}

		// Once confirmed stopped, a subsequent quoted /stop reports already stopped without calling Hub again.
		s3 := regOwnMsg("STOP3", regFriend, "/stop", now.Add(3*time.Second))
		s3.ReplyToID = "REQ1"
		deliverLive(conn, s3, Chat{Kind: "dm"})
		if fh.countPath(http.MethodPost, "/stop") != 2 {
			t.Fatalf("confirmed stopped run should not call hub /stop again, got %d", fh.countPath(http.MethodPost, "/stop"))
		}
		if len(be.sentTexts) != 3 || !strings.Contains(be.sentTexts[2].text, "已经停止了") {
			t.Fatalf("expected already-stopped reply on third /stop, got %+v", be.sentTexts)
		}
	})

	for _, quoted := range []bool{false, true} {
		name := "unquoted_after_restart"
		if quoted {
			name = "quoted_after_restart"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			conn, _, fh, _, now := setupAgentTest(t, regCfg(), dir)
			regStartOne(t, conn, fh, *now)

			fh.mu.Lock()
			fh.stopStatus = http.StatusServiceUnavailable
			fh.stopResp = map[string]any{"error": "unavailable"}
			fh.mu.Unlock()

			s1 := regOwnMsg("STOP1", regFriend, "/stop", now.Add(time.Second))
			if quoted {
				s1.ReplyToID = "REQ1"
			}
			deliverLive(conn, s1, Chat{Kind: "dm"})
			if fh.countPath(http.MethodPost, "/stop") != 1 {
				t.Fatalf("setup: expected 1 stop attempt, got %d", fh.countPath(http.MethodPost, "/stop"))
			}

			// Restart extension from persisted agent-state.json after Hub recovers.
			fh.mu.Lock()
			fh.stopStatus = http.StatusOK
			fh.stopResp = map[string]any{"conversation": true, "tasks": []any{}}
			fh.mu.Unlock()

			conn2, be2, _, _, now2 := setupAgentTest(t, regCfg(), dir)
			conn2.agent.hub = fh.api()
			*now2 = now.Add(5 * time.Second)

			s2 := regOwnMsg("STOP2", regFriend, "/stop", *now2)
			if quoted {
				s2.ReplyToID = "REQ1"
			}
			deliverLive(conn2, s2, Chat{Kind: "dm"})
			if fh.countPath(http.MethodPost, "/stop") != 2 {
				t.Fatalf("after restart, /stop (quoted=%v) did not retry hub /stop: calls=%d", quoted, fh.countPath(http.MethodPost, "/stop"))
			}
			if len(conn2.agent.runs) != 1 || conn2.agent.runs[0].State != "stopped" {
				t.Fatalf("after restart, expected run stopped, got %+v", conn2.agent.runs)
			}
			if len(be2.sentTexts) != 1 || !strings.Contains(be2.sentTexts[0].text, "已停止") {
				t.Fatalf("expected confirmed stop reply after restart, got %+v", be2.sentTexts)
			}
		})
	}

	t.Run("replied run failed stop can still be retried unquoted after restart", func(t *testing.T) {
		dir := t.TempDir()
		conn, _, fh, _, now := setupAgentTest(t, regCfg(), dir)
		regStartOne(t, conn, fh, *now)
		if _, err := conn.agent.toolAgentReply(context.Background(), json.RawMessage(`{"text":"先回一句","request":"REQ1"}`)); err != nil {
			t.Fatal(err)
		}

		fh.mu.Lock()
		fh.stopStatus = http.StatusInternalServerError
		fh.stopResp = map[string]any{"error": "boom"}
		fh.mu.Unlock()

		s1 := regOwnMsg("STOP1", regFriend, "/stop", now.Add(time.Second))
		s1.ReplyToID = "REQ1"
		deliverLive(conn, s1, Chat{Kind: "dm"})

		fh.mu.Lock()
		fh.stopStatus = http.StatusOK
		fh.stopResp = map[string]any{"conversation": true, "tasks": []any{}}
		fh.mu.Unlock()

		conn2, be2, _, _, now2 := setupAgentTest(t, regCfg(), dir)
		conn2.agent.hub = fh.api()
		*now2 = now.Add(5 * time.Second)
		deliverLive(conn2, regOwnMsg("STOP2", regFriend, "/stop", *now2), Chat{Kind: "dm"})
		if fh.countPath(http.MethodPost, "/stop") != 2 {
			t.Fatalf("expected unquoted /stop after restart to retry stop for replied run, got %d calls", fh.countPath(http.MethodPost, "/stop"))
		}
		if len(be2.sentTexts) != 1 || !strings.Contains(be2.sentTexts[0].text, "已停止") {
			t.Fatalf("expected confirmed stop reply, got %+v", be2.sentTexts)
		}
	})
}

func TestAgentAccountChangeAndLogoutInvalidateInFlightWork(t *testing.T) {
	const accountB = "12025550299@s.whatsapp.net"
	const accountBLID = "22220002@lid"

	t.Run("in-flight runChat never sends to old chat after account switch", func(t *testing.T) {
		cfg := regCfg()
		cfg.AgentLaunchers = []string{"codex"}
		conn, be, fh, _, now := setupAgentTest(t, cfg, t.TempDir())

		started := make(chan struct{})
		release := make(chan struct{})
		fh.mu.Lock()
		fh.onStart = func(_ map[string]any) (int, map[string]any) {
			close(started)
			<-release
			// Return a different launcher so finishStart would post a launcher-mismatch note if not invalidated.
			return http.StatusOK, map[string]any{
				"session": map[string]any{
					"machine_id": "mac-default",
					"session_id": "sess_old_a",
					"launcher":   "claude",
				},
			}
		}
		fh.mu.Unlock()

		conn.callbacks().OnMessage(regOwnMsg("REQ_A", regFriend, "/agent codex secret task", *now), Chat{Kind: "dm"}, true)
		<-started

		// Account switches to Account B while runChat is in flight.
		conn.callbacks().OnConnected("AccountB", accountB, accountBLID)
		close(release)
		conn.agent.Wait()

		be.mu.Lock()
		sent := append([]fakeSent(nil), be.sentTexts...)
		be.mu.Unlock()
		if len(sent) != 0 {
			t.Fatalf("old account runChat sent message through new account: %+v", sent)
		}
	})

	t.Run("in-flight sweep never sends old answer after account switch", func(t *testing.T) {
		conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
		run := regStartOne(t, conn, fh, *now)

		inItems := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items") {
				once.Do(func() { close(inItems) })
				<-release
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"items":[{"id":"u1","seq":1,"role":"user","kind":"text","text":"... request 填 REQ1 ..."},{"id":"a1","seq":2,"role":"assistant","kind":"text","text":"Account A private answer"}]}`))
				return
			}
			fh.handle(w, r)
		}))
		t.Cleanup(srv.Close)
		conn.agent.hub = newHubAPI(srv.URL, "test-token")

		fh.mu.Lock()
		fh.rawSessions = []json.RawMessage{
			json.RawMessage(`{"machine_id":"` + run.MachineID + `","session_id":"` + run.SessionID + `","status":"done","state":"unread","rev":2}`),
		}
		fh.mu.Unlock()

		done := make(chan struct{})
		go func() {
			defer close(done)
			conn.agent.sweep(context.Background(), now.Add(time.Minute))
		}()

		<-inItems
		// Switch to Account B while sweep holds the old Account A run slice.
		conn.callbacks().OnConnected("AccountB", accountB, accountBLID)
		close(release)
		<-done

		be.mu.Lock()
		sent := append([]fakeSent(nil), be.sentTexts...)
		be.mu.Unlock()
		if len(sent) != 0 {
			t.Fatalf("old account sweep sent answer through new account: %+v", sent)
		}
	})

	t.Run("in-flight stop never sends reply or edits live progress after logout and new account login", func(t *testing.T) {
		cfg := regCfg()
		cfg.AgentLiveProgress = agentLiveProgressAll
		conn, be, fh, _, now := setupAgentTest(t, cfg, t.TempDir())
		run := regStartOne(t, conn, fh, *now)

		// Create a live progress bubble on Account A first.
		fh.mu.Lock()
		fh.rawSessions = []json.RawMessage{
			json.RawMessage(`{"machine_id":"` + run.MachineID + `","session_id":"` + run.SessionID + `","status":"working","state":"working"}`),
		}
		fh.mu.Unlock()
		conn.agent.sweep(context.Background(), now.Add(20*time.Second))
		be.mu.Lock()
		beforeSends := len(be.sentTexts)
		beforeEdits := len(be.sentEdits)
		be.mu.Unlock()
		if beforeSends != 1 {
			t.Fatalf("setup: expected live progress bubble, got %d sends", beforeSends)
		}

		inStop := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop") {
				once.Do(func() { close(inStop) })
				<-release
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"conversation":true,"tasks":[]}`))
				return
			}
			fh.handle(w, r)
		}))
		t.Cleanup(srv.Close)
		conn.agent.hub = newHubAPI(srv.URL, "test-token")

		conn.callbacks().OnMessage(regOwnMsg("STOP_A", regFriend, "/stop", now.Add(25*time.Second)), Chat{Kind: "dm"}, true)
		<-inStop

		// Account A logs out via Conn.Logout, then Account B connects while stop is still in flight.
		if err := conn.Logout(context.Background()); err != nil {
			t.Fatalf("Logout: %v", err)
		}
		be.mu.Lock()
		be.connected = true
		be.jid = accountB
		be.lid = accountBLID
		be.mu.Unlock()
		conn.callbacks().OnConnected("AccountB", accountB, accountBLID)

		close(release)
		conn.agent.Wait()

		be.mu.Lock()
		afterSends := len(be.sentTexts)
		afterEdits := len(be.sentEdits)
		be.mu.Unlock()
		if afterSends != beforeSends || afterEdits != beforeEdits {
			t.Fatalf("old account stop leaked send/edit through new account: sends %d->%d edits %d->%d",
				beforeSends, afterSends, beforeEdits, afterEdits)
		}
	})

	t.Run("direct postReplyOpts on invalidated run refuses to send", func(t *testing.T) {
		conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
		run := regStartOne(t, conn, fh, *now)
		conn.callbacks().OnLoggedOut("unpaired")
		be.mu.Lock()
		be.connected = true
		be.mu.Unlock()
		conn.callbacks().OnConnected("AccountB", accountB, accountBLID)

		err := conn.agent.postReplyOpts(context.Background(), run, "stale reply", true, true, "replied", "", nil)
		if err == nil {
			t.Fatal("expected error when posting reply for invalidated old-account run")
		}
		be.mu.Lock()
		sent := len(be.sentTexts)
		be.mu.Unlock()
		if sent != 0 {
			t.Fatalf("invalidated run sent %d messages through new account", sent)
		}
	})

	t.Run("backend refuses send and edit when connected account differs before OnConnected", func(t *testing.T) {
		cfg := regCfg()
		cfg.AgentLiveProgress = agentLiveProgressAll
		conn, be, fh, _, now := setupAgentTest(t, cfg, t.TempDir())
		run := regStartOne(t, conn, fh, *now)

		fh.mu.Lock()
		fh.rawSessions = []json.RawMessage{
			json.RawMessage(`{"machine_id":"` + run.MachineID + `","session_id":"` + run.SessionID + `","status":"working","state":"working"}`),
		}
		fh.mu.Unlock()
		conn.agent.sweep(context.Background(), now.Add(20*time.Second))

		// Switch backend to Account B WITHOUT firing OnConnected yet (simulates client.go:182..199 window).
		be.mu.Lock()
		be.jid = accountB
		be.lid = accountBLID
		be.connected = true
		var leakedSends, leakedEdits atomic.Int32
		be.onSendTextWith = func(_, messageID, _ string, _ *Message) (SendReceipt, error) {
			leakedSends.Add(1)
			return SendReceipt{ID: messageID, At: *now}, nil
		}
		be.onEditText = func(_, _, _ string) error {
			leakedEdits.Add(1)
			return nil
		}
		be.mu.Unlock()

		err := conn.agent.postReplyOpts(context.Background(), run, "Account A confidential reply", true, true, "replied", "", nil)
		if !errors.Is(err, errRunInvalidated) {
			t.Fatalf("expected errRunInvalidated when backend account switched, got %v", err)
		}
		conn.agent.updateLiveProgress(context.Background(), run, now.Add(90*time.Second), false, false)
		if leakedSends.Load() != 0 || leakedEdits.Load() != 0 {
			t.Fatalf("leaked on Account B before OnConnected: sends=%d edits=%d", leakedSends.Load(), leakedEdits.Load())
		}
	})

	t.Run("concurrent resetForAccountChange and sweep hasOpenTodos has no data race", func(t *testing.T) {
		conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
		run := regStartOne(t, conn, fh, *now)

		inTasks := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/api/v1/tasks" {
				once.Do(func() { close(inTasks) })
				<-release
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Persona-Tasks-Owner-Rows", "1")
				_, _ = w.Write([]byte(`{"tasks":[]}`))
				return
			}
			fh.handle(w, r)
		}))
		t.Cleanup(srv.Close)
		conn.agent.hub = newHubAPI(srv.URL, "test-token")

		fh.mu.Lock()
		fh.rawSessions = []json.RawMessage{
			json.RawMessage(`{"machine_id":"` + run.MachineID + `","session_id":"` + run.SessionID + `","status":"done","state":"unread","rev":2}`),
		}
		fh.rawItemsBySession[run.SessionID] = []json.RawMessage{
			json.RawMessage(`{"id":"u1","seq":1,"role":"user","kind":"text","text":"... request 填 REQ1 ..."}`),
			json.RawMessage(`{"id":"a1","seq":2,"role":"assistant","kind":"text","text":"Account A secret"}`),
		}
		fh.mu.Unlock()

		done := make(chan struct{})
		go func() {
			defer close(done)
			conn.agent.sweep(context.Background(), now.Add(time.Minute))
		}()

		<-inTasks
		var rwg sync.WaitGroup
		rwg.Add(1)
		go func() {
			defer rwg.Done()
			for range 50 {
				conn.agent.resetForAccountChange()
			}
		}()
		close(release)
		<-done
		rwg.Wait()
		conn.callbacks().OnConnected("AccountB", accountB, accountBLID)

		be.mu.Lock()
		sent := len(be.sentTexts)
		be.mu.Unlock()
		if sent != 0 {
			t.Fatalf("leaked %d sends after concurrent sweep+todos reset", sent)
		}
	})

	t.Run("orphan agent-state.json after store wipe is dropped for Account B", func(t *testing.T) {
		dir := t.TempDir()
		conn, _, fh, _, now := setupAgentTest(t, regCfg(), dir)
		run := regStartOne(t, conn, fh, *now)

		// Simulate crash leaving Account A's agent-state.json behind after store wipe.
		if err := conn.store.Wipe(); err != nil {
			t.Fatal(err)
		}

		fh.mu.Lock()
		fh.rawSessions = []json.RawMessage{
			json.RawMessage(`{"machine_id":"` + run.MachineID + `","session_id":"` + run.SessionID + `","status":"done","state":"unread","rev":2}`),
		}
		fh.rawItemsBySession[run.SessionID] = []json.RawMessage{
			json.RawMessage(`{"id":"u1","seq":1,"role":"user","kind":"text","text":"... request 填 REQ1 ..."}`),
			json.RawMessage(`{"id":"a1","seq":2,"role":"assistant","kind":"text","text":"Orphan Account A answer"}`),
		}
		fh.mu.Unlock()

		store2, err := OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store2.Close() })
		be2 := &fakeBackend{
			connected:  true,
			hasSession: true,
			account:    "AccountB",
			jid:        accountB,
			lid:        accountBLID,
		}
		conn2 := NewWithDepsHub(be2, store2, dir, time.UTC, regCfg(), fh.api(), &fakeRPC{})
		tNow := now.Add(time.Minute)
		conn2.now = func() time.Time { return tNow }
		conn2.callbacks().OnConnected("AccountB", accountB, accountBLID)
		conn2.agent.sweep(context.Background(), tNow)

		be2.mu.Lock()
		sent := append([]fakeSent(nil), be2.sentTexts...)
		be2.mu.Unlock()
		if len(sent) != 0 {
			t.Fatalf("Account B sent orphan Account A answer: %+v", sent)
		}
	})

	t.Run("legacy 0.2.0 agent-state.json without account_jid still loads for same account", func(t *testing.T) {
		dir := t.TempDir()
		legacy := `{"runs":[{"message_id":"REQ_OLD","chat_jid":"` + regFriend + `","chat_kind":"dm","request_mine":true,"state":"running","machine_id":"mac-default","session_id":"sess_legacy","started_at":"2026-12-24T11:59:00Z"}]}`
		if err := os.WriteFile(filepath.Join(dir, agentStateFile), []byte(legacy), 0o600); err != nil {
			t.Fatal(err)
		}
		conn, be, fh, _, now := setupAgentTest(t, regCfg(), dir)
		if len(conn.agent.runs) != 1 || conn.agent.runs[0].MessageID != "REQ_OLD" {
			t.Fatalf("expected 0.2.0 state file without account_jid to load, got %+v", conn.agent.runs)
		}
		fh.mu.Lock()
		fh.rawSessions = []json.RawMessage{
			json.RawMessage(`{"machine_id":"mac-default","session_id":"sess_legacy","status":"done","state":"unread","rev":2}`),
		}
		fh.rawItemsBySession["sess_legacy"] = []json.RawMessage{
			json.RawMessage(`{"id":"u1","seq":1,"role":"user","kind":"text","text":"... request 填 REQ_OLD ..."}`),
			json.RawMessage(`{"id":"a1","seq":2,"role":"assistant","kind":"text","text":"Legacy answer delivered"}`),
		}
		fh.mu.Unlock()
		conn.agent.sweep(context.Background(), now.Add(time.Minute))
		be.mu.Lock()
		sent := append([]fakeSent(nil), be.sentTexts...)
		be.mu.Unlock()
		if len(sent) != 1 || !strings.Contains(sent[0].text, "Legacy answer delivered") {
			t.Fatalf("expected legacy 0.2.0 run to deliver answer for same account, got %+v", sent)
		}
	})
}

func TestAgentStopSuppressesAnswersAndBoundsStopPending(t *testing.T) {
	t.Run("no answer posted by toolAgentReply or sweep while stopAtHub is in flight", func(t *testing.T) {
		for _, mode := range []string{"tool", "sweep"} {
			t.Run(mode, func(t *testing.T) {
				conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
				run := regStartOne(t, conn, fh, *now)

				inStop := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop") {
						once.Do(func() { close(inStop) })
						<-release
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(`{"conversation":true,"tasks":[]}`))
						return
					}
					fh.handle(w, r)
				}))
				t.Cleanup(srv.Close)
				conn.agent.hub = newHubAPI(srv.URL, "test-token")

				fh.mu.Lock()
				fh.rawSessions = []json.RawMessage{
					json.RawMessage(`{"machine_id":"` + run.MachineID + `","session_id":"` + run.SessionID + `","status":"done","state":"unread","rev":2}`),
				}
				fh.rawItemsBySession[run.SessionID] = []json.RawMessage{
					json.RawMessage(`{"id":"u1","seq":1,"role":"user","kind":"text","text":"... request 填 REQ1 ..."}`),
					json.RawMessage(`{"id":"a1","seq":2,"role":"assistant","kind":"text","text":"Unwanted answer during stop"}`),
				}
				fh.mu.Unlock()

				conn.callbacks().OnMessage(regOwnMsg("STOP1", regFriend, "/stop", now.Add(time.Second)), Chat{Kind: "dm"}, true)
				<-inStop

				if mode == "tool" {
					if _, err := conn.agent.toolAgentReply(context.Background(), json.RawMessage(`{"text":"Unwanted answer during stop","request":"REQ1"}`)); err == nil {
						t.Error("expected toolAgentReply to refuse stopped run while /stop is in flight")
					}
				} else {
					conn.agent.sweep(context.Background(), now.Add(time.Minute))
				}
				close(release)
				conn.agent.Wait()

				be.mu.Lock()
				sent := append([]fakeSent(nil), be.sentTexts...)
				be.mu.Unlock()
				for _, s := range sent {
					if strings.Contains(s.text, "Unwanted answer") {
						t.Fatalf("posted answer while /stop was in flight: %+v", sent)
					}
				}
			})
		}
	})

	t.Run("lost stop response suppresses sweep answer and retries via already=true", func(t *testing.T) {
		conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
		run := regStartOne(t, conn, fh, *now)

		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop") {
				if calls.Add(1) == 1 {
					if hj, ok := w.(http.Hijacker); ok {
						if c, _, err := hj.Hijack(); err == nil {
							_ = c.Close()
							return
						}
					}
					http.Error(w, "lost", http.StatusBadGateway)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"conversation":false,"tasks":[],"already":true}`))
				return
			}
			fh.handle(w, r)
		}))
		t.Cleanup(srv.Close)
		conn.agent.hub = newHubAPI(srv.URL, "test-token")

		deliverLive(conn, regOwnMsg("STOP1", regFriend, "/stop", now.Add(time.Second)), Chat{Kind: "dm"})
		be.mu.Lock()
		afterStop := len(be.sentTexts)
		be.mu.Unlock()

		fh.mu.Lock()
		fh.rawSessions = []json.RawMessage{
			json.RawMessage(`{"machine_id":"` + run.MachineID + `","session_id":"` + run.SessionID + `","status":"done","state":"unread","rev":2}`),
		}
		fh.rawItemsBySession[run.SessionID] = []json.RawMessage{
			json.RawMessage(`{"id":"u1","seq":1,"role":"user","kind":"text","text":"... request 填 REQ1 ..."}`),
			json.RawMessage(`{"id":"a1","seq":2,"role":"assistant","kind":"text","text":"Late answer after lost stop"}`),
		}
		fh.mu.Unlock()
		conn.agent.sweep(context.Background(), now.Add(time.Minute))
		be.mu.Lock()
		if len(be.sentTexts) != afterStop {
			be.mu.Unlock()
			t.Fatalf("sweep posted answer while stop_pending after lost stop response: %+v", be.sentTexts[afterStop:])
		}
		be.mu.Unlock()

		deliverLive(conn, regOwnMsg("STOP2", regFriend, "/stop", now.Add(2*time.Minute)), Chat{Kind: "dm"})
		if calls.Load() != 2 || run.State != "stopped" || run.StopPending {
			t.Fatalf("retry did not settle: calls=%d state=%q stop_pending=%v", calls.Load(), run.State, run.StopPending)
		}
	})

	t.Run("pre-start stop when finishStart hub stop fails stays stopped, notifies retry, and never posts answer", func(t *testing.T) {
		conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
		inStart := make(chan struct{})
		releaseStart := make(chan struct{})
		fh.mu.Lock()
		fh.onStart = func(_ map[string]any) (int, map[string]any) {
			close(inStart)
			<-releaseStart
			return http.StatusOK, map[string]any{
				"session": map[string]any{"machine_id": "mac-default", "session_id": "sess_late_1"},
			}
		}
		fh.stopStatus = http.StatusInternalServerError
		fh.stopResp = map[string]any{"error": "hub stop failed"}
		fh.mu.Unlock()

		conn.callbacks().OnMessage(regOwnMsg("REQ1", regFriend, "/agent slow start", *now), Chat{Kind: "dm"}, true)
		<-inStart

		conn.callbacks().OnMessage(regOwnMsg("STOP1", regFriend, "/stop", now.Add(time.Second)), Chat{Kind: "dm"}, true)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			be.mu.Lock()
			n := len(be.sentTexts)
			be.mu.Unlock()
			if n >= 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		close(releaseStart)
		conn.agent.Wait()

		conn.agent.mu.Lock()
		st, sp := conn.agent.runs[0].State, conn.agent.runs[0].StopPending
		conn.agent.mu.Unlock()
		if st != "stopped" || !sp {
			t.Fatalf("expected late stop failure to keep state=stopped stop_pending=true, got state=%q stop_pending=%v", st, sp)
		}

		fh.mu.Lock()
		fh.rawSessions = []json.RawMessage{
			json.RawMessage(`{"machine_id":"mac-default","session_id":"sess_late_1","status":"done","state":"unread","rev":2}`),
		}
		fh.rawItemsBySession["sess_late_1"] = []json.RawMessage{
			json.RawMessage(`{"id":"u1","seq":1,"role":"user","kind":"text","text":"... request 填 REQ1 ..."}`),
			json.RawMessage(`{"id":"a1","seq":2,"role":"assistant","kind":"text","text":"Leaked answer after pre-start stop"}`),
		}
		fh.mu.Unlock()
		conn.agent.sweep(context.Background(), now.Add(time.Minute))

		be.mu.Lock()
		sent := append([]fakeSent(nil), be.sentTexts...)
		be.mu.Unlock()
		sawRetryHint := false
		for _, s := range sent {
			if strings.Contains(s.text, "Leaked answer") {
				t.Fatalf("posted leaked answer after pre-start stop: %+v", sent)
			}
			if strings.Contains(s.text, "重试") {
				sawRetryHint = true
			}
		}
		if !sawRetryHint {
			t.Fatalf("expected user-facing retry hint after late stop failure, got %+v", sent)
		}

		// Subsequent unquoted /stop retries and confirms stop on Hub.
		fh.mu.Lock()
		fh.stopStatus = http.StatusOK
		fh.stopResp = map[string]any{"conversation": true, "tasks": []any{}}
		fh.mu.Unlock()
		deliverLive(conn, regOwnMsg("STOP2", regFriend, "/stop", now.Add(2*time.Minute)), Chat{Kind: "dm"})
		conn.agent.mu.Lock()
		st, sp = conn.agent.runs[0].State, conn.agent.runs[0].StopPending
		conn.agent.mu.Unlock()
		if st != "stopped" || sp || fh.countPath(http.MethodPost, "/stop") != 2 {
			t.Fatalf("retry after late stop failure did not confirm: state=%q sp=%v calls=%d", st, sp, fh.countPath(http.MethodPost, "/stop"))
		}
	})

	t.Run("two concurrent stops settle cleanly regardless of ordering", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			firstCode int
			secCode   int
		}{
			{"first_ok_second_fail", http.StatusOK, http.StatusInternalServerError},
			{"first_fail_second_ok", http.StatusInternalServerError, http.StatusOK},
			{"both_ok", http.StatusOK, http.StatusOK},
		} {
			t.Run(tc.name, func(t *testing.T) {
				conn, _, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
				run := regStartOne(t, conn, fh, *now)
				bothIn := make(chan struct{})
				release1 := make(chan struct{})
				release2 := make(chan struct{})
				var n atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop") {
						idx := n.Add(1)
						if idx == 2 {
							close(bothIn)
						}
						code := tc.firstCode
						if idx == 1 {
							<-release1
						} else {
							code = tc.secCode
							<-release2
						}
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(code)
						if code == http.StatusOK {
							_, _ = w.Write([]byte(`{"conversation":true,"tasks":[]}`))
						} else {
							_, _ = w.Write([]byte(`{"error":"err"}`))
						}
						return
					}
					fh.handle(w, r)
				}))
				t.Cleanup(srv.Close)
				conn.agent.hub = newHubAPI(srv.URL, "test-token")

				s1 := regOwnMsg("STOP1", regFriend, "/stop", now.Add(time.Second))
				s1.ReplyToID = "REQ1"
				s2 := regOwnMsg("STOP2", regFriend, "/stop", now.Add(2*time.Second))
				conn.callbacks().OnMessage(s1, Chat{Kind: "dm"}, true)
				conn.callbacks().OnMessage(s2, Chat{Kind: "dm"}, true)
				<-bothIn
				close(release1)
				time.Sleep(20 * time.Millisecond)
				close(release2)
				conn.agent.Wait()

				conn.agent.mu.Lock()
				st, sp := run.State, run.StopPending
				conn.agent.mu.Unlock()
				if st != "stopped" || sp {
					t.Fatalf("after concurrent stops (%s): state=%q stop_pending=%v", tc.name, st, sp)
				}
			})
		}
	})

	t.Run("never-started run never stays pending, open run beats pending run, and pending expires at agentKeep", func(t *testing.T) {
		// 1. Run that never got a Hub session does not keep StopPending=true.
		conn, be, fh, _, now := setupAgentTest(t, regCfg(), t.TempDir())
		fh.mu.Lock()
		fh.startStatus = http.StatusInternalServerError
		fh.startResp = map[string]any{"error": "hub down"}
		fh.mu.Unlock()
		be.mu.Lock()
		be.sendErr = errors.New("wa down")
		be.mu.Unlock()
		deliverLive(conn, regOwnMsg("REQ_NOSESS", regFriend, "/agent test", *now), Chat{Kind: "dm"})
		be.mu.Lock()
		be.sendErr = nil
		be.mu.Unlock()
		deliverLive(conn, regOwnMsg("STOP_NOSESS", regFriend, "/stop", now.Add(time.Second)), Chat{Kind: "dm"})
		if conn.agent.runs[0].State != "stopped" || conn.agent.runs[0].StopPending {
			t.Fatalf("never-started run stuck pending: state=%q sp=%v", conn.agent.runs[0].State, conn.agent.runs[0].StopPending)
		}

		// 2. Open run takes priority over a newer StopPending run on unquoted /stop.
		dir := t.TempDir()
		conn2, _, fh2, _, now2 := setupAgentTest(t, regCfg(), dir)
		runOpen := regStartOne(t, conn2, fh2, *now2)
		conn2.agent.mu.Lock()
		ts := now2.Add(2 * time.Second).UTC()
		conn2.agent.runs = append(conn2.agent.runs, &AgentRun{
			MessageID: "REQ_PEND", ChatJID: regFriend, ChatKind: "dm", RequestMine: true,
			State: "stopped", StopPending: true, MachineID: "mac-default", SessionID: "sess_old_pend",
			StartedAt: now2.Add(time.Second).UTC(), EndedAt: &ts, accountGen: conn2.agent.accountGen, accountJID: conn2.agent.accountJID,
		})
		conn2.agent.mu.Unlock()
		deliverLive(conn2, regOwnMsg("STOP_PRIO", regFriend, "/stop", now2.Add(3*time.Second)), Chat{Kind: "dm"})
		if fh2.countPath(http.MethodPost, "/api/v1/assistant/conversations/"+runOpen.SessionID+"/stop") != 1 {
			t.Fatalf("unquoted /stop did not prefer open run %s over pending run", runOpen.SessionID)
		}

		// 3. StopPending expires past agentKeep and is pruned on save.
		conn3, _, fh3, _, now3 := setupAgentTest(t, regCfg(), t.TempDir())
		_ = regStartOne(t, conn3, fh3, *now3)
		fh3.mu.Lock()
		fh3.stopStatus = http.StatusInternalServerError
		fh3.stopResp = map[string]any{"error": "boom"}
		fh3.mu.Unlock()
		deliverLive(conn3, regOwnMsg("STOP_OLD", regFriend, "/stop", now3.Add(time.Second)), Chat{Kind: "dm"})
		*now3 = now3.Add(agentKeep + 24*time.Hour)
		conn3.agent.sweep(context.Background(), *now3)
		conn3.agent.save()
		conn3.agent.mu.Lock()
		kept := len(conn3.agent.runs)
		conn3.agent.mu.Unlock()
		if kept != 0 {
			t.Fatalf("stop_pending run was not pruned past agentKeep (kept=%d)", kept)
		}
	})
}
