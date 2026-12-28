package channel

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/transcript"
)

const (
	chanNarrationMost          = 120
	chanNarrationWithFinalMost = 240
	chanClosingLineMost        = 48
)

func answerTexts(items []proto.Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Text
	}
	return out
}

func assistantText(text string) proto.Item {
	return proto.Item{Role: "assistant", Kind: proto.KindText, Text: text}
}

func userText(text string) proto.Item {
	return proto.Item{Role: "user", Kind: proto.KindText, Text: text}
}

func toolUse() proto.Item {
	return proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1"}
}

func TestAnswerExtractionRules(t *testing.T) {
	if got := Answer(nil); got != nil {
		t.Errorf("Answer(nil) = %+v, want nil", got)
	}
	cases := []struct {
		name  string
		items []proto.Item
		want  []string
	}{
		{"single", []proto.Item{assistantText("hello")}, []string{"hello"}},
		{"blank", []proto.Item{assistantText("  \n")}, nil},
		{"two texts", []proto.Item{assistantText("one"), assistantText("two")}, []string{"one", "two"}},
		{"short progress dropped", []proto.Item{assistantText("Checking..."), toolUse(), assistantText("Done.")}, []string{"Done."}},
		{"long progress kept", []proto.Item{assistantText(strings.Repeat("x", chanNarrationMost+1)), toolUse(), assistantText("Done.")}, []string{strings.Repeat("x", chanNarrationMost+1), "Done."}},
		{"structured progress kept", []proto.Item{assistantText("# Report"), toolUse(), assistantText("Done.")}, []string{"# Report", "Done."}},
		{"substantive final widens passing limit", []proto.Item{assistantText(strings.Repeat("y", 150)), toolUse(), assistantText(strings.Repeat("z", chanClosingLineMost+2))}, []string{strings.Repeat("z", chanClosingLineMost+2)}},
		{"over widened limit kept", []proto.Item{assistantText(strings.Repeat("y", chanNarrationWithFinalMost+1)), toolUse(), assistantText(strings.Repeat("z", chanClosingLineMost+2))}, []string{strings.Repeat("y", chanNarrationWithFinalMost+1), strings.Repeat("z", chanClosingLineMost+2)}},
		{"structured final widens limit", []proto.Item{assistantText(strings.Repeat("y", 150)), toolUse(), assistantText("## Final")}, []string{"## Final"}},
		{"final before tool keeps 120 limit", []proto.Item{assistantText(strings.Repeat("y", chanNarrationMost+1)), toolUse(), assistantText(strings.Repeat("z", chanClosingLineMost+2)), toolUse()}, []string{strings.Repeat("y", chanNarrationMost+1), strings.Repeat("z", chanClosingLineMost+2)}},
		{"final before tool drops short progress", []proto.Item{assistantText(strings.Repeat("y", chanNarrationMost)), toolUse(), assistantText(strings.Repeat("z", chanClosingLineMost+2)), toolUse()}, []string{strings.Repeat("z", chanClosingLineMost+2)}},
		{"trailing blank part skipped", []proto.Item{assistantText("a"), toolUse(), assistantText("   ")}, []string{"a"}},
		{"all blank", []proto.Item{assistantText(""), assistantText(" ")}, nil},
		{"reset on user text", []proto.Item{assistantText("first"), userText("next"), assistantText("second")}, []string{"second"}},
		{"fallback last text before user", []proto.Item{assistantText("first"), userText("next")}, []string{"first"}},
		{"reset on notice", []proto.Item{assistantText("first"), {Role: "assistant", Kind: proto.KindNotice, Text: "n"}, assistantText("second")}, []string{"second"}},
		{"fallback last text before notice", []proto.Item{assistantText("first"), {Role: "assistant", Kind: proto.KindNotice, Text: "n"}}, []string{"first"}},
		{"image does not reset", []proto.Item{assistantText("first"), {Role: "user", Kind: proto.KindImage, Text: "img"}, assistantText("second")}, []string{"first", "second"}},
		{"placeholder thinking", []proto.Item{{Role: "assistant", Kind: proto.KindThinking, Text: "(no content)"}}, []string{"(no content)"}},
		{"placeholder case and punctuation", []proto.Item{{Role: "assistant", Kind: proto.KindThinking, Text: "  (No Content). "}}, []string{"  (No Content). "}},
		{"placeholder with full size ignored", []proto.Item{{Role: "assistant", Kind: proto.KindThinking, Text: "(no content)", FullSize: 10}}, nil},
		{"placeholder dropped beside report", []proto.Item{assistantText("Report"), {Role: "assistant", Kind: proto.KindThinking, Text: "(no content)"}}, []string{"Report"}},
		{"placeholder before tool dropped beside final", []proto.Item{{Role: "assistant", Kind: proto.KindThinking, Text: "(no content)"}, toolUse(), assistantText("Final")}, []string{"Final"}},
		{"placeholder as text kind is normal", []proto.Item{assistantText("no content")}, []string{"no content"}},
		{"quiet heartbeat resets", []proto.Item{assistantText("work"), {Role: "assistant", Kind: proto.KindText, Text: "DONT_NOTIFY", CodexHeartbeatQuiet: true}, assistantText("after")}, []string{"after"}},
		{"quiet heartbeat last returns none", []proto.Item{assistantText("work"), {Role: "assistant", Kind: proto.KindText, Text: "DONT_NOTIFY", CodexHeartbeatQuiet: true}}, nil},
		{"quiet heartbeat first", []proto.Item{{Role: "assistant", Kind: proto.KindText, Text: "DONT_NOTIFY", CodexHeartbeatQuiet: true}, assistantText("after")}, []string{"after"}},
		{"thinking and tool without text", []proto.Item{{Role: "assistant", Kind: proto.KindThinking, Text: "plan"}, toolUse()}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := answerTexts(Answer(tc.items))
			if !slices.Equal(got, tc.want) {
				t.Errorf("Answer = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTrimRunPart(t *testing.T) {
	u := func(id, msgID string, seq int) proto.Item {
		return proto.Item{Role: "user", Kind: proto.KindText, ID: id, ClientMsgID: msgID, Seq: seq, Text: id}
	}
	if got := trimRunPart(nil, true); len(got) != 0 {
		t.Errorf("trimRunPart(nil) = %+v", got)
	}
	cases := []struct {
		name       string
		items      []proto.Item
		standalone bool
		want       int
	}{
		{"same message id continues", []proto.Item{u("u1", "A", 1), assistantText("a"), u("u2", "A", 2), assistantText("b")}, false, 4},
		{"different message id stops", []proto.Item{u("u1", "A", 1), assistantText("a"), u("u2", "B", 2)}, false, 2},
		{"queued other before words continues", []proto.Item{u("u1", "A", 1), {Role: "user", Kind: proto.KindText, ID: "u2", ClientMsgID: "B", Seq: 2, Text: "mid", Queued: true}, assistantText("a")}, false, 3},
		{"queued other after words stops", []proto.Item{u("u1", "A", 1), assistantText("a"), {Role: "user", Kind: proto.KindText, ID: "u2", ClientMsgID: "B", Seq: 2, Text: "mid", Queued: true}}, false, 2},
		{"continuation continues", []proto.Item{u("u1", "A", 1), assistantText("a"), {Role: "user", Kind: proto.KindText, ID: "u2", Seq: 2, Text: "go", Source: &proto.MessageSource{Kind: proto.SourceAutoContinue}}}, true, 3},
		{"supervision stops", []proto.Item{u("u1", "A", 1), assistantText("a"), {Role: "user", Kind: proto.KindText, ID: "u2", Seq: 2, Text: "supervise", Source: &proto.MessageSource{Kind: proto.SourceSupervision}}}, true, 2},
		{"untagged different seq stops standalone", []proto.Item{u("u1", "A", 1), assistantText("a"), {Role: "user", Kind: proto.KindText, ID: "u2", Seq: 2, Text: "next"}}, true, 2},
		{"untagged same seq continues standalone", []proto.Item{u("u1", "A", 1), assistantText("a"), {Role: "user", Kind: proto.KindText, ID: "u2", Seq: 1, Text: "same"}}, true, 3},
		{"untagged zero seq stops standalone", []proto.Item{u("u1", "A", 0), assistantText("a"), {Role: "user", Kind: proto.KindText, ID: "u2", Seq: 0, Text: "next"}}, true, 2},
		{"untagged continues not standalone", []proto.Item{u("u1", "A", 1), assistantText("a"), {Role: "user", Kind: proto.KindText, ID: "u2", Seq: 2, Text: "next"}}, false, 3},
		{"grouped untagged image continues", []proto.Item{
			{Role: "user", Kind: proto.KindText, ID: "g#0", ClientMsgID: "A", Seq: 1, Text: "pic"},
			{Role: "user", Kind: proto.KindImage, ID: "g#1", Seq: 1},
			assistantText("a"),
		}, true, 3},
		{"leading non-input uses its client id", []proto.Item{
			{Role: "assistant", Kind: proto.KindNotice, ID: "n1", ClientMsgID: "N", Seq: 1, Text: "notice"},
			u("u2", "A", 2),
		}, false, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := trimRunPart(tc.items, tc.standalone)
			if len(got) != tc.want {
				t.Errorf("trimRunPart len = %d, want %d (%+v)", len(got), tc.want, answerTexts(got))
			}
		})
	}
}

func TestRunAnswerTail(t *testing.T) {
	u := func(id, msgID, text string) proto.Item {
		return proto.Item{Role: "user", Kind: proto.KindText, ID: id, ClientMsgID: msgID, Text: text}
	}
	t.Run("probe run", func(t *testing.T) {
		r := &Run{Probe: "needle"}
		items := []proto.Item{u("u1", "", "needle"), assistantText("answer")}
		answer, tail, all, bounded, turns := runAnswerTail(r, items)
		if !slices.Equal(answerTexts(answer), []string{"answer"}) || len(tail) != 2 || !all || bounded || !reflect.DeepEqual(turns, [][2]int{{0, 2}}) {
			t.Errorf("probe run = answer %v tail %d all %v bounded %v turns %v", answerTexts(answer), len(tail), all, bounded, turns)
		}
	})
	t.Run("head single msg id", func(t *testing.T) {
		r := &Run{Head: true, MsgIDs: []string{"m1"}}
		items := []proto.Item{u("u1", "m1", "hello"), assistantText("answer")}
		answer, tail, all, bounded, turns := runAnswerTail(r, items)
		if !slices.Equal(answerTexts(answer), []string{"answer"}) || len(tail) != 2 || !all || bounded || !reflect.DeepEqual(turns, [][2]int{{0, 2}}) {
			t.Errorf("head single = answer %v tail %d all %v bounded %v turns %v", answerTexts(answer), len(tail), all, bounded, turns)
		}
	})
	t.Run("multi message ids", func(t *testing.T) {
		r := &Run{MsgIDs: []string{"m1", "m2"}}
		items := []proto.Item{u("u1", "m1", "one"), assistantText("a1"), u("u2", "m2", "two"), assistantText("a2")}
		answer, tail, all, bounded, turns := runAnswerTail(r, items)
		if !slices.Equal(answerTexts(answer), []string{"a1", "a2"}) || len(tail) != 2 || !all || bounded || !reflect.DeepEqual(turns, [][2]int{{0, 2}, {2, 4}}) {
			t.Errorf("multi = answer %v tail %d all %v bounded %v turns %v", answerTexts(answer), len(tail), all, bounded, turns)
		}
	})
	t.Run("multi missing one", func(t *testing.T) {
		r := &Run{MsgIDs: []string{"m1", "m2"}}
		items := []proto.Item{u("u1", "m1", "one"), assistantText("a1")}
		answer, tail, all, bounded, turns := runAnswerTail(r, items)
		if answer != nil || tail != nil || all || bounded || turns != nil {
			t.Errorf("missing one = %v %v %v %v %v", answer, tail, all, bounded, turns)
		}
	})
	t.Run("multi skips part without closing words", func(t *testing.T) {
		r := &Run{MsgIDs: []string{"m1", "m2"}}
		items := []proto.Item{u("u1", "m1", "one"), assistantText("a1"), toolUse(), u("u2", "m2", "two"), assistantText("a2")}
		answer, tail, all, bounded, turns := runAnswerTail(r, items)
		if !slices.Equal(answerTexts(answer), []string{"a2"}) || len(tail) != 2 || !all || bounded || !reflect.DeepEqual(turns, [][2]int{{3, 5}}) {
			t.Errorf("skip part = answer %v tail %d all %v bounded %v turns %v", answerTexts(answer), len(tail), all, bounded, turns)
		}
	})
	t.Run("multi without any ids", func(t *testing.T) {
		r := &Run{MsgIDs: []string{"m1", "m2"}}
		items := []proto.Item{u("u1", "", "x"), assistantText("a")}
		answer, tail, all, bounded, turns := runAnswerTail(r, items)
		if !slices.Equal(answerTexts(answer), []string{"a"}) || len(tail) != 2 || !all || bounded || !reflect.DeepEqual(turns, [][2]int{{0, 2}}) {
			t.Errorf("no ids = answer %v tail %d all %v bounded %v turns %v", answerTexts(answer), len(tail), all, bounded, turns)
		}
	})
	t.Run("head skips leading items before first input", func(t *testing.T) {
		r := &Run{Head: true}
		items := []proto.Item{{Role: "assistant", Kind: proto.KindNotice, Text: "notice"}, userText("start"), assistantText("answer")}
		answer, tail, all, bounded, turns := runAnswerTail(r, items)
		if !slices.Equal(answerTexts(answer), []string{"answer"}) || len(tail) != 2 || !all || bounded || !reflect.DeepEqual(turns, [][2]int{{1, 3}}) {
			t.Errorf("head skip = answer %v tail %d all %v bounded %v turns %v", answerTexts(answer), len(tail), all, bounded, turns)
		}
	})
	t.Run("head bounded by next user", func(t *testing.T) {
		r := &Run{Head: true}
		items := []proto.Item{
			{Role: "user", Kind: proto.KindText, Seq: 1, ID: "u1", Text: "start"},
			assistantText("answer"),
			{Role: "user", Kind: proto.KindText, Seq: 2, ID: "u2", Text: "next"},
		}
		answer, tail, all, bounded, turns := runAnswerTail(r, items)
		if !slices.Equal(answerTexts(answer), []string{"answer"}) || len(tail) != 2 || !all || !bounded || !reflect.DeepEqual(turns, [][2]int{{0, 2}}) {
			t.Errorf("head bounded = answer %v tail %d all %v bounded %v turns %v", answerTexts(answer), len(tail), all, bounded, turns)
		}
	})
	t.Run("head follow continuations not bounded", func(t *testing.T) {
		r := &Run{Head: true, FollowContinuations: true}
		items := []proto.Item{
			{Role: "user", Kind: proto.KindText, Seq: 1, ID: "u1", Text: "start"},
			assistantText("answer"),
			{Role: "user", Kind: proto.KindText, Seq: 2, ID: "u2", Text: "next"},
		}
		answer, tail, all, bounded, turns := runAnswerTail(r, items)
		if !slices.Equal(answerTexts(answer), []string{"answer"}) || len(tail) != 3 || !all || bounded || !reflect.DeepEqual(turns, [][2]int{{0, 3}}) {
			t.Errorf("head follow = answer %v tail %d all %v bounded %v turns %v", answerTexts(answer), len(tail), all, bounded, turns)
		}
	})
	t.Run("unnamed run", func(t *testing.T) {
		r := &Run{}
		items := []proto.Item{userText("hi"), assistantText("answer")}
		answer, tail, all, bounded, turns := runAnswerTail(r, items)
		if !slices.Equal(answerTexts(answer), []string{"answer"}) || len(tail) != 2 || !all || bounded || turns != nil {
			t.Errorf("unnamed = answer %v tail %d all %v bounded %v turns %v", answerTexts(answer), len(tail), all, bounded, turns)
		}
	})
}

func TestAllMsgIDsPresent(t *testing.T) {
	if !allMsgIDsPresent(nil, nil) {
		t.Error("no ids reported missing")
	}
	items := []proto.Item{{ClientMsgID: "m1"}, {ClientMsgID: ""}, {ClientMsgID: "m2"}, {ClientMsgID: "m3"}}
	if !allMsgIDsPresent([]string{"m1", "m2"}, items) {
		t.Error("present ids reported missing")
	}
	if allMsgIDsPresent([]string{"m1", "m4"}, items) {
		t.Error("missing id reported present")
	}
	if !allMsgIDsPresent([]string{"m1", "m1"}, items) {
		t.Error("duplicate requested id reported missing")
	}
}

func TestContinuationAndSupervisionClassification(t *testing.T) {
	if !isSupervisionTurnStart(proto.Item{Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceSupervision}}) {
		t.Error("supervision turn start = false")
	}
	for _, it := range []proto.Item{
		{Role: "assistant", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		{Role: "user", Kind: proto.KindImage, Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		{Role: "user", Kind: proto.KindText, Queued: true, Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		{Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceNotice}},
		{Role: "user", Kind: proto.KindText},
	} {
		if isSupervisionTurnStart(it) {
			t.Errorf("isSupervisionTurnStart(%+v) = true, want false", it)
		}
	}
	contCases := []struct {
		name string
		it   proto.Item
		want bool
	}{
		{"auto continue", proto.Item{Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceAutoContinue}}, true},
		{"assistant", proto.Item{Role: "assistant", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceAutoContinue}}, false},
		{"image", proto.Item{Role: "user", Kind: proto.KindImage, Source: &proto.MessageSource{Kind: proto.SourceAutoContinue}}, false},
		{"tool result", proto.Item{Role: "user", Kind: proto.KindText, ToolUseID: "t1", Source: &proto.MessageSource{Kind: proto.SourceAutoContinue}}, false},
		{"injected wake", proto.Item{Role: "user", Kind: proto.KindText, Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "wake"}}, true},
		{"injected limit continue", proto.Item{Role: "user", Kind: proto.KindText, Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "limit_continue"}}, true},
		{"injected limit fallback", proto.Item{Role: "user", Kind: proto.KindText, Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "limit_fallback"}}, true},
		{"injected once", proto.Item{Role: "user", Kind: proto.KindText, Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "once"}}, false},
		{"injected daily", proto.Item{Role: "user", Kind: proto.KindText, Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "daily"}}, false},
		{"injected interval", proto.Item{Role: "user", Kind: proto.KindText, Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "interval"}}, false},
		{"injected empty state", proto.Item{Role: "user", Kind: proto.KindText, Injected: &proto.Injected{Kind: proto.InjectedFollowup}}, false},
		{"injected system", proto.Item{Role: "user", Kind: proto.KindText, Injected: &proto.Injected{Kind: proto.InjectedSystem, State: "supervise"}}, false},
		{"injected task notice", proto.Item{Role: "user", Kind: proto.KindText, Injected: &proto.Injected{Kind: proto.InjectedTaskNotice}}, false},
		{"model retry", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "model-retry:1"}, true},
		{"work wake", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "work-wake:1"}, true},
		{"work answer", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "work-answer:1"}, true},
		{"turn resume", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: AutoResumeClientIDPrefix + "x"}, true},
		{"missing colon", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "model-retry"}, false},
		{"ci wake hex", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "ci-" + strings.Repeat("a", 64), Text: "<persona-wake>go"}, true},
		{"ci wake legacy", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "ci-" + strings.Repeat("0", 64), Text: "⏰（Persona 叫醒你，第 1 次）"}, true},
		{"ci wake uppercase hex", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "ci-" + strings.Repeat("A", 64), Text: "<persona-wake>go"}, false},
		{"ci wake short", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "ci-" + strings.Repeat("a", 63), Text: "<persona-wake>go"}, false},
		{"ci wake long", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "ci-" + strings.Repeat("a", 65), Text: "<persona-wake>go"}, false},
		{"ci wake no marker", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "ci-" + strings.Repeat("a", 64), Text: "ordinary"}, false},
		{"ci uppercase prefix", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "CI-" + strings.Repeat("a", 64), Text: "<persona-wake>go"}, false},
	}
	for _, tc := range contCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsContinuationTurnStart(tc.it); got != tc.want {
				t.Errorf("IsContinuationTurnStart() = %v, want %v", got, tc.want)
			}
		})
	}
	for _, id := range []string{
		"ci-" + strings.Repeat("a", 64),
		"ci-" + strings.Repeat("0123456789abcdef", 4),
	} {
		if !isCIWakeID(id) {
			t.Errorf("isCIWakeID(%q) = false, want true", id)
		}
	}
	for _, id := range []string{"", "ci-", "ci-" + strings.Repeat("a", 63), "ci-" + strings.Repeat("a", 65), "ci-" + strings.Repeat("A", 64), "ci-" + strings.Repeat("g", 64), "x-" + strings.Repeat("a", 64)} {
		if isCIWakeID(id) {
			t.Errorf("isCIWakeID(%q) = true, want false", id)
		}
	}
}

func TestRetryingAndDurationHelpers(t *testing.T) {
	notice := func(text string) proto.Item {
		return proto.Item{Role: "assistant", Kind: proto.KindNotice, Text: text}
	}
	retryingNotice := notice(transcript.APIErrorPrefix + "x" + transcript.APIRetrying)
	if retrying(nil) {
		t.Error("retrying(nil) = true")
	}
	if !retrying([]proto.Item{retryingNotice}) {
		t.Error("retrying(retrying notice) = false")
	}
	if !retrying([]proto.Item{notice("  " + transcript.APIRetrying + "  ")}) {
		t.Error("retrying suffix with spaces = false")
	}
	if retrying([]proto.Item{retryingNotice, notice("other")}) {
		t.Error("retrying followed by other notice = true")
	}
	if !retrying([]proto.Item{retryingNotice, assistantText("working")}) {
		t.Error("retrying followed by non-notice = false")
	}
	if !retrying([]proto.Item{retryingNotice, notice(transcript.CompactedNotice)}) {
		t.Error("retrying followed by compaction notice = false")
	}
	if retrying([]proto.Item{retryingNotice, {Role: "assistant", Kind: proto.KindNotice, Text: "task", Task: &proto.TaskNote{Kind: "agent"}}}) {
		t.Error("retrying followed by task notice = true")
	}
	durPtr := proto.Item{Role: "assistant", Kind: proto.KindText, TurnDuration: &proto.TurnDuration{DurationMS: 1, Source: "native"}}
	durKind := proto.Item{Role: "assistant", Kind: "turn_duration"}
	plain := assistantText("x")
	if !isTurnDuration(durPtr) || !isTurnDuration(durKind) || isTurnDuration(plain) {
		t.Error("isTurnDuration table mismatch")
	}
	if !hasTurnDuration([]proto.Item{plain, durKind}) || hasTurnDuration([]proto.Item{plain}) {
		t.Error("hasTurnDuration mismatch")
	}
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if got := lastItemAt(nil); !got.IsZero() {
		t.Errorf("lastItemAt(nil) = %v", got)
	}
	items := []proto.Item{{TS: t0.Add(time.Hour)}, {TS: t0}, {TS: t0.Add(2 * time.Hour)}, {}}
	if got := lastItemAt(items); !got.Equal(t0.Add(2 * time.Hour)) {
		t.Errorf("lastItemAt = %v, want max timestamp", got)
	}
}

func TestInFlightAndEndsInWords(t *testing.T) {
	compact := proto.Item{Role: "assistant", Kind: proto.KindNotice, Compact: &proto.Compact{}}
	otherNotice := proto.Item{Role: "assistant", Kind: proto.KindNotice, Text: "goals"}
	taskNotice := proto.Item{Role: "assistant", Kind: proto.KindNotice, Text: "task", Task: &proto.TaskNote{Kind: "agent"}}
	duration := proto.Item{Role: "assistant", Kind: "turn_duration"}
	thinking := proto.Item{Role: "assistant", Kind: proto.KindThinking, Text: "hmm"}
	blank := proto.Item{Role: "assistant", Kind: proto.KindText, Text: " \n"}
	inFlightCases := []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{"nil", nil, false},
		{"text", []proto.Item{assistantText("x")}, false},
		{"tool use", []proto.Item{toolUse()}, true},
		{"tool result", []proto.Item{{Role: "user", Kind: proto.KindToolResult}}, true},
		{"tool then thinking", []proto.Item{toolUse(), thinking}, true},
		{"tool then blank", []proto.Item{toolUse(), blank}, true},
		{"tool then compact", []proto.Item{toolUse(), compact}, true},
		{"tool then duration", []proto.Item{toolUse(), duration}, false},
		{"tool then notice", []proto.Item{toolUse(), otherNotice}, false},
		{"tool then task notice", []proto.Item{toolUse(), taskNotice}, false},
		{"tool then text", []proto.Item{toolUse(), assistantText("x")}, false},
		{"thinking only", []proto.Item{thinking}, false},
		{"blank only", []proto.Item{blank}, false},
		{"compact only", []proto.Item{compact}, false},
		{"duration only", []proto.Item{duration}, false},
	}
	for _, tc := range inFlightCases {
		if got := inFlight(tc.items); got != tc.want {
			t.Errorf("inFlight(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
	endsCases := []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{"nil", nil, false},
		{"assistant text", []proto.Item{assistantText("x")}, true},
		{"text then thinking", []proto.Item{assistantText("x"), thinking}, true},
		{"text then duration", []proto.Item{assistantText("x"), duration}, true},
		{"text then blank", []proto.Item{assistantText("x"), blank}, true},
		{"text then compact", []proto.Item{assistantText("x"), compact}, true},
		{"text then tool", []proto.Item{assistantText("x"), toolUse()}, false},
		{"text then notice", []proto.Item{assistantText("x"), otherNotice}, false},
		{"text then task notice", []proto.Item{assistantText("x"), taskNotice}, false},
		{"user text", []proto.Item{userText("x")}, false},
		{"thinking only", []proto.Item{thinking}, false},
		{"blank only", []proto.Item{blank}, false},
		{"text then user text", []proto.Item{assistantText("x"), userText("y")}, false},
	}
	for _, tc := range endsCases {
		if got := endsInWords(tc.items); got != tc.want {
			t.Errorf("endsInWords(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTurnInputRecordAndPrefix(t *testing.T) {
	for _, tc := range []struct {
		id, want string
	}{
		{"abc", ""},
		{"abc#", "abc"},
		{"abc#1", "abc"},
		{"a#b#c", "a#b"},
		{"#abc", ""},
		{"#", ""},
	} {
		if got := turnInputPrefix(tc.id); got != tc.want {
			t.Errorf("turnInputPrefix(%q) = %q, want %q", tc.id, got, tc.want)
		}
	}
	u := func(id string, seq int) proto.Item {
		return proto.Item{Role: "user", Kind: proto.KindText, ID: id, Seq: seq}
	}
	recordCases := []struct {
		name string
		a, b proto.Item
		want bool
	}{
		{"same seq same prefix", u("x#0", 5), u("x#1", 5), true},
		{"same seq one prefix empty", u("plain", 5), u("x#1", 5), true},
		{"same seq different prefix", u("x#0", 5), u("y#1", 5), false},
		{"different seq", u("x#0", 5), u("x#1", 6), false},
		{"zero seq same prefix different id", u("x#0", 0), u("x#1", 0), true},
		{"zero seq same id", u("x#0", 0), u("x#0", 0), false},
		{"zero seq no prefix", u("a", 0), u("b", 0), false},
		{"zero and positive seq", u("x#0", 0), u("x#1", 5), false},
		{"non input", proto.Item{Role: "assistant", Kind: proto.KindText, ID: "x#0", Seq: 5}, u("x#1", 5), false},
	}
	for _, tc := range recordCases {
		if got := sameTurnInputRecord(tc.a, tc.b); got != tc.want {
			t.Errorf("sameTurnInputRecord(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTurnInputGrouping(t *testing.T) {
	relayText := `<persona-context kind="message-source">{"relay_id":"r1"}</persona-context>`
	src := func(kind string) *proto.MessageSource { return &proto.MessageSource{Kind: kind} }
	memberCases := []struct {
		name          string
		groupID       string
		groupSrc      *proto.MessageSource
		groupRelay    string
		groupNonImage bool
		cand          proto.Item
		want          bool
	}{
		{"same id", "A", nil, "", true, proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "A"}, true},
		{"different id", "A", nil, "", true, proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "B"}, false},
		{"untagged image joins id group", "A", nil, "", true, proto.Item{Role: "user", Kind: proto.KindImage}, true},
		{"untagged text does not join id group", "A", nil, "", true, proto.Item{Role: "user", Kind: proto.KindText}, false},
		{"untagged image with source does not join", "A", nil, "", true, proto.Item{Role: "user", Kind: proto.KindImage, Source: src(proto.SourceNotice)}, false},
		{"untagged image with relay does not join", "A", nil, "", true, proto.Item{Role: "user", Kind: proto.KindImage, Text: relayText}, false},
		{"tagged joins leading images", "", nil, "", false, proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "A"}, true},
		{"tagged does not join leading text", "", nil, "", true, proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "A"}, false},
		{"tagged does not join group with source", "", src(proto.SourceNotice), "", false, proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "A"}, false},
		{"relay mismatch", "", nil, "r1", false, proto.Item{Role: "user", Kind: proto.KindText, Text: `<persona-context kind="message-source">{"relay_id":"r2"}</persona-context>`}, false},
		{"relay match", "", nil, "r1", false, proto.Item{Role: "user", Kind: proto.KindText, Text: relayText}, true},
		{"relay group with nonimage candidate", "", nil, "r1", false, proto.Item{Role: "user", Kind: proto.KindText, Text: "plain"}, false},
		{"nonimage group with relay candidate", "", nil, "", true, proto.Item{Role: "user", Kind: proto.KindText, Text: relayText}, false},
		{"same source", "", src(proto.SourceNotice), "", true, proto.Item{Role: "user", Kind: proto.KindText, Source: src(proto.SourceNotice)}, true},
		{"different source", "", src(proto.SourceNotice), "", true, proto.Item{Role: "user", Kind: proto.KindText, Source: src(proto.SourcePatrol)}, false},
		{"source group image candidate", "", src(proto.SourceNotice), "", true, proto.Item{Role: "user", Kind: proto.KindImage}, true},
		{"source group text candidate", "", src(proto.SourceNotice), "", true, proto.Item{Role: "user", Kind: proto.KindText}, false},
		{"source candidate into text group", "", nil, "", true, proto.Item{Role: "user", Kind: proto.KindText, Source: src(proto.SourceNotice)}, false},
		{"source candidate into image group", "", nil, "", false, proto.Item{Role: "user", Kind: proto.KindImage, Source: src(proto.SourceNotice)}, true},
		{"plain candidate default", "", nil, "", true, proto.Item{Role: "user", Kind: proto.KindText}, true},
	}
	for _, tc := range memberCases {
		if got := sameTurnInputGroupMember(tc.groupID, tc.groupSrc, tc.groupRelay, tc.groupNonImage, tc.cand); got != tc.want {
			t.Errorf("sameTurnInputGroupMember(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
	u := func(id, msgID string, seq int) proto.Item {
		return proto.Item{Role: "user", Kind: proto.KindText, ID: id, ClientMsgID: msgID, Seq: seq, Text: id}
	}
	if got := turnInputGroupEnd(nil, 0); got != 0 {
		t.Errorf("groupEnd nil = %d", got)
	}
	if got := turnInputGroupEnd([]proto.Item{assistantText("a")}, 0); got != 0 {
		t.Errorf("groupEnd non-input = %d, want 0", got)
	}
	if got := turnInputGroupEnd([]proto.Item{u("a", "A", 1)}, -1); got != -1 {
		t.Errorf("groupEnd negative = %d, want -1", got)
	}
	groupItems := []proto.Item{
		u("g#0", "A", 1),
		{Role: "user", Kind: proto.KindImage, ID: "g#1", Seq: 1},
		{Role: "user", Kind: proto.KindText, ID: "g#2", ClientMsgID: "A", Seq: 1, Text: "more"},
		assistantText("done"),
		u("x#0", "B", 2),
		u("x#1", "B", 2),
	}
	if got := turnInputGroupEnd(groupItems, 0); got != 3 {
		t.Errorf("groupEnd = %d, want 3", got)
	}
	if got := turnInputGroupEnd(groupItems, 4); got != 6 {
		t.Errorf("second groupEnd = %d, want 6", got)
	}
	for idx, want := range map[int][2]int{0: {0, 3}, 1: {0, 3}, 2: {0, 3}, 3: {-1, -1}, 4: {4, 6}, 5: {4, 6}, -1: {-1, -1}, 6: {-1, -1}} {
		start, end := turnInputGroupContaining(groupItems, idx)
		if start != want[0] || end != want[1] {
			t.Errorf("groupContaining(%d) = (%d, %d), want %v", idx, start, end, want)
		}
	}
	if got := turnInputGroupStart(groupItems, 2); got != 0 {
		t.Errorf("groupStart(2) = %d, want 0", got)
	}
	if got := turnInputGroupStart(groupItems, 3); got != 3 {
		t.Errorf("groupStart(3) = %d, want 3", got)
	}
	if got := turnInputGroupClientID(groupItems, 0, 3); got != "A" {
		t.Errorf("groupClientID = %q, want A", got)
	}
	if got := turnInputGroupClientID(groupItems, 3, 4); got != "" {
		t.Errorf("groupClientID empty = %q", got)
	}
	if start, end := lastTurnInputGroup(groupItems); start != 4 || end != 6 {
		t.Errorf("lastTurnInputGroup = (%d, %d), want (4, 6)", start, end)
	}
	if start, end := lastTurnInputGroup([]proto.Item{assistantText("a")}); start != -1 || end != -1 {
		t.Errorf("lastTurnInputGroup none = (%d, %d)", start, end)
	}
	if got := lastTurnStart(groupItems); got != 4 {
		t.Errorf("lastTurnStart = %d, want 4", got)
	}
	if got := lastTurnStart([]proto.Item{assistantText("a")}); got != -1 {
		t.Errorf("lastTurnStart none = %d, want -1", got)
	}
	if matchesTurnInputID(nil, "x") || matchesTurnInputID(groupItems[0:1], "") || !matchesTurnInputID(groupItems[0:1], "g#0") || matchesTurnInputID(groupItems[0:1], "other") {
		t.Error("matchesTurnInputID mismatch")
	}
}

func TestLastTurnCompleted(t *testing.T) {
	u := func(id, msgID string, seq int) proto.Item {
		return proto.Item{Role: "user", Kind: proto.KindText, ID: id, ClientMsgID: msgID, Seq: seq, Text: id}
	}
	dur := func(userItemID string) proto.Item {
		return proto.Item{Role: "assistant", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 1, Source: "native", UserItemID: userItemID}}
	}
	cases := []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{"no duration", []proto.Item{u("u1", "A", 1), assistantText("answer")}, false},
		{"duration after words", []proto.Item{u("u1", "A", 1), assistantText("answer"), dur("")}, true},
		{"duration before words", []proto.Item{u("u1", "A", 1), dur(""), assistantText("answer")}, false},
		{"matching user id before words", []proto.Item{u("u1", "A", 1), dur("u1"), assistantText("answer")}, true},
		{"mismatched user id after words", []proto.Item{u("u1", "A", 1), assistantText("answer"), dur("other")}, false},
		{"matching user id in group", []proto.Item{
			{Role: "user", Kind: proto.KindText, ID: "g#0", ClientMsgID: "A", Seq: 1, Text: "a"},
			{Role: "user", Kind: proto.KindImage, ID: "g#1", Seq: 1},
			assistantText("answer"),
			dur("g#1"),
		}, true},
		{"supervision opening", []proto.Item{
			{Role: "user", Kind: proto.KindText, ID: "u1", Seq: 1, Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
			assistantText("answer"),
			dur(""),
		}, false},
		{"ends without words", []proto.Item{u("u1", "A", 1), toolUse(), dur("")}, false},
		{"earlier turn duration ignored", []proto.Item{u("u1", "A", 1), assistantText("a1"), dur(""), u("u2", "B", 2), assistantText("a2")}, false},
		{"last turn matching duration", []proto.Item{u("u1", "A", 1), assistantText("a1"), dur(""), u("u2", "B", 2), assistantText("a2"), dur("u2")}, true},
		{"no user input duration after", []proto.Item{assistantText("answer"), dur("")}, true},
		{"kind duration without pointer", []proto.Item{u("u1", "A", 1), assistantText("answer"), {Role: "assistant", Kind: "turn_duration"}}, true},
		{"blank assistant text only", []proto.Item{u("u1", "A", 1), assistantText("  "), dur("")}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := lastTurnCompleted(tc.items); got != tc.want {
				t.Errorf("lastTurnCompleted() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNotQueuedTakenMidTurnAndInputPredicates(t *testing.T) {
	original := []proto.Item{{Role: "user", Kind: proto.KindText, Queued: true, Text: "q"}, {Role: "user", Kind: proto.KindText, Text: "n"}}
	filtered := notQueued(original)
	if len(filtered) != 1 || filtered[0].Text != "n" {
		t.Errorf("notQueued = %+v", filtered)
	}
	if !original[0].Queued || len(original) != 2 {
		t.Errorf("notQueued mutated original: %+v", original)
	}
	filtered[0].Text = "changed"
	if original[1].Text != "n" {
		t.Errorf("notQueued aliased original slice: %+v", original)
	}
	lead := proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "A"}
	queuedOther := proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "B", Queued: true}
	if !takenMidTurn([]proto.Item{lead}, "A", queuedOther) {
		t.Error("takenMidTurn queued other before words = false")
	}
	if takenMidTurn([]proto.Item{assistantText("done")}, "A", queuedOther) {
		t.Error("takenMidTurn after words = true")
	}
	if takenMidTurn([]proto.Item{lead}, "A", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "A", Queued: true}) {
		t.Error("takenMidTurn same lead id = true")
	}
	if takenMidTurn([]proto.Item{lead}, "A", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "B"}) {
		t.Error("takenMidTurn not queued = true")
	}
	if takenMidTurn([]proto.Item{lead}, "A", proto.Item{Role: "assistant", Kind: proto.KindText, ClientMsgID: "B", Queued: true}) {
		t.Error("takenMidTurn assistant = true")
	}
	if takenMidTurn([]proto.Item{lead}, "A", proto.Item{Role: "user", Kind: proto.KindText, Queued: true}) {
		t.Error("takenMidTurn empty id = true")
	}
	inputCases := []struct {
		name string
		it   proto.Item
		want bool
	}{
		{"user text", proto.Item{Role: "user", Kind: proto.KindText}, true},
		{"user image", proto.Item{Role: "user", Kind: proto.KindImage}, true},
		{"queued", proto.Item{Role: "user", Kind: proto.KindText, Queued: true}, false},
		{"tool result", proto.Item{Role: "user", Kind: proto.KindText, ToolUseID: "t"}, false},
		{"assistant", proto.Item{Role: "assistant", Kind: proto.KindText}, false},
		{"notice", proto.Item{Role: "user", Kind: proto.KindNotice}, false},
	}
	for _, tc := range inputCases {
		if got := isTurnInput(tc.it); got != tc.want {
			t.Errorf("isTurnInput(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}
