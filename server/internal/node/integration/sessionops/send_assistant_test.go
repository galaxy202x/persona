package sessionops_test

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// own is what stands in a request for a value the node takes from this computer: the memory's folder, the notes.
const own = "…"

// sentFields fails the test unless the plugin got want and nothing else, whatever the values that are the node's own.
func sentFields(t *testing.T, params string, want map[string]any) {
	t.Helper()
	var have map[string]any
	if err := json.Unmarshal([]byte(params), &have); err != nil {
		t.Fatal(err)
	}
	for field, value := range want {
		if text, _ := have[field].(string); value == own && text != "" {
			have[field] = own
		}
	}
	got, _ := json.Marshal(have)
	if wanted, _ := json.Marshal(want); string(got) != string(wanted) {
		t.Errorf("the plugin was sent\n%s\nwant\n%s", got, wanted)
	}
}

// answersLater is an assistant conversation in a plugin that takes its first message, and answers the later ones with
// answer.
func (n *testNode) answersLater(id string, answer func() (any, error)) (c *pluginConn, conversation string) {
	n.t.Helper()
	first := true
	return n.assistantOn(id, true, func(method string) (any, error) {
		if method == send && !first {
			return answer()
		}
		first = first && method != send
		return map[string]any{"ok": true}, nil
	})
}

// A message to an assistant conversation a plugin runs: what the plugin is sent, once, and what the manager reads for
// each answer, also when it sends the message again.
func TestSendAssistant(t *testing.T) {
	for _, c := range []struct {
		name        string
		says        any
		err         error
		want, again reply
	}{
		{"delivered", map[string]any{"ok": true}, nil, delivered, delivered},
		{"ok false", map[string]any{"ok": false}, nil, delivered, delivered},
		{"queued", map[string]any{"queued": true}, nil, queued, delivered},
		{"refused", nil, errBusy, reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`},
			reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				acme, id := n.answersLater("acme", func() (any, error) { return c.says, c.err })
				before := len(acme.asked(send))
				read(t, n.ask(send, id, message("m-1")), c.want)
				read(t, n.ask(send, id, message("m-1")), c.again)
				asked := acme.asked(send)[before:]
				if len(asked) != 1 {
					t.Fatalf("the plugin was asked %d times: %v", len(asked), asked)
				}
				sentFields(t, asked[0], map[string]any{"assistant": true, "client_msg_id": "m-1", "memory_dir": own,
					"mode": proto.ModeBypass, "session_id": id, "text": "hi"})
			})
		})
	}
}

// A plugin that leaves while it takes an assistant conversation's message may have it. The error names the plugin.
func TestSendAssistantGone(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		var acme *pluginConn
		acme, id := n.answersLater("acme", func() (any, error) { return nil, acme.conn.Close() })
		before := len(acme.asked(send))
		have := n.ask(send, id, message("m-1"))
		if !strings.HasPrefix(have.message, "acme: ") || have.code != "" || have.data != `{"delivered":"unknown"}` {
			t.Errorf("the manager read %+v, want that acme may have the message", have)
		}
		if asked := acme.asked(send)[before:]; len(asked) != 1 {
			t.Errorf("the plugin was asked %d times: %v", len(asked), asked)
		}
	})
}

// Antigravity cannot run a turn in the automatic mode here: the same message goes once more, allowed everything, and
// the manager reads the outcome of that one. Another error is not tried again. (The other message sent again, one a busy
// conversation refused with a new opening, is TestBusyRefusalKeepsTheStoredLists.)
func TestSendAssistantAgainWithoutTheAutomaticMode(t *testing.T) {
	for _, c := range []struct {
		name  string
		err   error
		modes []string
		want  reply
	}{
		{"not available", errors.New("auto mode is unavailable"), []string{"auto", proto.ModeBypass},
			reply{result: `{"permission_mode":"bypassPermissions","queued":false,"session_id":"session-a1"}`}},
		{"another error", errBusy, []string{"auto"}, reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				times := 0
				agy, id := n.answersLater("agy", func() (any, error) {
					if times++; times == 1 {
						return nil, c.err
					}
					return map[string]any{"ok": true}, nil
				})
				before := len(agy.asked(send))
				more := message("m-1")
				maps.Copy(more, map[string]any{"session_id": id, "launcher": "agy", "permission_mode": "auto", "permission_mode_explicit": true})
				read(t, n.call("assistant.send", more), c.want)
				var modes []string
				asked := agy.asked(send)[before:]
				for _, params := range asked {
					var p struct{ Mode string }
					_ = json.Unmarshal([]byte(params), &p)
					modes = append(modes, p.Mode)
				}
				if !slices.Equal(modes, c.modes) {
					t.Fatalf("the plugin was asked in the modes %v, want %v", modes, c.modes)
				}
				if len(asked) == 2 && strings.Replace(asked[0], `"mode":"auto"`, `"mode":"`+proto.ModeBypass+`"`, 1) != asked[1] {
					t.Errorf("the message sent again is another one:\n%s\n%s", asked[0], asked[1])
				}
			})
		})
	}
}

// Compacting an assistant conversation is a message to the plugin too. A plugin that only queued it gives the node
// nothing to follow, and its error reaches the manager as it is.
func TestCompactAssistant(t *testing.T) {
	for _, c := range []struct {
		name string
		says any
		err  error
		want reply
	}{
		{"taken", map[string]any{"ok": true}, nil, delivered},
		{"queued", map[string]any{"queued": true}, nil, reply{code: "compaction_queued", message: "Compaction was queued, so its completion could not be tracked."}},
		{"refused", nil, errBusy, reply{code: "busy", message: "not now", data: `{"retry":true}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				acme, id := n.answersLater("acme", func() (any, error) { return c.says, c.err })
				if err := acme.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": id, "agent": "acme", "status": proto.StatusIdle, "cwd": "/w"}}}); err != nil {
					t.Fatal(err)
				}
				n.untilRow("the conversation to be idle", id, func(s proto.Session) bool { return s.Status == proto.StatusIdle })
				before := len(acme.asked(send))
				read(t, n.ask("assistant.compact", id, nil), c.want)
				asked := acme.asked(send)[before:]
				if len(asked) != 1 {
					t.Fatalf("the plugin was asked %d times: %v", len(asked), asked)
				}
				sentFields(t, asked[0], map[string]any{"assistant": true, "session_id": id, "text": "/compact"})
			})
		})
	}
}

// A Claude session that runs nowhere, on a computer whose engine is a plugin: the plugin takes it over and is sent the
// message there.
func TestSendContinuesInTheEngine(t *testing.T) {
	for _, c := range []struct {
		name string
		more map[string]any
		err  error
		want reply
		sent map[string]any
	}{
		{"delivered", nil, nil, delivered, map[string]any{"client_msg_id": "m-1", "session_id": chat, "text": "hi"}},
		{"with a picture", map[string]any{"images": []proto.Image{{Mime: "image/png", Data: "aW1n"}}}, nil, delivered,
			map[string]any{"client_msg_id": "m-1", "session_id": chat, "text": "hi", "images": []any{map[string]any{"mime": "image/png", "data": "aW1n"}}}},
		{"refused", nil, errBusy, reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`},
			map[string]any{"client_msg_id": "m-1", "session_id": chat, "text": "hi"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				dir := filepath.Join(filepath.Dir(n.codexHome), ".claude", "projects", "-w-app")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				lines := `{"type":"user","uuid":"u1","timestamp":"2026-11-04T10:00:00Z","cwd":"/w/app","message":{"role":"user","content":"fix the build"}}
{"type":"assistant","uuid":"a1","timestamp":"2026-11-04T10:00:05Z","message":{"role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"done"}]}}
`
				if err := os.WriteFile(filepath.Join(dir, chat+".jsonl"), []byte(lines), 0o600); err != nil {
					t.Fatal(err)
				}
				n.must("engine.use", map[string]any{"engine": proto.EnginePaseo})
				p := takes(proto.EnginePaseo, nil)
				p.caps["start"], p.caps["resume"] = true, true
				p.answer = func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
					switch method {
					case "session.start":
						return map[string]any{"session": map[string]any{"session_id": chat, "transcript": chat, "agent": "claude", "status": proto.StatusIdle, "cwd": "/w/app"}}, nil
					case send:
						return map[string]any{"ok": true}, c.err
					}
					return map[string]any{"ok": true}, nil
				}
				paseo := n.connect(p)
				more := message("m-1")
				maps.Copy(more, c.more)
				read(t, n.ask(send, chat, more), c.want)
				asked := paseo.asked(send)
				if len(asked) != 1 {
					t.Fatalf("the plugin was asked %d times: %v", len(asked), asked)
				}
				sentFields(t, asked[0], c.sent)
			})
		})
	}
}

// A message to an assistant conversation Cursor runs. A standalone node connects its own Cursor bridge, so only a
// resident one can be given this plugin. It is not told the message's id, and its error is not marked as one after which
// the message may have arrived.
func TestSendCursorAssistant(t *testing.T) {
	for _, c := range []struct {
		name string
		says any
		err  error
		want reply
	}{
		{"queued", map[string]any{"ok": true, "queued": true}, nil, reply{result: `{"permission_mode":"plan","queued":true,"session_id":"cursor-1"}`}},
		{"refused", nil, errBusy, reply{code: "busy", message: "not now", data: `{"retry":true}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			drivers := &agentexec.Registry{}
			if err := agentexec.RegisterBuiltins(drivers); err != nil {
				t.Fatal(err)
			}
			n := startNode(t, drivers)
			n.configure()
			dir := filepath.Join(filepath.Dir(n.socket), "assistant")
			p := takes("cursor-acp", nil)
			p.caps["start"] = true
			p.answer = func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
				if method == "session.start" {
					return map[string]any{"session": map[string]any{"session_id": "cursor-1", "cwd": dir, "status": proto.StatusIdle}}, nil
				}
				return c.says, c.err
			}
			acp := n.connect(p)
			more := message("m-1")
			maps.Copy(more, map[string]any{"launcher": "cursor", "cwd": dir, "permission_mode": proto.ModePlan, "permission_mode_explicit": true})
			read(t, n.call("assistant.send", more), c.want)
			asked := acp.asked(send)
			if len(asked) != 1 {
				t.Fatalf("the plugin was asked %d times: %v", len(asked), asked)
			}
			sentFields(t, asked[0], map[string]any{"assistant_session_id": "cursor-1", "context": own, "permission_mode": proto.ModePlan,
				"session_id": "cursor-1", "text": "hi"})
		})
	}
}

// assistantReply is the receipt the node builds for an assistant conversation under the plugin the tests connect.
const assistantReply = `{"permission_mode":"` + proto.ModeBypass + `","queued":false,"session_id":"session-a1"}`

const assistantReplayReply = `{"duplicate":true,"permission_mode":"` + proto.ModeBypass + `","queued":false,"session_id":"session-a1"}`

// Both management entries answer the same plugin outcomes with their own receipt fields, and put the message to the
// plugin at most once when the same client message id is sent again. A refusal the plugin says never reached it frees
// the id, so the repeat is asked again.
func TestSendAssistantReceiptsAndRepeatCounts(t *testing.T) {
	for _, c := range []struct {
		name       string
		says       any
		err        error
		assistant  reply
		assistant2 reply
		session    reply
		session2   reply
		asks       int // plugin asks after the first message, including the repeat
		assistantF map[string]any
	}{
		{
			name: "delivered", says: map[string]any{"ok": true},
			assistant: reply{result: assistantReply}, assistant2: reply{result: assistantReplayReply},
			session: reply{result: `{"ok":true}`}, session2: reply{result: `{"ok":true}`}, asks: 1,
			assistantF: map[string]any{"assistant": true, "client_msg_id": "m-1", "memory_dir": own,
				"mode": proto.ModeBypass, "session_id": "session-a1", "text": "hi"},
		},
		{
			name: "queued", says: map[string]any{"ok": true, "queued": true},
			assistant:  reply{result: `{"permission_mode":"` + proto.ModeBypass + `","queued":true,"session_id":"session-a1"}`},
			assistant2: reply{result: `{"duplicate":true,"permission_mode":"` + proto.ModeBypass + `","queued":true,"session_id":"session-a1"}`},
			// A repeat answers with the plain ok: the first send's queue receipt is not replayed on session.send.
			session: reply{result: `{"ok":true,"queued":true}`}, session2: reply{result: `{"ok":true}`}, asks: 1,
		},
		{
			name:       "explicitly not delivered",
			err:        &rpc.Error{Code: "busy", Message: "not now", Data: json.RawMessage(`{"delivered":"none"}`)},
			assistant:  reply{code: "busy", message: "not now", data: `{"delivered":"none"}`},
			assistant2: reply{code: "busy", message: "not now", data: `{"delivered":"none"}`},
			session:    reply{code: "busy", message: "not now", data: `{"delivered":"none"}`},
			session2:   reply{code: "busy", message: "not now", data: `{"delivered":"none"}`}, asks: 2,
		},
		{
			name: "may have been delivered", err: errBusy,
			assistant:  reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`},
			assistant2: reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`},
			session:    reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`},
			session2:   reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`}, asks: 1,
		},
		{
			name: "error without a code", err: &rpc.Error{Message: "boom"},
			assistant:  reply{message: "boom", data: `{"delivered":"unknown"}`},
			assistant2: reply{message: "boom", data: `{"delivered":"unknown"}`},
			session:    reply{message: "boom", data: `{"delivered":"unknown"}`},
			session2:   reply{message: "boom", data: `{"delivered":"unknown"}`}, asks: 1,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				acme, id := n.answersLater("acme", func() (any, error) { return c.says, c.err })
				for _, method := range []string{"assistant.send", send} {
					before := len(acme.asked(send))
					first := n.ask(method, id, message("m-1"))
					second := n.ask(method, id, message("m-1"))
					want1, want2 := c.session, c.session2
					if method == "assistant.send" {
						want1, want2 = c.assistant, c.assistant2
					}
					read(t, first, want1)
					read(t, second, want2)
					if asked := acme.asked(send)[before:]; len(asked) != c.asks {
						t.Errorf("%s: the plugin was asked %d times, want %d: %v", method, len(asked), c.asks, asked)
					} else if method == "assistant.send" && c.assistantF != nil {
						sentFields(t, asked[0], c.assistantF)
					}
				}
			})
		})
	}
}

// The assistant.send entry deduplicates an existing conversation under the conversation id and the relay once id,
// preferring once_id over client_msg_id. session.send deduplicates under client_msg_id alone.
func TestSendAssistantDedupKeys(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme, id := n.answersLater("acme", func() (any, error) { return map[string]any{"ok": true}, nil })

		// assistant.send: once_id is the key; the same once id replays, a different one sends again.
		before := len(acme.asked(send))
		once := func(onceID string, msgID string) reply {
			more := message(msgID)
			if onceID != "" {
				more["once_id"] = onceID
			}
			return n.ask("assistant.send", id, more)
		}
		read(t, once("o-1", "m-1"), reply{result: assistantReply})
		read(t, once("o-1", "m-1"), reply{result: assistantReplayReply})
		if got := len(acme.asked(send)) - before; got != 1 {
			t.Fatalf("same once_id: plugin asked %d times, want 1", got)
		}
		read(t, once("o-2", "m-1"), reply{result: assistantReply})
		if got := len(acme.asked(send)) - before; got != 2 {
			t.Fatalf("different once_id: plugin asked %d times, want 2", got)
		}
		// Without once_id the client message id keys the same conversation, but it is a different key than once o-1.
		read(t, once("", "m-1"), reply{result: assistantReply})
		if got := len(acme.asked(send)) - before; got != 3 {
			t.Fatalf("client id without once_id: plugin asked %d times, want 3", got)
		}

		// session.send keys on client_msg_id alone, across conversations in the same node: the cached receipt answers
		// the other conversation too and nothing is sent to the plugin.
		acme.list("session-b1")
		before = len(acme.asked(send))
		read(t, n.ask(send, id, message("m-2")), reply{result: `{"ok":true}`})
		read(t, n.ask(send, "session-b1", message("m-2")), reply{result: `{"ok":true}`})
		if got := len(acme.asked(send)) - before; got != 1 {
			t.Fatalf("session.send same client id to another conversation: plugin asked %d times, want 1", got)
		}
	})
}

// A new conversation's first message through assistant.send has no OnceReplacing layer: repeating the same client
// message id starts and sends again. session.send's own dedup stays on the existing-conversation path above.
func TestSendAssistantNewSessionIsNotDeduplicated(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme, _ := n.answersLater("acme", func() (any, error) { return map[string]any{"ok": true}, nil })
		before := len(acme.asked(send))
		more := func() map[string]any {
			return map[string]any{"launcher": "acme", "cwd": filepath.Join(filepath.Dir(n.socket), "assistant"),
				"text": "hi", "client_msg_id": "m-9"}
		}
		read(t, n.call("assistant.send", more()), reply{result: assistantReply})
		read(t, n.call("assistant.send", more()), reply{result: assistantReply})
		if asked := acme.asked(send)[before:]; len(asked) != 2 {
			t.Fatalf("the plugin was asked %d times, want 2: %v", len(asked), asked)
		}
	})
}

// A start op id reserves the new conversation once: the repeat answers with the stored conversation id and no
// queue receipt, and a new op starts another conversation.
func TestSendAssistantStartOpIDReplay(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme, _ := n.answersLater("acme", func() (any, error) { return map[string]any{"ok": true}, nil })
		before := len(acme.asked(send))
		sendOp := func(op string) reply {
			return n.call("assistant.send", map[string]any{"launcher": "acme",
				"cwd": filepath.Join(filepath.Dir(n.socket), "assistant"), "text": "hi", "op_id": op})
		}
		read(t, sendOp("op-1"), reply{result: assistantReply})
		// The op replay returns the conversation without the queue receipt the first send carried.
		read(t, sendOp("op-1"), reply{result: `{"permission_mode":"` + proto.ModeBypass + `","session_id":"session-a1"}`})
		if got := len(acme.asked(send)) - before; got != 1 {
			t.Fatalf("repeated op id: plugin asked %d times, want 1", got)
		}
		read(t, sendOp("op-2"), reply{result: assistantReply})
		if got := len(acme.asked(send)) - before; got != 2 {
			t.Fatalf("new op id: plugin asked %d times, want 2", got)
		}
	})
}

// A start under a given id with the first message's client id is sent once; the replay answers with the requested id.
// The first answer names the id the runtime assigned (the fake returns session-a1), which is the current behavior.
func TestSendAssistantSpecifiedNewSessionIDOnce(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme, _ := n.answersLater("acme", func() (any, error) { return map[string]any{"ok": true}, nil })
		before := len(acme.asked(send))
		newID := "a1111111-1111-4111-8111-111111111111"
		sendID := func() reply {
			return n.call("assistant.send", map[string]any{"launcher": "acme",
				"cwd": filepath.Join(filepath.Dir(n.socket), "assistant"), "text": "hi",
				"client_msg_id": "m-9", "new_session_id": newID})
		}
		read(t, sendID(), reply{result: assistantReply})
		read(t, sendID(), reply{result: `{"session_id":"` + newID + `"}`})
		if got := len(acme.asked(send)) - before; got != 1 {
			t.Fatalf("the plugin was asked %d times, want 1", got)
		}
	})
}

// Several sends with one client id at the same time reach the plugin once through each entry; every caller reads that
// one outcome (the assistant entry marks the replays duplicate, session.send answers plain ok).
func TestSendAssistantConcurrentSameID(t *testing.T) {
	for _, method := range []string{"assistant.send", send} {
		eachMode(t, func(t *testing.T, n *testNode) {
			over := make(chan struct{})
			acme, id := n.answersLater("acme", func() (any, error) { <-over; return map[string]any{"ok": true}, nil })
			before := len(acme.asked(send))
			var wg sync.WaitGroup
			answers := make(chan reply, 4)
			for range 4 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					answers <- n.ask(method, id, message("m-1"))
				}()
			}
			n.until("the plugin to take the message", func() bool { return len(acme.asked(send)) > before })
			close(over)
			wg.Wait()
			close(answers)
			var got []reply
			for r := range answers {
				got = append(got, r)
			}
			if len(acme.asked(send))-before != 1 {
				t.Fatalf("%s: plugin asked %d times, want 1", method, len(acme.asked(send))-before)
			}
			if method == send {
				for _, r := range got {
					read(t, r, reply{result: `{"ok":true}`})
				}
				return
			}
			var first, replays int
			for _, r := range got {
				switch r.result {
				case assistantReply:
					first++
				case assistantReplayReply:
					replays++
				default:
					t.Errorf("the concurrent callers read %+v", r)
				}
			}
			if first != 1 || replays != 3 {
				t.Errorf("want one first receipt and three replays, got %d first and %d replays: %+v", first, replays, got)
			}
		})
	}
}

// The session.send entry does not carry the permission mode into the assistant send, so an Antigravity automatic-mode
// refusal is not retried there. The same retry through assistant.send is TestSendAssistantAgainWithoutTheAutomaticMode.
func TestSendAssistantAutoModeRetryIsAssistantEntryOnly(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		calls := 0
		acme, id := n.answersLater("agy", func() (any, error) {
			calls++
			return nil, errors.New("auto mode is unavailable")
		})
		before := len(acme.asked(send))
		more := message("m-1")
		maps.Copy(more, map[string]any{"session_id": id, "launcher": "agy",
			"permission_mode": "auto", "permission_mode_explicit": true})
		read(t, n.ask(send, id, more), reply{message: "auto mode is unavailable", data: `{"delivered":"unknown"}`})
		if got := len(acme.asked(send)) - before; got != 1 {
			t.Fatalf("session.send: plugin asked %d times, want no automatic-mode retry", got)
		}
	})
}

// The local Claude Code process the fake CLI starts takes the message through both entries with the queue receipt, and
// the repeat is answered without another write. The fake CLI never reports idle, so the write itself stays queued; the
// actual pipe write counts are fixed in the root package's assistant queue tests.
func TestSendAssistantClaudeProcessReceipts(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id, _ := n.startClaude()
	startsBefore := len(starts(id))
	claudeQueued := `{"permission_mode":"` + proto.ModeBypass + `","queued":true,"session_id":"` + id + `"}`
	claudeReplay := `{"duplicate":true,"permission_mode":"` + proto.ModeBypass + `","queued":true,"session_id":"` + id + `"}`
	read(t, n.ask("assistant.send", id, message("m-a")), reply{result: claudeQueued})
	read(t, n.ask("assistant.send", id, message("m-a")), reply{result: claudeReplay})
	read(t, n.ask(send, id, message("m-s")), reply{result: `{"ok":true,"queued":true}`})
	read(t, n.ask(send, id, message("m-s")), reply{result: `{"ok":true}`})
	if got := len(starts(id)); got != startsBefore {
		t.Errorf("the conversation started %d times, want %d", got, startsBefore)
	}
}

// A resident node is the only one whose Cursor bridge is the connected plugin.
func cursorTestNode(t *testing.T) *testNode {
	t.Helper()
	drivers := &agentexec.Registry{}
	if err := agentexec.RegisterBuiltins(drivers); err != nil {
		t.Fatal(err)
	}
	n := startNode(t, drivers)
	n.configure()
	return n
}

// Cursor's new session binds itself to this node in session.start, an empty message starts nothing, and the queued
// receipt carries no durability claim.
func TestSendCursorAssistantBindsSelfAndSkipsEmptyInput(t *testing.T) {
	n := cursorTestNode(t)
	dir := filepath.Join(filepath.Dir(n.socket), "assistant")
	var starts []string
	p := takes("cursor-acp", func(*pluginConn) (any, error) {
		return map[string]any{"ok": true, "queued": true}, nil
	})
	p.caps["start"] = true
	p.answer = func(_ *pluginConn, method string, params json.RawMessage) (any, error) {
		if method == "session.start" {
			starts = append(starts, string(params))
			return map[string]any{"session": map[string]any{"session_id": "cursor-1", "cwd": dir, "status": proto.StatusIdle}}, nil
		}
		return map[string]any{"ok": true, "queued": true}, nil
	}
	acp := n.connect(p)
	base := map[string]any{"launcher": "cursor", "cwd": dir,
		"permission_mode": proto.ModePlan, "permission_mode_explicit": true}

	read(t, n.call("assistant.send", base), reply{
		result: `{"permission_mode":"` + proto.ModePlan + `","queued":false,"session_id":"cursor-1"}`})
	if len(starts) != 1 || !strings.Contains(starts[0], `"assistant_bind_self":true`) {
		t.Fatalf("session.start params %v, want assistant_bind_self", starts)
	}
	if len(acp.asked(send)) != 0 {
		t.Fatalf("empty first message was sent: %v", acp.asked(send))
	}

	withText := maps.Clone(base)
	withText["text"] = "hi"
	withText["client_msg_id"] = "m-1"
	queued := n.call("assistant.send", withText)
	read(t, queued, reply{result: `{"permission_mode":"` + proto.ModePlan + `","queued":true,"session_id":"cursor-1"}`})
	if strings.Contains(queued.result, "queued_durable") {
		t.Errorf("Cursor queue receipt claims durability: %s", queued.result)
	}
	if len(acp.asked(send)) != 1 {
		t.Fatalf("the plugin was asked %d times, want 1", len(acp.asked(send)))
	}

	blank := maps.Clone(base)
	blank["session_id"] = "cursor-1"
	blank["text"] = "  "
	read(t, n.call("assistant.send", blank), reply{
		result: `{"permission_mode":"` + proto.ModePlan + `","queued":false,"session_id":"cursor-1"}`})
	if len(acp.asked(send)) != 1 {
		t.Fatalf("a blank message was sent: %v", acp.asked(send))
	}
}

// Cursor does not call inputAccepted after a successful send: a user stop cause stays in the record with its version.
func TestSendCursorAssistantKeepsStopCause(t *testing.T) {
	drivers := &agentexec.Registry{}
	if err := agentexec.RegisterBuiltins(drivers); err != nil {
		t.Fatal(err)
	}
	n := startNodeWith(t, drivers, map[string]any{"cursor-1": map[string]any{
		"launcher": "cursor", "runtime_assistant": true, "cwd": "assistant",
		"origin_known": true, "stop_cause": "user", "stop_cause_at": int64(1700000000000000000),
	}})
	n.configure()
	cwd := filepath.Join(filepath.Dir(n.socket), "assistant")
	acp := n.connect(takes("cursor-acp", func(*pluginConn) (any, error) {
		return map[string]any{"ok": true}, nil
	}))
	acp.list("cursor-1")
	before := len(n.events("state.put"))
	read(t, n.call("assistant.send", map[string]any{
		"session_id": "cursor-1", "launcher": "cursor", "cwd": cwd, "text": "hi", "client_msg_id": "m-1",
		"permission_mode": proto.ModePlan, "permission_mode_explicit": true,
	}), reply{result: `{"permission_mode":"` + proto.ModePlan + `","queued":false,"session_id":"cursor-1"}`})
	var last map[string]any
	for _, event := range n.events("state.put")[before:] {
		var one struct {
			SessionID string         `json:"session_id"`
			State     map[string]any `json:"state"`
		}
		if json.Unmarshal([]byte(event), &one) != nil || one.SessionID != "cursor-1" {
			continue
		}
		last = one.State
	}
	if last == nil {
		t.Fatal("no state.put for cursor-1 after the send")
	}
	if last["stop_cause"] != "user" || last["stop_cause_at"] != float64(1700000000000000000) {
		t.Errorf("Cursor send changed the stop cause: %v", last)
	}
}

// A plugin that leaves while taking the assistant message may have it: both entries read the unknown receipt and the
// repeat is not sent again.
func TestSendAssistantGoneBothEntries(t *testing.T) {
	for _, method := range []string{"assistant.send", send} {
		eachMode(t, func(t *testing.T, n *testNode) {
			var acme *pluginConn
			acme, id := n.answersLater("acme", func() (any, error) { return nil, acme.conn.Close() })
			before := len(acme.asked(send))
			first := n.ask(method, id, message("m-1"))
			if !strings.HasPrefix(first.message, "acme: ") || first.code != "" || first.data != `{"delivered":"unknown"}` {
				t.Errorf("%s: the manager read %+v, want that acme may have the message", method, first)
			}
			second := n.ask(method, id, message("m-1"))
			read(t, second, first)
			if asked := acme.asked(send)[before:]; len(asked) != 1 {
				t.Errorf("%s: the plugin was asked %d times, want 1: %v", method, len(asked), asked)
			}
		})
	}
}
