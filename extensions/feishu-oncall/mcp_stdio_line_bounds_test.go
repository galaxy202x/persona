package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

const testMCPStdioLineLimit = 4 << 20

func TestMCPStdioRejectsOversizedLineAndResynchronizes(t *testing.T) {
	oversized := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` +
		strings.Repeat("x", testMCPStdioLineLimit) + `"}}` + "\n"
	valid := `{"jsonrpc":"2.0","id":2,"method":"ping"}` + "\n"

	var out bytes.Buffer
	if err := runMCPStdio("", strings.NewReader(oversized+valid), &out); err != nil {
		t.Fatalf("runMCPStdio: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected parse error plus ping response, got %d lines: %q", len(lines), out.String())
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("first response invalid JSON: %v", err)
	}
	errObj, _ := first["error"].(map[string]any)
	code, _ := errObj["code"].(float64)
	if errObj == nil || int(code) != -32700 {
		t.Fatalf("oversized line must return parse error, got %v", first)
	}
	var second map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("second response invalid JSON: %v", err)
	}
	if second["id"] != float64(2) || second["result"] == nil {
		t.Fatalf("stream did not resynchronize after oversized line: %v", second)
	}
}

func TestMCPStdioAcceptsLineAtLimit(t *testing.T) {
	prefix := `{"jsonrpc":"2.0","id":3,"method":"ping","params":{"pad":"`
	suffix := `"}}`
	pad := testMCPStdioLineLimit - len(prefix) - len(suffix) - 1
	if pad < 0 {
		t.Fatal("line limit too small for test")
	}
	line := prefix + strings.Repeat("y", pad) + suffix + "\n"
	if len(line) != testMCPStdioLineLimit {
		t.Fatalf("line length %d != limit %d", len(line), testMCPStdioLineLimit)
	}
	var out bytes.Buffer
	if err := runMCPStdio("", strings.NewReader(line), &out); err != nil {
		t.Fatalf("runMCPStdio: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatalf("response invalid JSON: %v (%q)", err, out.String())
	}
	if resp["id"] != float64(3) || resp["result"] == nil {
		t.Fatalf("line at limit should be accepted, got %v", resp)
	}
}
