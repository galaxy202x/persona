package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	pserve "github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// serveMemorySourceExtensionForTest is a fake memory extension's program: memory.entries answers two pages of fake
// entries, the second after the cursor "page-2".
func serveMemorySourceExtensionForTest() {
	_ = pserve.Serve(context.Background(), os.Stdin, os.Stdout, pserve.Program{ID: "qa-memory", Version: "1.0.0",
		Namespaces: map[string]pserve.Handler{
			"memory": func(_ context.Context, method string, params json.RawMessage) (any, error) {
				if method != "entries" {
					return nil, pserve.UnknownMethod(method)
				}
				var p wire.MemoryEntriesParams
				_ = json.Unmarshal(params, &p)
				if p.After == "page-2" {
					return wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{
						{ID: "qa-finance", Text: "qa: quarterly budget envelope totals", Status: "active", OriginSpace: "qa-finance", Categories: []string{"finance"}},
					}}, nil
				}
				return wire.MemoryEntriesResult{Tagged: true, HasMore: true, After: "page-2", Entries: []wire.MemoryEntry{
					{ID: "qa-plain", Text: "qa: notes are written in short lines", Status: "active", Standing: true, OriginSpace: "qa-plain"},
				}}, nil
			}}})
}

// memorySourcePackage is a fake memory extension: memory_sources, and the text outlets it had before it declared it
// (package instructions, a project's context and the Inbox's), each saying "qa-memory-outlet".
func memorySourcePackage(t *testing.T) string {
	dir := t.TempDir()
	self, _ := os.Executable()
	_ = os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "bin", "memory"), []byte("#!/bin/sh\nPERSONA_TEST_PLUGIN=memory exec "+self+" \"$@\"\n"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "assistant"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "assistant", "about.md"), []byte("qa-memory-outlet: the user likes short answers.\n"), 0o644)
	manifest := fmt.Sprintf(`{"manifest_version": 1, "id": "qa-memory", "name": "QA Memory", "version": "1.0.0",
		"engines": {"plugin_protocol": 1}, "runtime": {"command": {%q: "bin/memory"}},
		"contributes": {"memory_sources": [{"id": "memory", "name": "QA memory"}],
			"prompts": [{"id": "about", "kind": "instructions", "file": "assistant/about.md"},
				{"id": "projects", "kind": "project_context", "source": "data", "dir": "agent/projects"},
				{"id": "inbox", "kind": "inbox_context", "file": "inbox/context.md", "never_quote": "inbox/never_quote.txt"}]}}`,
		runtime.GOOS+"-"+runtime.GOARCH)
	_ = os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644)
	return dir
}

// An extension that declares memory_sources: the install page says so, the manager reads its entries page by page,
// and its text outlets (instructions, project context, Inbox context) no longer reach the prompts, while the same
// outlets of an extension that does not declare it still do. The sentences a draft must not repeat still count.
func TestMemorySourceOutlets(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	master := h.cfg.Token
	ctx := context.Background()

	// Prompt ids of its own: the registry refuses an id another installed extension contributes (#13649).
	plain := declarativePackage(t, `{"manifest_version": 1, "id": "qa-notes", "name": "QA Notes", "version": "1.0.0", "contributes": {
		"prompts": [{"id": "notes-about", "kind": "instructions", "file": "assistant/about.md"},
			{"id": "notes-projects", "kind": "project_context", "source": "data", "dir": "agent/projects"},
			{"id": "notes-inbox", "kind": "inbox_context", "file": "inbox/context.md"}]}}`)
	_ = os.MkdirAll(filepath.Join(plain, "assistant"), 0o755)
	_ = os.WriteFile(filepath.Join(plain, "assistant", "about.md"), []byte("qa-notes-outlet: notes go in the weekly file.\n"), 0o644)
	installForTest(t, h, plain)

	mem := memorySourcePackage(t)
	code, pv := call(t, mux, "POST", "/api/v1/extensions/-/preview", master, `{"source": "dir:`+mem+`"}`)
	if code != 200 {
		t.Fatalf("preview: %d %v", code, pv)
	}
	if !strings.Contains(fmt.Sprint(pv["permissions"]), "memory_source") {
		t.Fatalf("the install page says the hub reads its memory: %v", pv["permissions"])
	}
	if c, body := call(t, mux, "POST", "/api/v1/extensions/-/install", master, fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"])); c != 200 {
		t.Fatalf("install: %d %v", c, body)
	}
	for _, id := range []string{"qa-notes", "qa-memory"} {
		data := h.extensions.reg.DataDir(id)
		mustWrite(t, filepath.Join(data, "agent", "projects", "qa-plain.md"), id+"-outlet: builds run at night.\n")
		mustWrite(t, filepath.Join(data, "inbox", "context.md"), id+"-outlet: the user answers briefly.\n")
	}
	mustWrite(t, filepath.Join(h.extensions.reg.DataDir("qa-memory"), "inbox", "never_quote.txt"), "Thinks the vendor is unreliable\n")

	bounds := MemoryReadBounds{PageLimit: 200, ReadTimeout: 2 * time.Minute, TotalMost: 128 << 20, CallTimeout: 5 * time.Second, AnswerMost: 1 << 20}
	var reads []MemorySourceRead
	waitLong(t, "the memory source read", func() bool {
		reads = h.MemorySourceReads(ctx, bounds)
		return len(reads) == 1 && reads[0].Err == nil
	})
	if r := reads[0]; r.Extension != "qa-memory" || r.Contribution != "memory" || r.Name != "QA Memory" || len(r.Pages) != 2 ||
		r.Pages[0].Entries[0].ID != "qa-plain" || !r.Pages[0].Entries[0].Standing || r.Pages[1].Entries[0].ID != "qa-finance" {
		t.Fatalf("read %+v", r)
	}
	gen := h.MemorySourcesGeneration()

	got := h.extensions.extensionInstructions(ctx, "")
	if !strings.Contains(got, "qa-notes-outlet") || strings.Contains(got, "qa-memory-outlet") {
		t.Errorf("instructions: %q", got)
	}
	blocks := h.extensions.projectContext([]string{"qa-plain"})
	if len(blocks) != 1 || blocks[0].Extension != "qa-notes" {
		t.Errorf("project context: %+v", blocks)
	}
	inbox := h.extensions.inboxContext()
	if len(inbox.Blocks) != 1 || inbox.Blocks[0].Extension != "qa-notes" || strings.Join(inbox.NeverQuote, "|") != "Thinks the vendor is unreliable" {
		t.Errorf("Inbox context: %+v", inbox)
	}

	// Switched off, its contribution is not read; its outlets stay withheld, as it still declares the contribution.
	if code, out := call(t, mux, "PUT", "/api/v1/extensions/qa-memory/-/contributions/memory_sources/memory", master, `{"enabled": false}`); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitLong(t, "the generation moved and the contribution is not read", func() bool {
		return h.MemorySourcesGeneration() != gen && len(h.MemorySourceReads(ctx, bounds)) == 0
	})
	if got := h.extensions.extensionInstructions(ctx, ""); strings.Contains(got, "qa-memory-outlet") {
		t.Errorf("switched off: its instructions came back: %q", got)
	}
}

// fakeMemoryCaller answers memory.entries from pages by the cursor it is asked with ("" the first), or err.
type fakeMemoryCaller struct {
	pages   map[string]json.RawMessage
	err     error
	asked   []string
	contrib string
}

func (f *fakeMemoryCaller) Call(ctx context.Context, method string, params, out any) error {
	p := params.(wire.MemoryEntriesParams)
	f.asked = append(f.asked, p.After)
	wantContrib := f.contrib
	if wantContrib == "" {
		wantContrib = "memory"
	}
	if method != "memory.entries" || p.Contribution != wantContrib || p.Limit != 200 {
		return fmt.Errorf("asked %s %+v", method, p)
	}
	if f.err != nil {
		if errors.Is(f.err, context.DeadlineExceeded) {
			<-ctx.Done()
			return ctx.Err()
		}
		return f.err
	}
	*(out.(*json.RawMessage)) = f.pages[p.After]
	return nil
}

func memoryTestBounds() MemoryReadBounds {
	return MemoryReadBounds{PageLimit: 200, ReadTimeout: 2 * time.Minute, TotalMost: 128 << 20, CallTimeout: 50 * time.Millisecond, AnswerMost: 1 << 20}
}

// Existing plugins still receive only contribution, limit and after. Short pages are followed too, through pools
// larger than the old five-page limit, without treating a full prefix as the complete source.
func TestMemoryPagesComplete(t *testing.T) {
	f := &fakeMemoryCaller{pages: map[string]json.RawMessage{}}
	const count = 24001
	for start := 0; start < count; start += 137 {
		page := wire.MemoryEntriesResult{Tagged: true}
		for i := start; i < min(start+137, count); i++ {
			page.Entries = append(page.Entries, wire.MemoryEntry{ID: fmt.Sprintf("qa-%d", i), Text: "qa: entry", Status: "active"})
		}
		if start+137 < count {
			page.HasMore, page.After = true, fmt.Sprintf("cursor-%d", start+137)
		}
		after := ""
		if start > 0 {
			after = fmt.Sprintf("cursor-%d", start)
		}
		f.pages[after], _ = json.Marshal(page)
	}
	pages, err := readMemoryPages(t.Context(), f, "memory", memoryTestBounds())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, p := range pages {
		n += len(p.Entries)
	}
	if n != count || len(f.asked) != len(f.pages) || pages[len(pages)-1].Entries[0].ID != "qa-23975" {
		t.Fatalf("read %d entries in %d pages, asked %d", n, len(pages), len(f.asked))
	}
}

func TestMemoryPagesIncomplete(t *testing.T) {
	first := json.RawMessage(`{"entries": [], "tagged": true, "has_more": true, "after": "next"}`)
	last := json.RawMessage(`{"entries": [], "tagged": true, "has_more": false}`)
	for _, name := range []string{"cursor cycle", "total bytes", "total timeout", "late page failure"} {
		t.Run(name, func(t *testing.T) {
			b := memoryTestBounds()
			f := &fakeMemoryCaller{pages: map[string]json.RawMessage{"": first, "next": last}}
			switch name {
			case "cursor cycle":
				f.pages["next"] = first
			case "total bytes":
				b.TotalMost = len(first) + len(last) - 1
			case "total timeout":
				b.ReadTimeout = time.Nanosecond
			case "late page failure":
				f.pages["next"] = json.RawMessage(`{"entries": []}`)
			}
			if pages, err := readMemoryPages(t.Context(), f, "memory", b); err == nil || pages != nil {
				t.Fatalf("incomplete source cached: %d pages, error %v", len(pages), err)
			}
		})
	}
	// Retain the protocol's compatibility rule: has_more with no cursor means end of source.
	f := &fakeMemoryCaller{pages: map[string]json.RawMessage{"": json.RawMessage(`{"entries": [], "tagged": true, "has_more": true}`)}}
	if pages, err := readMemoryPages(t.Context(), f, "memory", memoryTestBounds()); err != nil || len(pages) != 1 {
		t.Fatalf("legacy end: %d pages, %v", len(pages), err)
	}
}

// A page whose own fields break the schema, an answer over the bound, an error and a timeout each fail the whole read;
// an entry that is not an entry object is dropped alone.
func TestMemoryPagesRefused(t *testing.T) {
	ctx := context.Background()
	for name, raw := range map[string]string{
		"null":                    `null`,
		"no entries":              `{"tagged": true, "has_more": false}`,
		"entries null":            `{"entries": null, "tagged": true, "has_more": false}`,
		"entries a string":        `{"entries": "qa", "tagged": true, "has_more": false}`,
		"no tagged":               `{"entries": [], "has_more": false}`,
		"tagged a string":         `{"entries": [], "tagged": "yes", "has_more": false}`,
		"no has_more":             `{"entries": [], "tagged": true}`,
		"after a number":          `{"entries": [], "tagged": true, "has_more": false, "after": 2}`,
		"after too long":          `{"entries": [], "tagged": true, "has_more": false, "after": "` + strings.Repeat("a", memoryAfterMost+1) + `"}`,
		"too many":                `{"entries": [` + strings.TrimSuffix(strings.Repeat(`{},`, memoryPageEntriesMost+1), ",") + `], "tagged": true, "has_more": false}`,
		"standing_bytes negative": `{"entries": [], "tagged": true, "has_more": false, "standing_bytes": -1}`,
		"standing_bytes a string": `{"entries": [], "tagged": true, "has_more": false, "standing_bytes": "4096"}`,
	} {
		f := &fakeMemoryCaller{pages: map[string]json.RawMessage{"": json.RawMessage(raw)}}
		if pages, err := readMemoryPages(ctx, f, "memory", memoryTestBounds()); err == nil {
			t.Errorf("%s: read %+v", name, pages)
		}
	}
	big := &fakeMemoryCaller{pages: map[string]json.RawMessage{"": json.RawMessage(`{"entries": [], "tagged": true, "has_more": false}`)}}
	b := memoryTestBounds()
	b.AnswerMost = 10
	if _, err := readMemoryPages(ctx, big, "memory", b); err == nil || !strings.Contains(err.Error(), "over 10") {
		t.Errorf("an answer over the bound: %v", err)
	}
	for name, err := range map[string]error{
		"not ready": &rpc.Error{Code: wire.MemoryErrorCodeNotReady, Message: "loading\nstill"},
		"timeout":   context.DeadlineExceeded,
	} {
		f := &fakeMemoryCaller{err: err}
		if _, got := readMemoryPages(ctx, f, "memory", memoryTestBounds()); got == nil || strings.Contains(got.Error(), "\n") {
			t.Errorf("%s: %v", name, got)
		}
	}
	mixed := &fakeMemoryCaller{pages: map[string]json.RawMessage{"": json.RawMessage(`{"entries": [3, {"id": "qa-ok", "text": "qa: ok", "status": "active"},
		{"id": "qa-rank", "text": "qa: rank", "status": "active", "rank": "high"}], "tagged": true, "has_more": false}`)}}
	pages, err := readMemoryPages(ctx, mixed, "memory", memoryTestBounds())
	if err != nil || len(pages) != 1 || len(pages[0].Entries) != 1 || pages[0].Entries[0].ID != "qa-ok" {
		t.Errorf("single entries dropped alone: %+v %v", pages, err)
	}
}

// The connectors of an extension that declares memory_sources are the ones whose read tools are withheld from the
// assistant's conversations; another extension's are not.
func TestMemoryConnector(t *testing.T) {
	mk := func(id, contributes string) *extension.Extension {
		m := &extension.Manifest{ID: id, Name: id}
		_ = json.Unmarshal([]byte(contributes), &m.Contributes)
		return &extension.Extension{Record: extension.Record{ID: id, Enabled: true}, Manifest: m, Full: m}
	}
	memory := mk("qa-memory", `{"memory_sources": [{"id": "memory", "name": "QA memory"}], "connectors": [{"id": "qamem", "name": "QA", "capabilities": ["tools"]}]}`)
	other := mk("qa-other", `{"connectors": [{"id": "qaother", "name": "QA", "capabilities": ["tools"]}]}`)
	if !extension.DeclaresMemorySources(memory) || extension.DeclaresMemorySources(other) {
		t.Fatal("declares")
	}
	if !memoryConnectorIn([]*extension.Extension{other, memory}, "qamem") || memoryConnectorIn([]*extension.Extension{other, memory}, "qaother") {
		t.Error("memoryConnectorIn")
	}
}

// memReadConnector is a fake connector with two read tools: <id>_read only the assistant gets, <id>_agentread the
// coding agents get too.
type memReadConnector struct {
	id    string
	calls int
}

func (c *memReadConnector) ID() string   { return c.id }
func (c *memReadConnector) Name() string { return "QA" }
func (c *memReadConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapTools}, AgentTools: []string{c.id + "_agentread"}}
}
func (c *memReadConnector) Tools() []proto.Tool {
	return []proto.Tool{{Name: c.id + "_read", Description: "qa: read"}, {Name: c.id + "_agentread", Description: "qa: read for agents"}}
}
func (c *memReadConnector) Call(context.Context, string, json.RawMessage) (string, error) {
	c.calls++
	return "qa: entries", nil
}

// memorySourceRegistry is an extension registry holding manifests, each a fake extension's contributes.
func memorySourceRegistry(t *testing.T, contributes map[string]string) *extension.Registry {
	t.Helper()
	reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	for id, c := range contributes {
		m := &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: id, Name: id, Version: "1.0.0",
			Engines: extension.Engines{ExtensionProtocol: extension.Protocol}, Runtime: &extension.Runtime{Command: extension.Command{Path: id}}}
		if err := json.Unmarshal([]byte(c), &m.Contributes); err != nil {
			t.Fatal(err)
		}
		if err := m.Validate(); err != nil {
			t.Fatal(err)
		}
		if err := reg.AddBuiltin(m, "/opt/"+id, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	return reg
}

func memoryOutletManager(t *testing.T) *Manager {
	t.Helper()
	h := newTestManager(t)
	h.connectors = connector.NewRegistry(nil)
	h.extensions = newExtensions(t.TempDir(), nil, h.logf)
	h.extensions.reg = memorySourceRegistry(t, map[string]string{
		"qa-memory": `{"memory_sources": [{"id": "memory", "name": "QA memory"}], "connectors": [{"id": "qamem", "name": "QA", "capabilities": ["tools"]}],
			"ui": [{"id": "lists", "title": "Lists", "placement": "extension_page"}],
			"prompts": [{"id": "review-list", "kind": "quick", "title": "Review", "text": "Review this list."}],
			"skills": [{"id": "memory-docs", "source": "data", "dir": "skills"}],
			"mcp_servers": [{"id": "qamemrecall", "command": "qa-memory", "args": ["mcp"]}]}`,
		"qa-other": `{"connectors": [{"id": "qaother", "name": "QA", "capabilities": ["tools"]}],
			"skills": [{"id": "other-docs", "source": "data", "dir": "skills"}],
			"mcp_servers": [{"id": "qaotherrecall", "command": "qa-other", "args": ["mcp"]}]}`,
	})
	for _, id := range []string{"qa-memory", "qa-other"} {
		mustWrite(t, filepath.Join(h.extensions.reg.DataDir(id), "skills", id, "SKILL.md"), "# "+id+"\n")
	}
	for _, id := range []string{"qamem", "qaother"} {
		if err := h.addConnector(&memReadConnector{id: id}); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func TestMemoryWithheldTools(t *testing.T) {
	manager := memoryOutletManager(t)
	registry := manager.extensions.reg
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("export=%t", enabled), func(t *testing.T) {
			if err := registry.SetContribution(t.Context(), "qa-memory", "memory_sources", "memory", enabled, "test"); err != nil {
				t.Fatal(err)
			}
			if sources := registry.MemorySources(); len(sources) != 1 || sources[0].On != enabled {
				t.Fatalf("expected a declared source with export=%t, got %+v", enabled, sources)
			}
			assertUnboundAssistantOutlets(t, manager)
		})
	}
}

func TestWorkspaceContractKeepsUnboundAssistantIsolated(t *testing.T) {
	manager := memoryOutletManager(t)
	registry := manager.extensions.reg
	if err := registry.SetContribution(t.Context(), "qa-memory", "memory_sources", "memory", false, "test"); err != nil {
		t.Fatal(err)
	}
	example := func(definition string) []byte {
		t.Helper()
		raw, err := os.ReadFile("../../../schema/extension/examples/plugin/" + definition + ".checklist.json")
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	scope, err := registry.SnapshotExact("qa-memory").ParseConversationScope(example("ConversationScope"))
	if err != nil {
		t.Fatal(err)
	}
	intent, err := scope.ParseIntent("lists", example("ConversationIntent"))
	if err != nil || intent.PromptID != "review-list" || intent.ObjectRef != "obj_7f2a" || intent.ContextRef != "ctx_91bd" {
		t.Fatalf("open checklist: %+v, %v", intent, err)
	}
	read, err := scope.CheckTarget("checklist", "obj_7f2a", wire.WorkspaceOperationRead)
	if err != nil {
		t.Fatal(err)
	}
	projection, err := read.ParseProjection("ctx_91bd", example("WorkspaceProjection"))
	if err != nil || projection.Provenance != "reference" || len(projection.Entries) != 1 || len(projection.NotAttached) != 1 {
		t.Fatalf("read checklist: %+v, %v", projection, err)
	}
	write, err := scope.CheckTarget("checklist", "obj_7f2a", wire.WorkspaceOperationProposeUpdate)
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := write.ParseApplyRequest("req_38ca", projection.Revision, example("WorkspaceApplyRequest"))
	if err != nil || proposal.Operations[0].EntryID != projection.Entries[0].EntryID {
		t.Fatalf("propose checklist change: %+v, %v", proposal, err)
	}
	if _, err := extension.ParseWorkspaceApplyResult(proposal, example("WorkspaceApplyResult")); err != nil {
		t.Fatal(err)
	}
	result, handled := manager.CallTool(t.Context(), "qa-machine", "qa-main", "qamem_read", example("ConversationIntent"), true)
	if !handled || !result.IsError {
		t.Fatalf("an intent in tool arguments bypassed the unbound session's filter: %+v", result)
	}
	assertUnboundAssistantOutlets(t, manager)
}

func assertUnboundAssistantOutlets(t *testing.T, h *Manager) {
	t.Helper()
	ctx := t.Context()
	names := func(tools []proto.Tool) string {
		var out []string
		for _, tl := range tools {
			out = append(out, tl.Name)
		}
		return strings.Join(out, ",")
	}
	agents, assistantOnly := h.AgentTools(ctx, true)
	offered := append(slices.Clone(agents), assistantOnly...)
	for _, name := range []string{"qamem_read", "qamem_agentread"} {
		if slices.ContainsFunc(offered, func(tl proto.Tool) bool { return tl.Name == name }) {
			t.Errorf("%s offered in the assistant's conversations: %s", name, names(offered))
		}
	}
	for _, name := range []string{"qaother_read", "qaother_agentread"} {
		if !slices.ContainsFunc(offered, func(tl proto.Tool) bool { return tl.Name == name }) {
			t.Errorf("%s not offered in the assistant's conversations: %s", name, names(offered))
		}
		result, handled := h.CallTool(ctx, "qa-machine", "qa-main", name, json.RawMessage(`{}`), true)
		if !handled || result.IsError || len(result.Content) != 1 || result.Content[0].Text != "qa: entries" {
			t.Errorf("ordinary read %s: %+v, handled=%t", name, result, handled)
		}
	}
	if agents, _ := h.AgentTools(ctx, false); names(agents) != "qamem_agentread,qaother_agentread" {
		t.Errorf("coding agents' tools = %s", names(agents))
	}
	for _, name := range []string{"qamem_read", "qamem_agentread"} {
		if res, handled := h.CallTool(ctx, "qa-machine", "qa-main", name, json.RawMessage(`{}`), true); !handled || !res.IsError {
			t.Errorf("%s called in an assistant conversation: %+v %v", name, res, handled)
		}
	}
	if calls := h.connectors.Get("qamem").(*memReadConnector).calls; calls != 0 {
		t.Errorf("withheld reads reached the connector %d times", calls)
	}
	if local, _ := h.extensions.dataSkillsOf(h.extensions.reg.Get("qa-memory")); len(local) != 1 || local[0].Name != "qa-memory" {
		t.Fatalf("expected a published data skill before Assistant filtering: %+v", local)
	}
	if skills := h.extensions.extensionSkills(""); len(skills) != 1 || skills[0].Extension != "qa-other" || string(skills[0].Files["SKILL.md"]) != "# qa-other\n" {
		t.Errorf("only the ordinary extension's data skill should reach the Assistant: %+v", skills)
	}
	var servers []string
	for _, s := range h.extensions.assistantMCPServers() {
		servers = append(servers, s.ID)
	}
	if got := strings.Join(servers, ","); got != "qaotherrecall" {
		t.Errorf("assistant MCP servers = %s", got)
	}
}

// A page's standing_bytes, the budget the program wants for its standing entries (#15312), goes through as stated:
// the assistant caps it. Left out, it is 0.
func TestMemoryPageStandingBytes(t *testing.T) {
	ctx := context.Background()
	for raw, want := range map[string]int{
		`{"entries": [], "tagged": true, "has_more": false, "standing_bytes": 6144}`:        6144,
		`{"entries": [], "tagged": true, "has_more": false, "standing_bytes": 99999999999}`: 1 << 30,
		`{"entries": [], "tagged": true, "has_more": false}`:                                0,
	} {
		f := &fakeMemoryCaller{pages: map[string]json.RawMessage{"": json.RawMessage(raw)}}
		pages, err := readMemoryPages(ctx, f, "memory", memoryTestBounds())
		if err != nil || len(pages) != 1 || pages[0].StandingBytes != want {
			t.Errorf("%s: %+v, %v; want standing_bytes %d", raw, pages, err, want)
		}
	}
}

func TestReadMemoryPagesMaxPagesBound(t *testing.T) {
	ctx := context.Background()
	f := &fakeMemoryCaller{pages: map[string]json.RawMessage{
		"":   json.RawMessage(`{"entries": [], "tagged": true, "has_more": true, "after": "p2"}`),
		"p2": json.RawMessage(`{"entries": [], "tagged": true, "has_more": false}`),
	}}
	b := memoryTestBounds()
	b.MaxPages = 1
	if _, err := readMemoryPages(ctx, f, "memory", b); err == nil || !strings.Contains(err.Error(), "over 1 pages") {
		t.Fatalf("MaxPages=1: err=%v", err)
	}
	b.MaxPages = 2
	pages, err := readMemoryPages(ctx, f, "memory", b)
	if err != nil || len(pages) != 2 {
		t.Fatalf("MaxPages=2: pages=%d err=%v", len(pages), err)
	}
}

func TestMemoryChangedTargetedSingleSourceInvalidation(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()

	installMem := func(id, contrib, name string) *extension.Extension {
		dir := t.TempDir()
		self, _ := os.Executable()
		_ = os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
		_ = os.WriteFile(filepath.Join(dir, "bin", "memory"), []byte("#!/bin/sh\nPERSONA_TEST_PLUGIN=memory exec "+self+" \"$@\"\n"), 0o755)
		manifest := fmt.Sprintf(`{"manifest_version": 1, "id": %q, "name": %q, "version": "1.0.0",
			"engines": {"plugin_protocol": 1}, "runtime": {"command": {%q: "bin/memory"}},
			"contributes": {"memory_sources": [{"id": %q, "name": %q}]}}`,
			id, name, runtime.GOOS+"-"+runtime.GOARCH, contrib, name)
		_ = os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644)
		installForTest(t, h, dir)
		return h.extensions.reg.SnapshotExact(id)
	}
	pA := installMem("qa-mem-a", "memory-a", "QA Mem A")
	pB := installMem("qa-mem-b", "memory-b", "QA Mem B")
	plainPkg := declarativePackage(t, `{"manifest_version": 1, "id": "qa-plain-ext", "name": "QA Plain", "version": "1.0.0", "contributes": {"prompts": [{"id": "plain-about", "kind": "instructions", "file": "assistant/about.md"}]}}`)
	_ = os.MkdirAll(filepath.Join(plainPkg, "assistant"), 0o755)
	_ = os.WriteFile(filepath.Join(plainPkg, "assistant", "about.md"), []byte("qa plain note\n"), 0o644)
	installForTest(t, h, plainPkg)
	pPlain := h.extensions.reg.SnapshotExact("qa-plain-ext")

	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	h.extensions.memory.now = func() time.Time { return now }
	procGens := map[string]uint64{"qa-mem-a": 1, "qa-mem-b": 1}
	h.extensions.memory.procGen = func(hp *hubExtension) uint64 {
		if hp == nil {
			return 0
		}
		return procGens[hp.id]
	}

	callerA := &fakeMemoryCaller{contrib: "memory-a", pages: map[string]json.RawMessage{
		"": json.RawMessage(`{"entries": [{"id": "a-1", "text": "alpha v1", "status": "active"}], "tagged": true, "has_more": false}`),
	}}
	callerB := &fakeMemoryCaller{contrib: "memory-b", pages: map[string]json.RawMessage{
		"": json.RawMessage(`{"entries": [{"id": "b-1", "text": "beta v1", "status": "active"}], "tagged": true, "has_more": false}`),
	}}
	h.extensions.memory.caller = func(ext string) memoryCaller {
		switch ext {
		case "qa-mem-a":
			return callerA
		case "qa-mem-b":
			return callerB
		default:
			return nil
		}
	}

	hpA := h.extensions.get("qa-mem-a")
	hpB := h.extensions.get("qa-mem-b")
	hpPlain := h.extensions.get("qa-plain-ext")
	notified := 0
	h.OnMemorySourcesChanged(func(context.Context) { notified++ })

	// 1. Initial full read polls both active sources.
	reads := h.MemorySourceReads(ctx, memoryTestBounds())
	if len(reads) != 2 || len(callerA.asked) != 1 || len(callerB.asked) != 1 {
		t.Fatalf("initial reads=%d askedA=%d askedB=%d", len(reads), len(callerA.asked), len(callerB.asked))
	}

	// 2. Non-memory extension, malformed JSON, unknown contribution, and cross-extension spoof of another active
	// extension's contribution ("memory-b" from qa-mem-a) are all safely ignored.
	h.extensions.memoryChanged(hpPlain, pPlain, json.RawMessage(`{"data_generation": 1}`))
	h.extensions.memoryChanged(hpA, pA, json.RawMessage(`{invalid`))
	h.extensions.memoryChanged(hpA, pA, json.RawMessage(`{"contribution": "other", "data_generation": 1}`))
	h.extensions.memoryChanged(hpA, pA, json.RawMessage(`{"contribution": "memory-b", "data_generation": 1}`))
	if notified != 0 {
		t.Fatalf("ignored events notified=%d, want 0", notified)
	}

	// 3. Targeted memory.changed for qa-mem-a fires callback and re-reads ONLY qa-mem-a, reusing fresh qa-mem-b.
	callerA.pages[""] = json.RawMessage(`{"entries": [{"id": "a-1", "text": "alpha v2 after mark_wrong", "status": "active"}], "tagged": true, "has_more": false}`)
	h.extensions.memoryChanged(hpA, pA, json.RawMessage(`{"contribution": "memory-a", "data_generation": 1, "reason": "mark_wrong"}`))
	if notified != 1 {
		t.Fatalf("after gen=1 notified=%d, want 1", notified)
	}
	reads = h.MemorySourceReads(ctx, memoryTestBounds())
	if len(reads) != 2 || len(callerA.asked) != 2 || len(callerB.asked) != 1 {
		t.Fatalf("targeted read: reads=%d askedA=%d askedB=%d, want A=2 B=1", len(reads), len(callerA.asked), len(callerB.asked))
	}
	if reads[0].Pages[0].Entries[0].Text != "alpha v2 after mark_wrong" || reads[1].Pages[0].Entries[0].Text != "beta v1" {
		t.Fatalf("unexpected targeted read contents: A=%+v B=%+v", reads[0].Pages, reads[1].Pages)
	}

	// 4. Duplicate or out-of-order data_generation is deduplicated.
	h.extensions.memoryChanged(hpA, pA, json.RawMessage(`{"contribution": "memory-a", "data_generation": 1}`))
	if notified != 1 {
		t.Fatalf("duplicate gen=1 notified=%d, want 1", notified)
	}

	// 5. Higher data_generation invalidates again; omitted contribution/generation also invalidates unconditionally.
	h.extensions.memoryChanged(hpA, pA, json.RawMessage(`{"contribution": "memory-a", "data_generation": 2}`))
	if notified != 2 {
		t.Fatalf("gen=2 notified=%d, want 2", notified)
	}
	_ = h.MemorySourceReads(ctx, memoryTestBounds())
	if len(callerA.asked) != 3 || len(callerB.asked) != 1 {
		t.Fatalf("after gen=2: askedA=%d askedB=%d, want A=3 B=1", len(callerA.asked), len(callerB.asked))
	}
	h.extensions.memoryChanged(hpA, pA, json.RawMessage(`{}`))
	if notified != 3 {
		t.Fatalf("empty params notified=%d, want 3", notified)
	}
	_ = h.MemorySourceReads(ctx, memoryTestBounds())
	if len(callerA.asked) != 4 || len(callerB.asked) != 1 {
		t.Fatalf("after empty params: askedA=%d askedB=%d, want A=4 B=1", len(callerA.asked), len(callerB.asked))
	}

	// 6. In-place host.Proc crash-restart / reconnect (same *hubExtension pointer, proc.Generation() incremented):
	// (a) markChanged resets lastGen=2 so data_generation=1 from the restarted child is accepted (not dropped).
	procGens["qa-mem-a"] = 2
	h.extensions.memoryChanged(hpA, pA, json.RawMessage(`{"contribution": "memory-a", "data_generation": 1}`))
	if notified != 4 {
		t.Fatalf("in-place restart gen=1 notified=%d, want 4", notified)
	}
	_ = h.MemorySourceReads(ctx, memoryTestBounds())
	if len(callerA.asked) != 5 || len(callerB.asked) != 1 {
		t.Fatalf("after in-place restart gen=1: askedA=%d askedB=%d, want A=5 B=1", len(callerA.asked), len(callerB.asked))
	}
	// (b) If qa-mem-a crashes/restarts again (procGen 2 -> 3) and sibling qa-mem-b triggers a targeted refresh
	// before qa-mem-a emits any event, beginRead must NOT reuse qa-mem-a's pre-restart cached read.
	procGens["qa-mem-a"] = 3
	callerA.pages[""] = json.RawMessage(`{"entries": [{"id": "a-1", "text": "alpha v3 after in-place restart", "status": "active"}], "tagged": true, "has_more": false}`)
	h.extensions.memoryChanged(hpB, pB, json.RawMessage(`{"contribution": "memory-b", "data_generation": 1}`))
	if notified != 5 {
		t.Fatalf("sibling targeted event notified=%d, want 5", notified)
	}
	reads = h.MemorySourceReads(ctx, memoryTestBounds())
	if len(callerA.asked) != 6 || len(callerB.asked) != 2 || reads[0].Pages[0].Entries[0].Text != "alpha v3 after in-place restart" {
		t.Fatalf("in-place restart invalidated pre-crash cache: askedA=%d askedB=%d A=%+v", len(callerA.asked), len(callerB.asked), reads[0].Pages)
	}

	// 6b. Replacement *hubExtension runtime instance (applyRuntime) also resets generation tracking.
	hpARestart := &hubExtension{id: "qa-mem-a"}
	h.extensions.mu.Lock()
	h.extensions.byID["qa-mem-a"] = hpARestart
	h.extensions.mu.Unlock()
	h.extensions.memoryChanged(hpARestart, pA, json.RawMessage(`{"contribution": "memory-a", "data_generation": 1}`))
	if notified != 6 {
		t.Fatalf("restarted runtime gen=1 notified=%d, want 6", notified)
	}
	_ = h.MemorySourceReads(ctx, memoryTestBounds())
	if len(callerA.asked) != 7 || len(callerB.asked) != 2 {
		t.Fatalf("after runtime restart gen=1: askedA=%d askedB=%d, want A=7 B=2", len(callerA.asked), len(callerB.asked))
	}

	// 7. Periodic refresh (no memory.changed) reads ALL active sources, keeping legacy extensions 100% compatible.
	callerB.pages[""] = json.RawMessage(`{"entries": [{"id": "b-1", "text": "beta v2", "status": "active"}], "tagged": true, "has_more": false}`)
	reads = h.MemorySourceReads(ctx, memoryTestBounds())
	if len(callerA.asked) != 8 || len(callerB.asked) != 3 || reads[1].Pages[0].Entries[0].Text != "beta v2" {
		t.Fatalf("periodic full read: askedA=%d askedB=%d B=%+v", len(callerA.asked), len(callerB.asked), reads[1].Pages)
	}

	// 8. When sibling cache exceeds memorySourceCacheFresh (15m), targeted refresh re-reads sibling too.
	now = now.Add(memorySourceCacheFresh + time.Second)
	h.extensions.memoryChanged(hpARestart, pA, json.RawMessage(`{"contribution": "memory-a", "data_generation": 2}`))
	_ = h.MemorySourceReads(ctx, memoryTestBounds())
	if len(callerA.asked) != 9 || len(callerB.asked) != 4 {
		t.Fatalf("stale sibling during targeted read: askedA=%d askedB=%d, want A=9 B=4", len(callerA.asked), len(callerB.asked))
	}

	// 9. Disabled extension's memory.changed is ignored.
	if err := h.extensions.reg.SetEnabled(ctx, "qa-mem-a", false, "test"); err != nil {
		t.Fatalf("disable qa-mem-a: %v", err)
	}
	beforeNotified := notified
	h.extensions.memoryChanged(hpARestart, pA, json.RawMessage(`{"contribution": "memory-a", "data_generation": 99}`))
	if notified != beforeNotified {
		t.Fatalf("disabled extension memory.changed notified=%d, want %d", notified, beforeNotified)
	}
}

type sceneCaller struct {
	requests []wire.MemoryEntriesParams
	reject   error
	paginate bool
}

func (c *sceneCaller) Call(_ context.Context, _ string, params, out any) error {
	p := params.(wire.MemoryEntriesParams)
	c.requests = append(c.requests, p)
	if p.Query != "" && c.paginate && p.After == "" {
		*(out.(*json.RawMessage)) = json.RawMessage(`{"entries":[],"tagged":true,"has_more":true,"after":"next"}`)
		return nil
	}
	if p.Query != "" && c.reject != nil {
		return c.reject
	}
	*(out.(*json.RawMessage)) = json.RawMessage(`{"entries":[{"id":"a","text":"a","status":"active","speaker_verified":false,"where":{"mode":"limited","places":[{"kind":"project","id":"demo"}]},"layer":"stance","domain":"work","topic":"demo","source_ref":"doc:a","updated_at":"2026-01-01T00:00:00Z"}],"tagged":true,"has_more":false}`)
	return nil
}
func TestMemorySceneStrictFallbackAndRestart(t *testing.T) {
	for _, err := range []error{&rpc.Error{Code: "invalid", Message: "invalid arguments: json: unknown field space"}, errors.New("json: unknown field query")} {
		gen := uint64(1)
		tracker := memorySourcesTracker{procGen: func(*hubExtension) uint64 { return gen }}
		hp := &hubExtension{}
		c := &sceneCaller{reject: err}
		p := wire.MemoryEntriesParams{Space: "team", Domain: "work", Projects: []string{"demo"}, Layers: []string{"stance"}, Query: "demo"}
		read := func() MemorySourceRead {
			r := MemorySourceRead{Contribution: "memory"}
			if !tracker.readScene(t.Context(), hp, gen, c, memoryTestBounds(), p, &r) {
				r.Pages, r.Err = readMemoryPages(t.Context(), c, r.Contribution, memoryTestBounds())
			}
			if r.Err != nil || len(r.Pages) != 1 {
				t.Fatal(r.Err)
			}
			return r
		}
		read()
		read()
		if len(c.requests) != 3 || c.requests[0].Space != "team" || len(c.requests[0].Layers) != 1 || len(c.requests[0].Projects) != 1 || c.requests[0].Domain != "work" {
			t.Fatal(c.requests)
		}
		for _, req := range c.requests[1:] {
			b, _ := json.Marshal(req)
			if string(b) != `{"contribution":"memory","limit":200}` {
				t.Fatal(string(b))
			}
		}
		gen++
		c.reject = nil
		e := read().Pages[0].Entries[0]
		if c.requests[3].Query != "demo" || e.SpeakerVerified == nil || *e.SpeakerVerified || e.Where.Places[0].ID != "demo" || e.Domain != "work" || e.Layer != "stance" || e.Topic != "demo" || e.SourceRef != "doc:a" || e.UpdatedAt == "" {
			t.Fatal(e)
		}
	}
}

func TestMemorySceneTransientFailureKeepsCapability(t *testing.T) {
	for _, tc := range []struct {
		page    bool
		message string
	}{
		{false, "invalid search"}, {true, "bad after"}, {true, "unknown field in cursor"},
	} {
		tracker, hp := memorySourcesTracker{}, &hubExtension{}
		c := &sceneCaller{reject: &rpc.Error{Code: "invalid", Message: tc.message}, paginate: tc.page}
		p := wire.MemoryEntriesParams{Query: "roadmap"}
		r := MemorySourceRead{Contribution: "memory"}
		if tracker.readScene(t.Context(), hp, 0, c, memoryTestBounds(), p, &r) || hp.legacyMemoryGeneration.Load() != nil || r.SceneMatched || len(r.Pages) != 0 {
			t.Fatalf("failed scene must use local matching this turn: %+v", tc)
		}
		c.reject = nil
		if !tracker.readScene(t.Context(), hp, 0, c, memoryTestBounds(), p, &r) || !r.SceneMatched || r.Err != nil {
			t.Fatalf("lost scene support: %+v", r)
		}
	}
}

func TestMemorySceneTimeoutBorrowsPoolReadOnly(t *testing.T) {
	h, _ := extensionTestHub(t)
	installForTest(t, h, memorySourcePackage(t))
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	m := &h.extensions.memory
	m.now = func() time.Time { return now }
	c := &sceneCaller{}
	m.caller = func(string) memoryCaller { return c }
	b := memoryTestBounds()
	if r := h.MemorySourceReads(t.Context(), b); len(r) != 1 || r[0].Err != nil {
		t.Fatal(r)
	}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	now = now.Add(memorySourceCacheFresh + time.Second)
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	for _, age := range []time.Duration{0, 16 * time.Minute} {
		now = now.Add(age)
		r := h.MemorySceneReads(expired, b, wire.MemoryEntriesParams{Query: "demo"})
		if len(r) != 1 || r[0].SceneMatched || (r[0].Err == nil) != (age == 0) || len(c.requests) != 1 {
			t.Fatalf("invalid fallback at %v: %+v", age, r)
		}
		m.mu.Lock()
		ok := m.entries[key].cachedOK
		m.mu.Unlock()
		if !ok {
			t.Fatal("scene invalidated the pool")
		}
	}
}

type clockedMemoryCaller struct {
	mu      sync.Mutex
	contrib string
	pages   map[string]json.RawMessage
	failAt  string
	err     error
	step    time.Duration
	advance func(time.Duration)
	calls   int
}

func (c *clockedMemoryCaller) Call(_ context.Context, method string, params, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if method != "memory.entries" {
		return errors.New("unexpected method")
	}
	p := params.(wire.MemoryEntriesParams)
	if p.Contribution != c.contrib {
		return errors.New("unexpected contribution")
	}
	c.calls++
	if c.advance != nil && c.step > 0 {
		c.advance(c.step)
	}
	if c.err != nil && (c.failAt == "" || p.After == c.failAt) {
		return c.err
	}
	raw, ok := c.pages[p.After]
	if !ok {
		return errors.New("missing page")
	}
	*(out.(*json.RawMessage)) = raw
	return nil
}

// TestMemorySourcesEventDrivenRefreshAndStructuredLogs verifies:
//   - full memory.entries pulls log structured reason, duration, pages, and ok without leaking entry text;
//   - targeted memory.changed (data_generation and empty payload) refreshes only the dirty source and reuses
//     unchanged siblings for up to 15m within the same calendar day;
//   - crossing midnight invalidates sibling reuse with reason=day_rollover even within 15m;
//   - 15m fallback TTL, in-place process restart (memorySourceUp), config generation drop, and failure retries
//     each trigger pulls with their truthful structured reason and page counts.
func TestMemorySourcesEventDrivenRefreshAndStructuredLogs(t *testing.T) {
	ctx := context.Background()
	h, _ := extensionTestHub(t)

	installMem := func(id, contrib, name string) *extension.Extension {
		t.Helper()
		dir := t.TempDir()
		self, _ := os.Executable()
		if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "bin", "memory"), []byte("#!/bin/sh\nPERSONA_TEST_PLUGIN=memory exec "+self+" \"$@\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"manifest_version": 1, "id": %q, "name": %q, "version": "1.0.0",
			"engines": {"plugin_protocol": 1}, "runtime": {"command": {%q: "bin/memory"}},
			"contributes": {"memory_sources": [{"id": %q, "name": %q}]}}`,
			id, name, runtime.GOOS+"-"+runtime.GOARCH, contrib, name)
		if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		installForTest(t, h, dir)
		return h.extensions.reg.SnapshotExact(id)
	}
	pA := installMem("qa-mem-a", "memory-a", "QA Mem A")
	_ = installMem("qa-mem-b", "memory-b", "QA Mem B")

	var logMu sync.Mutex
	var logs []string
	h.extensions.logf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	takeLogs := func() []string {
		logMu.Lock()
		defer logMu.Unlock()
		out := slices.Clone(logs)
		logs = nil
		return out
	}

	loc := time.FixedZone("UTC+8", 8*3600)
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, loc)
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}
	setClock := func(ts time.Time) {
		clockMu.Lock()
		now = ts
		clockMu.Unlock()
	}
	h.extensions.memory.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	procGens := map[string]uint64{"qa-mem-a": 1, "qa-mem-b": 1}
	h.extensions.memory.procGen = func(hp *hubExtension) uint64 {
		if hp == nil {
			return 0
		}
		return procGens[hp.id]
	}

	const sensitiveFixture = "synthetic-private-memory-body-must-never-appear-in-logs"
	callerA := &clockedMemoryCaller{
		contrib: "memory-a",
		step:    60 * time.Millisecond,
		advance: advance,
		pages: map[string]json.RawMessage{
			"":   json.RawMessage(`{"entries": [{"id": "mem-a-1", "text": "` + sensitiveFixture + `", "status": "active"}], "tagged": true, "has_more": true, "after": "p2"}`),
			"p2": json.RawMessage(`{"entries": [{"id": "mem-a-2", "text": "alpha page 2", "status": "active"}], "tagged": true, "has_more": false}`),
		},
	}
	callerB := &clockedMemoryCaller{
		contrib: "memory-b",
		step:    40 * time.Millisecond,
		advance: advance,
		pages: map[string]json.RawMessage{
			"": json.RawMessage(`{"entries": [{"id": "mem-b-1", "text": "beta v1", "status": "active"}], "tagged": true, "has_more": false}`),
		},
	}
	h.extensions.memory.caller = func(ext string) memoryCaller {
		if ext == "qa-mem-a" {
			return callerA
		}
		if ext == "qa-mem-b" {
			return callerB
		}
		return nil
	}

	hpA := h.extensions.get("qa-mem-a")
	notified := 0
	h.OnMemorySourcesChanged(func(context.Context) { notified++ })

	// 1. Cold full pull reads 2 pages from A (120ms) and 1 page from B (40ms) with reason=cold and zero body leakage.
	reads := h.MemorySourceReads(ctx, memoryTestBounds())
	if len(reads) != 2 || len(reads[0].Pages) != 2 || len(reads[1].Pages) != 1 {
		t.Fatalf("cold reads=%+v", reads)
	}
	coldLogs := takeLogs()
	if len(coldLogs) != 2 {
		t.Fatalf("cold logs = %v, want 2 lines", coldLogs)
	}
	for _, line := range coldLogs {
		if strings.Contains(line, sensitiveFixture) || strings.Contains(line, "mem-a-1") {
			t.Fatalf("pull log leaked memory content or entry ID: %q", line)
		}
	}
	if !strings.Contains(coldLogs[0], "contribution=memory-a reason=cold duration=120ms pages=2 ok=true") {
		t.Fatalf("unexpected A cold log: %q", coldLogs[0])
	}
	if !strings.Contains(coldLogs[1], "contribution=memory-b reason=cold duration=40ms pages=1 ok=true") {
		t.Fatalf("unexpected B cold log: %q", coldLogs[1])
	}

	// 2. Targeted memory.changed with data_generation=1 after 5 minutes refreshes A (reason=generation_changed)
	// while reusing B without issuing an RPC or full-pull log for B.
	advance(5 * time.Minute)
	callerA.pages[""] = json.RawMessage(`{"entries": [{"id": "mem-a-1", "text": "alpha v2", "status": "active"}], "tagged": true, "has_more": true, "after": "p2"}`)
	h.extensions.memoryChanged(hpA, pA, json.RawMessage(`{"contribution": "memory-a", "data_generation": 1, "reason": "mark_wrong"}`))
	if notified != 1 {
		t.Fatalf("notified=%d, want 1", notified)
	}
	reads = h.MemorySourceReads(ctx, memoryTestBounds())
	if reads[0].Pages[0].Entries[0].Text != "alpha v2" || callerB.calls != 1 {
		t.Fatalf("after gen=1: A=%+v callsB=%d", reads[0].Pages, callerB.calls)
	}
	genLogs := takeLogs()
	if len(genLogs) != 1 || !strings.Contains(genLogs[0], "contribution=memory-a reason=generation_changed duration=120ms pages=2 ok=true") {
		t.Fatalf("unexpected generation_changed logs: %v", genLogs)
	}

	// Duplicate data_generation=1 does not notify.
	h.extensions.memoryChanged(hpA, pA, json.RawMessage(`{"contribution": "memory-a", "data_generation": 1}`))
	if notified != 1 {
		t.Fatalf("duplicate data_generation notified=%d, want 1", notified)
	}

	// 3. Empty memory.changed({}) logs reason=event for A and still reuses B (total age ~5m < 15m).
	h.extensions.memoryChanged(hpA, pA, json.RawMessage(`{}`))
	if notified != 2 {
		t.Fatalf("empty event notified=%d, want 2", notified)
	}
	_ = h.MemorySourceReads(ctx, memoryTestBounds())
	eventLogs := takeLogs()
	if len(eventLogs) != 1 || !strings.Contains(eventLogs[0], "contribution=memory-a reason=event duration=120ms pages=2 ok=true") {
		t.Fatalf("unexpected event logs: %v", eventLogs)
	}

	// 4. Calendar day rollover: cache refreshed at 23:55, then crossing midnight to 00:02 (7m < 15m)
	// invalidates sibling B reuse and logs reason=day_rollover.
	setClock(time.Date(2026, 12, 26, 23, 55, 0, 0, loc))
	_ = h.MemorySourceReads(ctx, memoryTestBounds()) // untargeted refresh populates cachedAt=23:55 for A and B
	_ = takeLogs()
	setClock(time.Date(2026, 12, 27, 0, 2, 0, 0, loc))
	h.extensions.memoryChanged(hpA, pA, json.RawMessage(`{"contribution": "memory-a", "data_generation": 2}`))
	_ = h.MemorySourceReads(ctx, memoryTestBounds())
	rolloverLogs := takeLogs()
	if len(rolloverLogs) != 2 || !strings.Contains(rolloverLogs[1], "contribution=memory-b reason=day_rollover duration=40ms pages=1 ok=true") {
		t.Fatalf("unexpected day_rollover logs: %v", rolloverLogs)
	}

	// 5. Fallback TTL (15m): advancing 15m01s on same day logs reason=fallback_ttl on untargeted refresh.
	advance(15*time.Minute + time.Second)
	_ = h.MemorySourceReads(ctx, memoryTestBounds())
	ttlLogs := takeLogs()
	if len(ttlLogs) != 2 || !strings.Contains(ttlLogs[0], "reason=fallback_ttl") || !strings.Contains(ttlLogs[1], "reason=fallback_ttl") {
		t.Fatalf("unexpected fallback_ttl logs: %v", ttlLogs)
	}

	// 6. In-place plugin restart via memorySourceUp fires notification without memory.changed and logs reason=plugin_restart.
	beforeNotify := notified
	procGens["qa-mem-a"] = 2
	h.extensions.memorySourceUp(hpA, pA)
	if notified != beforeNotify+1 {
		t.Fatalf("memorySourceUp on restart notified=%d, want %d", notified, beforeNotify+1)
	}
	_ = h.MemorySourceReads(ctx, memoryTestBounds())
	restartLogs := takeLogs()
	if len(restartLogs) != 1 || !strings.Contains(restartLogs[0], "contribution=memory-a reason=plugin_restart duration=120ms pages=2 ok=true") {
		t.Fatalf("unexpected plugin_restart logs: %v", restartLogs)
	}

	// 7. Partial read failure (page 2 fails after page 1 succeeded) logs pages=1 ok=false,
	// and subsequent retry logs reason=retry for A and reason=untargeted for fresh healthy sibling B.
	callerA.failAt = "p2"
	callerA.err = errors.New("boom")
	h.extensions.memoryChanged(hpA, pA, json.RawMessage(`{"contribution": "memory-a", "data_generation": 1}`))
	reads = h.MemorySourceReads(ctx, memoryTestBounds())
	if reads[0].Err == nil {
		t.Fatal("expected page-2 failure")
	}
	failLogs := takeLogs()
	if len(failLogs) < 1 || !strings.Contains(failLogs[0], "contribution=memory-a reason=generation_changed duration=120ms pages=1 ok=false") {
		t.Fatalf("unexpected failure logs: %v", failLogs)
	}
	callerA.failAt = ""
	callerA.err = nil
	reads = h.MemorySourceReads(ctx, memoryTestBounds())
	if reads[0].Err != nil {
		t.Fatalf("expected retry recovery, got %v", reads[0].Err)
	}
	retryLogs := takeLogs()
	if len(retryLogs) < 2 ||
		!strings.Contains(retryLogs[0], "contribution=memory-a reason=retry duration=120ms pages=2 ok=true") ||
		!strings.Contains(retryLogs[1], "contribution=memory-b reason=untargeted duration=40ms pages=1 ok=true") {
		t.Fatalf("unexpected retry logs: %v", retryLogs)
	}

	// 8. Config/install drop marks A reconfigured so next untargeted pull logs reason=generation_changed
	// for A and reason=untargeted (not fallback_ttl) for fresh healthy sibling B.
	h.extensions.memory.dropExtension("qa-mem-a")
	_ = h.MemorySourceReads(ctx, memoryTestBounds())
	reconfigLogs := takeLogs()
	if len(reconfigLogs) < 2 ||
		!strings.Contains(reconfigLogs[0], "contribution=memory-a reason=generation_changed duration=120ms pages=2 ok=true") ||
		!strings.Contains(reconfigLogs[1], "contribution=memory-b reason=untargeted duration=40ms pages=1 ok=true") {
		t.Fatalf("unexpected reconfigured logs: %v", reconfigLogs)
	}
}

type hookMemoryCaller struct {
	call func(ctx context.Context, method string, params, out any) error
}

func (c hookMemoryCaller) Call(ctx context.Context, method string, params, out any) error {
	return c.call(ctx, method, params, out)
}

// TestMemorySceneReadOnlyPreservesRestartNotificationAndReconfigured verifies that
// MemorySceneReads keeps memorySourcesTracker strictly read-only:
//   - a scene read arriving between a process generation increment and async memorySourceUp
//     does not advance st.procGen or clear st.cachedOK (even on unfiltered scene fallback),
//     so memorySourceUp still notifies downstream caches and the next full pull logs reason=plugin_restart;
//   - a scene read after dropExtension does not create t.entries[key] or consume t.reconfigured[key],
//     so the next full pull still logs reason=generation_changed.
func TestMemorySceneReadOnlyPreservesRestartNotificationAndReconfigured(t *testing.T) {
	ctx := context.Background()
	h, _ := extensionTestHub(t)
	installForTest(t, h, memorySourcePackage(t))
	p := h.extensions.reg.SnapshotExact("qa-memory")
	hp := h.extensions.get("qa-memory")
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}

	var logMu sync.Mutex
	var logs []string
	h.extensions.logf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	takeLogs := func() []string {
		logMu.Lock()
		defer logMu.Unlock()
		out := slices.Clone(logs)
		logs = nil
		return out
	}

	var genMu sync.Mutex
	curGen := uint64(1)
	h.extensions.memory.procGen = func(*hubExtension) uint64 {
		genMu.Lock()
		defer genMu.Unlock()
		return curGen
	}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	h.extensions.memory.now = func() time.Time { return now }

	var bodyMu sync.Mutex
	body := "v1-before-restart"
	rejectQuery := true
	h.extensions.memory.caller = func(string) memoryCaller {
		return hookMemoryCaller{call: func(_ context.Context, _ string, params, out any) error {
			req := params.(wire.MemoryEntriesParams)
			bodyMu.Lock()
			txt, rq := body, rejectQuery
			bodyMu.Unlock()
			if rq && req.Query != "" {
				return errors.New("json: unknown field query")
			}
			*(out.(*json.RawMessage)) = json.RawMessage(fmt.Sprintf(`{"entries": [{"id": "m1", "text": %q, "status": "active"}], "tagged": true, "has_more": false}`, txt))
			return nil
		}}
	}

	notified := 0
	h.OnMemorySourcesChanged(func(context.Context) { notified++ })

	// 1. Prime shared pool at procGen=1.
	reads := h.MemorySourceReads(ctx, memoryTestBounds())
	if len(reads) != 1 || reads[0].Err != nil {
		t.Fatalf("cold pull failed: %+v", reads)
	}
	_ = takeLogs()

	// 2. Simulate in-place restart: host.Proc bumps generation to 2 BEFORE async OnUp runs.
	genMu.Lock()
	curGen = 2
	genMu.Unlock()
	bodyMu.Lock()
	body = "v2-after-restart"
	bodyMu.Unlock()

	// Interleave MemorySceneReads (including unfiltered fallback) before memorySourceUp;
	// shared tracker state must remain untouched.
	sceneReads := h.MemorySceneReads(ctx, memoryTestBounds(), wire.MemoryEntriesParams{Query: "demo"})
	if len(sceneReads) != 1 || sceneReads[0].Err != nil || sceneReads[0].Pages[0].Entries[0].Text != "v2-after-restart" {
		t.Fatalf("scene read failed: %+v", sceneReads)
	}
	sceneFallbackLogs := takeLogs()
	if len(sceneFallbackLogs) != 1 || !strings.Contains(sceneFallbackLogs[0], "contribution=memory reason=plugin_restart") {
		t.Fatalf("unexpected scene fallback logs: %v", sceneFallbackLogs)
	}
	h.extensions.memory.mu.Lock()
	st := h.extensions.memory.entries[key]
	gotProcGen, gotCachedOK := st.procGen, st.cachedOK
	h.extensions.memory.mu.Unlock()
	if gotProcGen != 1 || !gotCachedOK {
		t.Fatalf("MemorySceneReads mutated shared state: procGen=%d cachedOK=%t, want procGen=1 cachedOK=true", gotProcGen, gotCachedOK)
	}
	if notified != 0 {
		t.Fatalf("scene read unexpectedly notified=%d", notified)
	}

	// 3. Async memorySourceUp runs now: it must still detect 1 -> 2 and notify downstream caches.
	h.extensions.memorySourceUp(hp, p)
	if notified != 1 {
		t.Fatalf("memorySourceUp after interleaved scene read notified=%d, want 1", notified)
	}
	_ = takeLogs()
	reads = h.MemorySourceReads(ctx, memoryTestBounds())
	if len(reads) != 1 || reads[0].Err != nil || reads[0].Pages[0].Entries[0].Text != "v2-after-restart" {
		t.Fatalf("post-restart read = %+v", reads)
	}
	restartLogs := takeLogs()
	if len(restartLogs) != 1 || !strings.Contains(restartLogs[0], "contribution=memory reason=plugin_restart") {
		t.Fatalf("unexpected restart logs: %v", restartLogs)
	}

	// 4. After dropExtension, MemorySceneReads must neither recreate t.entries[key] nor delete t.reconfigured[key].
	h.extensions.memory.dropExtension("qa-memory")
	_ = h.MemorySceneReads(ctx, memoryTestBounds(), wire.MemoryEntriesParams{Query: "demo"})
	h.extensions.memory.mu.Lock()
	_, hasEntry := h.extensions.memory.entries[key]
	stillReconfigured := h.extensions.memory.reconfigured[key]
	h.extensions.memory.mu.Unlock()
	if hasEntry || !stillReconfigured {
		t.Fatalf("MemorySceneReads mutated drop state: hasEntry=%t reconfigured=%t, want false true", hasEntry, stillReconfigured)
	}
	_ = takeLogs()
	reads = h.MemorySourceReads(ctx, memoryTestBounds())
	if len(reads) != 1 || reads[0].Err != nil {
		t.Fatalf("post-drop read = %+v", reads)
	}
	reconfigLogs := takeLogs()
	if len(reconfigLogs) != 1 || !strings.Contains(reconfigLogs[0], "contribution=memory reason=generation_changed") {
		t.Fatalf("unexpected post-drop logs: %v", reconfigLogs)
	}
}

// TestMemorySourceInitialReadyNoDuplicatePull verifies that when an onCall or starting
// extension has procGen==0 at beginRead and becomes ready (procGen=1) during the pull,
// finishRead commits the fetched snapshot and advances st.procGen without triggering a
// back-to-back duplicate pull on OnUp—regardless of whether OnUp runs before or after finishRead.
func TestMemorySourceInitialReadyNoDuplicatePull(t *testing.T) {
	ctx := context.Background()
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}

	for _, tc := range []struct {
		name           string
		onUpDuringCall bool
	}{
		{name: "finishRead_before_OnUp", onUpDuringCall: false},
		{name: "OnUp_before_finishRead", onUpDuringCall: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := extensionTestHub(t)
			installForTest(t, h, memorySourcePackage(t))
			p := h.extensions.reg.SnapshotExact("qa-memory")
			hp := h.extensions.get("qa-memory")

			var genMu sync.Mutex
			curGen := uint64(0)
			h.extensions.memory.procGen = func(*hubExtension) uint64 {
				genMu.Lock()
				defer genMu.Unlock()
				return curGen
			}
			now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
			h.extensions.memory.now = func() time.Time { return now }

			var notifyMu sync.Mutex
			notified := 0
			h.OnMemorySourcesChanged(func(context.Context) {
				notifyMu.Lock()
				notified++
				notifyMu.Unlock()
			})

			calls := 0
			h.extensions.memory.caller = func(string) memoryCaller {
				return hookMemoryCaller{call: func(_ context.Context, _ string, _ any, out any) error {
					calls++
					genMu.Lock()
					curGen = 1
					genMu.Unlock()
					if tc.onUpDuringCall {
						h.extensions.memorySourceUp(hp, p)
					}
					*(out.(*json.RawMessage)) = json.RawMessage(`{"entries": [{"id": "m1", "text": "initial-ready", "status": "active"}], "tagged": true, "has_more": false}`)
					return nil
				}}
			}

			reads := h.MemorySourceReads(ctx, memoryTestBounds())
			if len(reads) != 1 || reads[0].Err != nil || reads[0].Pages[0].Entries[0].Text != "initial-ready" {
				t.Fatalf("initial read failed: %+v", reads)
			}
			if !tc.onUpDuringCall {
				h.extensions.memorySourceUp(hp, p)
			}

			notifyMu.Lock()
			gotNotified := notified
			notifyMu.Unlock()
			if gotNotified != 0 {
				t.Fatalf("initial startup fired spurious OnUp notification=%d, want 0", gotNotified)
			}
			h.extensions.memory.mu.Lock()
			st := h.extensions.memory.entries[key]
			gotProcGen, gotCachedOK, gotDirty := st.procGen, st.cachedOK, st.dirty
			h.extensions.memory.mu.Unlock()
			if gotProcGen != 1 || !gotCachedOK || gotDirty {
				t.Fatalf("state after initial ready: procGen=%d cachedOK=%t dirty=%t, want 1 true false", gotProcGen, gotCachedOK, gotDirty)
			}
			if calls != 1 {
				t.Fatalf("initial read calls=%d, want 1", calls)
			}

			// A real subsequent in-place restart (1 -> 2) must still fire OnUp notification.
			genMu.Lock()
			curGen = 2
			genMu.Unlock()
			h.extensions.memorySourceUp(hp, p)
			notifyMu.Lock()
			gotNotified = notified
			notifyMu.Unlock()
			if gotNotified != 1 {
				t.Fatalf("subsequent restart notified=%d, want 1", gotNotified)
			}
		})
	}

	// If a cold procGen==0 read fails before the process comes up, a subsequent OnUp must notify to recover immediately.
	t.Run("failed_cold_read_notifies_on_late_OnUp", func(t *testing.T) {
		h, _ := extensionTestHub(t)
		installForTest(t, h, memorySourcePackage(t))
		p := h.extensions.reg.SnapshotExact("qa-memory")
		hp := h.extensions.get("qa-memory")

		var genMu sync.Mutex
		curGen := uint64(0)
		h.extensions.memory.procGen = func(*hubExtension) uint64 {
			genMu.Lock()
			defer genMu.Unlock()
			return curGen
		}
		h.extensions.memory.caller = func(string) memoryCaller {
			return hookMemoryCaller{call: func(context.Context, string, any, any) error {
				return errors.New("still starting")
			}}
		}
		notified := 0
		h.OnMemorySourcesChanged(func(context.Context) { notified++ })

		reads := h.MemorySourceReads(ctx, memoryTestBounds())
		if len(reads) != 1 || reads[0].Err == nil {
			t.Fatalf("expected cold startup failure, got %+v", reads)
		}
		genMu.Lock()
		curGen = 1
		genMu.Unlock()
		h.extensions.memorySourceUp(hp, p)
		if notified != 1 {
			t.Fatalf("late OnUp after failed cold read notified=%d, want 1", notified)
		}
	})
}

// TestMemorySourceConcurrentChangedRejectsStaleFinishRead verifies under -race that a
// concurrent memory.changed arriving while MemorySourceReads is blocked inside
// readMemoryQueryCounted prevents finishRead from committing the stale snapshot, preserves
// dirty=true, and ensures the next MemorySourceReads pulls the updated entries.
func TestMemorySourceConcurrentChangedRejectsStaleFinishRead(t *testing.T) {
	ctx := context.Background()
	h, _ := extensionTestHub(t)
	installForTest(t, h, memorySourcePackage(t))
	p := h.extensions.reg.SnapshotExact("qa-memory")
	hp := h.extensions.get("qa-memory")
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}

	h.extensions.memory.procGen = func(*hubExtension) uint64 { return 1 }
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	h.extensions.memory.now = func() time.Time { return now }

	var notifyMu sync.Mutex
	notified := 0
	h.OnMemorySourcesChanged(func(context.Context) {
		notifyMu.Lock()
		notified++
		notifyMu.Unlock()
	})

	started := make(chan struct{})
	release := make(chan struct{})
	var callMu sync.Mutex
	calls := 0
	h.extensions.memory.caller = func(string) memoryCaller {
		return hookMemoryCaller{call: func(_ context.Context, _ string, _ any, out any) error {
			callMu.Lock()
			calls++
			n := calls
			callMu.Unlock()
			if n == 1 {
				close(started)
				<-release
				*(out.(*json.RawMessage)) = json.RawMessage(`{"entries": [{"id": "m1", "text": "stale-v1", "status": "active"}], "tagged": true, "has_more": false}`)
				return nil
			}
			*(out.(*json.RawMessage)) = json.RawMessage(`{"entries": [{"id": "m1", "text": "fresh-v2", "status": "active"}], "tagged": true, "has_more": false}`)
			return nil
		}}
	}

	readDone := make(chan []MemorySourceRead, 1)
	go func() {
		readDone <- h.MemorySourceReads(ctx, memoryTestBounds())
	}()

	<-started
	// Fire memory.changed concurrently while the first MemorySourceReads is in flight.
	h.extensions.memoryChanged(hp, p, json.RawMessage(`{"contribution": "memory", "data_generation": 1, "reason": "mark_wrong"}`))
	close(release)
	<-readDone

	notifyMu.Lock()
	gotNotified := notified
	notifyMu.Unlock()
	if gotNotified != 1 {
		t.Fatalf("concurrent memory.changed notified=%d, want 1", gotNotified)
	}

	h.extensions.memory.mu.Lock()
	st := h.extensions.memory.entries[key]
	gotDirty, gotCachedOK := st.dirty, st.cachedOK
	h.extensions.memory.mu.Unlock()
	if !gotDirty || gotCachedOK {
		t.Fatalf("stale finishRead must be rejected: dirty=%t cachedOK=%t, want true false", gotDirty, gotCachedOK)
	}

	// Next MemorySourceReads must pull fresh-v2 and populate cache cleanly.
	reads := h.MemorySourceReads(ctx, memoryTestBounds())
	if len(reads) != 1 || reads[0].Err != nil || reads[0].Pages[0].Entries[0].Text != "fresh-v2" {
		t.Fatalf("follow-up pull = %+v, want fresh-v2", reads)
	}
	h.extensions.memory.mu.Lock()
	st = h.extensions.memory.entries[key]
	gotDirty, gotCachedOK = st.dirty, st.cachedOK
	cachedText := st.cached.Pages[0].Entries[0].Text
	h.extensions.memory.mu.Unlock()
	if gotDirty || !gotCachedOK || cachedText != "fresh-v2" {
		t.Fatalf("state after follow-up pull: dirty=%t cachedOK=%t text=%q", gotDirty, gotCachedOK, cachedText)
	}
}
