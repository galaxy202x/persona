package transcripttail

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/transcript"
)

// chat writes a transcript a line a second: Claude Code's as Orca runs it, or a Codex rollout.
type chat struct {
	b     strings.Builder
	codex bool
	n     int
}

func second(n int) time.Time {
	return time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Second)
}

func (c *chat) line(m map[string]any) int {
	c.n++
	m["timestamp"] = second(c.n).Format(time.RFC3339)
	if !c.codex {
		m["entrypoint"] = "orca"
	}
	b, _ := json.Marshal(m)
	c.b.Write(append(b, '\n'))
	return c.n
}

func (c *chat) event(payload map[string]any) int {
	return c.line(map[string]any{"type": "event_msg", "payload": payload})
}

func blocks(kind, text string) []map[string]any {
	return []map[string]any{{"type": kind, "text": text}}
}

func (c *chat) ask(text string) {
	if c.codex {
		c.event(map[string]any{"type": "task_started", "turn_id": fmt.Sprint(c.n)})
		c.event(map[string]any{"type": "item_completed", "item": map[string]any{"type": "UserMessage", "id": fmt.Sprint(c.n), "content": blocks("text", text)}})
		return
	}
	c.line(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": blocks("text", text)}})
}

func (c *chat) say(text string) int {
	if c.codex {
		return c.event(map[string]any{"type": "item_completed", "item": map[string]any{"type": "AgentMessage", "id": fmt.Sprint(c.n), "content": blocks("text", text)}})
	}
	return c.line(map[string]any{"type": "assistant", "message": map[string]any{"id": fmt.Sprint(c.n), "role": "assistant", "content": blocks("text", text)}})
}

func (c *chat) tool(bytes int) {
	out := strings.Repeat("x", bytes)
	if c.codex {
		c.event(map[string]any{"type": "item_completed", "item": map[string]any{"type": "CommandExecution", "id": fmt.Sprint(c.n), "command": []string{"ls"}, "status": "completed", "aggregated_output": out}})
		return
	}
	c.line(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": "call", "content": out}}}})
}

type stood struct {
	Text     string
	At       time.Time
	Answered bool
}

func (c *chat) standing() (s stood) {
	s.Text, s.At, s.Answered = StandingWords(strings.NewReader(c.b.String()), int64(c.b.Len()), transcript.Meta{Codex: c.codex, OrcaRollout: c.codex})
	return s
}

// After turns that ended with NO_REPLY the last answer stands, not what those turns said on the way, however much their
// tools gave back since: blocks and lines longer than a block are read across.
func TestStandingWords(t *testing.T) {
	for _, codex := range []bool{false, true} {
		c := &chat{codex: codex}
		c.ask("Sort the notes.")
		c.say("On it.")
		c.say("Sorted: three are left.")
		c.say("NO_REPLY\n") // the same turn went quiet after its answer: Orca hides the whole turn
		quiet := func(rounds, out int) {
			for range rounds {
				c.ask("[Orca sent this automation run. No person sent a new message.]\n\nLook at the queue.")
				c.say("Let me look at the queue first.")
				c.tool(out)
				c.say("NO_REPLY")
			}
		}
		if s := c.standing(); s.Text != "" {
			t.Fatalf("codex %v: words of a quiet turn stand: %q", codex, s.Text)
		}
		c.ask("Are they sorted?")
		said := c.say("Yes, three are left.\n\nNO_REPLY")
		quiet(3, 100)
		quiet(2, standingBlock+17)
		quiet(1, standingLineMost+17)
		if s := c.standing(); s.Text != "Yes, three are left." || !s.At.Equal(second(said)) || s.Answered {
			t.Fatalf("codex %v: %+v, want the answer of %v, not answered by a run", codex, s, second(said))
		}
		// A line still being written, and one that is no turn's.
		c.b.WriteString(`{"type":"assistant","message":{"content":[{"type":"text","text":"Half a l`)
		if s := c.standing(); s.Text != "Yes, three are left." {
			t.Fatalf("codex %v: with a line half written: %+v", codex, s)
		}
	}
	first := &chat{}
	first.say("Hello.") // the file's first line, with no line break before it
	if s := first.standing(); s.Text != "Hello." || !s.At.Equal(second(1)) {
		t.Fatalf("a file of one line: %+v", s)
	}
	if s := (&chat{}).standing(); s != (stood{}) {
		t.Fatalf("an empty file: %+v", s)
	}
}

// A question stays open through a bot's own runs and other agents' mail, and is answered by what a person wrote after
// it, also in the middle of a turn.
func TestStandingWordsAnswered(t *testing.T) {
	const run = "[Orca sent this automation run. No person sent a new message.]\n\nLook at the queue."
	for _, codex := range []bool{false, true} {
		c := &chat{codex: codex}
		c.ask("Sort the notes.")
		c.say("Which one first?")
		c.ask(run)
		c.say("NO_REPLY")
		if s := c.standing(); s.Text != "Which one first?" || s.Answered {
			t.Fatalf("codex %v: after a run: %+v", codex, s)
		}
		if codex { // nor by why an action was refused
			c.event(map[string]any{"type": "item_completed", "item": map[string]any{"type": "UserMessage", "id": fmt.Sprint(c.n),
				"client_id": prompts.RefusalID + "1", "content": blocks("text", prompts.RenderRefusedByPersona("Read only."))}})
			c.say("NO_REPLY")
			if s := c.standing(); s.Text != "Which one first?" || s.Answered {
				t.Fatalf("after a refusal: %+v", s)
			}
		}
		c.ask("The first one.")
		c.say("NO_REPLY")
		c.ask(run)
		c.say("NO_REPLY")
		if s := c.standing(); s.Text != "Which one first?" || !s.Answered {
			t.Fatalf("codex %v: after the owner's answer: %+v", codex, s)
		}
	}
	c := &chat{}
	c.ask("Sort the notes.")
	c.say("Which one first?")
	c.ask(run)
	c.line(map[string]any{"type": "attachment", "attachment": map[string]any{"type": "queued_command", "commandMode": "prompt", "prompt": "The first one."}})
	c.say("NO_REPLY")
	if s := c.standing(); !s.Answered {
		t.Fatalf("answered in the middle of a run: %+v", s)
	}
}

// A chat with nothing but quiet turns has nothing standing, and the look back ends at its reach.
func TestStandingWordsNone(t *testing.T) {
	c := &chat{}
	for range 5 {
		c.ask("Look at the queue.")
		c.say("NO_REPLY")
	}
	if s := c.standing(); s.Text != "" || !s.At.IsZero() {
		t.Fatalf("%+v", s)
	}
	read := 0
	linesBack(strings.NewReader(strings.Repeat("line\n", 1000)), 5000, 2500, standingBlock, func([]byte) bool { read++; return true })
	if read != 499 { // the line at the floor may start before it
		t.Fatalf("%d lines read back to the floor", read)
	}
}
