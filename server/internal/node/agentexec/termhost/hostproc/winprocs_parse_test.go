package hostproc

import (
	"encoding/binary"
	"testing"
	"unicode/utf16"

	"pgregory.net/rapid"
)

func encodeUTF16LE(s string) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, 0, len(u)*2)
	for _, v := range u {
		out = binary.LittleEndian.AppendUint16(out, v)
	}
	return out
}

func TestWinProcParseHelpers(t *testing.T) {
	if got := ImageName(`CLAUDE.EXE`); got != "claude" {
		t.Fatalf("ImageName = %q, want claude", got)
	}
	if got := ImageName(`C:\Program Files\Claude\CLAUDE.EXE`); got != "claude" {
		t.Fatalf("ImageName(win path) = %q, want claude", got)
	}
	if got := ImageName(`/usr/local/bin/codex`); got != "codex" {
		t.Fatalf("ImageName(posix path) = %q, want codex", got)
	}
	env := PickEnv("=C:=C:\\work\x00Path=C:\\bin\x00orca_pane_key=t:l\x00HERDR_PANE_ID=w1:p1\x00TOKEN=x\x00",
		[]string{"ORCA_PANE_KEY", "HERDR_PANE_ID"})
	if len(env) != 2 || env["ORCA_PANE_KEY"] != "t:l" || env["HERDR_PANE_ID"] != "w1:p1" {
		t.Fatalf("PickEnv = %q", env)
	}
	// Bytes after the Windows double-NUL terminator (\x00\x00) must never be parsed.
	withStale := "HERDR_PANE_ID=w1:p1\x00\x00HERDR_PANE_ID=stale\x00ORCA_PANE_KEY=ghost\x00"
	gotStale := PickEnv(withStale, []string{"HERDR_PANE_ID", "ORCA_PANE_KEY"})
	if len(gotStale) != 1 || gotStale["HERDR_PANE_ID"] != "w1:p1" {
		t.Fatalf("PickEnv scanned past double-NUL: got %v, want only HERDR_PANE_ID=w1:p1", gotStale)
	}
	for in, want := range map[string]string{`C:\work\`: `C:\work`, `C:\`: `C:\`, `C:\work`: `C:\work`} {
		if got := TrimDirSep(in); got != want {
			t.Errorf("TrimDirSep(%q) = %q, want %q", in, got, want)
		}
	}
	var raw []byte
	for _, r := range []uint16{'A', 'B', 0x4E2D} {
		raw = binary.LittleEndian.AppendUint16(raw, r)
	}
	if got := utf16Bytes(raw); got != "AB中" {
		t.Fatalf("utf16Bytes = %q, want AB中", got)
	}
}

func TestReadProcEnvTruncationAndCompletion(t *testing.T) {
	t.Parallel()

	full := encodeUTF16LE("HERDR_PANE_ID=w1:p1\x00ORCA_PANE_KEY=t:l\x00\x00HERDR_PANE_ID=stale\x00")
	reader := func(_ uintptr, n uintptr) ([]byte, error) {
		return full[:n], nil
	}

	// Complete read within maxSize reports envComplete=true and stops at double-NUL.
	env, complete := readProcEnv(reader, 0x1000, uintptr(len(full)), 1024, []string{"HERDR_PANE_ID", "ORCA_PANE_KEY"})
	if !complete {
		t.Fatalf("complete = false, want true")
	}
	if env["HERDR_PANE_ID"] != "w1:p1" || env["ORCA_PANE_KEY"] != "t:l" {
		t.Fatalf("env = %v, want w1:p1 and t:l", env)
	}

	// Truncated read (envSize > maxSize) must report envComplete=false and drop a cut trailing entry.
	cutMax := uintptr(len(encodeUTF16LE("HERDR_PANE_ID=w1:p1\x00ORCA_PANE_KEY=t:")))
	envTrunc, completeTrunc := readProcEnv(reader, 0x1000, uintptr(len(full)), cutMax, []string{"HERDR_PANE_ID", "ORCA_PANE_KEY"})
	if completeTrunc {
		t.Fatalf("truncated read reported complete=true, want false")
	}
	if envTrunc["HERDR_PANE_ID"] != "w1:p1" {
		t.Fatalf("truncated read lost complete prefix entry: %v", envTrunc)
	}
	if _, leaked := envTrunc["ORCA_PANE_KEY"]; leaked {
		t.Fatalf("truncated read returned cut trailing entry: %v", envTrunc)
	}

	// Zero size reports complete=false.
	if _, ok := readProcEnv(reader, 0x1000, 0, 1024, []string{"HERDR_PANE_ID"}); ok {
		t.Fatalf("zero envSize reported complete=true, want false")
	}
}

func TestRapidPickEnvStopsAtDoubleNul(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		val := rapid.StringMatching(`[A-Za-z0-9_:/-]{1,20}`).Draw(rt, "val")
		stale := rapid.StringMatching(`[A-Za-z0-9_:/-]{1,20}`).Draw(rt, "stale")
		block := "KEEP_KEY=" + val + "\x00\x00KEEP_KEY=" + stale + "\x00GHOST_KEY=" + stale + "\x00"
		got := PickEnv(block, []string{"KEEP_KEY", "GHOST_KEY"})
		if got["KEEP_KEY"] != val {
			rt.Fatalf("KEEP_KEY = %q, want %q", got["KEEP_KEY"], val)
		}
		if _, ok := got["GHOST_KEY"]; ok {
			rt.Fatalf("GHOST_KEY leaked past double-NUL: %v", got)
		}
	})
}
