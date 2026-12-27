package lark

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

type waitingProgressHost struct {
	Host
	waiting string
}

func (h *waitingProgressHost) RunProgress(r *channel.Run) assistantwire.RunProgress {
	v := h.Host.RunProgress(r)
	v.Waiting = h.waiting
	return v
}

// topicCotRun is a main-conversation run answering the message that originated in an opted-in topic.
func topicCotRun(s *Service) (*channel.Run, *chanLive) {
	r, prog := cotRun(s)
	r.SessionID = "m1"
	s.setRunExt(r, "chat", testChat)
	s.setRunExt(r, "thread", testThread)
	return r, prog
}

// AC1: creation stays under the originating message, in its chat and topic, rather than taking the DM's road.
func TestFeishuTopicRunCreatesAgentMessageInOriginTopic(t *testing.T) {
	s, posts, calls := cotHub(t, false)
	r, _ := topicCotRun(s)
	topicCotProgress(t, s, r, time.Second, []string{"运行 `ls`"}, "")

	creates := s.hub.(*fakeHub).appParams(AppFeishu, FeishuCotCreate)
	if len(creates) != 1 {
		t.Fatalf("native agent-message creations = %v, want one; progress posts = %v; native calls = %v", creates, *posts, *calls)
	}
	got := creates[0]
	if got["reply_to"] != "om_m1" || got["chat_id"] != testChat || got["in_thread"] != true {
		t.Fatalf("native agent-message creation = %v, want reply_to om_m1, chat_id %s and in_thread true", got, testChat)
	}
}

// AC2: the first process item opens the native message, whether it is thinking or a tool call. An answer alone does not.
func TestFeishuTopicAgentMessageOpensOnFirstProcessItem(t *testing.T) {
	for _, tc := range []struct {
		name       string
		items      []proto.Item
		steps      []string
		wantCreate bool
	}{
		{name: "thinking", items: []proto.Item{{ID: "think", Role: "assistant", Kind: proto.KindThinking, Text: "想一想"}}, wantCreate: true},
		{name: "tool", items: []proto.Item{{ID: "use", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu1", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"ls"}`)}}, steps: []string{"运行 `ls`"}, wantCreate: true},
		{name: "text only", items: []proto.Item{{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "好的"}}, wantCreate: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, posts, _ := cotHub(t, false)
			r, prog := topicCotRun(s)
			prog.items, prog.steps = tc.items, tc.steps
			topicCotProgress(t, s, r, time.Second, tc.steps, "")
			creates := s.hub.(*fakeHub).appParams(AppFeishu, FeishuCotCreate)
			if got := len(creates); (got == 1) != tc.wantCreate {
				t.Fatalf("native agent-message creations = %d, want create %v; posts = %v", got, tc.wantCreate, *posts)
			}
			if tc.wantCreate {
				return
			}
			finishTopicCot(t, s, r, &channel.Result{Answer: "好的"})
			if creates := s.hub.(*fakeHub).appParams(AppFeishu, FeishuCotCreate); len(creates) != 0 {
				t.Fatalf("a text-only turn created an empty native agent message: %v", creates)
			}
			card := postedAnswer(t, *posts, "好的")
			if !strings.Contains(card, "好的") || strings.Contains(card, "collapsible_panel") {
				t.Fatalf("text-only answer card = %s", card)
			}
		})
	}
}

// AC3: the topic's native run carries thinking, an icon and useful tool subject, expandable output, and its finish.
func TestFeishuTopicAgentMessageStreamsNativeEvents(t *testing.T) {
	s, _, _ := cotHub(t, false)
	r, prog := topicCotRun(s)
	prog.items[2].Text = "a.txt"
	topicCotProgress(t, s, r, time.Second, []string{"运行 `ls`"}, "")
	finishTopicCot(t, s, r, &channel.Result{Answer: "结论在这里"})

	var events []botcard.CotEvent
	for _, p := range s.hub.(*fakeHub).appParams(AppFeishu, FeishuCotAppend) {
		raw, _ := json.Marshal(p["events"])
		var batch []botcard.CotEvent
		_ = json.Unmarshal(raw, &batch)
		events = append(events, batch...)
	}
	var types []string
	contents := map[string]map[string]any{}
	for _, e := range events {
		types = append(types, e.Type)
		if _, seen := contents[e.Type]; !seen {
			var body map[string]any
			_ = json.Unmarshal([]byte(e.Content), &body)
			contents[e.Type] = body
		}
	}
	want := "RUN_STARTED REASONING_START REASONING_MESSAGE_START REASONING_MESSAGE_CONTENT REASONING_MESSAGE_END TOOL_CALL_START TOOL_CALL_END TOOL_CALL_RESULT REASONING_END RUN_FINISHED"
	if strings.Join(types, " ") != want {
		t.Fatalf("native events = %v, want %s", types, want)
	}
	if body := contents["REASONING_MESSAGE_CONTENT"]; body["delta"] != "想一想" {
		t.Fatalf("thinking event = %v", body)
	}
	if body := contents["TOOL_CALL_START"]; body["icon"] != "bash" || body["toolCallName"] != "Bash" || !strings.Contains(body["title"].(string), "ls") || body["parentMessageId"] == "" {
		t.Fatalf("tool-call event = %v", body)
	}
	var output struct {
		Type string `json:"type"`
		Code string `json:"code"`
	}
	_ = json.Unmarshal([]byte(contents["TOOL_CALL_RESULT"]["content"].(string)), &output)
	if output.Type != "code" || output.Code != "a.txt" {
		t.Fatalf("expandable tool output = %+v", output)
	}
	if body := contents["RUN_FINISHED"]; body["status"] != "done" {
		t.Fatalf("run finish = %v", body)
	}
}

// AC4: while native CoT is open and active, the redundant progress card is suppressed and the final answer is sent
// directly as a full Card 2.0 (tables, link buttons, Open Web App) without a duplicate folded process panel.
func TestFeishuTopicNativeProcessKeepsProgressAndSingleAnswerCard(t *testing.T) {
	s, posts, calls := cotHub(t, false)
	withWebBot(s.hub.(*fakeHub), "https://hub.example.com")
	r, _ := topicCotRun(s)
	withCot(s, r) // isolate card suppression from creation, covered above
	topicCotProgress(t, s, r, 4*time.Second, []string{"运行 `ls`"}, "")
	topicCotProgress(t, s, r, 15*time.Second, []string{"运行 `ls`"}, "")
	if len(*posts) != 0 {
		t.Fatalf("progress posts = %v, want no redundant progress card while native CoT is active", *posts)
	}

	answer := "结论在这里\n\n| Item | Status |\n| --- | --- |\n| Build | Pass |\n\nSee [Guide](https://docs.example.com/guide)."
	finishTopicCot(t, s, r, &channel.Result{Answer: answer})
	if len(*posts) != 1 {
		t.Fatalf("posts after finish = %v, want one full Card 2.0 final answer card", *posts)
	}
	post := (*posts)[0]
	if post["reply_to"] != "om_m1" || post["chat_id"] != testChat || post["in_thread"] != true || post["no_detour"] != true {
		t.Fatalf("topic final answer routing = %v, want in-thread no_detour reply", post)
	}
	card := postedAnswer(t, *posts, "结论在这里")
	if strings.Contains(card, "collapsible_panel") ||
		!strings.Contains(card, `"tag":"table"`) ||
		!strings.Contains(card, "https://docs.example.com/guide") ||
		!strings.Contains(card, "https://hub.example.com/persona/m1") {
		t.Fatalf("final card = %s; want full Card 2.0 (table, link button, Open web app) and no duplicate process panel", card)
	}
	if got := strings.Join(*calls, " "); !strings.HasSuffix(got, "REASONING_END RUN_FINISHED") || strings.Contains(got, "TEXT_MESSAGE") {
		t.Fatalf("native run did not finish cleanly without duplicating answer: %s", got)
	}
}

// AC5: the visible setting can restore today's card and folded process for new topic runs.
func TestFeishuTopicNativeProcessSettingOffKeepsCardPanel(t *testing.T) {
	s, posts, _ := cotHub(t, false)
	s.hub.(*fakeHub).answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		// A generic status payload keeps this red-first test compilable before the feature exists in the wire type.
		return map[string]any{"ready": true, "enabled": true, "owner": "ou_a", "paired_at": time.Unix(100, 0),
			"features": map[string]any{"main": true, "cards": true, "topic_cot": false}}, nil
	})
	r, _ := topicCotRun(s)
	topicCotProgress(t, s, r, time.Second, []string{"运行 `ls`"}, "")
	if creates := s.hub.(*fakeHub).appParams(AppFeishu, FeishuCotCreate); len(creates) != 0 || len(*posts) != 1 {
		t.Fatalf("topic_cot off: native creations = %v, progress posts = %v", creates, *posts)
	}
	finishTopicCot(t, s, r, &channel.Result{Answer: "结论在这里"})
	card := lastCard(t, r, *posts)
	if !strings.Contains(card, "结论在这里") || !strings.Contains(card, "collapsible_panel") || !strings.Contains(card, "已调用 1 次工具") {
		t.Fatalf("topic_cot off answer card = %s", card)
	}
}

// AC6: a refused creation (scope error or HTTP 403) is recorded and immediately falls back to the progress card and
// folded process panel on the next tick, even within the grace window.
func TestFeishuTopicNativeCreationRefusalFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "scope refused", err: feishuAPIError(99991672)},
		{name: "http 403", err: errors.New("feishu cot create: HTTP 403 forbidden")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, posts, calls := cotHub(t, false)
			s.hub.(*fakeHub).answerApp(AppFeishu, FeishuCotCreate, func(json.RawMessage) (any, error) {
				*calls = append(*calls, "create")
				return nil, tc.err
			})
			r, _ := topicCotRun(s)
			topicCotProgress(t, s, r, time.Second, []string{"运行 `ls`"}, "")
			creates := s.hub.(*fakeHub).appParams(AppFeishu, FeishuCotCreate)
			if len(creates) != 1 {
				t.Fatalf("refused native creation attempts = %v, want one", creates)
			}
			if r.Ext["cot_off"] == "" || len(*posts) != 0 {
				t.Fatalf("first look did not record cot_off cleanly: ext = %v, posts = %v", r.Ext, *posts)
			}
			topicCotProgress(t, s, r, 2*time.Second, []string{"运行 `ls`"}, "")
			if len(*posts) != 1 || r.Ext["card"] == "" {
				t.Fatalf("fallback progress card was not posted immediately after refusal: ext = %v, posts = %v", r.Ext, *posts)
			}
			if (*posts)[0]["no_detour"] != true || (*posts)[0]["in_thread"] != true || (*posts)[0]["chat_id"] != testChat {
				t.Fatalf("fallback progress card routing = %v, want in-thread no_detour", (*posts)[0])
			}
			finishTopicCot(t, s, r, &channel.Result{Answer: "结论在这里"})
			if len(*posts) != 2 {
				t.Fatalf("fallback posts = %v, want the progress card and one answer update", *posts)
			}
			card := lastCard(t, r, *posts)
			if !strings.Contains(card, "结论在这里") || !strings.Contains(card, "collapsible_panel") || !strings.Contains(card, "已调用 1 次工具") {
				t.Fatalf("fallback answer card = %s", card)
			}
			if got := strings.Join(*calls, " "); strings.Count(got, "create") != 1 || strings.Contains(got, "RUN_STARTED") {
				t.Fatalf("native calls after creation was refused = %s", got)
			}
		})
	}
}

// Mid-turn CoT append rejection turns cot_off on: the progress card seamlessly takes over on the next tick and the
// final answer restores the folded process panel.
func TestFeishuTopicMidTurnCotOffHandsBackToProgressAndFoldedPanel(t *testing.T) {
	s, posts, _ := cotHub(t, false)
	r, prog := topicCotRun(s)
	topicCotProgress(t, s, r, time.Second, []string{"运行 `ls`"}, "")
	if len(*posts) != 0 || r.Ext["cot"] == "" || r.Ext["cot_off"] != "" {
		t.Fatalf("initial native CoT open: ext = %v, posts = %v", r.Ext, *posts)
	}

	s.hub.(*fakeHub).answerApp(AppFeishu, FeishuCotAppend, func(json.RawMessage) (any, error) {
		return nil, feishuAPIError(12345)
	})
	prog.items = append(prog.items, proto.Item{ID: "d", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu2", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"pwd"}`)})
	prog.steps = append(prog.steps, "运行 `pwd`")
	topicCotProgress(t, s, r, 4*time.Second, prog.steps, "")
	if r.Ext["cot_off"] == "" {
		t.Fatalf("mid-turn append rejection did not set cot_off: ext = %v", r.Ext)
	}

	topicCotProgress(t, s, r, 5*time.Second, prog.steps, "")
	if len(*posts) != 1 || r.Ext["card"] == "" {
		t.Fatalf("progress card did not take over after mid-turn cot_off: ext = %v, posts = %v", r.Ext, *posts)
	}
	if (*posts)[0]["no_detour"] != true || (*posts)[0]["in_thread"] != true {
		t.Fatalf("takeover progress card routing = %v", (*posts)[0])
	}

	finishTopicCot(t, s, r, &channel.Result{Answer: "结论在这里"})
	card := lastCard(t, r, *posts)
	if !strings.Contains(card, "结论在这里") || !strings.Contains(card, "collapsible_panel") || !strings.Contains(card, "pwd") {
		t.Fatalf("final card after mid-turn cot_off = %s; want answer and folded process panel", card)
	}
}

// Waiting with no thinking/tool items past cot_unified_grace posts the fallback progress card, and once posted that
// progress card keeps updating even if CoT opens later; a "checking" state posts immediately even while CoT is open.
func TestFeishuTopicWaitPastGraceAndCheckingPostProgressCard(t *testing.T) {
	t.Run("wait past grace then keep updating existing card", func(t *testing.T) {
		s, posts, _ := cotHub(t, false)
		s.setLarkTiming("cot_unified_grace", 10*time.Second)
		r, prog := topicCotRun(s)
		prog.items, prog.steps = nil, nil

		topicCotProgress(t, s, r, 2*time.Second, nil, "")
		if len(*posts) != 0 || len(s.hub.(*fakeHub).appParams(AppFeishu, FeishuCotCreate)) != 0 {
			t.Fatalf("inside grace with no process: posts = %v", *posts)
		}

		topicCotProgress(t, s, r, 11*time.Second, nil, "")
		if len(*posts) != 1 || r.Ext["card"] == "" {
			t.Fatalf("past grace fallback card not posted: ext = %v, posts = %v", r.Ext, *posts)
		}
		if (*posts)[0]["no_detour"] != true || (*posts)[0]["in_thread"] != true {
			t.Fatalf("grace fallback card routing = %v", (*posts)[0])
		}

		// Once a progress card exists, later CoT creation does not stop updates to the visible card.
		prog.items = []proto.Item{{ID: "think", Role: "assistant", Kind: proto.KindThinking, Text: "想一想"}}
		topicCotProgress(t, s, r, 14*time.Second, []string{"运行 `ls`"}, "")
		if len(*posts) != 2 || (*posts)[1]["update"] != true {
			t.Fatalf("existing progress card stopped updating after CoT opened: posts = %v", *posts)
		}
	})

	t.Run("checking state posts immediately while CoT is open", func(t *testing.T) {
		s, posts, _ := cotHub(t, false)
		s.layer = New(&waitingProgressHost{Host: s, waiting: "checking"}, given(s))
		s.layer.turns.board.now = s.clock
		r, _ := topicCotRun(s)
		withCot(s, r)
		topicCotProgress(t, s, r, time.Second, nil, "")
		if len(*posts) != 1 || r.Ext["card"] == "" {
			t.Fatalf("checking state did not post card while CoT open: ext = %v, posts = %v", r.Ext, *posts)
		}
		if (*posts)[0]["no_detour"] != true || (*posts)[0]["in_thread"] != true {
			t.Fatalf("checking card routing = %v", (*posts)[0])
		}
	})
}

// When the originating topic message is withdrawn (230011), neither topic progress cards (CardKit or message) nor
// topic answer cards detour to the group top level: every post carries no_detour: true and stays anchored to ReplyTo.
func TestFeishuTopicWithdrawnOriginDoesNotDetourCardsToGroupTopLevel(t *testing.T) {
	recalled := &botcard.APIError{Op: "reply", Code: 230011, Msg: "The message is recalled."}

	t.Run("progress card message and CardKit", func(t *testing.T) {
		for _, withKit := range []bool{false, true} {
			name := "message"
			if withKit {
				name = "cardkit"
			}
			t.Run(name, func(t *testing.T) {
				s, _, _ := cotHub(t, false)
				f := s.hub.(*fakeHub)
				f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
					return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0),
						Features: FeishuFeatures{Main: true, Cards: true, TopicCot: false}}, nil
				})
				if withKit {
					f.answerApp(AppFeishu, FeishuCardCreate, func(json.RawMessage) (any, error) {
						return map[string]any{"card_id": "card_ent_1"}, nil
					})
				}
				var sent []map[string]any
				f.answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
					var m map[string]any
					_ = json.Unmarshal(raw, &m)
					sent = append(sent, m)
					return nil, recalled
				})
				r, _ := topicCotRun(s)
				s.sink().progress(context.Background(), r, time.Second, []string{"运行 `ls`"}, "")
				if len(sent) != 1 {
					t.Fatalf("progress posts = %v, want single in-thread attempt with no top-level retry", sent)
				}
				got := sent[0]
				if got["chat_id"] != testChat || got["in_thread"] != true || got["reply_to"] != "om_m1" || got["no_detour"] != true {
					t.Fatalf("progress post = %v, want chat_id=%s in_thread=true reply_to=om_m1 no_detour=true", got, testChat)
				}
				if r.Ext["card"] != "" {
					t.Fatalf("recalled progress post recorded card = %q", r.Ext["card"])
				}
			})
		}
	})

	t.Run("final answer card and missing-piece note", func(t *testing.T) {
		s, _, _ := cotHub(t, false)
		f := s.hub.(*fakeHub)
		var sent []map[string]any
		f.answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			sent = append(sent, m)
			return nil, recalled
		})
		r, p := topicCotRun(s)
		withCot(s, r)
		snap := snapshotRun(s, r)
		delivery, err := s.layer.TurnAnswer(context.Background(), &snap, "结论在这里", "", 2*time.Second, true, false, channel.EndDone, false)
		if err != nil {
			t.Fatalf("TurnAnswer error: %v", err)
		}
		s.chans.mu.Lock()
		w := p.native()
		s.chans.mu.Unlock()
		if w != nil {
			select {
			case <-w.done:
			case <-time.After(2 * time.Second):
				t.Fatal("native worker did not finish")
			}
		}
		if delivery.Complete {
			t.Fatalf("delivery.Complete = true, want false when origin message was withdrawn")
		}
		if len(sent) != 1 {
			t.Fatalf("answer posts = %v, want single in-thread attempt without top-level detour", sent)
		}
		got := sent[0]
		if got["chat_id"] != testChat || got["in_thread"] != true || got["reply_to"] != "om_m1" || got["no_detour"] != true {
			t.Fatalf("answer post = %v, want chat_id=%s in_thread=true reply_to=om_m1 no_detour=true", got, testChat)
		}
		notes := f.appParams(AppFeishu, FeishuText)
		if len(notes) != 1 || notes[0]["chat_id"] != testChat || notes[0]["in_thread"] != true || notes[0]["reply_to"] != "om_m1" || notes[0]["no_detour"] != true {
			t.Fatalf("missing-piece note = %v, want in-thread no_detour reply", notes)
		}
	})
}

// measureTopicCotProgressTiming measures send-to-feedback (the Processing card when native CoT is off, or native
// CoT creation when native CoT carries the turn) separately from send-to-execution (the sink's progress pass and
// worker completion). No model call is involved; that boundary is not measured.
func measureTopicCotProgressTiming(t *testing.T, native bool, nativeDelay time.Duration) (feedback, execution time.Duration) {
	s, posts, _ := cotHub(t, false)
	f := s.hub.(*fakeHub)
	if !native {
		f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
			return map[string]any{"ready": true, "enabled": true, "owner": "ou_a", "paired_at": time.Unix(100, 0),
				"features": map[string]any{"main": true, "cards": true, "topic_cot": false}}, nil
		})
	}
	r, prog := topicCotRun(s)
	prog.from = 1 // the run's own message is in the conversation: Processing, not Queued

	start := time.Now()
	feedbackSent := make(chan time.Duration, 1)
	var feedbackOnce sync.Once
	f.answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		*posts = append(*posts, m)
		if !native {
			feedbackOnce.Do(func() { feedbackSent <- time.Since(start) })
		}
		return map[string]any{"message_id": "om_card"}, nil
	})

	entered, release := make(chan struct{}, 1), make(chan struct{})
	var releaseOnce sync.Once
	releaseCreate := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseCreate)
	if native {
		f.answerAppBlocking(AppFeishu, FeishuCotCreate, func(json.RawMessage) (any, error) {
			entered <- struct{}{}
			if nativeDelay > 0 {
				select {
				case <-release:
				case <-time.After(2 * time.Second):
					return nil, context.DeadlineExceeded
				}
			}
			feedbackOnce.Do(func() { feedbackSent <- time.Since(start) })
			return map[string]any{"cot_id": "cot1", "message_id": "om_cot"}, nil
		})
	}

	done := make(chan struct{})
	go func() {
		s.sink().progress(context.Background(), r, time.Second, []string{"运行 `ls`"}, "")
		close(done)
	}()
	// The progress pass itself must never wait on native creation, even when native creation is delayed.
	select {
	case <-done:
	case <-time.After(time.Second):
		releaseCreate()
		t.Fatalf("progress pass blocked on native creation (delay %s)", nativeDelay)
	}
	if native {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("native creation was not entered within one second")
		}
		if nativeDelay > 0 {
			timer := time.NewTimer(nativeDelay)
			<-timer.C
			releaseCreate()
		}
	}
	select {
	case feedback = <-feedbackSent:
	case <-time.After(time.Second):
		releaseCreate()
		t.Fatalf("no Processing feedback within one second (native=%t, delay %s)", native, nativeDelay)
	}
	if feedback >= time.Second {
		t.Fatalf("send-to-feedback = %s, must be under one second", feedback)
	}
	if !native {
		if len(*posts) != 1 || !strings.Contains((*posts)[0]["card"].(string), "处理中") {
			t.Fatalf("first feedback is not the Processing card: %v", *posts)
		}
	} else if len(*posts) != 0 {
		t.Fatalf("native CoT turn posted a redundant progress card: %v", *posts)
	}
	waitTopicCot(t, s, r)
	execution = time.Since(start)
	if execution < feedback || execution < nativeDelay {
		t.Fatalf("feedback %s, execution %s, native delay %s", feedback, execution, nativeDelay)
	}
	creates := len(f.appParams(AppFeishu, FeishuCotCreate))
	if native && creates != 1 || !native && creates != 0 {
		t.Fatalf("native=%t: creation calls = %d", native, creates)
	}
	t.Logf("native=%t native_delay=%s: send-to-feedback=%s; send-to-execution=%s", native, nativeDelay, feedback, execution)
	return feedback, execution
}

// Principle 7: the opt-out is the before path and native processing the after path. Processing arrives within one
// second in both, and remains prompt when the native API is deliberately held for 300 ms. Execution is measured apart.
func TestFeishuTopicCotFeedbackAndExecutionTiming(t *testing.T) {
	t.Run("before card only", func(t *testing.T) { measureTopicCotProgressTiming(t, false, 0) })
	t.Run("after native process", func(t *testing.T) { measureTopicCotProgressTiming(t, true, 0) })
	t.Run("delayed native process", func(t *testing.T) { measureTopicCotProgressTiming(t, true, 300*time.Millisecond) })
}

// waitTopicCot observes the native worker, without making card delivery wait on it in production.
func waitTopicCot(t *testing.T, s *Service, r *channel.Run) {
	t.Helper()
	s.chans.mu.Lock()
	p := s.chans.live[r.ID]
	var w *cotWorker
	if p != nil {
		w = p.native()
	}
	s.chans.mu.Unlock()
	if w == nil {
		return
	}
	waitCotWorker(t, w)
}

func waitCotWorker(t *testing.T, w *cotWorker) {
	t.Helper()
	waitFor(t, "native worker to become idle", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return !w.queued && w.cancel == nil
	})
}

func topicCotProgress(t *testing.T, s *Service, r *channel.Run, took time.Duration, steps []string, live string) {
	t.Helper()
	s.sink().progress(context.Background(), r, took, steps, live)
	waitTopicCot(t, s, r)
}

func finishTopicCot(t *testing.T, s *Service, r *channel.Run, result *channel.Result) {
	t.Helper()
	// Keep the worker reference after finish removes the run.
	s.chans.mu.Lock()
	p := s.chans.live[r.ID]
	s.chans.mu.Unlock()
	s.finishChannelRun(r, result)
	if p != nil {
		s.chans.mu.Lock()
		w := p.native()
		s.chans.mu.Unlock()
		if w != nil {
			select {
			case <-w.done:
			case <-time.After(2 * time.Second):
				t.Fatal("native finish did not end")
			}
		}
	}
}
