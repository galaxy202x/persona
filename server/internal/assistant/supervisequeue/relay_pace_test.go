package supervisequeue_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

const retryBase = 30 * time.Second

// queuedMessage is a message that waits for a conversation.
type queuedMessage struct {
	id         string
	from, tool string
	mayBeThere bool
	queued     time.Time
}

func (m queuedMessage) sentBy() supervisequeue.Sender {
	return supervisequeue.SentBy(m.id, m.from, m.tool, m.mayBeThere, m.queued)
}

// refusal is a computer's answer with code that says that it did not take the message.
func refusal(code string) error {
	data := `{"delivered":"none","launcher":"gw"}`
	if code == "explicit_switch_required" {
		code, data = "bad_request", `{"delivered":"none","reason":"explicit_switch_required"}`
	}
	return &rpc.Error{Code: code, Message: "not taken", Data: json.RawMessage(data)}
}

// hub is the manager's side of the rules: what is queued and what everybody was told, with the parts that a restart loses.
type hub struct {
	fails    map[string]int
	backoff  map[string]time.Duration // by message
	setup    supervisequeue.SetupTracker
	offline  supervisequeue.OfflineTracker
	notified map[string][]string
	queues   map[string][]queuedMessage
}

func (h *hub) holds() *supervisequeue.HeldQueues {
	return supervisequeue.NewHeldQueues(&h.setup, &h.offline, &h.notified)
}

// waits reports whether a message waits at conv whose sender from hears of its fate.
func (h *hub) waits(conv, from string) bool {
	return slices.ContainsFunc(h.queues[conv], func(m queuedMessage) bool {
		return m.from == from && from != "" && from != conv && strings.HasPrefix(m.tool, "conversation_")
	})
}

// next is what follows for the message id after a refusal with code.
func (h *hub) next(conv, id, code string, queued, now time.Time) (end string, delay time.Duration) {
	if h.backoff == nil {
		h.backoff = map[string]time.Duration{}
	}
	end, delay = h.holds().Next(&h.fails, conv, id, refusal(code), classOf(code), 3, queued, retryBase, h.backoff[id], now)
	h.backoff[id] = delay
	return end, delay
}

// tried is the message id of conv's queue, none for "".
func (h *hub) tried(conv, id string) supervisequeue.Sender {
	for _, m := range h.queues[conv] {
		if id != "" && m.id == id {
			return m.sentBy()
		}
	}
	return supervisequeue.Sender{}
}

// fail is a try at conv on machine with the message id ("" any) that is refused with code, and who is told of it.
func (h *hub) fail(conv, machine, id, code string, now time.Time, answered ...string) (wait time.Duration, owner int, senders []string, about prompts.RelayRefused) {
	failed := supervisequeue.RecordFailed(h.holds(), conv, conv, "hub", machine, h.tried(conv, id), refusal(code), h.queues, queuedMessage.sentBy, retryBase, now)
	failed.Tell(answered, func(string, string) { owner++ }, func(m queuedMessage, a prompts.RelayRefused) { senders, about = append(senders, m.from), a })
	wait, _, _ = failed.Retry(0)
	return wait, owner, senders, about
}

func classOf(code string) int {
	raw, _ := supervisequeue.ErrorCode(refusal(code))
	return supervisequeue.ClassifyRelayFailure(refusal(code), raw, true, "switching", "machine_offline", "node_closed")
}

// What each refusal comes to, by the code it came with, when it goes on and on: when the sender and the owner hear of it, when
// the message is given up, and the longest wait between two tries. The times are those of the tries, which start with the first
// one and double their gap from 30 seconds.
func TestPaceOfEveryRefusal(t *testing.T) {
	const none = time.Duration(-1)
	type pace struct{ sender, owner, end, gap time.Duration }
	var (
		// Somebody has to put it right: both hear at once, it is never given up.
		setup = pace{0, 0, none, time.Hour}
		// It passes by itself: the sender hears at once, the owner after an hour, and it ends after a day.
		waits = pace{0, 65*time.Minute + 30*time.Second, 24*time.Hour + 5*time.Minute + 30*time.Second, 10 * time.Minute}
		// It passes within minutes as a rule: the sender hears after five.
		brief = pace{5 * time.Minute, time.Hour, 24 * time.Hour, 30 * time.Second}
	)
	want := map[string]pace{
		"machine_offline": {7*time.Minute + 30*time.Second, none, none, 5 * time.Minute}, // it waits for the computer
		"usage_limit":     {0, none, none, time.Hour},                                    // its owner hears of the limit itself
		"codex_writer_busy": {0, 62*time.Minute + 30*time.Second, 24*time.Hour + 2*time.Minute + 30*time.Second,
			5 * time.Minute},
	}
	for _, code := range []string{"claude_missing", "launcher_missing", "no_device", "node_outdated", "launcher_out_of_scope", "launcher_own_service",
		"launcher_other_kind", "assistant_launcher_profile_switch", "assistant_model_unresolved", "codex_default_model_unavailable", "agy_not_logged_in",
		"agy_signin_timeout", "launcher_incompatible", "launcher_key_unresolved", "cursor_acp_auth_required", "session_open_elsewhere",
		"spending_cap_exceeded", "modes_unsupported", "data_dir_too_long", "codex_writable_symlink", "write_boundary", "model_not_offered", "explicit_switch_required",
		"adapter_disabled", "adapter_credentials_missing", "adapter_config_conflict", "adapter_scope_required", "adapter_sandbox_unsupported",
		"adapter_probe_unsupported", "adapter_protocol_unsupported", "adapter_runtime_unsupported", "adapter_purpose_unsupported",
		"adapter_platform_unsupported", "adapter_target_not_found", "adapter_model_not_found", "adapter_inventory_invalid"} {
		want[code] = setup
	}
	for _, code := range []string{"agy_pool_full", "agy_cold_start_timeout", "agy_in_terminal", "cursor_acp_unavailable", "cursor_acp_handshake_failed",
		"persona_tools_startup_timeout", "persona_tools_startup_failed", "persona_tools_missing_tools", "missing_generation", "modes_codex_unconfirmed",
		"not_delivered", "runtime_away", "assistant_control_failed", "adapter_timeout", "adapter_unavailable", "adapter_revision_mismatch",
		"agy_mcp_unavailable", "assistant_start_failed", "internal", "bad_request"} {
		want[code] = waits
	}
	for _, code := range []string{"busy", "compacting", "adapter_busy", "handover", "steer_timeout", "turn_running",
		"steer_interrupt_failed", "rewind_busy", "fork_turn_running", "node_restarting", "node_reconnecting", "node_closed", "deadline", "rpc_limit_exceeded"} {
		want[code] = brief
	}
	for _, code := range slices.Concat(supervisequeue.RelayBusyCodes, supervisequeue.RelayWaitCodes, supervisequeue.RelaySetupCodes, supervisequeue.RelayToolSetupCodes) {
		if _, ok := want[code]; !ok {
			t.Errorf("%s has no pace here", code)
		}
	}
	for code, want := range want {
		if code != "usage_limit" && code != "bad_request" && !supervisequeue.Paced(classOf(code)) { // read from an "internal"; the hub's own, not sent
			t.Errorf("%s: not one that is waited out", code)
			continue
		}
		start := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
		h := &hub{queues: map[string][]queuedMessage{"chat": {{id: "1", from: "lead", tool: "conversation_send", queued: start}}}}
		got, now := pace{none, none, none, 0}, start
		for now.Sub(start) < 72*time.Hour {
			end, own := h.holds().Next(&h.fails, "chat", "1", refusal(code), supervisequeue.FailureNotNow, 3, start, retryBase, h.backoff["1"], now)
			if end != "" {
				if got.end = now.Sub(start); end != supervisequeue.CodeExpired {
					t.Errorf("%s: ends with %s", code, end)
				}
				break
			}
			h.backoff = map[string]time.Duration{"1": own}
			wait, owner, senders, about := h.fail("chat", "box", "1", code, now)
			wait = max(wait, own, retryBase) // the drain's own
			if owner > 0 {
				if got.owner != none {
					t.Errorf("%s: the owner is told again after %v", code, now.Sub(start))
				}
				got.owner = now.Sub(start)
			}
			if len(senders) > 0 {
				if got.sender != none || len(senders) > 1 {
					t.Errorf("%s: the sender is told again after %v", code, now.Sub(start))
				}
				if got.sender = now.Sub(start); !about.Held || about.Code != code || about.Passing != (want.end != none) {
					t.Errorf("%s: the sender is told %+v", code, about)
				}
			}
			got.gap = max(got.gap, wait)
			now = now.Add(wait)
		}
		if got != want {
			t.Errorf("%s: got %+v, want %+v", code, got, want)
		}
	}
}

// Whatever happens to conversations on two computers, in whatever order and with restarts in between: the owner hears once of
// the same problem on the same computer while a conversation it holds up still waits. A sender hears once that its messages
// wait, and that they go in when none of those that were refused is left; when all of its messages there are gone some other
// way, the next one is news to it again, and one that is taken at once is not. Nobody is told of what passes before its time, and a
// message ends when, and only when, its conversation refused messages for a day for what passes by itself, without a pause of
// more than three hours. After a day without any refusal, the next one is news.
func TestHeldQueuesTellEverybodyOnce(t *testing.T) {
	type problem struct{ machine, code string }
	type stretch struct {
		kind        string
		since, last time.Time
	}
	type model struct {
		owner   map[problem]bool // what the owner counts as told of, from this conversation
		senders map[string]bool  // sender and what it was told of
		now     *stretch         // nil when nothing was refused since the last restart
		saved   *stretch         // what a restart leaves of it
		code    string
		refused map[string]bool // messages
	}
	chats := map[string]string{"a": "box", "b": "box", "c": "mini"}
	names := slices.Sorted(maps.Keys(chats))
	kinds := map[string]string{"launcher_missing": "launcher_missing", "node_outdated": "node_outdated", "usage_limit": "usage_limit",
		"cursor_acp_unavailable": "passing", "busy": "passing", "machine_offline": "offline"}
	senderAfter := map[string]time.Duration{"busy": 5 * time.Minute, "machine_offline": 5 * time.Minute}
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
		h := &hub{queues: map[string][]queuedMessage{}}
		state := map[string]*model{}
		for _, name := range names {
			state[name] = &model{owner: map[problem]bool{}, senders: map[string]bool{}, refused: map[string]bool{}}
		}
		without := func(queue []queuedMessage, i int) []queuedMessage {
			return slices.Delete(slices.Clone(queue), i, i+1)
		}
		// left is what the service notes when a message left conv's queue, and before one is queued there.
		left := func(conv string, ended bool) {
			supervisequeue.Left(h.holds(), conv, h.queues[conv], queuedMessage.sentBy, ended)
			maps.DeleteFunc(state[conv].senders, func(key string, _ bool) bool { from, _, _ := strings.Cut(key, " "); return !h.waits(conv, from) })
		}
		fail := func(conv string, i int, code string) {
			m, machine, queue := state[conv], chats[conv], h.queues[conv]
			if i >= len(queue) {
				return
			}
			kind, together := kinds[code], kinds[code] != "passing"
			last := m.now
			if last == nil && m.saved != nil {
				last = &stretch{m.saved.kind, m.saved.since, m.saved.last.Add(time.Hour)}
			}
			since := now
			if last != nil && last.kind == kind && now.Sub(last.last) <= 3*time.Hour {
				since = last.since
			}
			lasted := func(msg queuedMessage) time.Duration {
				if msg.queued.After(since) {
					return now.Sub(msg.queued)
				}
				return now.Sub(since)
			}
			end, _ := h.next(conv, queue[i].id, code, queue[i].queued, now)
			if want := kind == "passing" && lasted(queue[i]) >= 24*time.Hour; (end != "") != want {
				rt.Fatalf("%s after %v of %s: ends with %q, want it to end: %v", conv, lasted(queue[i]), code, end, want)
			}
			if end != "" {
				h.queues[conv] = without(queue, i)
				if left(conv, true); len(queue) == 1 {
					*m = model{owner: map[problem]bool{}, senders: map[string]bool{}, refused: map[string]bool{}}
				}
				return
			}
			told := false
			if last != nil && now.Sub(last.last) > 24*time.Hour {
				told = len(m.owner)+len(m.senders) > 0 || m.saved != nil
				clear(m.owner)
				clear(m.senders)
				m.saved = nil
			}
			m.now, m.code = &stretch{kind, since, now}, code
			m.refused[queue[i].id] = true
			var wantSenders []string
			key := map[string]string{"passing": "wait", "offline": "wait"}[kind]
			if key == "" {
				key = kind
			}
			for _, msg := range queue {
				if !together && !m.refused[msg.id] || msg.from == "" || msg.from == conv || msg.mayBeThere || !strings.HasPrefix(msg.tool, "conversation_") ||
					m.senders[msg.from+" "+key] || lasted(msg) < senderAfter[code] {
					continue
				}
				m.senders[msg.from+" "+key], told = true, true
				wantSenders = append(wantSenders, msg.from)
			}
			wantOwner := 0
			if limit, ok := map[string]time.Duration{"passing": time.Hour, "launcher_missing": 0, "node_outdated": 0}[kind]; ok && lasted(queue[0]) >= limit && !m.owner[problem{machine, code}] {
				wantOwner, told = 1, true
				for other, its := range state {
					if other != conv && its.owner[problem{machine, code}] && len(h.queues[other]) > 0 {
						wantOwner = 0
					}
				}
				if kind == "passing" && (m.owner[problem{machine, "busy"}] || m.owner[problem{machine, "cursor_acp_unavailable"}]) {
					wantOwner = 0
				}
				m.owner[problem{machine, code}] = true
			}
			if m.saved != nil && (m.saved.kind != kind || !m.saved.since.Equal(since) || now.Sub(m.saved.last) >= time.Hour) {
				m.saved, told = nil, true
			}
			if (told || kind == "passing" && now.Sub(since) >= 5*time.Minute) && m.saved == nil {
				m.saved = &stretch{kind, since, now}
			}
			if _, owner, senders, _ := h.fail(conv, machine, queue[i].id, code, now); owner != wantOwner || !slices.Equal(senders, wantSenders) {
				rt.Fatalf("%s refuses with %s: the owner is told %d times, want %d; the senders %v, want %v; queue %+v, notified %v",
					conv, code, owner, wantOwner, senders, wantSenders, queue, h.notified)
			}
		}
		take := func(conv string, i int) {
			m, queue := state[conv], h.queues[conv]
			if i >= len(queue) {
				return
			}
			toldOf := func(from string) bool {
				for key := range m.senders {
					if strings.HasPrefix(key, from+" ") {
						return true
					}
				}
				return false
			}
			waiting, still, others := map[string]bool{}, map[string]bool{}, false
			for k, msg := range queue {
				refused := k != i && m.refused[msg.id]
				others = others || refused
				if strings.HasPrefix(msg.tool, "conversation_") && msg.from != "" && msg.from != conv {
					waiting[msg.from] = true
					still[msg.from] = still[msg.from] || refused
				}
			}
			var want []string
			for from := range waiting {
				if toldOf(from) && !still[from] {
					want = append(want, from)
				}
			}
			slices.Sort(want)
			told, _ := supervisequeue.Took(h.holds(), conv, queue[i].id, queue, queuedMessage.sentBy, false)
			if slices.Sort(told); !slices.Equal(told, want) {
				rt.Fatalf("%s takes %+v of %+v (refused %v), told %v, want %v", conv, queue[i], queue, m.refused, told, want)
			}
			maps.DeleteFunc(m.senders, func(key string, _ bool) bool { from, _, _ := strings.Cut(key, " "); return !still[from] })
			if delete(m.refused, queue[i].id); !others || m.now == nil || m.now.kind != "passing" {
				clear(m.owner)
				clear(m.refused)
				m.now, m.saved = nil, nil
			}
			h.queues[conv] = without(queue, i)
			left(conv, false)
		}
		codes := slices.Sorted(maps.Keys(kinds))
		for step := range rapid.IntRange(1, 60).Draw(rt, "steps") {
			conv := rapid.SampledFrom(names).Draw(rt, "conversation")
			m, i := state[conv], rapid.SampledFrom([]int{0, 0, 0, 1, 2}).Draw(rt, "message")
			switch event := rapid.SampledFrom([]string{"send", "send", "send", "fail", "fail", "fail", "last", "last", "take", "refused for good", "taken back", "pick", "wait", "restart"}).Draw(rt, "event"); event {
			case "refused for good":
				if i < len(h.queues[conv]) {
					h.queues[conv] = without(h.queues[conv], i)
					left(conv, false)
				}
			case "taken back": // nothing is noted
				if i < len(h.queues[conv]) {
					h.queues[conv] = without(h.queues[conv], i)
				}
			case "send":
				left(conv, false)
				h.queues[conv] = append(h.queues[conv], queuedMessage{id: fmt.Sprint(step), queued: now, mayBeThere: rapid.IntRange(0, 4).Draw(rt, "in doubt") == 0,
					from: rapid.SampledFrom([]string{"", "a", "b", "lead"}).Draw(rt, "from"),
					tool: rapid.SampledFrom([]string{"conversation_send", "conversation_send", "conversation_new", "relay_refused"}).Draw(rt, "tool")})
			case "wait":
				now = now.Add(rapid.SampledFrom([]time.Duration{time.Minute, 5 * time.Minute, time.Hour, 3 * time.Hour, 4 * time.Hour, 30 * time.Hour}).Draw(rt, "for"))
			case "restart":
				h.setup, h.offline = supervisequeue.SetupTracker{}, supervisequeue.OfflineTracker{}
				for _, m := range state {
					m.now = nil
					clear(m.refused)
				}
			case "pick": // its launcher or model changed
				convs, machines, _ := h.holds().Resume(conv, "", nil)
				if len(convs) != 1 || len(machines) != 1 || convs[0] != conv || h.setup.Remaining(conv, now) != 0 || h.offline.Remaining(conv, now) != 0 {
					rt.Fatalf("a new launcher for %s wakes %v", conv, convs)
				}
				clear(m.owner)
				clear(m.refused)
				m.now, m.saved = nil, nil
			case "take":
				take(conv, i)
			case "fail":
				fail(conv, i, rapid.SampledFrom(codes).Draw(rt, "code"))
			case "last":
				code, gap := rapid.SampledFrom(codes).Draw(rt, "code"), rapid.SampledFrom([]time.Duration{10 * time.Minute, 2 * time.Hour, 3 * time.Hour}).Draw(rt, "gap")
				for range rapid.IntRange(2, 14).Draw(rt, "tries") {
					fail(conv, i, code)
					now = now.Add(gap)
				}
			}
			for _, name := range names { // a notice that waits itself stands as long as the message it is about
				for _, from := range []string{"a", "b", "lead"} {
					told := false
					for key := range state[name].senders {
						told = told || strings.HasPrefix(key, from+" ")
					}
					if told = told && h.waits(name, from); supervisequeue.Holding(h.notified, name, from, h.queues[name], queuedMessage.sentBy) != told {
						rt.Fatalf("%s was told that its messages wait at %s, where one does: %v; notified %v", from, name, told, h.notified)
					}
				}
			}
		}
	})
}

// One message that is refused does not hold the others up: the next is tried after the ordinary gap, while the refused one
// waits longer each time.
func TestRefusedMessageLeavesTheOthersTheirTurn(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	h := &hub{queues: map[string][]queuedMessage{"chat": {{id: "1", from: "lead", tool: "conversation_send", queued: now}, {id: "2", from: "other", tool: "conversation_send", queued: now}}}}
	for try, want := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute} {
		_, own := h.next("chat", "1", "internal", now, now)
		failed := supervisequeue.RecordFailed(h.holds(), "chat", "chat", "hub", "box", h.tried("chat", "1"), refusal("internal"), h.queues, queuedMessage.sentBy, retryBase, now)
		var told []string
		failed.Tell(nil, func(string, string) {}, func(m queuedMessage, _ prompts.RelayRefused) { told = append(told, m.from) })
		look, _, _ := failed.Retry(own)
		if own != want || look != retryBase || h.setup.Remaining("chat", now) != 0 || (len(told) == 1 && told[0] == "lead") != (try == 0) {
			t.Fatalf("try %d: its own wait %v, the next look %v, the conversation's %v, told %v", try, own, look, h.setup.Remaining("chat", now), told)
		}
		now = now.Add(own)
	}
	if told, _ := supervisequeue.Took(h.holds(), "chat", "2", h.queues["chat"], queuedMessage.sentBy, false); len(told) != 0 {
		t.Fatalf("told %v that its messages go in, while one of them is still refused", told)
	}
	if told, _ := supervisequeue.Took(h.holds(), "chat", "1", h.queues["chat"][:1], queuedMessage.sentBy, false); !slices.Equal(told, []string{"lead"}) {
		t.Fatalf("told %v", told)
	}
}

// What can't leave the queue goes on after its day, at the pace that it had by then, and nobody hears of it again.
func TestWhatStaysAfterItsDay(t *testing.T) {
	start := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	h := &hub{queues: map[string][]queuedMessage{"chat": {{id: "1", from: "approval-result-1", tool: "ask_answer", queued: start}}}}
	owners, over := 0, 0
	for now := start; now.Sub(start) < 40*time.Hour; {
		end, own := h.next("chat", "1", "cursor_acp_unavailable", start, now)
		if end != "" {
			if over++; own != 10*time.Minute {
				t.Fatalf("after %v it is tried again in %v", now.Sub(start), own)
			}
		}
		_, owner, _, _ := h.fail("chat", "box", "1", "cursor_acp_unavailable", now)
		owners += owner
		now = now.Add(own)
	}
	if owners != 1 || over < 90 {
		t.Fatalf("the owner is told %d times, its day is over at %d tries", owners, over)
	}
}

// A supervision model that does not fit holds supervision only: what else the conversation refuses has its hour and its day.
func TestSupervisionModelHoldHasItsOwnCount(t *testing.T) {
	start := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	h := &hub{queues: map[string][]queuedMessage{"chat": {{id: "1", from: "lead", tool: "conversation_send", queued: start}, {id: "2", from: "supervise", tool: "supervise", queued: start}}}}
	owners, ended := map[string]int{}, time.Duration(0)
	for now := start; ended == 0 && now.Sub(start) < 40*time.Hour; now = now.Add(30 * time.Minute) {
		if end, _ := h.next("chat", "1", "internal", start, now); end != "" {
			ended = now.Sub(start)
		}
		for id, code := range map[string]string{"1": "internal", "2": "supervision_model_incompatible"} {
			_, owner, _, _ := h.fail("chat", "box", id, code, now)
			owners[code] += owner
		}
	}
	if ended != 24*time.Hour || owners["internal"] != 1 || owners["supervision_model_incompatible"] != 1 {
		t.Fatalf("ends after %v, the owner is told %v", ended, owners)
	}

	now := start.Add(40 * time.Hour)
	h.fail("chat", "box", "2", "supervision_model_incompatible", now)
	h.fail("chat", "box", "1", "launcher_missing", now)
	h.fail("chat", "box", "2", "supervision_model_incompatible", now)
	if told, _ := supervisequeue.Took(h.holds(), "chat", "1", h.queues["chat"], queuedMessage.sentBy, false); !slices.Equal(told, []string{"lead"}) {
		t.Fatalf("a message went in, told %v", told)
	}
	h.queues["chat"] = h.queues["chat"][1:]
	if supervisequeue.OnlyChangeHelps(h.holds(), "chat", h.queues["chat"], queuedMessage.sentBy, now) {
		t.Fatal("the missing launcher still counts after a message went in")
	}
}

// Who sends to a conversation while it takes nothing hears so at once, and once.
func TestSendingBehindAHeldMessage(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	h, saves := &hub{queues: map[string][]queuedMessage{"chat": {{id: "1", from: "lead", tool: "conversation_send", queued: now}}}}, 0
	save := func() { saves++ }
	if note := h.holds().Behind("chat", "other", now, save); note != "" {
		t.Fatalf("nothing was refused there: %q", note)
	}
	h.fail("chat", "box", "1", "launcher_missing", now)
	for range 2 {
		if note := h.holds().Behind("chat", "other", now.Add(time.Minute), save); !strings.Contains(note, "(launcher_missing)") || saves != 1 {
			t.Fatalf("the note says %q, %d saves", note, saves)
		}
	}
	h.queues["chat"] = append(h.queues["chat"], queuedMessage{id: "2", from: "other", tool: "conversation_send", queued: now.Add(time.Minute)})
	if _, _, senders, _ := h.fail("chat", "box", "2", "launcher_missing", now.Add(time.Hour)); len(senders) != 0 {
		t.Fatalf("told again: %v", senders)
	}
	h.fail("chat", "box", "1", "busy", now.Add(2*time.Hour))
	if note := h.holds().Behind("chat", "third", now.Add(2*time.Hour), save); note != "" || saves != 1 {
		t.Fatalf("a busy conversation is no hold: %q", note)
	}
}

// A sender that got the refusal as the answer of its own send is not told again, but still hears that its message goes in.
func TestAnsweredSenderIsNotToldAgain(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	h := &hub{queues: map[string][]queuedMessage{"chat": {{id: "1", from: "lead", tool: "conversation_send", queued: now}, {id: "2", from: "other", tool: "conversation_send", queued: now}}}}
	if _, _, senders, _ := h.fail("chat", "box", "1", "launcher_missing", now, "lead"); !slices.Equal(senders, []string{"other"}) {
		t.Fatalf("told %v", senders)
	}
	if _, _, senders, _ := h.fail("chat", "box", "1", "launcher_missing", now.Add(time.Minute)); len(senders) != 0 {
		t.Fatalf("told again: %v", senders)
	}
	if told, changed := supervisequeue.Took(h.holds(), "chat", "1", h.queues["chat"], queuedMessage.sentBy, false); !changed || !slices.Equal(told, []string{"lead", "other"}) || len(h.notified) != 0 {
		t.Fatalf("told that they go in: %v (%v), left %v", told, changed, h.notified)
	}
}

// Two messages that go in with one result of a tool are both off the queue before the first of them is noted.
func TestTwoSendersHearOfOneResult(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	batch := []queuedMessage{{id: "1", from: "lead", tool: "conversation_send", queued: now}, {id: "2", from: "other", tool: "conversation_send", queued: now}}
	h := &hub{queues: map[string][]queuedMessage{"chat": batch}}
	h.fail("chat", "box", "1", "launcher_missing", now)
	for _, m := range batch {
		if told, _ := supervisequeue.Took(h.holds(), "chat", m.id, []queuedMessage{m}, queuedMessage.sentBy, false); !slices.Equal(told, []string{m.from}) {
			t.Fatalf("message %s went in, told %v", m.id, told)
		}
	}
	if len(h.notified) != 0 {
		t.Fatalf("left %v", h.notified)
	}
}

// What an earlier version told the owner of, by the code alone, is not told again after an update.
func TestNoticeOfAnEarlierVersionCounts(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	h := &hub{notified: map[string][]string{"chat": {"launcher_missing"}}, queues: map[string][]queuedMessage{"chat": {{from: "todo", tool: "notice", queued: now}}}}
	for i, code := range []string{"launcher_missing", "launcher_missing", "node_outdated"} {
		if _, owner, _, _ := h.fail("chat", "box", "", code, now); owner != i/2 {
			t.Fatalf("try %d (%s): the owner is told %d times", i, code, owner)
		}
	}
}

// A version from before the marks "on:" and "since:" finds the plain code beside them, by the same functions as then: it does not
// tell the owner again, tells them of another problem, and drops all of a conversation's marks when a message goes in there.
// Coming back to this version, nobody is told again of what this one had told them.
func TestEarlierVersionReadsTheMarks(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	message := func(id string) []queuedMessage {
		return []queuedMessage{{id: id, from: "lead", tool: "conversation_send", queued: now}}
	}
	h := &hub{queues: map[string][]queuedMessage{"a": message("1"), "b": message("2"), "c": message("3")}}
	for _, conv := range []string{"a", "b"} { // the notice for a covers b
		h.fail(conv, "box", "", "launcher_missing", now)
	}
	h.fail("c", "box", "", "cursor_acp_unavailable", now)
	h.fail("c", "box", "", "cursor_acp_unavailable", now.Add(time.Hour))
	want := map[string][]string{
		"a": {"told:lead:launcher_missing", "on:launcher_missing box gw", "launcher_missing", "since:launcher_missing:1798243200:1798243200"},
		"b": {"told:lead:launcher_missing", "on:launcher_missing box gw", "launcher_missing", "since:launcher_missing:1798243200:1798243200"},
		"c": {"told:lead:passing", "on:cursor_acp_unavailable box gw", "cursor_acp_unavailable", "since:passing:1798243200:1798246800"},
	}
	raw, err := json.Marshal(h.notified)
	var read map[string][]string
	if err != nil || json.Unmarshal(raw, &read) != nil || !maps.EqualFunc(read, want, slices.Equal) {
		t.Fatalf("saved %s, want %v", raw, want)
	}
	for conv, code := range map[string]string{"a": "launcher_missing", "b": "launcher_missing", "c": "cursor_acp_unavailable"} {
		if _, again := supervisequeue.MarkSetupNotice(read, conv, code); again {
			t.Errorf("%s: the owner is told again of %s", conv, code)
		}
		if _, newly := supervisequeue.MarkSetupNotice(read, conv, "node_outdated"); !newly {
			t.Errorf("%s: the owner is not told of another problem", conv)
		}
		left, changed := new(supervisequeue.SetupTracker).Delivered(read, conv, false)
		if _, kept := left[conv]; kept || !changed || len(left) != 2 {
			t.Errorf("%s took a message: left %v", conv, left)
		}
		back := &hub{queues: h.queues, notified: read}
		if _, owner, senders, _ := back.fail(conv, "box", "", code, now.Add(2*time.Hour)); owner != 0 || len(senders) != 0 {
			t.Errorf("%s, back on this version: the owner is told %d times, and %v", conv, owner, senders)
		}
	}
}

// Only a problem that somebody has to put right, or a computer that is away, lets a conversation be switched while messages
// wait for it, and never one of which an earlier try may have arrived.
func TestOnlyChangeHelps(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	for code, want := range map[string]bool{"": false, "supervision_model_incompatible": false, "launcher_missing": true, "agy_not_logged_in": true, "explicit_switch_required": true, "bad_request": false, "usage_limit": true,
		"machine_offline": true, "agy_mcp_unavailable": false, "busy": false, "cursor_acp_unavailable": false, "internal": false} {
		for _, doubt := range []bool{false, true} {
			h := &hub{queues: map[string][]queuedMessage{"chat": {{from: "lead", tool: "conversation_send", queued: now}, {from: "lead", tool: "conversation_send", mayBeThere: doubt, queued: now}}}}
			if code != "" {
				h.fail("chat", "box", "", code, now)
			}
			if got := supervisequeue.OnlyChangeHelps(h.holds(), "chat", h.queues["chat"], queuedMessage.sentBy, now); got != (want && !doubt) {
				t.Errorf("%q, in doubt %v: %v", code, doubt, got)
			}
			if code != "" && supervisequeue.OnlyChangeHelps(h.holds(), "chat", h.queues["chat"], queuedMessage.sentBy, now.Add(4*time.Hour)) {
				t.Errorf("%q, refused four hours ago: a message that is only next in line does not keep the conversation there", code)
			}
			if h.fail("chat", "box", "", "busy", now); supervisequeue.OnlyChangeHelps(h.holds(), "chat", h.queues["chat"], queuedMessage.sentBy, now) {
				t.Errorf("%q, then busy: still not blocked", code)
			}
		}
	}
}

// Any mark of an earlier try means that the message may be there, on it or kept beside it.
func TestSenderOfAMessageThatWasTried(t *testing.T) {
	at := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	type message = db.RelayMessage[struct{}, struct{}]
	for name, tc := range map[string]struct {
		msg     message
		doubted map[string]time.Time
		want    bool
	}{
		"never tried":         {msg: message{}},
		"tried":               {msg: message{TriedAt: at}, want: true},
		"in doubt":            {msg: message{DoubtedAt: at}, want: true},
		"queued there":        {msg: message{DeliveryQueued: true}, want: true},
		"in doubt, kept here": {doubted: map[string]time.Time{"1": at}, want: true},
		"another in doubt":    {doubted: map[string]time.Time{"2": at}},
	} {
		tc.msg.From, tc.msg.Tool, tc.msg.At = "lead", "conversation_send", at
		if got := supervisequeue.SenderOf("1", &tc.msg, tc.doubted); got != supervisequeue.SentBy("1", "lead", "conversation_send", tc.want, at) {
			t.Errorf("%s: %+v, want it may be there: %v", name, got, tc.want)
		}
	}
}

// The owner's own message to a conversation lets what waits there be tried after it, whatever it waited for; a change somewhere
// else does so for what has to be put right, and leaves alone what passes by itself.
func TestWhatEndsAWait(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	for code, broad := range map[string]bool{"launcher_missing": true, "agy_not_logged_in": true, "machine_offline": false, "agy_mcp_unavailable": false, "codex_writer_busy": false} {
		waits := func(h *hub) bool { return max(h.setup.Remaining("chat", now), h.offline.Remaining("chat", now)) > 0 }
		start := func() *hub {
			h := &hub{queues: map[string][]queuedMessage{"chat": {{from: "lead", tool: "conversation_send", queued: now}}}}
			for range 5 {
				h.fail("chat", "box", "", code, now)
			}
			return h
		}
		h := start()
		h.holds().RetryNow("other")
		if h.holds().RetryNow("chat"); waits(h) {
			t.Errorf("%s: still waits after the owner wrote", code)
		}
		if wait, owner, senders, _ := h.fail("chat", "box", "", code, now); owner != 0 || len(senders) != 0 || wait > 10*time.Minute {
			t.Errorf("%s: after the owner wrote, a new failure waits %v and tells %d, %v", code, wait, owner, senders)
		}
		same := func(a, b string) bool { return a == b }
		for machine, reached := range map[string]bool{"": true, "box": true, "hub": true, "mini": false} { // it runs on box, and is hub's
			h = start()
			if convs, _, _ := h.holds().Resume("", machine, same); (len(convs) == 1) != (broad && reached) || waits(h) == (broad && reached) {
				t.Errorf("%s: a change on %q wakes %v, want %v", code, machine, convs, broad && reached)
			}
		}
	}
}

// The code a refusal goes by when the computer named none.
func TestHeldCodeWithoutOne(t *testing.T) {
	for want, err := range map[string]error{
		"internal":        &rpc.Error{Message: "the launcher did not start"},
		"not_sent":        rpc.NotSent(context.DeadlineExceeded),
		"session_invalid": &rpc.Error{Message: `invalid session id "chat"`},
		"usage_limit":     &rpc.Error{Code: "internal", Message: "Individual quota reached. Resets in 167h10m55s."},
	} {
		if got := supervisequeue.HeldCode(err); got != want {
			t.Errorf("%v goes by %q, want %q", err, got, want)
		}
	}
}

// The owner is pushed once for all messages that end on a computer around the same time.
func TestExpiredNoticeOncePerComputer(t *testing.T) {
	var tr supervisequeue.SetupTracker
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	for i, tc := range []struct {
		machine, conv string
		after         time.Duration
		want          bool
	}{{"box", "a", 0, true}, {"box", "a", time.Second, false}, {"box", "b", 59 * time.Minute, false}, {"mini", "c", time.Second, true}, {"box", "b", time.Minute, true}} {
		if now = now.Add(tc.after); tr.RefusalNoticeDue(tc.machine, tc.conv, supervisequeue.CodeExpired, now) != tc.want {
			t.Errorf("%d: %+v", i, tc)
		}
	}
	if key := supervisequeue.RefusedBodyKey("supervise", "supervise", supervisequeue.CodeExpired, false); key != "assistant-conversations.relay_expired" {
		t.Errorf("body key = %q", key)
	}
}

// What the owner reads names what to do for each kind of problem, in every language, and replaces, on the phone, an earlier
// notice of the same problem on the same computer.
func TestHeldNoticeByProblem(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		titles := map[string]string{}
		for _, code := range []string{"launcher_missing", "agy_not_logged_in", "spending_cap_exceeded", "node_outdated", "launcher_out_of_scope", "launcher_incompatible", "agy_mcp_unavailable", "busy"} {
			n := supervisequeue.SetupHeldNotice(lang, "box", "chat", "Research", code, "gw")
			if other, ok := titles[n.Title]; ok || !strings.Contains(n.Body, "Research") || strings.Contains(n.Title+n.Body, "relay_") || strings.Contains(n.Body, "{") {
				t.Errorf("%s %s: %q, %q (as %s)", lang, code, n.Title, n.Body, other)
			}
			titles[n.Title] = code
		}
	}
	id := func(machine, conv, code, launcher string) string {
		n := supervisequeue.SetupHeldNotice(i18n.En, machine, conv, conv, code, launcher)
		return fmt.Sprint(n.ID, n.RelatedKey)
	}
	first := id("box", "a", "launcher_missing", "gw")
	if first != id("box", "b", "launcher_missing", "gw") {
		t.Error("another conversation with the same problem is another notice")
	}
	for _, other := range []string{id("mini", "a", "launcher_missing", "gw"), id("box", "a", "launcher_missing", "gw2"), id("box", "a", "node_outdated", "gw")} {
		if other == first {
			t.Error("another problem replaces the notice")
		}
	}
}
