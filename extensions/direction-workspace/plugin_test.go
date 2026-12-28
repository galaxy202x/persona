package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSDKContract(t *testing.T) {
	exttest.Check(t, manifest, exttest.Serve(t, program()))
	exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program()))
}

func TestToolsAndPage(t *testing.T) {
	s := store(t.TempDir())
	h := exttest.StartWith(t, manifest, exttest.Serve(t, program()), func(p *wire.InitializeParams) {
		p.Extension.DataDir = string(s)
		p.Hub.Locale = "en"
	})
	run := func(op, input string) any { return command(t, s, op, "walk", input) }
	run("create", `{"title":"Weekend walk"}`)
	run("current", `{"text":"Meet at the trailhead"}`)
	run("decision", `{"id":"route","text":"River path","status":"confirmed","reason":"Less traffic"}`)
	run("artifact", `{"id":"guide","summary":"Trail map","source":"guide","status":"ready","date":"2026-01-02"}`)
	key := run("handoff", `{"scope":"route","brief":"Find the trail"}`).(access)
	run("bind", `{"project_id":"park"}`)
	project := run("publish", `{"project_id":"park","binding_revision":1,"brief":"Weekend plan"}`).(access)
	args := func(v any) wire.MCPToolArguments { return encoded(t, v) }
	call := func(name wire.MCPToolName, k access) string {
		var reply wire.MCPToolCallResult
		check(t, h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: name, Args: args(k)}, &reply))
		return reply.Text
	}
	if !strings.Contains(call(handoffTool, key), "Find the trail") || !strings.Contains(call(projectionTool, project), "Weekend plan") {
		t.Fatal("missing brief")
	}
	c := proposal{key, candidate{ID: "idea", Kind: "draft", Text: "Private suggestion"}}
	params := wire.MCPToolCallParams{Contribution: candidateTool, Args: args(c)}
	var card wire.MCPToolDescribeResult
	if h.Call("mcp_tools.call", params, nil) == nil {
		t.Fatal("write via read")
	}
	check(t, h.Call("mcp_tools.describe", params, &card))
	if !strings.Contains(card.Summary, c.Text) || strings.Contains(card.Summary, key.Code) || len(load(t, s, "walk").Candidates) != 0 {
		t.Fatal("incorrect preview")
	}
	do := wire.MCPToolDoParams{Contribution: candidateTool, RequestID: "approved", Args: params.Args}
	var result wire.MCPToolCallResult
	check(t, h.Call("mcp_tools.do", do, &result))
	if h.Call("mcp_tools.do", do, &result) == nil || len(load(t, s, "walk").Candidates) != 1 {
		t.Fatal("duplicate submission")
	}
	if strings.Contains(call(projectionTool, project), "Private") || strings.Contains(call(handoffTool, key), "Private") {
		t.Fatal("exposed candidate")
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		var raw json.RawMessage
		check(t, h.Call("ui.render", wire.UIParams{Contribution: "workspace", Placement: "extension_page", Size: wire.SizeFull, UIVersion: 5, Locale: locale, Platform: wire.PlatformWeb}, &raw))
		check(t, exttest.CheckView(raw, false))
		for _, part := range []string{wordsFor(locale).title, "Meet at the trailhead", "River path", "Trail map"} {
			if !strings.Contains(string(raw), part) {
				t.Fatal(string(raw))
			}
		}
		if strings.Contains(string(raw), "Private suggestion") || strings.Contains(string(raw), key.Code) {
			t.Fatal("private content on page")
		}
	}
	run("revoke", `{"scope":"route"}`)
	do.RequestID = "next"
	c.ID = "next"
	do.Args = args(c)
	if h.Call("mcp_tools.do", do, &result) == nil {
		t.Fatal("revoked worker submitted")
	}
	run("unpublish", "")
	if h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: projectionTool, Args: args(project)}, &result) == nil {
		t.Fatal("read revoked projection")
	}
}

func TestWorkspaceProjectPublication(t *testing.T) {
	s := store(t.TempDir())
	h := exttest.StartWith(t, manifest, exttest.Serve(t, program()), func(p *wire.InitializeParams) {
		p.Extension.DataDir = string(s)
	})
	read := func() string {
		t.Helper()
		var raw json.RawMessage
		check(t, h.Call("mcp_tools.experimental_project_context", map[string]string{"contribution": projectionTool}, &raw))
		return string(raw)
	}
	run := func(op, input string) any { return command(t, s, op, "walk", input) }
	run("create", `{"title":"Private title"}`)
	run("bind", `{"project_id":"park"}`)
	run("current", `{"text":"Private draft"}`)
	run("decision", `{"id":"a","text":"River path","status":"confirmed","reason":"Private reason"}`)
	run("decision", `{"id":"b","text":"Private proposal","status":"proposed","reason":"Pending"}`)
	run("artifact", `{"id":"map","summary":"Trail map","source":"Private path","status":"ready","date":"2026-01-02","public":true}`)
	run("artifact", `{"id":"note","summary":"Private notes","source":"Notes","status":"new","date":"2026-01-02"}`)
	key := run("handoff", `{"scope":"worker","brief":"Private task"}`).(access)
	check(t, s.update("walk", false, func(w *workspace) error {
		return w.submit(key, candidate{ID: "idea", Kind: "draft", Text: "Private candidate"})
	}))
	const onlyBearer = `{"project_id":"park","binding_revision":1,"brief":"Private grant"}`
	const shared = `{"project_id":"park","binding_revision":1,"brief":"Weekend","decision_ids":["a"],"artifact_ids":["map"],"share_with_kb":true}`
	run("publish", onlyBearer)
	if strings.Contains(read(), "walk") {
		t.Fatal("a bearer grant did not authorize KB sharing")
	}
	grant := run("publish", shared).(access)
	raw := read()
	for _, want := range []string{"Weekend", "River path", "Trail map", `"authorized":true`, `"binding_revision":1`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("missing %s", want)
		}
	}
	for _, secret := range []string{"Private", grant.Code, digest(grant.Code), key.Code, "candidates", "source"} {
		if strings.Contains(raw, secret) {
			t.Fatal("private workspace data in host response")
		}
	}
	if h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: projectionTool, Args: wire.MCPToolArguments(`{}`)}, nil) == nil {
		t.Fatal("ordinary MCP read bypassed its grant")
	}
	run("publish", onlyBearer)
	if strings.Contains(read(), "walk") {
		t.Fatal("republishing retained sharing")
	}
	run("publish", shared)
	run("unpublish", "")
	if strings.Contains(read(), "walk") {
		t.Fatal("revoked publication")
	}
	run("publish", shared)
	run("decision", `{"id":"c","text":"Private replacement","reason":"Shorter","status":"confirmed","supersedes_id":"a"}`)
	if got := read(); strings.Contains(got, "River path") || strings.Contains(got, "Private") || !strings.Contains(got, "Weekend") {
		t.Fatal("unexpected replacement visibility")
	}
	run("bind", `{"project_id":"lake"}`)
	run("bind", `{"project_id":"park"}`)
	if strings.Contains(read(), "walk") {
		t.Fatal("rebind restored an old approval")
	}
}
