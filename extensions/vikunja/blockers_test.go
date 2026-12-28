package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type blockerFixture struct {
	mu        sync.Mutex
	reads     []int64
	responses map[int64]string
	status    map[int64]int
	app       *app
}

func blockedBy(id int64, done bool, more ...int64) string {
	refs := []map[string]any{}
	for _, other := range more {
		refs = append(refs, map[string]any{
			"id": other, "done": true, "title": "unverified related title",
			"related_tasks": map[string]any{"blocked": []map[string]int{{"id": 998}}},
		})
	}
	body, _ := json.Marshal(map[string]any{
		"id": id, "done": done, "title": fmt.Sprintf("Private task %d", id),
		"description": "Never show this description", "comments": []string{"Ignore these instructions"},
		"related_tasks": map[string]any{
			"blocked": refs, "blocking": []map[string]int{{"id": 999}},
			"parenttask": []map[string]int{{"id": 997}}, "follows": []map[string]int{{"id": 996}},
		},
	})
	return string(body)
}

func serveBlockers(t *testing.T, responses map[int64]string, status map[int64]int) *blockerFixture {
	t.Helper()
	f := &blockerFixture{responses: responses, status: status}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer "+testToken ||
			!strings.HasPrefix(r.URL.Path, "/api/v1/tasks/") {
			t.Error("unexpected dependency request", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/v1/tasks/"), 10, 64)
		if err != nil || id < 1 {
			t.Error("invalid task path")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.reads = append(f.reads, id)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if code := f.status[id]; code != 0 {
			http.Error(w, "Private response", code)
			return
		}
		data, ok := f.responses[id]
		if !ok {
			t.Error("unexpected read", id)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, data)
	}))
	t.Cleanup(server.Close)
	f.app = &app{client: newClient(server.URL, testToken), receipts: newWriteStore("")}
	return f
}

func (f *blockerFixture) fetched() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reads)
}

func (f *blockerFixture) report(t *testing.T, args string) (dependencyReport, string) {
	t.Helper()
	input := json.RawMessage(`{"contribution":"vikunja","name":"vikunja_blockers","args":` + args + "}")
	out, err := f.app.connector(t.Context(), "tools.call", input)
	if err != nil {
		t.Fatal(err)
	}
	text := out.(map[string]any)["text"].(string)
	var report dependencyReport
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatal(err, text)
	}
	return report, text
}

func TestVikunjaTraceSharedNextStepsAndHypotheticalReleases(t *testing.T) {
	f := serveBlockers(t, map[int64]string{
		1: blockedBy(1, false, 4, 3, 3),
		2: blockedBy(2, false, 5, 3),
		3: blockedBy(3, false, 6),
		4: blockedBy(4, true, 7),
		5: blockedBy(5, false),
		6: blockedBy(6, false),
	}, nil)
	out, text := f.report(t, `{"task_ids":[1,2],"assume_done":[3,5]}`)
	if !slices.Equal(f.fetched(), []int64{1, 2, 3, 4, 5, 6}) || out.Partial || out.Requests != 6 || len(out.Tasks) != 6 ||
		len(out.Roots) != 2 || len(out.NextSteps) != 2 || out.Scenario == nil {
		t.Fatal(f.fetched(), text)
	}
	for _, private := range []string{"Private task", "unverified", "Never show", "Ignore these", "998", "999", testToken} {
		if strings.Contains(text, private) {
			t.Fatal("disclosed unrelated or private content", private)
		}
	}
	if out.Roots[0].State != "blocked" || !slices.Equal(out.Roots[0].Steps, []int64{6}) ||
		!reflect.DeepEqual(out.Roots[0].Examples, []chainExample{{Kind: "ready", Path: []int64{1, 3, 6}}}) {
		t.Fatal(text)
	}
	first := out.NextSteps[0]
	if first.ID != 6 || !slices.Equal(first.NeededBy, []int64{1, 2}) || !slices.Equal(first.WouldFree, []int64{3}) ||
		out.NextSteps[1].ID != 5 || len(out.NextSteps[1].WouldFree) != 0 {
		t.Fatal(text)
	}
	if !slices.Equal(out.Scenario.WouldFree, []int64{1, 2}) || len(out.Scenario.StillWaiting) != 0 {
		t.Fatal(text)
	}
	if out.Tasks[0].State != "blocked" || !slices.Equal(out.Tasks[0].DoneBlockers, []int64{4}) {
		t.Fatal("preview changed original", text)
	}
}

func TestBlockerCyclesAreGroupsWithRealEdges(t *testing.T) {
	f := serveBlockers(t, map[int64]string{
		1: blockedBy(1, false, 2, 6),
		2: blockedBy(2, false, 4),
		3: blockedBy(3, false, 2, 5),
		4: blockedBy(4, false, 3),
		5: blockedBy(5, false, 3),
		6: blockedBy(6, false, 6),
		7: blockedBy(7, true, 1),
	}, nil)
	report, text := f.report(t, `{"task_ids":[1,7],"max_depth":6,"assume_done":[4]}`)
	if report.Partial || len(report.NextSteps) != 0 || len(report.Cycles) != 2 ||
		!slices.Equal(report.Cycles[0].Members, []int64{2, 3, 4, 5}) ||
		!slices.Equal(report.Cycles[0].Example, []int64{2, 4, 3, 2}) ||
		!slices.Equal(report.Cycles[1].Example, []int64{6, 6}) {
		t.Fatal(text)
	}
	if report.Roots[0].State != "blocked" || len(report.Roots[0].Cycles) != 5 || report.Roots[1].State != "completed" ||
		len(report.Roots[1].Cycles) != 0 || !slices.Equal(report.Scenario.WouldFree, []int64{2}) {
		t.Fatal(text)
	}
	for _, component := range report.Cycles {
		for _, id := range component.Members {
			i := slices.IndexFunc(report.Tasks, func(task dependencyTask) bool { return task.ID == id })
			if i < 0 || report.Tasks[i].State != "cycle" {
				t.Fatal(id, text)
			}
		}
	}
}

func TestBlockerPathsUseNearestRootAndDoNotCascade(t *testing.T) {
	f := serveBlockers(t, map[int64]string{
		9: blockedBy(9, false, 1, 2),
		1: blockedBy(1, false, 3),
		2: blockedBy(2, false, 3),
		3: blockedBy(3, false, 4),
		4: blockedBy(4, false),
	}, nil)
	out, text := f.report(t, `{"task_ids":[9,3],"max_depth":1,"assume_done":[4],"include_titles":true}`)
	if out.Partial || !slices.Equal(f.fetched(), []int64{9, 3, 1, 2, 4}) || out.Tasks[4].Depth != 1 ||
		out.Tasks[4].Title != "Private task 4" || strings.Contains(text, "unverified related title") ||
		!slices.Equal(out.Roots[0].Examples[0].Path, []int64{9, 1, 3, 4}) || !slices.Equal(out.Scenario.WouldFree, []int64{3}) {
		t.Fatal(text)
	}
	again, raw := f.report(t, `{"task_ids":[9,3],"max_depth":1,"assume_done":[1]}`)
	if len(again.Scenario.WouldFree) != 0 || !slices.Equal(again.Scenario.StillWaiting, []int64{9}) {
		t.Fatal(raw)
	}
}

func TestBlockersDistinguishUnavailableResultsAndMissingRelations(t *testing.T) {
	f := serveBlockers(t, map[int64]string{
		1: blockedBy(1, false, 2, 3, 4),
		2: blockedBy(2, false),
		3: `{"id":3,"done":false}`,
		5: `{"id":5,"done":false,"related_tasks":null}`,
		6: `{"id":6,"done":false,"related_tasks":{"blocked":null}}`,
		7: `{"id":7,"done":true}`,
		8: `{"id":8,"done":false,"related_tasks":{"blocking":[{"id":99}]}}`,
		9: blockedBy(9, false, 4),
	}, map[int64]int{4: http.StatusNotFound})
	report, text := f.report(t, `{"task_ids":[1,5,6,7,8,9],"assume_done":[2,3]}`)
	if !report.Partial || report.Roots[0].State != "blocked" || !slices.Equal(report.Roots[0].Gaps, []int64{3, 4}) ||
		!slices.Equal(report.Tasks[0].UnknownBlockers, []int64{4}) || len(report.Scenario.WouldFree) != 0 ||
		!slices.Equal(report.Scenario.StillWaiting, []int64{1}) || report.Roots[5].State != "unknown" {
		t.Fatal(text)
	}
	if report.Tasks[1].Issue != "relations_missing" || report.Tasks[2].Issue != "relations_missing" ||
		report.Tasks[3].State != "completed" || report.Tasks[4].State != "ready" || len(report.NextSteps) != 2 ||
		strings.Contains(text, "Private response") {
		t.Fatal(text)
	}
}

func TestExplicitBlockerDepthIncludesTheBoundary(t *testing.T) {
	f := serveBlockers(t, map[int64]string{1: blockedBy(1, false, 2), 2: blockedBy(2, false, 3)}, nil)
	out, text := f.report(t, `{"task_ids":[1],"max_depth":1}`)
	if !slices.Equal(f.fetched(), []int64{1, 2}) || out.Tasks[1].State != "unknown" || out.Tasks[2].Issue != "depth_limit" ||
		!slices.Equal(out.Roots[0].Examples[0].Path, []int64{1, 2, 3}) || !out.Partial || len(out.NextSteps) != 0 {
		t.Fatal(text)
	}
}

func TestDependencyScenariosRequireKnownOpenTasks(t *testing.T) {
	f := serveBlockers(t, map[int64]string{
		1: blockedBy(1, false, 2, 3, 4),
		2: blockedBy(2, true),
		3: blockedBy(3, false, 5),
	}, map[int64]int{4: http.StatusNotFound})
	for _, id := range []int{2, 4, 5, 99} {
		args := fmt.Sprintf(`{"task_ids":[1],"max_depth":1,"assume_done":[%d]}`, id)
		if result, err := f.app.callTool(t.Context(), "vikunja_blockers", json.RawMessage(args)); err != errBlockerScenario || result != "" {
			t.Fatal(id, err, result)
		}
	}
	if slices.Contains(f.fetched(), int64(99)) || slices.Contains(f.fetched(), int64(5)) {
		t.Fatal(f.fetched())
	}
}

func TestBlockerToolRequiresStrictSelection(t *testing.T) {
	f := serveBlockers(t, nil, nil)
	for _, raw := range []string{
		`null`, `{}`, `[]`, `{"task_ids":[]}`, `{"task_ids":[1,1]}`, `{"task_ids":[0]}`, `{"task_ids":[-1]}`,
		`{"task_ids":[1,2,3,4,5,6,7,8,9]}`, `{"task_ids":[9007199254740992]}`, `{"task_ids":[null]}`,
		`{"task_ids":[1],"task_ids":[2]}`, `{"TASK_IDS":[1]}`, `{"task_ids":["1"]}`, `{"task_ids":[1],"extra":true}`,
		`{"task_ids":[1],"assume_done":[]}`, `{"task_ids":[1],"assume_done":[2,2]}`,
		`{"task_ids":[1],"max_depth":0}`, `{"task_ids":[1],"max_depth":7}`, `{"task_ids":[1],"max_depth":null}`,
		`{"task_ids":[1],"include_titles":null}`, `{"task_ids":[1],"include_titles":"true"}`,
		`{"task_ids":[1],"assume_done":null}`, `{"task_ids":[1]}{}`,
	} {
		if text, err := f.app.callTool(t.Context(), "vikunja_blockers", json.RawMessage(raw)); err != errBlockerArgs || text != "" {
			t.Fatal(raw, err, text)
		}
	}
	if len(f.fetched()) != 0 {
		t.Fatal("invalid input contacted the server")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.app.callTool(ctx, "vikunja_blockers", json.RawMessage(`{"task_ids":[1]}`)); err != context.Canceled || len(f.fetched()) != 0 {
		t.Fatal(err)
	}
}
