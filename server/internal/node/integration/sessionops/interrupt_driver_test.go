package sessionops_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/remotedriver"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// cancelling is what the manager reads when a plugin acknowledged an interrupt of a turn that has not ended yet.
var cancelling = reply{result: `{"ok":true,"state":"cancelling"}`}

// Another plugin took the session, and the one that had it still runs it too. The manager chose the route to that one,
// so that one is asked: a route the manager names is followed, not corrected.
func TestInterruptFollowsTheRouteToThePluginThatHadTheSession(t *testing.T) {
	eachInterrupt(t, func(t *testing.T, n *testNode, method string) {
		had, has := n.connect(stoppable("had", nil)), n.connect(stoppable("has", nil))
		had.list(chat)
		has.list(chat)
		got(t, n.ask(method, chat, leased(proto.SessionRouteRuntime, "had/"+chat)), cancelling, map[*pluginConn]int{had: 1, has: 0})
	})
}

// Two processes of one plugin are connected at once. A capability registry has room for the later one only; the turn is
// stopped by the one that runs it.
func TestInterruptGoesToTheProcessThatRunsTheSession(t *testing.T) {
	eachInterrupt(t, func(t *testing.T, n *testNode, method string) {
		p := stoppable("acme", nil)
		p.many = true
		runs, later := n.connect(p), n.connect(p)
		runs.list(chat)
		later.list("bbbbbbbb-0000-4000-8000-0000000000c2")
		got(t, n.ask(method, chat, nil), cancelling, map[*pluginConn]int{runs: 1, later: 0})
	})
}

// A plugin says hello again on the same connection. What it can do is what it said last, for the manager's request and
// for the driver a resident node registered.
func TestInterruptFollowsTheLastHello(t *testing.T) {
	eachInterrupt(t, func(t *testing.T, n *testNode, method string) {
		p := stoppable("acme", nil)
		p.caps["interrupt"] = false
		acme := n.connect(p)
		acme.list(chat)
		cannot := reply{code: "unsupported", message: "unsupported: acme 的会话不支持中断"}
		got(t, n.ask(method, chat, nil), cannot, map[*pluginConn]int{acme: 0})

		p.caps["interrupt"] = true
		acme.hello(p)
		got(t, n.ask(method, chat, nil), cancelling, map[*pluginConn]int{acme: 1})
		if n.drivers != nil {
			registered, _ := n.drivers.Interrupters.Lookup(agentexec.AdapterKey{Family: "acme", Protocol: agentexec.ProtocolCLI})
			driver, ok := registered.(*remotedriver.Driver)
			if !ok || !driver.Capabilities().Has(remotedriver.CapInterrupt) {
				t.Errorf("the registered driver is %v, want one that can interrupt", registered)
			}
		}

		p.caps["interrupt"] = false
		acme.hello(p)
		got(t, n.ask(method, chat, nil), cannot, map[*pluginConn]int{acme: 1})
	})
}

// assistantOn is a plugin that runs assistant conversations and declares an interrupt only when can is set, with one
// conversation whose turn is running.
func (n *testNode) assistantOn(id string, can bool, answer func(method string) (any, error)) (c *pluginConn, conversation string) {
	n.t.Helper()
	conversation = "session-a1"
	dir := filepath.Join(filepath.Dir(n.socket), "assistant")
	p := plugin{id: id, caps: map[string]bool{"start": true, "send": true, "assistant": true, "interrupt": can}}
	p.answer = func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": conversation, "cwd": dir, "status": proto.StatusIdle}}, nil
		}
		return answer(method)
	}
	c = n.connect(p)
	n.must("assistant.send", map[string]any{"launcher": id, "cwd": dir, "text": "hello"})
	c.list(conversation)
	return c, conversation
}

// A plugin that did not declare an interrupt. The manager's own request is refused (TestInterruptPluginTurn). The other
// two callers differ, and each stays as it is: an assistant conversation's turn, and a turn another session breaks into,
// are put to the plugin all the same and get its answer; a message that would break in is refused before it is asked.
func TestInterruptNotDeclaredByEachCaller(t *testing.T) {
	refused := func(method string) (any, error) {
		if method == interrupt {
			return nil, errBusy
		}
		return map[string]any{"ok": true}, nil
	}
	accepted := func(string) (any, error) { return map[string]any{"ok": true}, nil }
	breakIn := map[string]any{"text": "now", "client_msg_id": "m-1", "a2a_priority": "p0", "a2a_interrupt": true}
	for _, c := range []struct {
		name   string
		method string
		more   map[string]any
		answer func(string) (any, error)
		sent   int
		want   reply
	}{
		{"an assistant conversation", interrupt, nil, accepted, 1, reply{result: `{"ok":true}`}},
		{"an assistant conversation, refused by the plugin", interrupt, nil, refused, 1, reply{code: "busy", message: "not now", data: `{"retry":true}`}},
		{"another session's urgent message", "session.a2a.send", breakIn, accepted, 1, reply{code: "a2a_turn_interrupted"}},
		{"a message that breaks in", "session.send", map[string]any{"text": "now", "steer": true}, accepted, 0, reply{code: "steer_interrupt_failed"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				acme, conversation := n.assistantOn("acme", false, c.answer)
				have := n.ask(c.method, conversation, c.more)
				if c.want.code != "" && c.want.message == "" { // the words of these two are not the interrupt's
					have.message, have.data = "", ""
				}
				got(t, have, c.want, map[*pluginConn]int{acme: c.sent})
			})
		})
	}
}

// What each caller tells the plugin about who asked and why. The manager's own words are cleaned and passed on for a
// plugin's session. An assistant conversation's stop names the assistant, whatever the manager said.
func TestInterruptSaysWhoAskedAndWhy(t *testing.T) {
	words := map[string]any{"source": " phone app\n", "reason": "too slow"}
	breakIn := map[string]any{"text": "now", "client_msg_id": "m-1", "a2a_priority": "p0", "a2a_interrupt": true}
	ended := func(string) (any, error) { return map[string]any{"ok": true, "settled": true}, nil }
	for _, c := range []struct {
		name, method   string
		assistant      bool
		more           map[string]any
		reason, source string
	}{
		{"the manager", interrupt, false, nil, "interrupt", "rpc_interrupt"},
		{"the manager, in its own words", interrupt, false, words, "too_slow", "phone_app"},
		{"the manager, with a source alone", interrupt, false, map[string]any{"source": "phone"}, "interrupt", "phone"},
		{"an assistant conversation", interrupt, true, words, "assistant_stop", "user_interrupt"},
		{"another session's urgent message", "session.a2a.send", true, breakIn, "urgent_delivery", "a2a_urgent"},
		{"a message that breaks in", "session.send", true, map[string]any{"text": "now", "steer": true}, "steer_interrupt", "steer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				var acme *pluginConn
				id := chat
				if c.assistant {
					acme, id = n.assistantOn("acme", true, ended)
				} else {
					acme = n.connect(stoppable("acme", nil))
					acme.list(id)
				}
				n.ask(c.method, id, c.more)
				want := []string{`{"reason":"` + c.reason + `","session_id":"` + id + `","source":"` + c.source + `"}`}
				if asked := acme.asked(interrupt); !slices.Equal(asked, want) {
					t.Errorf("the plugin was asked %v, want %v", asked, want)
				}
			})
		})
	}
}

// The parameters are those nodekit.InterruptParams builds, which the visitor's cleanup still sends: one rule cleans and
// bounds the words, whichever way they go.
func TestInterruptParametersAreTheSharedOnes(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme := n.connect(stoppable("acme", nil))
		acme.list(chat)
		var want []string
		for _, word := range []string{"", " \t", "plain", "a b\nc", "中断", strings.Repeat("x", 80), `"quoted"<&>`} {
			for _, interactive := range []bool{false, true} {
				got(t, n.ask(interrupt, chat, map[string]any{"interactive": interactive, "source": word, "reason": word}), cancelling, nil)
				source, reason := nodekit.ResolveInterruptMeta(interactive, word, word)
				params, err := json.Marshal(nodekit.InterruptParams(chat, interactive, source, reason))
				if err != nil {
					t.Fatal(err)
				}
				want = append(want, string(params))
			}
		}
		if asked := acme.asked(interrupt); !slices.Equal(asked, want) {
			t.Errorf("the plugin was asked %v, want %v", asked, want)
		}
	})
}

// A message breaks into an assistant conversation. While the node gathers what goes with the message, another plugin
// takes the conversation. The interrupt was meant for the turn of the plugin that had it: neither is asked, and the
// message is not sent.
func TestInterruptIsCheckedAgainBeforeItIsSent(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		accepted := func(string) (any, error) { return map[string]any{"ok": true, "settled": true}, nil }
		had, conversation := n.assistantOn("had", true, accepted)
		has := n.connect(stoppable("has", nil))
		sends := len(had.asked("session.send"))
		gathering, taken := make(chan struct{}, 1), make(chan struct{})
		n.mu.Lock()
		n.asked = func(method string) {
			if method == "assistant.context" {
				select {
				case gathering <- struct{}{}:
				default:
				}
				<-taken
			}
		}
		n.mu.Unlock()
		replied := make(chan reply, 1)
		go func() { replied <- n.ask("session.send", conversation, map[string]any{"text": "now", "steer": true}) }()
		select {
		case <-gathering:
		case r := <-replied:
			t.Fatalf("the manager was not asked for the context: it read %+v", r)
		}
		has.list(conversation)
		close(taken)
		if have := <-replied; have.code != "steer_interrupt_failed" {
			t.Errorf("the manager read %+v, want steer_interrupt_failed", have)
		}
		got(t, reply{}, reply{}, map[*pluginConn]int{had: 0, has: 0})
		if sent := slices.Concat(had.asked("session.send")[sends:], has.asked("session.send")); len(sent) != 0 {
			t.Errorf("the message was sent: %v", sent)
		}
	})
}
