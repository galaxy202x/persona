package channel

import (
	"reflect"
	"strings"
	"testing"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
)

func TestElsewhereClassification(t *testing.T) {
	base := Run{MsgIDs: []string{"m1"}, RelatedIDs: []string{"r1"}, Probe: "probe", RelatedProbes: []string{"related"}}
	cases := []struct {
		name   string
		run    Run
		it     proto.Item
		tagged bool
		want   bool
	}{
		{"assistant", base, proto.Item{Role: "assistant", Kind: proto.KindText, Text: "x", ClientMsgID: "other"}, true, false},
		{"notice", base, proto.Item{Role: "user", Kind: proto.KindNotice, Text: "x", ClientMsgID: "other"}, true, false},
		{"tool result", base, proto.Item{Role: "user", Kind: proto.KindText, ToolUseID: "t1", ClientMsgID: "other"}, true, false},
		{"from other session", base, proto.Item{Role: "user", Kind: proto.KindText, From: "peer", ClientMsgID: "other"}, true, false},
		{"tagged image with id", base, proto.Item{Role: "user", Kind: proto.KindImage, Text: "x", ClientMsgID: "other"}, true, true},
		{"untagged image old node", base, proto.Item{Role: "user", Kind: proto.KindImage, Text: "x"}, true, false},
		{"own message id", base, proto.Item{Role: "user", Kind: proto.KindText, Text: "x", ClientMsgID: "m1"}, true, false},
		{"related message id", base, proto.Item{Role: "user", Kind: proto.KindText, Text: "x", ClientMsgID: "r1"}, true, false},
		{"other message id", base, proto.Item{Role: "user", Kind: proto.KindText, Text: "x", ClientMsgID: "other"}, true, true},
		{"untagged old node", base, proto.Item{Role: "user", Kind: proto.KindText, Text: "hello"}, false, false},
		{"untagged tagged transcript", base, proto.Item{Role: "user", Kind: proto.KindText, Text: "hello"}, true, true},
		{"untagged contains probe", base, proto.Item{Role: "user", Kind: proto.KindText, Text: "say probe now"}, true, false},
		{"untagged contains related probe", base, proto.Item{Role: "user", Kind: proto.KindText, Text: "say related now"}, true, false},
		{"empty probes ignored", Run{Probe: "", RelatedProbes: []string{""}}, proto.Item{Role: "user", Kind: proto.KindText, Text: "hello"}, true, true},
		{"continuation source", base, proto.Item{Role: "user", Kind: proto.KindText, Text: "x", ClientMsgID: "other", Source: &proto.MessageSource{Kind: proto.SourceAutoContinue}}, true, false},
		{"injected", base, proto.Item{Role: "user", Kind: proto.KindText, Text: "x", ClientMsgID: "other", Injected: &proto.Injected{Kind: proto.InjectedTaskNotice}}, true, false},
		{"message source", base, proto.Item{Role: "user", Kind: proto.KindText, Text: "x", ClientMsgID: "other", Source: &proto.MessageSource{Kind: proto.SourceNotice}}, true, false},
		{"parsed injected text", base, proto.Item{Role: "user", Kind: proto.KindText, Text: "<persona-limit-continue />\nbody", ClientMsgID: "other"}, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.run.elsewhere(tc.it, tc.tagged); got != tc.want {
				t.Errorf("elsewhere() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTagsOwn(t *testing.T) {
	r := &Run{MsgIDs: []string{"m1", "m2"}}
	if r.tagsOwn(nil) {
		t.Error("tagsOwn(nil) = true")
	}
	if r.tagsOwn([]proto.Item{{ClientMsgID: ""}, {ClientMsgID: "other"}}) {
		t.Error("tagsOwn(other) = true")
	}
	if r.tagsOwn([]proto.Item{{ClientMsgID: "other"}, {ClientMsgID: "m2"}}) != true {
		t.Error("tagsOwn(own) = false")
	}
	if (&Run{RelatedIDs: []string{"r1"}}).tagsOwn([]proto.Item{{ClientMsgID: "r1"}}) {
		t.Error("tagsOwn matched RelatedIDs")
	}
}

func TestRequestTexts(t *testing.T) {
	r := &Run{MsgIDs: []string{"m1"}}
	items := []proto.Item{
		{Role: "user", Kind: proto.KindText, Text: "  first prompt  ", ClientMsgID: "m1"},
		{Role: "user", Kind: proto.KindText, Text: "untagged second", ClientMsgID: ""},
		{Role: "assistant", Kind: proto.KindText, Text: "x", ClientMsgID: "m1"},
		{Role: "user", Kind: proto.KindText, Text: "other", ClientMsgID: "m2"},
		{Role: "user", Kind: proto.KindImage, Text: "img", ClientMsgID: "m1"},
		{Role: "user", Kind: proto.KindText, Text: "second", ClientMsgID: "m1"},
		{Role: "user", Kind: proto.KindText, Text: "   ", ClientMsgID: "m1"},
	}
	if got, want := r.requestTexts(items), []string{"first prompt", "second"}; !reflect.DeepEqual(got, want) {
		t.Errorf("requestTexts = %v, want %v", got, want)
	}
	untagged := &Run{}
	if got, want := untagged.requestTexts([]proto.Item{
		{Role: "user", Kind: proto.KindText, Text: "first"},
		{Role: "user", Kind: proto.KindText, Text: "second"},
	}), []string{"first"}; !reflect.DeepEqual(got, want) {
		t.Errorf("untagged requestTexts = %v, want %v", got, want)
	}
	trunc := &Run{MsgIDs: []string{"m"}}
	exact := strings.Repeat("中", requestTextLen)
	if got := trunc.requestTexts([]proto.Item{{Role: "user", Kind: proto.KindText, Text: exact, ClientMsgID: "m"}}); len(got) != 1 || got[0] != exact {
		t.Errorf("requestTexts exact length = %d runes, want %d", len(got), requestTextLen)
	}
	long := strings.Repeat("中", requestTextLen+5)
	want := strings.Repeat("中", requestTextLen) + "…"
	if got := trunc.requestTexts([]proto.Item{{Role: "user", Kind: proto.KindText, Text: long, ClientMsgID: "m"}}); len(got) != 1 || got[0] != want {
		t.Errorf("requestTexts long = %q, want 300 runes plus ellipsis", got)
	}
	blocked := `<persona-context kind="context" title="Conversation continuity" url="">` + "\n" +
		"This is a new execution session of the same conversation. Use the following as background and continue with the current message." + "\n" +
		"body" + "\n" + `</persona-context>` + "\nreal request"
	if got, want := trunc.requestTexts([]proto.Item{{Role: "user", Kind: proto.KindText, Text: blocked, ClientMsgID: "m"}}), []string{"real request"}; !reflect.DeepEqual(got, want) {
		t.Errorf("requestTexts strips automatic context = %v, want %v", got, want)
	}
}

func TestMixedSpanAndMixedBefore(t *testing.T) {
	user := func(seq int, id, msgID, text string) proto.Item {
		return proto.Item{Role: "user", Kind: proto.KindText, Seq: seq, ID: id, ClientMsgID: msgID, Text: text}
	}
	taggedRun := &Run{MsgIDs: []string{"own"}}
	t.Run("mixed span direct", func(t *testing.T) {
		items := []proto.Item{
			user(1, "u1", "own", "ours"),
			{Role: "user", Kind: proto.KindText, Seq: 2, ID: "u2", ClientMsgID: "other", Text: "other", Queued: true},
			{Role: "assistant", Kind: proto.KindText, Seq: 3, ID: "a1", Text: "answer"},
		}
		if mixed, open := taggedRun.mixedSpan(items, 0, 3, true); !mixed || open {
			t.Errorf("queued elsewhere inside span = (%v, %v), want (true, false)", mixed, open)
		}
		if mixed, open := taggedRun.mixedSpan(items, 0, 1, true); mixed || open {
			t.Errorf("span without queued = (%v, %v), want (false, false)", mixed, open)
		}
		if mixed, open := taggedRun.mixedSpan(items, 1, 2, true); !mixed || open {
			t.Errorf("span starting with queued elsewhere = (%v, %v), want (true, false)", mixed, open)
		}
		oursQueued := []proto.Item{{Role: "user", Kind: proto.KindText, Seq: 1, ID: "u1", ClientMsgID: "own", Text: "ours", Queued: true}}
		if mixed, open := taggedRun.mixedSpan(oursQueued, 0, 1, true); mixed || !open {
			t.Errorf("span starting with own queued = (%v, %v), want (false, true)", mixed, open)
		}
		preceded := []proto.Item{
			user(1, "u1", "other", "elsewhere"),
			{Role: "user", Kind: proto.KindText, Seq: 2, ID: "u2", ClientMsgID: "own", Text: "ours", Queued: true},
		}
		if mixed, open := taggedRun.mixedSpan(preceded, 1, 2, true); !mixed || open {
			t.Errorf("queued own preceded by elsewhere = (%v, %v), want (true, false)", mixed, open)
		}
		oursFirst := []proto.Item{
			user(1, "u1", "own", "ours"),
			{Role: "user", Kind: proto.KindText, Seq: 2, ID: "u2", ClientMsgID: "own", Text: "more", Queued: true},
		}
		if mixed, open := taggedRun.mixedSpan(oursFirst, 1, 2, true); mixed || open {
			t.Errorf("queued own preceded by own = (%v, %v), want (false, false)", mixed, open)
		}
		if mixed, open := taggedRun.mixedSpan(oursFirst, 1, 1, true); mixed || open {
			t.Errorf("empty span = (%v, %v), want (false, false)", mixed, open)
		}
	})
	t.Run("mixed before walk back", func(t *testing.T) {
		if mixed, open := taggedRun.mixedBefore(nil, true); mixed || !open {
			t.Errorf("empty before = (%v, %v), want (false, true)", mixed, open)
		}
		other := []proto.Item{user(1, "u1", "other", "elsewhere")}
		if mixed, open := taggedRun.mixedBefore(other, true); !mixed || open {
			t.Errorf("elsewhere before = (%v, %v), want (true, false)", mixed, open)
		}
		own := []proto.Item{user(1, "u1", "own", "ours")}
		if mixed, open := taggedRun.mixedBefore(own, true); mixed || open {
			t.Errorf("own before = (%v, %v), want (false, false)", mixed, open)
		}
		withDuration := []proto.Item{
			user(1, "u1", "other", "elsewhere"),
			{Role: "assistant", Kind: "turn_duration", Seq: 2, ID: "d1", TurnDuration: &proto.TurnDuration{DurationMS: 1, Source: "native"}},
		}
		if mixed, open := taggedRun.mixedBefore(withDuration, true); mixed || open {
			t.Errorf("elsewhere before turn duration = (%v, %v), want (false, false)", mixed, open)
		}
		cont := proto.Item{Role: "user", Kind: proto.KindText, Seq: 2, ID: "u2", Text: "continue", Source: &proto.MessageSource{Kind: proto.SourceAutoContinue}}
		contOnly := []proto.Item{cont}
		if mixed, open := taggedRun.mixedBefore(contOnly, true); mixed || !open {
			t.Errorf("continuation only before = (%v, %v), want (false, true)", mixed, open)
		}
		contAfterElsewhere := []proto.Item{user(1, "u1", "other", "elsewhere"), cont}
		if mixed, open := taggedRun.mixedBefore(contAfterElsewhere, true); !mixed || open {
			t.Errorf("continuation after elsewhere = (%v, %v), want (true, false)", mixed, open)
		}
		contAfterOwn := []proto.Item{user(1, "u1", "own", "ours"), cont}
		if mixed, open := taggedRun.mixedBefore(contAfterOwn, true); mixed || open {
			t.Errorf("continuation after own = (%v, %v), want (false, false)", mixed, open)
		}
		wordsThenCont := []proto.Item{
			{Role: "assistant", Kind: proto.KindText, Seq: 1, ID: "a1", Text: "done"},
			cont,
		}
		if mixed, open := taggedRun.mixedBefore(wordsThenCont, true); mixed || open {
			t.Errorf("words then continuation = (%v, %v), want (false, false)", mixed, open)
		}
		queuedElsewhere := []proto.Item{{Role: "user", Kind: proto.KindText, Seq: 1, ID: "u1", ClientMsgID: "other", Text: "elsewhere", Queued: true}}
		if mixed, open := taggedRun.mixedBefore(queuedElsewhere, true); !mixed || open {
			t.Errorf("queued elsewhere before = (%v, %v), want (true, false)", mixed, open)
		}
		queuedOwn := []proto.Item{{Role: "user", Kind: proto.KindText, Seq: 1, ID: "u1", ClientMsgID: "own", Text: "ours", Queued: true}}
		if mixed, open := taggedRun.mixedBefore(queuedOwn, true); mixed || !open {
			t.Errorf("queued own before = (%v, %v), want (false, true)", mixed, open)
		}
	})
}
