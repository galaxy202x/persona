package sessionops_test

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// orderSession is the conversation id orderAssistant starts.
const orderSession = "session-a1"

// stepTimeout bounds a wait for one local step. A product change that breaks the order fails in seconds rather than
// hanging until the package's own test timeout. The close path uses the longer patience limit named by its caller.
const stepTimeout = 5 * time.Second

// noCallWindow bounds a negative assertion that the plugin was not reached while a real step is blocked. The arrival
// itself is event-driven; the window only lets a wrong order show up, as in close_confirmation_test.go.
const noCallWindow = 300 * time.Millisecond

// waitFor receives the next value of ch, failing with the step name if it does not arrive within timeout.
func waitFor[T any](t *testing.T, ch <-chan T, what string, timeout time.Duration) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(timeout):
		t.Fatalf("timed out after %s waiting for %s", timeout, what)
	}
	return *new(T)
}

// latestStopCause returns the last stop_cause the node pushed for id on state.put, and whether any such event was seen.
func latestStopCause(n *testNode, id string) (string, bool) {
	cause := ""
	seen := false
	for _, raw := range n.events("state.put") {
		var put struct {
			SessionID string `json:"session_id"`
			State     struct {
				StopCause string `json:"stop_cause"`
			} `json:"state"`
		}
		if json.Unmarshal([]byte(raw), &put) != nil {
			continue
		}
		if put.SessionID == id {
			cause, seen = put.State.StopCause, true
		}
	}
	return cause, seen
}

// waitStopCause polls state.put until id's stop cause equals want, bounded by timeout.
func waitStopCause(t *testing.T, n *testNode, id, want string, timeout time.Duration) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	deadline := time.Now().Add(timeout)
	for {
		if have, _ := latestStopCause(n, id); have == want {
			return
		}
		if time.Now().After(deadline) {
			have, seen := latestStopCause(n, id)
			t.Fatalf("timed out after %s waiting for stop_cause=%q on %s (last seen %q, events=%v)",
				timeout, want, id, have, seen)
		}
		<-tick.C
	}
}

// orderAssistant is a plugin assistant conversation whose hello start is answered at once. The next "hi" message blocks
// until releaseSend is closed; other sends (such as /compact) are answered at once. An interrupt and a send-now are
// recorded as they reach the plugin. extraCaps declare additional runtime capabilities (for example queue_send_now).
func orderAssistant(t *testing.T, n *testNode, onSend func(text string) (any, error), extraCaps ...string) (c *pluginConn, id string, sendEntered, interruptSeen, sendNowSeen chan struct{}, releaseSend chan struct{}) {
	t.Helper()
	sendEntered = make(chan struct{}, 1)
	interruptSeen = make(chan struct{}, 1)
	sendNowSeen = make(chan struct{}, 1)
	releaseSend = make(chan struct{})
	sends := 0
	caps := map[string]bool{"start": true, "send": true, "assistant": true, "interrupt": true}
	for _, capName := range extraCaps {
		caps[capName] = true
	}
	dir := filepath.Join(filepath.Dir(n.socket), "assistant")
	p := plugin{id: "acme", caps: caps}
	p.answer = func(_ *pluginConn, method string, params json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": orderSession, "cwd": dir, "status": proto.StatusIdle}}, nil
		}
		switch method {
		case send:
			var body struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(params, &body)
			sends++
			if sends == 1 { // the hello send that starts the conversation
				return map[string]any{"ok": true}, nil
			}
			if body.Text == "hi" {
				sendEntered <- struct{}{}
				<-releaseSend
			}
			if onSend != nil {
				return onSend(body.Text)
			}
			return map[string]any{"ok": true}, nil
		case interrupt:
			interruptSeen <- struct{}{}
			return map[string]any{"ok": true}, nil
		case "session.queue.send_now":
			sendNowSeen <- struct{}{}
			return map[string]any{"sent": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}
	c = n.connect(p)
	n.must("assistant.send", map[string]any{"launcher": "acme", "cwd": dir, "text": "hello"})
	c.list(orderSession)
	return c, orderSession, sendEntered, interruptSeen, sendNowSeen, releaseSend
}

// A user stop while a send is in flight is recorded before the send lock is waited for, and the plugin is not asked to
// interrupt until the send has released it. The send that started first keeps the newer stop: its inputAccepted used
// the stop version read before the interrupt, so it must not clear the user's stop.
func TestAssistantStopWhileSendInFlight(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme, id, entered, interruptSeen, _, release := orderAssistant(t, n, nil)
		first := make(chan reply, 1)
		go func() { first <- n.ask(send, id, message("m-1")) }()
		waitFor(t, entered, "the plugin to take the in-flight message", stepTimeout)

		stopping := make(chan reply, 1)
		go func() { stopping <- n.ask(interrupt, id, nil) }()
		waitStopCause(t, n, id, string(proto.StopUser), stepTimeout)
		if got := acme.asked(interrupt); len(got) != 0 {
			t.Fatalf("the plugin was asked to interrupt %v while the send still held the input lock", got)
		}

		close(release)
		read(t, waitFor(t, first, "the in-flight send reply", stepTimeout), delivered)
		waitFor(t, interruptSeen, "the interrupt to reach the plugin after release", stepTimeout)
		read(t, waitFor(t, stopping, "the interrupt reply", stepTimeout), reply{result: `{"ok":true}`})
		if cause, _ := latestStopCause(n, id); cause != string(proto.StopUser) {
			t.Errorf("the older send cleared the newer stop: %q", cause)
		}
	})
}

// A close of a plugin assistant conversation only stops its turn and does not wait for the in-flight send's input
// lock: the interrupt reaches the plugin while the send is still blocked, and the close answers after that interrupt.
// The two waits are sequential and each bounded by patience, so a deadlock names the step that did not arrive.
func TestAssistantCloseWhileSendInFlight(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		_, id, entered, interruptSeen, _, release := orderAssistant(t, n, nil)
		go func() { _ = n.ask(send, id, message("m-1")) }()
		waitFor(t, entered, "the plugin to take the in-flight message", stepTimeout)

		closed := make(chan reply, 1)
		go func() { closed <- n.ask(closing, id, nil) }()
		waitFor(t, interruptSeen, "the close's interrupt to reach the plugin while the send is blocked", patience)
		read(t, waitFor(t, closed, "the close reply after its interrupt", patience), delivered)

		close(release)
	})
}

// Send-now is a runtime capability, not the send input lock on a plugin conversation: a plugin that did not declare it
// is refused without being called while a message is in flight, and one that did is asked concurrently, without waiting
// for the send to release. (The hosted Claude/Codex process path instead takes the Writes lock first; that path needs a
// process and is pinned by the root-package assistant queue tests.)
func TestAssistantSendNowWhileSendInFlight(t *testing.T) {
	t.Run("not declared", func(t *testing.T) {
		eachMode(t, func(t *testing.T, n *testNode) {
			acme, id, entered, _, _, release := orderAssistant(t, n, nil)
			go func() { _ = n.ask(send, id, message("m-1")) }()
			waitFor(t, entered, "the plugin to take the in-flight message", stepTimeout)

			have := n.ask("session.queue.send_now", id, nil)
			if called := acme.asked("session.queue.send_now"); len(called) != 0 {
				t.Fatalf("the plugin was sent send-now %v though it did not declare queue_send_now", called)
			}
			if have.code != "unsupported" {
				t.Fatalf("send-now read %+v, want unsupported while the send is in flight", have)
			}
			close(release)
		})
	})
	t.Run("declared", func(t *testing.T) {
		eachMode(t, func(t *testing.T, n *testNode) {
			_, id, entered, _, sendNowSeen, release := orderAssistant(t, n, nil, "queue_send_now")
			go func() { _ = n.ask(send, id, message("m-1")) }()
			waitFor(t, entered, "the plugin to take the in-flight message", stepTimeout)

			now := make(chan reply, 1)
			go func() { now <- n.ask("session.queue.send_now", id, nil) }()
			waitFor(t, sendNowSeen, "the plugin to be asked send-now while the send is blocked", stepTimeout)
			read(t, waitFor(t, now, "the send-now reply", stepTimeout), reply{result: `{"sent":true}`})
			close(release)
		})
	})
}

// Explicit compaction of a runtime conversation takes the input lock too: while the "hi" message is blocked the
// /compact request does not reach the plugin; once the message goes out, compaction follows. The negative wait is
// bounded (noCallWindow); arrival after release is channel-driven.
func TestAssistantCompactWaitsBehindSend(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		compactSeen := make(chan struct{}, 1)
		acme, id, entered, _, _, release := orderAssistant(t, n, func(text string) (any, error) {
			if text == "/compact" {
				compactSeen <- struct{}{}
			}
			return map[string]any{"ok": true}, nil
		})
		if err := acme.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
			"session_id": id, "agent": "acme", "status": proto.StatusIdle, "cwd": "/w"}}}); err != nil {
			t.Fatal(err)
		}
		n.untilRow("the conversation to be idle", id, func(s proto.Session) bool { return s.Status == proto.StatusIdle })

		before := len(acme.asked(send))
		go func() { _ = n.ask(send, id, message("m-1")) }()
		waitFor(t, entered, "the plugin to take the in-flight message", stepTimeout)

		compacted := make(chan reply, 1)
		go func() { compacted <- n.ask("assistant.compact", id, nil) }()
		select {
		case <-compactSeen:
			t.Fatal("the plugin was sent /compact while the message still held the input lock")
		case <-time.After(noCallWindow):
		}

		close(release)
		read(t, waitFor(t, compacted, "the compact reply", stepTimeout), delivered)
		waitFor(t, compactSeen, "the plugin to receive /compact after release", stepTimeout)
		asked := acme.asked(send)[before:]
		if len(asked) != 2 {
			t.Fatalf("the plugin was sent %d requests: %v", len(asked), asked)
		}
		var first, second struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(asked[0]), &first); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(asked[1]), &second); err != nil {
			t.Fatal(err)
		}
		if first.Text != "hi" || second.Text != "/compact" {
			t.Errorf("plugin requests were %q then %q, want the message then /compact", first.Text, second.Text)
		}
	})
}

// A send that completes with the stop it read still recorded clears that older stop; a newer stop is covered by
// TestAssistantStopWhileSendInFlight.
func TestAssistantSendClearsItsOwnEarlierStop(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme, id, _, _, _, release := orderAssistant(t, n, nil)
		close(release) // this case lets every message answer at once
		read(t, n.ask(interrupt, id, nil), reply{result: `{"ok":true}`})
		waitStopCause(t, n, id, string(proto.StopUser), stepTimeout)

		read(t, n.ask(send, id, message("m-1")), delivered)
		waitStopCause(t, n, id, "", stepTimeout)
		if asked := acme.asked(send); len(asked) < 2 {
			t.Fatalf("the message was not sent: %v", asked)
		}
	})
}
