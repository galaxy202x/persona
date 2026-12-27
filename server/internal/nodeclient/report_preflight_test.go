package nodeclient

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPreflightWorkerReportArgs(t *testing.T) {
	malformed := []struct {
		name string
		raw  string
		want string
	}{
		{"criteria evidence array", `{"criteria":[{"number":1,"state":"met","evidence":["x"]}]}`, `criteria[1].evidence`},
		{"criteria number string", `{"criteria":[{"number":"1","state":"met","evidence":"x"}]}`, `criteria[1].number`},
		{"artifact head_oid number", `{"criteria":[{"number":1,"state":"met","evidence":"x","artifacts":[{"kind":"pr","url":"u","head_oid":7}]}]}`, `criteria[1].artifacts[1].head_oid`},
		{"top evidence string", `{"evidence":"not-an-array"}`, `field "evidence"`},
		{"invalid json", `{"kind":"done",`, "invalid JSON"},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			err := preflightWorkerReportArgs(json.RawMessage(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("preflight err = %v, want containing %q", err, tc.want)
			}
		})
	}

	// Shape-valid reports are not rejected for facts only the hub knows:
	// criterion bounds, observed PR heads and hub time placeholders.
	valid := []string{
		`{"kind":"done","text":"ok","evidence":["https://example.com/pr/1"]}`,
		`{"kind":"progress","text":"ok","criteria":[{"number":9,"state":"met","evidence":"x"}]}`,
		`{"kind":"done","text":"ok","criteria":[{"number":1,"state":"met","artifacts":[{"kind":"pr","url":"https://github.com/o/r/pull/1"}]}]}`,
		`{"kind":"blocked","text":"waiting","reported_at":"","wait_state":{"waiting_on":"date","wait_target":{"kind":"time","ref":"2026-01-01T00:00:00Z"},"reason":"x","until":""}}`,
	}
	for _, raw := range valid {
		if err := preflightWorkerReportArgs(json.RawMessage(raw)); err != nil {
			t.Fatalf("valid report rejected locally: %v (%s)", err, raw)
		}
	}
}

func TestDurableReportCallPreflightsBeforeQueue(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	sendCalls := 0
	send := func(context.Context, any) ([]byte, error) {
		sendCalls++
		return nil, ErrNoNode
	}
	req := Request{
		Kind:          "cli.call",
		Name:          "report_to_supervisor",
		CodexThreadID: "worker-thread",
		Args:          json.RawMessage(`{"kind":"done","text":"x","criteria":[{"number":1,"state":"met","evidence":["array-not-string"]}]}`),
	}
	line, err := DurableReportCall(t.Context(), req, send)
	if err != nil {
		t.Fatalf("preflight result must be a tool result, not transport error: %v", err)
	}
	var res proto.ToolResult
	if json.Unmarshal(line, &res) != nil || !res.IsError {
		t.Fatalf("expected error result: %s", line)
	}
	if !strings.Contains(res.Content[0].Text, "criteria[1].evidence") || !strings.Contains(res.Content[0].Text, "not queued or sent") {
		t.Fatalf("unexpected guidance: %s", res.Content[0].Text)
	}
	if sendCalls != 0 {
		t.Fatalf("malformed report was sent %d times", sendCalls)
	}
	if _, statErr := os.Stat(ReportQueuePath()); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("malformed report was queued: stat err=%v", statErr)
	}
}

func TestDurableReportCallKeepsSemanticChecksForHub(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	// Out-of-range numbers and PR artifacts without head_oid are valid wire shapes;
	// the node must queue them and let the hub answer with authoritative guidance.
	req := Request{
		Kind:          "cli.call",
		Name:          "report_to_supervisor",
		CodexThreadID: "worker-thread",
		Args:          json.RawMessage(`{"kind":"done","text":"x","criteria":[{"number":99,"state":"met","evidence":"x","artifacts":[{"kind":"pr","url":"https://github.com/o/r/pull/1"}]}]}`),
	}
	line, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) {
		return nil, ErrNoNode
	})
	if err != nil {
		t.Fatal(err)
	}
	var res proto.ToolResult
	if json.Unmarshal(line, &res) != nil || res.IsError {
		t.Fatalf("report should be queued, got %s", line)
	}
	entries, err := os.ReadDir(ReportQueuePath())
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one queued report, entries=%v err=%v", entries, err)
	}
}

func TestDeliverBoundReportPreflightsBeforeStore(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	sendCalls := 0
	req := Request{
		Kind:  BoundReport,
		Name:  "report_to_supervisor",
		Args:  json.RawMessage(`{"kind":"done","text":"x","evidence":"not-an-array"}`),
		Input: json.RawMessage(`{}`),
	}
	res := DeliverBoundReport(t.Context(), req, func(context.Context, any) ([]byte, error) {
		sendCalls++
		return json.Marshal(proto.TextResult("ok", false))
	})
	if !res.IsError || !strings.Contains(res.Content[0].Text, `field "evidence"`) {
		t.Fatalf("expected field guidance error, got %+v", res)
	}
	if sendCalls != 0 {
		t.Fatalf("malformed bound report was sent")
	}
	if _, err := os.Stat(ReportQueuePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("malformed bound report was stored: %v", err)
	}
}
