package assistant

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	processes "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"pgregory.net/rapid"
)

// liveProc is one process of the conversation: said is its answer so far, shown whether any of it went out.
type liveProc struct {
	name          string
	said          string
	shown, exited bool
}

// liveConversation is the conversation's tables, the text its clients see, and the processes it ever had, wired the way
// the node wires them: a connection's own table, which a reconnect starts empty, over the process-long one.
type liveConversation struct {
	view *processes.Processes[*liveProc]
	kept *resident.Sessions[*liveProc]
	out  *sessionexec.Output
}

const liveID = "conversation"

func (c *liveConversation) publish(p *liveProc) {
	if !p.exited {
		c.view.Register(liveID, "", p)
		c.kept.Set(liveID, p)
	}
}

// send goes out on the connection whose table view is: the present one's, or one that has ended meanwhile.
func (c *liveConversation) send(view *processes.Processes[*liveProc], p *liveProc, text string) {
	holder := view.Session(liveID)
	if holder == nil {
		holder, _ = c.kept.Get(liveID)
	}
	p.shown = p.shown || text != ""
	if !LiveTextOutdated(holder, p, text, func(p *liveProc) bool { return p.shown }) {
		c.out.RememberDelta(liveID, text)
	}
}

// However starts, starts that end before they are published, words, late sends, turn ends, exits and reconnects of one
// conversation's processes follow each other: an exited process is in no table, only the present process's words appear,
// nothing an earlier one sends changes them once there are any, and a clear with nobody else's words up always clears.
func TestLiveTextFollowsTheConversationsProcess(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		c := &liveConversation{view: &processes.Processes[*liveProc]{}, kept: resident.NewSessions[*liveProc](), out: &sessionexec.Output{}}
		var procs []*liveProc
		var current *liveProc
		ended := &processes.Processes[*liveProc]{} // the table of a connection that handed its conversations over
		steps := []string{"start", "start that exits first", "say", "clear", "say on the old connection", "clear on the old connection", "exit", "reconnect"}
		for i, step := range rapid.SliceOfN(rapid.SampledFrom(steps), 1, 40).Draw(rt, "steps") {
			before := c.out.Delta(liveID)
			if step == "start" || step == "start that exits first" {
				p := &liveProc{name: fmt.Sprintf("p%d:", i), exited: step != "start"}
				procs = append(procs, p)
				c.publish(p)
				if !p.exited {
					current = p
				}
			} else if step == "reconnect" {
				c.view.Drain()
				c.view = &processes.Processes[*liveProc]{}
				if p, ok := c.kept.Get(liveID); ok {
					c.view.Register(liveID, "", p)
				}
			} else if len(procs) > 0 {
				p := rapid.SampledFrom(procs).Draw(rt, "process")
				others := current != nil && current != p // the conversation runs another process
				view := c.view
				switch step {
				case "say on the old connection", "clear on the old connection":
					view = ended
				case "exit":
					p.exited = true
					c.view.ForgetProc(liveID, p)
					c.kept.DeleteIf(liveID, p)
					if current == p {
						current = nil
					}
					others = current != nil
				}
				text := ""
				if step == "say" || step == "say on the old connection" {
					p.said += "."
					text = p.name + p.said
				}
				c.send(view, p, text)
				after := c.out.Delta(liveID)
				switch {
				case others && (current.shown || text != ""):
					if after != before {
						rt.Fatalf("step %d, %s by %s: %q became %q while %s has the conversation", i, step, p.name, before, after, current.name)
					}
				case after != text:
					rt.Fatalf("step %d, %s by %s: shown %q, want %q", i, step, p.name, after, text)
				}
			}
			inView := c.view.Session(liveID)
			if inKept, _ := c.kept.Get(liveID); inView != current || inKept != current {
				rt.Fatalf("step %d, %s: the tables hold %v and %v, want %v", i, step, inView, inKept, current)
			}
		}
	})
}

// Someone stops an answer halfway and sends the next message at once: the stopped process exits only after the next one
// has the conversation. Its clear goes out as long as that one is silent, or the half answer would stand under the new
// message until its first word; from that word on the clear is dropped.
func TestAHalfAnswerIsClearedUntilTheNextProcessSpeaks(t *testing.T) {
	stopped, next := &liveProc{name: "stopped", shown: true}, &liveProc{name: "next"}
	shown := func(p *liveProc) bool { return p.shown }
	if LiveTextOutdated(next, stopped, "", shown) {
		t.Error("the half answer stays under the new message")
	}
	if !LiveTextOutdated(next, stopped, "half", shown) {
		t.Error("the stopped process writes under the new message")
	}
	next.shown = true
	if !LiveTextOutdated(next, stopped, "", shown) {
		t.Error("the stopped process's exit takes the new answer down")
	}
}
