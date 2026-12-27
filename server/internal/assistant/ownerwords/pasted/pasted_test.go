package pasted

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

// Every rule with invented messages: what the owner wrote stays, what looks pasted goes and is named; a message with
// nothing pasted comes back as it is (#28296).
func TestSplit(t *testing.T) {
	const (
		code    = assistantwire.AssistantPastedCode
		quote   = assistantwire.AssistantPastedQuote
		log     = assistantwire.AssistantPastedLog
		forward = assistantwire.AssistantPastedForward
	)
	for _, c := range []struct {
		name, text, own string
		kinds           []assistantwire.AssistantPastedKind
	}{
		{"plain words", "Keep the reply short, please.\nAnd no tables.", "Keep the reply short, please.\nAnd no tables.", nil},
		{"one line that looks like a log", "ERROR: that is what the page said when I opened it", "ERROR: that is what the page said when I opened it", nil},
		{"a fenced block", "Why does this fail?\n```go\nfunc main() {\n\tpanic(1)\n}\n```\nIt worked yesterday.", "Why does this fail?\nIt worked yesterday.", []assistantwire.AssistantPastedKind{code}},
		{"an unclosed fence runs to the end", "Look:\n~~~\nselect 1;\nselect 2;", "Look:", []assistantwire.AssistantPastedKind{code}},
		{"inline backticks are no fence", "Run ```make test``` before you push.", "Run ```make test``` before you push.", nil},
		{"a quoted reply", "> Can we move the meeting to Friday?\n> It clashes with the review.\nFriday works for me.", "Friday works for me.", []assistantwire.AssistantPastedKind{quote}},
		{"a log run", "The deploy broke:\n2026-11-20 08:00:01 INFO starting server\n2026-11-20 08:00:02 ERROR bind: address already in use\nCan you look?", "The deploy broke:\nCan you look?", []assistantwire.AssistantPastedKind{log}},
		{"a Go panic with frames", "panic: runtime error: index out of range\n\ngoroutine 1 [running]:\nmain.main()\n\t/home/u/app/main.go:12 +0x1d\nfix it", "fix it", []assistantwire.AssistantPastedKind{log}},
		{"a Python traceback", "what is this\nTraceback (most recent call last):\n  File \"app.py\", line 3, in <module>\n    run()\nValueError: bad input", "what is this\nValueError: bad input", []assistantwire.AssistantPastedKind{log}},
		{"a forwarded mail", "FYI, see below.\n---------- Forwarded message ---------\nFrom: someone@example.com\nSubject: Invoice\n\nPlease pay by Monday.", "FYI, see below.", []assistantwire.AssistantPastedKind{forward}},
		{"everything pasted", "```\nrm -rf build\n```", "", []assistantwire.AssistantPastedKind{code}},
		{"several kinds, in their order", "> earlier\n```\nx\n```\nok", "ok", []assistantwire.AssistantPastedKind{code, quote}},
	} {
		own, kinds := Split(c.text)
		if own != c.own || !slices.Equal(kinds, c.kinds) {
			t.Errorf("%s: got %q %v, want %q %v", c.name, own, kinds, c.own, c.kinds)
		}
	}
}

func TestSplitFencedCodeCRLFAndNestedFences(t *testing.T) {
	const code = assistantwire.AssistantPastedCode

	cases := []struct {
		name      string
		text      string
		wantOwn   string
		wantKinds []assistantwire.AssistantPastedKind
	}{
		{
			name:      "CRLF fenced code block closes cleanly and preserves trailing owner words",
			text:      "Why does this fail?\r\n```go\r\nfmt.Println(1)\r\n```\r\nPlease fix this.",
			wantOwn:   "Why does this fail?\nPlease fix this.",
			wantKinds: []assistantwire.AssistantPastedKind{code},
		},
		{
			name:      "4-backtick outer fence does not close on nested 3-backtick fence",
			text:      "Review this snippet:\n````markdown\n```go\nfmt.Println(1)\n```\nstill inside outer fence\n````\nKeep the API simple.",
			wantOwn:   "Review this snippet:\nKeep the API simple.",
			wantKinds: []assistantwire.AssistantPastedKind{code},
		},
		{
			name:      "4-tilde outer fence does not close on nested 3-tilde fence",
			text:      "Check:\n~~~~\n~~~\nnested\n~~~\n~~~~\nDone.",
			wantOwn:   "Check:\nDone.",
			wantKinds: []assistantwire.AssistantPastedKind{code},
		},
		{
			name:      "closing fence longer than opening fence closes cleanly",
			text:      "Before\n```\ncode\n`````\nAfter",
			wantOwn:   "Before\nAfter",
			wantKinds: []assistantwire.AssistantPastedKind{code},
		},
		{
			name:      "spaced fence characters inside code block do not prematurely close fence",
			text:      "See:\n```\n``` ```\nstill code\n```\nAfter",
			wantOwn:   "See:\nAfter",
			wantKinds: []assistantwire.AssistantPastedKind{code},
		},
		{
			name:      "spaced tildes inside tilde fence do not prematurely close fence",
			text:      "See:\n~~~\n~~~ ~~~\nstill code\n~~~\nAfter",
			wantOwn:   "See:\nAfter",
			wantKinds: []assistantwire.AssistantPastedKind{code},
		},
		{
			name:      "indented closing fence with 4 spaces stays inside code block",
			text:      "See:\n```\n    ```\nstill code\n```\nAfter",
			wantOwn:   "See:\nAfter",
			wantKinds: []assistantwire.AssistantPastedKind{code},
		},
		{
			name:      "CRLF plain text without pasted content stays untouched",
			text:      "Line one.\r\nLine two.",
			wantOwn:   "Line one.\r\nLine two.",
			wantKinds: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			own, kinds := Split(tc.text)
			if own != tc.wantOwn || !slices.Equal(kinds, tc.wantKinds) {
				t.Fatalf("Split(%q) = (%q, %v), want (%q, %v)", tc.text, own, kinds, tc.wantOwn, tc.wantKinds)
			}
		})
	}
}

func TestRapidSplitOuterFenceHidesNestedShorterFences(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ch := rapid.SampledFrom([]string{"`", "~"}).Draw(rt, "ch")
		openLen := rapid.IntRange(4, 6).Draw(rt, "open_len")
		innerLen := rapid.IntRange(3, openLen-1).Draw(rt, "inner_len")
		closeLen := rapid.IntRange(openLen, openLen+2).Draw(rt, "close_len")
		nl := rapid.SampledFrom([]string{"\n", "\r\n"}).Draw(rt, "nl")

		outerOpen := strings.Repeat(ch, openLen) + "md"
		innerFence := strings.Repeat(ch, innerLen)
		outerClose := strings.Repeat(ch, closeLen)

		msg := strings.Join([]string{
			"Owner intro.",
			outerOpen,
			innerFence,
			"leaked inner body",
			innerFence,
			"still pasted code",
			outerClose,
			"Owner closing words.",
		}, nl)

		own, kinds := Split(msg)
		wantOwn := "Owner intro.\nOwner closing words."
		if own != wantOwn || !slices.Equal(kinds, []assistantwire.AssistantPastedKind{assistantwire.AssistantPastedCode}) {
			rt.Fatalf("Split(%q) = (%q, %v), want (%q, [code])", msg, own, kinds, wantOwn)
		}
	})
}
