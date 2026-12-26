package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type forwardFoldPage struct {
	Items     []proto.Item `json:"items"`
	HasMore   bool         `json:"has_more"`
	MoreAfter bool         `json:"more_after"`
	History   string       `json:"history"`
	FromSeq   *int         `json:"from_seq"`
	ToSeq     *int         `json:"to_seq"`
}

// end is the seq a reader asks again after: a fold's is its last item's.
func (p forwardFoldPage) end() int {
	if len(p.Items) == 0 {
		return 0
	}
	last := p.Items[len(p.Items)-1]
	if last.Fold != nil {
		return last.Fold.ThroughSeq
	}
	return last.Seq
}

// work counts the page's tool calls and failed results, folded or not.
func (p forwardFoldPage) work() (calls, errs int) {
	for _, it := range p.Items {
		switch {
		case it.Fold != nil:
			calls, errs = calls+it.Fold.Tools, errs+it.Fold.Errors
		case it.Kind == proto.KindToolUse:
			calls++
		case it.Kind == proto.KindToolResult && it.IsError:
			errs++
		}
	}
	return calls, errs
}

func (p forwardFoldPage) kinds() string {
	kinds := make([]string, 0, len(p.Items))
	for _, it := range p.Items {
		kinds = append(kinds, it.Kind)
	}
	return strings.Join(kinds, " ")
}

func (p forwardFoldPage) texts() []string {
	var texts []string
	for _, it := range p.Items {
		if it.Kind == proto.KindText {
			texts = append(texts, it.Text)
		}
	}
	return texts
}

func readFoldPage(t *testing.T, n *Node, params map[string]any) forwardFoldPage {
	t.Helper()
	raw, err := nodeCall(t, n, "session.items", params)
	if err != nil {
		t.Fatal(err)
	}
	var page forwardFoldPage
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	return page
}

func writeFoldTranscript(t *testing.T, path string, lines []string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A forward page (after_seq) with fold_work folds the work it holds whole and keeps the cursor of the raw page. The
// 500th item here is a call whose result is the next page's first: both halves stay, so no call or error is lost.
func TestForwardPagesFoldWorkAcrossTheCap(t *testing.T) {
	n, home := testNode(t)
	const id = "aaaaaaaa-0000-0000-0000-000000000500"
	const calls, failed = 300, 100
	parent := ""
	var lines []string
	add := func(role string, content any) {
		uuid := fmt.Sprintf("l%d", len(lines)+1)
		line := map[string]any{"type": role, "uuid": uuid, "timestamp": "2026-11-12T08:00:00Z",
			"message": map[string]any{"role": role, "content": content}}
		if parent != "" {
			line["parentUuid"] = parent
		}
		b, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		lines, parent = append(lines, string(b)), uuid
	}
	add("user", "run the steps")
	for i := range calls { // seq 2i+2 calls, seq 2i+3 answers
		call := fmt.Sprintf("toolu_%d", i)
		add("assistant", []map[string]any{{"type": "tool_use", "id": call, "name": "Bash", "input": map[string]any{"command": fmt.Sprintf("make step-%d", i)}}})
		add("user", []map[string]any{{"type": "tool_result", "tool_use_id": call, "content": "out", "is_error": i%3 == 0}})
	}
	add("assistant", []map[string]any{{"type": "text", "text": "all steps ran"}})
	dir := filepath.Join(home, ".claude", "projects", "-work")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFoldTranscript(t, filepath.Join(dir, id+".jsonl"), lines)

	var texts []string
	var pages []forwardFoldPage
	gotCalls, gotErrors := 0, 0
	for after := 0; ; {
		raw := readFoldPage(t, n, map[string]any{"session_id": id, "after_seq": after, "lazy_images": true})
		page := readFoldPage(t, n, map[string]any{"session_id": id, "after_seq": after, "lazy_images": true, "fold_work": true})
		for _, it := range raw.Items {
			if it.Fold != nil {
				t.Fatalf("a page read without fold_work was folded: %+v", it)
			}
		}
		if page.end() != raw.end() || page.MoreAfter != raw.MoreAfter || page.HasMore != raw.HasMore ||
			page.History == "" || page.History != raw.History ||
			!reflect.DeepEqual(page.FromSeq, raw.FromSeq) || !reflect.DeepEqual(page.ToSeq, raw.ToSeq) {
			t.Fatalf("after %d the folded page ends elsewhere than the raw one: %d/%v, want %d/%v", after, page.end(), page.MoreAfter, raw.end(), raw.MoreAfter)
		}
		rawCalls, rawErrors := raw.work()
		c, e := page.work()
		if c != rawCalls || e != rawErrors {
			t.Fatalf("after %d: %d calls, %d errors; the raw page has %d, %d", after, c, e, rawCalls, rawErrors)
		}
		gotCalls, gotErrors = gotCalls+c, gotErrors+e
		texts = append(texts, page.texts()...)
		pages = append(pages, page)
		if !page.MoreAfter {
			break
		}
		if page.end() <= after {
			t.Fatalf("the cursor did not move past %d", after)
		}
		after = page.end()
	}
	if len(pages) != 2 || pages[0].kinds() != "text fold tool_use" || pages[1].kinds() != "tool_result fold text" {
		t.Fatalf("pages: %d, first %q, last %q", len(pages), pages[0].kinds(), pages[len(pages)-1].kinds())
	}
	use, result := pages[0].Items[2], pages[1].Items[0]
	if use.Seq != 500 || result.Seq != 501 || use.ToolUseID != result.ToolUseID || !result.IsError {
		t.Fatalf("the cut call: seq %d (%s), its result: seq %d (%s, error %v)", use.Seq, use.ToolUseID, result.Seq, result.ToolUseID, result.IsError)
	}
	if gotCalls != calls || gotErrors != failed {
		t.Fatalf("%d calls, %d errors; want %d, %d", gotCalls, gotErrors, calls, failed)
	}
	if strings.Join(texts, "|") != "run the steps|all steps ran" {
		t.Fatalf("texts %q", texts)
	}
}

// Codex commentary is what the agent said: a forward page keeps all of it, while a page from the end goes on folding
// it into the finished turn's work.
func TestForwardPagesKeepCodexCommentary(t *testing.T) {
	lines := []string{`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"s1","cwd":"/work/project","cli_version":"0.163.0"}}`}
	add := func(item map[string]any) {
		b, err := json.Marshal(map[string]any{"timestamp": "2026-01-01T00:00:01Z", "type": "event_msg",
			"payload": map[string]any{"type": "item_completed", "item": item}})
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(b))
	}
	say := func(id, phase, text string) {
		add(map[string]any{"type": "AgentMessage", "id": id, "phase": phase, "content": []map[string]any{{"type": "Text", "text": text}}})
	}
	run := func(from int) {
		for i := from; i < from+3; i++ {
			add(map[string]any{"type": "CommandExecution", "id": fmt.Sprintf("c%d", i), "command": []string{"/bin/zsh", "-lc", fmt.Sprintf("make step-%d", i)},
				"status": "completed", "aggregated_output": "out", "exit_code": 0})
		}
	}
	add(map[string]any{"type": "UserMessage", "id": "u1", "content": []map[string]any{{"type": "text", "text": "build it"}}})
	say("n1", "commentary", "reading the code")
	run(0)
	say("n2", "commentary", "now the tests")
	run(3)
	say("a1", "final_answer", "built")
	path := filepath.Join(t.TempDir(), "rollout-2026-01-01T00-00-00-s1.jsonl")
	writeFoldTranscript(t, path, lines)
	n := &Node{home: t.TempDir(), paths: map[string]string{}, files: map[string]*transcript.File{"s1": transcript.NewFile(path)},
		agents: map[string]host.Agent{}, state: &stateFile{Sessions: map[string]sessionState{}}}

	forward := readFoldPage(t, n, map[string]any{"session_id": "s1", "after_seq": 0, "fold_work": true})
	if forward.kinds() != "text text fold text fold text" ||
		strings.Join(forward.texts(), "|") != "build it|reading the code|now the tests|built" {
		t.Fatalf("forward page: %s, texts %q", forward.kinds(), forward.texts())
	}
	if calls, _ := forward.work(); calls != 6 {
		t.Fatalf("forward page counts %d calls, want 6", calls)
	}
	latest := readFoldPage(t, n, map[string]any{"session_id": "s1", "turns": 2, "fold_work": true})
	if latest.kinds() != "text text fold text" ||
		strings.Join(latest.texts(), "|") != "build it|reading the code|built" || latest.Items[2].Fold.Items != 13 {
		t.Fatalf("latest page: %s, texts %q", latest.kinds(), latest.texts())
	}
}
