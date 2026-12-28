package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func mcpJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMCPServeProtocolErrorsAndNotifications(t *testing.T) {
	s := newStore(t.TempDir())
	input := strings.Join([]string{
		"",
		"not json",
		`{"jsonrpc":"2.0","method":"ping"}`,
		`{"jsonrpc":"2.0","id":null,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":"s1","method":"ping"}`,
		`{"jsonrpc":"2.0","id":2,"method":"nope"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":"bad"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"nope","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"sac_recipe_delete","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`,
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := (&mcpServer{store: s}).serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	var replies []map[string]any
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		var reply map[string]any
		if err := json.Unmarshal(sc.Bytes(), &reply); err != nil {
			t.Fatalf("reply is not JSON: %v", err)
		}
		replies = append(replies, reply)
	}
	if len(replies) != 8 {
		t.Fatalf("got %d replies, want 8 (blank lines and notifications get none): %+v", len(replies), replies)
	}
	if replies[0]["id"] != nil || replies[0]["error"].(map[string]any)["code"].(float64) != -32700 {
		t.Fatalf("parse error reply = %+v", replies[0])
	}
	if replies[1]["id"] != "s1" || replies[1]["result"] == nil {
		t.Fatalf("string id reply = %+v", replies[1])
	}
	if e := replies[2]["error"].(map[string]any); e["code"].(float64) != -32601 || !strings.Contains(e["message"].(string), "nope") {
		t.Fatalf("unknown method reply = %+v", replies[2])
	}
	if e := replies[3]["error"].(map[string]any); e["code"].(float64) != -32602 {
		t.Fatalf("invalid params reply = %+v", replies[3])
	}
	if e := replies[4]["error"].(map[string]any); e["code"].(float64) != -32602 || !strings.Contains(e["message"].(string), "unknown tool") {
		t.Fatalf("unknown tool reply = %+v", replies[4])
	}
	res5 := replies[5]["result"].(map[string]any)
	if res5["isError"] != true {
		t.Fatalf("tool error reply = %+v", res5)
	}
	initRes := replies[6]["result"].(map[string]any)
	if initRes["protocolVersion"] != mcpProtocol {
		t.Fatalf("initialize reply = %+v", initRes)
	}
	info := initRes["serverInfo"].(map[string]any)
	if info["name"] != about.ID || info["version"] != about.Version {
		t.Fatalf("serverInfo = %+v", info)
	}
	listRes := replies[7]["result"].(map[string]any)
	if got := len(listRes["tools"].([]any)); got != 6 {
		t.Fatalf("tools/list returned %d tools", got)
	}

	// A canceled context stops serving before any line is read.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var canceledOut bytes.Buffer
	if err := (&mcpServer{store: s}).serve(ctx, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), &canceledOut); err != nil {
		t.Fatalf("canceled serve error = %v", err)
	}
	if canceledOut.Len() != 0 {
		t.Fatalf("canceled serve wrote %q", canceledOut.String())
	}

	// A line longer than the scanner limit is reported as an error.
	huge := strings.NewReader(strings.Repeat("x", (8<<20)+64))
	if err := (&mcpServer{store: s}).serve(context.Background(), huge, io.Discard); !errors.Is(err, bufio.ErrTooLong) {
		t.Fatalf("oversized line error = %v, want ErrTooLong", err)
	}

	// A failing writer stops serving with its error.
	if err := (&mcpServer{store: s}).serve(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), failingWriter{}); err == nil {
		t.Fatal("serve must return the writer error")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestMCPToolSchemasAndArgumentValidation(t *testing.T) {
	wantNames := []string{
		"sac_execute", "sac_session_search", "sac_recipes_list",
		"sac_recipe_upsert", "sac_recipe_delete", "sac_session_restore",
	}
	var names []string
	for _, tool := range tools {
		names = append(names, tool.name)
		schema := tool.schema()
		if schema["name"] != tool.name || schema["description"] == "" {
			t.Fatalf("schema header for %s = %+v", tool.name, schema)
		}
		in := schema["inputSchema"].(map[string]any)
		if in["type"] != "object" || in["additionalProperties"] != false {
			t.Fatalf("inputSchema for %s = %+v", tool.name, in)
		}
		ann := schema["annotations"].(map[string]any)
		if ann["readOnlyHint"] != tool.readOnly || ann["destructiveHint"] != (tool.name == "sac_recipe_delete") {
			t.Fatalf("annotations for %s = %+v", tool.name, ann)
		}
		if tool.readOnly != (tool.name == "sac_execute" || tool.name == "sac_session_search" || tool.name == "sac_recipes_list") {
			t.Fatalf("readOnly hint for %s = %v", tool.name, tool.readOnly)
		}
		req, hasReq := in["required"].([]string)
		switch tool.name {
		case "sac_recipe_upsert":
			if !hasReq || !slices.Equal(req, []string{"name", "code"}) {
				t.Fatalf("required for %s = %v", tool.name, req)
			}
		case "sac_recipe_delete":
			if !hasReq || !slices.Equal(req, []string{"id"}) {
				t.Fatalf("required for %s = %v", tool.name, req)
			}
		case "sac_session_restore":
			if !hasReq || !slices.Equal(req, []string{"entry_id"}) {
				t.Fatalf("required for %s = %v", tool.name, req)
			}
		default:
			if hasReq {
				t.Fatalf("%s must not require arguments: %v", tool.name, req)
			}
		}
	}
	slices.Sort(names)
	sortedWant := slices.Clone(wantNames)
	slices.Sort(sortedWant)
	if !slices.Equal(names, sortedWant) {
		t.Fatalf("tool names = %v, want %v", names, sortedWant)
	}

	store := newStore(t.TempDir())
	m := &mcpServer{store: store}
	ctx := context.Background()

	listOut, err := m.callContext(ctx, "sac_recipes_list", nil)
	if err != nil {
		t.Fatal(err)
	}
	listMap := listOut.(map[string]any)
	if len(listMap["recipes"].([]*Recipe)) != 3 || !slices.Equal(listMap["operators"].([]string), knownOps) ||
		!slices.Equal(listMap["scopes"].([]string), scopes) {
		t.Fatalf("sac_recipes_list = %+v", listMap)
	}
	if _, ok := listMap["source_stats"].(SourceStats); !ok {
		t.Fatalf("source_stats type = %T", listMap["source_stats"])
	}

	if _, err := m.callContext(ctx, "sac_execute", map[string]any{"recipe": "nope"}); err == nil || !strings.Contains(err.Error(), "找不到搜索配方") {
		t.Fatalf("unknown recipe error = %v", err)
	}
	if _, err := m.callContext(ctx, "sac_execute", map[string]any{"code": "bogus()"}); err == nil {
		t.Fatal("invalid pipeline code must fail")
	}
	if _, err := m.callContext(ctx, "sac_execute", map[string]any{"code": `scan_sessions(mode="fuzzy")`}); err == nil {
		t.Fatal("invalid scan_sessions mode must fail")
	}

	limitStep := func(t *testing.T, res *ExecutionResult) string {
		t.Helper()
		for _, s := range res.Program.Steps {
			if s.Op == "limit" {
				return s.Args["n"]
			}
		}
		return ""
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"zero defaults", map[string]any{"query": "alpha", "limit": float64(0)}, "25"},
		{"negative defaults", map[string]any{"query": "alpha", "limit": float64(-4)}, "25"},
		{"string defaults", map[string]any{"query": "alpha", "limit": "10"}, "25"},
		{"over cap clamps", map[string]any{"query": "alpha", "limit": float64(999)}, "100"},
		{"explicit kept", map[string]any{"query": "alpha", "limit": float64(7)}, "7"},
	} {
		out, err := m.callContext(ctx, "sac_execute", tc.args)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := limitStep(t, out.(*ExecutionResult)); got != tc.want {
			t.Fatalf("%s: limit n = %q, want %q", tc.name, got, tc.want)
		}
	}

	// exclude_tools is honored as a boolean and ignored when of another type.
	hasExclude := func(steps []StepSpec) bool {
		return slices.ContainsFunc(steps, func(s StepSpec) bool { return s.Op == "exclude_tools" })
	}
	out, err := m.callContext(ctx, "sac_session_search", map[string]any{"query": "alpha", "exclude_tools": true})
	if err != nil || !hasExclude(out.(*ExecutionResult).Program.Steps) {
		t.Fatalf("exclude_tools=true: %+v, %v", out, err)
	}
	out, err = m.callContext(ctx, "sac_session_search", map[string]any{"query": "alpha", "exclude_tools": false})
	if err != nil || hasExclude(out.(*ExecutionResult).Program.Steps) {
		t.Fatalf("exclude_tools=false still excluded tools: %+v, %v", out, err)
	}
	out, err = m.callContext(ctx, "sac_session_search", map[string]any{"query": "alpha", "exclude_tools": "yes"})
	if err != nil || !hasExclude(out.(*ExecutionResult).Program.Steps) {
		t.Fatalf("non-boolean exclude_tools must keep the conversation default: %+v, %v", out, err)
	}

	if _, err := m.callContext(ctx, "sac_recipe_upsert", map[string]any{"code": `scan_sessions(query="x")`}); err == nil {
		t.Fatal("upsert without name must fail")
	}
	if _, err := m.callContext(ctx, "sac_recipe_upsert", map[string]any{"name": "n"}); err == nil {
		t.Fatal("upsert without code must fail")
	}
	if _, err := m.callContext(ctx, "sac_recipe_upsert", map[string]any{"id": "Bad", "name": "n", "code": `scan_sessions(query="x")`}); err == nil {
		t.Fatal("upsert with invalid id must fail")
	}
	upOut, err := m.callContext(ctx, "sac_recipe_upsert", map[string]any{
		"id": "mcp-recipe", "name": "MCP", "code": `scan_sessions(query="x") |> limit(n=5)`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := upOut.(*Recipe); rec.ID != "mcp-recipe" || rec.Icon != "code" || rec.Scope != "conversation" {
		t.Fatalf("upserted recipe = %+v", rec)
	}
	if _, err := m.callContext(ctx, "sac_recipe_delete", map[string]any{"id": "   "}); err == nil || !strings.Contains(err.Error(), "缺少配方 id") {
		t.Fatalf("blank delete id error = %v", err)
	}
	if _, err := m.callContext(ctx, "sac_recipe_delete", map[string]any{"id": "missing"}); err == nil {
		t.Fatal("deleting an unknown recipe must fail")
	}
	delOut, err := m.callContext(ctx, "sac_recipe_delete", map[string]any{"id": "mcp-recipe"})
	if err != nil || delOut.(map[string]any)["deleted"] != "mcp-recipe" {
		t.Fatalf("delete result = %+v, %v", delOut, err)
	}

	for _, bad := range []string{"", "../escape", "a/b"} {
		if _, err := m.callContext(ctx, "sac_session_restore", map[string]any{"entry_id": bad}); err == nil || !strings.Contains(err.Error(), "无效的 entry_id") {
			t.Fatalf("restore entry %q error = %v", bad, err)
		}
	}
	if _, err := m.callContext(ctx, "sac_session_restore", map[string]any{"entry_id": "no-such-entry"}); err == nil || !strings.Contains(err.Error(), "本机没有已上云会话") {
		t.Fatalf("missing restore entry error = %v", err)
	}
	if _, err := m.callContext(ctx, "sac_unknown", nil); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("unknown tool call error = %v", err)
	}
	if res, rerr := m.handle("ping", nil); rerr != nil || res == nil {
		t.Fatalf("handle ping = %v, %v", res, rerr)
	}
	if _, rerr := m.handle("nope", nil); rerr == nil || rerr.Code != -32601 {
		t.Fatalf("handle unknown method = %+v", rerr)
	}
}

func TestMCPSearchContextCancellationAndStateSafety(t *testing.T) {
	sessDir := t.TempDir()
	writeSession(t, sessDir, "mcp-s1", "/w/a", "alpha timeout", "reply", t0)
	store := newStore(t.TempDir())
	if err := store.update(func(st *State, _ time.Time) error {
		st.SessionDirs = []string{sessDir}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m := &mcpServer{store: store}
	ctx := context.Background()

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := m.callContext(canceled, "sac_execute", map[string]any{"query": "alpha"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled search error = %v", err)
	}
	if err := store.read(func(st *State) {
		if st.LastRun != nil || len(st.History) != 0 {
			t.Fatalf("canceled search recorded a run: last=%v history=%d", st.LastRun, len(st.History))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.callContext(ctx, "sac_execute", map[string]any{"code": "scan_sessions("}); err == nil {
		t.Fatal("compile error must be returned")
	}
	if err := store.read(func(st *State) {
		if st.LastRun != nil || len(st.History) != 0 {
			t.Fatal("failed compile recorded a run")
		}
	}); err != nil {
		t.Fatal(err)
	}

	out, err := m.callContext(ctx, "sac_execute", map[string]any{"query": "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	res := out.(*ExecutionResult)
	if res.TotalMatches != 1 || len(res.Hits) != 1 || res.Hits[0].SessionID != "mcp-s1" {
		t.Fatalf("search result = %+v", res)
	}
	if err := store.read(func(st *State) {
		if st.LastRun == nil || len(st.History) != 1 {
			t.Fatalf("successful search not recorded: last=%v history=%d", st.LastRun, len(st.History))
		}
	}); err != nil {
		t.Fatal(err)
	}

	// Concurrent tool calls serialize through the store without races.
	const workers = 6
	start := make(chan struct{})
	ready := sync.WaitGroup{}
	ready.Add(workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ready.Done()
			<-start
			if i%2 == 0 {
				o, err := m.callContext(ctx, "sac_session_search", map[string]any{"query": "alpha"})
				if err != nil {
					errs <- err
					return
				}
				if r, ok := o.(*ExecutionResult); !ok || r == nil {
					errs <- errors.New("search returned no result")
				}
				return
			}
			if _, err := m.callContext(ctx, "sac_recipes_list", nil); err != nil {
				errs <- err
			}
		}(i)
	}
	ready.Wait()
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestMCPVectorStageIsReadOnly(t *testing.T) {
	sessDir := t.TempDir()
	writeSession(t, sessDir, "v1", "/w/a", "websocket reconnect", "backoff", t0)
	data := t.TempDir()
	m := &mcpServer{store: newStore(data)}
	prog, err := CompileProgram(CompileInput{Query: "websocket"})
	if err != nil {
		t.Fatal(err)
	}
	res := m.hints(&State{SessionDirs: []string{sessDir}, Semantic: semanticHash}, prog, t0)
	if !res.enabled || res.hints == nil {
		t.Fatalf("MCP vector stage = %+v", res)
	}
	if m.vec == nil || !m.vec.readOnly {
		t.Fatal("MCP vector service must be read-only")
	}
	if _, err := os.Stat(vectorPath(data, hashEmbedder{dim: hashDim})); !os.IsNotExist(err) {
		t.Fatalf("MCP created a vector index file: %v", err)
	}
}

func writePlainSession(t *testing.T, root, id, cwd, text string, mod time.Time) {
	t.Helper()
	dir := filepath.Join(root, ".claude", "projects", strings.ReplaceAll(cwd, "/", "-"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","sessionId":` + `"` + id + `"` + `,"cwd":` + `"` + cwd + `"` + `,"message":{"role":"user","content":` + `"` + text + `"` + `}}` + "\n"
	path := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
}

func TestNodeWorkerRPCValidationAndIndexPagination(t *testing.T) {
	dir := t.TempDir()
	writePlainSession(t, dir, "s-a", "/work/alpha", "database timeout in alpha", t0)
	writePlainSession(t, dir, "s-b", "/work/beta", "websocket backoff in beta", t0)
	writePlainSession(t, dir, "s-c", "/work/alpha", "database retry in alpha", t0.Add(time.Minute))
	w := newNodeWorker(t.TempDir(), configSpec{SessionDirs: dir + "," + t.TempDir()})
	st := w.state()
	if len(st.SessionDirs) != 2 {
		t.Fatalf("configured dirs = %v", st.SessionDirs)
	}
	st.SessionDirs[0] = "mutated"
	if w.state().SessionDirs[0] != dir {
		t.Fatal("state() must return a cloned slice")
	}
	ctx := context.Background()

	if _, err := w.rpc(ctx, "nope", nil); err == nil {
		t.Fatal("unknown node method must fail")
	}
	if _, err := w.rpc(ctx, "search", json.RawMessage("{")); err == nil {
		t.Fatal("malformed search params must fail")
	}
	tooMany := SearchProgram{}
	for i := 0; i <= maxSteps; i++ {
		tooMany.Steps = append(tooMany.Steps, StepSpec{Op: "scan_sessions", Args: map[string]string{"query": "x"}})
	}
	if _, err := w.rpc(ctx, "search", mcpJSON(t, nodeSearchParams{Program: tooMany})); err == nil || !strings.Contains(err.Error(), "too many steps") {
		t.Fatalf("too many steps error = %v", err)
	}
	badPrograms := []SearchProgram{
		{Steps: []StepSpec{{Op: "where", Args: map[string]string{"role": "user"}}}},
		{Steps: []StepSpec{{Op: "scan_sessions", Args: map[string]string{"scope": "bogus"}}}},
		{Steps: []StepSpec{{Op: "scan_sessions", Args: map[string]string{"mode": "fuzzy"}}}},
		{Steps: []StepSpec{{Op: "scan_sessions"}, {Op: "limit", Args: map[string]string{"n": "0"}}}},
		{Steps: []StepSpec{{Op: "scan_sessions"}, {Op: "match_regex", Args: map[string]string{"pattern": "("}}}},
	}
	for i, prog := range badPrograms {
		if _, err := w.rpc(ctx, "search", mcpJSON(t, nodeSearchParams{Program: prog})); err == nil {
			t.Fatalf("invalid program %d was accepted", i)
		}
	}

	prog, err := CompileProgram(CompileInput{Code: `scan_sessions(query="database", scope="all") |> limit(n=10)`})
	if err != nil {
		t.Fatal(err)
	}
	out, err := w.rpc(ctx, "search", mcpJSON(t, nodeSearchParams{Program: prog, Machine: "m-9", MachineName: "Laptop"}))
	if err != nil {
		t.Fatal(err)
	}
	res := out.(*ExecutionResult)
	if len(res.Hits) == 0 {
		t.Fatal("node search found no hits")
	}
	for _, h := range res.Hits {
		if h.Machine != "m-9" || h.MachineName != "Laptop" {
			t.Fatalf("node hit not tagged with the machine: %+v", h)
		}
	}
	// Repositories belong to the hub: scan_files finds nothing on a node.
	filesProg, err := CompileProgram(CompileInput{Code: `scan_files(pattern="database") |> limit(n=5)`})
	if err != nil {
		t.Fatal(err)
	}
	fout, err := w.rpc(ctx, "search", mcpJSON(t, nodeSearchParams{Program: filesProg}))
	if err != nil {
		t.Fatal(err)
	}
	if fres := fout.(*ExecutionResult); len(fres.Hits) != 0 || fres.ScannedFiles != 0 {
		t.Fatalf("node scanned repository files: %+v", fres)
	}

	// Index pagination orders by update time then session id, so equal timestamps never lose a session.
	ip, err := w.rpc(ctx, "index", nil)
	if err != nil {
		t.Fatal(err)
	}
	page1 := ip.(indexPage)
	if len(page1.Sessions) != 3 || !slices.Equal([]string{page1.Sessions[0].SessionID, page1.Sessions[1].SessionID, page1.Sessions[2].SessionID}, []string{"s-a", "s-b", "s-c"}) {
		t.Fatalf("full index page = %+v", page1)
	}
	p1raw, err := w.rpc(ctx, "index", mcpJSON(t, indexParams{Limit: 2}))
	if err != nil {
		t.Fatal(err)
	}
	p1 := p1raw.(indexPage)
	if len(p1.Sessions) != 2 || !p1.More || p1.Cursor.At != t0 || p1.Cursor.ID != "s-b" {
		t.Fatalf("first page = %+v", p1)
	}
	p2raw, err := w.rpc(ctx, "index", mcpJSON(t, indexParams{After: p1.Cursor, Limit: 2}))
	if err != nil {
		t.Fatal(err)
	}
	p2 := p2raw.(indexPage)
	if len(p2.Sessions) != 1 || p2.Sessions[0].SessionID != "s-c" || p2.More || p2.Cursor.ID != "s-c" {
		t.Fatalf("second page = %+v", p2)
	}
	p3raw, err := w.rpc(ctx, "index", mcpJSON(t, indexParams{After: p2.Cursor, Limit: 2}))
	if err != nil {
		t.Fatal(err)
	}
	if p3 := p3raw.(indexPage); len(p3.Sessions) != 0 || p3.More || p3.Cursor != p2.Cursor {
		t.Fatalf("third page = %+v", p3)
	}
	if _, err := w.rpc(ctx, "index", json.RawMessage("{")); err == nil {
		t.Fatal("malformed index params must fail")
	}

	// Known IDs missing from a complete scan are reported as removed.
	remRaw, err := w.rpc(ctx, "index", mcpJSON(t, indexParams{Known: []string{"s-a", "gone"}}))
	if err != nil {
		t.Fatal(err)
	}
	if rem := remRaw.(indexPage); !slices.Equal(rem.Removed, []string{"gone"}) {
		t.Fatalf("removed ids = %v", rem.Removed)
	}
	// An incomplete scan suppresses removals so an unreadable directory cannot delete synced sessions.
	broken := newNodeWorker(t.TempDir(), configSpec{SessionDirs: filepath.Join(t.TempDir(), "missing")})
	incRaw, err := broken.rpc(ctx, "index", mcpJSON(t, indexParams{Known: []string{"gone"}}))
	if err != nil {
		t.Fatal(err)
	}
	if inc := incRaw.(indexPage); len(inc.Removed) != 0 {
		t.Fatalf("incomplete scan reported removals: %v", inc.Removed)
	}

	// A page size above the cap is clamped to indexPageSessions.
	manyDir := t.TempDir()
	for i := 0; i < indexPageSessions+3; i++ {
		id := "m-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		writePlainSession(t, manyDir, id, "/work/many", "bulk session", t0.Add(time.Duration(i)*time.Second))
	}
	big := newNodeWorker(t.TempDir(), configSpec{SessionDirs: manyDir})
	bigRaw, err := big.rpc(ctx, "index", mcpJSON(t, indexParams{Limit: 1000}))
	if err != nil {
		t.Fatal(err)
	}
	if bp := bigRaw.(indexPage); len(bp.Sessions) != indexPageSessions || !bp.More {
		t.Fatalf("clamped index page: len=%d more=%v", len(bp.Sessions), bp.More)
	}

	// Projects lists what the node's sessions belong to.
	prRaw, err := w.rpc(ctx, "projects", nil)
	if err != nil {
		t.Fatal(err)
	}
	projects := prRaw.(map[string]any)["projects"].([]projectInfo)
	if len(projects) != 2 || projects[0].Name != "alpha" || projects[0].Sessions != 2 {
		t.Fatalf("node projects = %+v", projects)
	}
	// Restore validates its parameters and entry id.
	if _, err := w.rpc(ctx, "restore", json.RawMessage("{")); err == nil {
		t.Fatal("malformed restore params must fail")
	}
	if _, err := w.rpc(ctx, "restore", mcpJSON(t, map[string]string{"entry_id": "../bad"})); err == nil || !strings.Contains(err.Error(), "无效的 entry_id") {
		t.Fatalf("bad restore entry error = %v", err)
	}
}

func TestCompactSessionBoundsTurnsAndMetadata(t *testing.T) {
	s := &SessionRecord{
		SessionID: "compact-1", Project: "p", CWD: "/work/p", Harness: "claude-code", Model: "m",
		UpdatedAt: t0, TurnCount: 0, ToolCalls: 2, ErrorCount: 1,
		Turns: []SessionTurn{
			{Line: 1, Role: "tool", Text: "tool noise", IsTool: true},
			{Line: 2, Role: "system", Text: "system note"},
			{Line: 3, Role: "user", Text: "  first question  "},
		},
	}
	for i := 0; i < maxCachedTurns+10; i++ {
		role := "assistant"
		if i%2 == 0 {
			role = "user"
		}
		s.Turns = append(s.Turns, SessionTurn{Line: 100 + i, Role: role, Text: "turn " + strings.Repeat("x", i%5)})
	}
	s.Turns = append(s.Turns, SessionTurn{Line: 999, Role: "assistant", Text: strings.Repeat("长", maxCachedTurnRunes+50)})

	c := compactSession(s)
	if len(c.Turns) != maxCachedTurns {
		t.Fatalf("compacted turns = %d, want %d", len(c.Turns), maxCachedTurns)
	}
	head := maxCachedTurns / 4
	if c.Turns[0].Line != 3 || c.Turns[0].Text != "first question" {
		t.Fatalf("head turn = %+v", c.Turns[0])
	}
	last := c.Turns[len(c.Turns)-1]
	if last.Line != 999 || len([]rune(last.Text)) != maxCachedTurnRunes {
		t.Fatalf("tail turn clip = line %d runes %d", last.Line, len([]rune(last.Text)))
	}
	for _, tr := range c.Turns {
		if tr.IsTool || (tr.Role != "user" && tr.Role != "assistant") {
			t.Fatalf("compacted session kept non-conversational turn: %+v", tr)
		}
	}
	if c.Turns[head-1].Line != 118 || c.Turns[head].Line != 131 {
		t.Fatalf("head/tail split = %+v ... %+v", c.Turns[head-1], c.Turns[head])
	}
	if c.TurnCount != len(c.Turns) || c.Title != "first question" || c.ToolCalls != 2 || c.ErrorCount != 1 {
		t.Fatalf("compacted metadata = %+v", c)
	}
	if c.WorkspaceID == "" || c.CWD != "" || c.FilePath != "" {
		t.Fatalf("compacted workspace/path fields = %+v", c)
	}

	// A session with only tool turns compacts to no turns and falls back to the id title and zero count.
	toolOnly := &SessionRecord{SessionID: "tool-only", Turns: []SessionTurn{{Line: 1, Role: "tool", Text: "x", IsTool: true}}}
	tc := compactSession(toolOnly)
	if len(tc.Turns) != 0 || tc.TurnCount != 0 || tc.Title != "会话 tool-onl" {
		t.Fatalf("tool-only compact = %+v", tc)
	}
}

func TestHTTPEmbedderAndHashEmbedderEdges(t *testing.T) {
	for _, s := range []string{semanticOff, semanticHash, semanticEndpoint} {
		if !validSemantic(s) {
			t.Fatalf("validSemantic(%q) = false", s)
		}
	}
	for _, s := range []string{"", "HASH", "bogus", " endpoint"} {
		if validSemantic(s) {
			t.Fatalf("validSemantic(%q) = true", s)
		}
	}
	if newEmbedder(semanticOff, "u", "m") != nil || newEmbedder("bogus", "u", "m") != nil ||
		newEmbedder(semanticEndpoint, "", "m") != nil || newEmbedder(semanticEndpoint, "u", "  ") != nil {
		t.Fatal("incomplete or unknown embedder settings must yield nil")
	}
	he := newEmbedder(semanticHash, "", "")
	if _, ok := he.(hashEmbedder); !ok || he.ID() != "hash-v1-384" {
		t.Fatalf("hash embedder = %T %q", he, he.ID())
	}
	t.Setenv("PERSONA_SEARCH_AS_CODE_EMBED_KEY", "test-key")
	ep := newEmbedder(semanticEndpoint, " http://127.0.0.1:1/v1/ ", " m ")
	epImpl, ok := ep.(*httpEmbedder)
	if !ok || epImpl.url != "http://127.0.0.1:1/v1" || epImpl.model != "m" || epImpl.key != "test-key" {
		t.Fatalf("endpoint embedder = %+v", ep)
	}

	// The hash embedder is deterministic, finite, unit-normalized and ignores context cancellation.
	hash := hashEmbedder{dim: hashDim}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a, err := hash.Embed(ctx, []string{"database timeout", ""})
	if err != nil || len(a) != 2 || !finiteVector(a[0]) || !finiteVector(a[1]) {
		t.Fatalf("hash embed canceled ctx = %+v, %v", a, err)
	}
	var norm float64
	for _, x := range a[0] {
		norm += float64(x) * float64(x)
	}
	if norm < 0.999 || norm > 1.001 {
		t.Fatalf("hash vector norm = %v", norm)
	}
	for _, x := range a[1] {
		if x != 0 {
			t.Fatalf("empty text produced a non-zero vector: %v", a[1])
		}
	}
	b, _ := hash.Embed(context.Background(), []string{"database timeout", ""})
	if !reflect.DeepEqual(a, b) {
		t.Fatal("hash embedder is not deterministic")
	}

	// windows keeps the head, middle and tail of long text.
	if w := windows("", 4, 3); w != nil {
		t.Fatalf("windows empty = %q", w)
	}
	if w := windows("short", 10, 3); !slices.Equal(w, []string{"short"}) {
		t.Fatalf("windows short = %q", w)
	}
	long := []rune("0123456789")
	if w := windows(string(long), 4, 3); !slices.Equal(w, []string{"0123", "3456", "6789"}) {
		t.Fatalf("windows 3 = %q", w)
	}
	if w := windows(string(long), 4, 2); !slices.Equal(w, []string{"0123", "6789"}) {
		t.Fatalf("windows 2 = %q", w)
	}

	// sessionChunks groups each user turn with the assistant replies that follow it, skipping tools.
	chunks := sessionChunks(&SessionRecord{
		Title: "T",
		Turns: []SessionTurn{
			{Line: 1, Role: "user", Text: "hello"},
			{Line: 2, Role: "assistant", Text: "world"},
			{Line: 3, Role: "tool", Text: "noise", IsTool: true},
			{Line: 4, Role: "user", Text: "second"},
		},
	})
	if len(chunks) != 2 || chunks[0].Line != 1 || chunks[1].Line != 4 {
		t.Fatalf("sessionChunks = %+v", chunks)
	}
	if !strings.Contains(chunks[0].Text, "hello") || !strings.Contains(chunks[0].Text, "world") ||
		strings.Contains(chunks[0].Text, "noise") || chunks[1].Text != "second" {
		t.Fatalf("sessionChunks text = %+v", chunks)
	}
	if chunks[0].Hash == chunks[1].Hash {
		t.Fatal("distinct chunks share a hash")
	}

	// A local endpoint: request shape, auth header, normalization, and malformed responses.
	var (
		mu       sync.Mutex
		mode     = "ok"
		lastAuth string
		lastPath string
		lastBody string
		lastMeth string
	)
	started := make(chan struct{})
	var startedOnce sync.Once
	release := make(chan struct{})
	var releaseOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastAuth, lastPath, lastBody, lastMeth = r.Header.Get("Authorization"), r.URL.Path, string(raw), r.Method
		m := mode
		mu.Unlock()
		switch m {
		case "ok":
			var in struct {
				Model string   `json:"model"`
				Input []string `json:"input"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				http.Error(w, "bad", 400)
				return
			}
			type item struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			}
			data := make([]item, 0, len(in.Input))
			for i := range in.Input {
				data = append(data, item{Index: i, Embedding: []float32{2, 0}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		case "badjson":
			_, _ = w.Write([]byte("not json"))
		case "wrongcount":
			_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]}]}`))
		case "status":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "hang":
			startedOnce.Do(func() { close(started) })
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}
	}))
	// Cleanups run LIFO: release the handler before closing the server, and always cancel any request.
	t.Cleanup(srv.Close)
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	setMode := func(m string) {
		mu.Lock()
		mode = m
		mu.Unlock()
	}

	emb := &httpEmbedder{url: srv.URL + "/v1", model: "m", key: "k", client: srv.Client()}
	vecs, err := emb.Embed(context.Background(), []string{"a", "b"})
	if err != nil || len(vecs) != 2 || vecs[0][0] != 1 || vecs[0][1] != 0 || vecs[1][0] != 1 {
		t.Fatalf("endpoint ok = %+v, %v", vecs, err)
	}
	mu.Lock()
	if lastMeth != http.MethodPost || lastPath != "/v1/embeddings" || lastAuth != "Bearer k" ||
		!strings.Contains(lastBody, `"model":"m"`) || !strings.Contains(lastBody, `"a"`) {
		t.Fatalf("request shape: method=%q path=%q auth=%q body=%q", lastMeth, lastPath, lastAuth, lastBody)
	}
	mu.Unlock()
	// Without a key no Authorization header is sent.
	embNoKey := &httpEmbedder{url: srv.URL + "/v1", model: "m", client: srv.Client()}
	if _, err := embNoKey.Embed(context.Background(), []string{"a"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if lastAuth != "" {
		t.Fatalf("unexpected Authorization header without key: %q", lastAuth)
	}
	mu.Unlock()

	// Empty input returns no vectors.
	setMode("ok")
	if vecs, err := emb.Embed(context.Background(), nil); err != nil || len(vecs) != 0 {
		t.Fatalf("empty input embed = %v, %v", vecs, err)
	}
	for _, tc := range []struct {
		mode string
		want string
	}{
		{"badjson", "embedding endpoint"},
		{"wrongcount", "wrong number of vectors"},
		{"status", "HTTP 503"},
	} {
		setMode(tc.mode)
		if _, err := emb.Embed(context.Background(), []string{"a", "b"}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("mode %s error = %v, want %q", tc.mode, err, tc.want)
		}
	}

	// Canceling the context aborts an in-flight request.
	setMode("hang")
	reqCtx, reqCancel := context.WithCancel(context.Background())
	t.Cleanup(reqCancel)
	done := make(chan error, 1)
	go func() {
		_, err := emb.Embed(reqCtx, []string{"a"})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("endpoint request never reached the local server")
	}
	reqCancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled endpoint request succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled endpoint request did not return")
	}
	releaseOnce.Do(func() { close(release) })

}
