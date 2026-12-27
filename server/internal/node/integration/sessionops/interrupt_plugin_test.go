package sessionops_test

import (
	"encoding/json"
	"io"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	interrupt = "session.interrupt"
	chat      = "aaaaaaaa-0000-4000-8000-0000000000c1"
)

// interruptMethods are the names an interrupt reaches the node under: the manager's own, and the owner's own Stop, which
// the node reads as the first one.
var interruptMethods = []string{interrupt, nodeproto.OwnerInterrupt}

// eachInterrupt runs test in both modes under both names, each time on a node of its own.
func eachInterrupt(t *testing.T, test func(t *testing.T, n *testNode, method string)) {
	for _, method := range interruptMethods {
		t.Run(method, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) { test(t, n, method) })
		})
	}
}

// stoppable is a plugin that can interrupt a turn and answers an interrupt with answer.
func stoppable(id string, answer func(*pluginConn) (any, error)) plugin {
	return plugin{id: id, caps: map[string]bool{"interrupt": true}, answer: func(c *pluginConn, method string, _ json.RawMessage) (any, error) {
		if method == interrupt && answer != nil {
			return answer(c)
		}
		return map[string]any{"ok": true}, nil
	}}
}

// errBusy is an error of a plugin's own, with every field the manager may read.
var errBusy = &rpc.Error{Code: "busy", Message: "not now", Data: json.RawMessage(`{"retry":true}`)}

// away is the refusal of a node that started less than a minute ago: it takes a plugin that is not there for restarting.
func away(name string) reply {
	return notSent("runtime_away", i18n.T(i18n.Default, "rpc-errors.runtime_away_restarting", i18n.Args{"app": name}))
}

// dropped are the two replies for a plugin whose connection ended while it was being asked: a node that waited for the
// answer says the connection dropped, one whose write had not returned yet says why the connection was closed. Neither
// says that nothing was sent.
func dropped(why string) []reply { return []reply{{message: rpc.ErrDropped.Error()}, {message: why}} }

// oneOf is have when it is one of the replies the manager may read, else the first of them.
func oneOf(have reply, may []reply) reply {
	if slices.Contains(may, have) {
		return have
	}
	return may[0]
}

// got fails the test unless the manager read want, and each connection was sent exactly the interrupts named for it.
func got(t *testing.T, have, want reply, sent map[*pluginConn]int) {
	t.Helper()
	if have != want {
		t.Errorf("the manager read %+v, want %+v", have, want)
	}
	for c, times := range sent {
		if asked := c.asked(interrupt); len(asked) != times {
			t.Errorf("a connection of %s was sent %d interrupts %v, want %d", c.id, len(asked), asked, times)
		}
	}
}

// What the manager reads for a turn running in a plugin: whether it ended or is still being cancelled, the plugin's own
// error as it is, and a refusal that never reaches a plugin which did not declare the operation.
func TestInterruptPluginTurn(t *testing.T) {
	const running = `{"reason":"interrupt","session_id":"` + chat + `","source":"rpc_interrupt"}`
	for _, c := range []struct {
		name string
		can  bool
		says any
		err  error
		more map[string]any
		sent string // what the plugin is asked, "" nothing
		want reply
	}{
		{name: "ended", can: true, says: map[string]any{"ok": true, "settled": true}, sent: running,
			want: reply{result: `{"ok":true,"settled":true}`}},
		{name: "still ending", can: true, says: map[string]any{"ok": true}, sent: running,
			want: reply{result: `{"ok":true,"state":"cancelling"}`}},
		{name: "a person's stop", can: true, says: map[string]any{"ok": true}, more: map[string]any{"interactive": true},
			sent: `{"interactive":true,"reason":"interactive_stop","session_id":"` + chat + `","source":"user_interrupt"}`, want: reply{result: `{"ok":true,"state":"cancelling"}`}},
		{name: "refused by the plugin", can: true, err: errBusy,
			sent: running, want: reply{code: "busy", message: "not now", data: `{"retry":true}`}},
		{name: "not declared", want: reply{code: "unsupported", message: "unsupported: acme 的会话不支持中断"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				p := stoppable("acme", func(*pluginConn) (any, error) { return c.says, c.err })
				p.caps["interrupt"] = c.can
				acme := n.connect(p)
				acme.list(chat)
				if n.drivers != nil {
					if _, ok := n.drivers.DescriptorByFamily("acme"); !ok {
						t.Fatal("a resident node did not register the plugin's driver")
					}
				}
				var want []string
				for _, method := range interruptMethods {
					got(t, n.ask(method, chat, c.more), c.want, nil)
					if c.sent != "" {
						want = append(want, c.sent)
					}
					if asked := acme.asked(interrupt); !slices.Equal(asked, want) {
						t.Errorf("%s: the plugin was asked %v, want %v", method, asked, want)
					}
				}
			})
		})
	}
}

// A plugin that left is not there to stop anything: the manager reads that nothing was sent. One that leaves while it
// is being asked may have stopped the turn: the manager reads that the connection dropped, not that nothing was sent.
func TestInterruptPluginGone(t *testing.T) {
	eachInterrupt(t, func(t *testing.T, n *testNode, method string) {
		acme := n.connect(stoppable("acme", func(c *pluginConn) (any, error) { return nil, c.conn.Close() }))
		acme.list(chat)
		have := n.ask(method, chat, nil)
		got(t, have, oneOf(have, dropped(io.EOF.Error())), map[*pluginConn]int{acme: 1})
		n.untilRow("the plugin's session to leave the list", chat, func(s proto.Session) bool { return s.SessionID == "" })
		got(t, n.ask(method, chat, nil), away("acme"), map[*pluginConn]int{acme: 1})
	})
}

// The same plugin process connects again before its earlier connection closed: from its hello on, before it lists
// anything and after, only the new connection is asked.
func TestInterruptGoesToTheReconnectedPlugin(t *testing.T) {
	eachInterrupt(t, func(t *testing.T, n *testNode, method string) {
		p := stoppable("acme", nil)
		before := n.connect(p)
		before.list(chat)
		after := n.connect(p)
		want := reply{result: `{"ok":true,"state":"cancelling"}`}
		got(t, n.ask(method, chat, nil), want, map[*pluginConn]int{before: 0, after: 1})
		after.list(chat)
		got(t, n.ask(method, chat, nil), want, map[*pluginConn]int{before: 0, after: 2})
	})
}

// A plugin reconnects while its earlier connection is being asked, either to stop the turn or, for a session nobody
// lists, whether it has the session. Neither request is carried over to the new connection.
func TestInterruptIsNotCarriedOverAReconnect(t *testing.T) {
	for _, c := range []struct {
		name   string
		during string // the request the earlier connection never answers
		sent   int    // the interrupts it got
		may    []reply
	}{
		{"while it stops the turn", interrupt, 1, dropped("the runtime reconnected")},
		{"while it is asked for the session", "session.items", 0, []reply{away("acme")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachInterrupt(t, func(t *testing.T, n *testNode, method string) {
				asked, over := make(chan struct{}, 1), make(chan struct{})
				p := stoppable("acme", nil)
				answer := p.answer
				p.answer = func(from *pluginConn, method string, params json.RawMessage) (any, error) {
					if method == c.during {
						asked <- struct{}{}
						<-over
					}
					return answer(from, method, params)
				}
				before := n.connect(p)
				defer close(over)
				if c.during == interrupt {
					before.list(chat)
				}
				replied := make(chan reply, 1)
				go func() { replied <- n.ask(method, chat, nil) }()
				select {
				case <-asked:
				case r := <-replied:
					t.Fatalf("%s was not asked: the manager read %+v", c.during, r)
				}
				p.answer = answer
				after := n.connect(p)
				have := <-replied
				got(t, have, oneOf(have, c.may), map[*pluginConn]int{before: c.sent, after: 0})
			})
		})
	}
}

// Another plugin runs the session now. The one that had it is still connected, and still lists it, but is not asked.
func TestInterruptGoesToThePluginThatTookTheSession(t *testing.T) {
	eachInterrupt(t, func(t *testing.T, n *testNode, method string) {
		had, has := n.connect(stoppable("had", nil)), n.connect(stoppable("has", nil))
		had.list(chat)
		has.list(chat)
		want := reply{result: `{"ok":true,"state":"cancelling"}`}
		got(t, n.ask(method, chat, nil), want, map[*pluginConn]int{had: 0, has: 1})
		got(t, n.ask(method, chat, leased(proto.SessionRouteRuntime, "has/"+chat)), want, map[*pluginConn]int{had: 0, has: 2})
		// Once the first plugin no longer runs it, the route the manager held to it leads nowhere, not to the other one.
		had.list("bbbbbbbb-0000-4000-8000-0000000000c2")
		got(t, n.ask(method, chat, leased(proto.SessionRouteRuntime, "had/"+chat)), unavailable(proto.SessionRouteRuntime, "had/"+chat),
			map[*pluginConn]int{had: 0, has: 2})
	})
}
