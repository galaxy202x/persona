//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convwork/convworkapply"
	"github.com/nwverse/persona/server/internal/proto"
)

// A background-task inventory change must schedule a session-list push immediately rather than waiting for the next
// poll (#29846).
func TestBackgroundTasksChangedNotifiesSessionsSoon(t *testing.T) {
	n, wire, _ := dedupeNode(t)
	const id = "aaaaaaaa-0000-0000-0000-000000000021"
	n.processes.Register(id, "", &assistantProc{id: id, agent: "claude", launcher: "claude"})
	before := len(wire.changed())
	event := `{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"b1","task_type":"local_agent","description":"scan documents"}]}`
	n.readAssistant(n.processes.Session(id), strings.NewReader(event+"\n"))
	waitFor(t, "sessions.changed after background_tasks_changed", func() bool {
		return len(wire.changed()) > before
	})
}

// assistantSessions must report native subagents for a headless assistant/Space conversation just like a pane or a
// background Claude process; otherwise the manager sees the turn end and no running child work (#29846).
func TestAssistantSessionsIncludeNativeSubagents(t *testing.T) {
	n, home := testNode(t)
	n.metas = map[string]quickMeta{}
	n.bgScans = map[string]*bgScan{}
	const id = "aaaaaaaa-0000-0000-0000-000000000020"
	cwd := filepath.Join(home, ".persona", "tracks", "example-space")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	path := writeTranscript(t, home, cwd, id, time.Now(),
		`{"type":"ai-title","aiTitle":"Space conversation","sessionId":"`+id+`"}`,
		`{"type":"user","timestamp":"2026-12-11T10:00:00Z","cwd":"`+cwd+`","sessionId":"`+id+`","message":{"role":"user","content":"look into it"}}`)
	dir := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeSubagent(t, dir, "a1", `{"agentType":"general-purpose","description":"scan documents","requestShape":"background","finished":false}`, time.Minute)
	n.paths[id] = path
	p := &assistantProc{id: id, agent: "claude", launcher: "claude", cwd: cwd, lastActive: time.Now()}
	if _, _, err := p.recordBackgroundTasksChanged(n, json.RawMessage(`[{"task_id":"agent-1","task_type":"local_agent","description":"scan documents"}]`)); err != nil {
		t.Fatal(err)
	}
	n.processes.Register(id, "", p)

	rows := n.assistantSessions()
	row := -1
	for i := range rows {
		if rows[i].SessionID == id {
			row = i
			break
		}
	}
	if row < 0 {
		t.Fatalf("assistant row missing from %d sessions", len(rows))
	}
	got := &rows[row]
	if len(got.Subagents) != 1 || !got.Subagents[0].Running {
		t.Fatalf("subagents = %+v, want one running agent", got.Subagents)
	}
	if got.Subagents[0].SessionID != id+"@a1" {
		t.Fatalf("subagent id = %q", got.Subagents[0].SessionID)
	}
	for _, task := range got.Background {
		if task.Description == "scan documents" || task.Kind == proto.BackgroundTaskKindShell {
			t.Fatalf("native agent was duplicated as background shell: %+v", got.Background)
		}
	}
	convworkapply.Decorate(rows, nil, nil)
	if got.Work == nil || got.Work.Running != 1 {
		t.Fatalf("conversation work = %+v, want exactly one running unit", got.Work)
	}
}

func TestSpaceSystemDenyRulesInClaudeLaunchFlags(t *testing.T) {
	n, home := testNode(t)
	cwd := filepath.Join(home, ".persona", "tracks", "example-space")
	if err := os.MkdirAll(filepath.Join(cwd, "trips"), 0o700); err != nil {
		t.Fatal(err)
	}
	wantSpace := "Edit(/" + filepath.ToSlash(filepath.Join(cwd, ".space")) + "/**)"

	flags := n.claudeAssistantMCPAndTools("sess-space-guard", cwd, true)
	i := slices.Index(flags, "--disallowedTools")
	if i < 0 || !slices.Contains(flags[i+1:], wantSpace) {
		t.Fatalf("launch flags miss the .space deny rule: %q", flags)
	}
}
