package runtimeextras

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestStandingMemorySurvivesCompactionAndRevocation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "MEMORY.md"), []byte("private-index-entry"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"first", "/compact", "continue"} {
		turn := map[string]any{"text": text}
		first := ApplyRuntimeMemory(turn, dir, true)
		rule, _ := turn["memory_instructions"].(string)
		if first != "" || turn["memory_dir"] != dir || !strings.Contains(rule, dir) ||
			!strings.Contains(rule, "MEMORY.md") || strings.Contains(rule, "private-index-entry") {
			t.Fatalf("expected a separate local memory layer: %v", turn)
		}
		if text == "first" {
			start := map[string]any{}
			CopyStartMemory(start, turn)
			if start["memory_dir"] != dir || start["memory_instructions"] != rule {
				t.Fatalf("start lost memory: %v", start)
			}
			gates := []prompts.RuntimeGate{{Title: "Example", Command: "example", Tool: "example_tool"}}
			got := FirstTurnInstructions(prompts.RuntimeInstructions{Dir: first, Gates: gates})
			if !strings.Contains(got, "example_tool") || strings.Contains(got, "MEMORY.md") {
				t.Fatalf("first snapshot must contain gates only: %s", got)
			}
		}
	}
	off := map[string]any{}
	ApplyRuntimeMemory(off, "", true)
	if len(off) != 1 || off["memory_dir"] != "" {
		t.Fatalf("expected explicit revocation: %v", off)
	}
	isolated := map[string]any{}
	ApplyRuntimeMemory(isolated, "", false)
	if len(isolated) != 0 {
		t.Fatalf("unexpected memory in isolated session: %v", isolated)
	}
	legacy := map[string]any{}
	first := ApplyRuntimeMemory(legacy, dir, false)
	if len(legacy) != 1 || legacy["memory_dir"] != dir ||
		!strings.Contains(FirstTurnInstructions(prompts.RuntimeInstructions{Dir: first}), "private-index-entry") {
		t.Fatal("legacy runtime lost its first-turn index")
	}
}

func TestFirstTurnInstructionsPreservesUTF8AtTruncationBoundary(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "3-byte rune crossing 24KiB",
			body: strings.Repeat("a", 24*1024-1) + "中tail",
		},
		{
			name: "4-byte rune crossing 24KiB",
			body: strings.Repeat("a", 24*1024-2) + "🚀tail",
		},
		{
			name: "all multibyte runes exceeding 24KiB",
			body: strings.Repeat("中", 9000),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "MEMORY.md"), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			got := FirstTurnInstructions(prompts.RuntimeInstructions{Dir: dir})
			if !utf8.ValidString(got) {
				t.Fatalf("FirstTurnInstructions emitted invalid UTF-8 for %s", tc.name)
			}
		})
	}
}
