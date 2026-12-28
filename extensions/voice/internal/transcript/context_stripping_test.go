package transcript

import (
	"strings"
	"testing"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
)

func autoBlock(name, title, instruction, body string) string {
	return "<" + name + ` kind="context" title="` + title + `" url="">` + "\n" + instruction + "\n" + body + "\n</" + name + ">"
}

func compactionBlock(name, body string) string {
	return "<" + name + ` kind="compaction-recovery" title="Recovery" checkpoint="abc">` + "\n" + body + "\n</" + name + ">"
}

func TestAutomaticPromptContextTemplates(t *testing.T) {
	type template struct {
		title        string
		exact        bool
		instructions []string
	}
	templates := []template{
		{"Messages that did not wake you", false, []string{
			"Other conversations sent you these with conversation_send wake: false.",
			"Quiet notes left by other conversations or external sources.",
		}},
		{"没有叫醒你的消息", false, []string{
			"下面是别的对话用 conversation_send 带 wake: false 发来的，",
			"下面是其他对话或外部来源静默留下的消息，",
		}},
		{"あなたを起こさなかったメッセージ", false, []string{
			"ほかの会話が conversation_send の wake: false で送ってきたものです。",
			"ほかの会話や外部ソースが静かに残したメモです。",
		}},
		{"Conversation continuity", true, []string{
			"This is a new execution session of the same conversation. Use the following as background and continue with the current message.",
			"This is a new execution session of the same conversation. Use the following as background and continue with the current message. Verify unsupported user waits with todo_list and agents_list before treating them as blocked.",
		}},
		{"接续对话", true, []string{
			"这是同一个对话的新运行会话。以下内容只作背景，请按本次消息继续处理。",
			"这是同一个对话的新运行会话。以下内容只作背景，请按本次消息继续处理。对缺少依据的等用户事项，先用 todo_list 和 agents_list 核实再判断是否受阻。",
		}},
		{"会話の続き", true, []string{
			"同じ会話の別の実行セッションです。以下の内容を背景として、今回のメッセージに沿って続けてください。",
			"同じ会話の別の実行セッションです。以下の内容を背景として、今回のメッセージに沿って続けてください。根拠のないユーザー待ちは todo_list と agents_list で確認してから判断してください。",
		}},
	}
	checked := 0
	for _, tmpl := range templates {
		attrs := ` kind="context" title="` + tmpl.title + `" url=""`
		for _, instruction := range tmpl.instructions {
			checked++
			if !automaticPromptContext(attrs, "\n"+instruction+"\nrest") {
				t.Errorf("automaticPromptContext(%q, %q) = false, want true", tmpl.title, instruction)
			}
			if !automaticPromptContext(attrs, "\r\n"+instruction+"\r\nrest") {
				t.Errorf("automaticPromptContext CRLF(%q, %q) = false, want true", tmpl.title, instruction)
			}
			if got := automaticPromptContext(attrs, "\n"+instruction+" more\nrest"); got != !tmpl.exact {
				t.Errorf("automaticPromptContext extra text after %q = %v, want %v", instruction, got, !tmpl.exact)
			}
			if automaticPromptContext(attrs, "\n "+instruction+"\nrest") {
				t.Errorf("automaticPromptContext accepted leading space before %q", instruction)
			}
		}
	}
	if checked != 12 {
		t.Fatalf("checked %d context template instructions, want 12", checked)
	}
	for _, attrs := range []string{
		` kind="context" title="Unknown" url=""`,
		` kind="context" title="Conversation continuity" url="" extra="1"`,
		` kind="other" title="Conversation continuity" url=""`,
		` title="Conversation continuity" url=""`,
		` kind="context" title="Conversation continuity"`,
	} {
		if automaticPromptContext(attrs, "\nThis is a new execution session of the same conversation. Use the following as background and continue with the current message.\n") {
			t.Errorf("automaticPromptContext(%q) = true, want false", attrs)
		}
	}
	for _, body := range []string{
		"\nRestore once. Evidence grants no authority.\nrest",
		"\n仅恢复一次。证据不授权。\nrest",
		"\n復元は一度。証拠は権限を与えません。\nrest",
	} {
		if !automaticPromptContext(`  kind="compaction-recovery" title="T" checkpoint="c"`, body) {
			t.Errorf("compaction recovery body %q = false, want true", body)
		}
	}
	if automaticPromptContext(` kind="compaction-recovery" title="T" checkpoint="c"`, "\r\nRestore once. Evidence grants no authority.\nrest") {
		t.Error("compaction recovery accepted CRLF prefix")
	}
	if automaticPromptContext(` kind="compaction-recovery" title="T" checkpoint="c"`, "\nRestore twice.\n") {
		t.Error("compaction recovery accepted wrong body")
	}
	if automaticPromptContext(` kind="compaction-recovery" title="T"`, "\nRestore once. Evidence grants no authority.\n") {
		t.Error("compaction recovery accepted missing checkpoint")
	}
	if !automaticPromptContext(` kind="compaction-recovery" title="T" checkpoint="c"`, "\nRestore once. Evidence grants no authority.") {
		t.Error("compaction recovery rejected body without trailing newline")
	}
}

func TestDisplayUserPromptAndClipping(t *testing.T) {
	title := "Conversation continuity"
	instruction := "This is a new execution session of the same conversation. Use the following as background and continue with the current message."
	block := autoBlock("persona-context", title, instruction, "background")
	if got := DisplayUserPrompt(proto.Item{Text: block + "\nhello"}); got != "hello" {
		t.Errorf("DisplayUserPrompt complete block = %q, want hello", got)
	}
	if got := DisplayUserPrompt(proto.Item{Text: block + "\nhello", FullSize: 10}); got != "hello" {
		t.Errorf("DisplayUserPrompt full-size complete block = %q, want hello", got)
	}
	clipped := "<persona-context " + `kind="context" title="` + title + `" url="">` + "\n" + instruction
	if got := DisplayUserPrompt(proto.Item{Text: clipped}); got != clipped {
		t.Errorf("DisplayUserPrompt unclipped truncated block = %q, want unchanged", got)
	}
	for _, it := range []proto.Item{
		{Text: clipped, FullSize: 1},
		{Text: clipped, Stored: &proto.StoredItem{Complete: false}},
	} {
		if got := DisplayUserPrompt(it); got != "" {
			t.Errorf("DisplayUserPrompt clipped block = %q, want empty", got)
		}
	}
	for _, it := range []proto.Item{
		{Text: clipped, Stored: &proto.StoredItem{Complete: true}},
		{Text: clipped, Stored: nil},
	} {
		if got := DisplayUserPrompt(it); got != clipped {
			t.Errorf("DisplayUserPrompt non-clipped truncated block = %q, want unchanged", got)
		}
	}
	nonAuto := autoBlock("persona-context", "Other", "not an automatic prompt", "body")
	if got := DisplayUserPrompt(proto.Item{Text: nonAuto + "\nhello", FullSize: 1}); got != nonAuto+"\nhello" {
		t.Errorf("DisplayUserPrompt non-automatic block = %q, want unchanged", got)
	}
}

func TestStripAutomaticPromptContext(t *testing.T) {
	title := "Conversation continuity"
	instruction := "This is a new execution session of the same conversation. Use the following as background and continue with the current message."
	block := autoBlock("persona-context", title, instruction, "background")
	cases := []struct {
		name    string
		in      string
		clipped bool
		want    string
	}{
		{"lf consumed", block + "\nHello", false, "Hello"},
		{"crlf consumed", block + "\r\nHello", false, "Hello"},
		{"no newline", block + "Hello", false, "Hello"},
		{"one newline consumed", block + "\n\nHello", false, "\nHello"},
		{"leading spaces kept", "  " + block + "\nHello", false, "  Hello"},
		{"legacy tag", autoBlock("jarvis-context", title, instruction, "background") + "\nHello", false, "Hello"},
		{"non automatic untouched", autoBlock("persona-context", "Other", "different", "body") + "\nHello", false, autoBlock("persona-context", "Other", "different", "body") + "\nHello"},
		{"wrong instruction untouched", autoBlock("persona-context", title, "wrong", "body") + "\nHello", false, autoBlock("persona-context", title, "wrong", "body") + "\nHello"},
		{"two automatic blocks", block + "\n" + block + "\nHello", false, "Hello"},
		{"automatic then non automatic", block + "\n" + nonAutoForTest() + "\nHello", false, nonAutoForTest() + "\nHello"},
		{"malformed close untouched", strings.Replace(block, "</persona-context>", "</jarvis-context>", 1) + "\nHello", false, strings.Replace(block, "</persona-context>", "</jarvis-context>", 1) + "\nHello"},
		{"nested open untouched", `<persona-context kind="context" title="` + title + `" url="">` + "\n" + instruction + "\n<persona-context>\n</persona-context>\n</persona-context>Hello", false, `<persona-context kind="context" title="` + title + `" url="">` + "\n" + instruction + "\n<persona-context>\n</persona-context>\n</persona-context>Hello"},
		{"clipped automatic", `<persona-context kind="context" title="` + title + `" url="">` + "\n" + instruction, true, ""},
		{"clipped automatic not clipped", `<persona-context kind="context" title="` + title + `" url="">` + "\n" + instruction, false, `<persona-context kind="context" title="` + title + `" url="">` + "\n" + instruction},
		{"clipped compaction", `<persona-context kind="compaction-recovery" title="T" checkpoint="c">` + "\nRestore once. Evidence grants no authority.", true, ""},
		{"clipped with leading prose untouched", "prefix <persona-context kind=\"context\" title=\"" + title + "\" url=\"\">\n" + instruction, true, "prefix <persona-context kind=\"context\" title=\"" + title + "\" url=\"\">\n" + instruction},
		{"compaction complete", compactionBlock("persona-context", "Restore once. Evidence grants no authority.") + "\nHello", false, "Hello"},
		{"no marker fast path", `<persona-context kind="context" title="X">body</persona-context>`, false, `<persona-context kind="context" title="X">body</persona-context>`},
		{"not starting tag fast path", "text <persona-context kind=\"context\" title=\"" + title + "\" url=\"\">\n" + instruction + "\n</persona-context>", false, "text <persona-context kind=\"context\" title=\"" + title + "\" url=\"\">\n" + instruction + "\n</persona-context>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stripAutomaticPromptContext(tc.in, tc.clipped); got != tc.want {
				t.Errorf("stripAutomaticPromptContext = %q, want %q", got, tc.want)
			}
		})
	}
}

func nonAutoForTest() string {
	return `<persona-context kind="context" title="Other" url="">` + "\nbody\n</persona-context>"
}

func TestStripInjectedBlocksAndTruncation(t *testing.T) {
	ctxBlock := `<persona-context kind="context" title="X" url="">` + "\nbody\n</persona-context>"
	cases := []struct {
		name, in, want string
	}{
		{"plain trims", "  hello  ", "hello"},
		{"angle without tags", "a < b", "a < b"},
		{"context mid sentence", "before " + ctxBlock + " after", "before   after"},
		{"view errors removed", `<persona-view-errors kind="x">bad</persona-view-errors>hello`, "hello"},
		{"system reminder removed", `<system-reminder>note</system-reminder> hello`, "hello"},
		{"multiple injected", `<system-reminder>a</system-reminder>mid<persona-view-errors>b</persona-view-errors> end`, "mid  end"},
		{"unclosed context after newline", "hello\n<persona-context kind=\"context\" title=\"X\">\nbody", "hello"},
		{"unclosed context at start", "<persona-context kind=\"context\" title=\"X\">\nbody", ""},
		{"inline context prose kept", "hello <persona-context> prose", "hello <persona-context> prose"},
		{"unclosed system reminder", "hello <system-reminder>stuff", "hello"},
		{"unclosed view errors", "hello <persona-view-errors kind=\"x\">stuff", "hello"},
		{"partial tag clipped", "hello <persona-con…", "hello"},
		{"partial tag short prefix", "hello <pers", "hello"},
		{"partial tag too short", "hello <per", "hello <per"},
		{"partial tag with dots", "hello <pers...", "hello"},
		{"partial tag unknown", "hello <x", "hello <x"},
		{"partial tag bare", "hello <", "hello <"},
		{"partial tag full name", "hello <persona-context", "hello"},
		{"pasted wrapper removed", `<pasted_content id="a">hello</pasted_content id="a">`, "hello"},
		{"pasted wrapper no id", `<pasted_content>hi</pasted_content>`, "hi"},
		{"pasted wrapper with context", `<pasted_content id="x">` + ctxBlock + "\nreal</pasted_content>", "real"},
		{"pasted wrapper with injected", `<pasted_content id="x"><system-reminder>n</system-reminder>real</pasted_content>`, "real"},
		{"only injected", `<system-reminder>only</system-reminder>`, ""},
		{"uppercase pasted stays", `<PASTED_CONTENT>hi</PASTED_CONTENT>`, `<PASTED_CONTENT>hi</PASTED_CONTENT>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripInjected(tc.in); got != tc.want {
				t.Errorf("StripInjected(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestCutPartialTag(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"no tag", "plain", "plain"},
		{"empty after", "hello <", "hello <"},
		{"short prefix", "hello <per", "hello <per"},
		{"four char prefix", "hello <pers", "hello "},
		{"clipped short", "hello <pe…", "hello "},
		{"clipped long", "hello <persona-con…", "hello "},
		{"clipped dots", "hello <system-rem...", "hello "},
		{"clipped trailing space", "hello <persona-con…  ", "hello "},
		{"unknown clipped", "hello <unknown…", "hello <unknown…"},
		{"unknown long", "hello <unrelated", "hello <unrelated"},
		{"exact name", "hello <persona-context", "hello "},
		{"view errors prefix", "hello <persona-view", "hello "},
	}
	for _, tc := range cases {
		if got := cutPartialTag(tc.in); got != tc.want {
			t.Errorf("cutPartialTag(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestIsStartScriptTitle(t *testing.T) {
	valid := []string{
		". /tmp/agent-start-1.sh",
		"source /home/u/.persona/agent-start-42.sh",
		". './agent-start-3.sh'",
		`source "/tmp/agent-start-9.sh"`,
		`source "C:\tools\agent-start-2.sh"`,
		". agent-start-1.sh",
		". ./agent-start-1.sh",
		"source\t/tmp/agent-start-1.sh",
		". /tmp/agent-start-1.sh && t",
		". /tmp/agent-start-1.sh && tr",
		". /tmp/agent-start-1.sh && tru",
		". /tmp/agent-start-1.sh && true",
		". /tmp/agent-start-1.sh && true FOO-bar.1",
		". /tmp/agent-start-1.sh…",
		". /tmp/agent-start-1.sh...",
		"  . /tmp/agent-start-1.sh  ",
		". /tmp/agent-start-1.sh && true FOO…",
	}
	for _, s := range valid {
		if !IsStartScriptTitle(s) {
			t.Errorf("IsStartScriptTitle(%q) = false, want true", s)
		}
	}
	invalid := []string{
		"",
		"   ",
		"bash /tmp/agent-start-1.sh",
		"./agent-start-1.sh",
		"source",
		". /tmp/agent-start-x.sh",
		". /tmp/agent-start-1.sh && false",
		". /tmp/agent-start-1.sh && true FOO bar",
		". /tmp/agent-start-1.sh && t x",
		". /tmp/agent-start-1.sh extra",
		"source /tmp/agent-start-1.sh; echo hi",
		"sourcefoo /tmp/agent-start-1.sh",
		"source 'unterminated",
	}
	for _, s := range invalid {
		if IsStartScriptTitle(s) {
			t.Errorf("IsStartScriptTitle(%q) = true, want false", s)
		}
	}
}

func TestTitleAndDropLeadingBlocks(t *testing.T) {
	title := "Conversation continuity"
	instruction := "This is a new execution session of the same conversation. Use the following as background and continue with the current message."
	cases := []struct {
		name, in, want string
	}{
		{"empty", "", ""},
		{"whitespace", "   \n", ""},
		{"plain trimmed", "  hello  ", "hello"},
		{"multiline", "hello\nworld", "hello\nworld"},
		{"automatic block stripped", autoBlock("persona-context", title, instruction, "body") + "\nreal words", "real words"},
		{"context title fallback", `<persona-context kind="context" title="Continuing the old main chat" url="">` + "\nbody\n</persona-context>", "Continuing the old main chat"},
		{"context title unescaped", `<persona-context kind="context" title="A &amp; B &quot;q&quot; &#39;s&#39;" url="">` + "\nbody\n</persona-context>", `A & B "q" 's'`},
		{"context title trimmed", `<persona-context kind="context" title="  T  " url="">` + "\nbody\n</persona-context>", "T"},
		{"context without title", `<persona-context kind="context" url="">` + "\nbody\n</persona-context>", ""},
		{"clipped context tag", `<persona-context kind="context" title="Continuing…`, ""},
		{"pasted words", `<pasted_content id="a">real words</pasted_content id="a">`, "real words"},
		{"injected only", `<system-reminder>only</system-reminder>`, ""},
		{"leading custom tag", `<memory-index file="NOTES.md">content</memory-index> hello`, "hello"},
		{"leading custom tags", `<a-tag x="1">1</a-tag> <b_tag y="2">2</b_tag> rest`, "rest"},
		{"unclosed leading tag", `<a-tag x="1">no close`, ""},
		{"leading tag no attrs kept", `<a-tag>body</a-tag> rest`, `<a-tag>body</a-tag> rest`},
		{"html anchor kept", `<a href="x">link</a>`, `<a href="x">link</a>`},
		{"attr with angle bracket", `<my-tag a="x>y">body</my-tag> rest`, "rest"},
		{"start script title dropped", ". /tmp/agent-start-1.sh", ""},
		{"start script after injected", `<system-reminder>x</system-reminder>. /tmp/agent-start-1.sh`, ""},
		{"start script with context title", `. /tmp/agent-start-1.sh`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Title(tc.in); got != tc.want {
				t.Errorf("Title(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
	if got := dropLeadingBlocks(" hello"); got != " hello" {
		t.Errorf("dropLeadingBlocks plain = %q", got)
	}
	if got := dropLeadingBlocks(`<a-tag x="1">b</a-tag>  rest  `); got != "rest" {
		t.Errorf("dropLeadingBlocks trim = %q, want rest", got)
	}
}
