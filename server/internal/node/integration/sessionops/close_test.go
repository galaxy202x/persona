package sessionops_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const (
	closing   = "session.close"
	idleClose = "session.retire_guarded"
)

// closable is a plugin that can close a session, and take it up again, and answers a close with answer; nil accepts it.
func closable(id string, answer func(*pluginConn) (any, error)) plugin {
	return plugin{id: id, caps: map[string]bool{"send": true, "interrupt": true, "close": true, "reversible_close": true},
		answer: func(c *pluginConn, method string, _ json.RawMessage) (any, error) {
			if method == closing && answer != nil {
				return answer(c)
			}
			return map[string]any{"ok": true}, nil
		}}
}

// closedWith fails the test unless the connection was asked to close with exactly these parameters.
func closedWith(t *testing.T, c *pluginConn, want ...string) {
	t.Helper()
	if have := c.asked(closing); !slices.Equal(have, want) {
		t.Errorf("%s was asked to close with\n%s\nwant\n%s", c.id, strings.Join(have, "\n"), strings.Join(want, "\n"))
	}
}

const closeChat = `{"reason":"close","session_id":"` + chat + `","source":"session_close"}`

// stopCause is why the node says session id does not run.
func (n *testNode) stopCause(id string) string {
	n.t.Helper()
	have := n.ask("session.info", id, nil)
	var info struct {
		Cause string `json:"stop_cause"`
	}
	if json.Unmarshal([]byte(have.result), &info) != nil {
		n.t.Fatalf("session.info: %+v", have)
	}
	return info.Cause
}

// stays fails the test unless the manager still sees session id. A list asked for now shows every change before it.
func (n *testNode) stays(id string) {
	n.t.Helper()
	if have := n.call("sessions.list", map[string]any{}); !strings.Contains(have.result, id) {
		n.t.Errorf("%s left the list: %+v", id, have)
	}
}

func (n *testNode) leaves(id string) {
	n.t.Helper()
	n.untilRow(id+" to leave the list", id, func(s proto.Session) bool { return s.SessionID == "" })
}

// What the manager reads for each answer of a plugin, and what becomes of the session: it leaves the list as closed by
// the user, or stays as it was. An error is the plugin's own; unlike a message's, it does not say what was delivered. A
// close is not remembered: asked again, the plugin is asked again.
func TestClosePluginAnswers(t *testing.T) {
	for _, c := range []struct {
		name string
		says any
		err  error
		want reply
	}{
		{"closed", map[string]any{"ok": true}, nil, delivered},
		{"ok false", map[string]any{"ok": false}, nil, delivered},
		{"with a token", map[string]any{"ok": true, "retirement_token": " t-1 "}, nil, reply{result: `{"ok":true,"retirement_token":"t-1"}`}},
		{"refused", nil, errBusy, reply{code: "busy", message: "not now", data: `{"retry":true}`}},
		{"failed without a code", nil, &rpc.Error{Message: "boom"}, reply{message: "boom"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				acme := n.connect(closable("acme", func(*pluginConn) (any, error) { return c.says, c.err }))
				acme.list(chat)
				read(t, n.ask(closing, chat, nil), c.want)
				cause := "user"
				if c.err == nil {
					n.leaves(chat)
				} else {
					n.stays(chat)
					cause = ""
				}
				if have := n.stopCause(chat); have != cause {
					t.Errorf("the session's stop cause is %q, want %q", have, cause)
				}
				read(t, n.ask(closing, chat, nil), c.want)
				closedWith(t, acme, closeChat, closeChat)
			})
		})
	}
}

// What a plugin is sent, to the byte. The manager's own words are cleaned and passed on. The version and the questions
// the user saw go along only with a forced close, and no request of the manager's makes a close an idle one.
func TestClosePluginFields(t *testing.T) {
	seen := map[string]any{"expected_rev": 7, "expected_updated_at": "2026-12-27T00:00:00Z", "interaction_id": "q-1", "interaction_ids": []string{"q-1", "q-2"}}
	with := func(more map[string]any) map[string]any {
		all := maps.Clone(seen)
		maps.Copy(all, more)
		return all
	}
	for _, c := range []struct {
		name string
		more map[string]any
		want string
	}{
		{"plain", nil, closeChat},
		{"in the manager's words", map[string]any{"source": " phone app\n", "reason": "too slow"}, `{"reason":"too_slow","session_id":"` + chat + `","source":"phone_app"}`},
		{"with what the user saw", with(map[string]any{"terminal_token": "t"}), closeChat},
		{"said to be idle", with(map[string]any{"idle_retire": true}), closeChat},
		{"forced", map[string]any{"force": true}, `{"force":true,"reason":"force_close","session_id":"` + chat + `","source":"session_close"}`},
		{"forced, with what the user saw", with(map[string]any{"force": true}),
			`{"expected_rev":7,"force":true,"interaction_id":"q-1","interaction_ids":["q-1","q-2"],"reason":"force_close","session_id":"` + chat + `","source":"session_close"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				acme := n.connect(closable("acme", nil))
				acme.lists(chat, proto.StatusBlocked, 7)
				read(t, n.ask(closing, chat, c.more), delivered)
				closedWith(t, acme, c.want)
			})
		})
	}
}

// A forced close is for a session that waits for the user, by what the plugin says now. A plugin that did not declare
// closing is not asked, forced or not.
func TestClosePluginRefused(t *testing.T) {
	busy := notSent("agent_busy", "the Agent is no longer waiting for confirmation")
	unsupported := reply{code: "unsupported", message: "unsupported: acme 的会话不支持从手机关闭"}
	for _, c := range []struct {
		name, status string
		can, force   bool
		want         reply
	}{
		{"forced while it works", proto.StatusWorking, true, true, busy},
		{"forced while it rests", proto.StatusIdle, true, true, busy},
		{"forced once it is done", proto.StatusDone, true, true, busy},
		{"not declared", proto.StatusIdle, false, false, unsupported},
		{"not declared, forced", proto.StatusBlocked, false, true, unsupported},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				p := closable("acme", nil)
				p.caps["close"] = c.can
				acme := n.connect(p)
				acme.lists(chat, c.status, 1)
				read(t, n.ask(closing, chat, map[string]any{"force": c.force}), c.want)
				closedWith(t, acme)
				n.stays(chat)
			})
		})
	}
}

// A plugin that leaves while it closes a session, and one that is gone. The first error names the plugin and does not
// say whether the session was closed.
func TestClosePluginGone(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme := n.connect(closable("acme", func(c *pluginConn) (any, error) { return nil, c.conn.Close() }))
		acme.list(chat)
		have := n.ask(closing, chat, nil)
		if !strings.HasPrefix(have.message, "acme: ") || have.code != "" || have.data != "" {
			t.Errorf("the manager read %+v, want that acme left", have)
		}
		n.leaves(chat)
		read(t, n.ask(closing, chat, nil), away("acme"))
		closedWith(t, acme, closeChat)
	})
}

// While the plugin closes a session it turns to another profile, which has the session too. The close was the first
// one's: the manager is told that it did not go through, and the second one's session stays. An idle close says so in
// its own code.
func TestClosePluginProfileChanges(t *testing.T) {
	for _, c := range []struct{ name, method, code string }{
		{"by the user", closing, "runtime_away"},
		{"while idle", idleClose, "not_retirable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				asked, over := make(chan struct{}, 1), make(chan struct{})
				p := closable("acme", func(*pluginConn) (any, error) {
					asked <- struct{}{}
					<-over
					return map[string]any{"ok": true}, nil
				})
				p.dataDir = filepath.Join(filepath.Dir(n.socket), "one")
				acme := n.connect(p)
				acme.lists(chat, proto.StatusIdle, 1)
				replied := make(chan reply, 1)
				go func() {
					replied <- n.ask(c.method, chat, map[string]any{"runtime_only": true, "has_expected_rev": true, "expected_rev": 1})
				}()
				select {
				case <-asked:
				case r := <-replied:
					t.Fatalf("the plugin was not asked: %+v", r)
				}
				acme.tell("runtime.data_dir", map[string]any{"data_dir": filepath.Join(filepath.Dir(n.socket), "two")})
				acme.lists(chat, proto.StatusIdle, 2)
				close(over)
				read(t, <-replied, reply{code: c.code, message: "runtime profile changed before close completed"})
				n.stays(chat)
			})
		})
	}
}

// A message waits for the one before it while the plugin refuses to close the session: it goes out. (When the plugin
// closes the session it does not: TestSendPluginClosedWhileWaiting.)
func TestCloseRefusedKeepsTheWaitingMessage(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		asked, over := make(chan struct{}, 2), make(chan struct{})
		p := closable("acme", nil)
		p.answer = func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
			switch method {
			case send:
				asked <- struct{}{}
				<-over
			case closing:
				return nil, errBusy
			}
			return map[string]any{"ok": true}, nil
		}
		acme := n.connect(p)
		acme.list(chat)
		first := make(chan reply, 1)
		go func() { first <- n.ask(send, chat, message("m-1")) }()
		<-asked
		second := n.waiting(acme, chat, message("m-2"))
		read(t, n.ask(closing, chat, nil), reply{code: "busy", message: "not now", data: `{"retry":true}`})
		close(over)
		read(t, <-first, delivered)
		read(t, <-second, delivered)
	})
}

// The plugin has not picked up a message for a visitor yet, and holds the credential that came with it. Once the session
// is closed the credential is worth nothing; a close the plugin refused leaves it as it was.
func TestCloseEndsWhatAVisitorWasGiven(t *testing.T) {
	const id = "agy-33333333-4444-4555-8666-777777777777"
	for _, refused := range []bool{false, true} {
		t.Run(map[bool]string{false: "closed", true: "refused"}[refused], func(t *testing.T) {
			connect := builtin(t)
			n := startNodeWith(t, nil, map[string]any{id: map[string]any{"launcher": "agy", "cwd": "/w", "visitor": true}})
			installAgy(t)
			n.configure()
			p := closable("agy", nil)
			for _, can := range []string{"assistant", "assistant_environment", "guest_isolation"} {
				p.caps[can] = true
			}
			p.answer = func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
				if method == closing && refused {
					return nil, errBusy
				}
				return map[string]any{"ok": true, "queued": method == send}, nil
			}
			agy, worker := connect(n, p)
			agy.lists(id, proto.StatusWorking, 1)
			read(t, n.ask(send, id, message("m-1")), queued)
			var sent struct {
				Token  string `json:"guest_token"`
				Policy struct {
					Kind  string   `json:"kind"`
					Tools []string `json:"tools"`
				} `json:"guest_policy"`
			}
			if asked := agy.asked(send); len(asked) != 1 || json.Unmarshal([]byte(asked[0]), &sent) != nil || sent.Token == "" {
				t.Fatalf("the plugin was sent %v, want a message with a credential", asked)
			}
			if have := n.ask(closing, id, nil); (have != delivered) != refused {
				t.Fatalf("the manager read %+v", have)
			}
			err := agy.peer.Call(n.ctx, "session.attest_guest", map[string]any{"session_id": id, "kind": sent.Policy.Kind,
				"tools": sent.Policy.Tools, "guest_token": sent.Token, "worker_pid": worker}, nil)
			switch e, _ := err.(*rpc.Error); {
			case refused && err != nil:
				t.Errorf("after a close that was refused the credential is worth nothing: %v", err)
			case !refused && (e == nil || e.Code != "invalid_guest_token"):
				t.Errorf("after the close the credential still counts: %v", err)
			}
		})
	}
}

// An idle close borrows the same request. It names itself, carries the version the manager saw, hands back the plugin's
// token, and records another cause. The manager's "Archive and close" borrows it as an ordinary one.
func TestCloseWhileIdle(t *testing.T) {
	idle := map[string]any{"runtime_only": true, "has_expected_rev": true, "expected_rev": 3, "expected_updated_at": "2100-01-01T08:00:00+08:00", "stop_cause": proto.StopIdle}
	for _, c := range []struct {
		name, method string
		more         map[string]any
		want, sent   string
		cause        string
		fail         bool
	}{
		{"guarded", idleClose, idle, `{"closed":true,"guard_verified":true,"retirement_token":"t-1"}`,
			`{"expected_rev":3,"expected_updated_at":"2100-01-01T00:00:00Z","idle_retire":true,"reason":"idle_retire","session_id":"` + chat + `","source":"session_close"}`, "idle", false},
		{"archive and close", "session.retire", map[string]any{"close_terminal": true}, `{"closed":true}`, closeChat, "user", false},
		{"archive and close refused", "session.retire", map[string]any{"close_terminal": true}, ``, closeChat, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				acme := n.connect(closable("acme", func(*pluginConn) (any, error) {
					if c.fail {
						return nil, errBusy
					}
					return map[string]any{"ok": true, "retirement_token": "t-1"}, nil
				}))
				acme.lists(chat, proto.StatusIdle, 3)
				have := n.ask(c.method, chat, c.more)
				if c.fail {
					read(t, have, reply{code: "busy", message: "not now", data: `{"retry":true}`})
				} else {
					read(t, have, reply{result: c.want})
				}
				closedWith(t, acme, c.sent)
				if c.fail {
					n.stays(chat)
				} else {
					n.leaves(chat)
				}
				if have := n.stopCause(chat); have != c.cause {
					t.Errorf("the session's stop cause is %q, want %q", have, c.cause)
				}
			})
		})
	}
}

// An idle close is refused before the plugin is asked when the session may be in use, and the plugin's own refusal
// reaches the manager as it is. None of them closes the session.
func TestCloseWhileIdleRefused(t *testing.T) {
	for _, c := range []struct {
		name, status string
		final        bool // the plugin cannot take a closed session up again
		change       func(*testNode)
		rev          int
		want         reply
		asked        int
	}{
		{"works", proto.StatusWorking, false, nil, 3, notSent("not_retirable", "this runtime session is not retirable"), 0},
		{"waits for the user", proto.StatusBlocked, false, nil, 3, notSent("not_retirable", "this runtime session is not retirable"), 0},
		{"moved on", proto.StatusIdle, false, nil, 2, notSent("not_retirable", "session activity version changed"), 0},
		{"just got a message", proto.StatusIdle, false, func(n *testNode) {
			n.must(send, map[string]any{"session_id": chat, "text": "hi"})
		}, 3,
			notSent("not_retirable", "input is pending or was received within the last 10 minutes"), 0},
		{"cannot be taken up again", proto.StatusIdle, true, nil, 3, notSent("not_retirable", "this runtime session is not retirable"), 0},
		{"refused by the plugin", proto.StatusIdle, false, nil, 3, reply{code: "busy", message: "not now", data: `{"retry":true}`}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				p := closable("acme", func(*pluginConn) (any, error) { return nil, errBusy })
				p.caps["reversible_close"] = !c.final
				acme := n.connect(p)
				acme.lists(chat, c.status, 3)
				if c.change != nil {
					c.change(n)
				}
				read(t, n.ask(idleClose, chat, map[string]any{"runtime_only": true, "has_expected_rev": true, "expected_rev": c.rev, "stop_cause": proto.StopIdle}), c.want)
				if asked := acme.asked(closing); len(asked) != c.asked {
					t.Errorf("the plugin was asked to close %v", asked)
				}
				n.stays(chat)
			})
		})
	}
}

// Two plugins had the session. The one that has it now closes it; the route to the other leads nowhere.
func TestCloseGoesToTheOwner(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		had, has := n.connect(closable("had", nil)), n.connect(closable("has", nil))
		had.list(chat)
		has.list(chat)
		had.list("bbbbbbbb-0000-4000-8000-0000000000c2")
		read(t, n.ask(closing, chat, leased(proto.SessionRouteRuntime, "had/"+chat)), unavailable(proto.SessionRouteRuntime, "had/"+chat))
		closedWith(t, has)
		read(t, n.ask(closing, chat, leased(proto.SessionRouteRuntime, "has/"+chat)), delivered)
		closedWith(t, has, closeChat)
		closedWith(t, had)
	})
}

// Closing an assistant conversation in a plugin only stops its turn: the plugin is never asked to close, keeps the
// conversation, and whatever it answers the manager reads that it went through. It cannot be forced.
func TestCloseAssistantInAPlugin(t *testing.T) {
	for _, c := range []struct {
		name, status string
		err          error
		force        bool
		want         reply
		stopped      int
	}{
		{"working", proto.StatusWorking, nil, false, delivered, 1},
		{"working, not stopped", proto.StatusWorking, errBusy, false,
			reply{code: "busy", message: "not now", data: `{"retry":true}`}, 1},
		{"turn already over", proto.StatusWorking,
			&rpc.Error{Code: proto.CodeTurnOverBackground, Message: "the turn had already ended"}, false, delivered, 1},
		{"at rest", proto.StatusIdle, nil, false, delivered, 0},
		{"forced", proto.StatusBlocked, nil, true, notSent("agent_busy", "the Agent is no longer waiting for confirmation"), 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				acme, id := n.assistantOn("acme", true, func(method string) (any, error) {
					if method == interrupt {
						return nil, c.err
					}
					return map[string]any{"ok": true}, nil
				})
				if c.status != proto.StatusWorking { // as it is once it was sent its first message
					acme.lists(id, c.status, 1)
				}
				read(t, n.ask(closing, id, map[string]any{"force": c.force}), c.want)
				closedWith(t, acme)
				want := slices.Repeat([]string{`{"reason":"assistant_session_close","session_id":"` + id + `","source":"session_close"}`}, c.stopped)
				if have := acme.asked(interrupt); !slices.Equal(have, want) {
					t.Errorf("the plugin was asked to stop %v, want %v", have, want)
				}
				n.stays(id)
			})
		})
	}
}

// Cursor is the plugin that does close an assistant conversation. It is told the session alone, and its error reaches
// the manager as it is. (On a resident node, as in TestSendCursorAssistant.)
func TestCloseCursorAssistant(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want reply
	}{
		{"closed", nil, delivered},
		{"refused", errBusy, reply{code: "busy", message: "not now", data: `{"retry":true}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			drivers := &agentexec.Registry{}
			if err := agentexec.RegisterBuiltins(drivers); err != nil {
				t.Fatal(err)
			}
			n := startNode(t, drivers)
			n.configure()
			dir := filepath.Join(filepath.Dir(n.socket), "assistant")
			p := closable("cursor-acp", func(*pluginConn) (any, error) { return nil, c.err })
			p.caps["start"] = true
			answer := p.answer
			p.answer = func(c *pluginConn, method string, params json.RawMessage) (any, error) {
				if method == "session.start" {
					return map[string]any{"session": map[string]any{"session_id": "cursor-1", "cwd": dir, "status": proto.StatusIdle}}, nil
				}
				return answer(c, method, params)
			}
			acp := n.connect(p)
			n.must("assistant.send", map[string]any{"launcher": "cursor", "cwd": dir, "text": "hi", "permission_mode": proto.ModePlan, "permission_mode_explicit": true})
			read(t, n.ask(closing, "cursor-1", nil), c.want)
			closedWith(t, acp, `{"session_id":"cursor-1"}`)
		})
	}
}

// Closing an assistant conversation the node hosts ends its program. Closing it again finds nothing to end, which is
// fine; it cannot be forced.
func TestCloseHostedAssistant(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id, meta := n.startClaude()
	runs := func() bool { return (osproc.ProcIdentity{Start: meta.ChildStartTime}).StillIs(meta.ChildPID) }
	read(t, n.ask(closing, id, map[string]any{"force": true}), notSent("agent_busy", "the Agent is no longer waiting for confirmation"))
	if !runs() {
		t.Error("a close that was refused ended the program")
	}
	read(t, n.ask(closing, id, nil), delivered)
	n.until("the program to end", func() bool { return !runs() })
	read(t, n.ask(closing, id, nil), delivered)
}

// A Codex thread that only an app-server has cannot be closed from here, whichever way it is asked, and the app-server
// hears nothing of it.
func TestCloseCodexOnAnAppServer(t *testing.T) {
	for name, more := range map[string]map[string]any{
		"plain": nil, "forced": {"force": true}, "by the app-server": leased(proto.SessionRouteAppServer, "one"),
	} {
		t.Run(name, func(t *testing.T) {
			s := codexOn(t, "turn-1")
			read(t, s.n.ask(closing, thread, more), notSent("codex_read_only", "这个会话没有终端或启动器控制能力，请在原 app-server 中操作"))
			s.took(t)
			if sent := s.interrupted(); len(sent) != 0 {
				t.Errorf("the app-server was asked to stop %v", sent)
			}
			s.n.stays(thread)
		})
	}
}

// Closing Codex in a terminal quits it there and closes its tab, also when the manager names the app-server that has the
// thread. Nothing is touched when it names another pane, or forces the close of one that does not wait.
func TestCloseTerminal(t *testing.T) {
	quit := `pane.send_keys {"keys":["ctrl+c"],"pane_id":"` + pane + `"}`
	closed := []string{quit, quit, `tab.close {"tab_id":"w1:t1"}`}
	for _, c := range []struct {
		name string
		more map[string]any
		want reply
		sent []string
	}{
		{"plain", nil, delivered, closed},
		{"by the terminal", leased(proto.SessionRouteTerminal, "herdr:"+pane), delivered, closed},
		{"by the app-server", leased(proto.SessionRouteAppServer, "one"), delivered, closed},
		{"by another pane", leased(proto.SessionRouteTerminal, "herdr:w9:p9"), unavailable(proto.SessionRouteTerminal, "herdr:w9:p9"), nil},
		{"forced", map[string]any{"force": true}, notSent("agent_busy", "the Agent is no longer waiting for confirmation"), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := startNode(t, nil)
			h := n.startTerminal()
			s := n.startAppServer("one", "")
			n.configure(s.as("one"))
			n.untilRow("the thread in its pane", thread, func(row proto.Session) bool { return row.PaneID == pane && len(row.Routes()) == 2 })
			read(t, n.ask(closing, thread, c.more), c.want)
			if have := h.got(); !slices.Equal(have, c.sent) {
				t.Errorf("the terminal got\n%s\nwant\n%s", strings.Join(have, "\n"), strings.Join(c.sent, "\n"))
			}
			s.took(t)
		})
	}
}

// installAgy puts an Antigravity CLI where the node looks for it.
func installAgy(t *testing.T) {
	t.Helper()
	bin := filepath.Join(os.Getenv("HOME"), ".local", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeexe.WriteMode(t, filepath.Join(bin, "agy"), "#!/bin/sh\necho 'agy 1.0.0'\n", 0o700)
}
