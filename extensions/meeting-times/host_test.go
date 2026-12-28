package main

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func callAtHost(t *testing.T, h *exttest.Host, name string, q request) (report, error) {
	t.Helper()
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	var result wire.MCPToolCallResult
	err = h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: wire.MCPToolName(name), Args: wire.MCPToolArguments(raw)}, &result)
	if err != nil {
		return report{}, err
	}
	var r report
	if err := json.Unmarshal([]byte(result.Text), &r); err != nil {
		t.Fatal(err)
	}
	return r, nil
}

func TestMeetingTimeHostDiscoveryThroughExport(t *testing.T) {
	now := instant(t, "2028-02-26T00:00:00Z")
	h := exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program(func() time.Time { return now })))
	people := []participant{
		{Label: "Private group one", Zone: "Europe/Paris"},
		{Label: "Private group two", Zone: "America/New_York", Hours: allWeek("08:00", "18:00")},
	}
	r, err := callAtHost(t, h, findTool, request{From: "2028-02-28", Days: 1, People: people, Minutes: 45})
	if err != nil || r.Matches < 1 || len(r.Choices) == 0 {
		t.Fatal(r, err)
	}
	first := r.Choices[0]
	check := request{People: people, Minutes: 45, Start: first.Start.Format(time.RFC3339)}
	compared, err := callAtHost(t, h, checkTool, check)
	if err != nil || compared.Checked == nil || compared.Checked.Preview != first.Preview || !compared.Checked.Fits {
		t.Fatal(err, compared)
	}
	check.Title = "Planning, tasks; next\\steps " + strings.Repeat("🌏", 15)
	check.Preview = first.Preview
	saved, err := callAtHost(t, h, calendarTool, check)
	if err != nil || saved.Calendar == "" || saved.Checked == nil || !saved.Checked.Start.Equal(first.Start) {
		t.Fatal(err, saved)
	}
	for _, line := range strings.Split(saved.Calendar, "\r\n") {
		if len(line) > 75 || !utf8.ValidString(line) || strings.ContainsAny(line, "\r\n") {
			t.Fatal("invalid calendar line", line)
		}
	}
	plain := strings.ReplaceAll(saved.Calendar, "\r\n ", "")
	for _, want := range []string{"BEGIN:VCALENDAR\r\n", "BEGIN:VEVENT\r\n", "CLASS:PRIVATE", "DTSTAMP:20280226T000000Z",
		"DTSTART:" + first.Start.UTC().Format("20060102T150405Z"),
		"DTEND:" + first.End.UTC().Format("20060102T150405Z"),
		`SUMMARY:Planning\, tasks\; next\\steps ` + strings.Repeat("🌏", 15), "END:VEVENT\r\nEND:VCALENDAR\r\n"} {
		if !strings.Contains(plain, want) {
			t.Errorf("missing %q in %q", want, plain)
		}
	}
	for _, secret := range []string{"Private group", "Europe/Paris", "America/New_York", "ATTENDEE", "ORGANIZER", "VALARM", "METHOD:", "URL:"} {
		if strings.Contains(plain, secret) {
			t.Fatal("calendar contains personal or external data", secret)
		}
	}
	check.People[0].DaysOff = []string{"2028-02-28"}
	if _, err := callAtHost(t, h, calendarTool, check); err == nil {
		t.Fatal("changed availability reused the original preview")
	}
}

func TestMeetingToolMetadataMatchesThePackagedProgram(t *testing.T) {
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatal(err)
	}
	var runtime struct {
		ID          string
		Version     string
		Activation  []string        `json:"activation_events"`
		Permissions json.RawMessage `json:"permissions"`
		Contributes struct {
			Tools []struct {
				ID     string
				Access string
				Input  map[string]any `json:"input_schema"`
			} `json:"mcp_tools"`
		}
	}
	if err := json.Unmarshal(manifest, &runtime); err != nil {
		t.Fatal(err)
	}
	prog := program(time.Now)
	if prog.ID != runtime.ID || prog.Version != runtime.Version || runtime.ID != "meeting-times" ||
		!slices.Equal(runtime.Activation, []string{"on_call"}) || runtime.Permissions != nil ||
		len(prog.Namespaces) != 1 || len(prog.UI) != 0 {
		t.Fatal("unexpected privileges or version", runtime)
	}
	expected := []string{findTool, checkTool, calendarTool, seriesTool, seriesCalendarTool, busyTool, individualTool, individualCalendarTool}
	if len(runtime.Contributes.Tools) != len(expected) {
		t.Fatal(runtime.Contributes)
	}
	var participants any
	for i, tool := range runtime.Contributes.Tools {
		if tool.ID != expected[i] || tool.Access != "read" || tool.Input["additionalProperties"] != false {
			t.Fatal(tool)
		}
		fields := tool.Input["properties"].(map[string]any)
		if i == 0 {
			participants = fields["participants"]
		}
		if tool.ID == busyTool {
			if fields["participants"] != nil || fields["icalendar"] == nil || fields["zone"] == nil || fields["from"] == nil {
				t.Fatal("missing calendar import fields", fields)
			}
			continue
		}
		if !reflect.DeepEqual(participants, fields["participants"]) {
			t.Fatal("input schedules differ", tool.ID)
		}
	}
}

func TestMeetingRefusalsUseTheCurrentLanguageAndOmitPrivateLabels(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		data, err := messages.ReadFile("locales/" + lang + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var labels map[string]string
		if err := json.Unmarshal(data, &labels); err != nil {
			t.Fatal(err)
		}
		for _, code := range []error{errInput, errWindow, errZone, errInstant, errSelection, errScope, errSeries, errSeriesSelection, errBusyFormat, errBusyLimit, errBusySeries, errBusyClock, errBusyRange, errIndividual, errIndividualSelection, errFixedSession} {
			if labels[code.Error()] == "" {
				t.Error(lang, code)
			}
		}
		h := exttest.StartWith(t, manifest, exttest.Serve(t, program(time.Now)), func(p *wire.InitializeParams) { p.Hub.Locale = lang })
		_, err = callAtHost(t, h, findTool, request{People: []participant{{Zone: "UTC"}, {Zone: "private-zone"}}, From: "2028-02-28"})
		var failure *ext.Error
		if !errors.As(err, &failure) || failure.Message != labels["zone"] || strings.Contains(err.Error(), "private-zone") {
			t.Errorf("unlocalized or unredacted refusal for %s: %v", lang, err)
		}
	}
}
