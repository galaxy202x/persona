package wa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/wa/spec"
	"github.com/nwverse/persona/sdk/go/ext"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

type fakeRPC struct {
	mu    sync.Mutex
	calls []fakeRPCCall
}

type fakeRPCCall struct {
	method string
	params json.RawMessage
}

func (f *fakeRPC) Call(_ context.Context, method string, params, _ any) error {
	raw, _ := json.Marshal(params)
	f.mu.Lock()
	f.calls = append(f.calls, fakeRPCCall{method: method, params: raw})
	f.mu.Unlock()
	return nil
}

func (f *fakeRPC) sentRecords() []agentSentRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []agentSentRecord
	for _, c := range f.calls {
		if c.method == "sent.record" {
			var r agentSentRecord
			if json.Unmarshal(c.params, &r) == nil {
				out = append(out, r)
			}
		}
	}
	return out
}

type fakeHubReq struct {
	Method  string
	Path    string
	Query   string
	Body    map[string]any
	Headers http.Header
}

type fakeHub struct {
	srv *httptest.Server

	mu                sync.Mutex
	reqs              []fakeHubReq
	nextSessionSeq    int
	startStatus       int
	startResp         map[string]any
	startLauncher     string
	modesErrStatus    int
	modesErrBody      map[string]any
	msgErrStatus      int
	msgErrBody        map[string]any
	stopStatus        int
	stopResp          map[string]any
	sessions          []hubSession
	itemsBySession    map[string][]hubTurnItem
	fullByItemID      map[string]hubTurnItem
	rawSessions       []json.RawMessage
	rawItemsBySession map[string][]json.RawMessage
	rawFullByItemID   map[string]json.RawMessage
	rawTodos          []json.RawMessage
	kbContextByChat   map[string]string
	reporters         []map[string]any
	todos             []map[string]any
	tasks             []map[string]any
	taskDetails       map[string]map[string]any
	taskMarker        bool
	taskDetailStatus  map[string]int
	assistantMain     string
	assistantMach     string
	onStart           func(body map[string]any) (int, map[string]any)
	onSessionStart    func(body map[string]any) (int, map[string]any)
}

func newFakeHub(t *testing.T) *fakeHub {
	t.Helper()
	fh := &fakeHub{
		itemsBySession:    map[string][]hubTurnItem{},
		fullByItemID:      map[string]hubTurnItem{},
		rawItemsBySession: map[string][]json.RawMessage{},
		rawFullByItemID:   map[string]json.RawMessage{},
		kbContextByChat:   map[string]string{},
		taskMarker:        true,
		taskDetails:       map[string]map[string]any{},
		taskDetailStatus:  map[string]int{},
	}
	fh.srv = httptest.NewServer(http.HandlerFunc(fh.handle))
	t.Cleanup(fh.srv.Close)
	return fh
}

func (fh *fakeHub) api() *hubAPI {
	return newHubAPI(fh.srv.URL, "test-token")
}

func (fh *fakeHub) handle(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	fh.mu.Lock()
	fh.reqs = append(fh.reqs, fakeHubReq{
		Method:  r.Method,
		Path:    r.URL.Path,
		Query:   r.URL.RawQuery,
		Body:    body,
		Headers: r.Header.Clone(),
	})
	fh.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
		fh.mu.Lock()
		onStart := fh.onStart
		startStatus := fh.startStatus
		startResp := fh.startResp
		startLauncher := fh.startLauncher
		fh.mu.Unlock()
		if onStart != nil {
			code, resp := onStart(body)
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		if startStatus != 0 {
			w.WriteHeader(startStatus)
			_ = json.NewEncoder(w).Encode(startResp)
			return
		}
		fh.mu.Lock()
		fh.nextSessionSeq++
		sid := fmt.Sprintf("sess_%d", fh.nextSessionSeq)
		mid := "mac-default"
		if m, _ := body["machine_id"].(string); m != "" {
			mid = m
		}
		launcher := startLauncher
		if launcher == "" {
			if l, _ := body["launcher"].(string); l != "" {
				launcher = l
			}
		}
		fh.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session": map[string]any{
				"machine_id": mid,
				"session_id": sid,
				"launcher":   launcher,
			},
		})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/modes"):
		fh.mu.Lock()
		code, resp := fh.modesErrStatus, fh.modesErrBody
		fh.mu.Unlock()
		if code != 0 {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
		fh.mu.Lock()
		code, resp := fh.msgErrStatus, fh.msgErrBody
		fh.mu.Unlock()
		if code != 0 {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
		fh.mu.Lock()
		code, resp := fh.stopStatus, fh.stopResp
		fh.mu.Unlock()
		if code != 0 {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"conversation": true, "tasks": []any{}})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/interrupt"):
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	case r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/rename") || strings.HasSuffix(r.URL.Path, "/unread-promote")):
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/assistant":
		fh.mu.Lock()
		mainID, mach := fh.assistantMain, fh.assistantMach
		fh.mu.Unlock()
		if mach == "" {
			mach = "mac-default"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"machine_id":      mach,
			"main":            mainID,
			"main_machine_id": mach,
		})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sessions":
		fh.mu.Lock()
		onSess := fh.onSessionStart
		fh.mu.Unlock()
		if onSess != nil {
			code, resp := onSess(body)
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		fh.mu.Lock()
		fh.nextSessionSeq++
		sid := fmt.Sprintf("direct_%d", fh.nextSessionSeq)
		mid, _ := body["machine_id"].(string)
		if mid == "" {
			mid = "mac-default"
		}
		launcher, _ := body["launcher"].(string)
		model, _ := body["model"].(string)
		effort, _ := body["effort"].(string)
		fh.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"machine_id": mid,
			"session_id": sid,
			"launcher":   launcher,
			"model":      model,
			"effort":     effort,
		})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions":
		fh.mu.Lock()
		rawSess := append([]json.RawMessage(nil), fh.rawSessions...)
		sessions := append([]hubSession(nil), fh.sessions...)
		fh.mu.Unlock()
		if len(rawSess) > 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{"sessions": rawSess})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": sessions})
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/full"):
		parts := strings.Split(r.URL.Path, "/")
		itemID := parts[len(parts)-2]
		fh.mu.Lock()
		rawFull, rawOK := fh.rawFullByItemID[itemID]
		full, ok := fh.fullByItemID[itemID]
		fh.mu.Unlock()
		if rawOK {
			_, _ = w.Write(rawFull)
			return
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "not found"})
			return
		}
		_ = json.NewEncoder(w).Encode(full)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
		parts := strings.Split(r.URL.Path, "/")
		sid := parts[len(parts)-2]
		fh.mu.Lock()
		rawItems, rawOK := fh.rawItemsBySession[sid]
		items := append([]hubTurnItem(nil), fh.itemsBySession[sid]...)
		fh.mu.Unlock()
		if rawOK {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": rawItems})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/kb/chats/") && strings.HasSuffix(r.URL.Path, "/context"):
		key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/kb/chats/"), "/context")
		fh.mu.Lock()
		summary, ok := fh.kbContextByChat[key]
		fh.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "not found"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"summary": summary})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/assistant/reporters":
		fh.mu.Lock()
		reps := append([]map[string]any(nil), fh.reporters...)
		fh.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"reporters": reps})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tasks":
		fh.mu.Lock()
		tasks := append([]map[string]any(nil), fh.tasks...)
		marker := fh.taskMarker
		fh.mu.Unlock()
		if marker {
			w.Header().Set(ext.TaskOwnerRowsHeader, "1")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tasks": tasks, "next_cursor": ""})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/tasks/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/tasks/")
		fh.mu.Lock()
		detail, hasDetail := fh.taskDetails[id]
		status := fh.taskDetailStatus[id]
		fh.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			if status == http.StatusNotFound {
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "task not found", "code": "task_not_found"})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "internal", "code": "internal_error"})
			}
			return
		}
		if !hasDetail {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "task not found", "code": "task_not_found"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"task": detail})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/todos":
		fh.mu.Lock()
		rawTodos := append([]json.RawMessage(nil), fh.rawTodos...)
		todos := append([]map[string]any(nil), fh.todos...)
		fh.mu.Unlock()
		if len(rawTodos) > 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{"todos": rawTodos})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"todos": todos})
	default:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "not found"})
	}
}

func (fh *fakeHub) countPath(method, suffix string) int {
	fh.mu.Lock()
	defer fh.mu.Unlock()
	n := 0
	for _, r := range fh.reqs {
		if r.Method == method && strings.HasSuffix(r.Path, suffix) {
			n++
		}
	}
	return n
}

func (fh *fakeHub) lastReq(method, suffix string) (fakeHubReq, bool) {
	fh.mu.Lock()
	defer fh.mu.Unlock()
	for i := len(fh.reqs) - 1; i >= 0; i-- {
		if fh.reqs[i].Method == method && strings.HasSuffix(fh.reqs[i].Path, suffix) {
			return fh.reqs[i], true
		}
	}
	return fakeHubReq{}, false
}

func setupAgentTest(t *testing.T, cfg Config, dataDir string) (*Conn, *fakeBackend, *fakeHub, *fakeRPC, *time.Time) {
	t.Helper()
	st, err := OpenStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	be := &fakeBackend{
		hasSession: true,
		connected:  true,
		account:    "Me (+12025550199)",
		jid:        "12025550199@s.whatsapp.net",
		lid:        "99990001@lid",
	}
	fh := newFakeHub(t)
	rpc := &fakeRPC{}
	hub := fh.api()
	conn := NewWithDepsHub(be, st, "", time.UTC, cfg, hub, rpc)
	conn.now = func() time.Time { return now }
	conn.selfJID = be.jid
	conn.selfLID = be.lid
	_ = st.PutLIDMapping(be.lid, be.jid)
	if dataDir != "" {
		conn.agent = newAgentRunner(conn, dataDir, hub, rpc)
	}
	conn.agent.since = now.Add(-time.Minute)
	conn.status = connector.Status{State: connector.StateOK, Account: be.account, Via: conn.viaLabel()}
	return conn, be, fh, rpc, &now
}

func deliverLive(conn *Conn, msg Message, chatHint Chat) {
	conn.callbacks().OnMessage(msg, chatHint, true)
	conn.agent.Wait()
}

func TestAgentDisabledByDefault(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Agent {
		t.Fatalf("expected DefaultConfig().Agent == false")
	}
	conn, be, fh, _, now := setupAgentTest(t, cfg, "")

	deliverLive(conn, Message{
		ChatJID:   "12025550101@s.whatsapp.net",
		ID:        "M1",
		SenderJID: conn.selfJID,
		Mine:      true,
		Type:      "TEXT",
		Text:      "/agent check build",
		At:        *now,
	}, Chat{Kind: "dm", Name: "Alice"})

	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 0 {
		t.Fatalf("agent must not start when disabled")
	}
	if len(be.sentTexts) != 0 {
		t.Fatalf("no reply expected when disabled: %+v", be.sentTexts)
	}
	if _, err := conn.Call(context.Background(), spec.AgentReplyTool, json.RawMessage(`{"request":"M1","text":"hi"}`)); err == nil {
		t.Fatalf("whatsapp_agent_reply must fail when agent is disabled")
	}
}

func TestAgentBasicTriggerQuoteReplyLoopGuardAndSelfChat(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Agent = true
	conn, be, fh, rpc, now := setupAgentTest(t, cfg, "")

	// 1. Trigger in Message yourself (sent using self LID JID -> canonicalized to self PN).
	deliverLive(conn, Message{
		ChatJID:   conn.selfLID,
		ID:        "SELF1",
		SenderJID: conn.selfLID,
		Mine:      true,
		Type:      "TEXT",
		Text:      "/agent summarize today's notes",
		At:        *now,
	}, Chat{Kind: "dm"})

	if got := fh.countPath(http.MethodPost, "/api/v1/assistant/conversations"); got != 1 {
		t.Fatalf("expected 1 started conversation, got %d", got)
	}
	req, _ := fh.lastReq(http.MethodPost, "/api/v1/assistant/conversations")
	if req.Body["purpose"] != hubAgentPurpose || req.Body["report_tasks"] != true {
		t.Fatalf("unexpected start payload: %+v", req.Body)
	}

	// 2. Interim reply (final: false) keeps run open, then final reply (final: true) closes it.
	if _, err := conn.Call(context.Background(), spec.AgentReplyTool, json.RawMessage(`{"request":"SELF1","text":"Working on it...","final":false}`)); err != nil {
		t.Fatalf("interim reply failed: %v", err)
	}
	if _, err := conn.Call(context.Background(), spec.AgentReplyTool, json.RawMessage(`{"request":"SELF1","text":"**Done**: all clear.\n\n🤖 AI 代答，仅供参考","final":true}`)); err != nil {
		t.Fatalf("final reply failed: %v", err)
	}

	if len(be.sentTexts) != 2 {
		t.Fatalf("expected 2 sent WhatsApp replies, got %d: %+v", len(be.sentTexts), be.sentTexts)
	}
	if be.sentTexts[1].replyTo != "SELF1" {
		t.Fatalf("expected reply to quote SELF1, got %q", be.sentTexts[1].replyTo)
	}
	if !strings.Contains(be.sentTexts[1].text, "*Done*: all clear.") {
		t.Fatalf("expected WhatsApp bold adaptation, got %q", be.sentTexts[1].text)
	}
	if strings.Count(be.sentTexts[1].text, defaultAgentReplySuffix) != 1 {
		t.Fatalf("expected single AI footer, got %q", be.sentTexts[1].text)
	}
	recs := rpc.sentRecords()
	if len(recs) != 2 || recs[1].Contribution != "whatsapp" || recs[1].Authored != "model" || recs[1].Setting != "agent" {
		t.Fatalf("unexpected sent.record calls: %+v", recs)
	}

	// 3. Echo of assistant's own reply (same sent ID AND/OR footer) must NEVER re-trigger!
	deliverLive(conn, Message{
		ChatJID:   conn.selfJID,
		ID:        be.sentTexts[1].id,
		SenderJID: conn.selfJID,
		Mine:      true,
		Type:      "TEXT",
		Text:      "/agent echoed with sent ID",
		At:        now.Add(2 * time.Second),
	}, Chat{Kind: "dm"})
	deliverLive(conn, Message{
		ChatJID:   conn.selfJID,
		ID:        "NEW_ECHO_WITH_FOOTER",
		SenderJID: conn.selfJID,
		Mine:      true,
		Type:      "TEXT",
		Text:      "/agent reply body\n\n🤖 AI 代答，仅供参考",
		At:        now.Add(3 * time.Second),
	}, Chat{Kind: "dm"})
	if got := fh.countPath(http.MethodPost, "/api/v1/assistant/conversations"); got != 1 {
		t.Fatalf("assistant reply echoed back triggered a loop: starts=%d", got)
	}

	// 4. Loop guard blocks replying with trigger prefix when footer is disabled (" ").
	conn.cfg.AgentReplySuffix = " "
	deliverLive(conn, Message{
		ChatJID:   conn.selfJID,
		ID:        "SELF2",
		SenderJID: conn.selfJID,
		Mine:      true,
		Type:      "TEXT",
		Text:      "/agent second task",
		At:        now.Add(5 * time.Second),
	}, Chat{Kind: "dm"})
	if _, err := conn.Call(context.Background(), spec.AgentReplyTool, json.RawMessage(`{"request":"SELF2","text":"/agent dangerous loop"}`)); !errors.Is(err, errReadsAsRequest) {
		t.Fatalf("expected errReadsAsRequest, got %v", err)
	}
}

func TestAgentPrefixesAliasesAndSelfMention(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Agent = true
	cfg.AgentPrefix = "/ask"
	cfg.AgentPrefixAliases = []string{">>"}
	conn, _, fh, _, now := setupAgentTest(t, cfg, "")

	// Custom symbol alias without space.
	deliverLive(conn, Message{
		ChatJID:   "12025550101@s.whatsapp.net",
		ID:        "P1",
		SenderJID: conn.selfJID,
		Mine:      true,
		Type:      "TEXT",
		Text:      ">>帮我查一下",
		At:        *now,
	}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 1 {
		t.Fatalf("expected symbol alias '>>' to trigger")
	}

	// Structured @self via WhatsApp protocol MentionedJID (using self LID!).
	evt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:     types.NewJID("120363000000001", ServerGroup),
				Sender:   types.NewJID("12025550199", ServerUser),
				IsFromMe: true,
				IsGroup:  true,
			},
			ID:        "MENTION_SELF_1",
			Timestamp: now.Add(time.Second),
		},
		Message: &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text: proto.String("@99990001 帮我总结一下群聊"),
				ContextInfo: &waE2E.ContextInfo{
					MentionedJID: []string{"99990001@lid"},
				},
			},
		},
	}
	ext := ExtractMessageEvent(evt, conn.selfJID, conn.selfLID, conn.store)
	if !ext.Message.MentionsSelf || len(ext.Message.SelfMentionTokens) != 1 {
		t.Fatalf("expected structured self mention via LID, got %+v", ext.Message)
	}
	deliverLive(conn, ext.Message, Chat{Kind: "group", Name: "Team"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 2 {
		t.Fatalf("expected structured @self to trigger")
	}

	// Plain text @99990001 without ContextInfo.MentionedJID must NOT trigger.
	deliverLive(conn, Message{
		ChatJID:   "120363000000001@g.us",
		ID:        "PLAIN_AT",
		SenderJID: conn.selfJID,
		Mine:      true,
		Type:      "TEXT",
		Text:      "@99990001 plain text mention",
		At:        now.Add(2 * time.Second),
	}, Chat{Kind: "group"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 2 {
		t.Fatalf("plain text @mention must not trigger")
	}
}

func TestAgentNonTriggerGuardsAndRestartDeduplication(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.Agent = true
	conn, _, fh, _, now := setupAgentTest(t, cfg, dir)

	// 1. Unauthorized sender.
	deliverLive(conn, Message{
		ChatJID:   "12025550101@s.whatsapp.net",
		ID:        "UNAUTH1",
		SenderJID: "12025550101@s.whatsapp.net",
		Mine:      false,
		Type:      "TEXT",
		Text:      "/agent run rm",
		At:        *now,
	}, Chat{Kind: "dm"})

	// 2. History sync (isLive == false).
	conn.callbacks().OnMessage(Message{
		ChatJID:   "12025550101@s.whatsapp.net",
		ID:        "HIST1",
		SenderJID: conn.selfJID,
		Mine:      true,
		Type:      "TEXT",
		Text:      "/agent from history sync",
		At:        *now,
	}, Chat{Kind: "dm"}, false)
	conn.agent.Wait()

	// 3. Edited message.
	deliverLive(conn, Message{
		ChatJID:   "12025550101@s.whatsapp.net",
		ID:        "EDIT1",
		SenderJID: conn.selfJID,
		Mine:      true,
		Edited:    true,
		Type:      "TEXT",
		Text:      "/agent edited into trigger",
		At:        *now,
	}, Chat{Kind: "dm"})

	// 4. View-once message via ExtractMessageEvent must NOT trigger.
	voEvt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:     types.NewJID("12025550101", ServerUser),
				Sender:   types.NewJID("12025550199", ServerUser),
				IsFromMe: true,
			},
			ID:        "VO1",
			Timestamp: *now,
		},
		Message: &waE2E.Message{
			ViewOnceMessageV2: &waE2E.FutureProofMessage{
				Message: &waE2E.Message{Conversation: proto.String("/agent view once task")},
			},
		},
	}
	voExt := ExtractMessageEvent(voEvt, conn.selfJID, conn.selfLID, conn.store)
	if !voExt.Message.ViewOnce {
		t.Fatalf("expected ViewOnce=true")
	}
	deliverLive(conn, voExt.Message, Chat{Kind: "dm"})

	// 5. Stale message (older than since / >10 minutes old).
	deliverLive(conn, Message{
		ChatJID:   "12025550101@s.whatsapp.net",
		ID:        "OLD1",
		SenderJID: conn.selfJID,
		Mine:      true,
		Type:      "TEXT",
		Text:      "/agent stale message",
		At:        now.Add(-15 * time.Minute),
	}, Chat{Kind: "dm"})

	if got := fh.countPath(http.MethodPost, "/api/v1/assistant/conversations"); got != 0 {
		t.Fatalf("none of the blocked cases should trigger, got %d starts", got)
	}

	// 6. Trigger a valid message, then restart Conn with same dataDir and verify no duplicate processing.
	deliverLive(conn, Message{
		ChatJID:   "12025550101@s.whatsapp.net",
		ID:        "VALID1",
		SenderJID: conn.selfJID,
		Mine:      true,
		Type:      "TEXT",
		Text:      "/agent valid task",
		At:        *now,
	}, Chat{Kind: "dm"})
	if got := fh.countPath(http.MethodPost, "/api/v1/assistant/conversations"); got != 1 {
		t.Fatalf("expected 1 start, got %d", got)
	}
	_, _ = conn.Call(context.Background(), spec.AgentReplyTool, json.RawMessage(`{"request":"VALID1","text":"answer"}`))

	// Simulate extension restart using the same persisted dataDir.
	conn2, _, fh2, _, now2 := setupAgentTest(t, cfg, dir)
	*now2 = *now
	conn2.agent.since = now.Add(-time.Minute)
	deliverLive(conn2, Message{
		ChatJID:   "12025550101@s.whatsapp.net",
		ID:        "VALID1",
		SenderJID: conn2.selfJID,
		Mine:      true,
		Type:      "TEXT",
		Text:      "/agent valid task",
		At:        *now,
	}, Chat{Kind: "dm"})
	if got := fh2.countPath(http.MethodPost, "/api/v1/assistant/conversations"); got != 0 {
		t.Fatalf("restart must not re-process VALID1, got %d starts", got)
	}
}

func TestAgentMessagesDoNotEnterInbox(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Agent = true
	conn, _, _, _, now := setupAgentTest(t, cfg, "")

	// Message yourself /agent must not enter inbox.
	deliverLive(conn, Message{
		ChatJID:   conn.selfJID,
		ID:        "SELF_INBOX",
		SenderJID: conn.selfJID,
		Mine:      true,
		Type:      "TEXT",
		Text:      "/agent note something",
		At:        *now,
	}, Chat{Kind: "dm"})

	// Normal unread DM from Alice still enters inbox.
	deliverLive(conn, Message{
		ChatJID:    "12025550101@s.whatsapp.net",
		ID:         "ALICE_DM",
		SenderJID:  "12025550101@s.whatsapp.net",
		SenderName: "Alice",
		Mine:       false,
		Type:       "TEXT",
		Text:       "Are we meeting at 3pm?",
		At:         *now,
	}, Chat{Kind: "dm", Name: "Alice"})

	things, err := conn.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(things) != 1 || things[0].Thread != "12025550101@s.whatsapp.net" {
		t.Fatalf("expected only Alice's normal DM in inbox, got %+v", things)
	}
}

func TestAgentContinuationAndResumeGate(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Agent = true
	cfg.AgentContinue = agentContinueChat
	cfg.AgentContinueHours = 4
	conn, be, fh, _, now := setupAgentTest(t, cfg, "")

	chat := "12025550101@s.whatsapp.net"
	// Turn 1 starts sess_1.
	deliverLive(conn, Message{ChatJID: chat, ID: "C1", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/agent first", At: *now}, Chat{Kind: "dm"})
	_, _ = conn.Call(context.Background(), spec.AgentReplyTool, json.RawMessage(`{"request":"C1","text":"reply1"}`))
	reply1ID := be.sentTexts[0].id

	// Turn 2 within 4h continues sess_1.
	*now = now.Add(2 * time.Hour)
	deliverLive(conn, Message{ChatJID: chat, ID: "C2", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/agent second", At: *now}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/sess_1/messages") != 1 {
		t.Fatalf("expected C2 to continue sess_1")
	}
	_, _ = conn.Call(context.Background(), spec.AgentReplyTool, json.RawMessage(`{"request":"C2","text":"reply2"}`))

	// Turn 3 after 5h (>4h window) without quoting starts sess_2.
	*now = now.Add(5 * time.Hour)
	deliverLive(conn, Message{ChatJID: chat, ID: "C3", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/agent third", At: *now}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 2 {
		t.Fatalf("expected C3 after window to open new conversation")
	}
	_, _ = conn.Call(context.Background(), spec.AgentReplyTool, json.RawMessage(`{"request":"C3","text":"reply3"}`))

	// Turn 4 explicitly quoting reply1ID resumes sess_1 even after window!
	*now = now.Add(10 * time.Minute)
	deliverLive(conn, Message{ChatJID: chat, ID: "C4", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/agent follow up C1", ReplyToID: reply1ID, At: *now}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/sess_1/messages") != 2 {
		t.Fatalf("expected quoting reply1ID to continue sess_1")
	}
	_, _ = conn.Call(context.Background(), spec.AgentReplyTool, json.RawMessage(`{"request":"C4","text":"reply4"}`))

	// Enable experimental resume gate with context token limit -> forces new session with restart note.
	conn.cfg.AgentContinueGate = true
	conn.cfg.AgentContinueMaxTokens = 100000
	fh.mu.Lock()
	fh.rawSessions = []json.RawMessage{
		json.RawMessage(`{"machine_id":"mac-default","session_id":"sess_1","status":"done","state":"unread","context_tokens":120000,"context_window":200000}`),
	}
	fh.mu.Unlock()
	*now = now.Add(10 * time.Minute)
	deliverLive(conn, Message{ChatJID: chat, ID: "C5", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/agent gated", ReplyToID: reply1ID, At: *now}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 3 {
		t.Fatalf("expected resume gate over token limit to open fresh conversation")
	}
	req, _ := fh.lastReq(http.MethodPost, "/api/v1/assistant/conversations")
	if prompt, _ := req.Body["prompt"].(string); !strings.Contains(prompt, "新开了一段") {
		t.Fatalf("expected restart note in gated prompt, got %q", prompt)
	}
}

func TestAgentStopCommandAndAppSync(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Agent = true
	conn, be, fh, _, now := setupAgentTest(t, cfg, "")

	chat := "12025550101@s.whatsapp.net"
	deliverLive(conn, Message{ChatJID: chat, ID: "S1", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/agent long task", At: *now}, Chat{Kind: "dm"})

	// Someone else's /stop is ignored.
	deliverLive(conn, Message{ChatJID: chat, ID: "OTHER_STOP", SenderJID: chat, Mine: false, Type: "TEXT", Text: "/stop", ReplyToID: "S1", At: now.Add(time.Second)}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/stop") != 0 {
		t.Fatalf("other sender's /stop must be ignored")
	}

	// Owner's /停止 quoting S1 stops the conversation and replies with summary.
	deliverLive(conn, Message{ChatJID: chat, ID: "MY_STOP", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/停止！", ReplyToID: "S1", At: now.Add(2 * time.Second)}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations/sess_1/stop") != 1 {
		t.Fatalf("expected hub stop call")
	}
	if len(be.sentTexts) != 1 || be.sentTexts[0].replyTo != "MY_STOP" || !strings.Contains(be.sentTexts[0].text, "已停止") {
		t.Fatalf("expected quoted stop confirmation, got %+v", be.sentTexts)
	}

	// App-side stop detection via sweep (in a separate chat so it starts sess_2).
	chat2 := "12025550102@s.whatsapp.net"
	deliverLive(conn, Message{ChatJID: chat2, ID: "S2", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/agent another task", At: now.Add(10 * time.Second)}, Chat{Kind: "dm"})
	stoppedAt := now.Add(15 * time.Second)
	fh.mu.Lock()
	fh.reporters = []map[string]any{{"session_id": "sess_2", "stopped_at": stoppedAt.Format(time.RFC3339), "stopped_by": "app"}}
	fh.mu.Unlock()
	conn.agent.sweep(context.Background(), now.Add(20*time.Second))
	if len(be.sentTexts) != 2 || !strings.Contains(be.sentTexts[1].text, "已在助手端停止") {
		t.Fatalf("expected app-side stop notice, got %+v", be.sentTexts)
	}
}

func TestAgentLauncherMachinePickAndPermissionMode(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Agent = true
	cfg.AgentLauncher = "claude"
	cfg.AgentMachine = "mac-home"
	cfg.AgentLaunchers = []string{"codex", "claude"}
	cfg.AgentMachines = []string{"mac-work", "mac-home"}
	cfg.AgentPermissionMode = agentPermissionBypass
	conn, be, fh, _, now := setupAgentTest(t, cfg, "")
	fh.startLauncher = "claude" // simulate hub falling back when requested launcher missing on machine

	chat := "12025550101@s.whatsapp.net"
	deliverLive(conn, Message{
		ChatJID:   chat,
		ID:        "PK1",
		SenderJID: conn.selfJID,
		Mine:      true,
		Type:      "TEXT",
		Text:      "/agent mac-work codex: fix the test",
		At:        *now,
	}, Chat{Kind: "dm"})

	req, ok := fh.lastReq(http.MethodPost, "/api/v1/assistant/conversations")
	if !ok {
		t.Fatal("missing start request")
	}
	if req.Body["machine_id"] != "mac-work" || req.Body["launcher"] != "codex" || req.Body["permission_mode"] != agentPermissionBypass {
		t.Fatalf("unexpected start pick/mode: %+v", req.Body)
	}
	// Hub returned "claude" instead of requested "codex" -> notice posted.
	if len(be.sentTexts) != 1 || !strings.Contains(be.sentTexts[0].text, "没有用上启动器「codex」") {
		t.Fatalf("expected launcher fallback notice, got %+v", be.sentTexts)
	}

	// Follow-up in same chat sets permission_mode via POST /modes; 403 permission_mode_refused (reason not_opened) triggers replacement.
	fh.mu.Lock()
	fh.modesErrStatus = http.StatusForbidden
	fh.modesErrBody = map[string]any{"code": "permission_mode_refused", "reason": "not_opened", "error": "not opened by extension"}
	fh.mu.Unlock()
	*now = now.Add(time.Minute)
	deliverLive(conn, Message{ChatJID: chat, ID: "PK2", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/agent follow up", At: *now}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/modes") != 1 {
		t.Fatalf("expected POST /modes on continuation")
	}
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 2 {
		t.Fatalf("expected replacement conversation after 403 not_opened")
	}
}

func TestAgentLiveProgressEditAndFallback(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Agent = true
	cfg.AgentLiveProgress = agentLiveProgressDirect
	conn, be, fh, _, now := setupAgentTest(t, cfg, "")

	chat := "12025550101@s.whatsapp.net"
	deliverLive(conn, Message{ChatJID: chat, ID: "LP1", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/agent analyze repo", At: *now}, Chat{Kind: "dm"})

	fh.mu.Lock()
	fh.rawSessions = []json.RawMessage{
		json.RawMessage(`{"machine_id":"mac-default","session_id":"sess_1","status":"working","state":"working"}`),
	}
	fh.mu.Unlock()

	// After 15s -> posts initial live progress bubble.
	conn.agent.sweep(context.Background(), now.Add(15*time.Second))
	if len(be.sentTexts) != 1 || !strings.Contains(be.sentTexts[0].text, "正在处理") {
		t.Fatalf("expected live progress bubble, got %+v", be.sentTexts)
	}
	liveID := be.sentTexts[0].id

	// After 70s -> edits same message in place with updated elapsed minute.
	conn.agent.sweep(context.Background(), now.Add(70*time.Second))
	if len(be.sentEdits) != 1 || be.sentEdits[0].id != liveID || !strings.Contains(be.sentEdits[0].text, "已用时 1 分钟") {
		t.Fatalf("expected in-place live progress edit, got %+v", be.sentEdits)
	}

	// Final answer edits the live progress message in place instead of posting a second bubble!
	if _, err := conn.Call(context.Background(), spec.AgentReplyTool, json.RawMessage(`{"request":"LP1","text":"Final report ready."}`)); err != nil {
		t.Fatalf("final reply failed: %v", err)
	}
	if len(be.sentTexts) != 1 || len(be.sentEdits) != 2 || be.sentEdits[1].id != liveID || !strings.Contains(be.sentEdits[1].text, "Final report ready.") {
		t.Fatalf("expected final answer to replace progress message via edit; sent=%+v edits=%+v", be.sentTexts, be.sentEdits)
	}

	// Deterministic edit failure (e.g. expired edit window) falls back cleanly to a fresh quoted reply.
	chat2 := "12025550102@s.whatsapp.net"
	deliverLive(conn, Message{ChatJID: chat2, ID: "LP2", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/agent fallback edit", At: now.Add(2 * time.Minute)}, Chat{Kind: "dm"})
	fh.mu.Lock()
	fh.rawSessions = append(fh.rawSessions,
		json.RawMessage(`{"machine_id":"mac-default","session_id":"sess_2","status":"working","state":"working"}`),
	)
	fh.mu.Unlock()
	conn.agent.sweep(context.Background(), now.Add(2*time.Minute+15*time.Second))
	be.mu.Lock()
	be.editErr = errors.New("message edit window expired")
	be.mu.Unlock()
	if _, err := conn.Call(context.Background(), spec.AgentReplyTool, json.RawMessage(`{"request":"LP2","text":"Fallback quoted reply."}`)); err != nil {
		t.Fatalf("fallback reply failed: %v", err)
	}
	if len(be.sentTexts) != 3 || be.sentTexts[2].replyTo != "LP2" || !strings.Contains(be.sentTexts[2].text, "Fallback quoted reply.") {
		t.Fatalf("expected fallback quoted reply after expired edit, got %+v", be.sentTexts)
	}
}

func TestAgentLongReplyChunkingSweepFullAndVisibleErrors(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Agent = true
	conn, be, fh, _, now := setupAgentTest(t, cfg, "")

	// 1. Long reply (>4096 runes) splits cleanly across multiple quoted chunks with footer on each.
	longText := "```go\n" + strings.Repeat("fmt.Println(\"hello world line\")\n", 180) + "```"
	chunks := splitWhatsAppReply(longText, defaultAgentReplySuffix, whatsappAgentChunkRunes)
	if len(chunks) < 2 {
		t.Fatalf("expected multi-chunk split, got %d chunks", len(chunks))
	}
	for i, ch := range chunks {
		if len([]rune(ch)) > whatsappMaxRunes {
			t.Fatalf("chunk %d exceeds WhatsApp limit: %d runes", i, len([]rune(ch)))
		}
		if !strings.HasSuffix(ch, defaultAgentReplySuffix) {
			t.Fatalf("chunk %d missing AI footer", i)
		}
		if strings.Count(ch, "```")%2 != 0 {
			t.Fatalf("chunk %d has unbalanced code fences:\n%s", i, ch)
		}
	}

	// 2. Sweep fallback fetches full truncated item via /items/{id}/full and posts quoted answer.
	chat := "12025550101@s.whatsapp.net"
	deliverLive(conn, Message{ChatJID: chat, ID: "SW1", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/agent sweep me", At: *now}, Chat{Kind: "dm"})
	const fullSweepText = "Complete full answer from sweep."
	fh.mu.Lock()
	fh.rawSessions = []json.RawMessage{
		json.RawMessage(`{"machine_id":"mac-default","session_id":"sess_1","status":"done","state":"unread","rev":2}`),
	}
	fh.rawItemsBySession["sess_1"] = []json.RawMessage{
		json.RawMessage(`{"id":"u1","seq":1,"role":"user","kind":"text","text":"... request 填 SW1 ..."}`),
		json.RawMessage(fmt.Sprintf(`{"id":"a1","seq":2,"role":"assistant","kind":"text","text":"preview...","full_size":%d}`, len(fullSweepText))),
	}
	fh.rawFullByItemID["a1"] = json.RawMessage(fmt.Sprintf(`{"id":"a1","seq":2,"role":"assistant","kind":"text","text":%q,"full_size":0}`, fullSweepText))
	fh.mu.Unlock()
	conn.agent.sweep(context.Background(), now.Add(40*time.Second))
	if len(be.sentTexts) != 1 || !strings.Contains(be.sentTexts[0].text, fullSweepText) {
		t.Fatalf("expected sweep full answer, got %+v", be.sentTexts)
	}

	// 3. Hub start refusal with real server code (launcher_missing) posts specific Chinese guidance (never silent).
	chat2 := "12025550102@s.whatsapp.net"
	fh.mu.Lock()
	fh.startStatus = http.StatusConflict
	fh.startResp = map[string]any{
		"code":                "launcher_missing",
		"launcher":            "missing-cli",
		"available_launchers": []string{"claude", "codex"},
		"error":               "launcher not found",
	}
	fh.mu.Unlock()
	deliverLive(conn, Message{ChatJID: chat2, ID: "ERR1", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/agent fail visibly", At: now.Add(50 * time.Second)}, Chat{Kind: "dm"})
	if len(be.sentTexts) != 2 || be.sentTexts[1].replyTo != "ERR1" ||
		!strings.Contains(be.sentTexts[1].text, "指定的启动器「missing-cli」不存在或当前不可用") ||
		!strings.Contains(be.sentTexts[1].text, "claude、codex") {
		t.Fatalf("expected visible launcher_missing error reply, got %+v", be.sentTexts)
	}

	// 4. WhatsApp send failure on initial delivery is retried by sweep (never silently dropped).
	be.mu.Lock()
	be.sendErr = errors.New("temporary network glitch")
	be.mu.Unlock()
	deliverLive(conn, Message{ChatJID: chat2, ID: "ERR2", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/agent fail send then recover", At: now.Add(30 * time.Second)}, Chat{Kind: "dm"})
	if len(be.sentTexts) != 2 {
		t.Fatalf("send should have failed initially, got %+v", be.sentTexts)
	}
	be.mu.Lock()
	be.sendErr = nil
	be.mu.Unlock()
	// Advance past initial 30s backoff and sweep -> queued failure notice is delivered!
	conn.agent.sweep(context.Background(), now.Add(90*time.Second))
	if len(be.sentTexts) != 3 || be.sentTexts[2].replyTo != "ERR2" {
		t.Fatalf("expected retried visible error reply after send recovery, got %+v", be.sentTexts)
	}
}

func TestAgentSettingsValidation(t *testing.T) {
	good := json.RawMessage(`{"agent":true,"agent_prefix":"/agent","agent_prefix_aliases":[">>"],"agent_launchers":["codex"],"agent_machines":["mac-1"],"agent_permission_mode":"bypassPermissions","agent_continue":"chat","agent_continue_hours":6}`)
	if err := ValidateConfigJSON(good); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	badCases := []struct {
		name string
		raw  string
	}{
		{"reserved stop prefix", `{"agent_prefix":"/stop"}`},
		{"at-sign prefix", `{"agent_prefix":"@agent"}`},
		{"overlapping alias", `{"agent_prefix":"/ai","agent_prefix_aliases":[">>","/ai"]}`},
		{"launcher equals machine", `{"agent_launchers":["box"],"agent_machines":["box"]}`},
		{"invalid permission mode", `{"agent_permission_mode":"root"}`},
		{"invalid continue hours", `{"agent_continue_hours":99}`},
		{"suffix conflicts with prefix", `{"agent_prefix":">>","agent_reply_suffix":">> AI"}`},
	}
	for _, tc := range badCases {
		if err := ValidateConfigJSON(json.RawMessage(tc.raw)); err == nil {
			t.Errorf("%s: expected validation error, got nil", tc.name)
		}
	}
}

func TestAgentDisappearingMessagesWorkAndCarryExpiration(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Agent = true
	conn, be, fh, _, now := setupAgentTest(t, cfg, "")

	const chatTTL uint32 = 86400 // 24h disappearing chat

	// 1. Live disappearing message (EphemeralMessage wrapper + ContextInfo.Expiration) triggers /agent normally.
	ephEvt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:     types.NewJID("12025550101", ServerUser),
				Sender:   types.NewJID("12025550199", ServerUser),
				IsFromMe: true,
			},
			ID:        "EPH1",
			Timestamp: *now,
		},
		Message: &waE2E.Message{
			EphemeralMessage: &waE2E.FutureProofMessage{
				Message: &waE2E.Message{
					ExtendedTextMessage: &waE2E.ExtendedTextMessage{
						Text: proto.String("/agent check disappearing chat"),
						ContextInfo: &waE2E.ContextInfo{
							Expiration: proto.Uint32(chatTTL),
						},
					},
				},
			},
		},
	}
	ext := ExtractMessageEvent(ephEvt, conn.selfJID, conn.selfLID, conn.store)
	if ext.Kind != "message" || ext.Message.EphemeralExpiration != chatTTL {
		t.Fatalf("expected extracted disappearing message with expiration %d, got %+v", chatTTL, ext)
	}
	deliverLive(conn, ext.Message, Chat{Kind: "dm", Name: "Alice"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 1 {
		t.Fatalf("live disappearing message must trigger /agent")
	}

	// 2. Reply quotes EPH1 and carries the exact same disappearing expiration timer.
	if _, err := conn.Call(context.Background(), spec.AgentReplyTool, json.RawMessage(`{"request":"EPH1","text":"Done in disappearing chat."}`)); err != nil {
		t.Fatalf("reply to disappearing message failed: %v", err)
	}
	if len(be.sentTexts) != 1 || be.sentTexts[0].replyTo != "EPH1" || be.sentTexts[0].ephemeralExpiration != chatTTL {
		t.Fatalf("expected reply to quote EPH1 with expiration=%d, got %+v", chatTTL, be.sentTexts)
	}
	replyID := be.sentTexts[0].id

	// Verify wire protobuf builder sets ContextInfo.Expiration for disappearing quoted replies.
	wireMsg := buildSendTextMessage("12025550101@s.whatsapp.net", conn.selfJID, "hello", &ext.Message)
	if wireMsg.GetExtendedTextMessage().GetContextInfo().GetExpiration() != chatTTL {
		t.Fatalf("wire protobuf missing disappearing expiration=%d: %+v", chatTTL, wireMsg)
	}

	// 3. Quoting the reply in the disappearing chat continues the same session.
	followEvt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:     types.NewJID("12025550101", ServerUser),
				Sender:   types.NewJID("12025550199", ServerUser),
				IsFromMe: true,
			},
			ID:        "EPH2",
			Timestamp: now.Add(time.Minute),
		},
		Message: &waE2E.Message{
			EphemeralMessage: &waE2E.FutureProofMessage{
				Message: &waE2E.Message{
					ExtendedTextMessage: &waE2E.ExtendedTextMessage{
						Text: proto.String("/agent follow up"),
						ContextInfo: &waE2E.ContextInfo{
							StanzaID:    proto.String(replyID),
							Participant: proto.String(conn.selfJID),
							Expiration:  proto.Uint32(chatTTL),
						},
					},
				},
			},
		},
	}
	followExt := ExtractMessageEvent(followEvt, conn.selfJID, conn.selfLID, conn.store)
	deliverLive(conn, followExt.Message, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/sess_1/messages") != 1 {
		t.Fatalf("expected quoting disappearing reply to continue sess_1")
	}

	// 4. /stop in disappearing chat stops the session and replies with the same disappearing expiration.
	stopEvt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:     types.NewJID("12025550101", ServerUser),
				Sender:   types.NewJID("12025550199", ServerUser),
				IsFromMe: true,
			},
			ID:        "EPH_STOP",
			Timestamp: now.Add(2 * time.Minute),
		},
		Message: &waE2E.Message{
			EphemeralMessage: &waE2E.FutureProofMessage{
				Message: &waE2E.Message{
					ExtendedTextMessage: &waE2E.ExtendedTextMessage{
						Text: proto.String("/stop"),
						ContextInfo: &waE2E.ContextInfo{
							StanzaID:    proto.String("EPH2"),
							Participant: proto.String(conn.selfJID),
							Expiration:  proto.Uint32(chatTTL),
						},
					},
				},
			},
		},
	}
	stopExt := ExtractMessageEvent(stopEvt, conn.selfJID, conn.selfLID, conn.store)
	deliverLive(conn, stopExt.Message, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations/sess_1/stop") != 1 {
		t.Fatalf("expected /stop in disappearing chat to stop sess_1")
	}
	if len(be.sentTexts) != 2 || be.sentTexts[1].replyTo != "EPH_STOP" || be.sentTexts[1].ephemeralExpiration != chatTTL {
		t.Fatalf("expected /stop reply to carry expiration=%d, got %+v", chatTTL, be.sentTexts)
	}
}
