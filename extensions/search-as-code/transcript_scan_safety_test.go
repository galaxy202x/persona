package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionScanRejectsSymlinkedTranscriptFile(t *testing.T) {
	outside := t.TempDir()
	writeSession(t, outside, "outside-secret", "/work/outside", "OUTSIDE_SYMLINK_MARKER", "reply", t0)
	var src string
	if err := filepath.Walk(outside, func(path string, info os.FileInfo, err error) error {
		if err == nil && strings.HasSuffix(path, ".jsonl") {
			src = path
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeSession(t, root, "inside-ok", "/work/inside", "INSIDE_REGULAR_MARKER", "reply", t0)
	dir := filepath.Join(root, ".claude", "projects", "-work-inside")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	makeTestSymlink(t, src, filepath.Join(dir, "linked.jsonl"))
	sessions, stats := loadSessions(&State{SessionDirs: []string{root}})
	if len(sessions) != 1 || sessions[0].SessionID != "inside-ok" {
		t.Fatalf("loaded sessions = %+v, want only inside-ok", sessions)
	}
	if stats.Incomplete {
		t.Fatalf("skipped symlink marked the scan incomplete: %+v", stats)
	}
}

func TestColdIndexLookupRejectsSymlinkedEntry(t *testing.T) {
	root := t.TempDir()
	textDir := filepath.Join(root, "state", "sessions", "text")
	if err := os.MkdirAll(textDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	real := filepath.Join(outside, "outside.jsonl")
	body := `{"type":"disklessly-archive","version":1,"entryId":"entry-link-01","sessionId":"sess-link-01","tool":"claude","path":"/nonexistent/path.jsonl","title":"x","mtime":"2026-11-01T00:00:00Z","archivedAt":"2026-11-01T00:00:00Z","segment":"seg"}` + "\n" +
		`{"type":"user","timestamp":"2026-11-01T00:00:00Z","text":"SYMLINKCOLD"}` + "\n"
	if err := os.WriteFile(real, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	makeTestSymlink(t, real, filepath.Join(textDir, "entry-link-01.jsonl"))
	st := &State{ColdTextDirs: []string{textDir}}
	if rec := findArchivedSession(st, "entry-link-01"); rec != nil {
		t.Fatalf("findArchivedSession followed a symlinked index: %+v", rec)
	}
	archived, _, _, _ := loadColdSessions(st)
	if len(archived) != 0 {
		t.Fatalf("loadColdSessions loaded a symlinked index: %+v", archived)
	}
}

func TestConnectorTranscriptsRejectSymlinks(t *testing.T) {
	home := withAgentHome(t)
	outside := t.TempDir()

	gemReal := filepath.Join(outside, "session-evil.json")
	if err := os.WriteFile(gemReal, []byte(`{"sessionId":"gem-link","messages":[{"type":"user","content":"GEMINISYMLINK"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	chats := filepath.Join(home, ".gemini", "tmp", "h", "chats")
	if err := os.MkdirAll(chats, 0o700); err != nil {
		t.Fatal(err)
	}
	makeTestSymlink(t, gemReal, filepath.Join(chats, "session-evil.json"))

	curDir := filepath.Join(home, ".cursor", "projects", "Users-me-src-billing", "agent-transcripts", "t1")
	if err := os.MkdirAll(curDir, 0o700); err != nil {
		t.Fatal(err)
	}
	curReal := filepath.Join(outside, "t1.jsonl")
	if err := os.WriteFile(curReal, []byte(`{"role":"user","message":{"content":[{"type":"text","text":"CURSORSYMLINK"}]}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	makeTestSymlink(t, curReal, filepath.Join(curDir, "t1.jsonl"))

	agyDir := filepath.Join(home, ".gemini", "antigravity", "brain", "brain-link")
	if err := os.MkdirAll(filepath.Join(agyDir, ".system_generated", "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	agyReal := filepath.Join(outside, "transcript.jsonl")
	if err := os.WriteFile(agyReal, []byte(`{"step_index":0,"type":"USER_INPUT","content":"AGYSYMLINK"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	makeTestSymlink(t, agyReal, filepath.Join(agyDir, ".system_generated", "logs", "transcript.jsonl"))

	// Cursor CLI store.db symlink.
	cliDir := filepath.Join(home, ".cursor", "chats", cursorCLIFolderHash("/Users/me/src/billing"), "chat-link")
	if err := os.MkdirAll(cliDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cliReal := filepath.Join(outside, "store.db")
	if err := os.WriteFile(cliReal, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	makeTestSymlink(t, cliReal, filepath.Join(cliDir, "store.db"))

	if recs, _ := geminiCLISessionsChecked(home); len(recs) != 0 {
		t.Fatalf("gemini connector followed a symlink: %+v", recs)
	}
	if recs, _ := cursorCLISessionsChecked(home); len(recs) != 0 {
		t.Fatalf("cursor CLI connector followed a symlink: %+v", recs)
	}
	if recs, _ := cursorSessionsChecked(home); len(recs) != 0 {
		t.Fatalf("cursor connector followed a symlink: %+v", recs)
	}
	if rec := parseAntigravity(agyDir, "brain-link", "antigravity"); rec != nil {
		t.Fatalf("antigravity connector followed a symlink: %+v", rec)
	}
}

func TestConnectorFilesRespectSizeBounds(t *testing.T) {
	t.Run("antigravity artifact", func(t *testing.T) {
		old := maxAntigravityArtifactBytes
		t.Cleanup(func() { maxAntigravityArtifactBytes = old })
		maxAntigravityArtifactBytes = 64
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "task.md"), []byte(strings.Repeat("a", 65)), 0o600); err != nil {
			t.Fatal(err)
		}
		if rec := parseAntigravity(dir, "id", "antigravity"); rec != nil {
			t.Fatalf("oversized artifact was read: %+v", rec)
		}
	})

	t.Run("cursor workspace sidecar", func(t *testing.T) {
		old := maxConnectorSidecarBytes
		t.Cleanup(func() { maxConnectorSidecarBytes = old })
		maxConnectorSidecarBytes = 64
		dir := t.TempDir()
		ws := filepath.Join(dir, "abc")
		if err := os.MkdirAll(ws, 0o700); err != nil {
			t.Fatal(err)
		}
		body := `{"folder":"file:///Users/me/src/oversized"}` + strings.Repeat(" ", 64)
		if err := os.WriteFile(filepath.Join(ws, "workspace.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := cursorWorkspaces(dir); len(got) != 0 {
			t.Fatalf("oversized workspace.json was read: %+v", got)
		}
	})

	t.Run("gemini transcript", func(t *testing.T) {
		home := withAgentHome(t)
		old := maxConnectorTranscriptBytes
		t.Cleanup(func() { maxConnectorTranscriptBytes = old })
		maxConnectorTranscriptBytes = 128
		chats := filepath.Join(home, ".gemini", "tmp", "h", "chats")
		if err := os.MkdirAll(chats, 0o700); err != nil {
			t.Fatal(err)
		}
		body := `{"sessionId":"gem-big","messages":[{"type":"user","content":"` + strings.Repeat("x", 256) + `"}]}`
		if err := os.WriteFile(filepath.Join(chats, "session-big.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		recs, incomplete := geminiCLISessionsChecked(home)
		if len(recs) != 0 || !incomplete {
			t.Fatalf("oversized gemini transcript: recs=%d incomplete=%v", len(recs), incomplete)
		}
	})
}

func TestCursorDatabaseRejectsSymlinkAndOversizedValues(t *testing.T) {
	home := withAgentHome(t)
	user := cursorUserDir(home)
	dbPath := filepath.Join(user, "globalStorage", "state.vscdb")
	db := mkdb(t, dbPath, `CREATE TABLE cursorDiskKV (key TEXT UNIQUE ON CONFLICT REPLACE, value BLOB)`)
	old := maxCursorKVValueBytes
	t.Cleanup(func() { maxCursorKVValueBytes = old })
	maxCursorKVValueBytes = 512
	normal := jsonOf(t, map[string]any{
		"composerId": "comp-ok", "name": "normal", "createdAt": t0.UnixMilli(),
		"conversation": []map[string]any{{"type": 1, "text": "NORMALMARK"}},
	})
	huge := jsonOf(t, map[string]any{
		"composerId": "comp-big", "name": "huge", "createdAt": t0.UnixMilli(),
		"conversation": []map[string]any{{"type": 1, "text": strings.Repeat("x", 1024)}},
	})
	for key, val := range map[string]string{"composerData:comp-ok": normal, "composerData:comp-big": huge} {
		if _, err := db.Exec(`INSERT INTO cursorDiskKV VALUES (?, ?)`, key, val); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	recs, _ := cursorSessionsChecked(home)
	if len(recs) != 1 || recs[0].SessionID != "comp-ok" {
		t.Fatalf("oversized cursor value was loaded: %+v", recs)
	}

	// A symlinked database file is refused.
	home2 := withAgentHome(t)
	outside := filepath.Join(t.TempDir(), "outside.vscdb")
	outDB := mkdb(t, outside, `CREATE TABLE cursorDiskKV (key TEXT UNIQUE ON CONFLICT REPLACE, value BLOB)`)
	if _, err := outDB.Exec(`INSERT INTO cursorDiskKV VALUES ('composerData:comp-out', ?)`, normal); err != nil {
		t.Fatal(err)
	}
	_ = outDB.Close()
	globalDir := filepath.Join(cursorUserDir(home2), "globalStorage")
	if err := os.MkdirAll(globalDir, 0o700); err != nil {
		t.Fatal(err)
	}
	makeTestSymlink(t, outside, filepath.Join(globalDir, "state.vscdb"))
	if recs, _ := cursorSessionsChecked(home2); len(recs) != 0 {
		t.Fatalf("symlinked cursor database was read: %+v", recs)
	}
}
