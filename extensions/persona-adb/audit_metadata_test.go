package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

func TestAuditRecordsEmbeddedResultMetadata(t *testing.T) {
	h := newFakeHubHarness(t, hubConfig{
		Machines:            []string{"m1"},
		RequireConfirmation: boolPtr(false),
	}, func(ctx context.Context, call adbwire.Call) any {
		switch call.Op {
		case "devices":
			return adbwire.DevicesResult{
				Result: adbwire.Result{OK: false, ExitCode: -1, Error: "adb_missing", Stdout: "devout", Stderr: "deverr"},
			}
		case "mdns":
			return adbwire.MDNSResult{
				Result: adbwire.Result{OK: false, ExitCode: -1, Error: "timeout", Stdout: "mdns-out"},
			}
		case "text":
			return adbwire.TextResult{
				Result: adbwire.Result{OK: true, ExitCode: 0, Stdout: "typed", Stderr: "warn"},
				Path:   "menu",
			}
		}
		return adbwire.Result{OK: true}
	})

	if _, err := h.app.callTool(context.Background(), "personaadb_devices", json.RawMessage(`{}`), false); err != nil {
		t.Fatalf("devices: %v", err)
	}
	if _, err := h.app.callTool(context.Background(), "personaadb_mdns", json.RawMessage(`{}`), false); err != nil {
		t.Fatalf("mdns: %v", err)
	}
	if _, err := h.app.callTool(context.Background(), "personaadb_text", json.RawMessage(`{"serial":"s1","text":"hi","x":10,"y":20}`), true); err != nil {
		t.Fatalf("text: %v", err)
	}

	recs := h.app.audit.tail(10)
	if len(recs) != 3 {
		t.Fatalf("got %d audit records, want 3: %+v", len(recs), recs)
	}
	byTool := map[string]auditEntry{}
	for _, r := range recs {
		byTool[r.Tool] = r
	}

	dev := byTool["personaadb_devices"]
	if dev.OK || dev.ExitCode != -1 || dev.Error != "adb_missing" || dev.OutBytes != len("devout")+len("deverr") || dev.OutSHA256 != hashBytes([]byte("devoutdeverr")) {
		t.Fatalf("devices audit metadata wrong: %+v", dev)
	}
	mdns := byTool["personaadb_mdns"]
	if mdns.OK || mdns.ExitCode != -1 || mdns.Error != "timeout" || mdns.OutBytes != len("mdns-out") || mdns.OutSHA256 != hashBytes([]byte("mdns-out")) {
		t.Fatalf("mdns audit metadata wrong: %+v", mdns)
	}
	text := byTool["personaadb_text"]
	if !text.OK || text.OutBytes != len("typedwarn") || text.OutSHA256 != hashBytes([]byte("typedwarn")) {
		t.Fatalf("text audit metadata wrong: %+v", text)
	}
}
