package transcript

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func codexTestSaid(id, client, text string) string {
	b, _ := json.Marshal(map[string]any{"type": "UserMessage", "id": id, "client_id": client, "content": []map[string]string{{"type": "text", "text": text}}})
	return codexTestItem(string(b))
}

func codexTestReply(id, text string) string {
	return codexTestItem(`{"type":"AgentMessage","id":"` + id + `","phase":"final_answer","content":[{"type":"text","text":"` + text + `"}]}`)
}

// Why an action was refused is a notice to whoever reads the conversation: not the owner's words, not the input of a turn, also
// when nobody wrote that turn's (a goal's). The same words with somebody else's id are theirs.
func TestCodexRefusalIsANotice(t *testing.T) {
	refusal, persona := prompts.RenderRefusedByPersona("This Agent may only read."), prompts.RefusalID+"t1:c1"
	older := prompts.RenderRefused(i18n.T(i18n.En, "node-dispatch-readonly.deny_protected_path", i18n.Args{"subject": "~/.ssh/config"}))
	got, meta := codexParseAll(t, []string{
		codexTestSession,
		codexTestEvent(`{"type":"task_started","turn_id":"t1","turn_attribution":{"turn_trigger":"goal"}}`),
		codexTestItem(codexCommandItem(t, "c1", "declined", "", 1, 1)),
		codexTestSaid("r1", persona, refusal),
		codexTestSaid("r2", "", older), // a version without the id
		codexTestSaid("u1", "app-1", "Go on without it."),
		codexTestSaid("u2", "app-2", refusal), // the owner sends the line back
		codexTestSaid("u4", "app-3", older),
		codexTestSaid("u5", "", older+"\nWhat does this mean?"),
		codexTestEvent(`{"type":"task_complete","turn_id":"t1","duration_ms":2500}`),
		codexTestEvent(`{"type":"task_started","turn_id":"t2"}`),
		codexTestSaid("u3", "", older), // it opens a turn: nobody was refused anything in it
		codexTestSaid("r3", persona, refusal),
		codexTestEvent(`{"type":"task_complete","turn_id":"t2","duration_ms":500}`),
	})
	notices, users := "", ""
	for _, it := range got {
		switch {
		case IsRefusedNotice(it):
			notices += it.ID + " "
			if it.Queued || it.Injected != nil || it.Wake {
				t.Errorf("a notice of another kind: %+v", it)
			}
		case it.Role == "user" && it.Kind == proto.KindText:
			users += it.ID + " "
		case it.TurnDuration != nil && it.TurnDuration.TurnID == "t1" && it.TurnDuration.UserItemID != "u1#0":
			t.Errorf("the goal's turn belongs to %q", it.TurnDuration.UserItemID)
		}
	}
	if notices != "r1#0 r2#0 r3#0 " || users != "u1#0 u2#0 u4#0 u5#0 u3#0 " {
		t.Fatalf("notices %q, the owner's %q", notices, users)
	}
	if meta.FirstUser != "Go on without it." {
		t.Fatalf("the conversation is about %q", meta.FirstUser)
	}
}

// After a restart, a turn that was refused something and then answered is over: nothing sends it on once more.
func TestAssessTurnResumePassesARefusal(t *testing.T) {
	got, _ := codexParseAll(t, []string{
		codexTestSession,
		codexTestEvent(`{"type":"task_started","turn_id":"t1"}`),
		codexTestSaid("u1", "", "Look at the notes."),
		codexTestItem(codexCommandItem(t, "c1", "declined", "", 1, 1)),
		codexTestSaid("r1", prompts.RefusalID+"t1:c1", prompts.RenderRefusedByPersona("Read only.")),
		codexTestReply("a1", "Only read them."),
	})
	for i := range got {
		if got[i].ID == "u1#0" {
			got[i].ClientMsgID = "owner-1" // as the node knows its own sends
		}
	}
	if _, reason := AssessTurnResume(got, false, "owner-1"); reason != TurnResumeAlreadyAnswered {
		t.Fatalf("reason = %q", reason)
	}
}

// The app-server lists the id under another name. A conversation read from there has the same notice.
func TestCodexAppRefusalKeepsItsID(t *testing.T) {
	raw := `{"type":"userMessage","id":"r1","clientId":"` + prompts.RefusalID + `t1:c1","content":[{"type":"text","text":"Read only."}]}`
	item, err := json.Marshal(ProjectCodexAppItem("userMessage", []byte(raw), false))
	if got, _ := codexParseAll(t, []string{codexTestItem(string(item))}); err != nil || len(got) != 1 || !IsRefusedNotice(got[0]) {
		t.Fatalf("read as %+v", got)
	}
}

// A shared conversation does not show it as the owner's message, and a loop of refused calls is still a loop.
func TestCodexRefusalIsNoMessageElsewhere(t *testing.T) {
	line := codexTestSaid("r1", prompts.RefusalID+"t1:c1", prompts.RenderRefusedByPersona("Read only."))
	lines := []string{
		codexTestSession,
		codexTestEvent(`{"type":"task_started","turn_id":"t1"}`),
		codexTestSaid("u1", "app-1", "Look at the notes."),
		line,
		codexTestReply("a1", "Only read them."),
		codexTestEvent(`{"type":"task_complete","turn_id":"t1","duration_ms":500}`),
	}
	shared, err := projectCodexShare(t.Context(), []byte(strings.Join(lines, "\n")+"\n"), "source", "one", nil)
	if err != nil || len(shared.Messages) != 2 || shared.OmissionCounts["card_or_approval"] != 1 {
		t.Fatalf("shared as %+v, %v", shared, err)
	}
	var d LoopDetector
	for i := range 4 {
		loopMessage(&d, i, "Read", map[string]any{"path": "one"}, "refused", time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC))
	}
	if d.Line([]byte(line)); d.Candidate() == nil {
		t.Fatal("Persona's line ended the loop")
	}
	if d.Line([]byte(codexTestSaid("u2", "app-2", "Stop."))); d.Candidate() != nil {
		t.Fatal("the owner's message did not end it")
	}
}
