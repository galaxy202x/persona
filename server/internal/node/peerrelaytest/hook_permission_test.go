//go:build !windows

package peerrelaytest_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func permissionRequest(tool, attempt string, input map[string]any) nodeclient.Request {
	raw, _ := json.Marshal(map[string]any{"session_id": bashGateSID, "cwd": bashGateCwd, "permission_mode": proto.ModeDefault,
		"hook_event_name": "PermissionRequest", "tool_name": tool, "tool_use_id": "toolu_" + attempt, "tool_input": input})
	at := time.Now().UTC()
	return nodeclient.Request{Kind: "hook", Input: raw, Attempt: attempt, CreatedAt: &at}
}

// permissionAnswer is the whole of what a permission hook answers: "retry", "null" when the terminal keeps the call, or
// the decision's JSON.
func permissionAnswer(t *testing.T, r gateReply) string {
	t.Helper()
	switch {
	case r.Retry && r.Output == nil:
		return "retry"
	case string(r.Output) == "null":
		return "null"
	}
	raw, err := json.Marshal(permHookReplyDecision(t, r))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Every way the wait on an ordinary permission card can end. Only a hub that went away makes the hook ask again, on the
// same card; any other wait without an answer leaves the call to the terminal, and is neither an approval nor a refusal.
// An agent that is gone is TestHookCardEndsWithItsClaude's.
func TestPermissionCardOutcomes(t *testing.T) {
	const (
		handedBack = "null"
		allowed    = `{"behavior":"allow"}`
	)
	refused := func(message string) string { return `{"behavior":"deny","message":"` + message + `"}` }
	for _, tc := range []struct {
		name      string
		answer    any
		err       error
		end       func(*taintNodeHarness, *gateCall) // ends the wait nobody answers, once the card is up
		timeout   time.Duration
		want      string
		withdrawn bool
		resumes   bool
	}{
		{name: "hub connection lost", end: func(h *taintNodeHarness, _ *gateCall) { h.hangUp() }, want: "retry", resumes: true},
		{name: "hub restarting", err: &rpc.Error{Code: "hub_stopping", Message: "stopping"}, want: "retry"},
		{name: "hook cancelled", end: func(_ *taintNodeHarness, c *gateCall) { _ = c.conn.CloseWrite() }, want: handedBack, withdrawn: true},
		{name: "timed out", timeout: time.Second, want: handedBack, withdrawn: true},
		{name: "refused by the hub", err: errors.New("no such card"), want: handedBack, withdrawn: true},
		{name: "dismissed", answer: proto.Resolution{Dismiss: true}, want: handedBack},
		{name: "put off", answer: proto.Resolution{Dismiss: true, Pending: true}, want: handedBack},
		{name: "invalid answer", answer: proto.Resolution{Cancel: true}, want: handedBack},
		{name: "answered without a decision", answer: proto.Resolution{Message: "hm"}, want: handedBack},
		{name: "approved", answer: proto.Resolution{Allow: new(true)}, want: allowed},
		{name: "refused with a receipt", answer: proto.Resolution{Allow: new(false), ReceiptMessage: "receipt", Message: "message"}, want: refused("receipt")},
		{name: "refused with a message", answer: proto.Resolution{Allow: new(false), Message: "message"}, want: refused("message")},
		{name: "refused without a word", answer: proto.Resolution{Allow: new(false)}, want: refused("用户在手机上拒绝了这次调用。")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.timeout > 0 {
				old := nodeclient.HookTimeout
				nodeclient.HookTimeout = tc.timeout
				t.Cleanup(func() { nodeclient.HookTimeout = old })
			}
			req := permissionRequest("Bash", "a1", map[string]any{"command": "make deploy"})
			up := make(chan proto.Interaction, 1)
			h := startTaintNode(t, "", nil, func(h *taintNodeHarness) {
				h.answer = func(ctx context.Context, ix proto.Interaction) (any, error) {
					up <- ix
					if tc.end != nil || tc.timeout > 0 {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return tc.answer, tc.err
				}
			})
			call := openGateCall(t, req)
			var card proto.Interaction
			if tc.timeout == 0 { // a wait cut short by its deadline may never reach the hub
				select {
				case card = <-up:
				case <-time.After(20 * time.Second):
					t.Fatal("no card")
				}
			}
			if tc.end != nil {
				tc.end(h, call)
			}
			if got := permissionAnswer(t, call.wait(t)); got != tc.want {
				t.Errorf("answered %s, want %s", got, tc.want)
			}
			if tc.withdrawn {
				select {
				case id := <-h.cancels:
					if tc.timeout == 0 && id != card.ID {
						t.Errorf("withdrew %s, want %s", id, card.ID)
					}
				case <-time.After(20 * time.Second):
					t.Error("a card stays up that nobody waits on")
				}
			}
			h.stop()
			if len(h.cancels) != 0 {
				t.Errorf("%d more cards withdrawn", len(h.cancels))
			}
			if !tc.resumes {
				return
			}
			// The hook asks the next node again, which must raise the same card so that the owner's answer finds it.
			req.Resume = true
			again := startTaintNode(t, h.home, nil, func(h *taintNodeHarness) { h.nextAllow = true })
			if got := permissionAnswer(t, openGateCall(t, req).wait(t)); got != allowed {
				t.Errorf("asked again: %s", got)
			}
			again.mu.Lock()
			defer again.mu.Unlock()
			if cards := again.interactions; len(cards) != 1 || cards[0].ID != card.ID || !cards[0].CreatedAt.Equal(card.CreatedAt) {
				t.Errorf("asked again as %+v, first as %s", cards, card.ID)
			}
		})
	}
}

// "Always" is granted by what the session is when the owner answers, not by what it was when the card went up: one that
// took in outside content in between gets this call approved and nothing kept, whether the node would keep it (a folded
// call) or Claude Code (any other).
func TestPermissionAlwaysAfterTheSessionChanged(t *testing.T) {
	t.Setenv(execpolicy.EnvTaintExecPolicyMode, string(proto.TaintExecPolicyEnforce))
	folded := "mcp__persona__" + compat.FoldCallTool
	for _, tc := range []struct {
		name    string
		tool    string
		tainted bool
		want    string
		granted bool // the node keeps the inner tool's name
	}{
		{"folded", folded, false, `{"behavior":"allow"}`, true},
		{"folded, tainted while the card was up", folded, true, `{"behavior":"allow"}`, false},
		{"ordinary", "mcp__probe__echo", false, `{"behavior":"allow","updatedPermissions":[{"behavior":"allow","destination":"session","rules":[{"toolName":"mcp__probe__echo"}],"type":"addRules"}]}`, false},
		{"ordinary, tainted while the card was up", "mcp__probe__echo", true, `{"behavior":"allow"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h *taintNodeHarness
			h = startTaintNode(t, "", map[string]json.RawMessage{bashGateSID: gateSeed(false, nil)}, func(setup *taintNodeHarness) {
				setup.answer = func(ctx context.Context, _ proto.Interaction) (any, error) {
					if tc.tainted {
						// Refused (no such terminal), but what it carries marks the session first.
						_ = h.manager.Call(ctx, "session.send", map[string]any{"session_id": bashGateSID, "text": "from outside",
							"content_taint": proto.NewContentTaint(proto.TaintSourceInbox, "inbox:item-2", "lin-mid", 2, true, time.Now().UTC())}, nil)
					}
					return proto.Resolution{Allow: new(true), Always: true}, nil
				}
			})
			input := map[string]any{"name": "todo_list", "arguments": map[string]any{}}
			if got := permissionAnswer(t, openGateCall(t, permissionRequest(tc.tool, "a1", input)).wait(t)); got != tc.want {
				t.Errorf("answered %s, want %s", got, tc.want)
			}
			h.stop()
			kept, err := os.ReadFile(filepath.Join(h.personaHome, "fold-grants.json"))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if got := strings.Contains(string(kept), "todo_list"); got != tc.granted {
				t.Errorf("grant kept: %v, want %v (%s)", got, tc.granted, kept)
			}
			if state := string(h.stored[bashGateSID]); strings.Contains(state, "lin-mid") != tc.tainted {
				t.Errorf("tainted: want %v, state %s", tc.tainted, state)
			}
			if len(h.interactions) != 1 {
				t.Errorf("%d cards, want 1", len(h.interactions))
			}
		})
	}
}
