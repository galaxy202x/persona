package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
)

func TestMeetingTranscriptPersistencePaginationTailAndValidation(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Reject unsafe / path-traversal record IDs.
	for _, bad := range []string{"", ".", "..", "../escape", "a/b", "a\\b", "-bad", "mt with space", strings.Repeat("a", 65)} {
		if err := st.AppendMeetingTranscript(bad, TranscriptEntry{Text: "hi"}); err == nil {
			t.Fatalf("AppendMeetingTranscript(%q) expected error, got nil", bad)
		}
		if _, err := st.ReadMeetingTranscript(bad, TranscriptQuery{}); err == nil {
			t.Fatalf("ReadMeetingTranscript(%q) expected error, got nil", bad)
		}
		if err := st.DeleteMeetingTranscript(bad); err == nil {
			t.Fatalf("DeleteMeetingTranscript(%q) expected error, got nil", bad)
		}
	}

	recID := "mt_abc123"
	baseAt := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		if err := st.AppendMeetingTranscript(recID, TranscriptEntry{
			Speaker: fmt.Sprintf("User%d", i+1),
			Text:    fmt.Sprintf("Line %d", i+1),
			IsChat:  i%2 == 1,
			At:      baseAt.Add(time.Duration(i) * time.Second),
			EventID: fmt.Sprintf("ev_%d", i+1),
		}); err != nil {
			t.Fatalf("append %d failed: %v", i, err)
		}
	}

	// Verify directory (0700) and file (0600) permissions.
	mtDir := filepath.Join(dir, "meetings")
	dinfo, err := os.Stat(mtDir)
	if err != nil {
		t.Fatalf("stat meetings dir: %v", err)
	}
	if perm := dinfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("meetings dir perm = %#o, want 0700", perm)
	}
	finfo, err := os.Stat(filepath.Join(mtDir, recID+".jsonl"))
	if err != nil {
		t.Fatalf("stat transcript file: %v", err)
	}
	if perm := finfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("transcript file perm = %#o, want 0600", perm)
	}

	// Tail query returns the latest N entries and marks truncated.
	tailPage, err := st.ReadMeetingTranscript(recID, TranscriptQuery{Limit: 2, Tail: true})
	if err != nil {
		t.Fatalf("tail read failed: %v", err)
	}
	if tailPage.Total != 5 || len(tailPage.Entries) != 2 || !tailPage.Truncated {
		t.Fatalf("unexpected tail page: %+v", tailPage)
	}
	if tailPage.Entries[0].Text != "Line 4" || tailPage.Entries[1].Text != "Line 5" || !tailPage.Entries[0].IsChat || tailPage.Entries[1].EventID != "ev_5" {
		t.Fatalf("unexpected tail entries: %+v", tailPage.Entries)
	}

	// Offset pagination from head.
	offsetPage, err := st.ReadMeetingTranscript(recID, TranscriptQuery{Limit: 2, Offset: 1, Tail: false})
	if err != nil {
		t.Fatalf("offset read failed: %v", err)
	}
	if offsetPage.Total != 5 || len(offsetPage.Entries) != 2 || !offsetPage.Truncated {
		t.Fatalf("unexpected offset page: %+v", offsetPage)
	}
	if offsetPage.Entries[0].Text != "Line 2" || offsetPage.Entries[1].Text != "Line 3" {
		t.Fatalf("unexpected offset entries: %+v", offsetPage.Entries)
	}

	// Reading everything is not truncated.
	fullPage, err := st.ReadMeetingTranscript(recID, TranscriptQuery{Limit: 10, Tail: true})
	if err != nil {
		t.Fatalf("full read failed: %v", err)
	}
	if fullPage.Total != 5 || len(fullPage.Entries) != 5 || fullPage.Truncated {
		t.Fatalf("unexpected full page: %+v", fullPage)
	}

	// Missing transcript returns empty page without error.
	emptyPage, err := st.ReadMeetingTranscript("mt_nonexistent", TranscriptQuery{Limit: 10, Tail: true})
	if err != nil {
		t.Fatalf("missing read failed: %v", err)
	}
	if emptyPage.Total != 0 || len(emptyPage.Entries) != 0 || emptyPage.Truncated {
		t.Fatalf("unexpected missing page: %+v", emptyPage)
	}
}

func TestMeetingTranscriptBoundsAndRollingEvictionCleanup(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Test bounded line trimming per meeting.
	st.maxTranscriptLines = 4
	st.maxTranscriptBytes = 1024 * 1024
	for i := 1; i <= 7; i++ {
		if err := st.AppendMeetingTranscript("mt_bounded", TranscriptEntry{
			Speaker: "Alice",
			Text:    fmt.Sprintf("msg-%d", i),
			At:      time.Now().UTC(),
		}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	all, err := st.LoadAllMeetingTranscript("mt_bounded")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 || all[0].Text != "msg-4" || all[3].Text != "msg-7" {
		t.Fatalf("expected newest 4 entries [msg-4..msg-7], got %+v", all)
	}

	// Test rolling eviction when saving >100 meetings cleans up evicted finished JSONL files,
	// while retaining still-active meetings and their transcript files.
	st.maxTranscriptLines = 0
	st.maxTranscriptBytes = 0
	if err := st.AppendMeetingTranscript("mt_still_active", TranscriptEntry{
		Speaker: "Alice",
		Text:    "live meeting caption",
		At:      time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveMeeting(MeetingRecord{
		ID:        "mt_still_active",
		BotID:     "bot1",
		MeetingID: "vc_live",
		Status:    "active",
	}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 105; i++ {
		id := fmt.Sprintf("mt_roll_%03d", i)
		if err := st.AppendMeetingTranscript(id, TranscriptEntry{
			Speaker: "Bob",
			Text:    fmt.Sprintf("meeting %d line", i),
			At:      time.Now().UTC(),
		}); err != nil {
			t.Fatalf("append %s: %v", id, err)
		}
		if err := st.SaveMeeting(MeetingRecord{
			ID:        id,
			BotID:     "bot1",
			MeetingID: fmt.Sprintf("vc_%03d", i),
			MeetingNo: fmt.Sprintf("%09d", 100000000+i),
			Status:    "ended",
		}); err != nil {
			t.Fatalf("save %s: %v", id, err)
		}
	}

	listed := st.ListMeetings("")
	if len(listed) != 100 {
		t.Fatalf("expected 100 retained meetings, got %d", len(listed))
	}
	if rec, ok := st.FindMeeting("bot1", "mt_still_active"); !ok || rec.Status != "active" {
		t.Fatalf("expected still-active meeting to be retained during eviction, got %+v (%v)", rec, ok)
	}
	activePath := filepath.Join(dir, "meetings", "mt_still_active.jsonl")
	if _, err := os.Stat(activePath); err != nil {
		t.Fatalf("expected still-active transcript %s to remain on disk, err=%v", activePath, err)
	}
	for i := 1; i <= 6; i++ {
		evictedPath := filepath.Join(dir, "meetings", fmt.Sprintf("mt_roll_%03d.jsonl", i))
		if _, err := os.Stat(evictedPath); !os.IsNotExist(err) {
			t.Fatalf("expected evicted transcript %s to be deleted, stat err=%v", evictedPath, err)
		}
	}
	keptPath := filepath.Join(dir, "meetings", "mt_roll_007.jsonl")
	if _, err := os.Stat(keptPath); err != nil {
		t.Fatalf("expected retained transcript %s to exist, err=%v", keptPath, err)
	}

	// Verify FindMeeting matches by mt_ ID, Feishu meeting_id, 9-digit meeting_no, and empty default latest.
	if rec, ok := st.FindMeeting("", ""); !ok || rec.ID != "mt_roll_105" {
		t.Fatalf("FindMeeting latest = %+v (%v), want mt_roll_105", rec, ok)
	}
	if rec, ok := st.FindMeeting("bot1", "mt_roll_050"); !ok || rec.ID != "mt_roll_050" {
		t.Fatalf("FindMeeting by id = %+v (%v), want mt_roll_050", rec, ok)
	}
	if rec, ok := st.FindMeeting("", "vc_060"); !ok || rec.ID != "mt_roll_060" {
		t.Fatalf("FindMeeting by meeting_id = %+v (%v), want vc_060", rec, ok)
	}
	if rec, ok := st.FindMeeting("", "100-000-070"); !ok || rec.ID != "mt_roll_070" {
		t.Fatalf("FindMeeting by meeting_no = %+v (%v), want mt_roll_070", rec, ok)
	}
}

func TestMeetingTranscriptSpeakerOpenIDAndLegacyCompat(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	recID := "mt_compat_open_id"
	mtDir := filepath.Join(dir, "meetings")
	if err := os.MkdirAll(mtDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Write a legacy JSONL line with no speaker_open_id field.
	legacyLine := "{\"speaker\":\"LegacyAlice\",\"text\":\"Old caption without open_id\",\"at\":\"2026-12-25T10:00:00Z\",\"event_id\":\"ev_old\"}\n"
	if err := os.WriteFile(filepath.Join(mtDir, recID+".jsonl"), []byte(legacyLine), 0o600); err != nil {
		t.Fatal(err)
	}

	// Append new lines with and without speaker_open_id.
	if err := st.AppendMeetingTranscript(recID, TranscriptEntry{
		Speaker:       "张三",
		SpeakerOpenID: "  ou_zhangsan  ",
		Text:          "New caption with open_id",
		At:            time.Date(2026, 12, 25, 10, 1, 0, 0, time.UTC),
		EventID:       "ev_new",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendMeetingTranscript(recID, TranscriptEntry{
		Speaker: "李四",
		Text:    "New caption without open_id",
		At:      time.Date(2026, 12, 25, 10, 2, 0, 0, time.UTC),
		EventID: "ev_new_2",
	}); err != nil {
		t.Fatal(err)
	}

	// Reopen store to verify round-trip persistence across restart.
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := st2.LoadAllMeetingTranscript(recID)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries, got %d: %+v", len(entries), entries)
	}
	if entries[0].Speaker != "LegacyAlice" || entries[0].SpeakerOpenID != "" || entries[0].Text != "Old caption without open_id" {
		t.Fatalf("unexpected legacy entry: %+v", entries[0])
	}
	if entries[1].Speaker != "张三" || entries[1].SpeakerOpenID != "ou_zhangsan" {
		t.Fatalf("expected trimmed speaker_open_id on new entry, got %+v", entries[1])
	}
	if entries[2].Speaker != "李四" || entries[2].SpeakerOpenID != "" {
		t.Fatalf("expected empty speaker_open_id when omitted, got %+v", entries[2])
	}

	rawBytes, err := os.ReadFile(filepath.Join(mtDir, recID+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawBytes)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSONL lines, got %d", len(lines))
	}
	if !strings.Contains(lines[1], `"speaker_open_id":"ou_zhangsan"`) {
		t.Fatalf("expected speaker_open_id in JSONL line 2, got %s", lines[1])
	}
	if strings.Contains(lines[2], `"speaker_open_id"`) {
		t.Fatalf("expected speaker_open_id to be omitted when empty, got %s", lines[2])
	}
}

// TestTranscriptPathConfined checks the transcript filename stays under the
// meetings directory for a valid ID and rejects traversal, absolute paths,
// separator/empty-segment injection, NUL bytes, and escaping symlinks.
func TestTranscriptPathConfined(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	meetings := filepath.Join(dir, "meetings")
	if err := os.MkdirAll(meetings, 0o700); err != nil {
		t.Fatal(err)
	}

	got, err := st.transcriptPath("mt_abc123")
	if err != nil {
		t.Fatalf("valid record id rejected: %v", err)
	}
	if want := filepath.Join(meetings, "mt_abc123.jsonl"); got != want {
		t.Fatalf("path = %q, want %q", got, want)
	}

	for _, bad := range []string{
		"", ".", "..", "../escape", `..\escape`, "/etc/passwd",
		"a/b", `a\b`, "a//b", "a\x00b",
	} {
		if _, err := st.transcriptPath(bad); err == nil {
			t.Fatalf("transcriptPath(%q) expected rejection", bad)
		}
	}

	// A symlink planted at the transcript filename must not be followed outside
	// the meetings directory.
	outside := filepath.Join(dir, "outside.jsonl")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(meetings, "mt_link.jsonl")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.transcriptPath("mt_link"); !errors.Is(err, pluginkit.ErrPathEscape) {
		t.Fatalf("symlink escape error = %v, want pluginkit.ErrPathEscape", err)
	}
}
