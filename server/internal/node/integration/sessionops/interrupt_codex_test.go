package sessionops_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func turnInterrupt(turn string) string {
	return `{"threadId":"` + thread + `","turnId":"` + turn + `"}`
}

// stops asks for the interrupt under both names and checks what the manager read and every turn/interrupt s got.
func (s *appServer) stops(t *testing.T, more map[string]any, want reply, sent ...string) {
	t.Helper()
	for _, method := range interruptMethods {
		had := len(s.interrupted())
		if have := s.n.ask(method, thread, more); have != want {
			t.Errorf("%s: the manager read %+v, want %+v", method, have, want)
		}
		if now := s.interrupted()[had:]; !slices.Equal(now, sent) {
			t.Errorf("%s: the app-server got %v, want %v", method, now, sent)
		}
	}
}

// What the manager reads for a thread an app-server runs. A stopped turn is only "ok": Codex says nothing about whether
// the turn ended, and the reply does not claim it is being cancelled either.
func TestInterruptCodexTurn(t *testing.T) {
	ok := reply{result: `{"ok":true}`}
	t.Run("began while connected", func(t *testing.T) {
		n := startNode(t, nil)
		s := n.startAppServer("one", "")
		n.configure(s.as("one"))
		s.joined()
		s.stops(t, nil, notSent("codex_read_only", "没有可停止的已观察轮次"))
		s.begin("turn-1")
		s.stops(t, nil, ok, turnInterrupt("turn-1"))
	})
	t.Run("began before the node connected", func(t *testing.T) {
		n := startNode(t, nil)
		s := n.startAppServer("one", "turn-0")
		n.configure(s.as("one"))
		s.joined()
		s.stops(t, nil, ok, turnInterrupt("turn-0"))
		s.mu.Lock()
		s.refusal = map[string]any{"code": -32600, "message": "no such turn"}
		s.mu.Unlock()
		s.stops(t, nil, reply{message: "codex: no such turn (-32600)"}, turnInterrupt("turn-0"))
	})
}

// An app-server that goes away while it is asked to stop a turn, and one that is gone.
func TestInterruptCodexGone(t *testing.T) {
	for _, method := range interruptMethods {
		t.Run(method, func(t *testing.T) {
			n := startNode(t, nil)
			s := n.startAppServer("one", "turn-1")
			s.hangsUp = true
			n.configure(s.as("one"))
			s.joined()
			s.http.Listener.Close() // it does not come back
			if have, want := n.ask(method, thread, nil), (reply{message: "codex app-server exited"}); have != want {
				t.Errorf("the manager read %+v, want %+v", have, want)
			}
			if have, want := n.ask(method, thread, nil), notSent("codex_read_only", "没有可共享的 app-server 运行入口"); have != want {
				t.Errorf("once it is gone the manager read %+v, want %+v", have, want)
			}
			if sent := s.interrupted(); !slices.Equal(sent, []string{turnInterrupt("turn-1")}) {
				t.Errorf("the app-server got %v, want one interrupt", sent)
			}
		})
	}
}

// Another app-server takes the place of the one that ran the thread. The first still runs, and a turn in it.
func TestInterruptGoesToTheAppServerInPlace(t *testing.T) {
	n := startNode(t, nil)
	before, after := n.startAppServer("before", "turn-1"), n.startAppServer("after", "turn-2")
	n.configure(before.as("one"))
	before.joined()
	n.configure(after.as("one"))
	after.joined()
	after.stops(t, nil, reply{result: `{"ok":true}`}, turnInterrupt("turn-2"))
	if sent := before.interrupted(); len(sent) != 0 {
		t.Errorf("the app-server that was replaced got %v", sent)
	}
}

// Two app-servers both have the thread: neither is asked, unless the manager names one. A route to one the node does not
// have leads nowhere.
func TestInterruptCodexThreadOnTwoAppServers(t *testing.T) {
	n := startNode(t, nil)
	one, two := n.startAppServer("one", "turn-1"), n.startAppServer("two", "turn-2")
	n.configure(one.as("one"), two.as("two"))
	n.untilRow("both routes", thread, func(s proto.Session) bool { return len(s.Routes()) == 2 })
	two.stops(t, nil, notSent("codex_read_only", "仅查看：多个 app-server 声称运行这个会话，不能确定发送目标"))
	two.stops(t, leased(proto.SessionRouteAppServer, "two"), reply{result: `{"ok":true}`}, turnInterrupt("turn-2"))
	two.stops(t, leased(proto.SessionRouteAppServer, "three"), unavailable(proto.SessionRouteAppServer, "three"))
	if sent := one.interrupted(); len(sent) != 0 {
		t.Errorf("the app-server the manager did not name got %v", sent)
	}
}
