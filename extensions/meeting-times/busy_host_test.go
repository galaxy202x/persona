package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func importThroughHost(h *exttest.Host, q busyInput) (busyReport, error) {
	raw, err := json.Marshal(q)
	if err != nil {
		return busyReport{}, err
	}
	var result wire.MCPToolCallResult
	err = h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: wire.MCPToolName(busyTool), Args: wire.MCPToolArguments(raw)}, &result)
	if err != nil {
		return busyReport{}, err
	}
	var report busyReport
	err = json.Unmarshal([]byte(result.Text), &report)
	return report, err
}

func TestImportedTimeWorksWithChecksSearchAndWeeklyCalls(t *testing.T) {
	now := instant(t, "2028-01-01T00:00:00Z")
	h := exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program(func() time.Time { return now })))
	people := []participant{{Zone: "UTC"}, {Zone: "Europe/Paris"}}
	checked, err := callAtHost(t, h, checkTool, request{People: people, Start: "2028-03-06T10:00:00Z"})
	if err != nil || checked.Checked == nil || !checked.Checked.Fits {
		t.Fatal(checked, err)
	}
	file, err := callAtHost(t, h, calendarTool, request{People: people, Start: "2028-03-06T10:00:00Z", Title: "Private planning", Preview: checked.Checked.Preview})
	if err != nil || file.Calendar == "" {
		t.Fatal(err)
	}
	q := busyInput{From: "2028-03-06", Calendar: file.Calendar, Days: 10, Zone: "Europe/Paris"}
	got, err := importThroughHost(h, q)
	if err != nil || got.Participant == nil || got.BusyMinutes != 30 || got.Segments != 1 {
		t.Fatal(err, got)
	}
	people[1] = *got.Participant
	clash, err := callAtHost(t, h, checkTool, request{People: people, Start: "2028-03-06T10:10:00Z"})
	if err != nil || clash.Checked == nil || clash.Checked.Fits || clash.Checked.Local[1].Reason != "busy" || clash.Checked.Preview != "" {
		t.Fatal(err, clash)
	}
	next, err := callAtHost(t, h, checkTool, request{People: people, Start: "2028-03-06T10:30:00Z"})
	if err != nil || !next.Checked.Fits {
		t.Fatal(err, next)
	}
	found, err := callAtHost(t, h, findTool, request{People: people, From: q.From, Days: 1, Minutes: 30})
	if err != nil || found.Matches != 13 || found.Coverage[1].Busy != 1 {
		t.Fatal(err, found)
	}
	weekly, err := callSeriesTool(t, h, seriesTool, seriesRequest{seriesRules: seriesRules{People: people, From: q.From, At: "10:00", Count: 2}})
	if err != nil || weekly.Exact != 1 || weekly.Unresolved != 1 || weekly.Dates[0].Requested[0].Selectable || !weekly.Dates[1].Requested[0].Selectable {
		t.Fatal(err, weekly)
	}
}

func TestPrivateSeriesCalendarReturnsOnlyTheSelectedOccurrences(t *testing.T) {
	now := instant(t, "2028-01-01T00:00:00Z")
	h := exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program(func() time.Time { return now })))
	series := weeklyFixture()
	series.Count = 2
	preview, err := callSeriesTool(t, h, seriesTool, series)
	if err != nil {
		t.Fatal(err)
	}
	series.Title, series.Preview = "Private review", preview.Preview
	for _, day := range preview.Dates {
		series.Starts = append(series.Starts, day.Requested[0].Start.Format(time.RFC3339))
	}
	exported, err := callSeriesTool(t, h, seriesCalendarTool, series)
	if err != nil {
		t.Fatal(err)
	}
	got, err := importThroughHost(h, busyInput{From: series.From, Calendar: exported.Calendar, Days: 14, Zone: "America/New_York"})
	if err != nil || got.Participant == nil || got.Segments != 2 || got.BusyMinutes != 60 || got.Events != 2 {
		t.Fatal(err, got)
	}
	for i, hold := range got.Participant.Busy {
		if hold.Start != series.Starts[i] {
			t.Fatal("moved a reviewed start", i, hold)
		}
	}
}

func TestImportHostRejectsOversizedDecodedInputAndLocalizesPrivateErrors(t *testing.T) {
	prefix := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nDTSTART:20280313T150000Z\r\nDURATION:PT30M\r\n"
	suffix := "END:VEVENT\r\nEND:VCALENDAR\r\n"
	for range 9 {
		prefix += "X-MATERIAL:" + strings.Repeat("&", 6900) + "\r\n"
	}
	prefix += "DESCRIPTION:"
	suffix = "\r\n" + suffix
	calendar := prefix + strings.Repeat("&", maxBusyBytes-len(prefix)-len(suffix)) + suffix
	valid := busyInput{Calendar: calendar, Zone: "UTC", From: "2028-03-13", Days: 1}
	h := exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program(time.Now)))
	if got, err := importThroughHost(h, valid); err != nil || got.BusyMinutes != 30 {
		t.Fatal(err, got)
	}
	valid.Calendar = strings.Replace(calendar, "DESCRIPTION:", "DESCRIPTION:x", 1)
	if got, err := importThroughHost(h, valid); err == nil || got.Participant != nil {
		t.Fatal("accepted oversize text")
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		host := exttest.StartWith(t, manifest, exttest.Serve(t, program(time.Now)), func(p *wire.InitializeParams) { p.Hub.Locale = locale })
		var labels map[string]string
		data, err := messages.ReadFile("locales/" + locale + ".json")
		if err != nil || json.Unmarshal(data, &labels) != nil {
			t.Fatal(locale, err)
		}
		q := busyFixture("BEGIN:VEVENT\nSUMMARY:Private title\nRRULE:FREQ=WEEKLY\nEND:VEVENT")
		_, err = importThroughHost(host, q)
		var failure *ext.Error
		if !errors.As(err, &failure) || failure.Message != labels[errBusySeries.Error()] || strings.Contains(err.Error(), "Private") {
			t.Fatal(locale, err)
		}
	}
}

func TestHostPreservesBothOccurrenceOffsetsOfAnAllDayHold(t *testing.T) {
	now := instant(t, "2025-10-01T00:00:00Z")
	h := exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program(func() time.Time { return now })))
	q := islandInput("2025-11-02", 1, dateEvent("20251102", ""))
	got, err := importThroughHost(h, q)
	if err != nil || len(got.Dates) != 1 || got.Dates[0].WindowMinutes != 1500 || got.Participant == nil {
		t.Fatal(got, err)
	}
	p := *got.Participant
	p.Hours = allWeek("00:00", "24:00")
	people := []participant{p, {Zone: "UTC", Hours: allWeek("00:00", "24:00")}}
	for _, start := range []string{"2025-11-02T00:15:00-04:00", "2025-11-02T00:15:00-05:00"} {
		reply, err := callAtHost(t, h, checkTool, request{People: people, Start: start, Minutes: 15})
		if err != nil || reply.Checked == nil || reply.Checked.Fits || reply.Checked.Local[0].Reason != "busy" {
			t.Fatal(start, reply, err)
		}
	}
	next, err := callAtHost(t, h, checkTool, request{People: people, Start: "2025-11-03T00:00:00-05:00", Minutes: 15})
	if err != nil || next.Checked == nil || !next.Checked.Fits {
		t.Fatal(next, err)
	}
}
