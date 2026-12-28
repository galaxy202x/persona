package authrelay

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestCommandPrintedRejectsEmbeddedPrefixAndEscapedSuffix(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{name: "redirect query param", text: "https://evil.example/redirect?next=" + relayLink, want: false},
		{name: "proxy path prefix", text: "https://evil.example/proxy/" + relayLink, want: false},
		{name: "chained query param", text: "a=1&next=" + relayLink, want: false},
		{name: "leading question mark param", text: "?next=" + relayLink, want: false},
		{name: "view-source scheme prefix", text: "view-source:" + relayLink, want: false},
		{name: "word glued prefix", text: "foo" + relayLink, want: false},
		{name: "semicolon without OSC8", text: "https://evil.example/a;" + relayLink, want: false},
		{name: "fake OSC8 with embedded ESC", text: "\x1b]8;;https://evil.example\x1b\\foo;" + relayLink, want: false},
		{name: "unicode-escaped query suffix", text: relayLink + `\u003fextra=1`, want: false},
		{name: "unicode-escaped path suffix", text: relayLink + `\u002fextra`, want: false},
		{name: "unicode-escaped equals suffix", text: relayLink + `\u003d1`, want: false},
		{name: "valid logfmt key=value", text: "auth_url=" + relayLink + " expires=300", want: true},
		{name: "valid OSC8 with params", text: "\x1b]8;id=auth1;" + relayLink + "\x1b\\Authorize\x1b]8;;\x1b\\", want: true},
		{name: "valid JSON escaped angle brackets", text: `{"msg":"\u003c` + strings.ReplaceAll(relayLink, "&", `\u0026`) + `\u003e"}`, want: true},
		{name: "valid JSON escaped newline wrapper", text: `{"msg":"Open:\n` + strings.ReplaceAll(relayLink, "&", `\u0026`) + `\n"}`, want: true},
		{name: "embedded first then standalone second", text: "https://evil.example/?next=" + relayLink + "\nOpen " + relayLink, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := commandPrinted(printedBy("Bash", tc.text), relayLink, nil); got != tc.want {
				t.Fatalf("commandPrinted(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

func TestCommandPrintedFailsClosedOnTruncatedOutputAndBlankToolUseID(t *testing.T) {
	t.Run("truncated output fails closed when full fetch fails", func(t *testing.T) {
		truncated := []proto.Item{
			{ID: "u1", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Bash"},
			{ID: "r1", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "Open " + relayLink, FullSize: 9000},
		}
		if commandPrinted(truncated, relayLink, func(string) (string, bool) { return "", false }) {
			t.Fatal("commandPrinted matched truncated text after full item lookup failed")
		}
	})

	t.Run("truncated output fails closed when full callback is nil", func(t *testing.T) {
		truncated := []proto.Item{
			{ID: "u1", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Bash"},
			{ID: "r1", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "Open " + relayLink, FullSize: 9000},
		}
		if commandPrinted(truncated, relayLink, nil) {
			t.Fatal("commandPrinted matched truncated text with nil full callback")
		}
	})

	t.Run("blank tool_use_id cannot match unrelated tool result", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1", Kind: proto.KindToolUse, ToolUseID: "", ToolName: "Bash"},
			{ID: "r1", Kind: proto.KindToolResult, ToolUseID: "", Text: "Open " + relayLink},
		}
		if commandPrinted(items, relayLink, nil) {
			t.Fatal("commandPrinted matched tool result with blank ToolUseID")
		}
	})

	t.Run("Relay leaves truncated fetch error to manual flow", func(t *testing.T) {
		truncated := []proto.Item{
			{ID: "u1", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Bash"},
			{ID: "r1", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "Open " + relayLink, FullSize: 9000},
		}
		c, h, r := newRelay(t, wire.AuthRelayResult{Status: wire.AuthRelayStatusDone}, truncated)
		h.HandleCalls(func(_ context.Context, device, method string, _ any) (any, error) {
			if device == "box" && method == "session.item" {
				return nil, errors.New("item evicted")
			}
			return map[string]any{"items": truncated}, nil
		})
		done, _ := c.Relay(t.Context(), "box", stoppedS1, linkWork())
		if done || len(r.tries()) != 0 {
			t.Fatalf("Relay proceeded despite failed full-item lookup: done=%v tries=%v", done, r.tries())
		}
	})
}

func TestContainsWholeBoundaryProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		prefix := rapid.SampledFrom([]string{
			"https://evil.example/r?next=",
			"https://evil.example/proxy/",
			"http://attacker.invalid/",
			"a=1&u=",
			"?u=",
			"view-source:",
			"prefix",
			"evil.example;",
		}).Draw(t, "embedded_prefix")
		if containsWhole(prefix+relayLink, relayLink) {
			t.Fatalf("containsWhole accepted embedded prefix %q", prefix)
		}

		badEsc := rapid.SampledFrom([]string{`\u002f`, `\u003f`, `\u003d`, `\u0061`, `\/extra`, `\\more`}).Draw(t, "bad_escape")
		if containsWhole(relayLink+badEsc, relayLink) {
			t.Fatalf("containsWhole accepted trailing escape %q", badEsc)
		}

		goodLeft := rapid.SampledFrom([]string{"", " ", "\n", "(", `"`, "'", "<", "[", "\x1b]8;;", "\x1b]8;id=1;", "auth_url="}).Draw(t, "good_left")
		goodRight := rapid.SampledFrom([]string{"", " ", "\n", ")", `"`, "'", ">", "]", "\x1b\\", "\x07", ".", ",", `\n`, `\"`}).Draw(t, "good_right")
		if !containsWhole(goodLeft+relayLink+goodRight, relayLink) {
			t.Fatalf("containsWhole rejected valid boundaries (%q, %q)", goodLeft, goodRight)
		}
	})
}
