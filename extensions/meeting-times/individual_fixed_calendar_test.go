package main

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestFixedIdentityBoundToThePreviewButNotAnExtraCalendarEvent(t *testing.T) {
	q := interviews()
	q.People[0].Label = "Private organizer"
	q.People[1].Label = "Private guest"
	now := instant(t, "2028-02-26T00:00:00Z")
	host := exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program(func() time.Time { return now })))
	before, err := callIndividuals(t, host, individualTool, q)
	if err != nil || !before.Complete {
		t.Fatal(err, before)
	}
	export := q
	export.Preview = before.Preview
	export.Selected = []chosenSession{{2, "Later"}, {3, "Earlier"}}
	first, err := callIndividuals(t, host, individualCalendarTool, export)
	if err != nil || len(seriesUIDs(first.Calendar)) != 2 {
		t.Fatal(err, first)
	}
	q.Fixed = []fixedSession{
		{2, "2028-02-28T09:30:00Z"}, {3, "2028-02-28T09:00:00Z"},
	}
	held, err := callIndividuals(t, host, individualTool, q)
	if err != nil || !held.Complete || held.Fixed != 2 || held.Preview == before.Preview {
		t.Fatal(held, err)
	}
	export.Fixed = slices.Clone(q.Fixed)
	if out, err := callIndividuals(t, host, individualCalendarTool, export); err == nil || out.Calendar != "" {
		t.Fatal("old preview accepted changed constraints")
	}
	export.Preview = held.Preview
	export.Fixed = []fixedSession{
		{3, "2028-02-28T10:00:00+01:00"}, {2, "2028-02-28T04:30:00-05:00"},
	}
	again, err := callIndividuals(t, host, individualCalendarTool, export)
	if err != nil || first.Calendar != again.Calendar || !slices.Equal(again.Exported, []int{3, 2}) ||
		strings.Contains(again.Calendar, "Private") || strings.Contains(again.Calendar, "ATTENDEE") {
		t.Fatal(again, err)
	}
	export.Selected = export.Selected[:1]
	subset, err := callIndividuals(t, host, individualCalendarTool, export)
	if err != nil || !slices.Equal(seriesUIDs(subset.Calendar), seriesUIDs(first.Calendar)[1:]) ||
		strings.Contains(subset.Calendar, "Earlier") {
		t.Fatal(subset, err)
	}
	export.Fixed = nil
	if out, err := callIndividuals(t, host, individualCalendarTool, export); err == nil || out.Calendar != "" {
		t.Fatal("dropped commitments exported")
	}
}

func TestFixedSessionsLocalizeMalformedRequestsAndKeepSchemasAligned(t *testing.T) {
	var m struct {
		Contributes struct {
			Tools []struct {
				ID          string `json:"id"`
				Description string `json:"description"`
				Schema      struct {
					Properties map[string]any `json:"properties"`
				} `json:"input_schema"`
			} `json:"mcp_tools"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	schemas := map[string]any{}
	for _, tool := range m.Contributes.Tools {
		if tool.ID == individualTool || tool.ID == individualCalendarTool {
			schemas[tool.ID] = tool.Schema.Properties["fixed_sessions"]
			if !strings.Contains(tool.Description, "fixed_sessions") {
				t.Fatal(tool.ID)
			}
		} else if tool.Schema.Properties["fixed_sessions"] != nil {
			t.Fatal("unexpected scope", tool.ID)
		}
	}
	if schemas[individualTool] == nil || !reflect.DeepEqual(schemas[individualTool], schemas[individualCalendarTool]) {
		t.Fatal("fixed appointment schemas disagree")
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		h := exttest.StartWith(t, manifest, exttest.Serve(t, program(time.Now)), func(p *wire.InitializeParams) { p.Hub.Locale = locale })
		raw, err := messages.ReadFile("locales/" + locale + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var text map[string]string
		if err := json.Unmarshal(raw, &text); err != nil {
			t.Fatal(err)
		}
		q := fixedAgenda()
		q.Fixed[0].Start = "private invalid time"
		_, err = callIndividuals(t, h, individualTool, q)
		var failure *ext.Error
		if !errors.As(err, &failure) || failure.Code != "invalid_params" || failure.Message != text[errFixedSession.Error()] ||
			strings.Contains(err.Error(), "private") {
			t.Fatal(locale, err)
		}
	}
}
