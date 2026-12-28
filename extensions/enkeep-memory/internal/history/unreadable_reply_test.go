package history

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHistoryExecutorUnreadableReplyMarksErrorAndSkipsRawArchive(t *testing.T) {
	cases := []struct {
		name         string
		problem      string
		text         string
		retryRefuses bool
	}{
		{
			name:    "reasoning_only",
			problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
		},
		{
			name:    "truncated_non_json_fragment",
			problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
			text:    `{"summary":[{"text":"Orchard pruning log cut off`,
		},
		{
			name:    "valid_json_missing_required_fields",
			problem: "$.summary: required",
			text:    `{"observations":[]}`,
		},
		{
			name:    "valid_json_wrong_field_type",
			problem: "$.observations: expected array",
			text:    `{"observations":"not-an-array","summary":[]}`,
		},
		{
			name:         "retry_refused_after_invalid_output",
			problem:      "$.summary: required",
			text:         `{"observations":[]}`,
			retryRefuses: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs, kb, q, _ := setupExecutorStore(t, 1)
			now := time.Date(2026, 6, 8, 2, 0, 0, 0, time.UTC)
			recovered := false
			var efforts []string
			hub := model.Hub{
				SupportsCandidateEffort: true,
				Route: &model.Route{
					Short: "synth-lane",
					Long:  "synth-lane",
					Stats: model.OpenStats(t.TempDir(), now),
					Now:   func() time.Time { return now },
				},
				TestCall: func(_ context.Context, params, out any) error {
					var req wire.ModelCompleteParams
					raw, _ := json.Marshal(params)
					if err := json.Unmarshal(raw, &req); err != nil {
						return err
					}
					efforts = append(efforts, string(req.Candidates[0].Effort))
					if recovered {
						const empty = `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
						resp, _ := json.Marshal(wire.ModelCompleteResult{
							Text: empty, JSON: json.RawMessage(empty), Candidate: "synth-lane", StopReason: "end_turn",
						})
						return json.Unmarshal(resp, out)
					}
					if tc.retryRefuses && req.Candidates[0].Effort == "low" {
						return &ext.Error{Code: wire.ModelErrorCodeModelRefused, Message: "the model declined to answer"}
					}
					data, _ := json.Marshal(wire.ModelInvalidOutput{
						Problem: tc.problem,
						Text:    tc.text,
						Usage:   wire.ModelUsage{OutputTokens: 16384},
					})
					return &ext.Error{
						Code:    wire.ModelErrorCodeInvalidOutput,
						Message: "model.complete: " + tc.problem,
						Data:    data,
					}
				},
			}

			sink := &memorySink{}
			cfg := DefaultExecConfig()
			cfg.Mode = ModePilot
			cfg.Now = fixedClock()
			cfg.Model = &ModelContractCaller{Model: hub, LaneModel: "synth-lane", Effort: "high"}
			cfg.Sink = sink
			cfg.MaxUnitsPerRun = 5
			cfg.MemorySample = func() int64 { return 100 }

			deps := ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg}
			rep, err := RunExecute(context.Background(), deps)
			if err != nil {
				t.Fatalf("RunExecute returned fatal error: %v", err)
			}
			if len(rep.Outcomes) != 1 || rep.Outcomes[0].Status != "error" {
				t.Fatalf("outcomes = %+v, want 1 unit with status=error", rep.Outcomes)
			}
			if rep.Archived != 0 || rep.DoneMarked != 0 || rep.Acked != 0 || rep.Processed != 0 ||
				rep.ModelCalls != 2 || rep.PendingOutput != 1 || !slices.Equal(efforts, []string{"high", "low"}) {
				t.Fatalf("failure progress = %+v, efforts = %v, want a pending unit after two attempts", rep, efforts)
			}
			if pending, err := q.Pending(); err != nil || len(pending) != 1 {
				t.Fatalf("pending queue = %v, %v", pending, err)
			}
			if status, err := ReadLastRound(filepath.Dir(hs.Root())); err != nil || status.PendingOutput != 1 ||
				status.ModelCalls != 2 || status.Scanned != 1 || status.Archived != 0 {
				t.Fatalf("last round = %+v, %v, want attempts and pending work without an archive", status, err)
			}
			arch, err := hs.RawArchive()
			if err != nil {
				t.Fatal(err)
			}
			months, err := arch.Months()
			if err != nil {
				t.Fatal(err)
			}
			if len(months) != 0 {
				t.Fatalf("archive months = %v, want empty (garbled text must not be written to raw archive)", months)
			}
			if n, _ := hs.ExtractDone().Count(); n != 0 {
				t.Fatalf("extract-done count = %d, want 0", n)
			}
			recovered = true
			rep, err = RunExecute(context.Background(), deps)
			if err != nil || rep.Processed != 1 || rep.Archived != 1 || rep.DoneMarked != 1 || rep.Acked != 1 || rep.ModelCalls != 1 {
				t.Fatalf("recovered progress = %+v, %v", rep, err)
			}
			rep, err = RunExecute(context.Background(), deps)
			if err != nil || rep.ModelCalls != 0 || rep.Processed != 0 || len(sink.snapshot()) != 1 {
				t.Fatalf("repeated run counted the same unit: %+v, %v", rep, err)
			}
		})
	}
}
