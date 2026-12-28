package main

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestCompileProgramRejectsOversizedInputs(t *testing.T) {
	if _, err := CompileProgram(CompileInput{Query: strings.Repeat("a", maxQueryRunes)}); err != nil {
		t.Fatalf("query at the limit refused: %v", err)
	}
	if _, err := CompileProgram(CompileInput{Query: strings.Repeat("a", maxQueryRunes+1)}); err == nil {
		t.Fatal("oversized natural query was accepted")
	}

	// A compiled listing from a long page query exceeds the recipe code limit but must still compile for history
	// reruns and long CJK code forms.
	longQuery := strings.Repeat("\u957f", maxPageQueryRunes)
	prog, err := CompileProgram(CompileInput{Query: longQuery, Scope: "conversation"})
	if err != nil {
		t.Fatalf("long page query refused: %v", err)
	}
	if len(prog.CodeListing) <= maxCodeLen {
		t.Fatalf("fixture listing length = %d, want above %d", len(prog.CodeListing), maxCodeLen)
	}
	if _, err := CompileProgram(CompileInput{Code: prog.CodeListing, Scope: prog.Scope}); err != nil {
		t.Fatalf("history rerun of a long compiled listing refused: %v", err)
	}
	longCJKCode := `scan_sessions(query="` + strings.Repeat("\u957f", maxPageQueryRunes) + `", scope="conversation")`
	if len(longCJKCode) <= maxCodeLen {
		t.Fatalf("fixture code length = %d, want above %d", len(longCJKCode), maxCodeLen)
	}
	if _, err := CompileProgram(CompileInput{Code: longCJKCode}); err != nil {
		t.Fatalf("long CJK code form refused: %v", err)
	}
	if _, err := CompileProgram(CompileInput{Recipe: &Recipe{
		ID: "r", Name: "n", Scope: "conversation",
		Code: `scan_sessions(query="` + strings.Repeat("a", maxCodeLen) + `")`,
	}}); err == nil {
		t.Fatal("oversized recipe code was accepted")
	}

	for _, field := range []struct {
		name string
		in   CompileInput
	}{
		{"project", CompileInput{Query: "alpha", Project: strings.Repeat("p", maxFilterRunes+1)}},
		{"harness", CompileInput{Query: "alpha", Harness: strings.Repeat("h", maxFilterRunes+1)}},
		{"model", CompileInput{Query: "alpha", Model: strings.Repeat("m", maxFilterRunes+1)}},
		{"since", CompileInput{Query: "alpha", Since: strings.Repeat("s", maxFilterRunes+1)}},
		{"machine", CompileInput{Query: "alpha", Machine: strings.Repeat("x", maxFilterRunes+1)}},
		{"project_key", CompileInput{Query: "alpha", ProjectKey: strings.Repeat("k", maxFilterRunes+1)}},
	} {
		if _, err := CompileProgram(field.in); err == nil {
			t.Fatalf("oversized %s filter was accepted", field.name)
		}
	}
	if _, err := CompileProgram(CompileInput{Query: "alpha", Project: strings.Repeat("p", maxFilterRunes)}); err != nil {
		t.Fatalf("filter at the limit refused: %v", err)
	}

	// Recipe descriptions are capped like the page form and MCP tool arguments.
	st := &State{Recipes: []*Recipe{}}
	if _, err := st.upsertRecipe(RecipeInput{
		ID: "ok", Name: "n", Description: strings.Repeat("a", maxDescriptionRunes+1), Code: `scan_sessions(query="x")`,
	}, t0); err == nil {
		t.Fatal("oversized recipe description was accepted")
	}
	if _, err := st.upsertRecipe(RecipeInput{
		ID: "ok", Name: "n", Description: strings.Repeat("a", maxDescriptionRunes), Code: `scan_sessions(query="x")`,
	}, t0); err != nil {
		t.Fatalf("description at the limit refused: %v", err)
	}

	// MCP and HTTP surfaces reject oversized external code and queries instead of storing them in history.
	bigCode := `scan_sessions(query="` + strings.Repeat("a", maxExternalCodeBytes) + `")`
	m := &mcpServer{store: newStore(t.TempDir())}
	if _, err := m.call("sac_execute", map[string]any{"query": strings.Repeat("a", maxQueryRunes+1)}); err == nil {
		t.Fatal("MCP accepted an oversized query")
	}
	if _, err := m.call("sac_execute", map[string]any{"code": bigCode}); err == nil {
		t.Fatal("MCP accepted oversized code")
	}
	if _, err := m.call("sac_execute", map[string]any{"query": bigCode}); err == nil {
		t.Fatal("MCP accepted oversized pipeline query")
	}
	if _, err := m.call("sac_session_search", map[string]any{"query": bigCode}); err == nil {
		t.Fatal("MCP session search accepted oversized pipeline query")
	}
	if _, err := m.call("sac_recipe_upsert", map[string]any{
		"id": "mcp-long", "name": "n", "description": strings.Repeat("a", maxDescriptionRunes+1), "code": `scan_sessions(query="x")`,
	}); err == nil {
		t.Fatal("MCP accepted an oversized recipe description")
	}

	a := newApp(t.TempDir())
	a.now = func() time.Time { return t0 }
	h := a.handler()
	code, out := get(t, h, "GET", "/search/hub/all/conversation?q="+url.QueryEscape(strings.Repeat("a", maxQueryRunes+1)))
	if code != 400 || out["code"] != "invalid_program" {
		t.Fatalf("HTTP oversized query = %d %v", code, out)
	}
	code, out = get(t, h, "GET", "/search/hub/all/conversation?code="+url.QueryEscape(bigCode))
	if code != 400 || out["code"] != "invalid_program" {
		t.Fatalf("HTTP oversized code = %d %v", code, out)
	}

	// Page actions reject oversized pipeline-looking queries before they can reach history or state.
	for _, action := range []string{"search", "pivot-query"} {
		a := newApp(t.TempDir())
		a.now = func() time.Time { return t0 }
		if _, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			UIVersion: 6, Action: action, Values: map[string]string{"q": bigCode},
		}}); err == nil {
			t.Fatalf("page action %s accepted oversized pipeline query", action)
		}
	}
}
