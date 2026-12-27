package runtimeextras

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestStartFailureReasonEmptyScriptPrefix(t *testing.T) {
	t.Parallel()

	text := "Claude Code exited during startup\npermission denied\npermission denied\n"
	got := StartFailureReason(text, "4ef75eb5-0000-4000-8000-2d1e00a95ab3", "")
	want := "Claude Code exited during startup\npermission denied"
	if got != want {
		t.Fatalf("StartFailureReason with empty scriptPrefix = %q, want %q", got, want)
	}

	// Non-empty scriptPrefix still filters matching lines.
	gotFiltered := StartFailureReason("echo agent-start-1.sh\nreal error\n", "4ef75eb5-0000-4000-8000-2d1e00a95ab3", "agent-start-")
	if gotFiltered != "real error" {
		t.Fatalf("StartFailureReason with non-empty scriptPrefix = %q, want %q", gotFiltered, "real error")
	}
}

func TestCopyTranscriptUntilLiteralNewIDAndJSONUUID(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	src := filepath.Join(dir, "src.jsonl")
	dst := filepath.Join(dir, "dst.jsonl")

	const oldID = "old-session-1"
	const newID = `new-$1-${1}-$$-"quoted"`
	// Encode the dash in uuid with a JSON escape to verify JSON string comparison rather than raw bytes.
	lines := strings.Join([]string{
		`{"type":"user","uuid":"u\u002d1","sessionId":"old-session-1","message":{"content":"hello"}}`,
		`{"type":"assistant","uuid":"a-1","sessionId":"old-session-1","message":{"stop_reason":"end_turn"}}`,
		`{"type":"user","uuid":"u-2","sessionId":"old-session-1","message":{"content":"second"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(src, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	whole, err := CopyTranscriptUntil(src, dst, oldID, newID, "u-1", "", nil, true)
	if err != nil {
		t.Fatalf("CopyTranscriptUntil failed: %v", err)
	}
	if whole {
		t.Fatalf("expected whole=false when stopping before u-2")
	}

	raw, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	outLines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(outLines) != 2 {
		t.Fatalf("copied %d lines, want 2:\n%s", len(outLines), string(raw))
	}
	for i, l := range outLines {
		var rec struct {
			SessionID string `json:"sessionId"`
			UUID      string `json:"uuid"`
		}
		if err := json.Unmarshal([]byte(l), &rec); err != nil {
			t.Fatalf("line %d is invalid JSON (%v): %s", i, err, l)
		}
		if rec.SessionID != newID {
			t.Fatalf("line %d sessionId = %q, want %q", i, rec.SessionID, newID)
		}
	}
}

func TestLogFirstTokenShortIDAndNilReader(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)

	// Nil reader must not panic.
	LogFirstToken(nil, logger, "short", "claude", "gen1")
	if buf.Len() != 0 {
		t.Fatalf("unexpected log output for nil reader: %q", buf.String())
	}

	// Short IDs (< 8 bytes) must not panic and must log the full short ID.
	for _, id := range []string{"", "a", "abc123"} {
		buf.Reset()
		LogFirstToken(func(string, time.Time, string) (int64, bool) { return 42, true }, logger, id, "claude", "gen1")
		want := "assistant " + id + ": first token ttft_ms=42 runtime=claude generation=gen1\n"
		if buf.String() != want {
			t.Fatalf("LogFirstToken(id=%q) logged %q, want %q", id, buf.String(), want)
		}
	}

	// Long IDs keep the historical 8-byte prefix.
	buf.Reset()
	LogFirstToken(func(string, time.Time, string) (int64, bool) { return 99, true }, logger, "0123456789abcdef", "agy", "gen2")
	want := "assistant 01234567: first token ttft_ms=99 runtime=agy generation=gen2\n"
	if buf.String() != want {
		t.Fatalf("LogFirstToken(long) logged %q, want %q", buf.String(), want)
	}
}

func TestRapidCopyTranscriptUntilSessionIDRewrite(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		oldID := rapid.StringMatching(`[a-z0-9-]{4,16}`).Draw(rt, "oldID")
		newID := rapid.StringOf(rapid.SampledFrom([]rune("abc123-$\\{}\":_"))).Filter(func(s string) bool { return len(s) > 0 && len(s) <= 24 }).Draw(rt, "newID")

		dir := t.TempDir()
		src := filepath.Join(dir, "src.jsonl")
		dst := filepath.Join(dir, "dst.jsonl")

		rec1, _ := json.Marshal(map[string]any{
			"type":      "user",
			"uuid":      "u1",
			"sessionId": oldID,
			"message":   map[string]any{"content": "hi"},
		})
		rec2, _ := json.Marshal(map[string]any{
			"type":      "assistant",
			"uuid":      "a1",
			"sessionId": oldID,
			"message":   map[string]any{"stop_reason": "end_turn"},
		})
		payload := append(append(rec1, '\n'), append(rec2, '\n')...)
		if err := os.WriteFile(src, payload, 0o600); err != nil {
			rt.Fatal(err)
		}

		if _, err := CopyTranscriptUntil(src, dst, oldID, newID, "u1", "", nil, true); err != nil {
			rt.Fatalf("CopyTranscriptUntil: %v", err)
		}
		raw, err := os.ReadFile(dst)
		if err != nil {
			rt.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
			var decoded struct {
				SessionID string `json:"sessionId"`
			}
			if err := json.Unmarshal([]byte(line), &decoded); err != nil {
				rt.Fatalf("rewritten line invalid JSON (%v): %s", err, line)
			}
			if decoded.SessionID != newID {
				rt.Fatalf("sessionId = %q, want %q (line=%s)", decoded.SessionID, newID, line)
			}
		}
	})
}
