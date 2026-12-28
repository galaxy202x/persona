package transcript_test

// Migrated from server/internal/node/agytranscript_test.go and
// agyusage_scale_test.go (#33387, W10-1c2): pure user/assistant text cleaning,
// local file-link normalization and task-pattern gate checks. The rules are
// already exported by compat, node/agentexec/agy/agyfulltext,
// node/agentexec/agy/filelinks and node/agentexec/agy. Assertions are preserved verbatim;
// only root aliases resolve to their exported domain symbols.

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	agy "github.com/nwverse/persona/server/internal/node/agentexec/agy"
	agyfulltext "github.com/nwverse/persona/server/internal/node/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/filelinks"
	transcript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
)

func TestAgyUserText(t *testing.T) {
	if got := compat.CleanAgyUserText("<USER_REQUEST>\nCheckContent of persona-context:///snapshot.txt:\n<persona-context>\nsnap\n</persona-context>\n</USER_REQUEST>"); got != "Check" {
		t.Fatalf("agyUserText() = %q, want %q", got, "Check")
	}
}

// Match the companion's projection using a synthetic native first USER_INPUT record.
func TestAgyUserTextPreservesAttributedQuoteWithLiteralContextTag(t *testing.T) {
	legacy := compat.ContextNames()[0]
	snapshot := "<persona-context>\n- 现在：2026-11-27 12:29\n</persona-context>\n\n"
	for _, quote := range []string{
		"<" + legacy + ` kind="quote" title="Persona" url="" msg="m1">` + "\n正文含 <" + legacy + "> 标签\n</" + legacy + ">\n\n修",
		`<persona-context kind="quote" title="Persona" url="" msg="m1">` + "\n正文含 <persona-context> 标签\n</persona-context>\n\n修",
		`<persona-context kind="quote" title="Persona" url="" msg="m1">` + "\n正文含 &lt;persona-context> 和 &lt;/persona-context>\n</persona-context>\n\n修",
	} {
		if got := compat.CleanAgyUserText(snapshot + quote); got != quote {
			t.Errorf("agyUserText = %q, want %q", got, quote)
		}
	}
}

func TestAgyAssistantTextNormalizesLocalFileLinks(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"unix_file_link", "See [notes.md](file:///work/repo/notes.md).", "See [notes.md](/work/repo/notes.md)."},
		{"line_fragment", "Check [app.go](file:///work/repo/app.go#L10-L20).", "Check [app.go](/work/repo/app.go#L10-L20)."},
		{"localhost", "[doc](file://localhost/work/repo/doc.md)", "[doc](/work/repo/doc.md)"},
		{"uppercase_and_spaces", "[a](FILE:///work/My%20Notes/a.md)", "[a](/work/My%20Notes/a.md)"},
		{"angle_brackets", `[a](<file:///work/My Notes/a.md> "title")`, `[a](</work/My Notes/a.md> "title")`},
		{"balanced_parens", `[p](file:///work/photo(1).png "shot")`, `[p](/work/photo(1).png "shot")`},
		{"image", "![chart](file:///work/repo/chart.png)", "![chart](/work/repo/chart.png)"},
		{"windows_drive", "[win](file:///C:/work/notes.md#L5)", "[win](C:/work/notes.md#L5)"},
		{"windows_encoded_colon", "[win](file:///c%3A/work/notes.md)", "[win](c:/work/notes.md)"},
		{"ref_def", `[ref]: file:///work/repo/notes.txt "Ref"`, `[ref]: /work/repo/notes.txt "Ref"`},
		{"list_continuation", "- item\n    [notes](file:///work/notes.md)", "- item\n    [notes](/work/notes.md)"},
		{"inline_code", "Use `[notes](file:///work/notes.md)` literally.", "Use `[notes](file:///work/notes.md)` literally."},
		{"fenced_code", "```md\n[notes](file:///work/notes.md)\n```\n[live](file:///work/live.md)", "```md\n[notes](file:///work/notes.md)\n```\n[live](/work/live.md)"},
		{"indented_code", "Example:\n\n    [notes](file:///work/notes.md)\n\n[live](file:///work/live.md)", "Example:\n\n    [notes](file:///work/notes.md)\n\n[live](/work/live.md)"},
		{"remote_host", "[r](file://other-host/share/notes.md)", "[r](file://other-host/share/notes.md)"},
		{"unc_double_slash", "[u](file:////server/share/notes.md)", "[u](file:////server/share/notes.md)"},
		{"hub_route", "[api](file:///api/v1/sessions)", "[api](file:///api/v1/sessions)"},
		{"query_string", "[q](file:///work/notes.md?x=1)", "[q](file:///work/notes.md?x=1)"},
		{"nul_byte", "[n](file:///work/notes%00.md)", "[n](file:///work/notes%00.md)"},
		{"relative_file", "[rel](file:notes.md)", "[rel](file:notes.md)"},
		{"escaped_bracket", `text \](file:///work/notes.md)`, `text \](file:///work/notes.md)`},
		{"unclosed_link", "See [notes](file:///work/no", "See [notes](file:///work/no"},
	} {
		if got := agyfulltext.AssistantText(tc.input); got != tc.want {
			t.Errorf("%s: agyAssistantText(%q) = %q, want %q", tc.name, tc.input, got, tc.want)
		}
	}

	fixture := `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"Open [u](file:///work/u.md)"}
{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-01-01T00:00:01Z","thinking":"Check [t](file:///work/t.md)","content":"Opened [notes.md](file:///work/notes.md#L12) and ![img](file:///work/img.png).","tool_calls":[{"name":"view_file","args":{"AbsolutePath":"/work/notes.md"}}]}
{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"[out](file:///work/out.md)"}
`
	steps, _ := transcript.ParseSteps([]byte(fixture), migTranTestID)
	history := transcript.MapHistory(steps, time.Time{}, nil)
	if len(history.Items()) != 5 {
		t.Fatalf("items = %+v", history.Items())
	}
	if history.Items()[0].Text != "Open [u](file:///work/u.md)" {
		t.Errorf("user text = %q", history.Items()[0].Text)
	}
	if history.Items()[1].Text != "Check [t](file:///work/t.md)" {
		t.Errorf("thinking text = %q", history.Items()[1].Text)
	}
	if history.Items()[2].Text != "Opened [notes.md](/work/notes.md#L12) and ![img](/work/img.png)." {
		t.Errorf("assistant text = %q", history.Items()[2].Text)
	}
	if history.Items()[4].Text != "[out](file:///work/out.md)" {
		t.Errorf("tool output = %q", history.Items()[4].Text)
	}
}

func TestAgyAssistantTextStripsSwarmHintParity(t *testing.T) {
	const hint = "Run /swarm board (default shortcut alt+s) to open the live board."
	cases := []struct{ name, input, want string }{
		{"trailing_blank_line", "Started a 5-worker read-only Swarm.\n\n" + hint, "Started a 5-worker read-only Swarm."},
		{"single_newline", "Summary.\n" + hint, "Summary."},
		{"crlf_and_spaces", "Line 1\r\nLine 2\r\n\r\n  \t" + hint + "\t  \r\n\r\n", "Line 1\r\nLine 2"},
		{"whitespace_only_blank_line", "Summary.\n   \n" + hint + "\n", "Summary."},
		{"leading_hint", hint + "\n\nHello world.", "Hello world."},
		{"between_paragraphs_lf", "Para 1.\n\n" + hint + "\n\nPara 2.", "Para 1.\n\nPara 2."},
		{"between_paragraphs_crlf", "Para 1.\r\n\r\n" + hint + "\r\n\r\nPara 2.", "Para 1.\r\n\r\nPara 2."},
		{"between_adjacent_lines", "Para 1.\n" + hint + "\nPara 2.", "Para 1.\nPara 2."},
		{"duplicate_hints_at_end", "Done.\n\n" + hint + "\n\n" + hint + "\n", "Done."},
		{"hint_only_becomes_empty", "  \n  " + hint + "  \r\n", ""},
		{"four_space_indented_hint_stripped", "Done.\n\n    " + hint, "Done."},
		{"tab_indented_hint_stripped", "Done.\n\n\t" + hint + "\t", "Done."},
		{"combined_with_file_link", "See [notes.md](file:///work/notes.md).\n\n" + hint, "See [notes.md](/work/notes.md)."},
		{"backtick_fence_protected", "Example:\n\n```sh\n" + hint + "\n```", "Example:\n\n```sh\n" + hint + "\n```"},
		{"tilde_fence_protected", "Example:\n\n~~~text\n" + hint + "\n~~~", "Example:\n\n~~~text\n" + hint + "\n~~~"},
		{"nested_fence_protected", "````md\n```\n```\n" + hint + "\n````", "````md\n```\n```\n" + hint + "\n````"},
		{"blockquote_fence_protected", "> ```\n> " + hint + "\n> ```", "> ```\n> " + hint + "\n> ```"},
		{"fence_protected_trailing_stripped", "```sh\n" + hint + "\n```\n\n~~~\n" + hint + "\n~~~\n\n" + hint, "```sh\n" + hint + "\n```\n\n~~~\n" + hint + "\n~~~"},
		{"indented_code_continuation_protected", "Example:\n\n    # CLI usage\n    " + hint + "\n\n" + hint, "Example:\n\n    # CLI usage\n    " + hint},
		{"inline_prose_quote_protected", `You can run "` + hint + `" in CLI`, `You can run "` + hint + `" in CLI`},
		{"inline_code_protected", "Use `" + hint + "` in terminal.", "Use `" + hint + "` in terminal."},
		{"blockquote_line_protected", "> " + hint, "> " + hint},
		{"list_item_protected", "- " + hint, "- " + hint},
		{"trailing_text_protected", hint + " (TUI shortcut)", hint + " (TUI shortcut)"},
		{"prefix_text_protected", "Tip: " + hint, "Tip: " + hint},
		{"ordinary_trailing_blanks_preserved", "Hello world.\n\n", "Hello world.\n\n"},
		{"file_link_without_hint_preserves_trailing_blanks", "[notes](file:///work/notes.md)\n\n", "[notes](/work/notes.md)\n\n"},
	}
	for _, tc := range cases {
		if got := agyfulltext.AssistantText(tc.input); got != tc.want {
			t.Errorf("%s: AssistantText(%q) = %q, want %q", tc.name, tc.input, got, tc.want)
		}
	}

	fixture := `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"` + hint + `"}
{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-01-01T00:00:01Z","thinking":"` + hint + `","content":"Workers ready, see [report.md](file:///work/report.md).\n\n` + "```" + `\n` + hint + `\n` + "```" + `\n\n` + hint + `","tool_calls":[{"name":"swarm","args":{"action":"add"}}]}
{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"{\"status\":\"added\",\"open_board\":\"` + hint + `\"}"}
{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-01-01T00:00:03Z","content":"  ` + hint + `  "}
`
	steps, _ := transcript.ParseSteps([]byte(fixture), migTranTestID)
	history := transcript.MapHistory(steps, time.Time{}, nil)
	wantReply := "Workers ready, see [report.md](/work/report.md).\n\n```\n" + hint + "\n```"
	var assistantTexts []string
	for _, it := range history.Items() {
		if it.Role == "assistant" && it.Kind == "text" {
			assistantTexts = append(assistantTexts, it.Text)
		}
	}
	if len(assistantTexts) != 1 || assistantTexts[0] != wantReply {
		t.Fatalf("assistant text items = %q, want single cleaned reply %q", assistantTexts, wantReply)
	}
	if history.Items()[0].Text != hint {
		t.Errorf("user text = %q, want untouched hint", history.Items()[0].Text)
	}
	if history.Items()[1].Text != hint {
		t.Errorf("thinking text = %q, want untouched hint", history.Items()[1].Text)
	}
	if history.Items()[4].Text != `{"status":"added","open_board":"`+hint+`"}` {
		t.Errorf("tool output = %q, want untouched hint", history.Items()[4].Text)
	}

	turn := transcript.SummarizeTurn(steps)
	if !strings.HasPrefix(turn.LastText(), "Workers ready, see [report.md](/work/report.md).") || strings.HasSuffix(turn.LastText(), hint) {
		t.Errorf("SummarizeTurn().LastText() = %q, want prefix %q without trailing hint", turn.LastText(), "Workers ready, see [report.md](/work/report.md).")
	}
}

func TestAgyLocalFileURLToPathParityWithFileLinks(t *testing.T) {
	blocked := []string{
		"file:///foo/../api/v1/sessions",
		"file:///api/./v1/sessions",
		"file:///api//v1/sessions",
		"file:///api/%761/%ZZ",
		"file:///%2f/evil.com",
		"file:///%2f",
		"file:///tmp/a%0ab",
		"file:///tmp/a%1fb",
		"file:///tmp/a%7fb",
		"file:///api/v1",
		"file:///API/V1/sessions",
		"file://localhost/foo/../api/v1/sessions",
	}
	for _, raw := range blocked {
		if got := filelinks.LocalFileURLToPath(raw); got != "" {
			t.Errorf("agyLocalFileURLToPath(%q) = %q, want empty (blocked)", raw, got)
		}
	}

	allowed := []struct {
		raw, want string
	}{
		{"file:///Users/demo/project/main.go", "/Users/demo/project/main.go"},
		{"file:///Users/demo/project/main.go#L10", "/Users/demo/project/main.go#L10"},
		{"file://localhost/Users/demo/file%20name.txt", "/Users/demo/file%20name.txt"},
		{"file:///C:/Users/demo/main.go#L5", "C:/Users/demo/main.go#L5"},
		{"file:///C%3a/Users/demo/main.go", "C:/Users/demo/main.go"},
		{
			"file:///home/demo/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/sid/scratch/a.png#L1",
			"/home/demo/.gemini/antigravity-cli/brain/sid/scratch/a.png#L1",
		},
		{
			"file:///C%3a/Users/demo/.persona/agy-profiles/work-1/home/.gemini/antigravity-cli/brain/sid/a.png",
			"C:/Users/demo/.gemini/antigravity-cli/brain/sid/a.png",
		},
		// Encoded traversal and non-brain profile secrets stay under .persona/agy-profiles so pathguard blocks them.
		{
			"file:///home/demo/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/%2e%2e/antigravity-oauth-token-unified",
			"/home/demo/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/%2e%2e/antigravity-oauth-token-unified",
		},
		{
			"file:///home/demo/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/antigravity-oauth-token-unified",
			"/home/demo/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/antigravity-oauth-token-unified",
		},
	}
	for _, tc := range allowed {
		if got := filelinks.LocalFileURLToPath(tc.raw); got != tc.want {
			t.Errorf("agyLocalFileURLToPath(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	brainRewrites := []struct{ raw, want string }{
		{
			"/home/demo/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/sid/scratch/a.png",
			"/home/demo/.gemini/antigravity-cli/brain/sid/scratch/a.png",
		},
		{
			`C:\Users\demo\.persona\agy-profiles\work_1\home\.gemini\antigravity-cli\brain\sid\a.png`,
			`C:\Users\demo\.gemini\antigravity-cli\brain\sid\a.png`,
		},
		{
			"/home/demo/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/../antigravity-oauth-token-unified",
			"/home/demo/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/../antigravity-oauth-token-unified",
		},
		{
			"/home/demo/.persona/agy-profiles/default/home/.gemini/antigravity-cli/brain/sid/a.png",
			"/home/demo/.persona/agy-profiles/default/home/.gemini/antigravity-cli/brain/sid/a.png",
		},
		{
			"/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/sid/a.png",
			"/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/sid/a.png",
		},
	}
	for _, tc := range brainRewrites {
		if got := filelinks.CanonicalizeManagedBrainPath(tc.raw); got != tc.want {
			t.Errorf("CanonicalizeManagedBrainPath(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

// The literal checks in front of agyTaskEnd and agyTaskMessage never turn a match away.
func TestAgyTaskPatternGates(t *testing.T) {
	for _, content := range []string{
		`Task id "a/task-1" finished`, `task ID "a/task-1" was killed`, `TASK Id "x" failed.`,
		"[Message] timestamp=2026-06-01T10:00:00Z sender=task-1 priority=normal content=done",
		"  \t[Message] timestamp=t sender=system priority=high content=line one\nline two",
		"no match here", `id"x" finished`, "[message] timestamp=t sender=s priority=p content=c",
	} {
		if got, want := agy.TaskEndIn(content), agy.TaskEndRe.FindStringSubmatch(content); !slices.Equal(got, want) {
			t.Errorf("agyTaskEndIn(%q) = %q, want %q", content, got, want)
		}
		if got, want := agy.TaskMessageIn(content), agy.TaskMessageRe.FindStringSubmatch(content); !slices.Equal(got, want) {
			t.Errorf("agyTaskMessageIn(%q) = %q, want %q", content, got, want)
		}
	}
}
