package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDependencyLimitsAlwaysLeaveEvidence(t *testing.T) {
	data := map[int64]string{1: blockedBy(1, false, 2, 3), 2: blockedBy(2, false), 3: blockedBy(3, false)}
	for _, tc := range []struct {
		name    string
		limit   func(*dependencyLimits)
		calls   int
		issueAt int64
		omitted int
	}{
		{"task_limit", func(l *dependencyLimits) { l.nodes = 2 }, 2, 1, 1},
		{"edge_limit", func(l *dependencyLimits) { l.edges = 1 }, 2, 1, 1},
		{"request_limit", func(l *dependencyLimits) { l.requests = 2 }, 2, 3, 0},
		{"byte_limit", func(l *dependencyLimits) { l.bytes = len(data[1]) + len(data[2]) - 1 }, 2, 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := serveBlockers(t, data, nil)
			limits := standardDependencyLimits()
			tc.limit(&limits)
			in := dependencyInput{IDs: []int64{1}, Depth: 2}
			graph, err := f.app.client.dependencies(t.Context(), in, limits)
			if err != nil {
				t.Fatal(err)
			}
			report, err := graph.summarize(in)
			if err != nil || report.Requests != tc.calls || !report.Partial || report.Roots[0].State == "ready" ||
				!slices.Contains(report.Roots[0].Gaps, tc.issueAt) {
				t.Fatal(err, report)
			}
			node := graph.nodes[tc.issueAt]
			if node.omissions != tc.omitted || node.issue != tc.name {
				t.Fatal(node)
			}
			for _, step := range report.NextSteps {
				if slices.Contains(step.WouldFree, int64(1)) {
					t.Fatal("partial comparison released task", step)
				}
			}
		})
	}
}

func TestBlockerBulkRelationsStayPartialAfterDeduplication(t *testing.T) {
	links := make([]int64, 257)
	for i := range links {
		links[i] = 2
	}
	links[256] = 3
	data := map[int64]string{1: blockedBy(1, false, links...), 2: blockedBy(2, true)}
	f := serveBlockers(t, data, nil)
	out, text := f.report(t, `{"task_ids":[1]}`)
	if !out.Partial || out.Tasks[0].Issue != "source_limit" || out.Tasks[0].State != "unknown" ||
		len(out.Tasks[0].DoneBlockers) != 1 || !slices.Equal(f.fetched(), []int64{1, 2}) || len(out.NextSteps) > 0 {
		t.Fatal(text)
	}
}

func TestBlockerReportRejectsMismatchesAndMalformedLinks(t *testing.T) {
	for _, response := range []string{
		`{"id":2,"done":true}`, `{"done":false}`, `{"id":1}`, `{"id":1,"done":null}`,
		`{"id":1,"done":false,"done":true}`, `{"id":1,"Done":true}`,
		`{"id":1,"done":false,"related_tasks":[]}`,
		`{"id":1,"done":false,"related_tasks":{"Blocked":[]}}`,
		`{"id":1,"done":false,"related_tasks":{"blocked":{}}}`,
		`{"id":1,"done":false,"related_tasks":{"blocked":[null]}}`,
		`{"id":1,"done":false,"related_tasks":{"blocked":[{"id":0}]}}`,
		`{"id":1,"done":false,"related_tasks":{"blocked":[{"ID":1}]}}`,
		`{"id":1,"done":false,"related_tasks":{"blocked":[{"id":3,"ID":1}]}}`,
		`{"id":1,"done":false,"related_tasks":{"blocked":[{"id":9007199254740992}]}}`,
		`{"id":1,"done":false,"related_tasks":{"blocked":[{"id":"private"}]}}`,
		`{"id":1,"done":false,"related_tasks":{"blocked":[{"other":2}]}}`,
	} {
		node := dependencyNode{id: 1}
		if _, err := decodeDependency(json.RawMessage(response), &node, testToken, false); err != errBlockerTask {
			t.Fatal("wrong response accepted", response, err)
		}
	}
	f := serveBlockers(t, map[int64]string{1: blockedBy(1, false, 2), 2: `{"id":4,"done":false,"title":"private"}`}, nil)
	if result, err := f.app.callTool(t.Context(), "vikunja_blockers", json.RawMessage(`{"task_ids":[1],"include_titles":true}`)); result != "" || err != errBlockerTask {
		t.Fatal(err, result)
	}
}

func TestDependencyHTTPFailureStopsBeforeFollowingOtherIDs(t *testing.T) {
	for _, tc := range []struct {
		code int
		want error
	}{
		{http.StatusTooManyRequests, errRateLimited},
		{http.StatusUnauthorized, errToken},
		{http.StatusForbidden, errToken},
		{http.StatusServiceUnavailable, errUnavailable},
	} {
		f := serveBlockers(t, map[int64]string{1: blockedBy(1, false, 2, 3)}, map[int64]int{2: tc.code})
		result, err := f.app.callTool(t.Context(), "vikunja_blockers", json.RawMessage(`{"task_ids":[1]}`))
		if result != "" || !errors.Is(err, tc.want) || strings.Contains(err.Error(), "Private") ||
			!slices.Equal(f.fetched(), []int64{1, 2}) {
			t.Fatal(result, err, f.fetched())
		}
	}
}

func TestDependencyTitlesAreExplicitAndClippedAfterRedaction(t *testing.T) {
	task := blockedBy(1, false)
	task = strings.Replace(task, "Private task 1", testToken+`\n  `+strings.Repeat("☺", 150), 1)
	f := serveBlockers(t, map[int64]string{1: task}, nil)
	out, text := f.report(t, `{"task_ids":[1],"include_titles":true}`)
	title := out.Tasks[0].Title
	if strings.Contains(text, testToken) || !strings.HasPrefix(title, "[REDACTED] ☺") ||
		utf8.RuneCountInString(title) != 120 || !strings.HasSuffix(title, "…") || len(out.NextSteps) != 1 ||
		!slices.Equal(out.NextSteps[0].NeededBy, []int64{1}) {
		t.Fatal(text)
	}
}

func TestDependencyToolDiscoveryAndReadOnlyBoundary(t *testing.T) {
	f := serveBlockers(t, nil, nil)
	raw, err := f.app.connector(t.Context(), "tools.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := raw.(map[string]any)["tools"].([]tool)
	index := slices.IndexFunc(tools, func(item tool) bool { return item.Name == "vikunja_blockers" })
	if index < 0 {
		t.Fatal("tool missing")
	}
	schema := tools[index].InputSchema
	fields := schema["properties"].(map[string]any)
	selection := fields["task_ids"].(map[string]any)
	if schema["additionalProperties"] != false || len(fields) != 4 || selection["maxItems"] != maxSelectedTasks ||
		selection["uniqueItems"] != true || !slices.Equal(schema["required"].([]string), []string{"task_ids"}) {
		t.Fatal(schema)
	}
	for _, item := range actionTools {
		if item.Name == "vikunja_blockers" {
			t.Fatal("report must not be a write")
		}
	}
	if len(f.fetched()) != 0 {
		t.Fatal("discovery made a request")
	}
}
