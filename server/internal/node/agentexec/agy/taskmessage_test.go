package agy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// Two agy conversations: the one whose messages are read, and another.
const (
	testConversation  = "11111111-2222-4333-8444-555555555555"
	otherConversation = "22222222-3333-4444-8555-666666666666"
)

// readTaskMessageNote is ReadTaskMessage as one value the cases compare.
func readTaskMessageNote(path, conversation string) (struct {
	task    string
	restart time.Time
}, bool) {
	task, restart, ok := ReadTaskMessage(path, conversation)
	return struct {
		task    string
		restart time.Time
	}{task, restart}, ok
}

// A message file is read from its first bytes: a task's end from its sender and its first words, a restart notice
// with its time; anything else says nothing.
func TestReadTaskMessage(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ended := write("e.json", `{"id":"e", "recipient":"`+testConversation+`", "sender":"`+testConversation+`/task-52", "priority":"MESSAGE_PRIORITY_HIGH", "content":"Task id \"`+testConversation+`/task-52\" finished with result:\nCommand exited with code 0.`+strings.Repeat("x", 8<<10)+`"}`)
	if m, ok := readTaskMessageNote(ended, testConversation); !ok || m.task != "task-52" || !m.restart.IsZero() {
		t.Fatalf("end: %+v ok=%v", m, ok)
	}
	canceled := write("c1.json", `{"id":"c1", "recipient":"`+testConversation+`", "sender":"`+testConversation+`/task-53", "priority":"MESSAGE_PRIORITY_HIGH", "content":"Task id \"`+testConversation+`/task-53\" was canceled with result:\nTool execution was canceled\n"}`)
	if m, ok := readTaskMessageNote(canceled, testConversation); !ok || m.task != "task-53" || !m.restart.IsZero() {
		t.Fatalf("canceled: %+v ok=%v", m, ok)
	}
	cancelled := write("c2.json", `{"id":"c2", "recipient":"`+testConversation+`", "sender":"`+testConversation+`/task-54", "priority":"MESSAGE_PRIORITY_HIGH", "content":"Task id \"`+testConversation+`/task-54\" was cancelled with result:\nTool execution was cancelled\n"}`)
	if m, ok := readTaskMessageNote(cancelled, testConversation); !ok || m.task != "task-54" || !m.restart.IsZero() {
		t.Fatalf("cancelled: %+v ok=%v", m, ok)
	}
	for i, how := range []string{"failed", "was killed", "was stopped"} {
		task := fmt.Sprintf("task-%d", 60+i)
		p := write(task+".json", `{"id":"x", "recipient":"`+testConversation+`", "sender":"`+testConversation+`/`+task+`", "content":"Task id \"`+testConversation+`/`+task+`\" `+how+` with result:\nCommand exited with code 1."}`)
		if m, ok := readTaskMessageNote(p, testConversation); !ok || m.task != task {
			t.Fatalf("%s: %+v ok=%v", how, m, ok)
		}
	}
	restart := write("r.json", `{"id":"r", "recipient":"`+testConversation+`", "sender":"system", "timestamp":"2026-11-24T06:15:30.537038Z", "content":"[Notice] All your subagents and background tasks have been stopped due to server restart."}`)
	if m, ok := readTaskMessageNote(restart, testConversation); !ok || m.task != "" || !m.restart.Equal(time.Date(2026, 11, 24, 6, 15, 30, 537038000, time.UTC)) {
		t.Fatalf("restart: %+v ok=%v", m, ok)
	}
	user := write("u.json", `{"id":"u", "recipient":"`+testConversation+`", "sender":"user", "content":"Task id is what?"}`)
	other := write("o.json", `{"id":"o", "recipient":"`+testConversation+`", "sender":"`+otherConversation+`/task-1", "content":"Task id \"x\" finished"}`)
	otherCanceled := write("oc.json", `{"id":"oc", "recipient":"`+testConversation+`", "sender":"`+otherConversation+`/task-2", "content":"Task id \"x\" was canceled with result:\nTool execution was canceled"}`)
	stillRunning := write("s.json", `{"id":"s", "recipient":"`+testConversation+`", "sender":"`+testConversation+`/task-55", "content":"Task id \"`+testConversation+`/task-55\" is still running:\nprevious step was canceled"}`)
	for _, p := range []string{user, other, otherCanceled, stillRunning} {
		if m, ok := readTaskMessageNote(p, testConversation); !ok || m.task != "" || !m.restart.IsZero() {
			t.Fatalf("%s: %+v ok=%v", p, m, ok)
		}
	}
	empty := write("empty.json", "")
	truncated := write("trunc.json", `{"id":"t","sender":"user"`)
	for _, p := range []string{empty, truncated, filepath.Join(dir, "missing.json")} {
		if _, ok := readTaskMessageNote(p, testConversation); ok {
			t.Fatalf("%s: expected ok=false", p)
		}
	}
}

func TestReadTaskMessageHandlesFormattingNestedObjectsAndUnicodeEscapes(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// Pretty-printed JSON with spaces before ':' and newlines/tabs after ':'.
	prettyTask := write("pretty.json", "{\n  \"id\" : \"p1\",\n  \"sender\" :\n\t\""+testConversation+"/task-71\",\n  \"content\" :\n  \"Task id \\\""+testConversation+"/task-71\\\" finished with result:\\nOK\"\n}")
	if m, ok := readTaskMessageNote(prettyTask, testConversation); !ok || m.task != "task-71" || !m.restart.IsZero() {
		t.Fatalf("pretty task: %+v ok=%v", m, ok)
	}

	// Preceding nested object and array elements with decoy sender/timestamp/content keys.
	nestedRestart := write("nested.json", `{"meta":{"sender":"user","timestamp":"not-a-time","content":"ignore"},"items":[{"sender":"decoy","content":"none"}],"sender":"system","timestamp":"2026-11-24T06:15:30.537038Z","content":"[Notice] All your subagents and background tasks have been stopped due to server restart."}`)
	wantRestart := time.Date(2026, 11, 24, 6, 15, 30, 537038000, time.UTC)
	if m, ok := readTaskMessageNote(nestedRestart, testConversation); !ok || m.task != "" || !m.restart.Equal(wantRestart) {
		t.Fatalf("nested restart: %+v ok=%v, want %v", m, ok, wantRestart)
	}

	// Standard \u002f ('/') and \u000a ('\n') JSON escapes in sender and content.
	unicodeEscaped := write("unicode.json", `{"sender":"`+testConversation+`\u002ftask-72","content":"Task id \"`+testConversation+`\u002ftask-72\" finished\u000aLine 2"}`)
	if m, ok := readTaskMessageNote(unicodeEscaped, testConversation); !ok || m.task != "task-72" || !m.restart.IsZero() {
		t.Fatalf("unicode escaped task: %+v ok=%v", m, ok)
	}
}

func TestRapidReadTaskMessageMatchesStdJSON(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		conv := testConversation
		taskNum := rapid.IntRange(1, 999).Draw(rt, "taskNum")
		taskName := fmt.Sprintf("task-%d", taskNum)
		kind := rapid.IntRange(0, 3).Draw(rt, "kind")

		var sender, content, ts string
		var wantTask string
		var wantRestart time.Time
		switch kind {
		case 0: // task ended
			sender = conv + "/" + taskName
			how := rapid.SampledFrom([]string{"finished", "failed", "was canceled", "was cancelled", "was killed", "was stopped"}).Draw(rt, "how")
			tail := rapid.StringMatching(`[a-z0-9 \t\\"/\n]{0,40}`).Draw(rt, "tail")
			content = fmt.Sprintf("Task id %q %s with result:\n%s", sender, how, tail)
			wantTask = taskName
		case 1: // server restart
			sender = "system"
			ts = "2026-11-24T06:15:30.537038Z"
			content = "[Notice] All your subagents and background tasks have been stopped due to server restart."
			wantRestart = time.Date(2026, 11, 24, 6, 15, 30, 537038000, time.UTC)
		case 2: // unrelated user message
			sender = "user"
			content = rapid.String().Draw(rt, "userContent")
		case 3: // task ended with >4KiB content (exercises prefix truncation)
			sender = conv + "/" + taskName
			padChar := rapid.SampledFrom([]string{"a", "\\", "\"", "\n", "😀"}).Draw(rt, "pad")
			content = fmt.Sprintf("Task id %q finished with result:\n", sender) + strings.Repeat(padChar, 5<<10)
			wantTask = taskName
		}

		// Build object with nested decoys before real top-level fields.
		decoy := map[string]any{
			"sender":    "decoy-sender",
			"timestamp": "invalid-timestamp",
			"content":   "decoy content",
			"nested":    []any{map[string]any{"sender": "inner", "content": "inner"}},
		}
		var raw []byte
		var err error
		if rapid.Bool().Draw(rt, "indent") {
			raw, err = json.MarshalIndent(struct {
				Meta      map[string]any `json:"meta"`
				Count     int            `json:"count"`
				Flag      bool           `json:"flag"`
				Sender    string         `json:"sender"`
				Timestamp string         `json:"timestamp,omitempty"`
				Content   string         `json:"content"`
			}{
				Meta:      decoy,
				Count:     rapid.IntRange(-10, 100).Draw(rt, "count"),
				Flag:      rapid.Bool().Draw(rt, "flag"),
				Sender:    sender,
				Timestamp: ts,
				Content:   content,
			}, "", rapid.SampledFrom([]string{"  ", "\t"}).Draw(rt, "ws"))
		} else {
			raw, err = json.Marshal(struct {
				Meta      map[string]any `json:"meta"`
				Sender    string         `json:"sender"`
				Timestamp string         `json:"timestamp,omitempty"`
				Content   string         `json:"content"`
			}{
				Meta:      decoy,
				Sender:    sender,
				Timestamp: ts,
				Content:   content,
			})
		}
		if err != nil {
			rt.Fatal(err)
		}
		if !utf8.Valid(raw) {
			return
		}

		p := filepath.Join(t.TempDir(), "msg.json")
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			rt.Fatal(err)
		}
		gotTask, gotRestart, ok := ReadTaskMessage(p, conv)
		if !ok {
			rt.Fatalf("ReadTaskMessage returned ok=false on valid json len=%d", len(raw))
		}
		if gotTask != wantTask || !gotRestart.Equal(wantRestart) {
			rt.Fatalf("ReadTaskMessage = (%q, %v), want (%q, %v)", gotTask, gotRestart, wantTask, wantRestart)
		}
	})
}

func TestRapidParseTaskMessageFieldsTruncationAndEscapes(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		valGen := rapid.StringMatching(`[A-Za-z0-9\n\t\r\\/"{}\[\]😀中]{0,30}`)
		sender := valGen.Draw(rt, "sender")
		ts := valGen.Draw(rt, "ts")
		content := valGen.Draw(rt, "content")

		// Explicitly exercise \uXXXX and UTF-16 surrogate escapes as well as raw json.Marshal output.
		useSurrogate := rapid.Bool().Draw(rt, "surrogate")
		var raw []byte
		if useSurrogate {
			raw = []byte(`{"meta":{"sender":"decoy","content":"decoy","braces":"{}[]"},"sender":"a\u002fb\uD83D\uDE00","timestamp":"t\u003a1","content":"hi\uD83D\uDE00\b\f\n\t\"\\end"}`)
			sender, ts, content = "a/b😀", "t:1", "hi😀\b\f\n\t\"\\end"
		} else {
			doc := struct {
				Meta      map[string]any `json:"meta"`
				Sender    string         `json:"sender"`
				Timestamp string         `json:"timestamp"`
				Content   string         `json:"content"`
			}{
				Meta:      map[string]any{"sender": "decoy", "nested": []any{map[string]any{"timestamp": "decoy"}}},
				Sender:    sender,
				Timestamp: ts,
				Content:   content,
			}
			var err error
			raw, err = json.Marshal(doc)
			if err != nil {
				rt.Fatal(err)
			}
		}

		// Full document must match encoding/json exactly.
		got := parseTaskMessageFields(raw)
		if got.sender != sender || got.timestamp != ts || got.content != content {
			rt.Fatalf("full parseTaskMessageFields = %+v, want sender=%q ts=%q content=%q", got, sender, ts, content)
		}

		// Arbitrary prefix cut must never panic, must keep valid UTF-8, and any
		// decoded content must remain a prefix of the full content.
		cut := rapid.IntRange(0, len(raw)).Draw(rt, "cut")
		partial := parseTaskMessageFields(raw[:cut])
		if !utf8.ValidString(partial.sender) || !utf8.ValidString(partial.timestamp) || !utf8.ValidString(partial.content) {
			rt.Fatalf("cut=%d produced invalid UTF-8: %+v", cut, partial)
		}
		if partial.sender != "" && !strings.HasPrefix(sender, partial.sender) {
			rt.Fatalf("cut=%d partial sender %q is not a prefix of %q", cut, partial.sender, sender)
		}
		if partial.timestamp != "" && !strings.HasPrefix(ts, partial.timestamp) {
			rt.Fatalf("cut=%d partial timestamp %q is not a prefix of %q", cut, partial.timestamp, ts)
		}
		if partial.content != "" && !strings.HasPrefix(content, partial.content) {
			rt.Fatalf("cut=%d partial content %q is not a prefix of %q", cut, partial.content, content)
		}
	})
}

func TestParseTaskMessageFieldsAllSurrogatePrefixCuts(t *testing.T) {
	raw := []byte(`{"sender":"a\u002fb\uD83D\uDE00","timestamp":"t\u003a1","content":"hi\uD83D\uDE00\b\f\n\t\"\\end"}`)
	wantSender, wantTS, wantContent := "a/b😀", "t:1", "hi😀\b\f\n\t\"\\end"

	for cut := 0; cut <= len(raw); cut++ {
		got := parseTaskMessageFields(raw[:cut])
		if !utf8.ValidString(got.sender) || !utf8.ValidString(got.timestamp) || !utf8.ValidString(got.content) {
			t.Fatalf("cut=%d invalid UTF-8: %+v", cut, got)
		}
		if !strings.HasPrefix(wantSender, got.sender) {
			t.Fatalf("cut=%d sender %q is not a prefix of %q", cut, got.sender, wantSender)
		}
		if !strings.HasPrefix(wantTS, got.timestamp) {
			t.Fatalf("cut=%d timestamp %q is not a prefix of %q", cut, got.timestamp, wantTS)
		}
		if !strings.HasPrefix(wantContent, got.content) {
			t.Fatalf("cut=%d content %q is not a prefix of %q", cut, got.content, wantContent)
		}
	}

	// Lone surrogates in a complete string still decode to U+FFFD like encoding/json.
	lone := parseTaskMessageFields([]byte(`{"sender":"hi\uD83D","content":"lo\uDE00end"}`))
	if lone.sender != "hi\uFFFD" || lone.content != "lo\uFFFDend" {
		t.Fatalf("lone surrogates = %+v, want hi\\uFFFD and lo\\uFFFDend", lone)
	}
}
