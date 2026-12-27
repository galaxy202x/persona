package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestArchiveToolsRejectAmbiguousArguments(t *testing.T) {
	cases := []struct {
		tool  historyTool
		input string
	}{
		{compareTool, `{"weeks":4}`}, {compareTool, `{"end_week":"2026-W07","against":"2026-W08"}`},
		{compareTool, `{"end_week":"2027-W53"}`}, {compareTool, `{"end_week":"2026-W09","against":"2026-W09"}`},
		{compareTool, `{"against":"../../../settings"}`}, {trendsTool, `{"show_titles":true}`},
		{trendsTool, `{"weeks":1}`}, {trendsTool, `{"weeks":13}`}, {trendsTool, `{"weeks":2.5}`},
		{followupTool, `{"show_titles":1}`}, {followupTool, `{"Show_Titles":true}`},
		{followupTool, `{"show_titles":false,"show_titles":true}`}, {followupTool, `{"show_titles":null}`},
		{followupTool, `{"weeks":4,"against":"2026-W04"}`}, {followupTool, `{}{}`},
		{trendsTool, `[]`}, {trendsTool, `null`}, {trendsTool, strings.Repeat(" ", 1025)},
		{projectTool, `{"weeks":4,"against":"2026-W07"}`}, {projectTool, `{"show_titles":true}`},
		{projectTool, `{"show_projects":1}`}, {projectTool, `{"show_projects":null}`},
		{projectTool, `{"show_projects":false,"show_projects":true}`}, {projectTool, `{"Show_Projects":true}`},
		{projectTool, `{"end_week":"2026-W01","against":"2026-W01"}`}, {projectTool, `{"weeks":13}`},
		{followupTool, `{"show_projects":true}`}, {compareTool, `{"show_projects":true}`},
	}
	for _, tc := range cases {
		if _, err := readOptions(tc.tool, json.RawMessage(tc.input)); err == nil {
			t.Errorf("accepted %q", tc.input)
		}
	}
	for _, tool := range []historyTool{trendsTool, compareTool, followupTool, projectTool} {
		opts, err := readOptions(tool, nil)
		if err != nil || opts.showLabels || opts.query.length < 2 {
			t.Fatal(tool, opts, err)
		}
	}
}

func TestWeeklyArchiveToolsConformToTheSDK(t *testing.T) {
	var doc wire.Manifest
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(manifest, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Contributes.McpTools) != 4 {
		t.Fatal("unexpected tools")
	}
	for _, tool := range doc.Contributes.McpTools {
		if tool.Agents || tool.Access != wire.MCPToolAccessRead || tool.Sensitivity != "high" {
			t.Fatalf("tool grants %+v", tool)
		}
	}
	// CheckMCPTools probes every tool before it returns its host. Expose
	// the service already initialized by testService, whose host implements
	// storage.get (including the not_found response for an empty archive).
	// Calls still go through the real SDK dispatcher and result validation.
	fixture := testService(t, friday)
	program := fixture.program()
	program.Init = func(context.Context, *ext.Init, *ext.Hub) (map[string]any, error) {
		return nil, nil
	}
	exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program))
}

func callHistory(t *testing.T, f *fixture, tool historyTool, raw string) wire.MCPToolCallResult {
	t.Helper()
	var result wire.MCPToolCallResult
	err := f.host.Call("mcp_tools.call", wire.MCPToolCallParams{
		Contribution: wire.MCPToolName(tool), Args: wire.MCPToolArguments(raw),
	}, &result)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(result.Text) == "" {
		t.Fatal("empty result")
	}
	return result
}

func TestReadOnlyArchiveCallsUseNoModelLiveSourcesOrMeetingDetails(t *testing.T) {
	f := testService(t, friday)
	if out := callHistory(t, f, compareTool, `{}`); out.Text != textFor("en", "history_empty") {
		t.Fatal(out.Text)
	}
	for i, lang := range []string{"en", "zh-Hans", "ja", "en"} {
		d := historyReview(friday.AddDate(0, 0, -7*i), lang, i+4, 2)
		d.Title = "Confidential review heading"
		d.Pages[0].Script = strings.Repeat("Private script. ", 5000)
		d.Meeting = &reviewMeeting{State: reviewMeetingStateBooked, TodoID: "private-meeting", At: "2026-12-10T05:00:00Z"}
		if err := f.saveReview(t.Context(), storedReview{reviewData: d}); err != nil {
			t.Fatal(err)
		}
	}
	transactions := len(f.storage.transactions)
	for _, method := range []string{"models.complete", "activity.read", "appointments.availability", "appointments.book", "storage.transaction"} {
		f.host.Answer(method, func(json.RawMessage) (any, error) {
			t.Errorf("unexpected call to %s", method)
			return nil, errors.New("unexpected side effect")
		})
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		f.host.Answer("hub.context", func(json.RawMessage) (any, error) {
			return wire.HubInfo{Locale: lang, Capabilities: []string{"tool_views"}}, nil
		})
		for _, tool := range []historyTool{trendsTool, compareTool, followupTool, projectTool} {
			result := callHistory(t, f, tool, `{}`)
			if len(result.Views) > 0 {
				t.Fatal("default read included a card")
			}
			for _, word := range []string{"Confidential", "Private script", "private-meeting", "Unresolved", "Shared work", "Finished", "Project 0", "{count}", "{metric}"} {
				if strings.Contains(result.Text, word) {
					t.Fatalf("%s: unexpected content %q", tool, word)
				}
			}
			if !strings.Contains(result.Text, "2026-W49") {
				t.Fatalf("%s result %s", tool, result.Text)
			}
			if tool == trendsTool && !strings.Contains(result.Text, textFor(lang, "history_completed")) {
				t.Fatal(result.Text)
			}
		}
		result := callHistory(t, f, followupTool, `{"weeks":4,"show_titles":true}`)
		if len(result.Views) != 1 || strings.Contains(result.Text, "Unresolved") || strings.Contains(result.Text, "Shared work") {
			t.Fatal("labels left the card")
		}
		view := result.Views[0]
		if !view.NoCache {
			t.Fatal("private titles must not be cached by the client")
		}
		if err := wire.CheckAssistantView(&view); err != nil {
			t.Fatal(err)
		}
		if len(wire.Actions(&view)) != 0 || len(view.Sections) != 2 || view.Sections[0].Items[0].Title != "Unresolved 00" ||
			strings.Contains(view.Fallback, "Unresolved") || view.Sections[0].Items[0].Subtitle != "Shared work" {
			t.Fatalf("card %+v", view)
		}
	}
	if len(f.storage.transactions) != transactions {
		t.Fatal("read wrote a new review")
	}
	f.host.Answer("hub.context", func(json.RawMessage) (any, error) { return wire.HubInfo{Locale: "en"}, nil })
	older := callHistory(t, f, followupTool, `{"show_titles":true}`)
	if len(older.Views) != 0 || strings.Contains(older.Text, "Unresolved") || !strings.Contains(older.Text, textFor("en", "history_titles_unavailable")) {
		t.Fatal(older)
	}
}

func TestArchiveToolDenialsNeverEchoStorageErrors(t *testing.T) {
	f := testService(t, friday)
	f.host.Answer("storage.get", func(json.RawMessage) (any, error) {
		return nil, &ext.Error{Code: "permission_denied", Message: "Internal storage detail"}
	})
	for _, tc := range []struct{ method, name, body, code string }{
		{"call", string(compareTool), "{}", "unavailable"},
		{"call", string(compareTool), `{"end_week":null}`, "invalid_params"},
		{"call", "unregistered", "{}", wire.ErrorCodeNoContribution},
		{"do", string(followupTool), "{}", wire.ErrorCodeUnknownMethod},
		{"describe", string(followupTool), "{}", wire.ErrorCodeUnknownMethod},
	} {
		raw := json.RawMessage(fmt.Sprintf(`{"contribution":%q,"args":%s}`, tc.name, tc.body))
		_, err := f.historyCall(t.Context(), tc.method, raw)
		if rpcCode(err) != tc.code || strings.Contains(err.Error(), "Internal storage") {
			t.Fatalf("unexpected error %v", err)
		}
	}
	s := newService()
	if _, err := s.historyCall(t.Context(), "call", json.RawMessage(`{"contribution":"weeklyreview_compare"}`)); rpcCode(err) != "unavailable" {
		t.Fatal(err)
	}
}

func TestArchiveEmptyIndexWithExplicitEndWeekReturnsNoHistory(t *testing.T) {
	f := testService(t, friday)
	for _, tc := range []struct {
		tool historyTool
		args string
	}{
		{compareTool, `{"end_week":"2026-W49","against":"2026-W48"}`},
		{trendsTool, `{"end_week":"2026-W49","weeks":4}`},
		{followupTool, `{"end_week":"2026-W49","weeks":4}`},
		{projectTool, `{"end_week":"2026-W49","against":"2026-W48"}`},
	} {
		out := callHistory(t, f, tc.tool, tc.args)
		if out.Text != textFor("en", "history_empty") {
			t.Errorf("%s %s: got %q, want %q", tc.tool, tc.args, out.Text, textFor("en", "history_empty"))
		}
	}
	// Invalid week bounds on an empty archive must still fail with invalid_params.
	raw := json.RawMessage(`{"contribution":"weeklyreview_trends","args":{"end_week":"0001-W01","weeks":2}}`)
	if _, err := f.historyCall(t.Context(), "call", raw); rpcCode(err) != "invalid_params" {
		t.Fatalf("expected invalid_params for 0001-W01 on empty archive, got %v", err)
	}
}

func TestArchiveMessagesTranslateAllHistoryKeys(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for key, value := range messages["en"] {
			if !strings.HasPrefix(key, "history_") {
				continue
			}
			other := messages[locale][key]
			if strings.TrimSpace(other) == "" {
				t.Errorf("%s missing %s", locale, key)
			}
			fields := func(s string) []string {
				var keys []string
				for _, part := range strings.Split(s, "{")[1:] {
					name, _, _ := strings.Cut(part, "}")
					keys = append(keys, name)
				}
				slices.Sort(keys)
				return keys
			}
			if !slices.Equal(fields(value), fields(other)) {
				t.Errorf("%s %s placeholders", locale, key)
			}
		}
	}
}
