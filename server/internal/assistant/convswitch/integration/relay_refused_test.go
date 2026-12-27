package integration_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A computer that says that it did not take a message is believed, also in a switched conversation, where every refusal used
// to count as "may have arrived": the message is not looked for, waits or ends by the code it was refused with, and the
// sender and the owner are told, once each. When the computer takes it, it goes in once, and the sender hears that too.
func TestRefusedMessageWaitsByItsCode(t *testing.T) {
	for code, tc := range map[string]struct {
		atOnce int // how many times the owner is told after the first try
		held   bool
	}{
		"node_outdated":          {atOnce: 1, held: true},
		"cursor_acp_unavailable": {held: true},
		"conversation_deleted":   {},
	} {
		t.Run(code, func(t *testing.T) {
			r := newRelayRig(t, "claude", "claude", nil, "")
			r.hub.refuses("active", code)
			if res := r.relay(t, "words for chat"); res.IsError {
				t.Fatalf("conversation_send: %+v", res)
			}
			refused := func() int { return r.hub.refused("active") }
			r.again(t, time.Minute, refused)
			r.settle(t, "the sender and the owner are told", func() bool {
				toSender, told := r.hub.sentTo("main-chat")
				return len(toSender) == 1 && told == tc.atOnce
			})
			toSender, _ := r.hub.sentTo("main-chat")
			if !strings.Contains(toSender[0].Text, code) || strings.Contains(toSender[0].Text, "has not been delivered yet") != tc.held {
				t.Fatalf("the sender is told %q", toSender[0].Text)
			}
			if tc.held {
				for range 4 {
					r.again(t, 2*time.Hour, refused)
				}
				r.settle(t, "the owner is told", func() bool { _, told := r.hub.sentTo("chat"); return told == 1 })
				if toSender, _ = r.hub.sentTo("main-chat"); refused() != 5 || len(toSender) != 1 {
					t.Fatalf("%d tries in 5 gaps, the sender told %d times", refused(), len(toSender))
				}
			}
			r.hub.refuses("active", "")
			r.later(t, 2*time.Hour)
			if tc.held {
				r.settle(t, "the message goes in", func() bool { sent, _ := r.hub.sentTo("active"); return len(sent) == 1 && r.left() == 1 })
			}
			if res := r.relayFrom(t, "peer", "main-chat", "words for its sender"); res.IsError {
				t.Fatalf("conversation_send: %+v", res)
			}
			r.settle(t, "a later message to the sender", func() bool {
				r.later(t, time.Minute)
				toSender, _ = r.hub.sentTo("main-chat")
				return len(toSender) == 2
			})
			if strings.Contains(toSender[1].Text, "takes messages again") != tc.held {
				t.Fatalf("the sender reads %q", toSender[1].Text)
			}
			sent, told := r.hub.sentTo("active")
			if len(sent) != map[bool]int{true: 1}[tc.held] || tc.held && !strings.Contains(sent[0].Text, "words for chat") || told != len(sent) {
				t.Fatalf("chat was sent %+v, the owner told %d times", sent, told)
			}
		})
	}
}

// What passes by itself is waited out for a day from the first refusal. Then the message ends, and its sender hears so. One
// that an earlier version left there long ago has its day from the first refusal after the update, not from when it was queued.
func TestRefusedMessageEndsAfterADay(t *testing.T) {
	for name, before := range map[string]time.Duration{"sent now": 0, "queued ten days before the update": 240 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			r := newRelayRig(t, "claude", "claude", nil, "")
			r.hub.refuses("active", "cursor_acp_unavailable")
			if before == 0 {
				r.relay(t, "words for chat")
			} else {
				at := time.Now().Add(-before)
				must(t, r.st.PutSetting(t.Context(), "assistant.relay", map[string]any{
					"queue": map[string]any{"chat": []any{map[string]any{"from": "main-chat", "from_title": "Main chat", "tool": "conversation_send",
						"text": "words for chat", "at": at, "queued_at": at}}},
					"setup_notified": map[string][]string{"chat": {"launcher_missing"}}, // of a problem that is over
				}))
			}
			refused := func() int { return r.hub.refused("active") }
			r.again(t, time.Minute, refused)
			for range 11 {
				r.again(t, 2*time.Hour, refused)
			}
			r.settle(t, "it is still held", func() bool { toSender, told := r.hub.sentTo("main-chat"); return len(toSender) == 1 && told == 1 })
			r.again(t, 2*time.Hour, refused)
			r.settle(t, "the sender hears that it ended", func() bool {
				toSender, _ := r.hub.sentTo("main-chat")
				return len(toSender) == 2 && strings.Contains(toSender[1].Text, "undelivered_24h")
			})
			r.hub.refuses("active", "")
			for range 3 {
				r.later(t, 2*time.Hour)
			}
			if sent, _ := r.hub.sentTo("active"); len(sent) != 0 || refused() != 13 {
				t.Fatalf("after it ended: sent %+v, %d tries", sent, refused())
			}

			// Nothing is left of what they were told, neither in memory nor saved: it is news again.
			r.start()
			r.status(proto.StatusWorking)
			r.hub.refuses("active", "cursor_acp_unavailable")
			r.relay(t, "more words for chat")
			for range 3 {
				r.again(t, time.Hour, refused)
			}
			r.settle(t, "both are told anew", func() bool {
				toSender, told := r.hub.sentTo("main-chat")
				return len(toSender) == 3 && strings.Contains(toSender[2].Text, "has not been delivered yet") && told == 2
			})
		})
	}
}

// A sender that was told that its message waits, and then that it was refused for good, has nothing there any more. Its next
// message is news to it when it waits too, and no news when it is taken at once. The owner has one notice of the problem.
func TestMessageAfterOneRefusedForGood(t *testing.T) {
	for next, last := range map[string]string{"node_outdated": "has not been delivered yet", "": "words for its sender"} {
		t.Run("then "+next, func(t *testing.T) {
			r := newRelayRig(t, "claude", "claude", nil, "")
			refused := func() int { return r.hub.refused("active") }
			toSender := func(n int, words string) func() bool {
				return func() bool {
					r.later(t, 0)
					sent, _ := r.hub.sentTo("main-chat")
					return len(sent) >= n && strings.Contains(sent[n-1].Text, words)
				}
			}
			r.hub.refuses("active", "node_outdated")
			r.relay(t, "words for chat")
			r.again(t, time.Minute, refused)
			r.settle(t, "the sender hears that it waits", toSender(1, "has not been delivered yet"))
			r.hub.refuses("active", "conversation_deleted")
			r.again(t, 2*time.Hour, refused)
			r.settle(t, "the sender hears that it was refused", toSender(2, "conversation_deleted"))

			r.start()
			r.status(proto.StatusWorking)
			r.hub.refuses("active", next)
			r.relay(t, "more words for chat")
			if next == "" {
				r.later(t, time.Minute)
				r.settle(t, "it goes in", func() bool { sent, _ := r.hub.sentTo("active"); return len(sent) == 1 && r.left() == 2 })
				r.relayFrom(t, "peer", "main-chat", "words for its sender")
			} else {
				r.again(t, time.Minute, refused)
			}
			r.settle(t, "what the sender reads next", toSender(3, last))
			if sent, told := r.hub.sentTo("main-chat"); len(sent) != 3 || strings.Contains(sent[2].Text, "takes messages again") || told != 1 {
				t.Fatalf("the sender reads %+v, the owner is told %d times", sent, told)
			}
		})
	}
}

// The owner puts it right and types in the conversation, and what waits goes in with the first result of a tool. That is the
// end of the hold too: each sender hears that its message went in, and of the next hold the sender and the owner are told anew.
func TestHeldMessageGoesInWithTheResultOfATool(t *testing.T) {
	r := newRelayRig(t, "claude", "claude", nil, "")
	refused := func() int { return r.hub.refused("active") }
	r.hub.refuses("active", "node_outdated")
	r.relay(t, "words for chat")
	r.relayFrom(t, "peer", "chat", "a question of peer")
	r.again(t, time.Minute, refused)
	r.settle(t, "all are told", func() bool {
		r.later(t, 0)
		toSender, told := r.hub.sentTo("main-chat")
		toPeer, _ := r.hub.sentTo("peer-active")
		return len(toSender) == 1 && len(toPeer) == 1 && told == 1
	})

	r.status(proto.StatusWorking)
	if block := r.pull(t, "active"); !strings.Contains(block, "words for chat") || !strings.Contains(block, "a question of peer") {
		t.Fatalf("with the result of a tool comes %q", block)
	}
	r.relay(t, "more words for chat")
	r.again(t, 2*time.Hour, refused)
	r.settle(t, "both are told anew", func() bool {
		r.later(t, 0)
		toSender, told := r.hub.sentTo("main-chat")
		return len(toSender) == 2 && told == 2
	})
	toSender, _ := r.hub.sentTo("main-chat")
	if text := toSender[1].Text; !strings.Contains(text, "takes messages again") || !strings.Contains(text, "has not been delivered yet") {
		t.Fatalf("the sender reads %q", text)
	}
	r.relayFrom(t, "main-chat", "peer", "words for its sender")
	r.settle(t, "the other sender hears that its message went in", func() bool {
		r.later(t, 0)
		toPeer, _ := r.hub.sentTo("peer-active")
		return len(toPeer) == 2 && strings.Contains(toPeer[1].Text, "takes messages again")
	})
}

// The answer of conversation_send says that the message waits, so its sender is not told once more, also after a restart, nor
// is one whose message only queued behind it.
func TestRefusalOfADirectMessageIsItsAnswer(t *testing.T) {
	r := newRelayRig(t, "claude", "claude", nil, "")
	r.status("idle")
	r.hub.refuses("active", "node_outdated")
	res := r.relay(t, "words for chat")
	if text := res.Content[0].Text; res.IsError || !strings.Contains(text, "could not take the message now") || !strings.Contains(text, "queued (1 waiting)") {
		t.Fatalf("conversation_send: %+v", res)
	}
	res = r.relayFrom(t, "peer", "chat", "more words for chat")
	if text := res.Content[0].Text; res.IsError || !strings.Contains(text, "It takes no messages now (node_outdated)") {
		t.Fatalf("conversation_send behind it: %+v", res)
	}
	r.start()
	for range 3 {
		r.again(t, 2*time.Hour, func() int { return r.hub.refused("active") })
	}
	r.settle(t, "the owner is told", func() bool { _, told := r.hub.sentTo("chat"); return told == 1 })
	for _, sender := range []string{"main-chat", "peer-active"} {
		if toSender, _ := r.hub.sentTo(sender); len(toSender) != 0 {
			t.Fatalf("%s is told %+v", sender, toSender)
		}
	}
}

// Two conversations that can't go on and wrote to each other: each hears that the other holds its message, which waits in turn,
// and nobody is told of that. However long it lasts, nothing is added, and the owner has one notice for the computer they share.
// Once the default can take them, both go on with the other's words, and nothing follows.
func TestConversationsThatHoldEachOthersMessages(t *testing.T) {
	r := newRelayRig(t, "claude", "codex", nil, "") // the default is another agent's
	for from, to := range map[string]string{"chat": "peer", "peer": "chat"} {
		if res := r.relayFrom(t, from, to, "words for "+to); res.IsError {
			t.Fatalf("conversation_send from %s: %+v", from, res)
		}
	}
	for range 12 {
		r.again(t, 2*time.Hour, r.missing)
	}
	if toChat, told := r.hub.sentTo("active"); told != 1 || len(toChat) != 0 {
		t.Fatalf("the owner is told %d times, chat sent %+v", told, toChat)
	}
	r.useDefault(t, "claude")
	count := func(session, words string) (all, with int) {
		sent, _ := r.hub.sentTo(session)
		for _, s := range sent {
			if strings.Contains(s.Text, words) && !strings.Contains(s.Text, "has not been delivered yet") {
				with++
			}
		}
		return len(sent), with
	}
	r.settle(t, "both messages go in", func() bool {
		_, chat := count("active", "words for chat")
		_, peer := count("peer-active", "words for peer")
		return chat == 1 && peer == 1
	})
	for range 5 { // what else waited there goes in or is dropped
		r.later(t, 2*time.Hour)
	}
	for session, words := range map[string]string{"active": "words for chat", "peer-active": "words for peer"} {
		if all, with := count(session, words); with != 1 || all > 2 {
			sent, _ := r.hub.sentTo(session)
			t.Errorf("%s was sent %+v, want its message once and at most one notice", session, sent)
		}
	}
}

// useDefault picks the launcher that conversations without one of their own run on, as the owner does in Model configuration.
func (r *relayRig) useDefault(t *testing.T, launcher string) {
	t.Helper()
	if code, body := r.call(t, http.MethodPut, "model-config/purposes/assistant", `{"revision":1,"provider":"launcher.`+launcher+`"}`); code != http.StatusOK {
		t.Fatalf("saving the default: %d %s", code, body)
	}
}

// A message that has waited so long that it is tried once an hour goes in within seconds of the choice that lets it in, not at
// the end of that hour. The clock stands still here, and the computer says nothing.
func TestHeldMessageGoesInWithinSecondsOfTheChoice(t *testing.T) {
	for name, tc := range map[string]struct {
		choose func(t *testing.T, r *relayRig)
		want   string
	}{
		"the default": {func(t *testing.T, r *relayRig) { r.useDefault(t, "claude") }, "claude"},
		"its own launcher": {func(t *testing.T, r *relayRig) {
			if code, body := r.call(t, http.MethodPut, "assistant/conversations/chat/model", `{"launcher":"gw-key"}`); code != http.StatusOK {
				t.Fatalf("picking a launcher: %d %s", code, body)
			}
		}, "gw-key"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRelayRig(t, "claude", "codex", nil, "")
			r.relay(t, "words for chat")
			for range 9 {
				r.again(t, 2*time.Hour, r.missing)
			}
			tries, start := r.missing(), time.Now()
			tc.choose(t, r)
			r.settle(t, "the message goes in", func() bool { sent, _ := r.hub.sentTo("active"); return len(sent) == 1 })
			sent, _ := r.hub.sentTo("active")
			if took := time.Since(start); took > 10*time.Second || sent[0].Launcher != tc.want || r.missing() != tries {
				t.Fatalf("after %v on %s, %d more tries, want it on %s", took, sent[0].Launcher, r.missing()-tries, tc.want)
			}
		})
	}
}

// A conversation on a gateway that held a sign-in goes on nowhere by itself once the gateway is deleted: only the owner's switch
// helps. The message that waits for that does not keep the switch from starting, and goes in, in the new session, right after it.
func TestHeldMessageDoesNotKeepItsConversationFromBeingSwitched(t *testing.T) {
	r := newRelayRig(t, "claude", "claude", nil, "")
	must(t, r.st.PutSetting(t.Context(), "launchers.removed", []map[string]any{{"name": "gw", "at": time.Now(), "profile": "login"}}))
	r.relay(t, "words for chat")
	for range 9 {
		r.again(t, 2*time.Hour, r.missing)
	}
	ctx, stop := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { defer close(stopped); r.Run(ctx) }()
	t.Cleanup(func() { stop(); <-stopped })
	start := time.Now()
	if code, body := r.call(t, http.MethodPost, "assistant/conversations/chat/switch",
		`{"operation_id":"op-now","expected_epoch":2,"source_machine_id":"server","machine_id":"server","launcher":"gw-key"}`); code != http.StatusOK {
		t.Fatalf("switching: %d %s", code, body)
	}
	r.settle(t, "the message goes in after the switch", func() bool { sent, _ := r.hub.sentTo("fresh"); return len(sent) == 1 })
	sent, _ := r.hub.sentTo("fresh")
	if old, _ := r.hub.sentTo("active"); len(old) != 0 || sent[0].Launcher != "gw-key" || !strings.Contains(sent[0].Text, "words for chat") || time.Since(start) > 15*time.Second {
		t.Fatalf("after %v: the old session was sent %+v, the new one %+v", time.Since(start), old, sent)
	}
}

// A message that may have arrived keeps its conversation where it is, also when a later try finds the computer away: moved, it
// could be worked on twice. While it is certain that nothing was taken, the owner can switch.
func TestMessageThatMayHaveArrivedKeepsItsConversationInPlace(t *testing.T) {
	for name, tried := range map[string]time.Time{"may have arrived": time.Now().Add(-time.Minute), "never sent": {}} {
		t.Run(name, func(t *testing.T) {
			r := newRelayRig(t, "claude", "claude", nil, "")
			// What a restart finds: the message was looked for as often as it is, and is to be sent again.
			msg := map[string]any{"from": "main-chat", "from_title": "Main chat", "tool": "conversation_send", "text": "words for chat",
				"at": time.Now().Add(-time.Minute), "queued_at": time.Now().Add(-time.Minute)}
			if !tried.IsZero() {
				msg["tried_at"], msg["looks"] = tried, 3
			}
			must(t, r.st.PutSetting(t.Context(), "assistant.relay", map[string]any{"queue": map[string]any{"chat": []any{msg}}}))
			r.hub.away.Store(true)
			r.later(t, time.Minute) // once: another try would find the computer back
			r.settle(t, "a try finds the computer away", func() bool { return r.said("next retry in") > 0 })
			r.hub.away.Store(false) // nothing else is against the switch
			if sent, _ := r.hub.sentTo("active"); len(sent) != 0 {
				t.Fatalf("chat was sent %+v", sent)
			}
			busy := 0
			r.settle(t, "the switch starts, or is refused each time", func() bool { // a try that is still going on is a reason too
				code, body := r.call(t, http.MethodPost, "assistant/conversations/chat/switch",
					`{"operation_id":"op-now","expected_epoch":2,"source_machine_id":"server","machine_id":"server","launcher":"gw-key"}`)
				if code == http.StatusOK {
					return true
				}
				if !strings.Contains(body, `"code":"busy"`) {
					t.Fatalf("switching: %d %s", code, body)
				}
				busy++
				return busy == 50 && !tried.IsZero()
			})
			if !tried.IsZero() && busy < 50 {
				t.Fatal("the conversation was moved away from a message that may have arrived")
			}
		})
	}
}
