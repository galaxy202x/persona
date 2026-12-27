package modelpool

import (
	"strings"
	"testing"
)

func TestClaudeResultOfACheck(t *testing.T) {
	ok := "banner from zshrc\n" + `{"type":"result","subtype":"success","is_error":false,"duration_ms":2310,"result":"ok",` +
		`"modelUsage":{"vendor/model-a":{"inputTokens":12},"m":{"inputTokens":3}}}`
	r, found := ParseClaudeResult(ok)
	if !found || r.IsError() || r.Result() != "ok" || r.Millis() != 2310 || r.Model() != "vendor/model-a" {
		t.Fatalf("%+v %v", r, found)
	}
	bad := `{"type":"result","subtype":"success","is_error":true,"result":"API Error: 401 invalid API key","duration_ms":800}`
	if r, found := ParseClaudeResult(bad); !found || !r.IsError() || !strings.Contains(r.Result(), "401") {
		t.Fatalf("%+v %v", r, found)
	}
	if _, found := ParseClaudeResult("zsh: command not found: cc_nope"); found {
		t.Fatal("not a result")
	}
	// iTerm's shell integration prints its escape codes (with a "{"-free payload) right before the JSON, no newline.
	marked := "GITSTATUS_LOG_LEVEL=DEBUG\n\x1b]1337;RemoteHost=me@box\x07\x1b]1337;CurrentDir=/Users/me\x07" +
		`{"type":"result","subtype":"success","is_error":false,"duration_ms":3696,"result":"ok","modelUsage":{"m":{}}}`
	if r, found := ParseClaudeResult(marked); !found || r.IsError() || r.Result() != "ok" {
		t.Fatalf("behind escape codes: %+v %v", r, found)
	}
	if _, found := ParseClaudeResult(`progress {"step":1}`); found {
		t.Fatal("a JSON object that is no result")
	}
}

// A check's JSON result line can carry shell-integration escapes around it (claudeResult reads the last JSON object).
func TestClaudeResultIgnoresEscapes(t *testing.T) {
	out := "some banner\n\x1b]1337;RemoteHost=dev@workstation\x07" +
		"{\"result\":\"hello\",\"is_error\":false,\"duration_ms\":12}\x1b[0m\n"
	r, ok := ParseClaudeResult(out)
	if !ok || r.Result() != "hello" || r.IsError() || r.Millis() != 12 {
		t.Fatalf("claudeResult = %+v, ok=%v", r, ok)
	}
}

// With Claude Code's verbose setting on, `--output-format json` prints one array of every event instead of the result
// object (#24079).
func TestClaudeResultOfAVerboseArray(t *testing.T) {
	resultOK := `{"type":"result","subtype":"success","is_error":false,"duration_ms":5502,"result":"ok",` +
		`"modelUsage":{"vendor/model-a":{"inputTokens":12},"m":{"inputTokens":3}},"usage":{"input_tokens":12,"output_tokens":4}}`
	init := `{"type":"system","subtype":"init","session_id":"s-1","model":"vendor/model-a"}`
	assistant := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}`
	rate := `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}}`
	array := func(events ...string) string { return "[" + strings.Join(events, ",") + "]" }

	for name, out := range map[string]string{
		"plain":         array(init, assistant, rate, resultOK),
		"two assistant": array(init, assistant, assistant, rate, resultOK),
		"banner":        "banner from zshrc\n" + array(init, assistant, rate, resultOK) + "\n",
		"escapes": "GITSTATUS_LOG_LEVEL=DEBUG\n\x1b]1337;RemoteHost=me@box\x07\x1b]1337;CurrentDir=/home/me\x07" +
			array(init, assistant, rate, resultOK) + "\x1b[0m\n",
		"banner on the line":                   "last login today " + array(init, assistant, resultOK),
		"spaced array":                         "[ " + init + ", " + resultOK + " ]",
		"banner with bracket and spaced array": "[info] [ \t" + init + ", " + resultOK + " ]",
	} {
		r, found := ParseClaudeResult(out)
		if !found || r.IsError() || r.Result() != "ok" || r.Subtype() != "success" || r.Millis() != 5502 || r.Model() != "vendor/model-a" || r.Usage().InputTokens != 12 {
			t.Errorf("%s: %+v %v", name, r, found)
		}
	}

	// The last result element is the answer; an error result is an error by the same rules as the single object.
	failed := `{"type":"result","subtype":"success","is_error":true,"result":"API Error: 401 invalid API key","duration_ms":800}`
	if r, found := ParseClaudeResult(array(init, assistant, failed)); !found || !r.IsError() || !strings.Contains(r.Result(), "401") {
		t.Errorf("is_error: %+v %v", r, found)
	}
	maxTurns := `{"type":"result","subtype":"error_max_turns","is_error":false,"duration_ms":900}`
	if r, found := ParseClaudeResult(array(init, assistant, maxTurns)); !found || !r.IsError() || r.Subtype() != "error_max_turns" || !r.Bare() {
		t.Errorf("subtype: %+v %v", r, found)
	}
	if r, found := ParseClaudeResult(array(init, resultOK, failed)); !found || !r.IsError() {
		t.Errorf("last result wins: %+v %v", r, found)
	}

	// No result element, or no array at all: not an answer.
	if _, found := ParseClaudeResult(array(init, assistant, rate)); found {
		t.Error("an array without a result element")
	}
	if _, found := ParseClaudeResult(`[{"type":"result","subtype":"success","result":"ok"`); found {
		t.Error("a truncated array")
	}
	if _, found := ParseClaudeResult(`progress [{"step":1}]`); found {
		t.Error("an array that is no event list")
	}
}
