package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func callIndividuals(t *testing.T, host *exttest.Host, name string, q individualRequest) (individualReport, error) {
	t.Helper()
	args := wire.MCPToolArguments(individualJSON(t, q))
	var response wire.MCPToolCallResult
	err := host.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: wire.MCPToolName(name), Args: args}, &response)
	if err != nil {
		return individualReport{}, err
	}
	var report individualReport
	if err := json.Unmarshal([]byte(response.Text), &report); err != nil {
		t.Fatal(err)
	}
	return report, nil
}

func TestIndividualExportUsesOnlySelectedSessionTitles(t *testing.T) {
	now := instant(t, "2028-02-26T00:00:00Z")
	host := exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program(func() time.Time { return now })))
	q := interviews()
	q.People[0].Label = "Private organizer"
	q.People[1].Label = "Private guest"
	plan, err := callIndividuals(t, host, individualTool, q)
	if err != nil || len(plan.Sessions) != 2 || plan.Preview == "" {
		t.Fatal(plan, err)
	}
	q.Preview = plan.Preview
	q.Selected = []chosenSession{{2, "Second, private; " + strings.Repeat("🌍", 23)}, {3, "Early"}}
	out, err := callIndividuals(t, host, individualCalendarTool, q)
	if err != nil || !slices.Equal(out.Exported, []int{3, 2}) {
		t.Fatal(err, out)
	}
	var ids []string
	for _, line := range strings.Split(out.Calendar, "\r\n") {
		if len(line) > 75 || !utf8.ValidString(line) {
			t.Fatal("invalid fold", line)
		}
		if strings.HasPrefix(line, "UID:") {
			ids = append(ids, line)
		}
	}
	unfolded := strings.ReplaceAll(out.Calendar, "\r\n ", "")
	if len(ids) != 2 || ids[0] == ids[1] || strings.Count(unfolded, "CLASS:PRIVATE") != 2 ||
		!strings.Contains(unfolded, "DTSTART:20280228T090000Z\r\nDTEND:20280228T093000Z\r\nCLASS:PRIVATE\r\nSUMMARY:Early") ||
		!strings.Contains(unfolded, `SUMMARY:Second\, private\; `+strings.Repeat("🌍", 23)) {
		t.Fatal(unfolded)
	}
	for _, forbidden := range []string{"Private organizer", "Private guest", "UTC", "ATTENDEE", "ORGANIZER", "METHOD:", "VALARM", "URL:"} {
		if strings.Contains(unfolded, forbidden) {
			t.Fatal(forbidden)
		}
	}
	q.Selected = []chosenSession{{2, "Revised title"}}
	subset, err := callIndividuals(t, host, individualCalendarTool, q)
	if err != nil || !slices.Equal(subset.Exported, []int{2}) || !strings.Contains(subset.Calendar, ids[1]) ||
		strings.Contains(subset.Calendar, ids[0]) || strings.Contains(subset.Calendar, "Early") ||
		!strings.Contains(subset.Calendar, "SUMMARY:Revised title") {
		t.Fatal(err, subset)
	}
}

func TestIndividualExportRejectsChangesAndCompetitorsAtomically(t *testing.T) {
	now := instant(t, "2028-02-26T00:00:00Z")
	proposal := func() individualRequest {
		q := interviews()
		q.Preview = oneDayAgenda(t, q).Preview
		q.Selected = []chosenSession{{2, "Later"}, {3, "Earlier"}}
		return q
	}
	for _, change := range []func(*individualRequest){
		func(q *individualRequest) { q.Preview = "" }, func(q *individualRequest) { q.Preview = strings.Repeat("0", 64) },
		func(q *individualRequest) { q.Selected = nil }, func(q *individualRequest) { q.Selected[0].Guest = 1 },
		func(q *individualRequest) { q.Selected[1].Guest = 2 }, func(q *individualRequest) { q.Selected[1].Guest = 4 },
		func(q *individualRequest) { q.Selected[0].Title = " " }, func(q *individualRequest) { q.Selected[1].Title = "bad\nATTENDEE" },
		func(q *individualRequest) { q.Selected[1].Title = strings.Repeat("a", 101) },
		func(q *individualRequest) { q.Gap = 1 }, func(q *individualRequest) { q.Minutes[0]-- },
		func(q *individualRequest) { q.Priority = []int{3} }, func(q *individualRequest) { q.People[1].Label = "Different" },
		func(q *individualRequest) { q.People[2].DaysOff = []string{q.From} },
		func(q *individualRequest) { q.People[1], q.People[2] = q.People[2], q.People[1] },
	} {
		q := proposal()
		change(&q)
		out, err := calculateIndividuals(t.Context(), individualCalendarTool, individualJSON(t, q), now)
		if !errors.Is(err, errIndividualSelection) || len(out.Exported) > 0 || out.Calendar != "" {
			t.Fatal(err, out)
		}
	}
	q := proposal()
	q.Gap = 1
	partial := oneDayAgenda(t, individualRequest{individualRules: q.individualRules})
	q.Preview = partial.Preview
	if out, err := calculateIndividuals(t.Context(), individualCalendarTool, individualJSON(t, q), now); err != errIndividualSelection || out.Calendar != "" {
		t.Fatal("export included a competing session", err, out)
	}
	q.Selected = []chosenSession{{3, "Scheduled only"}}
	if out, err := calculateIndividuals(t.Context(), individualCalendarTool, individualJSON(t, q), now); err != nil ||
		!slices.Equal(out.Exported, []int{3}) || out.Complete {
		t.Fatal("valid subset rejected", err, out)
	}
	q = proposal()
	expired := instant(t, "2028-02-28T09:00:01Z")
	if out, err := calculateIndividuals(t.Context(), individualCalendarTool, individualJSON(t, q), expired); err != errIndividualSelection || out.Calendar != "" {
		t.Fatal("expired preview accepted", err, out)
	}
}

func TestIndividualHostErrorsUseTheCurrentLanguage(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		h := exttest.StartWith(t, manifest, exttest.Serve(t, program(time.Now)), func(init *wire.InitializeParams) { init.Hub.Locale = lang })
		data, err := messages.ReadFile("locales/" + lang + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var labels map[string]string
		if err := json.Unmarshal(data, &labels); err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{individualTool, individualCalendarTool} {
			q := interviews()
			q.People[1].Label = "Private guest"
			code, want := "conflict", errIndividualSelection
			if tool == individualTool {
				q.Gap = 121
				code, want = "invalid_params", errIndividual
			}
			_, err := callIndividuals(t, h, tool, q)
			var failure *ext.Error
			if !errors.As(err, &failure) || failure.Code != code || failure.Message != labels[want.Error()] || strings.Contains(err.Error(), "Private guest") {
				t.Fatal(lang, err)
			}
		}
	}
}

func TestSevenGuestOutputFitsHostAndIncludesEverySelection(t *testing.T) {
	now := instant(t, "2028-02-01T00:00:00Z")
	host := exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program(func() time.Time { return now })))
	q := interviews()
	q.People = nil
	q.Minutes = nil
	for range maxPeople {
		q.People = append(q.People, participant{Zone: "UTC", Label: strings.Repeat("&", 32)})
	}
	plan, err := callIndividuals(t, host, individualTool, q)
	if err != nil || !plan.Complete || len(plan.Sessions) != 7 {
		t.Fatal(err, plan)
	}
	q.Preview = plan.Preview
	for guest := 2; guest <= 8; guest++ {
		q.Selected = append(q.Selected, chosenSession{guest, strings.Repeat("&", 100)})
	}
	out, err := callIndividuals(t, host, individualCalendarTool, q)
	if err != nil || len(out.Exported) != 7 || strings.Count(out.Calendar, "BEGIN:VEVENT") != 7 {
		t.Fatal(err, out)
	}
}
