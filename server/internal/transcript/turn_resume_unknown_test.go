package transcript

import (
	"crypto/sha256"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The words each runtime leaves for a call that a shutdown or an abort cut off.
func TestAssessTurnResumeKeepsKilledCallsUnresolved(t *testing.T) {
	code := func(n int) *proto.ToolOutcome {
		return &proto.ToolOutcome{Status: proto.OutcomeFailed, ExitCode: &n}
	}
	const cutOff = "This command was cut off: it was killed while Claude Code was shutting down, so any exit code comes from the kill, not from the command. It will not be rerun automatically and may be half done."
	for _, tc := range []struct {
		name    string
		result  proto.Item
		unknown bool
	}{
		{"claude shutdown", proto.Item{Text: "Exit code 137\n\n\n" + cutOff, IsError: true, Outcome: code(137)}, true},
		{"claude shutdown after clipped output", proto.Item{Text: "Exit code 1\n\nlong output", FullSize: 9000, IsError: true,
			Outcome: &proto.ToolOutcome{Status: proto.OutcomeFailed, Tail: "last line\n\n" + cutOff}}, true},
		{"claude session ended", proto.Item{Text: "[Tool call interrupted: the session ended before this call's result was recorded, so its outcome is unknown.", IsError: true}, true},
		{"claude user interrupt", proto.Item{Text: "[Request interrupted by user for tool use]", IsError: true}, true},
		{"codex abort", proto.Item{Text: "aborted by user after 3.6s"}, true},
		{"terminated command", proto.Item{Text: "output", IsError: true, Outcome: code(143)}, true},
		{"recorded interruption", proto.Item{Outcome: &proto.ToolOutcome{Status: proto.OutcomeInterrupted}}, true},
		{"ordinary failure", proto.Item{Text: "Exit code 2\nno such file", IsError: true, Outcome: code(2)}, false},
		{"output quoting the words", proto.Item{Text: "grep: " + cutOff, Outcome: &proto.ToolOutcome{Status: proto.OutcomeOK}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := tc.result
			result.ID, result.Seq, result.Role, result.Kind, result.ToolUseID = "r9#0", 13, "user", proto.KindToolResult, "t9"
			items := append(resumeOwnerItems(),
				proto.Item{ID: "a9#0", Seq: 12, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t9", ToolName: "Bash"}, result)
			b, reason := AssessTurnResume(items, false, "owner-1")
			want := 0
			if tc.unknown {
				want = 1
			}
			if reason != TurnResumeEligible || len(b.DanglingCalls()) != want {
				t.Fatalf("reason=%q unresolved=%d, want %d", reason, len(b.DanglingCalls()), want)
			}
		})
	}
}

// The first message after an engine switch reaches the runtime behind the handoff, which
// the manager's hash of the message does not cover.
func TestAssessTurnResumeFindsInputBehindSegmentHandoff(t *testing.T) {
	const text = "<persona-context>\nsnapshot\n</persona-context>\n\ncontinue this"
	hash := sha256.Sum256([]byte(text))
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		handoff := prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Language: language, Summary: "background"})
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: handoff + "\n" + text},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "done"},
		}
		if _, reason := AssessTurnResume(items, false, "owner-1", hash[:]); reason != TurnResumeAlreadyAnswered {
			t.Errorf("%s: reason = %q", language, reason)
		}
	}
}

func TestAssessTurnResumeIgnoresManagerDeliveryIDs(t *testing.T) {
	items := append(resumeOwnerItems(), proto.Item{ID: "u8#0", Seq: 20, Role: "user", Kind: proto.KindText,
		ClientMsgID: proto.SegmentOnceIDPrefix + "relay-1", Text: "supervisor report"})
	if _, reason := AssessTurnResume(items, false, "owner-1"); reason != TurnResumeEligible {
		t.Fatalf("a manager delivery superseded the owner's turn: %q", reason)
	}
	system := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: proto.SegmentOnceIDPrefix + "relay-1", Text: "clipped"},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "handled"},
	}
	if _, reason := AssessTurnResume(system, false, SystemTurnClientIDPrefix+"relay-1"); reason != TurnResumeAlreadyAnswered {
		t.Fatalf("system turn delivered through the switch queue: %q", reason)
	}
}

func TestAnsweredSince(t *testing.T) {
	at := time.Now()
	owner := proto.Item{ID: "u#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question", TS: at}
	answer := proto.Item{ID: "a#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "answer", TS: at.Add(time.Second)}
	relay := proto.Item{ID: "s#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "report", TS: at, Source: &proto.MessageSource{Kind: proto.SourceSupervision}}
	refused := proto.Item{ID: "r#0", Role: "system", Kind: proto.KindNotice, Text: RefusedNotice, Seq: 2, TS: at}
	tool := proto.Item{ID: "t#0", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t", TS: at.Add(2 * time.Second)}
	placeholder := proto.Item{ID: "p#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "No response requested.", TS: at.Add(time.Second)}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		since time.Time
		want  bool
	}{
		{"answered", []proto.Item{owner, answer}, at.Add(-time.Second), true},
		{"answered before the input", []proto.Item{owner, answer}, at.Add(time.Minute), false},
		{"answer to a supervisor", []proto.Item{relay, answer}, at.Add(-time.Second), false},
		{"refused something on the way", []proto.Item{owner, refused, answer}, at.Add(-time.Second), true},
		{"refused something for a supervisor", []proto.Item{relay, refused, answer}, at.Add(-time.Second), false},
		{"still at work", []proto.Item{owner, answer, tool}, at.Add(-time.Second), false},
		{"placeholder", []proto.Item{owner, placeholder}, at.Add(-time.Second), false},
	} {
		if got := AnsweredSince(tc.items, tc.since); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The continuation sent after a restart carries a delivery id like an app's message, but it
// is still Persona's own prompt.
func TestInjectedInputKnowsRestartContinuation(t *testing.T) {
	prompt := prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: "en", Interrupted: true})
	item := func(id, text string) proto.Item {
		return proto.Item{Role: "user", Kind: proto.KindText, Text: text, ClientMsgID: id}
	}
	if in := InjectedInput(item(AutoResumeClientIDPrefix+"token", prompt)); in == nil || in.State != "restart_continued" || in.Line == "" {
		t.Fatalf("restart continuation = %+v", in)
	}
	if in := InjectedInput(item(AutoResumeClientIDPrefix+"token", "my own words")); in != nil {
		t.Fatalf("other words under the id = %+v", in)
	}
	if in := InjectedInput(item("", prompt)); in == nil || in.State != "answer_again" {
		t.Fatalf("ordinary follow-up = %+v", in)
	}
}
