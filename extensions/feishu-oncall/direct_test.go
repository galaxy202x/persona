package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Complete a snapshot of the current turns. Queued messages start only after that.
func finishDispatched(t *testing.T, b *feishuBot) {
	t.Helper()
	waitUntil(t, func() bool { return b.Status().ActiveRuns == 0 })
	runs, err := b.store.ListActiveInvestigatingCases()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if _, err := b.CompletePersonaInvestigation(context.Background(), r.CaseID, completeInvestigationInput{RunID: r.RunID, ReplyMarkdown: "已核对"}); err != nil {
			t.Fatal(err)
		}
	}
}

func waitUntil(t *testing.T, ok func() bool) {
	t.Helper()
	end := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(end) {
			t.Fatal("timeout waiting for bot")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestMainOrchestratedInstructions(t *testing.T) {
	cfg := defaultExtConfig()
	if err := json.Unmarshal([]byte(`{"worker_machine":"legacy-machine","worker_model":"legacy-model"}`), &cfg); err != nil {
		t.Fatal(err)
	}
	prompt, err := os.ReadFile("assets/prompts/oncall-router.md")
	if err != nil {
		t.Fatal(err)
	}
	trigEv := buildOncallTriggerAssistantEvent(oncallTriggerEventInput{ChatID: "oc_demo", MessageID: "om_demo"}, cfg)
	for _, text := range []string{string(prompt), buildOncallJobActionHint(cfg), buildMentionAssistantEvent(cfg, archiveMessage{}, mentionDryRunResult{}).ActionHint, trigEv.ActionHint} {
		for _, bad := range []string{"非主对话", "不派子任务", "不要派子任务", "legacy-machine", "legacy-model", "pinned-model-", "bypassPermissions", `launcher="`, "deployment-runner", "DEPLOY"} {
			if strings.Contains(text, bad) {
				t.Fatalf("unexpected %q in instruction text:\n%s", bad, text)
			}
		}
		for _, want := range []string{"Main Agent", "read-only", `machines_list(detail="launch")`, "feishuoncall_bind_session", "Bash", "Read", "tools", "root_cause", "feishuoncall_complete(case_ref, run_id, reply_markdown)"} {
			if !strings.Contains(text, want) {
				t.Fatalf("missing %q in instruction text:\n%s", want, text)
			}
		}
	}
	for _, want := range []string{"[诊断助手触发]", "[诊断助手入群]", "feishuoncall_reply", "schedule_routine", "user_requested: true", "case_ref", "force_new_case"} {
		if !strings.Contains(string(prompt), want) {
			t.Fatalf("assets/prompts/oncall-router.md missing %q", want)
		}
	}
}

func sendMention(t *testing.T, b *feishuBot, id, text string) {
	t.Helper()
	err := b.HandleMessageEvent(context.Background(), map[string]any{
		"chat_id": "oc_demo", "chat_type": "group", "message_id": id,
		"content": "@_user_1 " + text, "mentions": []any{map[string]any{"key": "@_user_1", "id": b.cfg.AppID, "name": b.cfg.BotName}},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestEntryBZeroPreemptionThenMainAgentDispatchAndClarification(t *testing.T) {
	b := routingBot(t)
	b.cfg.JoinDebounceMS = 60
	ctx := context.Background()
	posts := make(chan string, 8)
	patches := make(chan string, 8)
	b.customLarkAPI = func(_ context.Context, method, path string, p map[string]string, data map[string]any) (map[string]any, error) {
		if method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			return fixtureMessage(path, "oc_demo", ""), nil
		}

		switch method {
		case "POST":
			if strings.Contains(path, "/reactions") {
				t.Errorf("FORBIDDEN reactions API called: %s", path)
			}
			posts <- path
			return map[string]any{"message_id": "om_demo_card"}, nil
		case "PATCH":
			patches <- fmt.Sprint(data["content"])
		case "GET":
			if path == "/open-apis/im/v1/messages" {
				if p["container_id_type"] != "chat" || p["container_id"] != "oc_demo" || p["sort_type"] != "ByCreateTimeDesc" {
					t.Error(p)
				}
				return map[string]any{"items": []any{
					map[string]any{"msg_type": "system", "body": map[string]any{"content": "入群通知"}},
					map[string]any{"message_id": "om_before", "msg_type": "text", "sender": map[string]any{"sender_type": "user", "id": "demo-author"}, "create_time": "1704067200000", "body": map[string]any{"content": `{"text":"缓存加载失败"}`}},
				}}, nil
			}
			if strings.HasPrefix(path, "/open-apis/im/v1/chats/") && !strings.HasSuffix(path, "/members") {
				return map[string]any{"name": "排障群", "chat_mode": "group"}, nil
			}
		}
		return map[string]any{}, nil
	}

	if err := b.HandleBotAddedEvent(ctx, map[string]any{"chat_id": "oc_demo"}); err != nil {
		t.Fatal(err)
	}
	sendMention(t, b, "om_ask", "看下")
	ev := b.sender.(*fakeEventSender)
	waitUntil(t, func() bool {
		ev.mu.Lock()
		defer ev.mu.Unlock()
		return len(ev.events) == 1 && b.Status().ActiveRuns == 0
	})
	time.Sleep(90 * time.Millisecond)

	ev.mu.Lock()
	wantTime := time.UnixMilli(1704067200000).In(time.Local).Format("15:04")
	if len(ev.events) != 1 || !strings.HasPrefix(ev.events[0].Title, "[诊断助手触发]") ||
		!strings.Contains(ev.events[0].Body, "["+wantTime+"] demo-author (msg=om_before): 缓存加载失败") ||
		strings.Contains(ev.events[0].Body, "入群通知") {
		t.Fatalf("unexpected trigger events: %+v", ev.events)
	}
	ev.mu.Unlock()
	if n, _, _ := b.store.CountCases(); n != 0 || len(posts) != 0 {
		t.Fatalf("Entry B must create 0 cases and post 0 cards, got cases=%d posts=%d", n, len(posts))
	}

	// Main Agent decides to dispatch using the SAME message_id om_ask -> MUST NOT be deduped!
	skipEv := true
	disp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_demo",
		MessageID:        "om_ask",
		Text:             "缓存加载失败，请看下",
		SkipPersonaEvent: &skipEv,
	})
	if err != nil || !disp.Accepted || disp.Deduped {
		t.Fatalf("Main Agent dispatch after Entry B trigger failed: %+v err=%v", disp, err)
	}
	waitUntil(t, func() bool { return len(posts) == 1 })

	// Calling feishuoncall_dispatch a second time with om_ask IS deduped!
	dup, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_demo",
		MessageID:        "om_ask",
		Text:             "缓存加载失败，请看下",
		SkipPersonaEvent: &skipEv,
	})
	if err != nil || !dup.Deduped || dup.Accepted {
		t.Fatalf("second dispatch with same message_id must be deduped, got %+v err=%v", dup, err)
	}

	_, err = b.CompletePersonaInvestigation(ctx, disp.CaseID, completeInvestigationInput{
		RunID:         disp.RunID,
		ReplyMarkdown: fmt.Sprintf(`请补充日志或请求 ID。<ONCALL_META>{"run_id":%q,"kind":"diagnosis","tools":[{"name":"feishuoncall_complete","status":"ok"}]}</ONCALL_META>`, disp.RunID),
	})
	if err != nil {
		t.Fatal(err)
	}
	var kind string
	if err := b.store.db.QueryRow("SELECT json_extract(evidence_json,'$.kind') FROM oncall_evidence WHERE run_id=?", disp.RunID).Scan(&kind); err != nil || kind != "clarification" {
		t.Fatal(kind, err)
	}
	if card := <-patches; !strings.Contains(card, "待补充信息") || strings.Contains(card, "已首诊") {
		t.Fatal(card)
	}
}

func TestJoinOncallAndIncident(t *testing.T) {
	// 1. Ordinary group, even with an error in history -> welcome card, 0 cases, 0 Main Agent events.
	b := routingBot(t)
	b.cfg.JoinDebounceMS = 1
	sent := make(chan string, 2)
	b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, data map[string]any) (map[string]any, error) {
		if method == "POST" {
			sent <- fmt.Sprint(data["content"])
		}
		return map[string]any{"items": []any{map[string]any{"msg_type": "system", "body": map[string]any{"content": "邀请入群"}}, map[string]any{"msg_type": "text", "body": map[string]any{"content": "加载失败"}}}}, nil
	}
	if err := b.HandleBotAddedEvent(context.Background(), map[string]any{"chat_id": "oc_demo", "name": "demo"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return len(sent) > 0 && b.Status().ActiveRuns == 0 })
	if n, _, _ := b.store.CountCases(); n != 0 || !strings.Contains(<-sent, "已就位") {
		t.Fatal(n)
	}

	b2 := routingBot(t)
	b2.cfg.JoinDebounceMS = 1
	b2.cfg.IncidentGroupsJSON = `{"oc_example_alert":""}`
	var postCount atomic.Int32
	b2.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		if method == "POST" {
			postCount.Add(1)
		}
		if path == "/open-apis/im/v1/messages" {
			return map[string]any{"items": []any{
				map[string]any{"message_id": "om_err", "msg_type": "text", "sender": map[string]any{"sender_type": "user", "id": "ou_u1"}, "create_time": "1704067200000", "body": map[string]any{"content": `{"text":"线上接口 500 报错"}`}},
			}}, nil
		}
		return map[string]any{"name": "告警群", "chat_mode": "group"}, nil
	}
	if err := b2.HandleBotAddedEvent(context.Background(), map[string]any{"chat_id": "oc_example_alert", "name": "告警群"}); err != nil {
		t.Fatal(err)
	}
	ev2 := b2.sender.(*fakeEventSender)
	waitUntil(t, func() bool {
		ev2.mu.Lock()
		defer ev2.mu.Unlock()
		return len(ev2.events) == 1 && b2.Status().ActiveRuns == 0
	})
	if n, _, _ := b2.store.CountCases(); n != 0 || postCount.Load() != 0 {
		t.Fatalf("bot_added with problem must not preemptively create case/card: cases=%d posts=%d", n, postCount.Load())
	}
	ev2.mu.Lock()
	e := ev2.events[0]
	ev2.mu.Unlock()
	if !strings.HasPrefix(e.Title, "[诊断助手入群]") || !strings.HasPrefix(e.Key, "oncall-bot-added:oc_example_alert:") || !strings.Contains(e.Body, "trigger_source: incident_join") || !strings.Contains(e.Body, "线上接口 500 报错") {
		t.Fatalf("unexpected bot_added event: %+v", e)
	}
}

func TestDirectRunTimeoutAndRestart(t *testing.T) {
	for _, restart := range []bool{false, true} {
		b := routingBot(t)
		patches := make(chan string, 2)
		api := makeMockBotLarkAPI(nil)
		b.customLarkAPI = func(ctx context.Context, m, p string, q map[string]string, d map[string]any) (map[string]any, error) {
			if m == "PATCH" {
				patches <- fmt.Sprint(d["content"])
			}
			return api(ctx, m, p, q, d)
		}
		skipEv := true
		disp, err := b.DispatchExternalTrigger(context.Background(), oncallDispatchReq{
			ChatID: "oc_demo", MessageID: "om_demo", Text: "加载失败", SkipPersonaEvent: &skipEv,
		})
		if err != nil || !disp.Accepted {
			t.Fatalf("dispatch failed: %+v err=%v", disp, err)
		}
		runs, err := b.store.ListActiveInvestigatingCases()
		if err != nil || len(runs) != 1 {
			t.Fatal(err, runs)
		}
		r := runs[0]
		h := b.getProgressCard(r.CaseID, r.RunID)
		<-h.createDone
		if restart {
			h.stopHeartbeat()
			next := newFeishuBot(b.store, b.cfg, b.sender)
			next.customLarkAPI = b.customLarkAPI
			b = next
		}
		syncer := newProgressSyncer(b.cfg, b.store, b, b.sender)
		if restart {
			if err := syncer.pollOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			cur, err := b.store.GetRun(r.RunID)
			if err != nil || cur.Status != "running" || len(patches) != 0 {
				t.Fatal("restart closed a live external investigation", cur, err)
			}
		}
		syncer.nowFn = func() time.Time { return time.UnixMilli(r.RunStartedAt).Add(directRunTimeout) }
		for range 2 {
			if err := syncer.pollOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		run, err := b.store.GetRun(r.RunID)
		if err != nil || run.Status != "failed" || len(patches) != 1 || !strings.Contains(<-patches, "中断") {
			t.Fatal(run, err)
		}
	}
}

func TestDiagnosisWithoutToolSummary(t *testing.T) {
	repo := fmt.Sprintf(`"repo_versions":[{"repo":"demo","commit":"%s"}]`, strings.Repeat("a", 40))
	skill := fmt.Sprintf(`"skills":[{"name":"demo","sha256":"%s"}]`, strings.Repeat("b", 64))
	for _, tc := range []struct{ name, fields, want string }{
		{"repo", repo, "diagnosis"},
		{"skill", skill, "diagnosis"},
		{"both", repo + "," + skill, "diagnosis"},
		{"no evidence", `"kind":"diagnosis"`, "clarification"},
		{"invalid versions", `"repo_versions":[{"repo":"demo","commit":"HEAD"}],"skills":[{"name":"demo","sha256":"invalid"}]`, "clarification"},
		{"explicit", `"kind":"clarification",` + repo, "clarification"},
		{"need info", `"kind":"need_info",` + skill, "clarification"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, meta := parseAndStripOncallMeta(`<ONCALL_META>{"run_id":"run_demo","problem":"示例异常","recommended_action":"核对配置",` + tc.fields + `}</ONCALL_META>`)
			meta.normalizeRun("run_demo")
			if meta.Kind != tc.want || (tc.want == "diagnosis" && meta.RecommendedAction != "核对配置") {
				t.Fatalf("unexpected evidence: %+v", meta.runEvidence)
			}
		})
	}
}

func TestMentionHistoryOnlyDeliversNewMessages(t *testing.T) {
	b := routingBot(t)
	message := func(id, text, ts string) any {
		return map[string]any{"message_id": id, "create_time": ts, "msg_type": "text", "body": map[string]any{"content": fmt.Sprintf(`{"text":%q}`, text)}}
	}
	history := []any{message("om_first", "首次触发正文", "2000"), message("om_old", "旧线索", "1000")}
	api := b.customLarkAPI
	b.customLarkAPI = func(ctx context.Context, method, path string, params map[string]string, data map[string]any) (map[string]any, error) {
		if method == "GET" && path == "/open-apis/im/v1/messages" {
			return map[string]any{"items": history}, nil
		}
		return api(ctx, method, path, params, data)
	}
	ev := b.sender.(*fakeEventSender)
	sendMention(t, b, "om_first", "查一下")
	waitUntil(t, func() bool {
		ev.mu.Lock()
		defer ev.mu.Unlock()
		return len(ev.events) == 1 && b.Status().ActiveRuns == 0
	})
	history = append([]any{message("om_second", "二次触发正文", "4000"), message("om_new", "新线索", "3000"), message("om_tie", "同毫秒补充", "1000")}, history...)
	sendMention(t, b, "om_second", "再看看")
	waitUntil(t, func() bool {
		ev.mu.Lock()
		defer ev.mu.Unlock()
		return len(ev.events) == 2 && b.Status().ActiveRuns == 0
	})
	ev.mu.Lock()
	defer ev.mu.Unlock()
	first, second := ev.events[0].Body, ev.events[1].Body
	if !strings.Contains(first, "旧线索") || strings.Contains(first, "首次触发正文") {
		t.Fatal(first)
	}
	if strings.Contains(second, "旧线索") || strings.Contains(second, "首次触发正文") || strings.Contains(second, "二次触发正文") || !strings.Contains(second, "新线索") || !strings.Contains(second, "同毫秒补充") {
		t.Fatal(second)
	}
	// A different group or a native topic has its own first page.
	for _, scope := range [][2]string{{"oc_else", ""}, {"oc_demo", "omt_demo"}} {
		lines, _ := b.fetchRecentMessages(context.Background(), scope[0], scope[1], "om_second")
		if !strings.Contains(strings.Join(lines, " "), "旧线索") {
			t.Fatal("cursor leaked across scopes")
		}
	}
}

func TestEntryBSenderNameResolutionTTLCacheAndOwnerDetection(t *testing.T) {
	b := routingBot(t)
	b.cfg.OwnerOpenID = "ou_owner_open"
	b.cfg.OwnerNumericID = "900100200"
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	b.nowFn = func() time.Time { return now }

	var (
		mu             sync.Mutex
		memberCalls    int
		contactCalls   int
		contactTargets []string
	)
	b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		if method == "GET" && path == "/open-apis/im/v1/chats/oc_team/members" {
			memberCalls++
			return map[string]any{
				"has_more": false,
				"items": []any{
					map[string]any{"member_id": "ou_example_member_alice", "name": "张小华"},
					map[string]any{"member_id": "ou_owner_open", "name": "值班主人"},
				},
			}, nil
		}
		if method == "GET" && strings.HasPrefix(path, "/open-apis/contact/v3/users/") {
			contactCalls++
			oid := strings.TrimPrefix(path, "/open-apis/contact/v3/users/")
			contactTargets = append(contactTargets, oid)
			if oid == "ou_example_external_bob" {
				return map[string]any{"user": map[string]any{"name": "示例用户"}}, nil
			}
			return nil, fmt.Errorf("403 forbidden")
		}
		if method == "GET" && path == "/open-apis/im/v1/messages" {
			return map[string]any{"items": []any{
				map[string]any{
					"message_id": "om_prev", "msg_type": "text", "create_time": "1704067200000",
					"sender": map[string]any{"sender_type": "user", "id": "ou_example_member_alice"},
					"body":   map[string]any{"content": `{"text":"刚才接口超时了"}`},
				},
			}}, nil
		}
		return map[string]any{"name": "核心排障群", "chat_mode": "group"}, nil
	}

	ctx := context.Background()

	if err := b.HandleMessageEvent(ctx, map[string]any{
		"event": map[string]any{
			"sender": map[string]any{
				"sender_type": "user",
				"sender_id":   map[string]any{"open_id": "ou_owner_open", "user_id": "other"},
			},
			"message": map[string]any{
				"message_id": "om_owner_1", "chat_id": "oc_team", "chat_type": "group",
				"message_type": "text", "content": `{"text":"@_user_1 查一下"}`,
				"mentions": []any{map[string]any{"key": "@_user_1", "id": b.cfg.AppID, "name": b.cfg.BotName}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	ev := b.sender.(*fakeEventSender)
	waitUntil(t, func() bool {
		ev.mu.Lock()
		defer ev.mu.Unlock()
		return len(ev.events) == 1 && b.Status().ActiveRuns == 0
	})
	ev.mu.Lock()
	ownerEv := ev.events[0]
	ev.mu.Unlock()
	if !strings.Contains(ownerEv.Title, "值班主人 [主人]") || !strings.Contains(ownerEv.Body, "- is_owner: true") || !strings.Contains(ownerEv.Body, "- sender_name: 值班主人") {
		t.Fatalf("owner event mismatch: title=%q\n%s", ownerEv.Title, ownerEv.Body)
	}
	if !strings.Contains(ownerEv.Body, "张小华 (msg=om_prev): 刚才接口超时了") {
		t.Fatalf("expected cached member name in recent history, got:\n%s", ownerEv.Body)
	}

	// 2. Non-owner resolved via contact/v3/users fallback, cached for 30m.
	if name := b.resolveUserName(ctx, "oc_team", "ou_example_external_bob"); name != "示例用户" {
		t.Fatalf("expected contact fallback 示例用户, got %q", name)
	}
	if name := b.resolveUserName(ctx, "oc_team", "ou_example_external_bob"); name != "示例用户" {
		t.Fatalf("expected cached 示例用户, got %q", name)
	}
	// 3. Failing open_id degrades gracefully to open_id and hits negative cache (no repeated API calls).
	if name := b.resolveUserName(ctx, "oc_team", "ou_missing"); name != "ou_missing" {
		t.Fatalf("expected fallback to open_id, got %q", name)
	}
	if name := b.resolveUserName(ctx, "oc_team", "ou_missing"); name != "ou_missing" {
		t.Fatalf("expected negative-cached open_id, got %q", name)
	}
	mu.Lock()
	if memberCalls != 1 || contactCalls != 2 {
		t.Fatalf("expected memberCalls=1 contactCalls=2 (cached), got memberCalls=%d contactCalls=%d targets=%v", memberCalls, contactCalls, contactTargets)
	}
	mu.Unlock()

	// 4. Owner detection via owner_numeric_id (user_id)
	if err := b.HandleMessageEvent(ctx, map[string]any{
		"event": map[string]any{
			"sender": map[string]any{
				"sender_type": "user",
				"sender_id":   map[string]any{"open_id": "ou_example_member_alice", "user_id": "900100200"},
			},
			"message": map[string]any{
				"message_id": "om_owner_num", "chat_id": "oc_team", "chat_type": "group",
				"message_type": "text", "content": `{"text":"@_user_1 同步进度"}`,
				"mentions": []any{map[string]any{"key": "@_user_1", "id": b.cfg.AppID, "name": b.cfg.BotName}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		ev.mu.Lock()
		defer ev.mu.Unlock()
		return len(ev.events) == 2 && b.Status().ActiveRuns == 0
	})
	ev.mu.Lock()
	ownerNumEv := ev.events[1]
	ev.mu.Unlock()
	if !strings.Contains(ownerNumEv.Title, "[主人]") || !strings.Contains(ownerNumEv.Body, "- is_owner: true") {
		t.Fatalf("expected numeric id owner match, got title=%q\n%s", ownerNumEv.Title, ownerNumEv.Body)
	}
}

func TestFeishuOncallReplyGuardrailsAndIdempotency(t *testing.T) {
	dir := t.TempDir()
	a := newExtensionApp("诊断助手")
	a.disableConsumers = true

	var (
		mu      sync.Mutex
		sentReq []map[string]any
		msgSeq  int
	)
	a.customBotLarkAPI = func(_ context.Context, method, path string, _ map[string]string, data map[string]any) (map[string]any, error) {
		if method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			return fixtureMessage(path, "oc_ok", ""), nil
		}

		mu.Lock()
		defer mu.Unlock()
		if method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/chats/") {
			return map[string]any{"name": "测试群", "chat_mode": "group"}, nil
		}
		if method == "POST" {
			msgSeq++
			sentReq = append(sentReq, map[string]any{"path": path, "msg_type": data["msg_type"], "content": data["content"], "reply_in_thread": data["reply_in_thread"]})
			return map[string]any{"message_id": fmt.Sprintf("om_light_%d", msgSeq)}, nil
		}
		return map[string]any{}, nil
	}
	defer a.close()

	cfgJSON := fmt.Sprintf(`{"data_dir":%q,"blocked_chat_ids":"oc_blk","group_messages_only":true,"mention_watcher_enabled":false,"mention_policy_path":%q}`, dir, filepath.Join(dir, "policy.json"))
	if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(cfgJSON)}}, nil); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	// Seed one Case in oc_ok to test optional case_ref anchor
	existingCase, err := a.currentStore().CreateCase(createCaseInput{ChatID: "oc_ok", Title: "旧 Case"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Blocked chat rejected
	if _, err := a.mcpDo(ctx, wire.MCPToolDoParams{RequestID: "approved_20451",
		Contribution: "feishuoncall_reply",
		Args:         wire.MCPToolArguments(`{"chat_id":"oc_blk","text":"hello"}`),
	}); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("expected blocked chat rejected, got err=%v", err)
	}

	// 2. Cross-chat case_ref rejected
	if _, err := a.mcpDo(ctx, wire.MCPToolDoParams{RequestID: "approved_20781",
		Contribution: "feishuoncall_reply",
		Args:         wire.MCPToolArguments(`{"chat_id":"oc_other","text":"hello","case_ref":"#1"}`),
	}); err == nil || !strings.Contains(err.Error(), "does not belong") {
		t.Fatalf("expected cross-chat case_ref rejected, got err=%v", err)
	}

	// 3. markdown_card mode strips <ONCALL_META> & <at user_id="all">, degrades >2 tables to stay within card limits,
	//    links bot_messages anchor via case_ref WITHOUT creating any new Case or Run, and is idempotent by RequestID!
	threeTables := strings.Join([]string{
		"同步进展 <at user_id=\"all\">所有人</at> <ONCALL_META>{\"kind\":\"diagnosis\"}</ONCALL_META>",
		"",
		"| A | B |", "| --- | --- |", "| 1 | 2 |",
		"",
		"| C | D |", "| --- | --- |", "| 3 | 4 |",
		"",
		"| E | F |", "| --- | --- |", "| 5 | 6 |",
		"",
		"```go\nfmt.Println(1)",
	}, "\n")
	rawArgs, _ := json.Marshal(oncallReplyReq{
		ChatID:           "oc_ok",
		Text:             threeTables,
		ReplyToMessageID: "om_src_1",
		ReplyInThread:    true,
		Title:            "进展同步",
		CaseRef:          "#1",
	})
	res1, err := a.mcpDo(ctx, wire.MCPToolDoParams{
		Contribution: "feishuoncall_reply",
		RequestID:    "req_reply_idem_1",
		Args:         wire.MCPToolArguments(rawArgs),
	})
	if err != nil {
		t.Fatalf("feishuoncall_reply markdown_card failed: %v", err)
	}
	// Repeat with same RequestID -> idempotent (no second Feishu POST!)
	res2, err := a.mcpDo(ctx, wire.MCPToolDoParams{
		Contribution: "feishuoncall_reply",
		RequestID:    "req_reply_idem_1",
		Args:         wire.MCPToolArguments(rawArgs),
	})
	if err != nil || res2.Text != res1.Text {
		t.Fatalf("expected idempotent replay, got res2=%+v err=%v", res2, err)
	}

	// 4. text mode
	textRes, err := a.mcpDo(ctx, wire.MCPToolDoParams{RequestID: "approved_22531",
		Contribution: "feishuoncall_reply",
		Args:         wire.MCPToolArguments(`{"chat_id":"oc_ok","text":"收到，已发起定时巡检审批 <at user_id=\"all\">all</at>","format":"text"}`),
	})
	if err != nil || !strings.Contains(textRes.Text, `"format":"text"`) {
		t.Fatalf("feishuoncall_reply text mode failed: %+v err=%v", textRes, err)
	}

	mu.Lock()
	if len(sentReq) != 2 {
		t.Fatalf("expected exactly 2 outbound Feishu POSTs (idempotency enforced), got %d", len(sentReq))
	}
	cardContent := fmt.Sprint(sentReq[0]["content"])
	textContent := fmt.Sprint(sentReq[1]["content"])
	mu.Unlock()

	if strings.Contains(cardContent, "ONCALL_META") || strings.Contains(cardContent, `user_id=\"all\"`) || strings.Contains(cardContent, "feedback_up") {
		t.Fatalf("light card leaked forbidden content or Case buttons: %s", cardContent)
	}
	// Third table must be degraded to bullet list ("E: 5 ｜ F: 6") and unclosed fence closed.
	if !strings.Contains(cardContent, "E: 5 ｜ F: 6") || !strings.Contains(cardContent, "```") {
		t.Fatalf("guardCardMarkdown did not degrade 3rd table or close fence: %s", cardContent)
	}
	if strings.Contains(textContent, "all") {
		t.Fatalf("text mode leaked @all tag: %s", textContent)
	}

	// Verify 0 new cases, 0 runs, original case LastCardMessageID untouched, and bot_messages anchor recorded!
	totalCases, _, _ := a.currentStore().CountCases()
	runs, _ := a.currentStore().ListRuns("", 10)
	reloaded, _ := a.currentStore().GetCase(existingCase.ID)
	var anchoredCaseID string
	_ = a.currentStore().db.QueryRow("SELECT case_id FROM bot_messages WHERE message_id = 'om_light_1'").Scan(&anchoredCaseID)
	if totalCases != 1 || len(runs) != 0 || reloaded.LastCardMessageID != "" || anchoredCaseID != existingCase.ID {
		t.Fatalf("unexpected DB side effects: cases=%d runs=%d lastCard=%q anchored=%q", totalCases, len(runs), reloaded.LastCardMessageID, anchoredCaseID)
	}

	// Verify mcpDescribe for feishuoncall_reply
	desc, err := a.mcpDescribe(ctx, wire.MCPToolCallParams{
		Contribution: "feishuoncall_reply",
		Args:         wire.MCPToolArguments(`{"chat_id":"oc_ok","text":"同步结果","format":"text"}`),
	})
	if err != nil || !strings.Contains(desc.Summary, "format=text") || !strings.Contains(desc.Summary, "oc_ok") {
		t.Fatalf("unexpected feishuoncall_reply describe: %+v err=%v", desc, err)
	}

	// Verify attachment_paths reuse in DispatchExternalTrigger (allows valid attachments dir file, rejects outside path)
	attachDir := filepath.Join(dir, "attachments", "trigger_oc_ok_om_att_1")
	if err := os.MkdirAll(attachDir, 0o700); err != nil {
		t.Fatal(err)
	}
	validImg := filepath.Join(attachDir, "img_demo_1.png")
	if err := os.WriteFile(validImg, []byte("fake-png-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(dir, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	filtered := a.currentBot().filterValidAttachmentPaths([]string{validImg, outsideFile, "/etc/passwd"})
	if len(filtered) != 1 || filtered[0] != validImg {
		t.Fatalf("filterValidAttachmentPaths failed: got %v, want [%s]", filtered, validImg)
	}
}

func TestCrossAppIsOwnerResolutionAndUnionIDCache(t *testing.T) {
	ctx := context.Background()

	t.Run("event_union_id_zero_rpc_and_colleague_rejection", func(t *testing.T) {
		b := routingBot(t)
		b.cfg.OwnerOpenID = "ou_example_user_app_owner"
		b.cfg.OwnerUnionID = "on_demo_owner_union"
		b.cfg.BotOwnerOpenID = "ou_demo_peer_bot"
		b.cfg.OwnerNumericID = "1000000000000000001"
		b.peerBots = map[string]string{"ou_demo_peer_bot": "友军Bot"}

		var (
			mu           sync.Mutex
			contactCalls int
		)
		b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
			mu.Lock()
			defer mu.Unlock()
			if method == "GET" && path == "/open-apis/im/v1/chats/oc_cross/members" {
				return map[string]any{
					"has_more": false,
					"items": []any{
						map[string]any{"member_id": "ou_example_bot_app_owner", "name": "值班主人"},
						map[string]any{"member_id": "ou_example_bot_app_colleague", "name": "王五"},
					},
				}, nil
			}
			if method == "GET" && strings.HasPrefix(path, "/open-apis/contact/v3/users/") {
				contactCalls++
				return nil, fmt.Errorf("unexpected contact RPC")
			}
			if method == "GET" && path == "/open-apis/im/v1/messages" {
				return map[string]any{"items": []any{}}, nil
			}
			return map[string]any{"name": "跨应用群", "chat_mode": "group"}, nil
		}

		// 1. Nested sender.sender_id.union_id matches owner_union_id -> zero contact RPC, is_owner: true
		if err := b.HandleMessageEvent(ctx, map[string]any{
			"event": map[string]any{
				"sender": map[string]any{
					"sender_type": "user",
					"sender_id": map[string]any{
						"open_id":  "ou_example_bot_app_owner",
						"union_id": "on_demo_owner_union",
						"user_id":  "emp_other",
					},
				},
				"message": map[string]any{
					"message_id": "om_u_nested", "chat_id": "oc_cross", "chat_type": "group",
					"message_type": "text", "content": `{"text":"@_user_1 查日志"}`,
					"mentions": []any{map[string]any{"key": "@_user_1", "id": b.cfg.AppID, "name": b.cfg.BotName}},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		// 2. Flattened top-level sender_union_id matches owner_union_id -> zero contact RPC, is_owner: true
		if err := b.HandleMessageEvent(ctx, map[string]any{
			"sender_type":     "user",
			"sender_id":       "ou_example_bot_app_owner",
			"sender_union_id": "on_demo_owner_union",
			"message_id":      "om_u_flat",
			"chat_id":         "oc_cross",
			"chat_type":       "group",
			"message_type":    "text",
			"content":         `{"text":"@_user_1 再看一下"}`,
			"mentions":        []any{map[string]any{"key": "@_user_1", "id": b.cfg.AppID, "name": b.cfg.BotName}},
		}); err != nil {
			t.Fatal(err)
		}

		// 3. Colleague with different union_id in event -> zero contact RPC, is_owner: false
		if err := b.HandleMessageEvent(ctx, map[string]any{
			"event": map[string]any{
				"sender": map[string]any{
					"sender_type": "user",
					"sender_id": map[string]any{
						"open_id":  "ou_example_bot_app_colleague",
						"union_id": "on_demo_colleague_union",
					},
				},
				"message": map[string]any{
					"message_id": "om_u_colleague", "chat_id": "oc_cross", "chat_type": "group",
					"message_type": "text", "content": `{"text":"@_user_1 帮我看看"}`,
					"mentions": []any{map[string]any{"key": "@_user_1", "id": b.cfg.AppID, "name": b.cfg.BotName}},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		// 4. Peer bot sender MUST NEVER be treated as owner even if union_id/open_id collides
		if err := b.HandleMessageEvent(ctx, map[string]any{
			"event": map[string]any{
				"sender": map[string]any{
					"sender_type": "app",
					"sender_id": map[string]any{
						"open_id":  "ou_demo_peer_bot",
						"union_id": "on_demo_owner_union",
					},
				},
				"message": map[string]any{
					"message_id": "om_u_bot", "chat_id": "oc_cross", "chat_type": "group",
					"message_type": "text", "content": `{"text":"@_user_1 交接单 请核查"}`,
					"mentions": []any{map[string]any{"key": "@_user_1", "id": b.cfg.AppID, "name": b.cfg.BotName}},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		ev := b.sender.(*fakeEventSender)
		waitUntil(t, func() bool {
			ev.mu.Lock()
			defer ev.mu.Unlock()
			return len(ev.events) == 4 && b.Status().ActiveRuns == 0
		})
		ev.mu.Lock()
		evs := append([]wire.AssistantEventParams(nil), ev.events...)
		ev.mu.Unlock()

		for _, idx := range []int{0, 1} {
			if !strings.Contains(evs[idx].Title, "值班主人 [主人]") || !strings.Contains(evs[idx].Body, "- is_owner: true") {
				t.Fatalf("event %d expected is_owner=true: title=%q\n%s", idx, evs[idx].Title, evs[idx].Body)
			}
		}
		if strings.Contains(evs[2].Title, "[主人]") || !strings.Contains(evs[2].Body, "- is_owner: false") {
			t.Fatalf("colleague event must be is_owner=false: title=%q\n%s", evs[2].Title, evs[2].Body)
		}
		if strings.Contains(evs[3].Title, "[主人]") || !strings.Contains(evs[3].Body, "- is_owner: false") {
			t.Fatalf("bot sender must never be is_owner=true: title=%q\n%s", evs[3].Title, evs[3].Body)
		}
		mu.Lock()
		gotContactCalls := contactCalls
		mu.Unlock()
		if gotContactCalls != 0 {
			t.Fatalf("expected 0 contact/v3/users calls when union_id present or sender is bot, got %d", gotContactCalls)
		}
	})

	t.Run("flattened_event_fallback_contact_lookup_ttl_and_member_cache_upgrade", func(t *testing.T) {
		b := routingBot(t)
		b.cfg.OwnerOpenID = "ou_example_user_app_owner"
		b.cfg.OwnerUnionID = "on_demo_owner_union"
		now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

		var (
			mu            sync.Mutex
			memberCalls   int
			contactCalls  map[string]int
			failOwnerOnce bool
		)
		b.nowFn = func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		advanceNow := func(d time.Duration) {
			mu.Lock()
			now = now.Add(d)
			mu.Unlock()
		}
		contactCalls = map[string]int{}
		b.customLarkAPI = func(_ context.Context, method, path string, params map[string]string, _ map[string]any) (map[string]any, error) {
			mu.Lock()
			defer mu.Unlock()
			if method == "GET" && path == "/open-apis/im/v1/chats/oc_flat/members" {
				memberCalls++
				// Group members cache populates name ONLY (no union_id).
				return map[string]any{
					"has_more": false,
					"items": []any{
						map[string]any{"member_id": "ou_example_bot_owner_in_group", "name": "群内主人"},
						map[string]any{"member_id": "ou_example_bot_flaky_user", "name": "缓存同事"},
					},
				}, nil
			}
			if method == "GET" && strings.HasPrefix(path, "/open-apis/contact/v3/users/") {
				if params["user_id_type"] != "open_id" {
					return nil, fmt.Errorf("expected user_id_type=open_id, got %q", params["user_id_type"])
				}
				oid := strings.TrimPrefix(path, "/open-apis/contact/v3/users/")
				contactCalls[oid]++
				switch oid {
				case "ou_example_bot_owner_in_group":
					return map[string]any{"user": map[string]any{"open_id": oid, "name": "群内主人", "union_id": "on_demo_owner_union"}}, nil
				case "ou_example_bot_owner_external":
					return map[string]any{"user": map[string]any{"open_id": oid, "name": "外部主人", "union_id": "on_demo_owner_union"}}, nil
				case "ou_example_bot_colleague_ext":
					return map[string]any{"user": map[string]any{"open_id": oid, "name": "外部同事", "union_id": "on_demo_other_union"}}, nil
				case "ou_example_bot_flaky_user":
					if !failOwnerOnce {
						return nil, fmt.Errorf("403 contact denied")
					}
					return map[string]any{"user": map[string]any{"open_id": oid, "name": "缓存同事", "union_id": "on_demo_owner_union"}}, nil
				}
				return nil, fmt.Errorf("404 not found")
			}
			if method == "GET" && path == "/open-apis/im/v1/messages" {
				return map[string]any{"items": []any{}}, nil
			}
			return map[string]any{"name": "扁平事件群", "chat_mode": "group"}, nil
		}

		sendFlattened := func(msgID, senderOpenID string) wire.AssistantEventParams {
			ev := b.sender.(*fakeEventSender)
			ev.mu.Lock()
			before := len(ev.events)
			ev.mu.Unlock()
			if err := b.HandleMessageEvent(ctx, map[string]any{
				"sender_type":  "user",
				"sender_id":    senderOpenID,
				"message_id":   msgID,
				"chat_id":      "oc_flat",
				"chat_type":    "group",
				"message_type": "text",
				"content":      `{"text":"@_user_1 查一下"}`,
				"mentions":     []any{map[string]any{"key": "@_user_1", "id": b.cfg.AppID, "name": b.cfg.BotName}},
			}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, func() bool {
				ev.mu.Lock()
				defer ev.mu.Unlock()
				return len(ev.events) == before+1 && b.Status().ActiveRuns == 0
			})
			ev.mu.Lock()
			defer ev.mu.Unlock()
			return ev.events[before]
		}

		//    resolveUserUnionID MUST perform 1 contact lookup and identify is_owner=true.
		ev1 := sendFlattened("om_f1", "ou_example_bot_owner_in_group")
		if !strings.Contains(ev1.Title, "群内主人 [主人]") || !strings.Contains(ev1.Body, "- is_owner: true") {
			t.Fatalf("expected member-cached owner to resolve union_id: title=%q\n%s", ev1.Title, ev1.Body)
		}
		// 2. Second message within 30m TTL hits cache with ZERO additional contact RPCs.
		advanceNow(10 * time.Minute)
		ev2 := sendFlattened("om_f2", "ou_example_bot_owner_in_group")
		if !strings.Contains(ev2.Title, "群内主人 [主人]") || !strings.Contains(ev2.Body, "- is_owner: true") {
			t.Fatalf("expected cached owner on 2nd message: title=%q\n%s", ev2.Title, ev2.Body)
		}
		mu.Lock()
		if contactCalls["ou_example_bot_owner_in_group"] != 1 {
			t.Fatalf("expected exactly 1 contact call for ou_example_bot_owner_in_group within 30m, got %d", contactCalls["ou_example_bot_owner_in_group"])
		}
		mu.Unlock()

		// 3. Sender NOT in group member list: resolveUserName fetches contact/v3/users ONCE
		//    and populates BOTH name and union_id so resolveUserUnionID needs 0 extra RPCs!
		ev3 := sendFlattened("om_f3", "ou_example_bot_owner_external")
		if !strings.Contains(ev3.Title, "外部主人 [主人]") || !strings.Contains(ev3.Body, "- is_owner: true") {
			t.Fatalf("expected external owner resolved in 1 RPC: title=%q\n%s", ev3.Title, ev3.Body)
		}
		mu.Lock()
		if contactCalls["ou_example_bot_owner_external"] != 1 {
			t.Fatalf("expected exactly 1 contact call for ou_example_bot_owner_external (shared by name+union), got %d", contactCalls["ou_example_bot_owner_external"])
		}
		mu.Unlock()

		// 4. Colleague resolved via contact/v3/users with different union_id -> is_owner: false
		ev4 := sendFlattened("om_f4", "ou_example_bot_colleague_ext")
		if strings.Contains(ev4.Title, "[主人]") || !strings.Contains(ev4.Body, "- is_owner: false") || !strings.Contains(ev4.Body, "- sender_name: 外部同事") {
			t.Fatalf("expected colleague is_owner=false with name: title=%q\n%s", ev4.Title, ev4.Body)
		}

		// 5. Contact API failure -> negative-cached for union_id (2nd call 0 RPC),

		ev5 := sendFlattened("om_f5", "ou_example_bot_flaky_user")
		if strings.Contains(ev5.Title, "[主人]") || !strings.Contains(ev5.Body, "- is_owner: false") || !strings.Contains(ev5.Body, "- sender_name: 缓存同事") {
			t.Fatalf("expected graceful fallback preserving cached name: title=%q\n%s", ev5.Title, ev5.Body)
		}
		ev6 := sendFlattened("om_f6", "ou_example_bot_flaky_user")
		if !strings.Contains(ev6.Body, "- is_owner: false") || !strings.Contains(ev6.Body, "- sender_name: 缓存同事") {
			t.Fatalf("expected negative cache hit preserving name: %s", ev6.Body)
		}
		mu.Lock()
		if contactCalls["ou_example_bot_flaky_user"] != 1 {
			t.Fatalf("expected negative cache to block repeated RPC (want 1, got %d)", contactCalls["ou_example_bot_flaky_user"])
		}
		// Advance past 3m negative TTL and allow contact lookup to succeed.
		failOwnerOnce = true
		mu.Unlock()
		advanceNow(userNameNegCacheTTL + time.Second)
		ev7 := sendFlattened("om_f7", "ou_example_bot_flaky_user")
		if !strings.Contains(ev7.Title, "缓存同事 [主人]") || !strings.Contains(ev7.Body, "- is_owner: true") {
			t.Fatalf("expected retry after negative TTL expiry to succeed: title=%q\n%s", ev7.Title, ev7.Body)
		}
		mu.Lock()
		if contactCalls["ou_example_bot_flaky_user"] != 2 {
			t.Fatalf("expected 2 contact calls after negative TTL expiry, got %d", contactCalls["ou_example_bot_flaky_user"])
		}
		mu.Unlock()

		// 6. Advance past 30m positive TTL for ou_example_bot_owner_in_group -> re-queries cleanly.
		advanceNow(userNameCacheTTL + time.Second)
		ev8 := sendFlattened("om_f8", "ou_example_bot_owner_in_group")
		if !strings.Contains(ev8.Body, "- is_owner: true") {
			t.Fatalf("expected positive TTL refresh to remain is_owner=true: %s", ev8.Body)
		}
		mu.Lock()
		if contactCalls["ou_example_bot_owner_in_group"] != 2 || memberCalls < 1 {
			t.Fatalf("expected refresh after 30m TTL (contactCalls=%d, memberCalls=%d)", contactCalls["ou_example_bot_owner_in_group"], memberCalls)
		}
		mu.Unlock()
	})

	t.Run("bot_owner_open_id_and_empty_owner_union_id_zero_extra_rpc", func(t *testing.T) {
		b := routingBot(t)
		b.cfg.OwnerOpenID = "ou_example_user_app_owner"
		b.cfg.BotOwnerOpenID = "ou_example_bot_app_owner_only"
		b.cfg.OwnerUnionID = "" // Unset -> MUST NOT trigger any contact/v3/users call for colleagues

		var (
			mu           sync.Mutex
			contactCalls int
		)
		b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
			mu.Lock()
			defer mu.Unlock()
			if method == "GET" && path == "/open-apis/im/v1/chats/oc_bot_id/members" {
				return map[string]any{
					"has_more": false,
					"items": []any{
						map[string]any{"member_id": "ou_example_bot_app_owner_only", "name": "机器人侧主人"},
						map[string]any{"member_id": "ou_example_colleague_only", "name": "普通同事"},
					},
				}, nil
			}
			if method == "GET" && strings.HasPrefix(path, "/open-apis/contact/v3/users/") {
				contactCalls++
				return nil, fmt.Errorf("unexpected contact RPC when owner_union_id is empty")
			}
			if method == "GET" && path == "/open-apis/im/v1/messages" {
				return map[string]any{"items": []any{}}, nil
			}
			return map[string]any{"name": "零开销验证群", "chat_mode": "group"}, nil
		}

		// 1. bot_owner_open_id matches even though owner_open_id is different -> is_owner: true, 0 contact RPC
		if err := b.HandleMessageEvent(ctx, map[string]any{
			"sender_type":  "user",
			"sender_id":    "ou_example_bot_app_owner_only",
			"message_id":   "om_bo_1",
			"chat_id":      "oc_bot_id",
			"chat_type":    "group",
			"message_type": "text",
			"content":      `{"text":"@_user_1 检查状态"}`,
			"mentions":     []any{map[string]any{"key": "@_user_1", "id": b.cfg.AppID, "name": b.cfg.BotName}},
		}); err != nil {
			t.Fatal(err)
		}

		// 2. Normal colleague when owner_union_id is empty -> is_owner: false, 0 contact RPC
		if err := b.HandleMessageEvent(ctx, map[string]any{
			"sender_type":  "user",
			"sender_id":    "ou_example_colleague_only",
			"message_id":   "om_bo_2",
			"chat_id":      "oc_bot_id",
			"chat_type":    "group",
			"message_type": "text",
			"content":      `{"text":"@_user_1 帮我看看"}`,
			"mentions":     []any{map[string]any{"key": "@_user_1", "id": b.cfg.AppID, "name": b.cfg.BotName}},
		}); err != nil {
			t.Fatal(err)
		}

		ev := b.sender.(*fakeEventSender)
		waitUntil(t, func() bool {
			ev.mu.Lock()
			defer ev.mu.Unlock()
			return len(ev.events) == 2 && b.Status().ActiveRuns == 0
		})
		ev.mu.Lock()
		evs := append([]wire.AssistantEventParams(nil), ev.events...)
		ev.mu.Unlock()

		if !strings.Contains(evs[0].Title, "机器人侧主人 [主人]") || !strings.Contains(evs[0].Body, "- is_owner: true") {
			t.Fatalf("expected bot_owner_open_id match: title=%q\n%s", evs[0].Title, evs[0].Body)
		}
		if strings.Contains(evs[1].Title, "[主人]") || !strings.Contains(evs[1].Body, "- is_owner: false") {
			t.Fatalf("expected colleague is_owner=false: title=%q\n%s", evs[1].Title, evs[1].Body)
		}
		mu.Lock()
		gotContactCalls := contactCalls
		mu.Unlock()
		if gotContactCalls != 0 {
			t.Fatalf("expected 0 contact/v3/users calls when owner_union_id is empty, got %d", gotContactCalls)
		}
	})
}
