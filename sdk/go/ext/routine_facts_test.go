package ext

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestRoutineFactsContractAndBoundaries(t *testing.T) {
	var (
		mu         sync.Mutex
		seenParams []wire.RoutineFactsParams
	)

	h, _ := startWithHub(t, Program{
		ID:      "example",
		Version: "1.0.0",
		RoutineFacts: map[string]RoutineFactsCollector{
			"daily_summary": func(_ context.Context, req wire.RoutineFactsParams) (wire.RoutineFactsResult, error) {
				mu.Lock()
				seenParams = append(seenParams, req)
				mu.Unlock()
				return wire.RoutineFactsResult{
					Facts: []string{"3 PRs merged on " + req.Date},
					Sections: []wire.RoutineReportSection{
						{Title: "Engineering", Body: "All checks green (" + req.Language + ")"},
					},
				}, nil
			},
			"empty_collector": func(_ context.Context, _ wire.RoutineFactsParams) (wire.RoutineFactsResult, error) {
				return wire.RoutineFactsResult{}, nil
			},
			"err_collector": func(_ context.Context, _ wire.RoutineFactsParams) (wire.RoutineFactsResult, error) {
				return wire.RoutineFactsResult{}, &Error{Code: "unavailable", Message: "source offline"}
			},
			"plain_err": func(_ context.Context, _ wire.RoutineFactsParams) (wire.RoutineFactsResult, error) {
				return wire.RoutineFactsResult{}, errors.New("unexpected failure")
			},
			"nil_collector": nil,
		},
	})

	t.Run("collect decodes params and encodes facts and sections", func(t *testing.T) {
		h.send(`{"id":"req_collect_one","method":"routine_facts.collect","params":{"contribution":"daily_summary","date":"2026-12-26","language":"en"}}`)
		f := h.answers(1)["req_collect_one"]
		if f.Error != nil {
			t.Fatalf("collect error: %+v", f.Error)
		}
		var res wire.RoutineFactsResult
		if err := json.Unmarshal(f.Result, &res); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		want := wire.RoutineFactsResult{
			Facts:    []string{"3 PRs merged on 2026-12-26"},
			Sections: []wire.RoutineReportSection{{Title: "Engineering", Body: "All checks green (en)"}},
		}
		if !reflect.DeepEqual(res, want) {
			t.Fatalf("result = %+v, want %+v", res, want)
		}
	})

	t.Run("empty result serializes as empty JSON object", func(t *testing.T) {
		h.send(`{"id":"req_collect_two","method":"routine_facts.collect","params":{"contribution":"empty_collector","date":"2026-12-26","language":"en"}}`)
		f := h.answers(1)["req_collect_two"]
		if f.Error != nil || string(f.Result) != "{}" {
			t.Fatalf("empty result = %+v (result=%s)", f, f.Result)
		}
	})

	t.Run("error cases, malformed JSON, unknown method, and nil handler", func(t *testing.T) {
		tests := []struct {
			id       string
			line     string
			wantCode string
			wantMsg  string
		}{
			{"req_err_01", `{"id":"req_err_01","method":"routine_facts.status","params":{"contribution":"daily_summary"}}`, wire.ErrorCodeUnknownMethod, "routine_facts.status"},
			{"req_err_02", `{"id":"req_err_02","method":"routine_facts.","params":{"contribution":"daily_summary"}}`, wire.ErrorCodeUnknownMethod, "routine_facts."},
			{"req_err_03", `{"id":"req_err_03","method":"routine_facts.collect","params":{"contribution":123}}`, "invalid", ""},
			{"req_err_04", `{"id":"req_err_04","method":"routine_facts.collect","params":{"contribution":"unknown","date":"2026-12-26","language":"en"}}`, wire.ErrorCodeNoContribution, ""},
			{"req_err_05", `{"id":"req_err_05","method":"routine_facts.collect","params":{"contribution":"nil_collector","date":"2026-12-26","language":"en"}}`, wire.ErrorCodeNoContribution, ""},
			{"req_err_06", `{"id":"req_err_06","method":"routine_facts.collect","params":{"contribution":"err_collector","date":"2026-12-26","language":"en"}}`, "unavailable", "source offline"},
			{"req_err_07", `{"id":"req_err_07","method":"routine_facts.collect","params":{"contribution":"plain_err","date":"2026-12-26","language":"en"}}`, "", "unexpected failure"},
		}
		for _, tc := range tests {
			h.send(tc.line)
			f := h.answers(1)[tc.id]
			if f.Error == nil {
				t.Fatalf("%s expected error, got result=%s", tc.id, f.Result)
			}
			if tc.wantCode != "" && f.Error.Code != tc.wantCode {
				t.Fatalf("%s code = %q, want %q", tc.id, f.Error.Code, tc.wantCode)
			}
			if tc.wantMsg != "" && f.Error.Message != tc.wantMsg && tc.wantCode != wire.ErrorCodeUnknownMethod {
				t.Fatalf("%s message = %q, want %q", tc.id, f.Error.Message, tc.wantMsg)
			}
		}
	})

	t.Run("concurrent collect calls", func(t *testing.T) {
		const n = 10
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			id := "c" + string(rune('a'+i))
			go func(id string) {
				defer wg.Done()
				h.send(`{"id":"` + id + `","method":"routine_facts.collect","params":{"contribution":"daily_summary","date":"2026-12-26","language":"en"}}`)
			}(id)
		}
		wg.Wait()
		ans := h.answers(n)
		for i := range n {
			id := "c" + string(rune('a'+i))
			if ans[id].Error != nil {
				t.Fatalf("concurrent %s error: %+v", id, ans[id].Error)
			}
		}
	})

	mu.Lock()
	defer mu.Unlock()
	if len(seenParams) != 11 {
		t.Fatalf("recorded params count = %d, want 11", len(seenParams))
	}
	if seenParams[0].Contribution != "daily_summary" || seenParams[0].Date != "2026-12-26" || seenParams[0].Language != "en" {
		t.Fatalf("first params = %+v", seenParams[0])
	}
}

func TestRoutineFactsNilMapReturnsUnknownMethod(t *testing.T) {
	h, _ := startWithHub(t, Program{ID: "example", Version: "1.0.0"})
	h.send(`{"id":"1","method":"routine_facts.collect","params":{"contribution":"daily_summary"}}`)
	if f := h.answers(1)["1"]; f.Error == nil || f.Error.Code != wire.ErrorCodeUnknownMethod {
		t.Fatalf("nil RoutineFacts map = %+v, want unknown_method", f)
	}
}
