package assistantwire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFormatWorkerReportArgsErrorFieldPaths(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{
			name: "criteria evidence is an array",
			raw:  `{"criteria":[{"number":1,"state":"met","evidence":["tests passed"]}]}`,
			want: []string{`field "criteria[1].evidence"`, "expects a string", workerReportCriteriaExample},
		},
		{
			name: "criteria number is a string",
			raw:  `{"criteria":[{"number":"1","state":"met","evidence":"ok"}]}`,
			want: []string{`field "criteria[1].number"`, "1-based integer"},
		},
		{
			name: "criteria item is a string",
			raw:  `{"criteria":["not-an-object"]}`,
			want: []string{`field "criteria[1]"`, "must be an object", workerReportCriteriaExample},
		},
		{
			name: "artifact head_oid is a number",
			raw:  `{"criteria":[{"number":1,"state":"met","evidence":"ok","artifacts":[{"kind":"pr","url":"https://github.com/o/r/pull/1","head_oid":123}]}]}`,
			want: []string{`field "criteria[1].artifacts[1].head_oid"`, "40-character hex", workerReportArtifactExample},
		},
		{
			name: "criteria artifacts is a string",
			raw:  `{"criteria":[{"number":1,"state":"met","evidence":"ok","artifacts":"x"}]}`,
			want: []string{`field "criteria[1].artifacts"`, "JSON array of objects"},
		},
		{
			name: "artifact url is a number",
			raw:  `{"criteria":[{"number":1,"state":"met","evidence":"ok","artifacts":[{"kind":"pr","url":123}]}]}`,
			want: []string{`field "criteria[1].artifacts[1].url"`, "http(s) URL"},
		},
		{
			name: "top-level evidence element is an object",
			raw:  `{"evidence":[{"url":"https://example.com"}]}`,
			want: []string{`field "evidence[1]"`, "string inside the \"evidence\" array"},
		},
		{
			name: "top-level evidence is a string",
			raw:  `{"evidence":"tests passed"}`,
			want: []string{`field "evidence"`, "JSON array of strings"},
		},
		{
			name: "findings is a string",
			raw:  `{"findings":"not-an-array"}`,
			want: []string{`field "findings"`, "JSON array of objects", workerReportFindingsExample},
		},
		{
			name: "handoff head is a number",
			raw:  `{"handoff_receipt":{"todo_id":"t","id":"i","check":"c","head":7}}`,
			want: []string{`field "handoff_receipt.head"`, "expects a string"},
		},
		{
			name: "wait_target stays actionable",
			raw:  `{"wait_state":{"wait_target":"PR #1"}}`,
			want: []string{`field "wait_state.wait_target"`, `{"ref":"..."`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeWorkerReport(json.RawMessage(tc.raw))
			if err == nil {
				t.Fatalf("expected decode error for %s", tc.raw)
			}
			msg := FormatWorkerReportArgsError(err).Error()
			for _, want := range tc.want {
				if !strings.Contains(msg, want) {
					t.Errorf("error %q missing %q", msg, want)
				}
			}
			// Indexed nested errors must not fall back to the unrelated top-level example.
			if strings.Contains(tc.raw, `"criteria"`) && strings.Contains(msg, WorkerReportMinimalExample) &&
				!strings.Contains(msg, "criteria[") {
				t.Errorf("criteria error %q showed the top-level example", msg)
			}
		})
	}
}

func TestDecodeWorkerReportAcceptsValidShapes(t *testing.T) {
	// Normal control: a top-level evidence array, string criterion evidence, a PR artifact
	// without head_oid (the hub may fill an observed head later), and empty timestamp placeholders.
	raw := `{
		"kind":"done",
		"text":"finished",
		"evidence":["go test ok","https://github.com/o/r/pull/1"],
		"reported_at":"",
		"criteria":[
			{"number":1,"state":"met","evidence":"verified",
			 "artifacts":[{"kind":"pr","url":"https://github.com/o/r/pull/1"}]}
		],
		"wait_state":{"waiting_on":"date","wait_target":{"kind":"time","ref":"2026-01-01T00:00:00Z"},"reason":"window","until":""}
	}`
	args, err := DecodeWorkerReport(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("valid report rejected: %v", err)
	}
	if len(args.Evidence) != 2 || len(args.Criteria) != 1 {
		t.Fatalf("decoded args = %+v", args)
	}
	if got := args.Criteria[0].Evidence; got != "verified" {
		t.Fatalf("criterion evidence = %q", got)
	}
	if args.Criteria[0].Artifacts[0].Kind != CriterionArtifactKindPr {
		t.Fatalf("artifact kind = %q", args.Criteria[0].Artifacts[0].Kind)
	}
	if args.Wait == nil || !args.Wait.Until.IsZero() {
		t.Fatalf("empty until should be treated as omitted: %+v", args.Wait)
	}
}
