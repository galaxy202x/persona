package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteAssistantInstructionFilesConstantSharedStub(t *testing.T) {
	dir := t.TempDir()
	// Pre-create a user-owned rule file and a legacy Persona-generated rule file (with its marker).
	for _, tc := range []struct {
		sub    string
		header string
	}{
		{".claude/rules", assistantInstructionRuleMarker},
		{".agents/rules", AntigravityInstructionHeader + assistantInstructionRuleMarker},
	} {
		ruleDir := filepath.Join(dir, tc.sub)
		if err := os.MkdirAll(ruleDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ruleDir, "persona-assistant-000002.md"), []byte(tc.header+"stale persona rule\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ruleDir, "user-custom.md"), []byte("user rule\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	v1 := "# Prompt v1\nDevices: laptop-a\nConnector: off\n"
	if err := WriteAssistantInstructionFiles(dir, v1, v1+"(non-claude)\n"); err != nil {
		t.Fatal(err)
	}
	v2 := "# Prompt v2\nDevices: laptop-b, phone-c\nConnector: on\n"
	if err := WriteAssistantInstructionFiles(dir, v2, v2+"(non-claude)\n"); err != nil {
		t.Fatal(err)
	}

	for _, shared := range []string{"CLAUDE.md", "AGENTS.md"} {
		got, err := os.ReadFile(filepath.Join(dir, shared))
		if err != nil {
			t.Fatalf("read %s: %v", shared, err)
		}
		if string(got) != SharedAssistantStub {
			t.Fatalf("%s = %q, want constant SharedAssistantStub %q", shared, string(got), SharedAssistantStub)
		}
	}

	// Legacy Persona-generated rule files must be removed while user-owned rule files stay intact.
	for _, sub := range []string{".claude/rules", ".agents/rules"} {
		if _, err := os.Stat(filepath.Join(dir, sub, "persona-assistant-000002.md")); !os.IsNotExist(err) {
			t.Fatalf("expected legacy Persona rule under %s to be removed, err=%v", sub, err)
		}
		got, err := os.ReadFile(filepath.Join(dir, sub, "user-custom.md"))
		if err != nil || string(got) != "user rule\n" {
			t.Fatalf("user rule under %s altered: got=%q err=%v", sub, string(got), err)
		}
	}

	gotClaude, ok := ReadPreparedInstructions(dir, false)
	if !ok || gotClaude != v2 {
		t.Fatalf("prepared claude = %q (%v), want %q", gotClaude, ok, v2)
	}
	gotAgents, ok := ReadPreparedInstructions(dir, true)
	if !ok || gotAgents != v2+"(non-claude)\n" {
		t.Fatalf("prepared agents = %q (%v), want %q", gotAgents, ok, v2+"(non-claude)\n")
	}
}

func TestAppendSystemPromptArgsThresholds(t *testing.T) {
	dir := t.TempDir()
	seq := 0
	writeFile := func(body string) (string, error) {
		seq++
		p := filepath.Join(dir, "prompt-"+strings.Repeat("x", seq)+".md")
		return p, os.WriteFile(p, []byte(body), 0o600)
	}

	short := "short prompt"
	args, err := AppendSystemPromptArgs(nil, "linux", short, false, writeFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 2 || args[0] != "--append-system-prompt" || args[1] != short {
		t.Fatalf("unix short args = %v, want inline", args)
	}

	// Isolated guests/visitors never receive owner system prompt args.
	isoArgs, err := AppendSystemPromptArgs(nil, "linux", short, true, writeFile)
	if err != nil || len(isoArgs) != 0 {
		t.Fatalf("isolated args = %v (%v), want empty", isoArgs, err)
	}

	large := strings.Repeat("A", UnixInlinePromptMax+1024)
	args, err = AppendSystemPromptArgs(nil, "linux", large, false, writeFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 2 || args[0] != "--append-system-prompt-file" {
		t.Fatalf("unix large args = %v, want --append-system-prompt-file", args)
	}
	got, err := os.ReadFile(args[1])
	if err != nil {
		t.Fatalf("read prompt file: %v", err)
	}
	if string(got) != large {
		t.Fatalf("prompt file bytes drifted: got %d want %d", len(got), len(large))
	}

	winMedium := strings.Repeat("B", 3000)
	argsWin, err := AppendSystemPromptArgs(nil, "windows", winMedium, false, writeFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(argsWin) != 2 || argsWin[0] != "--append-system-prompt-file" {
		t.Fatalf("windows medium args = %v, want --append-system-prompt-file", argsWin)
	}
}
