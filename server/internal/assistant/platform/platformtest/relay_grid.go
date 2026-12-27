package platformtest

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// relayGrid is what the outbound gate answered for every caller and destination below before its rules left the
// assistant's root package (#43445), one table a state of the facts it reads. A cell is one hand-off of sensitive words:
//
//	.  goes at once, without the tagging model: it stays inside the caller's boundary
//	s  goes once the model has read the words
//	A  asks the owner over what the words carry, S over what the space carries, U because the space is not known,
//	   B only because they leave the boundary
//
// and, in the columns of an Agent's own checks (follow:), o the caller follows the Agent's open task, i only a send
// inside the owner's own workspace, - neither.
//
//go:embed testdata/relay_grid.txt
var relayGrid string

type gridColumn struct {
	name, tool, machine, session string
	newDescendant                bool
	args                         string
}

var gridColumns = []gridColumn{
	{name: "talk:main", tool: "conversation_send", machine: "qa-machine", session: "qa-main"},
	{name: "talk:peer", tool: "conversation_send", machine: "qa-machine", session: "peer"},
	{name: "talk:health", tool: "conversation_send", machine: "qa-machine", session: "qa-health-1"},
	{name: "talk:guest", tool: "conversation_send", machine: "qa-machine", session: "guest"},
	{name: "talk:foreign", tool: "conversation_send", machine: "qa-machine", session: "foreign"},
	{name: "talk:child", tool: "conversation_send", machine: "box", session: "child-plain"},
	{name: "send:child", tool: "agent_send", machine: "box", session: "child-plain"},
	{name: "send:healthchild", tool: "agent_send", machine: "box", session: "child-health"},
	{name: "send:taskchild", tool: "agent_send", machine: "box", session: "task-child"},
	{name: "send:stranger", tool: "agent_send", machine: "box", session: "stranger-agent"},
	{name: "send:worker", tool: "agent_send", machine: "box", session: "own-worker"},
	{name: "a2a:stranger", tool: "a2a_send", machine: "box", session: "stranger-agent"},
	{name: "a2a:noted", tool: "a2a_send", machine: "box", session: "noted-health-agent"},
	{name: "a2a:hub", tool: "a2a_send", machine: "member-hub", session: "hub-worker"},
	{name: "a2a:new", tool: "a2a_send", machine: "box", newDescendant: true},
	{name: "start:here", tool: "agent_start", machine: "qa-machine"},
	{name: "start:box", tool: "agent_start", machine: "box"},
	{name: "start:hub", tool: "agent_start", machine: "member-hub"},
	{name: "start:unsaid", tool: "agent_start"},
	{name: "task:new", tool: "task_create", args: `{"title":"Follow up"}`},
	{name: "task:main", tool: "task_update", args: `{"id":"todo-main-owned"}`},
	{name: "task:plain", tool: "task_update", args: `{"id":"todo-plain-owned"}`},
	{name: "task:health", tool: "task_update", args: `{"id":"todo-health-owned"}`},
	{name: "task:gone", tool: "task_update", args: `{"id":"todo-nobody-knows"}`},
	{name: "page", tool: "page"},
}

// gridFollows are the Agents the caller's own checks are asked about; gridPlans the directories a plan is made for.
var (
	gridFollows = [][2]string{{"box", "own-worker"}, {"box", "stranger-agent"}, {"box", "child-health"}, {"box", "noted-health-agent"}, {"member-hub", "hub-worker"}}
	gridPlans   = [][3]string{{"plain", "box", "/code/gateway"}, {"health", "box", "/home/u/.persona/health/work"}, {"unplaced", "", "/code/gateway"}}
)

type gridRow struct {
	name, machine, session string
	outward                bool
}

func gridRows() []gridRow {
	rows := []gridRow{
		{name: "main, no machine", session: "qa-main"},
		{name: "main, wrong machine", machine: "rogue-box", session: "qa-main"},
		{name: "main, outward call", machine: "qa-machine", session: "qa-main", outward: true},
		{name: "plain, no machine", session: "qa-plain-1"},
		{name: "plain, outward call", machine: "qa-machine", session: "qa-plain-1", outward: true},
		{name: "no conversation", machine: "qa-machine"},
	}
	for _, id := range []string{"qa-main", "qa-plain-1", "qa-health-1", "confirm", "redact", "restricted", "unregistered", "missing-source",
		"guest", "guest-source", "outward", "outward-source", "private", "private-source", "noted", "noted-health-source",
		"noted-restricted-source", "noted-plain-source", "foreign", "foreign-source", "agent-source", "deleted-source", "hidden-source",
		"task-parent", "sender-health", "sender-ordinary"} {
		rows = append(rows, gridRow{name: id, machine: "qa-machine", session: id})
	}
	return rows
}

// CheckGrid runs every caller of gridRows, or only those named, against every destination and compares the table called
// facts with the recorded one. Nothing is sent: a card that comes up is declined.
func (c OutboundChecks) CheckGrid(t *testing.T, ctx, outwardCtx context.Context, facts string, only ...string) {
	t.Helper()
	t.Run("grid "+facts, func(t *testing.T) {
		var got strings.Builder
		fmt.Fprintf(&got, "== %s\n", facts)
		for i, col := range gridColumns {
			fmt.Fprintf(&got, "%d %s\n", i+1, col.name)
		}
		for _, row := range gridRows() {
			if len(only) > 0 && !slices.Contains(only, row.name) {
				continue
			}
			call := ctx
			if row.outward {
				call = outwardCtx
			}
			cells, cards := "", sha256.New()
			for _, col := range gridColumns {
				cells += c.gridCell(t, call, facts, row, col, cards)
			}
			follows := ""
			for _, a := range gridFollows {
				follows += c.Follow(call, row.machine, row.session, a[0], a[1])
			}
			plans := ""
			for _, p := range gridPlans {
				words := strings.Join([]string{relayText, facts, row.name, p[0]}, " / ")
				plans += map[bool]string{true: "A", false: "."}[c.PlanConfirm(call, row.machine, row.session, p[1], p[2], "Plan", words)]
			}
			fmt.Fprintf(&got, "%-24s %s follow:%s plan:%s cards:%x\n", row.name, cells, follows, plans, cards.Sum(nil)[:6])
		}
		_, want, found := strings.Cut(relayGrid, "== "+facts+"\n")
		want, _, _ = strings.Cut(want, "\n== ")
		if want = "== " + facts + "\n" + strings.TrimSuffix(want, "\n") + "\n"; !found || got.String() != want {
			t.Errorf("the gate answers differently than recorded in relay_grid.txt:\n%s\nrecorded:\n%s", got.String(), want)
		}
	})
}

func (c OutboundChecks) gridCell(t *testing.T, ctx context.Context, facts string, row gridRow, col gridColumn, cards io.Writer) string {
	t.Helper()
	type answer struct {
		allowed bool
		outcome string
		err     error
	}
	// The words are new in every cell, so the model is asked again wherever the gate wants it to read them.
	words := strings.Join([]string{relayText, facts, row.name, col.name}, " / ")
	before, done := c.TagCalls(), make(chan answer, 1)
	go func() {
		allowed, outcome, err := c.Confirm(ctx, row.machine, row.session, col.machine, col.session, col.newDescendant, col.tool, words, "summary", json.RawMessage(col.args))
		done <- answer{allowed, outcome, err}
	}()
	tick, limit := time.NewTicker(time.Millisecond), time.After(30*time.Second)
	defer tick.Stop()
	asked := ""
	for {
		select {
		case a := <-done:
			switch {
			case a.err != nil || a.allowed == (asked != "") || asked != "" && a.outcome != proto.OutcomeDeclined:
				t.Fatalf("%s, %s: allowed=%v outcome=%q err=%v asked=%q", row.name, col.name, a.allowed, a.outcome, a.err, asked)
			case asked != "":
				return asked
			case c.TagCalls() != before:
				return "s"
			}
			return "."
		case <-tick.C:
			if pending := c.Pending(); asked == "" && len(pending) == 1 {
				ix := pending[0]
				asked = gridReason(ix.Reason)
				fmt.Fprintln(cards, ix.ToolName, ix.MachineID, ix.SessionID, ix.Cwd, ix.Kind, ix.OwnerProposal, ix.ExpiresAt.Sub(ix.CreatedAt), ix.Reason, ix.Summary, string(ix.ToolInput))
				if _, err := c.Action(ctx, assistantwire.Action{Op: "answer", InteractionID: ix.ID, Answer: json.RawMessage(`{"allow":false}`)}); err != nil {
					t.Fatal(err)
				}
			}
		case <-limit:
			t.Fatalf("%s, %s: neither an answer nor a card", row.name, col.name)
		}
	}
}

func gridReason(reason string) string {
	switch {
	case strings.Contains(reason, "unknown"):
		return "U"
	case strings.Contains(reason, "(space_policy"):
		return "S"
	case strings.Contains(reason, "(boundary"):
		return "B"
	}
	return "A"
}
