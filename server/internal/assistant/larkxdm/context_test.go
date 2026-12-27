package larkxdm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadLarkxDMProjectSummariesOnlySelectedSummary(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct{ kind, slug, secret string }{
		{"projects", "allowed", "PUBLIC PROJECT SUMMARY"},
		{"projects", "unselected", "UNSELECTED PRIVATE SUMMARY"},
		{"topics", "topic-a", "PUBLIC TOPIC SUMMARY"},
	} {
		dir := filepath.Join(root, tc.kind, tc.slug)
		if err := os.MkdirAll(filepath.Join(dir, "messages"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "summary.md"), []byte(tc.secret), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "log.md"), []byte("PRIVATE LOG "+tc.slug), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "messages", "2026-01-01.md"), []byte("PRIVATE CHAT "+tc.slug), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := readProjectSummaries(root, "projects", []string{"allowed"})
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Text, "PUBLIC PROJECT SUMMARY") {
		t.Fatalf("selected summary = %+v, err=%v", got, err)
	}
	joined := got[0].Text
	for _, forbidden := range []string{"PRIVATE", "log.md", "messages", "UNSELECTED"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("unexpected content %q in %q", forbidden, joined)
		}
	}
	if _, err := readProjectSummaries(root, "projects", []string{"../unselected"}); err == nil {
		t.Fatal("path traversal was accepted")
	}
	if _, err := readProjectSummaries(root, "chats", []string{"allowed"}); err == nil {
		t.Fatal("non-summary kind was accepted")
	}
}

func TestReadLarkxDMProjectSummaryRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "projects", "allowed"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.md"), []byte("OUTSIDE_SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(root, "projects", "allowed", "summary.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got, err := readProjectSummaries(root, "projects", []string{"allowed"}); err == nil {
		t.Fatalf("symlink escape was accepted: %+v", got)
	}
}

func TestReadLarkxDMMemoryRejectsIndexAndUnselectedFiles(t *testing.T) {
	files := map[string]string{
		"MEMORY.md":  "PRIVATE INDEX",
		"shared.md":  "PUBLIC FACT",
		"private.md": "PRIVATE MEMORY",
	}
	got := readMemory(files, []string{"shared.md", "MEMORY.md", "../private.md"})
	if len(got) != 1 || got[0].ID != "memory/shared.md" || !strings.Contains(got[0].Text, "PUBLIC FACT") {
		t.Fatalf("memory = %+v", got)
	}
}

func TestLarkxDMMainSummariesAreOnlyPublishedValues(t *testing.T) {
	got := mainSummaries([]string{"approved summary"})
	if len(got) != 1 || got[0].Text != "approved summary" {
		t.Fatalf("published = %+v", got)
	}
}

func TestStartRendersOnlySelectedProjectAndTopicSummaries(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct{ kind, slug, text string }{
		{"projects", "selected-proj", "SELECTED PROJECT BASELINE FACT"},
		{"projects", "unselected-proj", "UNSELECTED PROJECT SECRET"},
		{"topics", "selected-topic", "SELECTED TOPIC BASELINE FACT"},
		{"topics", "unselected-topic", "UNSELECTED TOPIC SECRET"},
	} {
		dir := filepath.Join(root, tc.kind, tc.slug)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "summary.md"), []byte(tc.text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	h.knowledgeDir = root

	turn := basePhase1Turn()
	turn.ReadOnlyTools = true
	turn.ProjectSlugs = []string{"selected-proj"}
	turn.TopicSlugs = []string{"selected-topic"}
	if err := s.Start(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	if len(h.starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(h.starts))
	}
	prompt := h.starts[0]
	for _, want := range []string{
		"--- projects/selected-proj ---",
		"SELECTED PROJECT BASELINE FACT",
		"--- topics/selected-topic ---",
		"SELECTED TOPIC BASELINE FACT",
		"Standard read-only tools and evidence discipline",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("rendered guest prompt missing %q:\n%s", want, prompt)
		}
	}
	for _, forbidden := range []string{
		"unselected-proj",
		"UNSELECTED PROJECT SECRET",
		"unselected-topic",
		"UNSELECTED TOPIC SECRET",
		"No owner material was provided.",
	} {
		if strings.Contains(prompt, forbidden) {
			t.Errorf("rendered guest prompt must not contain %q:\n%s", forbidden, prompt)
		}
	}

	// An empty selection with no other reference material renders the explicit empty-context notice.
	sEmpty, hEmpty, _ := newTestService("auto")
	delete(sEmpty.book.records, "u_guest/oc_dm")
	hEmpty.knowledgeDir = root
	emptyTurn := basePhase1Turn()
	emptyTurn.RequestID = "om_empty"
	if err := sEmpty.Start(context.Background(), emptyTurn); err != nil {
		t.Fatal(err)
	}
	if len(hEmpty.starts) != 1 {
		t.Fatalf("empty starts = %d, want 1", len(hEmpty.starts))
	}
	if !strings.Contains(hEmpty.starts[0], "No owner material was provided.") {
		t.Fatalf("empty selection should render no-material notice:\n%s", hEmpty.starts[0])
	}
	for _, forbidden := range []string{"SELECTED PROJECT BASELINE FACT", "SELECTED TOPIC BASELINE FACT"} {
		if strings.Contains(hEmpty.starts[0], forbidden) {
			t.Fatalf("empty selection leaked %q:\n%s", forbidden, hEmpty.starts[0])
		}
	}
}
