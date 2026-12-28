package store

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAppendMeetingTranscriptBoundsOversizedFields(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mentions := make([]TranscriptMention, 200)
	for i := range mentions {
		mentions[i] = TranscriptMention{
			Name:   strings.Repeat("名", 400),
			OpenID: "ou_" + strings.Repeat("a", 400),
		}
	}
	entry := TranscriptEntry{
		Speaker:       strings.Repeat("s", 400000),
		SpeakerOpenID: "ou_" + strings.Repeat("b", 400),
		EventID:       strings.Repeat("e", 400),
		Text:          strings.Repeat("文", 30000),
		Mentions:      mentions,
		At:            time.Date(2026, 12, 28, 5, 0, 0, 0, time.UTC),
	}
	if err := st.AppendMeetingTranscript("mt_bounds", entry); err != nil {
		t.Fatalf("AppendMeetingTranscript failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "meetings", "mt_bounds.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n")) {
		if len(line) > maxTranscriptLineBytes {
			t.Fatalf("persisted transcript line length = %d, want <= %d", len(line), maxTranscriptLineBytes)
		}
	}
	page, err := st.ReadMeetingTranscript("mt_bounds", TranscriptQuery{})
	if err != nil {
		t.Fatalf("ReadMeetingTranscript failed: %v", err)
	}
	if page.Total != 1 || len(page.Entries) != 1 {
		t.Fatalf("unexpected transcript page: %+v", page)
	}
	if len([]rune(page.Entries[0].Speaker)) > maxTranscriptSpeakerRunes {
		t.Fatalf("speaker not clipped: runes=%d", len([]rune(page.Entries[0].Speaker)))
	}
	if len(page.Entries[0].Mentions) > maxTranscriptMentions {
		t.Fatalf("mentions not capped: %d", len(page.Entries[0].Mentions))
	}
}

func TestReadMeetingTranscriptRejectsOversizedLine(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	meetings := filepath.Join(dir, "meetings")
	if err := os.MkdirAll(meetings, 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"text":"` + strings.Repeat("a", maxTranscriptLineBytes+16) + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(meetings, "mt_huge_line.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReadMeetingTranscript("mt_huge_line", TranscriptQuery{}); err == nil {
		t.Fatal("ReadMeetingTranscript accepted a line over the size bound")
	}
}
