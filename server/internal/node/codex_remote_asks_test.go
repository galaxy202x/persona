//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func codexRemoteAskFixture(t *testing.T) (*Node, *fakeHub, *remoteFixture, *codexRemote, string) {
	t.Helper()
	n := remoteTestNode(t)
	hub := withFakeHub(t, n)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "asks", remoteRaw)
	f.mu.Lock()
	f.threadModel, f.threadEffort = "example", "high"
	f.mu.Unlock()
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.attachCodex(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	return n, hub, f, c, id
}

func (h *fakeHub) answers(f func(proto.Interaction) proto.Resolution) {
	h.mu.Lock()
	h.answer = f
	h.mu.Unlock()
}
func (f *remoteFixture) responds(r func(string, map[string]any) (any, bool)) {
	f.mu.Lock()
	f.response = r
	f.mu.Unlock()
}

func changeThread(c *codexRemote, change func(*remoteThread)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.threads[remoteRaw]
	change(&t)
	c.threads[remoteRaw] = t
}

func codexRemoteAskMessage(method string, params map[string]any) codexMessage {
	data, _ := json.Marshal(params)
	return codexMessage{ID: json.RawMessage(`17`), Method: method, Params: data}
}

func codexRemoteAskAnswer(t *testing.T, hub *fakeHub, f *remoteFixture, c *codexRemote, m codexMessage, res proto.Resolution) (proto.Interaction, map[string]any) {
	t.Helper()
	hub.answers(func(proto.Interaction) proto.Resolution { return res })
	c.message(m)
	waitFor(t, "explicit app-server reply", func() bool { return f.replyCount() == 1 })
	f.mu.Lock()
	reply := f.replies[0]
	f.mu.Unlock()
	var result map[string]any
	if reply.Error != nil || string(reply.ID) != string(m.ID) || json.Unmarshal(reply.Result, &result) != nil {
		t.Fatalf("invalid reply: %+v", reply)
	}
	return hub.interactions()[0], result
}

func TestCodexRemoteMixedSecretAndChoicesStayInTerminal(t *testing.T) {
	_, hub, f, c, _ := codexRemoteAskFixture(t)
	c.request(codexRemoteAskMessage("item/tool/requestUserInput", map[string]any{"threadId": remoteRaw, "questions": []any{
		map[string]any{"id": "code", "question": "Code", "isSecret": true, "options": []any{map[string]any{"label": "A"}}},
	}}), false)
	c.request(codexRemoteAskMessage("item/tool/requestUserInput", map[string]any{"threadId": remoteRaw, "questions": []any{
		map[string]any{"id": "code", "question": "Code", "isSecret": true},
		map[string]any{"id": "choice", "question": "Choose one", "options": []any{map[string]any{"label": "A"}}},
	}}), false)
	c.mu.Lock()
	asks := len(c.asks)
	c.mu.Unlock()
	if asks != 0 || len(hub.interactions()) != 0 || f.replyCount() != 0 {
		t.Fatal("a mixed request published a card or replied")
	}
}

// An answer that is not the owner's, or that Codex does not offer, never goes to it. Codex still waits then: the card
// comes back once, unless the question is left to its terminal, and the node's log says why, without the command.
func TestCodexRemoteAskRejectsNonUserAnswers(t *testing.T) {
	yes := true
	for _, tc := range []struct {
		res   proto.Resolution
		cards int
		why   string
	}{
		{proto.Resolution{Allow: &yes, Dismiss: true}, 1, "left to its terminal"},
		{proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}, 1, proto.DismissedExpired},
		{proto.Resolution{Allow: &yes, Remembered: true}, 2, "another than its owner"},
		{proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}, 2, "another than its owner"},
		{proto.Resolution{Allow: &yes, Late: true}, 2, "after the card had ended"},
		{proto.Resolution{}, 2, "does not offer that answer"},
		{proto.Resolution{Allow: &yes, Always: true}, 2, "does not offer that answer"},
	} {
		t.Run(string(mustJSON(tc.res)), func(t *testing.T) {
			n, hub, f, c, _ := codexRemoteAskFixture(t)
			said := &syncBuffer{}
			n.logger = log.New(said, "", 0)
			hub.answers(func(proto.Interaction) proto.Resolution { return tc.res })
			c.request(codexRemoteAskMessage("item/commandExecution/requestApproval", map[string]any{"threadId": remoteRaw, "command": "go test ./...",
				"availableDecisions": []string{"accept"}, "proposedExecpolicyAmendment": []string{"go", "test"}}), false)
			waitFor(t, "every card and its line", func() bool {
				return len(hub.interactions()) == tc.cards && strings.Count(said.String(), "left unanswered") == tc.cards
			})
			if f.replyCount() != 0 || hub.interactions()[0].AlwaysLabel != "" {
				t.Fatal("observer replied to an invalid answer or offered an unsupported decision")
			}
			if text := said.String(); strings.Count(text, tc.why) != tc.cards || strings.Contains(text, "go test") {
				t.Fatalf("the log says %q, want %d times %q and never the command", text, tc.cards, tc.why)
			}
		})
	}
}

// A refusal's words go into the turn that asked, so that five refusals by a rule stay one turn. When the turn is over, a
// rule's are noted and never become a message, which would be one more turn; the owner's are one.
func TestCodexRemoteRefusalWordsStayInTheirTurn(t *testing.T) {
	for _, tc := range []struct {
		name, reason          string
		over                  bool
		asks, messages, lines int
	}{
		{"a rule", "readonly_write", false, 5, 0, 0},
		{"a rule, the turn over", "readonly_write", true, 5, 0, 5},
		{"the owner", "", false, 1, 0, 0},
		{"the owner, the turn over", "", true, 1, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub, f, c, _ := codexRemoteAskFixture(t)
			said, no := &syncBuffer{}, false
			n.logger = log.New(said, "", 0)
			hub.mu.Lock()
			hub.answer = func(proto.Interaction) proto.Resolution {
				return proto.Resolution{Allow: &no, Message: "Only read here.", Reason: tc.reason}
			}
			hub.mu.Unlock()
			f.mu.Lock()
			f.response = func(method string, _ map[string]any) (any, bool) {
				return &codexError{Code: -32600, Message: "no active turn to steer"}, tc.over && method == "turn/steer"
			}
			f.mu.Unlock()
			for i := range tc.asks {
				m := codexRemoteAskMessage("item/commandExecution/requestApproval", map[string]any{"threadId": remoteRaw, "turnId": "turn-7",
					"itemId": fmt.Sprint("command-", i), "command": "go test ./...", "availableDecisions": []string{"accept", "cancel"}})
				m.ID = json.RawMessage(fmt.Sprint(17 + i))
				c.message(m)
			}
			waitFor(t, "the refusals and their words", func() bool {
				return f.replyCount() == tc.asks && f.count("turn/steer") == tc.asks && f.count("turn/start") == tc.messages &&
					strings.Count(said.String(), "may have gone without its reason") == tc.lines
			})
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, r := range f.replies {
				if !strings.Contains(string(r.Result), `"decline"`) {
					t.Errorf("request %s was told %s", r.ID, r.Result)
				}
			}
		})
	}
}

// The second card is a question like the first: what its owner says goes to Codex, once.
func TestCodexRemoteAskComesBackAndIsAnswered(t *testing.T) {
	_, hub, f, c, _ := codexRemoteAskFixture(t)
	yes := true
	hub.mu.Lock()
	hub.answer = func(proto.Interaction) proto.Resolution {
		if len(hub.interactions()) < 2 {
			return proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}
		}
		return proto.Resolution{Allow: &yes}
	}
	hub.mu.Unlock()
	m := codexRemoteAskMessage("item/commandExecution/requestApproval", map[string]any{"threadId": remoteRaw, "command": "go test ./...", "proposedExecpolicyAmendment": []string{"go", "test"}})
	c.request(m, false)
	waitFor(t, "the answer to the second card", func() bool { return f.replyCount() == 1 })
	cards := hub.interactions()
	if len(cards) != 2 || cards[0].ID != cards[1].ID || !cards[1].CreatedAt.After(cards[0].CreatedAt) {
		t.Fatalf("the cards: %+v", cards)
	}
	if said := "没送到"; strings.Contains(cards[0].Reason, said) || !strings.Contains(cards[1].Reason, said) { // i18n-ignore: the card's own words
		t.Fatalf("only the second card says that the last answer did not arrive: %q, %q", cards[0].Reason, cards[1].Reason)
	}
	if !strings.Contains(cards[0].Reason, c.spec.Home) {
		t.Fatalf("the card does not name this node's CODEX_HOME: %q", cards[0].Reason)
	}
	if left := time.Until(cards[0].ExpiresAt); left < 23*time.Hour {
		t.Fatalf("the card is there for %v while Codex waits without an end", left)
	}
	c.request(m, false)
	if len(hub.interactions()) != 2 || f.replyCount() != 1 {
		t.Fatal("an answered question was asked or answered again")
	}
}

// The connection ends between the owner's answer to the command "one" and Codex. again asks over the next one, where Codex
// numbers its questions from zero once it was restarted: every question has the number 17.
func codexRemoteLostAnswer(t *testing.T, allow bool) (c *codexRemote, hub *fakeHub, again func(command string) (codexMessage, string)) {
	_, hub, f, c, _ := codexRemoteAskFixture(t)
	up := func(ready bool) { c.mu.Lock(); c.ready = ready; c.finished = map[string]bool{}; c.mu.Unlock() }
	connected := func(ready bool, answer *bool) {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		hub.answer = func(proto.Interaction) proto.Resolution { up(ready); return proto.Resolution{Allow: answer} }
	}
	asks := func(command string) codexMessage {
		return codexRemoteAskMessage("item/commandExecution/requestApproval", map[string]any{"threadId": remoteRaw, "itemId": command, "command": command})
	}
	connected(false, &allow)
	c.request(asks("one"), false)
	waitFor(t, "the answer that could not go", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.asks) == 0 && codexRemoteKept(c, asks("one"))
	})
	if f.replyCount() != 0 {
		t.Fatal("answered over a connection that was gone")
	}
	other := !allow
	connected(true, &other)
	return c, hub, func(command string) (codexMessage, string) {
		up(true)
		before := f.replyCount()
		c.request(asks(command), false)
		waitFor(t, "the answer to "+command, func() bool { return f.replyCount() == before+1 })
		f.mu.Lock()
		defer f.mu.Unlock()
		return asks(command), string(f.replies[before].Result)
	}
}

func codexRemoteKept(c *codexRemote, m codexMessage) bool {
	_, ok := c.n.codices.kept.Answer(codexask.RemoteRequest{Request: codexask.Request{ThreadID: remoteRaw}}, codexRequestKey(m.ID), m.Params)
	return ok
}

// The next connection is asked the same, in the same words, and passes the answer on. The owner is not asked again.
func TestCodexRemoteAnswerOutlivesItsConnection(t *testing.T) {
	c, hub, again := codexRemoteLostAnswer(t, false)
	m, reply := again("one")
	if len(hub.interactions()) != 1 || !strings.Contains(reply, `"decline"`) || !codexRemoteKept(c, m) {
		t.Fatalf("Codex was told %s after %d cards", reply, len(hub.interactions()))
	}
	codexRemoteAskEvent(c, "serverRequest/resolved", map[string]any{"requestId": 17})
	if codexRemoteKept(c, m) {
		t.Fatal("Codex has the answer and it is still kept")
	}
}

// The same number on another command is another question: a permission for the first one is never the answer to it.
func TestCodexRemoteKeptPermissionIsForItsOwnCommandOnly(t *testing.T) {
	_, hub, again := codexRemoteLostAnswer(t, true)
	for i, command := range []string{"another", "one"} { // then the one that the number stood for before
		if _, reply := again(command); len(hub.interactions()) != i+2 || !strings.Contains(reply, `"decline"`) {
			t.Fatalf("%s: Codex was told %s after %d cards", command, reply, len(hub.interactions()))
		}
	}
}

// Two connections list the thread, as when one app-server is recorded twice. Nobody can tell then which one drives it,
// but the one that was asked can still pass the answer on.
func TestCodexRemoteAnswerGoesToTheConnectionThatAsked(t *testing.T) {
	n, hub, f, c, id := codexRemoteAskFixture(t)
	other, _ := connectRemoteFixture(t, n, c.spec.Home, "asks-again", remoteRaw)
	if _, _, err := n.codexOwner(id); !errors.Is(err, errCodexMultipleOwners) {
		t.Fatalf("the thread has one owner (%v); the test needs two", err)
	}
	yes := true
	m := codexRemoteAskMessage("item/commandExecution/requestApproval", map[string]any{"threadId": remoteRaw, "itemId": "command", "command": "go test ./..."})
	if _, result := codexRemoteAskAnswer(t, hub, f, c, m, proto.Resolution{Allow: &yes}); result["decision"] != "accept" || other.replyCount() != 0 {
		t.Fatalf("the connection that was asked said %v, the other answered %d times", result["decision"], other.replyCount())
	}
}

// Codex took the question back: that is no answer gone missing.
func TestCodexRemoteAskTakenBackIsNotReported(t *testing.T) {
	n, hub, f, c, _ := codexRemoteAskFixture(t)
	said := &syncBuffer{}
	n.logger = log.New(said, "", 0)
	hold := make(chan struct{})
	hub.mu.Lock()
	hub.answer = func(proto.Interaction) proto.Resolution { <-hold; return proto.Resolution{} }
	hub.mu.Unlock()
	c.request(codexRemoteAskMessage("item/commandExecution/requestApproval", map[string]any{"threadId": remoteRaw, "command": "go test ./..."}), false)
	codexRemoteAskEvent(c, "serverRequest/resolved", map[string]any{"requestId": 17})
	close(hold)
	waitFor(t, "the question let go", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.asks) == 0 })
	if f.replyCount() != 0 || strings.Contains(said.String(), "left unanswered") {
		t.Fatalf("a question taken back was answered or reported: %q", said.String())
	}
}

func codexRemoteAskEvent(c *codexRemote, method string, params map[string]any) {
	params["threadId"] = remoteRaw
	data, _ := json.Marshal(params)
	c.message(codexMessage{Method: method, Params: data})
}

func codexRemotePendingPlan(t *testing.T, c *codexRemote, hub *fakeHub) {
	t.Helper()
	codexRemoteAskEvent(c, "turn/started", map[string]any{"turn": map[string]any{"id": "planning"}})
	item := map[string]any{"turnId": "planning", "item": map[string]any{"type": "plan", "id": "plan-1", "text": "1. Inspect the change.\n2. Run the checks."}}
	codexRemoteAskEvent(c, "item/completed", item)
	codexRemoteAskEvent(c, "item/completed", item)
	codexRemoteAskEvent(c, "item/completed", map[string]any{"turnId": "planning", "item": map[string]any{"type": "userMessage", "id": "refused", "clientId": prompts.RefusalID + "planning:c1"}})
	if len(hub.interactions()) != 0 {
		t.Fatal("plan was offered before its turn completed")
	}
	codexRemoteAskEvent(c, "turn/completed", map[string]any{"turn": map[string]any{"id": "planning", "status": "completed"}})
	waitFor(t, "plan confirmation card", func() bool { return len(hub.interactions()) == 1 })
}

func codexRemotePlanRead(status, latest string) map[string]any {
	turns := []map[string]string{{"id": "planning", "status": "completed"}}
	if latest != "planning" {
		turns = append(turns, map[string]string{"id": latest, "status": "completed"})
	}
	return map[string]any{"thread": map[string]any{"id": remoteRaw, "status": map[string]string{"type": status}, "turns": turns}}
}

func TestCodexRemotePlanConfirmation(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name string
		res  proto.Resolution
	}{
		{"approve", proto.Resolution{Approve: &yes}},
		{"revise", proto.Resolution{Approve: &no, Feedback: "Make the change smaller."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub, f, c, id := codexRemoteAskFixture(t)
			n.state.put(id, sessionState{AppMode: "plan", PlanThen: "default"})
			answers := make(chan proto.Resolution, 1)
			t.Cleanup(func() { close(answers) })
			hub.answers(func(proto.Interaction) proto.Resolution { return <-answers })
			f.responds(func(method string, p map[string]any) (any, bool) {
				if method == "thread/read" && p["includeTurns"] == true {
					return codexRemotePlanRead("idle", "planning"), true
				}
				if method == "thread/prepareApprovedPlan" {
					return map[string]any{"prompt": "Execute the approved plan."}, true
				}
				return nil, false
			})
			codexRemotePendingPlan(t, c, hub)
			ix := hub.interactions()[0]
			if ix.Kind != proto.IxPlan || ix.ToolName != "ExitPlanMode" || ix.Agent != "codex" || ix.SessionID != id || ix.ToolUseID != "plan-1" || ix.Plan != "1. Inspect the change.\n2. Run the checks." || ix.PlanThen != "default" {
				t.Fatalf("plan card: %+v", ix)
			}
			if f.count("thread/prepareApprovedPlan") != 0 || f.count("turn/start") != 0 {
				t.Fatal("plan continued before approval")
			}
			answers <- tc.res
			waitFor(t, "plan continuation", func() bool {
				c.mu.Lock()
				defer c.mu.Unlock()
				return f.count("turn/start") == 1 && !c.threads[remoteRaw].startingPersonaTurn
			})
			turn := f.sent("turn/start")[0]
			text := turn["input"].([]any)[0].(map[string]any)["text"].(string)
			if turn["threadId"] != remoteRaw || f.count("turn/steer") != 0 {
				t.Fatalf("plan continuation went to another turn: %v", turn)
			}
			if tc.name == "approve" {
				prepared := f.sent("thread/prepareApprovedPlan")
				wantMode := map[string]any{"mode": "default", "settings": map[string]any{"model": "example", "reasoning_effort": "high"}}
				st, _ := n.state.get(id)
				if len(prepared) != 1 || prepared[0]["threadId"] != remoteRaw || prepared[0]["markdown"] != ix.Plan || text != "Execute the approved plan." ||
					!reflect.DeepEqual(turn["collaborationMode"], wantMode) || st.AppMode != "default" || turn["approvalPolicy"] != "on-request" {
					t.Fatalf("approved plan: prepared=%v turn=%v", prepared, turn)
				}
			} else if f.count("thread/prepareApprovedPlan") != 0 || !strings.Contains(text, tc.res.Feedback) || turn["collaborationMode"] != nil {
				t.Fatalf("plan revision: %v", turn)
			}
			if len(hub.interactions()) != 1 {
				t.Fatal("duplicate plan item opened another confirmation")
			}
		})
	}
}

func TestCodexRemotePlanDismissedOnComputerActivity(t *testing.T) {
	for _, method := range []string{"turn/started", "item/started", "thread/closed", "thread/archived", "thread/reverted"} {
		t.Run(method, func(t *testing.T) {
			n, hub, f, c, id := codexRemoteAskFixture(t)
			answers := make(chan proto.Resolution, 1)
			t.Cleanup(func() { close(answers) })
			hub.answers(func(proto.Interaction) proto.Resolution { return <-answers })
			codexRemotePendingPlan(t, c, hub)
			params := map[string]any{}
			if method == "turn/started" {
				params["turn"] = map[string]any{"id": "computer-turn"}
			} else if method == "item/started" {
				params["item"] = map[string]any{"type": "userMessage", "id": "computer-input"}
			}
			codexRemoteAskEvent(c, method, params)
			waitFor(t, "plan card withdrawn", func() bool { return !n.activeAsks.Active(id) })
			c.mu.Lock()
			plan := c.threads[remoteRaw].plan
			c.mu.Unlock()
			if plan != nil {
				t.Fatal("computer activity retained the old plan")
			}
			yes := true
			answers <- proto.Resolution{Approve: &yes}
			if f.count("thread/prepareApprovedPlan") != 0 || f.count("turn/start") != 0 || f.count("turn/steer") != 0 {
				t.Fatal("late approval continued a plan already decided on the computer")
			}
		})
	}
}

func TestCodexRemotePlanRechecksDaemonBeforeContinuation(t *testing.T) {
	for _, tc := range []struct {
		name, status, latest string
		wantPrepare          int
		freshThread          bool
	}{
		{"unloaded", "notLoaded", "planning", 0, false},
		{"active", "active", "planning", 0, false},
		{"newer completed turn", "idle", "newer", 0, false},
		{"newer turn after prepare", "idle", "newer", 1, false},
		{"fresh thread does not preempt verification", "idle", "newer", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, hub, f, c, _ := codexRemoteAskFixture(t)
			yes := true
			hub.answers(func(proto.Interaction) proto.Resolution { return proto.Resolution{Approve: &yes} })
			read := make(chan struct{}, 2)
			f.responds(func(method string, p map[string]any) (any, bool) {
				switch {
				case method == "thread/read" && p["includeTurns"] == true:
					read <- struct{}{}
					if tc.freshThread {
						cwd := threadOf(c, remoteRaw).cwd
						codexRemoteAskEvent(c, "thread/started", map[string]any{"thread": map[string]string{"id": remoteOther, "cwd": cwd}})
					}
					if tc.wantPrepare == 1 && f.count("thread/prepareApprovedPlan") == 0 {
						return codexRemotePlanRead("idle", "planning"), true
					}
					return codexRemotePlanRead(tc.status, tc.latest), true
				case method == "thread/prepareApprovedPlan":
					return map[string]any{"prompt": "Implement the plan."}, true
				}
				return nil, false
			})
			codexRemotePendingPlan(t, c, hub)
			waitFor(t, "plan history checked", func() bool { return len(read) == 1+tc.wantPrepare })
			waitFor(t, "plan decision finished", func() bool { return threadOf(c, remoteRaw).plan == nil })
			if f.count("thread/prepareApprovedPlan") != tc.wantPrepare || f.count("turn/start") != 0 || f.count("turn/steer") != 0 {
				t.Fatal("stale plan executed")
			}
		})
	}
}

// lateLook runs look at the first Err after it is armed.
type lateLook struct {
	context.Context
	armed atomic.Bool
	look  func()
}

func (l *lateLook) Err() error {
	if l.armed.CompareAndSwap(true, false) {
		l.look()
	}
	return l.Context.Err()
}

// A confirmed plan and another session's message are not sent to a thread that works. The plan is looked at again
// together with the start of its turn: a turn begun on the computer right after the check before that still stops it.
func TestCodexRemoteGivesWayToATurn(t *testing.T) {
	for name, want := range map[string]error{"plan": errCodexPlanSuperseded, "plan, at the last moment": errCodexPlanSuperseded, "another session": a2aBusy()} {
		t.Run(name, func(t *testing.T) {
			n, hub, f, c, id := codexRemoteAskFixture(t)
			hub.answers(func(proto.Interaction) proto.Resolution { <-t.Context().Done(); return proto.Resolution{} })
			codexRemotePendingPlan(t, c, hub)
			ctx := &lateLook{Context: context.WithValue(t.Context(), codexPlanDecisionKey{}, codexPlanDecision{owner: c, plan: threadOf(c, remoteRaw).plan}),
				look: func() {
					codexRemoteAskEvent(c, "turn/started", map[string]any{"turn": map[string]any{"id": "computer"}})
				}}
			f.responds(func(method string, p map[string]any) (any, bool) {
				ctx.armed.Store(method == "thread/read" && p["includeTurns"] == true)
				return codexRemotePlanRead("idle", "planning"), method == "thread/read"
			})
			if want != errCodexPlanSuperseded {
				ctx.Context = context.WithValue(t.Context(), a2aIdleKey{}, false)
			}
			if name != "plan, at the last moment" {
				ctx.look()
			}
			if err := n.sendCodex(ctx, id, "go on", nil); err == nil || err.Error() != want.Error() || f.count("turn/start")+f.count("turn/steer")+f.count("thread/queue/add") != 0 {
				t.Fatalf("the thread's turn was not left alone: %v", err)
			}
		})
	}
}

func TestCodexRemotePlanFallback(t *testing.T) {
	for _, tc := range []struct {
		name, recorded, mode, approval, sandbox string
		prepareError, turnError                 int
		paginated                               bool
	}{
		{name: "older daemon", mode: "default", prepareError: -32601},
		{name: "invalid recorded mode", recorded: "plan", mode: "default", prepareError: -32601},
		{name: "recorded edits", recorded: "acceptEdits", mode: "acceptEdits", approval: "untrusted", sandbox: "workspaceWrite", prepareError: -32601},
		{name: "recorded bypass", recorded: proto.ModeBypass, mode: proto.ModeBypass, approval: "never", sandbox: "dangerFullAccess"},
		{name: "paginated history", mode: "default", paginated: true},
		{name: "explicit prepare rejection", mode: "default", prepareError: -32602},
		{name: "fallback rejected", mode: "default", prepareError: -32601, turnError: -32602},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub, f, c, id := codexRemoteAskFixture(t)
			n.state.put(id, sessionState{PlanThen: tc.recorded})
			yes := true
			hub.answers(func(proto.Interaction) proto.Resolution {
				// The recorded mode on the card wins over a conflicting client answer.
				return proto.Resolution{Approve: &yes, Mode: "auto"}
			})
			f.responds(func(method string, p map[string]any) (any, bool) {
				switch {
				case method == "thread/read" && p["includeTurns"] == true:
					if tc.paginated {
						return map[string]any{"thread": map[string]any{"id": remoteRaw, "historyMode": "paginated", "status": map[string]string{"type": "idle"}}}, true
					}
					return codexRemotePlanRead("idle", "planning"), true
				case method == "thread/turns/list":
					return map[string]any{"data": []map[string]string{{"id": "planning", "status": "completed"}}}, true
				case method == "thread/prepareApprovedPlan":
					if tc.prepareError != 0 {
						return &codexError{Code: tc.prepareError, Message: "prepare rejected"}, true
					}
					return map[string]any{"prompt": "Execute the approved plan."}, true
				case method == "turn/start" && tc.turnError != 0:
					return &codexError{Code: tc.turnError, Message: "continuation rejected"}, true
				}
				return nil, false
			})
			codexRemotePendingPlan(t, c, hub)
			if got := hub.interactions()[0].PlanThen; got != tc.mode {
				t.Fatalf("plan following mode = %q, want %q", got, tc.mode)
			}
			wantError := ""
			if tc.turnError != 0 {
				wantError = "continuation rejected"
			}
			waitFor(t, "plan decision outcome", func() bool {
				current := threadOf(c, remoteRaw)
				if wantError != "" {
					return strings.Contains(current.failure, wantError)
				}
				return current.turn == "turn-1" && !current.startingPersonaTurn
			})
			turns := f.sent("turn/start")
			if len(turns) != 1 || f.count("turn/steer") != 0 {
				t.Fatalf("plan continuation turns: %v", turns)
			}
			turn := turns[0]
			wantText := "Execute the approved plan."
			if tc.prepareError != 0 {
				wantText = "Implement the plan."
			}
			text := turn["input"].([]any)[0].(map[string]any)["text"]
			mode := turn["collaborationMode"].(map[string]any)
			approval, _ := turn["approvalPolicy"].(string)
			sandbox, _ := turn["sandboxPolicy"].(map[string]any)
			if turn["threadId"] != remoteRaw || text != wantText || mode["mode"] != "default" || approval != tc.approval ||
				tc.sandbox != "" && sandbox["type"] != tc.sandbox || tc.sandbox == "" && sandbox != nil {
				t.Fatalf("plan continuation settings: %v", turn)
			}
			if tc.paginated && f.count("thread/turns/list") != 2 {
				t.Fatal("paginated history was not checked before preparing and continuing the plan")
			}
		})
	}
}

func TestCodexRemotePlanExitOmitsReasoningEffortForNoEffortModel(t *testing.T) {
	n, hub, f, c, id := codexRemoteAskFixture(t)
	f.mu.Lock()
	f.models = map[string]any{"data": []any{
		map[string]any{"id": "gpt-5", "model": "gpt-5", "defaultReasoningEffort": "high", "supportedReasoningEfforts": []any{
			map[string]any{"reasoningEffort": "low"}, map[string]any{"reasoningEffort": "high"}}},
		map[string]any{"id": "no-effort-model", "model": "no-effort-model", "supportedReasoningEfforts": []any{}},
	}}
	f.threadModel = "gpt-5"
	f.threadEffort = "high"
	f.reject, f.rejectCode = "thread/settings/update", -32601
	f.response = func(method string, p map[string]any) (any, bool) {
		switch {
		case method == "thread/read" && p["includeTurns"] == true:
			return codexRemotePlanRead("idle", "planning"), true
		case method == "thread/prepareApprovedPlan":
			return map[string]any{"prompt": "Execute the approved plan."}, true
		}
		return nil, false
	}
	f.mu.Unlock()
	c.loadModels()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := n.setModelAndModes(t.Context(), id, "no-effort-model", "", "", false, nil); err != nil {
		t.Fatal(err)
	}
	yes := true
	hub.answers(func(proto.Interaction) proto.Resolution { return proto.Resolution{Approve: &yes} })

	codexRemotePendingPlan(t, c, hub)
	waitFor(t, "plan continuation started", func() bool {
		cur := threadOf(c, remoteRaw)
		return cur.turn == "turn-1" && !cur.startingPersonaTurn
	})
	turns := f.sent("turn/start")
	if len(turns) != 1 {
		t.Fatalf("plan continuation turns = %v", turns)
	}
	turn := turns[0]
	mode, _ := turn["collaborationMode"].(map[string]any)
	settings, _ := mode["settings"].(map[string]any)
	if turn["model"] != "no-effort-model" || settings["model"] != "no-effort-model" {
		t.Fatalf("plan continuation model = %v (settings=%v)", turn["model"], settings)
	}
	if _, hasEffort := settings["reasoning_effort"]; hasEffort {
		t.Fatalf("plan continuation attached stale reasoning_effort for no-effort model: %v", settings)
	}
}
