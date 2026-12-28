package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSeriesProgressAtHostIsScopedAndReadOnly(t *testing.T) {
	a := newApp()
	h := exttest.StartWith(t, manifest, exttest.Serve(t, program(a)), func(p *wire.InitializeParams) {
		p.Extension.DataDir = t.TempDir()
		p.Plugin.DataDir = p.Extension.DataDir
	})
	a.install(newClient("https://media.example.com", testToken), nil, newWriteStore(""))
	seriesDoer(t, a, func(r *http.Request) any {
		switch r.URL.Path {
		case "/Users/Me":
			return map[string]string{"Id": userID}
		case "/Users/" + userID + "/Items/" + itemID:
			return map[string]string{"Id": itemID, "Type": "Series"}
		case "/Shows/" + itemID + "/Episodes":
			item := seriesFixtureItem(1, 1, 20, 3, false)
			item["SeriesId"] = itemID
			return playPage(0, 1, item)
		default:
			t.Error("unexpected endpoint", r.URL.Path)
			return nil
		}
	})
	args := viewingInput(t, map[string]any{"minutes": 20})
	var result wire.ConnectorCallResult
	err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: connectorID, Name: seriesTool, Args: args}, &result)
	if err != nil {
		t.Fatal(err)
	}
	var plan seriesReport
	if json.Unmarshal([]byte(result.Text), &plan) != nil || plan.Plan == nil || plan.Plan.UsedSeconds != 17*60 ||
		plan.Plan.FreeSeconds != 180 || strings.Contains(result.Text, "Private") || strings.Contains(result.Text, "private-folder") ||
		len(actionTools) != 1 || actionTools[0].Name != "jellyfin_set_favorite" {
		t.Fatal(result)
	}
}
