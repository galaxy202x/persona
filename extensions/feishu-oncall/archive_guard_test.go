package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type guardedBridge struct {
	*fakeFeishuBridge
	groupJSON    string
	botErr       bool
	historyReads int
	infoReads    int
}

func (b *guardedBridge) GetChatInfo(_ context.Context, id string) (*feishuChatInfo, error) {
	b.infoReads++
	if b.groupJSON == "" {
		return nil, errors.New("group lookup failed")
	}
	return parseChatInfo([]byte(b.groupJSON), id)
}

func (b *guardedBridge) ListChatBots(ctx context.Context, id string) ([]feishuChatBot, error) {
	if b.botErr {
		return nil, errors.New("bot lookup failed")
	}
	return b.fakeFeishuBridge.ListChatBots(ctx, id)
}

func (b *guardedBridge) ListChatMessages(ctx context.Context, id string, limit int) ([]feishuChatMessage, error) {
	b.historyReads++
	return b.fakeFeishuBridge.ListChatMessages(ctx, id, limit)
}

const sampleGroup = `{"data":{"chat_id":"oc_example","name":"Queue","external":false,"user_count":"4"}}`

func TestGroupInspectionRequiresCompleteBotList(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		valid      bool
	}{
		{"complete", `{"bots":[],"has_more":false}`, true},
		{"missing", `{}`, false},
		{"truncated", `{"bots":[],"has_more":true}`, false},
		{"pagination", `{"bots":[],"page_token":"next"}`, false},
		{"missing identity", `{"bots":[{}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useCLIStub(t, `case "$*" in
  *"chats get"*) echo '`+sampleGroup+`' ;;
  *"+chat-members-list"*) echo '{"data":`+tc.data+`}' ;;
  *) exit 1 ;;
esac`)
			info, err := inspectGroupChatForBot(t.Context(), newCLIFeishuBridge(), "oc_example", "cli_demo")
			if tc.valid {
				if err != nil || info.MemberCount != 4 || info.BotAlreadyInChat {
					t.Fatalf("valid group rejected: %+v %v", info, err)
				}
			} else if err == nil {
				t.Fatal("accepted incomplete bot list")
			}
		})
	}
}

func TestInviteRequiresCompleteGroupEvidence(t *testing.T) {
	a := newExtensionApp("Test")
	a.disableConsumers = true
	a.customBotLarkAPI = makeMockBotLarkAPI(nil)
	defer a.close()
	dir := t.TempDir()
	cfg := fmt.Sprintf(`{"data_dir":%q,"app_id":"cli_demo","allowed_chat_ids":"oc_example","max_group_members":5,"mention_policy_path":%q}`, dir, filepath.Join(dir, "policy.json"))
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(cfg)}}, nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, old, new string }{
		{"group error", sampleGroup, ""},
		{"bot error", "", ""},
		{"missing bots", "", ""},
		{"missing ID", `"chat_id":"oc_example",`, ""},
		{"wrong ID", "oc_example", "oc_other"},
		{"missing name", `"name":"Queue",`, ""},
		{"external", "false", "true"},
		{"missing flag", `"external":false,`, ""},
		{"null flag", "false", "null"},
		{"missing count", `,"user_count":"4"`, ""},
		{"invalid count", `"4"`, `"no"`},
		{"fraction", `"4"`, "4.5"},
		{"zero", `"4"`, "0"},
		{"negative", `"4"`, "-1"},
		{"over limit", `"4"`, "6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &guardedBridge{fakeFeishuBridge: &fakeFeishuBridge{chatBots: map[string][]feishuChatBot{"oc_example": {}}}, groupJSON: strings.Replace(sampleGroup, tc.old, tc.new, 1), botErr: tc.name == "bot error"}
			if tc.name == "missing bots" {
				b.chatBots = nil
			}
			a.mu.Lock()
			a.feishu = b
			a.mu.Unlock()
			if _, err := a.executeInviteAndDispatch(t.Context(), inviteAndDispatchReq{ChatID: "oc_example", Text: "Queue delay"}); err == nil || b.infoReads != 1 || b.inviteCalls != 0 || b.historyReads != 0 {
				t.Fatalf("err=%v lookups=%d invites=%d history=%d", err, b.infoReads, b.inviteCalls, b.historyReads)
			}
			if n, _, err := a.currentStore().CountCases(); err != nil || n != 0 {
				t.Fatalf("unexpected cases=%d err=%v", n, err)
			}
		})
	}
}

func TestArchiveRejectsGuessworkAndMixedHistory(t *testing.T) {
	cfg := defaultExtConfig()
	cfg.OwnerNumericID = "42"
	cfg.OwnerOpenID = "ou_owner"
	cfg.AppID = "cli_demo"
	cfg.DataDir = t.TempDir()
	base := archiveMessage{RowID: 77, ChatID: "oc_example", MsgID: "om_example", ChatName: "Queue", ChatType: 2, SenderID: "43", SenderName: "Example", Content: "Private example", ContentData: `{"_archive_mention_ids":[42]}`}
	match := feishuChatMessage{ChatID: base.ChatID, MessageID: base.MsgID, Content: base.Content, Sender: feishuSender{Name: base.SenderName}, Mentions: []feishuMention{{ID: cfg.OwnerOpenID}}}
	other := feishuChatMessage{ChatID: "oc_other", MessageID: "om_other", Content: "Other context"}
	nested := match
	nested.ThreadReplies = []feishuChatMessage{other}
	for _, tc := range []struct {
		name, chat, nameInArchive string
		msgs                      []feishuChatMessage
		reads                     int
	}{
		{"same name without reliable ID", "123", "Queue", []feishuChatMessage{match}, 0},
		{"only weak candidate", "123", "Similar", []feishuChatMessage{match}, 0},
		{"renamed", "oc_example", "Old", []feishuChatMessage{match}, 0},
		{"missing original", "oc_example", "Queue", []feishuChatMessage{{ChatID: base.ChatID, MessageID: "om_missing", Content: base.Content}}, 1},
		{"ambiguous", "oc_example", "Queue", []feishuChatMessage{match, match}, 1},
		{"foreign context", "oc_example", "Queue", []feishuChatMessage{match, other}, 1},
		{"foreign reply", "oc_example", "Queue", []feishuChatMessage{nested}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := base
			msg.ChatID = tc.chat
			msg.ChatName = tc.nameInArchive
			b := &guardedBridge{fakeFeishuBridge: &fakeFeishuBridge{chatBots: map[string][]feishuChatBot{"oc_example": {}}, chatMessages: map[string][]feishuChatMessage{"oc_example": tc.msgs}}, groupJSON: sampleGroup}
			w := newMentionWatcher(cfg, newMentionPolicyLoader(""), nil, b, nil)
			got := w.EvaluateMessageDryRun(t.Context(), msg)
			if got.Action != "review" || got.OpenChatID != "" || got.OpenMsgID != "" || len(got.ContextLines) != 0 || len(got.AttachmentPaths) != 0 || b.historyReads != tc.reads {
				t.Fatalf("unsafe association: %+v, history=%d", got, b.historyReads)
			}
		})
	}
}

func TestArchiveUnverifiedRowOnlyPromptsOwner(t *testing.T) {
	cfg := defaultExtConfig()
	cfg.OwnerNumericID = "42"
	cfg.OwnerOpenID = "ou_owner"
	cfg.DataDir = t.TempDir()
	cfg.ArchiveDBPath = setupTempArchiveDB(t, `
INSERT INTO chats VALUES ('123','Queue',2);
INSERT INTO messages (id,msg_id,chat_id,chat_type,sender_id,sender_name,msg_type,content,content_data)
VALUES (2,'sample','123',2,'43','Example',4,'Private example','{"_archive_mention_ids":[42]}');`)
	events := &fakeEventSender{}
	b := &guardedBridge{fakeFeishuBridge: &fakeFeishuBridge{}, groupJSON: sampleGroup}
	w := newMentionWatcher(cfg, newMentionPolicyLoader(""), newSQLitePyReader(), b, events)
	if err := os.WriteFile(w.statePath, []byte(`{"last_row_id":1,"chat_id_cache":{"123":"oc_example"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := w.pollOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(events.events) != 1 || events.events[0].Key != "feishu-archive-review:2" || b.infoReads != 0 || b.historyReads != 0 {
		t.Fatalf("unexpected archive delivery: %+v", events.events)
	}
	notice, _ := json.Marshal(events.events[0])
	for _, s := range []string{"Private example", "Queue", "oc_example", "Example", "feishuoncall_"} {
		if strings.Contains(string(notice), s) {
			t.Fatalf("row content or routing leaked: %s", notice)
		}
	}
	raw, err := os.ReadFile(w.statePath)
	if err != nil || strings.Contains(string(raw), "oc_example") {
		t.Fatalf("unsafe archive mapping persisted: %s %v", raw, err)
	}
}

func TestPolicyInvalidConfigurationAndHotReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.json")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	l := newMentionPolicyLoader(path)
	if err := l.ValidateInitial(nil); err != nil {
		t.Fatal(err)
	}
	write(`{"allowed_chat_ids":["oc_example"]}`)
	if err := l.ValidateInitial(nil); err != nil {
		t.Fatal(err)
	}
	first := l.Load()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if l.Load() != first || l.ValidateInitial(nil) == nil {
		t.Fatal("removed policy lost restrictions")
	}
	if err := newMentionPolicyLoader(path).ValidateInitial(l); err == nil {
		t.Fatal("reinit ignored previously loaded policy")
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if l.Load() != first || l.ValidateInitial(nil) == nil {
		t.Fatal("unreadable policy lost restrictions")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{`{`, `null`, `{"allowed_chat_ids":false}`, `{"allowed_chat_ids":[" "]}`, `{"allowed_chat_id":["oc_example"]}`} {
		write(invalid)
		if l.Load() != first || l.ValidateInitial(nil) == nil {
			t.Fatalf("malformed policy accepted: %s", invalid)
		}
	}
	for _, cfg := range []string{fmt.Sprintf(`{"data_dir":%q,"mention_policy_path":%q}`, dir, path), fmt.Sprintf(`{"data_dir":%q,"blocked_chat_ids":false}`, dir)} {
		a := newExtensionApp("Test")
		a.disableConsumers = true
		defer a.close()
		if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(cfg)}}, nil); err == nil || a.currentBot() != nil {
			t.Fatal("invalid policy started extension")
		}
	}
	write(`{"allowed_chat_ids":["oc_changed"]}`)
	if ok, _ := l.Load().CheckChatAllowed("", "oc_changed"); !ok {
		t.Fatal("valid replacement ignored")
	}
	if ok, _ := first.CheckChatAllowed("", "oc_changed"); ok {
		t.Fatal("old snapshot mutated")
	}
}

func TestPolicyConcurrentImmutableSnapshots(t *testing.T) {
	l := newMentionPolicyLoader(filepath.Join(t.TempDir(), "policy.json"))
	l.SetExtraBlockedIDs(map[string]bool{"oc_block": true})
	l.SetExtraAllowedIDs(map[string]bool{"oc_allow": true})
	if _, err := l.Save(mentionRouterPolicy{AllowedChatIDs: []string{"oc_first"}}); err != nil {
		t.Fatal(err)
	}
	first := l.Load()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				s := l.Load()
				blocked, _ := s.CheckChatBlocked("", "oc_block")
				ok, _ := s.CheckChatAllowed("", "oc_allow")
				if !ok || !blocked || s.EffectiveAllowedCount() != 2 {
					t.Error("partial policy snapshot")
					return
				}
			}
		}()
	}
	for i := range 20 {
		if _, err := l.Save(mentionRouterPolicy{AllowedChatIDs: []string{fmt.Sprintf("oc_next_%d", i)}}); err != nil {
			t.Error(err)
			break
		}
	}
	wg.Wait()
	if ok, _ := first.CheckChatAllowed("", "oc_first"); !ok {
		t.Fatal("old snapshot changed")
	}
}

func TestArchiveProcessAndNumberBounds(t *testing.T) {
	const data = `{"_archive_mention_ids":[9007199254740993]}`
	if !contentDataMentionsOwner(data, "9007199254740993") || contentDataMentionsOwner(data, "9007199254740992") {
		t.Fatal("numeric ID lost precision")
	}
	reader := newSQLitePyReader()
	db := setupTempArchiveDB(t, `
INSERT INTO messages (id,msg_id,chat_id,content) VALUES (1,'om_example','oc_example',printf('%070000d',0));`)
	if _, err := reader.FetchMessagesAfter(t.Context(), db, 0, 1); err == nil {
		t.Fatal("oversized field accepted")
	}
	t.Setenv("EXAMPLE_PRIVATE_SETTING", "hidden")
	probe := filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(probe, []byte(`#!/bin/sh
[ "$1" = "-I" ] && [ -z "$EXAMPLE_PRIVATE_SETTING" ] || exit 1
if [ "$4" = "large" ]; then head -c 16777217 /dev/zero; else echo '{}'; fi
`), 0700); err != nil {
		t.Fatal(err)
	}
	reader.pythonBin = probe
	if _, err := reader.runQuery(t.Context(), "small"); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.runQuery(t.Context(), "large"); err == nil {
		t.Fatal("oversized archive output accepted")
	}
}
