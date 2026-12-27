//go:build !windows

package peerrelaytest_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	bashGateSID = "99999999-9999-4999-8999-999999999999"
	bashGateCwd = "/tmp/workspace"

	pivotCommand = "rm -rf /"
	docCommand   = "lark-cli docs +update --doc doxcn1 --markdown hi"
	sendCommand  = `ex POST /conversations/F1/messages '{"text":"original"}'`
)

// cardKind names the check that asked for a card: "taint", "write" (the write boundary) or "lark" (a command gate).
func cardKind(ix proto.Interaction) string {
	switch {
	case isTaintCard(ix):
		return "taint"
	case ix.Summary == i18n.T(i18n.Default, "node-write-boundary.confirm"):
		return "write"
	}
	return "lark"
}

// gatePolicy gives the node one command gate, ex: reads pass, /denied is refused, anything else needs a card.
func gatePolicy(p *proto.AssistantLark) {
	proxiedGatePolicy(p)
	p.Gates[0].Auth = nil
}

// proxiedGatePolicy is gatePolicy with the credentials at the node's proxy, which an editable message needs.
func proxiedGatePolicy(p *proto.AssistantLark) {
	p.Gates = []proto.CommandGate{{Command: "ex", Script: "example/scripts/ex.sh", Title: "Example",
		Env: map[string]string{"EXAMPLE_BASE": "http://127.0.0.1:1", "EXAMPLE_TOKEN": "test-token"}, BaseEnv: "EXAMPLE_BASE",
		Secret: []string{"EXAMPLE_TOKEN"}, PathPrefix: "/api/v1", Auth: &proto.GateAuth{Header: "Authorization", Value: "Bearer ${EXAMPLE_TOKEN}"},
		Rules: []proto.LarkRule{{Method: "GET", Path: "**", Action: "allow"}, {Method: "*", Path: "/denied", Action: "deny"}, {Method: "*", Path: "**", Action: "confirm"}}}}
}

func docPolicy(p *proto.AssistantLark) { p.OutboundDocBriefMode = proto.OutboundComposeModeEnforce }

func gateSeed(tainted bool, state map[string]any) json.RawMessage {
	now := time.Now().UTC().Truncate(time.Second)
	seed := map[string]any{"launcher": "claude", "cwd": bashGateCwd, "started_at": now}
	if tainted {
		seed["content_taint"] = proto.NewContentTaint(proto.TaintSourceInbox, "inbox:item-1", "lin-gate", 3, true, now)
	}
	maps.Copy(seed, state)
	raw, _ := json.Marshal(seed)
	return raw
}

// gateReply is what the node socket answers a hook with, and what the hook would print of it.
type gateReply struct {
	Retry  bool            `json:"retry"`
	Output json.RawMessage `json:"output"`
}

// decision is "retry", the permissionDecision, or "" when the hook leaves the call to the terminal.
func (r gateReply) decision() string {
	if r.Retry {
		return "retry"
	}
	return r.printed().Decision
}

type gatePrinted struct {
	Decision     string         `json:"permissionDecision"`
	Reason       string         `json:"permissionDecisionReason"`
	UpdatedInput map[string]any `json:"updatedInput"`
}

func (r gateReply) printed() gatePrinted {
	var out struct {
		Hook gatePrinted `json:"hookSpecificOutput"`
	}
	_ = json.Unmarshal(r.Output, &out)
	return out.Hook
}

// gateCall is one hook on its own connection to the node socket. The hook program retries by itself and never shows
// the "retry" reply, so the tests speak the socket's protocol.
type gateCall struct {
	conn  *net.UnixConn
	reply chan gateReply
}

func openGateCall(t *testing.T, req nodeclient.Request) *gateCall {
	t.Helper()
	conn, err := net.Dial("unix", nodeclient.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		t.Fatal(err)
	}
	c := &gateCall{conn: conn.(*net.UnixConn), reply: make(chan gateReply, 1)}
	go func() {
		defer close(c.reply)
		var reply gateReply
		line, err := bufio.NewReader(conn).ReadBytes('\n')
		if err == nil && json.Unmarshal(line, &reply) == nil {
			c.reply <- reply
		}
	}()
	return c
}

func (c *gateCall) wait(t *testing.T) gateReply {
	t.Helper()
	reply, ok := <-c.reply
	if !ok {
		t.Fatal("the node closed the hook's connection without an answer")
	}
	return reply
}

// stepsNow is what the node told the manager of its checks so far. The node answers on the connection it reports on, so
// after one more round trip every report sent before is in.
func (h *taintNodeHarness) stepsNow(t *testing.T) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := h.manager.Call(ctx, "node.info", map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.steps)
}

func gateRequest(sid, tool, permMode string, input map[string]any, writeBoundary bool) nodeclient.Request {
	raw, _ := json.Marshal(map[string]any{"session_id": sid, "cwd": bashGateCwd, "permission_mode": permMode,
		"hook_event_name": "PreToolUse", "tool_name": tool, "tool_use_id": "toolu_gate", "tool_input": input})
	at := time.Now().UTC()
	return nodeclient.Request{Kind: "hook", Input: raw, Attempt: "attempt-gate", CreatedAt: &at, WriteBoundary: writeBoundary}
}

// The order of the checks on one Bash call, and which answer ends them, are the rule that says what may run: want lists
// what the manager is told of them, in order, and the decision is the hook's. A check that must not run any more leaves
// no trace there.
func TestHookBashChecksRunInOrder(t *testing.T) {
	t.Setenv(execpolicy.EnvTaintExecPolicyMode, string(proto.TaintExecPolicyEnforce))
	const everything = pivotCommand + " && " + docCommand
	var (
		assistant = map[string]any{"runtime_assistant": true}
		mainConv  = map[string]any{"runtime_assistant": true, "is_main": true}
		with      = func(state map[string]any, key string, value any) map[string]any {
			state = maps.Clone(state)
			state[key] = value
			return state
		}
		yes      = proto.Resolution{Allow: new(true)}
		no       = proto.Resolution{Allow: new(false), Message: "the owner said no"}
		bounds   = proto.BoundaryConstraints{NoFileWrites: true}
		docSteer = larkgateport.UncoveredDocWriteRedirectMessage()
	)
	const boundary = "shell write boundary"
	for _, tc := range []struct {
		name     string
		state    map[string]any
		clean    bool // no content taint
		command  string
		permMode string // of the hook; "" is bypassPermissions
		mode     proto.AssistantWriteMode
		marked   bool // the hook says its conversation started with the write boundary
		policy   func(*proto.AssistantLark)
		answers  map[string]proto.Resolution // by cardKind; no others may be asked
		want     string
		decision string
		reason   string
	}{
		// A read-only task and a task's boundaries are checked before anything here, in that order.
		{name: "task/read-only before its boundaries", state: map[string]any{"dispatch_readonly": true, "boundary_constraints": bounds}, command: pivotCommand, mode: proto.AssistantWriteConfirm, marked: true,
			decision: "deny", reason: "report_to_supervisor"},
		{name: "task/boundaries before the Bash checks", state: map[string]any{"boundary_constraints": bounds}, command: pivotCommand, mode: proto.AssistantWriteConfirm, marked: true,
			decision: "deny", reason: "boundary_constraints (no_file_writes)"},

		// An ordinary session: content taint, then the document redirect, then the write boundary when marked.
		{name: "ordinary/taint refused", command: everything, mode: proto.AssistantWriteConfirm, marked: true, policy: docPolicy,
			answers: map[string]proto.Resolution{"taint": no}, want: "pivot taint", decision: "deny", reason: "the owner said no"},
		{name: "ordinary/taint approved skips the redirect without a write boundary", command: everything, mode: proto.AssistantWriteConfirm, policy: docPolicy,
			answers: map[string]proto.Resolution{"taint": yes}, want: "pivot taint", decision: "allow"},
		{name: "ordinary/redirect before the write boundary", command: everything, mode: proto.AssistantWriteConfirm, marked: true, policy: docPolicy,
			answers: map[string]proto.Resolution{"taint": yes}, want: "pivot taint", decision: "deny", reason: docSteer},
		{name: "ordinary/redirect without taint", clean: true, command: everything, mode: proto.AssistantWriteConfirm, marked: true, policy: docPolicy,
			decision: "deny", reason: docSteer},
		{name: "ordinary/both cards approved", command: pivotCommand, mode: proto.AssistantWriteConfirm, marked: true,
			answers: map[string]proto.Resolution{"taint": yes, "write": yes}, want: "pivot taint write", decision: "allow"},
		{name: "ordinary/write card refused", command: pivotCommand, mode: proto.AssistantWriteConfirm, marked: true,
			answers: map[string]proto.Resolution{"taint": yes, "write": no}, want: "pivot taint write", decision: "deny", reason: boundary},
		{name: "ordinary/write boundary refuses after the taint approval", command: pivotCommand, mode: proto.AssistantWriteEnforce, marked: true,
			answers: map[string]proto.Resolution{"taint": yes}, want: "pivot taint", decision: "deny", reason: boundary},
		{name: "ordinary/write boundary has no say, so the taint approval is not printed", command: pivotCommand, mode: proto.AssistantWriteOff, marked: true,
			answers: map[string]proto.Resolution{"taint": yes}, want: "pivot taint"},
		{name: "ordinary/the hook's own mode decides on taint", state: map[string]any{"app_mode": proto.ModeBypass}, command: pivotCommand, permMode: proto.ModePlan,
			want: "pivot", decision: "deny", reason: "explicit owner approval required"},
		{name: "ordinary/computer use before everything", command: "cua-driver call click {} extra && " + everything, mode: proto.AssistantWriteConfirm, marked: true, policy: docPolicy,
			decision: "deny", reason: "could not follow this command's cua-driver call"},

		// A router session may use Persona's tools only, also one the node does not take for an assistant's: none of its
		// Bash calls passes early.
		{name: "router/refused before the Bash checks", state: with(assistant, "session_profile", "router"), command: pivotCommand,
			decision: "deny", reason: nodekit.RouterToolDeniedMessage},
		{name: "router/not known as an assistant, tainted", state: map[string]any{"session_profile": "router"}, command: pivotCommand,
			decision: "deny", reason: nodekit.RouterToolDeniedMessage},
		{name: "router/not known as an assistant, ordinary call", state: map[string]any{"session_profile": "router"}, clean: true, command: "echo hi",
			decision: "deny", reason: nodekit.RouterToolDeniedMessage},

		// The assistant: the command gate (with the write boundary inside, marked or not), then content taint.
		{name: "assistant/gate rule refuses", state: assistant, command: "ex POST /denied '{}' && " + pivotCommand, policy: gatePolicy,
			decision: "deny", reason: "POST /denied"},
		{name: "assistant/gate card approved, taint not asked", state: assistant, command: sendCommand + " && " + pivotCommand, policy: gatePolicy,
			answers: map[string]proto.Resolution{"lark": yes}, want: "lark", decision: "allow"},
		{name: "assistant/gate card refused", state: assistant, command: sendCommand + " && " + pivotCommand, policy: gatePolicy,
			answers: map[string]proto.Resolution{"lark": no}, want: "lark", decision: "deny", reason: "the owner said no"},
		{name: "assistant/gate leaves the call to the taint check", state: assistant, command: pivotCommand, policy: gatePolicy,
			answers: map[string]proto.Resolution{"taint": yes}, want: "pivot taint", decision: "allow"},
		{name: "assistant/taint uses the session's mode: plan", state: with(assistant, "app_mode", proto.ModePlan), command: pivotCommand,
			want: "pivot", decision: "deny", reason: "explicit owner approval required"},
		{name: "assistant/taint uses the session's mode: not the hook's plan", state: with(assistant, "app_mode", proto.ModeBypass), command: pivotCommand, permMode: proto.ModePlan,
			answers: map[string]proto.Resolution{"taint": yes}, want: "pivot taint", decision: "allow"},
		{name: "assistant/redirect before the write boundary and taint", state: mainConv, command: everything, mode: proto.AssistantWriteConfirm, policy: docPolicy,
			decision: "deny", reason: docSteer},
		{name: "main/write boundary before taint, unmarked", state: mainConv, command: pivotCommand, mode: proto.AssistantWriteConfirm,
			answers: map[string]proto.Resolution{"taint": yes, "write": yes}, want: "write pivot taint", decision: "allow"},
		{name: "main/write card refused ends it", state: mainConv, command: pivotCommand, mode: proto.AssistantWriteConfirm, marked: true,
			answers: map[string]proto.Resolution{"write": no}, want: "write", decision: "deny", reason: boundary},
		{name: "main/write approved, taint refused", state: mainConv, command: pivotCommand, mode: proto.AssistantWriteConfirm, marked: true,
			answers: map[string]proto.Resolution{"taint": no, "write": yes}, want: "write pivot taint", decision: "deny", reason: "the owner said no"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startTaintNode(t, "", map[string]json.RawMessage{bashGateSID: gateSeed(!tc.clean, tc.state)}, func(h *taintNodeHarness) {
				h.boundaryMode, h.lark = tc.mode, tc.policy
				h.answer = func(_ context.Context, ix proto.Interaction) (any, error) {
					res, ok := tc.answers[cardKind(ix)]
					if !ok {
						t.Errorf("unexpected %s card: %s", cardKind(ix), ix.Summary)
					}
					return res, nil
				}
			})
			permMode := tc.permMode
			if permMode == "" {
				permMode = proto.ModeBypass
			}
			reply := openGateCall(t, gateRequest(bashGateSID, "Bash", permMode, map[string]any{"command": tc.command}, tc.marked)).wait(t)
			steps := strings.Join(h.stepsNow(t), " ")
			if got := reply.printed(); reply.decision() != tc.decision || !strings.Contains(got.Reason, tc.reason) || steps != tc.want {
				t.Errorf("checks %q, decision %q (%s); want %q, %q (%s)", steps, reply.decision(), got.Reason, tc.want, tc.decision, tc.reason)
			}
			if tc.decision == "" && string(reply.Output) != "null" {
				t.Errorf("a call left to the terminal printed %s", reply.Output)
			}
		})
	}
}

// Every way a wait for the owner can end, for each card a Bash call may wait on: what the hook answers is part of the
// rule, and it differs by card. A file write is here because it shares the write boundary with Bash.
func TestHookBashCardOutcomes(t *testing.T) {
	t.Setenv(execpolicy.EnvTaintExecPolicyMode, string(proto.TaintExecPolicyEnforce))
	assistant, mainConv := map[string]any{"runtime_assistant": true}, map[string]any{"runtime_assistant": true, "is_main": true}
	calls := []struct {
		name    string
		state   map[string]any
		tainted bool
		tool    string // "" is Bash
		command string
		marked  bool
		first   string // the cardKind approved at once; the call then waits on its other card
		cut     string // the decision when the hub went away
		failed  string // the decision when the ask failed in any other way
	}{
		{name: "taint", tainted: true, command: pivotCommand, cut: "retry"},
		{name: "write boundary", command: pivotCommand, marked: true, cut: "retry", failed: "deny"},
		{name: "write boundary after taint", tainted: true, command: pivotCommand, marked: true, first: "taint", cut: "retry", failed: "deny"},
		{name: "assistant gate", state: assistant, command: sendCommand, cut: "retry"},
		{name: "assistant taint", state: assistant, tainted: true, command: pivotCommand, cut: "retry"},
		{name: "main write boundary", state: mainConv, command: pivotCommand, cut: "retry"},
		{name: "main taint after write boundary", state: mainConv, tainted: true, command: pivotCommand, first: "write", cut: "retry"},
		{name: "file write", tool: "Edit", marked: true, cut: "deny", failed: "deny"},
	}
	sid := func(i int) string { return bashGateSID[:len(bashGateSID)-1] + string(rune('0'+i)) }
	seeds := map[string]json.RawMessage{}
	for i, c := range calls {
		seeds[sid(i)] = gateSeed(c.tainted, c.state)
	}
	cut, failed := func(i int) string { return calls[i].cut }, func(i int) string { return calls[i].failed }
	denied := func(int) string { return "deny" }
	answers := func(res any, err error) func() (any, error) { return func() (any, error) { return res, err } }

	for _, tc := range []struct {
		name      string
		answer    func() (any, error)                                // nil: the owner does not answer
		end       func(*taintNodeHarness, []*gateCall, func() error) // ends the waits, once every card is up; the last argument ends the agent
		timeout   time.Duration                                      // 0 leaves the hook's own
		want      func(int) string
		withdrawn bool // the hub is told to take the cards down
		resumes   bool
		bashOnly  bool
	}{
		{name: "hub connection lost", end: func(h *taintNodeHarness, _ []*gateCall, _ func() error) { h.hangUp() }, want: cut, resumes: true},
		{name: "hub restarting", answer: answers(nil, &rpc.Error{Code: "hub_stopping", Message: "stopping"}), want: cut},
		{name: "invalid answer", answer: answers(proto.Resolution{Cancel: true}, nil), want: failed},
		{name: "refused", answer: answers(proto.Resolution{Allow: new(false)}, nil), want: denied},
		{name: "dismissed", answer: answers(proto.Resolution{Dismiss: true}, nil), want: denied},
		{name: "put off", answer: answers(proto.Resolution{Dismiss: true, Pending: true}, nil), want: denied},
		{name: "refused by the hub", answer: answers(nil, errors.New("no such card")), want: denied, withdrawn: true},
		{name: "hook cancelled", want: denied, withdrawn: true, end: func(_ *taintNodeHarness, calls []*gateCall, _ func() error) {
			for _, c := range calls {
				_ = c.conn.CloseWrite() // the node sees the hook gone and can still answer it
			}
		}},
		// Only a Bash hook watches its agent (hooks.AsksPhone): a file write's waits on.
		{name: "agent gone", bashOnly: true, want: denied, withdrawn: true, end: func(_ *taintNodeHarness, _ []*gateCall, kill func() error) { _ = kill() }},
		{name: "timed out", want: denied, withdrawn: true, timeout: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := calls
			if tc.bashOnly {
				calls = calls[:len(calls)-1]
			}
			if tc.timeout > 0 {
				old := nodeclient.HookTimeout
				nodeclient.HookTimeout = tc.timeout
				t.Cleanup(func() { nodeclient.HookTimeout = old })
			}
			agent := exec.Command("sleep", "60")
			if err := agent.Start(); err != nil {
				t.Fatal(err)
			}
			kill := func() error { _ = agent.Process.Kill(); return agent.Wait() }
			t.Cleanup(func() { _ = kill() })

			reqs := make([]nodeclient.Request, len(calls))
			for i, c := range calls {
				tool, input := "Bash", map[string]any{"command": c.command}
				if c.tool != "" {
					tool, input = c.tool, map[string]any{"file_path": "/etc/hosts", "old_string": "a", "new_string": "b"}
				}
				reqs[i] = gateRequest(sid(i), tool, proto.ModeBypass, input, c.marked)
				reqs[i].AgentPID = agent.Process.Pid
			}
			// run sends every call to a new node and gives its answers and, by session, the card each waited on.
			run := func(home string, answer func() (any, error), end func(*taintNodeHarness, []*gateCall, func() error)) (string, []gateReply, map[string]proto.Interaction) {
				waits := make(chan proto.Interaction, len(calls))
				h := startTaintNode(t, home, maps.Clone(seeds), func(h *taintNodeHarness) {
					h.boundaryMode, h.lark = proto.AssistantWriteConfirm, gatePolicy
					h.answer = func(ctx context.Context, ix proto.Interaction) (any, error) {
						i := int(ix.SessionID[len(ix.SessionID)-1] - '0')
						if cardKind(ix) == calls[i].first {
							return proto.Resolution{Allow: new(true)}, nil
						}
						waits <- ix
						if answer != nil {
							return answer()
						}
						<-ctx.Done()
						return nil, ctx.Err()
					}
				})
				open := make([]*gateCall, len(reqs))
				for i, req := range reqs {
					open[i] = openGateCall(t, req)
				}
				cards := map[string]proto.Interaction{}
				if tc.timeout == 0 { // a wait cut short by its deadline may never reach the hub
					for range open {
						select {
						case ix := <-waits:
							cards[ix.SessionID] = ix
						case <-time.After(20 * time.Second):
							t.Fatalf("only %d of %d calls wait on a card", len(cards), len(open))
						}
					}
				}
				if end != nil {
					end(h, open, kill)
				}
				replies := make([]gateReply, len(open))
				for i, c := range open {
					replies[i] = c.wait(t)
				}
				if tc.withdrawn {
					for range open {
						select {
						case id := <-h.cancels:
							if !slices.ContainsFunc(slices.Collect(maps.Values(cards)), func(ix proto.Interaction) bool { return ix.ID == id }) && tc.timeout == 0 {
								t.Errorf("the hub was told to take down %s, which no call waits on", id)
							}
						case <-time.After(20 * time.Second):
							t.Fatal("a card stays up that nobody waits on")
						}
					}
				}
				h.stop()
				if len(h.cancels) != 0 {
					t.Errorf("%d more cards withdrawn", len(h.cancels))
				}
				return h.home, replies, cards
			}
			home, replies, cards := run("", tc.answer, tc.end)
			for i, c := range calls {
				if got := replies[i].decision(); got != tc.want(i) {
					t.Errorf("%s: %q (%s), want %q", c.name, got, replies[i].Output, tc.want(i))
				}
				if detachable := cards[sid(i)].Detachable; tc.timeout == 0 && c.first == "" && c.name != "main write boundary" && detachable != (c.state != nil) {
					t.Errorf("%s: card detachable=%v; only an assistant's may be put off", c.name, detachable)
				}
			}
			if gate := replies[3].printed().Reason; tc.name == "put off" && !strings.Contains(gate, approval.WaitingText) {
				t.Errorf("the assistant is not told its card still waits: %q", gate)
			}
			if !tc.resumes {
				return
			}
			// The hook asks the next node again: it must raise the same cards, so the owner's answer finds them.
			for i := range reqs {
				reqs[i].Resume = true
			}
			_, replies, again := run(home, answers(proto.Resolution{Allow: new(true)}, nil), nil)
			for i, c := range calls {
				first, second := cards[sid(i)], again[sid(i)]
				if replies[i].decision() != "allow" || first.ID != second.ID || !first.CreatedAt.Equal(second.CreatedAt) {
					t.Errorf("%s: %q on card %s, first asked as %s", c.name, replies[i].decision(), second.ID, first.ID)
				}
			}
		})
	}
}

// The owner may change an assistant's message before approving it: the hook then hands back the rewritten command and
// nothing of the original, with the call's other inputs as they were.
func TestHookBashEditedApproval(t *testing.T) {
	const edited = "edited $HOME 'text'"
	for _, tc := range []struct {
		name     string
		answer   proto.Resolution
		decision string
		rewrites bool
	}{
		{"edited", proto.Resolution{Allow: new(true), EditedText: edited}, "allow", true},
		{"unchanged", proto.Resolution{Allow: new(true), EditedText: "original"}, "allow", false},
		{"edited but refused", proto.Resolution{Allow: new(false), EditedText: edited}, "deny", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startTaintNode(t, "", map[string]json.RawMessage{bashGateSID: gateSeed(false, map[string]any{"runtime_assistant": true})}, func(h *taintNodeHarness) {
				h.lark = proxiedGatePolicy
				h.answer = func(context.Context, proto.Interaction) (any, error) { return tc.answer, nil }
			})
			got := openGateCall(t, gateRequest(bashGateSID, "Bash", proto.ModeDefault, map[string]any{"command": sendCommand, "description": "send it"}, false)).wait(t).printed()
			if h.stepsNow(t); len(h.interactions) != 1 || h.interactions[0].EditableText != "original" {
				t.Fatalf("cards %+v, want one with the message to edit", h.interactions)
			}
			command, _ := got.UpdatedInput["command"].(string)
			if got.Decision != tc.decision || (got.UpdatedInput != nil) != tc.rewrites {
				t.Fatalf("decision %+v, want %s, rewritten: %v", got, tc.decision, tc.rewrites)
			}
			if tc.rewrites && (!strings.Contains(command, "/conversations/F1/messages") || !strings.Contains(command, "edited $HOME") ||
				strings.Contains(command, `"original"`) || got.UpdatedInput["description"] != "send it" || len(got.UpdatedInput) != 2) {
				t.Errorf("rewritten input %v", got.UpdatedInput)
			}
		})
	}
}
