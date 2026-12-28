package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestOnlyFinalNoteCreationSucceedsAcrossTheSDK(t *testing.T) {
	dir := t.TempDir()
	var sent atomic.Int32
	note := createArgs{Path: "Notes/sample.md", Text: strings.Repeat("a", 17000)}
	a := noteReviewApp(t, "", func(path, body string) int {
		if body != note.Text || !strings.HasSuffix(path, note.Path) {
			return http.StatusBadRequest
		}
		sent.Add(1)
		return http.StatusCreated
	})
	cl := a.client
	host := exttest.StartWith(t, manifest, exttest.Serve(t, program(a)), func(p *wire.InitializeParams) {
		p.Extension.DataDir = dir
		p.Plugin.DataDir = dir
	})
	// Initialization without configured credentials leaves a blank
	// connection. Supply the fixture transport only after initialization.
	a.mu.Lock()
	a.client = cl
	a.hub = nil
	a.mu.Unlock()
	encode := func(value any) json.RawMessage {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var prepared wire.ConnectorCallResult
	if err := host.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: connectorID, Name: prepareNoteTool, Args: encode(note)}, &prepared); err != nil {
		t.Fatal(err)
	}
	var plan noteReviewPlan
	if err := json.Unmarshal([]byte(prepared.Text), &plan); err != nil || plan.Parts != 2 || plan.Action != createNoteAction {
		t.Fatal(err, plan)
	}
	for part := 1; part <= plan.Parts; part++ {
		args := encode(reviewArgs(note, plan.Review, part))
		var card wire.ConnectorDescribeResult
		if err := host.Call("connector.actions.describe", wire.ConnectorCallParams{Contribution: connectorID, Name: plan.Action, Args: args}, &card); err != nil ||
			card.Action.Name != createNoteAction || !strings.Contains(card.Summary, note.Path) {
			t.Fatal("missing review card", err)
		}
		var result wire.ConnectorCallResult
		err := host.Call("connector.actions.do", wire.ConnectorDoParams{
			Contribution: connectorID, Name: plan.Action, RequestID: "part-" + strconv.Itoa(part), Args: args,
		}, &result)
		if part == 1 {
			var pending *ext.Error
			if !errors.As(err, &pending) || pending.Code != notePendingCode || sent.Load() != 0 ||
				strings.Contains(err.Error(), plan.Review) || strings.Contains(err.Error(), note.Path) {
				t.Fatal(err)
			}
			var progress wire.ConnectorCallResult
			query := wire.ConnectorCallParams{Contribution: connectorID, Name: noteStatusTool, Args: encode(map[string]string{"review": plan.Review})}
			if err := host.Call("connector.tools.call", query, &progress); err != nil || !strings.Contains(progress.Text, `"next_part":2`) {
				t.Fatal(err, progress)
			}
		} else if err != nil || sent.Load() != 1 || !strings.Contains(result.Text, note.Path) {
			t.Fatal(err, sent.Load())
		}
	}
}
