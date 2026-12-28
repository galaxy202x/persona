package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

func TestAuditRecordToolNameStaysBounded(t *testing.T) {
	h := newFakeHubHarness(t, hubConfig{Machines: []string{"m1"}}, func(ctx context.Context, call adbwire.Call) any {
		return adbwire.Result{OK: true}
	})
	longName := strings.Repeat("<", 400<<10)
	if _, err := h.app.callTool(context.Background(), longName, json.RawMessage(`{}`), false); err == nil {
		t.Fatal("unknown tool call should fail")
	}
	data, err := os.ReadFile(h.app.audit.path)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(data)) > defaultMaxAuditBytes {
		t.Fatalf("single audit record grew log to %d bytes, cap %d", len(data), defaultMaxAuditBytes)
	}
	recs := h.app.audit.tail(1)
	if len(recs) != 1 {
		t.Fatalf("tail could not read bounded record, got %d records", len(recs))
	}
	limit := maxAuditFieldBytes + len("\u2026")
	if len(recs[0].Tool) > limit || len(recs[0].Op) > limit {
		t.Fatalf("audit tool/op not clipped: %d/%d", len(recs[0].Tool), len(recs[0].Op))
	}
}

func TestAuditSerialFieldStaysBounded(t *testing.T) {
	h := newFakeHubHarness(t, hubConfig{Machines: []string{"m1"}}, func(ctx context.Context, call adbwire.Call) any {
		return adbwire.Result{OK: true}
	})
	longSerial := strings.Repeat("x", 250000)
	raw, err := json.Marshal(map[string]any{"serial": longSerial, "command": "id"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.app.callTool(context.Background(), "personaadb_shell", raw, true); err != nil {
		t.Fatalf("shell call: %v", err)
	}
	recs := h.app.audit.tail(1)
	if len(recs) != 1 {
		t.Fatalf("tail could not read record, got %d records", len(recs))
	}
	if len(recs[0].Serial) > maxAuditFieldBytes+len("\u2026") {
		t.Fatalf("audit serial not clipped: %d bytes", len(recs[0].Serial))
	}
}
