package conversationhistory

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func randomUTF8(rt *rapid.T, label string, n int) string {
	seed := rapid.Int64().Draw(rt, label+"_seed")
	rng := rand.New(rand.NewSource(seed))
	ranges := [][2]rune{
		{'a', 'z'},
		{0x0100, 0x017F},
		{0x4E00, 0x4EFF},
		{0x1F300, 0x1F3FF},
	}
	var b strings.Builder
	for range n {
		r := ranges[rng.Intn(len(ranges))]
		b.WriteRune(rune(r[0]) + rune(rng.Intn(int(r[1]-r[0]+1))))
	}
	return b.String()
}

func TestMessageAssistantProperties(t *testing.T) {
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	sawPlain, sawTrimmed, sawEmpty, sawUTF8, sawTruncated, sawNotTruncated, sawWrongKind := false, false, false, false, false, false, false
	{
		cases := []struct {
			it    proto.Item
			ok    bool
			text  string
			seq   int
			at    time.Time
			trunc bool
		}{
			{proto.Item{Seq: 1, TS: at, Role: "assistant", Kind: proto.KindText, Text: "hello"}, true, "hello", 1, at, false},
			{proto.Item{Seq: 2, TS: at, Role: "assistant", Kind: proto.KindText, Text: " \t hello \n", FullSize: 3}, true, "hello", 2, at, true},
			{proto.Item{Seq: 3, TS: at, Role: "assistant", Kind: proto.KindText, Text: " \t\n "}, false, "", 3, at, false},
			{proto.Item{Seq: 4, TS: at, Role: "assistant", Kind: proto.KindText, Text: "  \u4e00\u4e8c  "}, true, "\u4e00\u4e8c", 4, at, false},
			{proto.Item{Seq: 5, TS: at, Role: "assistant", Kind: proto.KindThinking, Text: "x"}, false, "", 0, time.Time{}, false},
		}
		for i, tc := range cases {
			msg, ok := Message(tc.it)
			if ok != tc.ok || msg.Text != tc.text || msg.Seq != tc.seq || !msg.At.Equal(tc.at) || msg.Truncated != tc.trunc {
				t.Fatalf("assistant precheck %d = %+v ok=%v", i, msg, ok)
			}
			if ok && msg.Role != "assistant" {
				t.Fatalf("assistant precheck %d role = %q", i, msg.Role)
			}
		}
		sawPlain, sawTrimmed, sawEmpty, sawUTF8, sawWrongKind = true, true, true, true, true
		sawTruncated, sawNotTruncated = true, true
	}
	rapid.Check(t, func(rt *rapid.T) {
		seq := rapid.IntRange(1, 1000).Draw(rt, "seq")
		fullSize := rapid.IntRange(0, 5000).Draw(rt, "full_size")
		if rapid.Bool().Draw(rt, "truncated") {
			fullSize = rapid.IntRange(1, 5000).Draw(rt, "positive_full_size")
			sawTruncated = true
		} else {
			fullSize = 0
			sawNotTruncated = true
		}
		kind := rapid.IntRange(0, 4).Draw(rt, "kind")
		var text, wantText string
		wantOK := false
		switch kind {
		case 0:
			core := strings.TrimSpace(randomASCII(rt, "core", rapid.IntRange(1, 20).Draw(rt, "core_len")))
			if core == "" {
				core = "x"
			}
			text = core
			wantText, wantOK = core, true
			sawPlain = true
		case 1:
			core := strings.TrimSpace(randomASCII(rt, "core", rapid.IntRange(1, 20).Draw(rt, "core_len")))
			if core == "" {
				core = "x"
			}
			text = " \t\n" + core + " \n\t"
			wantText, wantOK = core, true
			sawTrimmed = true
		case 2:
			text = " \t\n "
			wantOK = false
			sawEmpty = true
		case 3:
			core := randomUTF8(rt, "utf8", rapid.IntRange(1, 20).Draw(rt, "rune_len"))
			text = "  " + core + "  "
			wantText, wantOK = strings.TrimSpace(text), true
			if !utf8.ValidString(wantText) {
				rt.Fatalf("generated invalid UTF-8 %q", text)
			}
			sawUTF8 = true
		default:
			text = randomASCII(rt, "text", rapid.IntRange(0, 10).Draw(rt, "text_len"))
			wantOK = false
			sawWrongKind = true
		}
		it := proto.Item{Seq: seq, TS: at, Role: "assistant", Kind: proto.KindText, Text: text, FullSize: fullSize}
		if kind == 4 {
			it.Kind = proto.KindThinking
		}
		msg, ok := Message(it)
		wantSeq, wantAt, wantTruncated := seq, at, fullSize > 0
		if it.Kind != proto.KindText {
			wantSeq, wantAt, wantTruncated = 0, time.Time{}, false
		}
		if msg.Seq != wantSeq || !msg.At.Equal(wantAt) || msg.Truncated != wantTruncated {
			rt.Fatalf("metadata = seq %d at %v truncated %v, want seq %d at %v truncated %v",
				msg.Seq, msg.At, msg.Truncated, wantSeq, wantAt, wantTruncated)
		}
		if ok != wantOK {
			rt.Fatalf("kind %d: Message ok = %v, want %v (%+v)", kind, ok, wantOK, it)
		}
		if !ok {
			if msg.Role != "" || msg.Text != "" {
				rt.Fatalf("kind %d: rejected message carried %+v", kind, msg)
			}
			return
		}
		if msg.Role != "assistant" || msg.Text != wantText || msg.Via != "" || msg.Pasted != nil || msg.OwnText != "" || msg.Spoken != nil {
			rt.Fatalf("kind %d: Message = %+v, want assistant %q", kind, msg, wantText)
		}
		if strings.Contains(text, "\n") || strings.Contains(text, "\t") {
			if msg.Text != strings.TrimSpace(text) {
				rt.Fatalf("kind %d: whitespace not trimmed: %q vs %q", kind, msg.Text, strings.TrimSpace(text))
			}
		}
	})
	if !sawPlain || !sawTrimmed || !sawEmpty || !sawUTF8 || !sawTruncated || !sawNotTruncated || !sawWrongKind {
		t.Fatalf("coverage missing: plain=%v trimmed=%v empty=%v utf8=%v truncated=%v notTruncated=%v wrongKind=%v",
			sawPlain, sawTrimmed, sawEmpty, sawUTF8, sawTruncated, sawNotTruncated, sawWrongKind)
	}

	// UTF-8 boundaries: text around common truncation sizes survives byte-for-byte with the Truncated flag set.
	for _, n := range []int{1, 2, 1000, 2000, 2001, 4096} {
		var b strings.Builder
		for i := range n {
			b.WriteRune(rune(0x4E00 + i%64))
		}
		raw := b.String()
		it := proto.Item{Seq: 7, TS: at, Role: "assistant", Kind: proto.KindText, Text: " \n" + raw + "\t ", FullSize: len(raw)}
		msg, ok := Message(it)
		if !ok || msg.Text != raw || !msg.Truncated || !utf8.ValidString(msg.Text) || len(msg.Text) != len(raw) {
			t.Fatalf("assistant UTF-8 length %d: ok=%v truncated=%v len=%d want %d", n, ok, msg.Truncated, len(msg.Text), len(raw))
		}
	}
}

func TestMessageUserPlainTextProperties(t *testing.T) {
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	sawPlain, sawTrimmed, sawEmpty, sawUTF8, sawLongUTF8, sawTruncated := false, false, false, false, false, false
	{
		long := strings.Repeat("\u4e00", 1000)
		cases := []struct {
			it    proto.Item
			ok    bool
			text  string
			trunc bool
		}{
			{proto.Item{Seq: 1, TS: at, Role: "user", Kind: proto.KindText, ClientMsgID: "m", Text: "hello"}, true, "hello", false},
			{proto.Item{Seq: 2, TS: at, Role: "user", Kind: proto.KindText, ClientMsgID: "m", Text: " \t hello \n"}, true, "hello", false},
			{proto.Item{Seq: 3, TS: at, Role: "user", Kind: proto.KindText, ClientMsgID: "m", Text: " \t "}, false, "", false},
			{proto.Item{Seq: 4, TS: at, Role: "user", Kind: proto.KindText, ClientMsgID: "m", Text: "  \u4e00\u4e8c  "}, true, "\u4e00\u4e8c", false},
			{proto.Item{Seq: 5, TS: at, Role: "user", Kind: proto.KindText, ClientMsgID: "m", Text: long}, true, long, false},
			{proto.Item{Seq: 6, TS: at, Role: "user", Kind: proto.KindText, ClientMsgID: "m", Text: "hello", FullSize: 9}, true, "hello", true},
		}
		for i, tc := range cases {
			msg, ok := Message(tc.it)
			if ok != tc.ok || msg.Text != tc.text || msg.Seq != tc.it.Seq || !msg.At.Equal(at) || msg.Truncated != tc.trunc {
				t.Fatalf("user precheck %d = %+v ok=%v", i, msg, ok)
			}
			if ok && (msg.Role != "user" || msg.Via != "" || msg.Spoken != nil || msg.Pasted != nil || msg.OwnText != "") {
				t.Fatalf("user precheck %d unexpected fields: %+v", i, msg)
			}
		}
		sawPlain, sawTrimmed, sawEmpty, sawUTF8, sawLongUTF8, sawTruncated = true, true, true, true, true, true
	}
	rapid.Check(t, func(rt *rapid.T) {
		seq := rapid.IntRange(1, 1000).Draw(rt, "seq")
		fullSize := rapid.IntRange(0, 3000).Draw(rt, "full_size")
		if rapid.Bool().Draw(rt, "has_full") {
			fullSize = rapid.IntRange(1, 3000).Draw(rt, "positive_full")
			sawTruncated = true
		} else {
			fullSize = 0
		}
		kind := rapid.IntRange(0, 5).Draw(rt, "kind")
		var text, wantText string
		wantOK := true
		switch kind {
		case 0:
			core := strings.TrimSpace(randomASCII(rt, "core", rapid.IntRange(1, 20).Draw(rt, "core_len")))
			if core == "" {
				core = "x"
			}
			text = core
			wantText = core
			sawPlain = true
		case 1:
			core := strings.TrimSpace(randomASCII(rt, "core", rapid.IntRange(1, 20).Draw(rt, "core_len")))
			if core == "" {
				core = "x"
			}
			text = "  \t" + core + "\n "
			wantText = core
			sawTrimmed = true
		case 2:
			text = rapid.SampledFrom([]string{"", " ", "\t\n  "}).Draw(rt, "blank")
			wantOK = false
			sawEmpty = true
		case 3:
			core := randomUTF8(rt, "utf8", rapid.IntRange(1, 30).Draw(rt, "rune_len"))
			text = " " + core + " "
			wantText = strings.TrimSpace(text)
			if !utf8.ValidString(wantText) {
				rt.Fatalf("generated invalid UTF-8 %q", text)
			}
			sawUTF8 = true
		case 4:
			core := randomUTF8(rt, "long", rapid.IntRange(400, 1200).Draw(rt, "long_runes"))
			text = core
			wantText = strings.TrimSpace(core)
			sawLongUTF8 = true
		default:
			letters := randomASCII(rt, "cmd", rapid.IntRange(1, 8).Draw(rt, "cmd_len"))
			letters = strings.Map(func(r rune) rune {
				if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
					return r
				}
				return 'a'
			}, letters)
			first := rune('a' + rapid.IntRange(0, 25).Draw(rt, "first_letter"))
			letters = string(first) + letters[1:]
			text = "/" + letters
			if rapid.Bool().Draw(rt, "has_arg") {
				text += " " + randomASCII(rt, "arg", rapid.IntRange(1, 8).Draw(rt, "arg_len"))
			}
			wantOK = false
		}
		it := proto.Item{Seq: seq, TS: at, Role: "user", Kind: proto.KindText, ClientMsgID: "msg-1", Text: text, FullSize: fullSize}
		msg, ok := Message(it)
		if msg.Seq != seq || !msg.At.Equal(at) || msg.Truncated != (fullSize > 0) {
			rt.Fatalf("metadata = seq %d at %v truncated %v, want seq %d at %v truncated %v",
				msg.Seq, msg.At, msg.Truncated, seq, at, fullSize > 0)
		}
		if ok != wantOK {
			rt.Fatalf("kind %d: Message(%q) ok = %v, want %v", kind, text, ok, wantOK)
		}
		if !ok {
			if msg.Role != "" || msg.Text != "" {
				rt.Fatalf("kind %d: rejected message carried %+v", kind, msg)
			}
			return
		}
		if msg.Role != "user" || msg.Text != wantText || msg.Via != "" || msg.Spoken != nil || msg.Pasted != nil || msg.OwnText != "" {
			rt.Fatalf("kind %d: Message(%q) = %+v, want user %q", kind, text, msg, wantText)
		}
		if !utf8.ValidString(msg.Text) || len(msg.Text) != len(wantText) {
			rt.Fatalf("kind %d: UTF-8 text altered: len %d vs %d", kind, len(msg.Text), len(wantText))
		}
	})
	if !sawPlain || !sawTrimmed || !sawEmpty || !sawUTF8 || !sawLongUTF8 || !sawTruncated {
		t.Fatalf("coverage missing: plain=%v trimmed=%v empty=%v utf8=%v longUTF8=%v truncated=%v",
			sawPlain, sawTrimmed, sawEmpty, sawUTF8, sawLongUTF8, sawTruncated)
	}

	// Deterministic UTF-8 boundary sizes preserve every rune and byte.
	for _, n := range []int{1, 2, 1000, 2000, 2001, 4096} {
		var b strings.Builder
		for i := range n {
			b.WriteRune(rune(0x4E00 + i%64))
		}
		raw := b.String()
		it := proto.Item{Seq: 9, TS: at, Role: "user", Kind: proto.KindText, ClientMsgID: "msg-9", Text: " " + raw + "\n", FullSize: len(raw)}
		msg, ok := Message(it)
		if !ok || msg.Text != raw || !msg.Truncated || !utf8.ValidString(msg.Text) || len(msg.Text) != len(raw) {
			t.Fatalf("user UTF-8 length %d: ok=%v truncated=%v len=%d want %d", n, ok, msg.Truncated, len(msg.Text), len(raw))
		}
	}
}

func TestMessageSlashCommandAndExclusionProperties(t *testing.T) {
	persisted := prompts.MessageSourceText("Review round reminder.", &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: "conv-sup"})
	cases := []struct {
		name string
		item proto.Item
		want bool
	}{
		{"slash compact", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "m", Text: "/compact"}, false},
		{"slash clear", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "m", Text: "/clear"}, false},
		{"slash model arg", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "m", Text: "/model sonnet"}, false},
		{"slash with newline", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "m", Text: "/not a slash\nline"}, true},
		{"from sender", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "m", From: "someone", Text: "hello"}, false},
		{"injected pointer", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "m", Injected: &proto.Injected{}, Text: "hello"}, false},
		{"structured source", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "m", Source: &proto.MessageSource{Kind: proto.SourceSupervision}, Text: "hello"}, false},
		{"persisted source no client id", proto.Item{Role: "user", Kind: proto.KindText, Text: persisted}, false},
		{"persisted source with client id", proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "m", Text: persisted}, true},
		{"injected template", proto.Item{Role: "user", Kind: proto.KindText, Text: "<persona-answer-again />\nplease answer"}, false},
		{"wrong role", proto.Item{Role: "system", Kind: proto.KindText, ClientMsgID: "m", Text: "system text"}, false},
		{"wrong kind", proto.Item{Role: "user", Kind: proto.KindNotice, ClientMsgID: "m", Text: "notice text"}, false},
	}
	for _, tc := range cases {
		msg, ok := Message(tc.item)
		if ok != tc.want {
			t.Fatalf("%s: Message ok = %v, want %v (%+v)", tc.name, ok, tc.want, tc.item)
		}
		if tc.item.Kind == proto.KindText {
			if msg.Seq != tc.item.Seq || !msg.At.Equal(tc.item.TS) || msg.Truncated != (tc.item.FullSize > 0) {
				t.Fatalf("%s: metadata mismatch: %+v", tc.name, msg)
			}
		} else if msg.Seq != 0 || !msg.At.IsZero() || msg.Truncated {
			t.Fatalf("%s: non-text item carried metadata: %+v", tc.name, msg)
		}
	}

	// The same injected template is rejected with a random sender name too.
	rapid.Check(t, func(rt *rapid.T) {
		from := randomASCII(rt, "from", rapid.IntRange(1, 8).Draw(rt, "from_len"))
		text := randomASCII(rt, "text", rapid.IntRange(1, 12).Draw(rt, "text_len"))
		it := proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "m", From: from, Text: text}
		if _, ok := Message(it); ok {
			rt.Fatalf("Message accepted a message from %q", from)
		}
	})
}

func TestMessageVoiceAndPastedProperties(t *testing.T) {
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	sawVoice, sawNoHistory, sawQuote, sawCode, sawBoth, sawOwnEmpty := false, false, false, false, false, false
	{
		voiceWith := prompts.RenderVoiceDelegated(prompts.VoiceDelegated{Lang: "en", Task: "do the thing",
			History: []prompts.VoiceLine{{Role: "user", Text: "earlier line"}}})
		msg, ok := Message(proto.Item{Seq: 1, TS: at, Role: "user", Kind: proto.KindText, ClientMsgID: "voice-0", Text: voiceWith})
		if !ok || msg.Via != assistantwire.AssistantMessageViaVoice || msg.Text != "do the thing" || !slices.Equal(msg.Spoken, []string{"earlier line"}) {
			t.Fatalf("voice precheck = %+v ok=%v", msg, ok)
		}
		voiceNo := prompts.RenderVoiceDelegated(prompts.VoiceDelegated{Lang: "en", Task: "do the thing"})
		msg, ok = Message(proto.Item{Seq: 2, TS: at, Role: "user", Kind: proto.KindText, ClientMsgID: "voice-1", Text: voiceNo})
		if !ok || msg.Via != assistantwire.AssistantMessageViaVoice || msg.Text != "do the thing" || len(msg.Spoken) != 0 {
			t.Fatalf("voice precheck without history = %+v ok=%v", msg, ok)
		}
		for _, tc := range []struct {
			text      string
			wantOwn   string
			wantKinds []assistantwire.AssistantPastedKind
		}{
			{"own words\n> quoted words", "own words", []assistantwire.AssistantPastedKind{assistantwire.AssistantPastedQuote}},
			{"```\ncode here\n```", "", []assistantwire.AssistantPastedKind{assistantwire.AssistantPastedCode}},
			{"own words\n> quoted words\n```\ncode here\n```", "own words", []assistantwire.AssistantPastedKind{assistantwire.AssistantPastedCode, assistantwire.AssistantPastedQuote}},
		} {
			msg, ok = Message(proto.Item{Seq: 3, TS: at, Role: "user", Kind: proto.KindText, ClientMsgID: "msg-0", Text: tc.text})
			if !ok || msg.OwnText != tc.wantOwn || !slices.Equal(msg.Pasted, tc.wantKinds) {
				t.Fatalf("pasted precheck %q = %+v ok=%v", tc.text, msg, ok)
			}
		}
		sawVoice, sawNoHistory, sawQuote, sawCode, sawBoth, sawOwnEmpty = true, true, true, true, true, true
	}
	rapid.Check(t, func(rt *rapid.T) {
		task := strings.TrimSpace("task " + randomASCII(rt, "task", rapid.IntRange(1, 12).Draw(rt, "task_len")))
		lang := rapid.SampledFrom([]string{"en", "ja", "zh-Hans"}).Draw(rt, "lang")
		historyLen := rapid.IntRange(0, 3).Draw(rt, "history_len")
		var history []prompts.VoiceLine
		var spoken []string
		for i := range historyLen {
			line := strings.TrimSpace("said " + randomASCII(rt, fmt.Sprintf("line_%d", i), rapid.IntRange(1, 10).Draw(rt, fmt.Sprintf("line_len_%d", i))))
			history = append(history, prompts.VoiceLine{Role: "user", Text: line})
			spoken = append(spoken, line)
		}
		voiceText := prompts.RenderVoiceDelegated(prompts.VoiceDelegated{Lang: lang, Task: task, History: history})
		it := proto.Item{Seq: 1, TS: at, Role: "user", Kind: proto.KindText, ClientMsgID: "voice-1", Text: voiceText}
		msg, ok := Message(it)
		if !ok || msg.Role != "user" || msg.Via != assistantwire.AssistantMessageViaVoice || msg.Text != task || !slices.Equal(msg.Spoken, spoken) {
			rt.Fatalf("voice lang %q history %d: ok=%v msg=%+v want task %q spoken %v", lang, historyLen, ok, msg, task, spoken)
		}
		if historyLen == 0 {
			sawNoHistory = true
		} else {
			sawVoice = true
		}

		own := "please see " + randomASCII(rt, "own", rapid.IntRange(1, 10).Draw(rt, "own_len"))
		codeBody := "code " + strings.TrimSpace(randomASCII(rt, "code", rapid.IntRange(1, 10).Draw(rt, "code_len")))
		pastedKind := rapid.IntRange(0, 2).Draw(rt, "pasted_kind")
		var text, wantOwn string
		var wantKinds []assistantwire.AssistantPastedKind
		own = strings.TrimSpace(own)
		quoted := "> quoted " + strings.TrimSpace(randomASCII(rt, "quoted", rapid.IntRange(1, 10).Draw(rt, "quoted_len")))
		switch pastedKind {
		case 0:
			text = own + "\n" + quoted
			wantOwn = own
			wantKinds = []assistantwire.AssistantPastedKind{assistantwire.AssistantPastedQuote}
			sawQuote = true
		case 1:
			text = "```\n" + codeBody + "\n```"
			wantOwn = ""
			wantKinds = []assistantwire.AssistantPastedKind{assistantwire.AssistantPastedCode}
			sawCode = true
		default:
			text = own + "\n" + quoted + "\n```\n" + codeBody + "\n```"
			wantOwn = own
			wantKinds = []assistantwire.AssistantPastedKind{assistantwire.AssistantPastedCode, assistantwire.AssistantPastedQuote}
			sawBoth = true
		}
		msg, ok = Message(proto.Item{Seq: 2, TS: at, Role: "user", Kind: proto.KindText, ClientMsgID: "msg-2", Text: text})
		if !ok || msg.Role != "user" || msg.Text != strings.TrimSpace(text) || msg.OwnText != wantOwn || !slices.Equal(msg.Pasted, wantKinds) {
			rt.Fatalf("pasted kind %d: ok=%v msg=%+v want text %q own %q kinds %v", pastedKind, ok, msg, strings.TrimSpace(text), wantOwn, wantKinds)
		}
		if wantOwn == "" {
			sawOwnEmpty = true
		}
	})
	if !sawVoice || !sawNoHistory || !sawQuote || !sawCode || !sawBoth || !sawOwnEmpty {
		t.Fatalf("coverage missing: voice=%v noHistory=%v quote=%v code=%v both=%v ownEmpty=%v",
			sawVoice, sawNoHistory, sawQuote, sawCode, sawBoth, sawOwnEmpty)
	}
}
